package crud

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type formalOwnerKey struct{}

type formalAccessMode int

const (
	formalAccessNone formalAccessMode = iota
	formalAccessReadOpenWritesGated
	formalAccessReadAnyoneWritesBlank
	formalAccessAllGated
)

type formalRoleMode int

const (
	formalRoleNone formalRoleMode = iota
	formalRoleExact
	formalRoleWildcard
)

type formalDeciderMode int

const (
	formalDeciderNil formalDeciderMode = iota
	formalDeciderAllow
	formalDeciderDeny
	formalDeciderAbstain
)

type formalElevMode int

const (
	formalElevNone formalElevMode = iota
	formalElevThis
	formalElevOther
)

type scopeEntityPosture struct {
	ownerField  bool
	multiTenant bool
	public      bool
	accessMode  formalAccessMode
}

type scopeCallerPosture struct {
	hasOwner         bool
	allowCrossOwner  bool
	hasTenant        bool
	allowCrossTenant bool
	hasUser          bool
	role             formalRoleMode
	decider          formalDeciderMode
	elev             formalElevMode
}

func (ep scopeEntityPosture) accessControl() entity.AccessControl {
	switch ep.accessMode {
	case formalAccessReadOpenWritesGated:
		return entity.AccessControl{Create: "things:create", Update: "things:update", Delete: "things:delete"}
	case formalAccessReadAnyoneWritesBlank:
		return entity.AccessControl{Read: entity.Anyone, Create: "things:create"}
	case formalAccessAllGated:
		return entity.AccessControl{Read: "things:read", Create: "things:create", Update: "things:update", Delete: "things:delete"}
	default:
		return entity.AccessControl{}
	}
}

func (ep scopeEntityPosture) handler(db *sql.DB) *CrudHandler {
	cfg := entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "title", Type: schema.String},
			{Name: "user_id", Type: schema.String},
			{Name: "tenant_id", Type: schema.String},
		},
		Scope: &entity.ScopeConfig{},
		Exposure: &entity.ExposureConfig{
			CRUD:   new(true),
			Public: ep.public,
			Access: ep.accessControl(),
		},
	}.WithTimestamps(false)
	if ep.ownerField {
		cfg.Scope.OwnerField = "user_id"
	}
	if ep.multiTenant {
		cfg.Scope.MultiTenant = true
	}
	ent := entity.Define("things", cfg)
	ent.SetDB(db)
	return NewCrudHandler(ent, db)
}

func newFormalPolicies(t *testing.T) (exact, wild *access.RolePolicy) {
	t.Helper()
	exact = access.NewRolePolicy()
	for _, perm := range []access.Permission{"things:read", "things:create", "things:update", "things:delete", "things:read_all"} {
		if err := exact.Grant("member", perm); err != nil {
			t.Fatal(err)
		}
	}
	wild = access.NewRolePolicy()
	if err := wild.Grant("admin", access.Wildcard); err != nil {
		t.Fatal(err)
	}
	return exact, wild
}

func applyRoleAndDecider(ctx context.Context, role formalRoleMode, dec formalDeciderMode, exact, wild *access.RolePolicy) context.Context {
	switch role {
	case formalRoleExact:
		ctx = access.WithRoles(access.WithPolicy(ctx, exact), []string{"member"})
	case formalRoleWildcard:
		ctx = access.WithRoles(access.WithPolicy(ctx, wild), []string{"admin"})
	default:
		ctx = access.WithPolicy(ctx, exact)
	}
	if dec != formalDeciderNil {
		ctx = access.WithDecider(ctx, formalDeciderFunc(dec))
	}
	return ctx
}

func formalDeciderFunc(mode formalDeciderMode) access.Decider {
	return func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		switch mode {
		case formalDeciderAllow:
			return access.DecisionAllow
		case formalDeciderDeny:
			return access.DecisionDeny
		default:
			return access.DecisionAbstain
		}
	}
}

func (cp scopeCallerPosture) context(exact, wild *access.RolePolicy) context.Context {
	ctx := applyRoleAndDecider(context.Background(), cp.role, cp.decider, exact, wild)
	if cp.hasOwner {
		ctx = context.WithValue(ctx, formalOwnerKey{}, "u1")
	}
	if cp.allowCrossOwner {
		ctx = owner.AllowCrossOwner(ctx)
	}
	if cp.hasTenant {
		ctx = tenant.SetTenantID(ctx, "t1")
	}
	if cp.allowCrossTenant {
		ctx = tenant.AllowCrossTenant(ctx)
	}
	if cp.hasUser {
		ctx = handler.SetUser(ctx, map[string]any{"id": "u1"})
	}
	switch cp.elev {
	case formalElevThis:
		ctx = WithElevation(ctx, "things")
	case formalElevOther:
		ctx = WithElevation(ctx, "other")
	}
	return ctx
}

func expectedScopeStatus(ep scopeEntityPosture, cp scopeCallerPosture, op crudOp) int {
	if ep.ownerField && !cp.hasOwner {
		return http.StatusUnauthorized
	}
	if ep.multiTenant && !cp.hasTenant && !cp.allowCrossTenant {
		return http.StatusUnauthorized
	}
	ac := ep.accessControl()
	if !ep.ownerField && !ac.Declared() && !ep.public && !cp.hasUser {
		return http.StatusUnauthorized
	}
	return expectedPermStatus(ac, cp, op)
}

func expectedPermStatus(ac entity.AccessControl, cp scopeCallerPosture, op crudOp) int {
	perm := opPerm(ac, op)
	if perm == entity.Anyone {
		return 0
	}
	blankWrite := perm == "" && op != opRead && ac.Declared()
	if perm == "" && !blankWrite {
		return 0
	}
	if cp.elev == formalElevThis {
		if cp.decider == formalDeciderDeny {
			return http.StatusForbidden
		}
		return 0
	}
	if blankWrite || cp.decider == formalDeciderDeny {
		return http.StatusForbidden
	}
	if cp.decider == formalDeciderAllow || cp.role != formalRoleNone {
		return 0
	}
	return http.StatusForbidden
}

func opPerm(ac entity.AccessControl, op crudOp) string {
	switch op {
	case opCreate:
		return ac.Create
	case opUpdate:
		return ac.Update
	case opDelete:
		return ac.Delete
	default:
		return ac.Read
	}
}

func canScopedForOp(ch *CrudHandler, ctx context.Context, op crudOp) bool {
	switch op {
	case opCreate:
		return ch.CanCreateScoped(ctx)
	case opUpdate:
		return ch.CanUpdateRecordScoped(ctx, "rec-1")
	case opDelete:
		return ch.CanDeleteRecordScoped(ctx, "rec-1")
	default:
		return ch.CanReadRecordScoped(ctx, "rec-1")
	}
}

func allEntityPostures() []scopeEntityPosture {
	var out []scopeEntityPosture
	for _, ownerField := range []bool{false, true} {
		for _, multiTenant := range []bool{false, true} {
			for _, pub := range []bool{false, true} {
				for _, am := range []formalAccessMode{
					formalAccessNone,
					formalAccessReadOpenWritesGated,
					formalAccessReadAnyoneWritesBlank,
					formalAccessAllGated,
				} {
					out = append(out, scopeEntityPosture{ownerField, multiTenant, pub, am})
				}
			}
		}
	}
	return out
}

func allCallerPostures() []scopeCallerPosture {
	var out []scopeCallerPosture
	bools := []bool{false, true}
	roles := []formalRoleMode{formalRoleNone, formalRoleExact, formalRoleWildcard}
	decs := []formalDeciderMode{formalDeciderNil, formalDeciderAllow, formalDeciderDeny, formalDeciderAbstain}
	elevs := []formalElevMode{formalElevNone, formalElevThis, formalElevOther}
	for _, hasOwner := range bools {
		for _, crossOwner := range bools {
			for _, hasTenant := range bools {
				for _, crossTenant := range bools {
					for _, hasUser := range bools {
						out = appendCallerCombos(out, hasOwner, crossOwner, hasTenant, crossTenant, hasUser, roles, decs, elevs)
					}
				}
			}
		}
	}
	return out
}

func appendCallerCombos(
	dst []scopeCallerPosture,
	hasOwner, crossOwner, hasTenant, crossTenant, hasUser bool,
	roles []formalRoleMode, decs []formalDeciderMode, elevs []formalElevMode,
) []scopeCallerPosture {
	for _, r := range roles {
		for _, d := range decs {
			for _, e := range elevs {
				dst = append(dst, scopeCallerPosture{hasOwner, crossOwner, hasTenant, crossTenant, hasUser, r, d, e})
			}
		}
	}
	return dst
}

func installFormalOwnerExtractor(t *testing.T) {
	t.Helper()
	prev := owner.GetExtractor()
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		v, ok := ctx.Value(formalOwnerKey{}).(string)
		return v, ok && v != ""
	})
	t.Cleanup(func() { owner.SetExtractor(prev) })
}

func checkScopeState(t *testing.T, ch *CrudHandler, ep scopeEntityPosture, cp scopeCallerPosture, ctx context.Context, op crudOp) {
	t.Helper()
	wantStatus := expectedScopeStatus(ep, cp, op)
	got := ch.scopeGate(ctx, op, "rec-1")
	gotStatus := 0
	if got != nil {
		gotStatus = got.status
	}
	if gotStatus != wantStatus {
		t.Fatalf("scopeGate(%+v, %+v, op=%d) status=%d, want %d", ep, cp, op, gotStatus, wantStatus)
	}
	if canScopedForOp(ch, ctx, op) != (got == nil) {
		t.Fatalf("Can*Scoped disagreed with scopeGate for (%+v, %+v, op=%d)", ep, cp, op)
	}
	wantOwnerErr := ep.ownerField && !cp.hasOwner && !cp.allowCrossOwner
	if (ch.requireOwnerContext(ctx) != nil) != wantOwnerErr {
		t.Fatalf("requireOwnerContext mismatch for (%+v, %+v)", ep, cp)
	}
	wantTenantErr := ep.multiTenant && !cp.hasTenant && !cp.allowCrossTenant
	if (ch.requireTenantContext(ctx) != nil) != wantTenantErr {
		t.Fatalf("requireTenantContext mismatch for (%+v, %+v)", ep, cp)
	}
}

func TestExhaustiveScopeGatePostures(t *testing.T) {
	installFormalOwnerExtractor(t)
	db := sqltest.OpenMemory(t)
	exact, wild := newFormalPolicies(t)
	entities := allEntityPostures()
	callers := allCallerPostures()
	ops := []crudOp{opRead, opCreate, opUpdate, opDelete}

	checked := 0
	for _, ep := range entities {
		ch := ep.handler(db)
		for _, cp := range callers {
			ctx := cp.context(exact, wild)
			for _, op := range ops {
				checkScopeState(t, ch, ep, cp, ctx, op)
				checked++
			}
		}
	}
	if checked != len(entities)*len(callers)*len(ops) {
		t.Fatalf("checked %d states, want %d", checked, len(entities)*len(callers)*len(ops))
	}
}

type crossOwnerState struct {
	ownerField      bool
	crossPerm       bool
	hasOwner        bool
	allowCrossOwner bool
	role            formalRoleMode
	decider         formalDeciderMode
	elev            formalElevMode
	brokered        bool
	isRead          bool
}

func allCrossOwnerStates() []crossOwnerState {
	var out []crossOwnerState
	bools := []bool{false, true}
	for _, ownerField := range bools {
		for _, crossPerm := range bools {
			if crossPerm && !ownerField {
				continue
			}
			for _, hasOwner := range bools {
				for _, allowCross := range bools {
					out = appendCrossOwnerCombos(out, ownerField, crossPerm, hasOwner, allowCross)
				}
			}
		}
	}
	return out
}

func appendCrossOwnerCombos(dst []crossOwnerState, ownerField, crossPerm, hasOwner, allowCross bool) []crossOwnerState {
	roles := []formalRoleMode{formalRoleNone, formalRoleExact, formalRoleWildcard}
	decs := []formalDeciderMode{formalDeciderNil, formalDeciderAllow, formalDeciderDeny, formalDeciderAbstain}
	elevs := []formalElevMode{formalElevNone, formalElevThis}
	for _, r := range roles {
		for _, d := range decs {
			for _, e := range elevs {
				for _, brokered := range []bool{false, true} {
					for _, isRead := range []bool{false, true} {
						dst = append(dst, crossOwnerState{ownerField, crossPerm, hasOwner, allowCross, r, d, e, brokered, isRead})
					}
				}
			}
		}
	}
	return dst
}

func checkCrossOwnerState(t *testing.T, db *sql.DB, s crossOwnerState, exact, wild *access.RolePolicy) {
	t.Helper()
	cfg := entity.EntityConfig{
		Fields: []schema.Field{{Name: "user_id", Type: schema.String}},
		Scope:  &entity.ScopeConfig{},
	}.WithTimestamps(false)
	if s.ownerField {
		cfg.Scope.OwnerField = "user_id"
	}
	if s.crossPerm {
		cfg.Scope.CrossOwnerRead = "things:read_all"
	}
	ent := entity.Define("things", cfg)
	ent.SetDB(db)
	ch := NewCrudHandler(ent, db)

	ctx := applyRoleAndDecider(context.Background(), s.role, s.decider, exact, wild)
	if s.hasOwner {
		ctx = context.WithValue(ctx, formalOwnerKey{}, "u1")
	}
	if s.allowCrossOwner {
		ctx = owner.AllowCrossOwner(ctx)
	}
	if s.elev == formalElevThis {
		ctx = WithElevation(ctx, "things")
	}
	if s.brokered {
		ctx = WithBrokeredCall(ctx)
	}

	canRes := s.decider != formalDeciderDeny && (s.decider == formalDeciderAllow || s.role != formalRoleNone)
	wantGranted := s.crossPerm && !s.brokered && canRes
	if got := ch.crossOwnerReadGranted(ctx); got != wantGranted {
		t.Fatalf("crossOwnerReadGranted(%+v) = %v, want %v", s, got, wantGranted)
	}

	req := httptest.NewRequest(http.MethodGet, "/things", nil).WithContext(ctx)
	wantScoped := s.ownerField && s.hasOwner && !s.allowCrossOwner && !(s.isRead && wantGranted)
	var sqlText string
	if s.isRead {
		qb := query.Select("id").From("things")
		ch.ApplyOwnerScope(qb, req)
		sqlText, _ = qb.Build()
	} else {
		ub := query.Update("things").Set("user_id", "u1")
		ch.ApplyOwnerScopeUpdate(ub, req)
		sqlText, _ = ub.Build()
	}
	hasWhere := strings.Contains(sqlText, "WHERE")
	if hasWhere != wantScoped {
		t.Fatalf("ApplyOwnerScope(%+v) hasWhere=%v, want %v (sql=%q)", s, hasWhere, wantScoped, sqlText)
	}
}

func TestExhaustiveCrossOwnerRead(t *testing.T) {
	installFormalOwnerExtractor(t)
	db := sqltest.OpenMemory(t)
	exact, wild := newFormalPolicies(t)
	for _, s := range allCrossOwnerStates() {
		checkCrossOwnerState(t, db, s, exact, wild)
	}
}
