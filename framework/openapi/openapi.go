package openapi

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/openapi"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/internal/casing"
	"github.com/DonaldMurillo/gofastr/internal/routepattern"
)

// EntityOpenAPI builds the spec for every registered entity, with an
// optional basePath ("/api") in every path key. crudMounted reports which
// entities' CRUD routes are mounted; nil checks Exposure.CRUD alone.
func EntityOpenAPI(registry entity.Registry, title, version string, crudMounted func(*entity.Entity) bool, basePath ...string) *openapi.Spec {
	return EntityOpenAPIWithBulk(registry, title, version, crudMounted, nil, basePath...)
}

// EntityOpenAPIWithBulk is EntityOpenAPI that also documents the _bulk,
// _export.csv and _pick routes of each entity bulkMounted reports.
func EntityOpenAPIWithBulk(registry entity.Registry, title, version string, crudMounted, bulkMounted func(*entity.Entity) bool, basePath ...string) *openapi.Spec {
	o := Options{Title: title, Version: version, CRUDMounted: crudMounted, BulkMounted: bulkMounted}
	if len(basePath) > 0 {
		o.BasePath = basePath[0]
	}
	return EntityOpenAPIFor(registry, o)
}

// Options configures EntityOpenAPIFor.
type Options struct {
	Title, Version string
	// CRUDMounted reports an entity whose CRUD routes are mounted; nil
	// checks Exposure.CRUD.
	CRUDMounted func(*entity.Entity) bool
	// BulkMounted reports an entity with _bulk, _export.csv and _pick.
	BulkMounted func(*entity.Entity) bool
	// ReadOnlyMounted reports an entity whose writes are not mounted.
	ReadOnlyMounted func(*entity.Entity) bool
	// BasePath is the API prefix baked into every path key ("/api").
	BasePath string
	// Grouped reports an entity registered in a route group: its paths
	// join its Version (the root group's "" included), not BasePath. Nil
	// counts an entity with a Version as grouped.
	Grouped func(*entity.Entity) bool
	// JSONCase is the casing the CRUD handlers answer in.
	JSONCase crud.JSONCase
}

// EntityOpenAPIFor builds the spec as o configures it; its RequestView
// keeps only the entities and operations the request's caller may invoke.
func EntityOpenAPIFor(registry entity.Registry, o Options) *openapi.Spec {
	s := entityOpenAPI(registry, o, nil)

	s.RequestView = func(r *http.Request) *openapi.Spec {
		return entityOpenAPI(registry, o, r.Context())
	}
	return s
}

func canReadSpecEntity(ctx context.Context, ent *entity.Entity) bool {
	return access.ScopeAllows(ctx, access.Permission(ent.GetTable()+":read")) &&
		(&crud.CrudHandler{Entity: ent}).CanReadScoped(ctx)
}

type entityOpAccess struct {
	ctx       context.Context
	ent       *entity.Entity
	canCreate bool
	canUpdate bool
	canDelete bool
	canWrite  bool
	hasUser   bool
}

func callerOpAccess(ctx context.Context, ent *entity.Entity) entityOpAccess {
	if ctx == nil {
		return entityOpAccess{ent: ent, canCreate: true, canUpdate: true, canDelete: true, canWrite: true, hasUser: true}
	}
	ch := &crud.CrudHandler{Entity: ent}
	_, hasUser := handler.GetUser(ctx)
	canWrite := access.ScopeAllows(ctx, access.Permission(ent.GetTable()+":write"))
	return entityOpAccess{
		ctx:       ctx,
		ent:       ent,
		canCreate: canWrite && ch.CanCreateScoped(ctx),
		canUpdate: canWrite && ch.CanUpdateRecordScoped(ctx, ""),
		canDelete: canWrite && ch.CanDeleteRecordScoped(ctx, ""),
		canWrite:  canWrite,
		hasUser:   hasUser,
	}
}

func (a entityOpAccess) canTransition(t entity.Transition) bool {
	if a.ctx == nil {
		return true
	}
	if !a.canUpdate {
		return false
	}
	if t.Permission == "" {
		return true
	}
	return access.CanResourceExact(a.ctx, access.Permission(t.Permission), access.Ref{Type: a.ent.GetName()})
}

func (a entityOpAccess) canCustomEndpoint(method string, ep entity.Endpoint) bool {
	if a.ctx == nil {
		return true
	}
	if !ep.Public && !a.hasUser {
		return false
	}
	if !isSafeReadMethod(method) && !a.canWrite {
		return false
	}
	return true
}

func (a entityOpAccess) canBulk() bool {
	return a.canWrite && (a.canCreate || a.canUpdate || a.canDelete)
}

func (a entityOpAccess) canPick() bool {
	return a.canWrite && (a.canCreate || a.canUpdate)
}

func isSafeReadMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func objectSchemaWith(props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props}
}

func listEnvelopes(s *openapi.Spec, schemaName string, entityRef map[string]any, schemaNames map[string]bool) (listRef, cursorRef map[string]any) {
	listResponse := objectSchemaWith(map[string]any{
		"data":       map[string]any{"type": "array", "items": entityRef},
		"total":      map[string]any{"type": "integer"},
		"page":       map[string]any{"type": "integer"},
		"perPage":    map[string]any{"type": "integer"},
		"totalPages": map[string]any{"type": "integer"},
	})
	listResponse["required"] = []string{"data", "total", "page", "perPage", "totalPages"}

	cursorPage := objectSchemaWith(map[string]any{
		"data":    map[string]any{"type": "array", "items": entityRef},
		"cursor":  map[string]any{"type": "string", "description": "Opaque cursor for the next page; empty when there are no more results."},
		"hasMore": map[string]any{"type": "boolean"},
		"total":   map[string]any{"type": "integer"},
	})
	cursorPage["required"] = []string{"data", "cursor", "hasMore"}

	register := func(name string, component map[string]any) map[string]any {
		if schemaNames[name] {
			return component
		}
		s.AddSchema(name, component)
		return map[string]any{"$ref": "#/components/schemas/" + name}
	}
	return register(schemaName+"ListResponse", listResponse), register(schemaName+"CursorPage", cursorPage)
}

func entityOpenAPI(registry entity.Registry, o Options, viewCtx context.Context) *openapi.Spec {
	s := openapi.NewSpec(o.Title, o.Version)
	apiPrefix := ""
	if o.BasePath != "" && o.BasePath != "/" {
		apiPrefix = "/" + strings.Trim(o.BasePath, "/")
	}
	s.AddServer("/", "current")
	addBaseSchemas(s)

	components, emitted, schemaNames := collectEmittedEntities(registry, viewCtx)
	anyGated := false
	for _, ent := range registry.AllSorted() {
		if viewCtx != nil && !canReadSpecEntity(viewCtx, ent) {
			continue
		}
		if addEntitySpec(s, registry, o, ent, apiPrefix, viewCtx, components, emitted, schemaNames) {
			anyGated = true
		}
	}
	if anyGated {
		addSecuritySchemes(s)
	}
	return s
}

func addBaseSchemas(s *openapi.Spec) {
	s.AddSchema("Error", objectSchemaWith(map[string]any{
		"error":         map[string]any{"type": "string"},
		"success":       map[string]any{"type": "boolean"},
		"code":          map[string]any{"type": "integer"},
		"reason":        map[string]any{"type": "string", "description": "Stable code of the refusal (the catalog key's last segment); error is its text in the request's locale."},
		"fields":        map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		"field_reasons": map[string]any{"type": "object", "description": "Stable code per entry of fields, in the same order.", "additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
	}))

	s.AddSchema("BatchResult", objectSchemaWith(map[string]any{
		"index":         map[string]any{"type": "integer"},
		"data":          map[string]any{"type": "object"},
		"error":         map[string]any{"type": "string"},
		"reason":        map[string]any{"type": "string", "description": "Stable code of the refusal (the catalog key's last segment); error is its text in the request's locale."},
		"fields":        map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		"field_reasons": map[string]any{"type": "object", "description": "Stable code per entry of fields, in the same order.", "additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		"skipped":       map[string]any{"type": "boolean"},
	}))

	s.AddSchema("BatchResponse", objectSchemaWith(map[string]any{
		"committed": map[string]any{"type": "boolean"},
		"results":   map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/BatchResult"}},
	}))

	s.AddSchema("TransitionConflict", objectSchemaWith(map[string]any{
		"error":   map[string]any{"type": "string"},
		"success": map[string]any{"type": "boolean"},
		"reason":  map[string]any{"type": "string", "description": "Stable code of the refusal (the catalog key's last segment); error is its text in the request's locale."},
		"current": map[string]any{"type": "string", "description": "The record's current state value."},
		"moves":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "The move keys open from the current value."},
	}))

	s.AddSchema("StateError", objectSchemaWith(map[string]any{
		"error":         map[string]any{"type": "string"},
		"success":       map[string]any{"type": "boolean"},
		"reason":        map[string]any{"type": "string", "description": "Stable code of the refusal (the catalog key's last segment); error is its text in the request's locale."},
		"fields":        map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		"field_reasons": map[string]any{"type": "object", "description": "Stable code per entry of fields, in the same order.", "additionalProperties": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		"moves":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
	}))
}

func addSecuritySchemes(s *openapi.Spec) {
	s.SetSecurityScheme("bearerAuth", map[string]any{
		"type":         "http",
		"scheme":       "bearer",
		"bearerFormat": "JWT",
	})
	s.SetSecurityScheme("cookieAuth", map[string]any{
		"type":        "apiKey",
		"in":          "cookie",
		"name":        "__Host-session",
		"description": "Session cookie issued by the auth battery. Name shown is the production default (`__Host-session`); DevMode uses `session_id`, and deployments overriding `AuthConfig.SessionCookie` should overwrite this scheme via `Spec.SetSecurityScheme` after building the spec.",
	})
}

func collectEmittedEntities(registry entity.Registry, viewCtx context.Context) (components map[string]bool, emitted map[*entity.Entity]string, schemaNames map[string]bool) {
	components = map[string]bool{}
	emitted = map[*entity.Entity]string{}
	schemaNames = map[string]bool{}
	for _, ent := range registry.AllSorted() {
		if viewCtx != nil && !canReadSpecEntity(viewCtx, ent) {
			continue
		}
		name := componentName(ent)
		emitted[ent] = name
		schemaNames[name] = true
		if ent.Version == "" {
			components[ent.GetName()] = true
		}
	}
	return components, emitted, schemaNames
}

type entityBuildMeta struct {
	ent           *entity.Entity
	entityName    string
	schemaName    string
	tagName       string
	entPrefix     string
	path          string
	recPath       string
	keyProps      map[string]any
	keyReq        []string
	visibleFields []schema.Field
	entitySchema  map[string]any
	singleRef     map[string]any
	errorRef      map[string]any
	conflictRef   map[string]any
	stateErrRef   map[string]any
	batchRespRef  map[string]any
	batchFailed   map[string]any
	scopeSkip     []string
	includeDesc   string
	nestedDesc    string
	fieldsDesc    string
	jc            crud.JSONCase
	gated         bool
	readOnly      bool
	statesGuarded bool
	perms         entityOpAccess
}

func addEntitySpec(s *openapi.Spec, registry entity.Registry, o Options, ent *entity.Entity, apiPrefix string, viewCtx context.Context, components map[string]bool, emitted map[*entity.Entity]string, schemaNames map[string]bool) bool {
	filtered := viewCtx != nil
	schemaName, tagName, entPrefix, pathPrefix := entityNaming(ent, apiPrefix, o.Grouped)
	visibleFields, entitySchema := buildEntitySchema(registry, ent, o.JSONCase, filtered, emitted)
	s.AddSchema(schemaName, readSchema(registry, ent, entitySchema, o.JSONCase, filtered, emitted))

	perms := callerOpAccess(viewCtx, ent)
	if !isEntityCRUDExposed(ent, o.CRUDMounted) {
		count, customGated := addCustomEndpoints(s, ent, schemaName, tagName, entPrefix, components, perms)
		if count > 0 {
			s.AddTag(tagName, ent.GetName()+" operations")
		}
		return customGated
	}

	s.AddTag(tagName, ent.GetName()+" operations")
	meta := newEntityBuildMeta(registry, o, ent, schemaName, tagName, entPrefix, pathPrefix, visibleFields, entitySchema, filtered, emitted, perms)
	listRef, cursorRef := listEnvelopes(s, schemaName, map[string]any{"$ref": "#/components/schemas/" + schemaName}, schemaNames)

	addListOp(s, registry, meta, listRef, cursorRef)
	addGetOp(s, meta)
	addEventsOp(s, meta)
	if !meta.readOnly {
		addCRUDWriteOps(s, meta)
		addTransitionOps(s, meta)
		addBatchOps(s, meta)
		if o.BulkMounted != nil && o.BulkMounted(ent) {
			addBulkPaths(s, meta.path, meta.entityName, meta.schemaName, meta.tagName, meta.gated, meta.errorRef, perms.canBulk(), perms.canPick())
		}
	}
	_, customGated := addCustomEndpoints(s, ent, schemaName, tagName, entPrefix, components, perms)
	return meta.gated || customGated
}

func entityNaming(ent *entity.Entity, apiPrefix string, grouped func(*entity.Entity) bool) (schemaName, tagName, entPrefix, pathPrefix string) {
	entityName := ent.GetName()
	tagName = entityName
	entPrefix = apiPrefix
	if ent.Version != "" || (grouped != nil && grouped(ent)) {
		entPrefix = ""
	}
	disambig := ""
	if ent.Version != "" {
		disambig = "_" + versionSlug(ent.Version)
		pathPrefix = ent.Version
		tagName = entityName + disambig
		if ent.OpenAPITag != "" {
			tagName = ent.OpenAPITag
		}
	}
	return entityName + disambig, tagName, entPrefix, pathPrefix
}

func isEntityCRUDExposed(ent *entity.Entity, crudMounted func(*entity.Entity) bool) bool {
	if crudMounted != nil {
		return crudMounted(ent)
	}
	return ent.Config.Exposure.CRUD == nil || *ent.Config.Exposure.CRUD
}

func buildEntitySchema(registry entity.Registry, ent *entity.Entity, jc crud.JSONCase, filtered bool, emitted map[*entity.Entity]string) ([]schema.Field, map[string]any) {
	fields := ent.GetFields()
	visibleFields := make([]schema.Field, 0, len(fields))
	for _, f := range fields {
		if !f.Hidden {
			visibleFields = append(visibleFields, f)
		}
	}
	wireFields := make([]schema.Field, len(visibleFields))
	for i, f := range visibleFields {
		f.Name = wireKeyOf(f, jc)
		f.WireName = ""
		wireFields[i] = f
	}
	entitySchema := openapi.FieldsToSchema(wireFields)
	wireProps := entitySchema["properties"].(map[string]any)
	keyCols := ent.KeyColumns()
	for i, f := range visibleFields {
		prop := wireProps[wireFields[i].Name].(map[string]any)
		if f.Type == schema.Relation {
			typeRelationKey(prop, registry, ent, f)
			if !relationTargetVisible(registry, ent, f.To, filtered, emitted) {
				delete(prop, "x-relation")
			}
		}
		if !f.Required && f.AutoGenerate == schema.AutoNone && !slices.Contains(keyCols, f.Name) {
			openapi.Nullable(prop)
		}
	}
	return visibleFields, entitySchema
}

func relationTargetVisible(reg entity.Registry, ent *entity.Entity, targetName string, filtered bool, emitted map[*entity.Entity]string) bool {
	if !filtered {
		return true
	}
	target, err := entity.ResolveTarget(reg, ent, targetName)
	return err == nil && target != nil && emitted[target] != ""
}

func newEntityBuildMeta(registry entity.Registry, o Options, ent *entity.Entity, schemaName, tagName, entPrefix, pathPrefix string, visibleFields []schema.Field, entitySchema map[string]any, filtered bool, emitted map[*entity.Entity]string, perms entityOpAccess) entityBuildMeta {
	path := entPrefix + pathPrefix + "/" + ent.GetTable()
	recPath, keyProps, keyReq := recordKey(ent, path, o.JSONCase)
	entityRef := map[string]any{"$ref": "#/components/schemas/" + schemaName}
	errorRef := map[string]any{"$ref": "#/components/schemas/Error"}
	batchRespRef := map[string]any{"$ref": "#/components/schemas/BatchResponse"}
	st := ent.Config.States
	relations := reachableRelations(registry, ent, filtered, emitted)
	return entityBuildMeta{
		ent:           ent,
		entityName:    ent.GetName(),
		schemaName:    schemaName,
		tagName:       tagName,
		entPrefix:     entPrefix,
		path:          path,
		recPath:       recPath,
		keyProps:      keyProps,
		keyReq:        keyReq,
		visibleFields: visibleFields,
		entitySchema:  entitySchema,
		singleRef:     map[string]any{"type": "object", "required": []string{"data"}, "properties": map[string]any{"data": entityRef}},
		errorRef:      errorRef,
		conflictRef:   map[string]any{"$ref": "#/components/schemas/TransitionConflict"},
		stateErrRef:   map[string]any{"$ref": "#/components/schemas/StateError"},
		batchRespRef:  batchRespRef,
		batchFailed:   map[string]any{"anyOf": []any{batchRespRef, errorRef}},
		scopeSkip:     entityScopeSkip(ent),
		includeDesc:   includeDescription(relations),
		nestedDesc:    nestedFilterDescription(registry, ent, relations),
		fieldsDesc:    fieldsDescription(visibleFields, o.JSONCase),
		jc:            o.JSONCase,
		gated:         isEntityGated(ent),
		readOnly:      o.ReadOnlyMounted != nil && o.ReadOnlyMounted(ent),
		statesGuarded: st != nil && !st.Advisory,
		perms:         perms,
	}
}

func entityScopeSkip(ent *entity.Entity) []string {
	var skip []string
	if owner := ent.Config.Scope.OwnerField; owner != "" {
		skip = append(skip, owner)
	}
	if ent.Config.Scope.MultiTenant {
		skip = append(skip, ent.Config.TenantColumn())
	}
	return skip
}

func isEntityGated(ent *entity.Entity) bool {
	acc := ent.Config.Exposure.Access
	rbacGated := acc.Read != "" || acc.Create != "" || acc.Update != "" || acc.Delete != ""
	return !ent.Config.Exposure.Public || ent.Config.Scope.OwnerField != "" || ent.Config.Scope.MultiTenant || rbacGated
}

// reachableRelations are ent's relations a read may follow; the route
// answers 403 to every other one.
func reachableRelations(registry entity.Registry, ent *entity.Entity, filtered bool, emitted map[*entity.Entity]string) []entity.Relation {
	closed := func(e *entity.Entity) bool {
		return e != nil && (!isEntityCRUDExposed(e, nil) || filtered && emitted[e] == "")
	}
	return slices.DeleteFunc(slices.Clone(ent.Config.Relations), func(rel entity.Relation) bool {
		if ent.HidesRelation(rel) || !relationTargetVisible(registry, ent, rel.Entity, filtered, emitted) {
			return true
		}
		target, _ := entity.ResolveTarget(registry, ent, rel.Entity)
		return closed(target) || closed(joinEntity(registry, ent, rel))
	})
}

func joinEntity(registry entity.Registry, ent *entity.Entity, rel entity.Relation) *entity.Entity {
	if rel.Type != entity.RelManyToMany {
		return nil
	}
	pivot, _ := entity.PivotEntity(registry, ent, rel.Through)
	return pivot
}

func includeDescription(relations []entity.Relation) string {
	desc := "Comma-separated list of relations to eager-load."
	if len(relations) > 0 {
		names := make([]string, len(relations))
		for i, rel := range relations {
			names[i] = rel.Name
		}
		desc += " Available: " + strings.Join(names, ", ") + "."
	}
	return desc
}

func nestedFilterDescription(registry entity.Registry, ent *entity.Entity, relations []entity.Relation) string {
	var names []string
	for _, rel := range relations {
		target, err := entity.ResolveTarget(registry, ent, rel.Entity)
		if err != nil || target == nil || entity.CheckRelationKeys(ent, rel, target) != nil {
			continue
		}
		names = append(names, fmt.Sprintf("%s (%s)", rel.Name, target.GetName()))
	}
	if len(names) == 0 {
		return ""
	}
	return "Also filters on a related record: a query key <relation>.<field>, with the operator suffixes of this entity's own filters (<relation>.<field>_like), keeps the rows whose related record matches. " +
		"A key may follow the related record's own relations (<relation>.<relation>.<field>). Relations: " + strings.Join(names, ", ") + "."
}

func fieldsDescription(visibleFields []schema.Field, jc crud.JSONCase) string {
	fieldNames := make([]string, 0, len(visibleFields))
	for _, f := range visibleFields {
		fieldNames = append(fieldNames, wireKeyOf(f, jc))
	}
	desc := "Comma-separated list of optional fields to return (projection); the primary key and required fields are always included."
	if len(fieldNames) > 0 {
		desc += " Available: " + strings.Join(fieldNames, ", ") + "."
	}
	return desc
}

func addAuthResponses(op *openapi.Operation, gated bool, errorRef map[string]any) {
	if !gated {
		return
	}
	op.AddResponse(401, "Authentication required", errorRef)
	op.AddResponse(403, "Forbidden", errorRef)
	op.AddSecurity("bearerAuth", nil)
	op.AddSecurity("cookieAuth", nil)
}

func addListOp(s *openapi.Spec, registry entity.Registry, m entityBuildMeta, listRef, cursorRef map[string]any) {
	listOp := openapi.NewOperation()
	listOp.Summary = "List " + m.entityName
	listOp.Description = m.nestedDesc
	listOp.OperationID = "list_" + m.schemaName
	listOp.Tags = []string{m.tagName}

	strSchema := map[string]any{"type": "string"}
	defLimit, maxLimit := crud.ListLimits(m.ent.Config.Pagination.MaxListLimit)
	listOp.AddParameter("page", "query", "Page number (offset mode)", false, map[string]any{"type": "integer", "default": 1})
	listOp.AddParameter("limit", "query", fmt.Sprintf("Items per page (max %d; a larger limit is cut to it)", maxLimit), false, map[string]any{"type": "integer", "default": defLimit})
	listOp.AddParameter("per_page", "query", "Alias for limit (items per page); limit wins when both are sent, and the same max applies.", false, map[string]any{"type": "integer", "default": defLimit})
	listOp.AddParameter("offset", "query", fmt.Sprintf("Rows to skip, replacing the page-derived skip (offset mode only; ignored with ?cursor). Refused with 400 past the offset ceiling (max %d rows, or the handler's MaxOffset).", maxLimit*1000), false, map[string]any{"type": "integer", "minimum": 0})
	listOp.AddParameter("stream", "query", "Stream the response (chunked) instead of buffering it; refused with 400 when combined with ?include= or an AfterList hook.", false, map[string]any{"type": "boolean", "default": false})
	listOp.AddParameter("sort", "query", "Sort field (offset mode only; ignored when ?cursor is present)", false, strSchema)
	listOp.AddParameter("cursor", "query", "Opaque cursor; presence (even empty) switches the response to CursorPage shape and uses keyset pagination by primary key.", false, strSchema)
	listOp.AddParameter("direction", "query", "Cursor walk direction: forward (default) or backward.", false, map[string]any{"type": "string", "enum": []string{"forward", "backward"}, "default": "forward"})
	listOp.AddParameter("include", "query", m.includeDesc, false, strSchema)
	listOp.AddParameter("fields", "query", m.fieldsDesc, false, strSchema)
	listOp.AddParameter("where", "query", `A filter tree as JSON, ANDed with the other filters. A node is {"and":[…]}, {"or":[…]} or {"field":"…","op":"eq|ne|gt|gte|lt|lte|like","value":"…"}; op in takes "values":["…"]. Values are strings.`, false, strSchema)
	addTrashedParam(listOp, m, "Include soft-deleted rows (requires authentication).")

	addListFilterParams(listOp, registry, m.ent, m.visibleFields)
	if len(m.ent.Config.SearchFields) > 0 {
		desc := "Free-text search across: " + strings.Join(m.ent.Config.SearchFields, ", ")
		listOp.AddParameter("q", "query", desc, false, strSchema)
	}
	addAllowedParams(listOp, m.ent)
	listOp.AddResponse(200, "List of "+m.entityName, map[string]any{"oneOf": []any{listRef, cursorRef}})
	listOp.AddResponse(400, "Invalid filters or unknown include", m.errorRef)
	addReadRefusals(listOp, m)
	s.AddPath("GET", m.path, *listOp)
}

func addTrashedParam(op *openapi.Operation, m entityBuildMeta, desc string) {
	if m.ent.Config.Scope.SoftDelete {
		op.AddParameter("trashed", "query", desc, false, map[string]any{"type": "boolean", "default": false})
	}
}

func addReadRefusals(op *openapi.Operation, m entityBuildMeta) {
	if slices.ContainsFunc(m.ent.Config.Relations, func(rel entity.Relation) bool { return !m.ent.HidesRelation(rel) }) {
		op.AddResponse(403, "A related entity the caller may not read", m.errorRef)
	}
	addAuthResponses(op, m.gated, m.errorRef)
}

func addListFilterParams(listOp *openapi.Operation, registry entity.Registry, ent *entity.Entity, visibleFields []schema.Field) {
	spell := filter.SpellerFor(visibleFields)
	hasSearch := len(ent.Config.SearchFields) > 0
	for _, f := range visibleFields {
		if f.NoQuery {
			continue
		}
		name := f.Name
		if f.WireName != "" {
			name = f.WireName
		}
		if f.Type == schema.Relation && f.RawType == "" && entity.RelationHoldsInt(registry, ent, f.Name) {
			f.Type = schema.Int
		}
		addFieldFilterOps(listOp, spell, name, f, hasSearch)
	}
}

// addAllowedParams documents the keys the list accepts for the app's own
// code. A dotted key is always read as a relation filter, and a key named
// after a Hidden or NoQuery field would name that field.
func addAllowedParams(listOp *openapi.Operation, ent *entity.Entity) {
	for _, name := range ent.Config.AllowedFilterParams {
		private := slices.ContainsFunc(ent.GetFields(), func(f schema.Field) bool {
			return (f.Hidden || f.NoQuery) && (name == f.Name || name == f.WireName)
		})
		if name == "" || private || strings.Contains(name, ".") {
			continue
		}
		listOp.AddParameter(name, "query", "Read by this app's own code; the generated filters leave it alone.", false, map[string]any{"type": "string"})
	}
}

func addFieldFilterOps(listOp *openapi.Operation, spell filter.KeySpeller, name string, f schema.Field, hasSearch bool) {
	filterSchema := fieldToFilterSchema(f)
	for _, o := range advertisedFilterOps {
		if !filter.OpSuitsType(o.op, f.Type) {
			continue
		}
		ps := filterSchema
		if o.stringSchema {
			ps = map[string]any{"type": "string"}
		}
		desc := o.desc(name)
		if o.op == filter.OpEq && filter.IsListControl(name) && (name != "q" || hasSearch) {
			desc += " (bracket form: a bare " + name + " is the list control)"
		}
		listOp.AddParameter(spell.Key(name, o.op), "query", desc, false, ps)
	}
}

func addGetOp(s *openapi.Spec, m entityBuildMeta) {
	strSchema := map[string]any{"type": "string"}
	getOp := openapi.NewOperation()
	getOp.Summary = "Get " + m.entityName + " by ID"
	getOp.OperationID = "get_" + m.schemaName
	getOp.Tags = []string{m.tagName}
	getOp.AddParameter("include", "query", m.includeDesc, false, strSchema)
	getOp.AddParameter("fields", "query", m.fieldsDesc, false, strSchema)
	addTrashedParam(getOp, m, "Read the record even when it is soft-deleted (requires authentication).")
	getOp.AddResponse(200, "Single "+m.entityName, m.singleRef)
	getOp.AddResponse(400, "Unknown include", m.errorRef)
	addReadRefusals(getOp, m)
	getOp.AddResponse(404, m.entityName+" not found", m.errorRef)
	s.AddPath("GET", m.recPath, *getOp)
}

func addEventsOp(s *openapi.Spec, m entityBuildMeta) {
	eventsOp := openapi.NewOperation()
	eventsOp.Summary = "Subscribe to " + m.entityName + " events (SSE)"
	eventsOp.OperationID = "events_" + m.schemaName
	eventsOp.Tags = []string{m.tagName}
	eventsOp.Responses[200] = map[string]any{
		"description": "Server-Sent Events stream of entity.created/updated/deleted",
		"content": map[string]any{
			"text/event-stream": map[string]any{
				"schema": map[string]any{"type": "string"},
			},
		},
	}
	addAuthResponses(eventsOp, m.gated, m.errorRef)
	eventsOp.AddResponse(429, "The caller already holds its limit of open streams; Retry-After says when to ask again", m.errorRef)
	eventsOp.AddResponse(503, "The server has no event bus", m.errorRef)
	s.AddPath("GET", m.path+"/_events", *eventsOp)
}

const crossSiteForm = "A cross-site form post"

func addCRUDWriteOps(s *openapi.Spec, m entityBuildMeta) {
	if m.perms.canCreate {
		createOp := openapi.NewOperation()
		createOp.Summary = "Create " + m.entityName
		createOp.OperationID = "create_" + m.schemaName
		createOp.Tags = []string{m.tagName}
		setWriteBody(createOp, m, false, true)
		createOp.AddResponse(201, "Created "+m.entityName, m.singleRef)
		createOp.AddResponse(400, "Validation error", m.errorRef)
		createOp.AddResponse(409, "A unique value is already taken, or a relation names a record that does not exist", m.errorRef)
		addBodyRefusals(createOp, m.errorRef)
		if m.statesGuarded {
			createOp.AddResponse(422, "Tried to set the state field to a non-initial value, or to set a stamp", m.stateErrRef)
		}
		createOp.AddResponse(403, crossSiteForm, m.errorRef)
		addAuthResponses(createOp, m.gated, m.errorRef)
		s.AddPath("POST", m.path, *createOp)
	}
	if m.perms.canUpdate {
		addUpdateOp(s, m, "PUT", "Update ", "update_", "Updated ", false)
		addUpdateOp(s, m, "PATCH", "Patch ", "patch_", "Patched ", true)
	}
	if m.perms.canDelete {
		deleteOp := openapi.NewOperation()
		deleteOp.Summary = "Delete " + m.entityName
		deleteOp.OperationID = "delete_" + m.schemaName
		deleteOp.Tags = []string{m.tagName}
		deleteOp.Responses = map[int]map[string]any{204: {"description": "Deleted"}}
		deleteOp.AddResponse(400, "The server refused this delete, or the id is malformed", m.errorRef)
		addAuthResponses(deleteOp, m.gated, m.errorRef)
		deleteOp.AddResponse(404, m.entityName+" not found", m.errorRef)
		deleteOp.AddResponse(409, "Other records still reference this one", m.errorRef)
		s.AddPath("DELETE", m.recPath, *deleteOp)
	}
}

// setWriteBody documents a create or update body: JSON, and for an entity
// with a writable File or Image field a form whose part for it is the file.
func setWriteBody(op *openapi.Operation, m entityBuildMeta, update, required bool) {
	body := requestSchema(m.entitySchema, m.ent.GetFields(), m.ent.Config.States, m.scopeSkip, update, m.jc)
	op.SetRequestBody("application/json", body, required)
	props, _ := body["properties"].(map[string]any)
	form := maps.Clone(props)
	hasFile := false
	for _, f := range m.ent.GetFields() {
		key := wireKeyOf(f, m.jc)
		if _, writable := props[key]; writable && (f.Type == schema.File || f.Type == schema.Image) {
			form[key] = map[string]any{"type": "string", "format": "binary"}
			hasFile = true
		}
	}
	if !hasFile {
		return
	}
	formBody := maps.Clone(body)
	formBody["properties"] = form
	(*op.RequestBody)["content"].(map[string]any)["multipart/form-data"] = map[string]any{"schema": formBody}
}

func addUpdateOp(s *openapi.Spec, m entityBuildMeta, method, summaryPrefix, idPrefix, respPrefix string, required bool) {
	op := openapi.NewOperation()
	op.Summary = summaryPrefix + m.entityName
	op.OperationID = idPrefix + m.schemaName
	op.Tags = []string{m.tagName}
	setWriteBody(op, m, true, required)
	op.AddResponse(200, respPrefix+m.entityName, m.singleRef)
	op.AddResponse(400, "Validation error", m.errorRef)
	op.AddResponse(409, "A unique value is already taken, or a relation names a record that does not exist", m.errorRef)
	addBodyRefusals(op, m.errorRef)
	if m.statesGuarded {
		op.AddResponse(422, "Tried to change the state field or a stamp outside a move", m.stateErrRef)
	}
	op.AddResponse(403, crossSiteForm, m.errorRef)
	addAuthResponses(op, m.gated, m.errorRef)
	op.AddResponse(404, m.entityName+" not found", m.errorRef)
	s.AddPath(method, m.recPath, *op)
}

func addTransitionOps(s *openapi.Spec, m entityBuildMeta) {
	st := m.ent.Config.States
	for _, t := range crud.RoutableTransitions(st) {
		if !m.perms.canTransition(t) {
			continue
		}
		moveOp := buildTransitionOp(m, st, t)
		s.AddPath("POST", m.recPath+"/transitions/"+t.Key, *moveOp)
	}
}

func buildTransitionOp(m entityBuildMeta, st *entity.StatesConfig, t entity.Transition) *openapi.Operation {
	label := t.Label
	if label == "" {
		label = t.Key
	}
	moveOp := openapi.NewOperation()
	moveOp.Summary = casing.UpperFirst(label) + " " + m.entityName
	moveOp.OperationID = t.Key + "_" + m.schemaName
	moveOp.Tags = []string{m.tagName}
	desc := fmt.Sprintf("Move %s from %s to %s", st.Field, strings.Join(t.From, " or "), t.To)
	if t.Stamp != "" {
		desc += fmt.Sprintf(", stamping %s with the server's current UTC date/time", t.Stamp)
	}
	if t.Permission != "" {
		desc += ". Requires the entity's update permission and " + t.Permission
	}
	moveOp.SetRequestBody("application/json", map[string]any{
		"type":                 "object",
		"maxProperties":        0,
		"additionalProperties": false,
	}, true)
	moveOp.Description = desc + ". Sends no payload but requires Content-Type: application/json: POST the declared empty object, {}."
	moveOp.AddResponse(200, "Moved "+m.entityName+" (Update's envelope)", m.singleRef)
	moveOp.AddResponse(400, "The server refused this move", m.errorRef)
	moveOp.AddResponse(403, "Forbidden", m.errorRef)
	moveOp.AddResponse(404, m.entityName+" not found, or unknown move key", m.errorRef)
	moveOp.AddResponse(409, "The record's current value is not one the move starts from", m.conflictRef)
	moveOp.AddResponse(415, "Content-Type must be application/json", m.errorRef)
	addAuthResponses(moveOp, m.gated, m.errorRef)
	return moveOp
}

const batchFailed = "Batch rolled back, see results[]; or the request itself refused, with an error body"

func addBatchOps(s *openapi.Spec, m entityBuildMeta) {
	fields := m.ent.GetFields()
	st := m.ent.Config.States
	if m.perms.canCreate {
		createSchema := requestSchema(m.entitySchema, fields, st, m.scopeSkip, false, m.jc)
		addBatchItemsOp(s, m, "POST", "Batch create ", "batch_create_", createSchema)
	}
	if m.perms.canUpdate {
		batchUpdateItem := buildBatchUpdateItemSchema(m, fields, st)
		addBatchItemsOp(s, m, "PATCH", "Batch update ", "batch_update_", batchUpdateItem)
	}
	if m.perms.canDelete {
		addBatchDeleteOp(s, m)
	}
}

func addBatchItemsOp(s *openapi.Spec, m entityBuildMeta, method, summaryPrefix, idPrefix string, itemSchema map[string]any) {
	body := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"items": map[string]any{
				"type":     "array",
				"maxItems": crud.MaxBatchSize,
				"items":    itemSchema,
			},
		},
		"required": []string{"items"},
	}
	op := openapi.NewOperation()
	op.Summary = summaryPrefix + m.entityName + " (atomic)"
	op.OperationID = idPrefix + m.schemaName
	op.Tags = []string{m.tagName}
	op.SetRequestBody("application/json", body, true)
	op.AddResponse(200, "All items committed", m.batchRespRef)
	op.AddResponse(400, batchFailed, m.batchFailed)
	addBodyRefusals(op, m.errorRef)
	addAuthResponses(op, m.gated, m.errorRef)
	s.AddPath(method, m.path+"/_batch", *op)
}

func buildBatchUpdateItemSchema(m entityBuildMeta, fields []schema.Field, st *entity.StatesConfig) map[string]any {
	entityProps, _ := m.entitySchema["properties"].(map[string]any)
	itemKeys := make(map[string]any, len(m.keyReq))
	for _, w := range m.keyReq {
		itemKeys[w] = m.keyProps[w]
		if fp, ok := entityProps[w].(map[string]any); ok {
			cp := maps.Clone(fp)
			delete(cp, "readOnly")
			itemKeys[w] = cp
		}
	}
	batchPatch := requestSchema(m.entitySchema, fields, st, m.scopeSkip, true, m.jc)
	return map[string]any{
		"allOf": []any{
			batchPatch,
			map[string]any{"type": "object", "properties": itemKeys, "required": m.keyReq},
		},
	}
}

func addBatchDeleteOp(s *openapi.Spec, m entityBuildMeta) {
	batchDeleteBody := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"ids": map[string]any{
				"type":        "array",
				"maxItems":    crud.MaxBatchSize,
				"items":       map[string]any{"type": "string"},
				"description": batchIDsDesc(m.ent),
			},
		},
		"required": []string{"ids"},
	}
	batchDeleteOp := openapi.NewOperation()
	batchDeleteOp.Summary = "Batch delete " + m.entityName + " (atomic)"
	batchDeleteOp.OperationID = "batch_delete_" + m.schemaName
	batchDeleteOp.Tags = []string{m.tagName}
	batchDeleteOp.SetRequestBody("application/json", batchDeleteBody, true)
	batchDeleteOp.AddResponse(200, "All items committed", m.batchRespRef)
	batchDeleteOp.AddResponse(400, batchFailed, m.batchFailed)
	addBodyRefusals(batchDeleteOp, m.errorRef)
	addAuthResponses(batchDeleteOp, m.gated, m.errorRef)
	s.AddPath("DELETE", m.path+"/_batch", *batchDeleteOp)
}

func requestSchema(specSchema map[string]any, fields []schema.Field, st *entity.StatesConfig, scopeSkip []string, update bool, jc crud.JSONCase) map[string]any {
	cp := excludeFieldsByBehavior(specSchema, fields, jc)
	byName := make(map[string]schema.Field, len(fields))
	for _, f := range fields {
		byName[f.Name] = f
	}
	drop := map[string]bool{}
	for _, name := range scopeSkip {
		if f, ok := byName[name]; ok {
			drop[wireKeyOf(f, jc)] = true
		}
	}
	stateKey := ""
	if st != nil && !st.Advisory {
		for _, t := range st.Transitions {
			if t.Stamp == "" {
				continue
			}
			if f, ok := byName[t.Stamp]; ok {
				drop[wireKeyOf(f, jc)] = true
			}
		}
		if f, ok := byName[st.Field]; ok {
			stateKey = wireKeyOf(f, jc)
		}
		if update && stateKey != "" {
			drop[stateKey] = true
		}
	}
	props, ok := cp["properties"].(map[string]any)
	if !ok {
		return cp
	}
	for key := range drop {
		delete(props, key)
	}
	if !update && stateKey != "" {
		if p, ok := props[stateKey].(map[string]any); ok {
			narrowed := make(map[string]any, len(p))
			maps.Copy(narrowed, p)
			narrowed["type"] = openapi.FieldToSchema(byName[st.Field])["type"]
			narrowed["enum"] = st.InitialValues(fields)
			props[stateKey] = narrowed
		}
	}
	if update {
		delete(cp, "required")
	}
	if reqs, ok := cp["required"].([]string); ok {
		kept := make([]string, 0, len(reqs))
		for _, r := range reqs {
			if !drop[r] {
				kept = append(kept, r)
			}
		}
		if len(kept) > 0 {
			cp["required"] = kept
		} else {
			delete(cp, "required")
		}
	}
	return cp
}

var advertisedFilterOps = []struct {
	suffix string
	op     filter.FilterOp
	desc   func(name string) string

	stringSchema bool
}{
	{"", filter.OpEq, func(n string) string { return "Exact match on " + n }, false},
	{"_ne", filter.OpNe, func(n string) string { return n + " not equal (NULL matches neither = nor !=)" }, false},
	{"_gt", filter.OpGt, func(n string) string { return n + " greater than" }, false},
	{"_gte", filter.OpGte, func(n string) string { return n + " greater than or equal" }, false},
	{"_lt", filter.OpLt, func(n string) string { return n + " less than" }, false},
	{"_lte", filter.OpLte, func(n string) string { return n + " less than or equal" }, false},
	{"_like", filter.OpLike, func(n string) string { return n + " contains (LIKE)" }, false},
	{"_in", filter.OpIn, func(n string) string { return n + " in comma-separated list" }, true},
}

func fieldToFilterSchema(f schema.Field) map[string]any {
	switch f.Type {
	case schema.String, schema.Text:
		return map[string]any{"type": "string"}
	case schema.Int:
		return map[string]any{"type": "integer"}
	case schema.Float:
		return map[string]any{"type": "number"}
	case schema.Bool:
		return map[string]any{"type": "boolean"}
	case schema.Enum:
		return map[string]any{"type": "string"}
	default:
		return map[string]any{"type": "string"}
	}
}

func excludeFieldsByBehavior(specSchema map[string]any, fields []schema.Field, jc crud.JSONCase) map[string]any {
	cp := make(map[string]any, len(specSchema))
	maps.Copy(cp, specSchema)

	exclude := make(map[string]bool)
	for _, f := range fields {
		if f.AutoGenerate != schema.AutoNone || f.ReadOnly || f.Hidden {
			exclude[wireKeyOf(f, jc)] = true
		}
	}

	if props, ok := cp["properties"].(map[string]any); ok {
		newProps := make(map[string]any, len(props))
		for k, v := range props {
			if !exclude[k] {
				newProps[k] = v
			}
		}
		cp["properties"] = newProps
	}
	defaulted := make(map[string]bool)
	for _, f := range fields {
		if f.Default != nil {
			defaulted[wireKeyOf(f, jc)] = true
		}
	}
	if reqs, ok := cp["required"].([]string); ok {
		filtered := make([]string, 0, len(reqs))
		for _, r := range reqs {
			if !exclude[r] && !defaulted[r] {
				filtered = append(filtered, r)
			}
		}
		if len(filtered) > 0 {
			cp["required"] = filtered
		} else {
			delete(cp, "required")
		}
	}
	return cp
}

func versionSlug(prefix string) string {
	if prefix == "" {
		return ""
	}
	s := strings.TrimPrefix(prefix, "/")
	return strings.ReplaceAll(s, "/", "_")
}

func wireKeyOf(f schema.Field, jc crud.JSONCase) string {
	if f.WireName != "" {
		return f.WireName
	}
	return columnKey(f.Name, jc)
}

func columnKey(col string, jc crud.JSONCase) string {
	if jc == crud.CaseSnake {
		return col
	}
	return casing.ToCamel(col)
}

func componentName(ent *entity.Entity) string {
	if ent.Version == "" {
		return ent.GetName()
	}
	return ent.GetName() + "_" + versionSlug(ent.Version)
}

func readSchema(reg entity.Registry, ent *entity.Entity, base map[string]any, jc crud.JSONCase, filtered bool, emitted map[*entity.Entity]string) map[string]any {
	if len(ent.Config.Relations) == 0 {
		return base
	}
	props, ok := base["properties"].(map[string]any)
	if !ok {
		return base
	}
	out := maps.Clone(base)
	props = maps.Clone(props)
	out["properties"] = props
	wire := entityWireKeys(ent, jc)
	for _, rel := range reachableRelations(reg, ent, filtered, emitted) {
		key, ok := wire[rel.Name]
		if !ok {
			key = columnKey(rel.Name, jc)
		}
		own, _ := props[key].(map[string]any)
		props[key] = relationSchemaProperty(reg, ent, rel, emitted, own)
	}
	return out
}

func entityWireKeys(ent *entity.Entity, jc crud.JSONCase) map[string]string {
	wire := map[string]string{}
	for _, f := range ent.GetFields() {
		wire[f.Name] = wireKeyOf(f, jc)
	}
	return wire
}

func relationSchemaProperty(reg entity.Registry, ent *entity.Entity, rel entity.Relation, emitted map[*entity.Entity]string, own map[string]any) map[string]any {
	record, targetName := map[string]any{"type": "object"}, ""
	if target, err := entity.ResolveTarget(reg, ent, rel.Entity); err == nil && target != nil {
		if name, ok := emitted[target]; ok {
			record = map[string]any{"$ref": "#/components/schemas/" + name}
			targetName = rel.Entity + " "
		}
	}
	desc := "With ?include=" + rel.Name + ": the related " + targetName + "record"
	if own != nil {
		loaded := map[string]any{
			"anyOf":       []any{own, record, map[string]any{"type": "null"}},
			"description": "The key of the related " + targetName + "record; " + strings.ToLower(desc[:1]) + desc[1:] + " itself, or null when it is not readable.",
		}
		if x, ok := own["x-relation"]; ok {
			loaded["x-relation"] = x
		}
		return loaded
	}
	if rel.Type == entity.RelHasMany || rel.Type == entity.RelManyToMany {
		return map[string]any{"type": "array", "items": record, "description": desc + "s."}
	}
	return map[string]any{"anyOf": []any{record, map[string]any{"type": "null"}}, "description": desc + ", or null when none is readable."}
}

func typeRelationKey(prop map[string]any, reg entity.Registry, ent *entity.Entity, f schema.Field) {
	if prop == nil || f.RawType != "" {
		return
	}
	if !f.Many && entity.RelationHoldsInt(reg, ent, f.Name) {
		prop["type"] = "integer"
		delete(prop, "format")
		return
	}
	target, err := entity.ResolveTarget(reg, ent, f.To)
	if err != nil || target == nil {
		return
	}
	pk, err := target.KeyColumn()
	if err != nil {
		return
	}
	i := slices.IndexFunc(target.GetFields(), func(tf schema.Field) bool { return tf.Name == pk })
	if i < 0 {
		return
	}
	key := target.GetFields()[i]
	if key.Type == schema.UUID || key.Type == schema.Relation {
		return
	}
	prop["type"] = "string"
	delete(prop, "format")
	if format, ok := openapi.FieldToSchema(key)["format"]; ok && !f.Many && key.Type != schema.Text {
		prop["format"] = format
	}
}

func recordKey(ent *entity.Entity, path string, jc crud.JSONCase) (string, map[string]any, []string) {
	cols := ent.KeyColumns()
	props := make(map[string]any, len(cols))
	req := make([]string, 0, len(cols))
	rec := path
	for _, c := range cols {
		w := columnKey(c, jc)
		for _, f := range ent.GetFields() {
			if f.Name == c {
				w = wireKeyOf(f, jc)
			}
		}
		props[w] = map[string]any{"type": "string"}
		req = append(req, w)
		rec += "/:" + w
	}
	if len(cols) == 1 {
		rec = path + "/:id"
	}
	return rec, props, req
}

func batchIDsDesc(ent *entity.Entity) string {
	cols := ent.KeyColumns()
	if len(cols) == 1 {
		return "Record ids."
	}
	return fmt.Sprintf("Record ids. An id joins the record's %s values, each path-escaped, with \"/\".", strings.Join(cols, ", "))
}

func addBodyRefusals(op *openapi.Operation, errorRef map[string]any) {
	op.AddResponse(413, "Request body too large", errorRef)
	op.AddResponse(415, "Content-Type must be application/json", errorRef)
}

func addCustomEndpoints(s *openapi.Spec, ent *entity.Entity, schemaName, tagName, apiPrefix string, components map[string]bool, perms entityOpAccess) (emitted int, gated bool) {
	errorRef := map[string]any{"$ref": "#/components/schemas/Error"}
	for _, endpoint := range ent.Config.Endpoints {
		method := EntityEndpointMethod(endpoint.Method)
		if method == "" || endpoint.Path == "" || !perms.canCustomEndpoint(method, endpoint) {
			continue
		}
		customOp := buildCustomEndpointOp(ent, endpoint, method, schemaName, tagName, apiPrefix, components, errorRef)
		if !endpoint.Public {
			gated = true
		}
		s.AddPath(method, EntityEndpointRoutePath(ent, endpoint.Path, apiPrefix), *customOp)
		emitted++
	}
	return emitted, gated
}

func buildCustomEndpointOp(ent *entity.Entity, endpoint entity.Endpoint, method, schemaName, tagName, apiPrefix string, components map[string]bool, errorRef map[string]any) *openapi.Operation {
	customOp := openapi.NewOperation()
	customOp.Summary = endpoint.Description
	if customOp.Summary == "" {
		customOp.Summary = method + " " + endpoint.Path
	}
	customOp.OperationID = DefaultEndpointToolName(schemaName, method, EntityEndpointPath(ent, endpoint.Path))
	customOp.Tags = []string{tagName}

	path := EntityEndpointRoutePath(ent, endpoint.Path, apiPrefix)
	addCustomEndpointInputs(customOp, endpoint, method, path)
	if !endpoint.Public {
		customOp.AddSecurity("bearerAuth", nil)
		customOp.AddSecurity("cookieAuth", nil)
		customOp.AddResponse(401, "Authentication required", errorRef)
	}
	if !isSafeReadMethod(method) {
		customOp.AddResponse(403, crossSiteForm, errorRef)
	}
	customOp.AddResponse(200, "OK", customEndpointResult(endpoint, components))
	return customOp
}

func addCustomEndpointInputs(op *openapi.Operation, endpoint entity.Endpoint, method, path string) {
	pathParams := map[string]bool{}
	for seg := range strings.SplitSeq(path, "/") {
		if name, _, ok := routepattern.Wildcard(seg); ok {
			pathParams[name] = true
		}
	}
	inQuery := endpoint.SDK && (method == http.MethodGet || method == http.MethodDelete)
	var body []schema.Field
	for _, f := range endpoint.InputSchema {
		if f.Hidden {
			continue
		}
		switch {
		case pathParams[f.Name]:
			op.AddParameter(f.Name, "path", "", true, openapi.FieldToSchema(f))
		case inQuery:
			op.AddParameter(f.Name, "query", "", f.Required, openapi.FieldToSchema(f))
		default:
			body = append(body, f)
		}
	}
	if len(body) > 0 && method != http.MethodGet && method != http.MethodHead {
		op.SetRequestBody("application/json", openapi.FieldsToSchema(body), true)
	}
}

func customEndpointResult(endpoint entity.Endpoint, components map[string]bool) map[string]any {
	name, list := strings.CutPrefix(endpoint.Returns, "[]")
	if len(endpoint.OutputSchema) != 0 || !components[name] {
		return EndpointOutputSchema(endpoint)
	}
	out := map[string]any{"$ref": "#/components/schemas/" + name}
	if list {
		return map[string]any{"type": "array", "items": out}
	}
	return out
}
