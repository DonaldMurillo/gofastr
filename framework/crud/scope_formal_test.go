package crud

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/hook"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type formalOwnerKey struct{}

type formalAccessMode int

const (
	formalAccessNone formalAccessMode = iota
	formalAccessBlankCreate
	formalAccessBlankUpdate
	formalAccessBlankDelete
	formalAccessReadOpenWritesGated
	formalAccessReadAnyoneWritesBlank
)

type formalRoleMode int

const (
	formalRoleNone formalRoleMode = iota
	formalRoleReadOnly
	formalRoleCrossRead
	formalRoleCreateOnly
	formalRoleUpdateOnly
	formalRoleDeleteOnly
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
	formalElevReplacedAway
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

type formalPolicies struct {
	none      *access.RolePolicy
	read      *access.RolePolicy
	crossRead *access.RolePolicy
	create    *access.RolePolicy
	update    *access.RolePolicy
	del       *access.RolePolicy
	wild      *access.RolePolicy
}

func (ep scopeEntityPosture) accessControl() entity.AccessControl {
	switch ep.accessMode {
	case formalAccessBlankCreate:
		return entity.AccessControl{Read: "things:read", Update: "things:update", Delete: "things:delete"}
	case formalAccessBlankUpdate:
		return entity.AccessControl{Read: "things:read", Create: "things:create", Delete: "things:delete"}
	case formalAccessBlankDelete:
		return entity.AccessControl{Read: "things:read", Create: "things:create", Update: "things:update"}
	case formalAccessReadOpenWritesGated:
		return entity.AccessControl{Create: "things:create", Update: "things:update", Delete: "things:delete"}
	case formalAccessReadAnyoneWritesBlank:
		return entity.AccessControl{Read: entity.Anyone, Create: "things:create"}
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

func newPolicyGranting(t *testing.T, role string, perms ...access.Permission) *access.RolePolicy {
	t.Helper()
	p := access.NewRolePolicy()
	for _, perm := range perms {
		if err := p.Grant(role, perm); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

func newFormalPolicies(t *testing.T) formalPolicies {
	t.Helper()
	return formalPolicies{
		none:      access.NewRolePolicy(),
		read:      newPolicyGranting(t, "r", "things:read"),
		crossRead: newPolicyGranting(t, "cr", "things:read_all"),
		create:    newPolicyGranting(t, "c", "things:create"),
		update:    newPolicyGranting(t, "u", "things:update"),
		del:       newPolicyGranting(t, "d", "things:delete"),
		wild:      newPolicyGranting(t, "admin", access.Wildcard),
	}
}

// Note: formalDeciderFunc ignores access.Ref, so this test does not enforce
// crud.scope/decider-asked-per-record.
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

func applyRoleAndDecider(ctx context.Context, role formalRoleMode, dec formalDeciderMode, pol formalPolicies) context.Context {
	switch role {
	case formalRoleReadOnly:
		ctx = access.WithRoles(access.WithPolicy(ctx, pol.read), []string{"r"})
	case formalRoleCrossRead:
		ctx = access.WithRoles(access.WithPolicy(ctx, pol.crossRead), []string{"cr"})
	case formalRoleCreateOnly:
		ctx = access.WithRoles(access.WithPolicy(ctx, pol.create), []string{"c"})
	case formalRoleUpdateOnly:
		ctx = access.WithRoles(access.WithPolicy(ctx, pol.update), []string{"u"})
	case formalRoleDeleteOnly:
		ctx = access.WithRoles(access.WithPolicy(ctx, pol.del), []string{"d"})
	case formalRoleWildcard:
		ctx = access.WithRoles(access.WithPolicy(ctx, pol.wild), []string{"admin"})
	default:
		ctx = access.WithPolicy(ctx, pol.none)
	}
	if dec != formalDeciderNil {
		ctx = access.WithDecider(ctx, formalDeciderFunc(dec))
	}
	return ctx
}

func (cp scopeCallerPosture) context(pol formalPolicies) context.Context {
	ctx := applyRoleAndDecider(context.Background(), cp.role, cp.decider, pol)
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
	case formalElevReplacedAway:
		ctx = WithElevation(WithElevation(ctx, "things"), "other")
	}
	return ctx
}

type expectedOutcome struct {
	status int
	reason i18n.Phrase
}

func roleGrantsOp(role formalRoleMode, op crudOp) bool {
	if role == formalRoleWildcard {
		return true
	}
	switch op {
	case opRead:
		return role == formalRoleReadOnly
	case opCreate:
		return role == formalRoleCreateOnly
	case opUpdate:
		return role == formalRoleUpdateOnly
	case opDelete:
		return role == formalRoleDeleteOnly
	}
	return false
}

func formalAccessDeclared(ac entity.AccessControl) bool {
	return ac.Read != "" || ac.Create != "" || ac.Update != "" || ac.Delete != ""
}

func expectedScopeOutcome(ep scopeEntityPosture, cp scopeCallerPosture, op crudOp) expectedOutcome {
	if ep.ownerField && !cp.hasOwner {
		return expectedOutcome{http.StatusUnauthorized, handler.ReasonAuthenticationRequired}
	}
	if ep.multiTenant && !cp.hasTenant && !cp.allowCrossTenant {
		return expectedOutcome{http.StatusUnauthorized, reasonTenantRequired}
	}
	ac := ep.accessControl()
	if !ep.ownerField && !formalAccessDeclared(ac) && !ep.public && !cp.hasUser {
		return expectedOutcome{http.StatusUnauthorized, handler.ReasonAuthenticationRequired}
	}
	return expectedPermOutcome(ac, cp, op)
}

func expectedPermOutcome(ac entity.AccessControl, cp scopeCallerPosture, op crudOp) expectedOutcome {
	perm := opPerm(ac, op)
	if perm == entity.Anyone {
		return expectedOutcome{}
	}
	blankWrite := perm == "" && op != opRead && formalAccessDeclared(ac)
	if perm == "" && !blankWrite {
		return expectedOutcome{}
	}
	if cp.elev == formalElevThis {
		if cp.decider == formalDeciderDeny {
			return refusedPermOutcome(blankWrite)
		}
		return expectedOutcome{}
	}
	if blankWrite {
		return expectedOutcome{http.StatusForbidden, reasonOpRefused}
	}
	if cp.decider == formalDeciderDeny {
		return expectedOutcome{http.StatusForbidden, handler.ReasonMissingPermission}
	}
	if cp.decider == formalDeciderAllow || roleGrantsOp(cp.role, op) {
		return expectedOutcome{}
	}
	return expectedOutcome{http.StatusForbidden, handler.ReasonMissingPermission}
}

func refusedPermOutcome(blankWrite bool) expectedOutcome {
	if blankWrite {
		return expectedOutcome{http.StatusForbidden, reasonOpRefused}
	}
	return expectedOutcome{http.StatusForbidden, handler.ReasonMissingPermission}
}

func expectedStreamStatus(ep scopeEntityPosture, cp scopeCallerPosture) int {
	if ep.ownerField && !cp.hasOwner {
		return http.StatusUnauthorized
	}
	if !ep.ownerField && !ep.public && !cp.hasUser {
		return http.StatusUnauthorized
	}
	if ep.multiTenant && !cp.hasTenant && !cp.allowCrossTenant {
		return http.StatusUnauthorized
	}
	if p := expectedPermOutcome(ep.accessControl(), cp, opRead); p.status != 0 {
		return p.status
	}
	return http.StatusServiceUnavailable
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
		return ch.CanReadScoped(ctx)
	}
}

func allEntityPostures() []scopeEntityPosture {
	var out []scopeEntityPosture
	modes := []formalAccessMode{
		formalAccessNone,
		formalAccessBlankCreate,
		formalAccessBlankUpdate,
		formalAccessBlankDelete,
		formalAccessReadOpenWritesGated,
		formalAccessReadAnyoneWritesBlank,
	}
	for _, ownerField := range []bool{false, true} {
		for _, multiTenant := range []bool{false, true} {
			for _, pub := range []bool{false, true} {
				for _, am := range modes {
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
	roles := []formalRoleMode{
		formalRoleNone, formalRoleReadOnly, formalRoleCreateOnly,
		formalRoleUpdateOnly, formalRoleDeleteOnly, formalRoleWildcard,
	}
	decs := []formalDeciderMode{formalDeciderNil, formalDeciderAllow, formalDeciderDeny, formalDeciderAbstain}
	elevs := []formalElevMode{formalElevNone, formalElevThis, formalElevOther, formalElevReplacedAway}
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
	want := expectedScopeOutcome(ep, cp, op)
	got := ch.scopeGate(ctx, op, "rec-1")
	var gotOut expectedOutcome
	if got != nil {
		gotOut = expectedOutcome{got.status, got.reason}
	}
	if gotOut != want {
		t.Fatalf("scopeGate(%+v, %+v, op=%d) = %+v, want %+v", ep, cp, op, gotOut, want)
	}
	if canScopedForOp(ch, ctx, op) != (got == nil) {
		t.Fatalf("Can*Scoped disagreed with scopeGate for (%+v, %+v, op=%d)", ep, cp, op)
	}
	if op == opRead && ch.CanReadRecordScoped(ctx, "rec-1") != (got == nil) {
		t.Fatalf("CanReadRecordScoped disagreed with scopeGate for (%+v, %+v)", ep, cp)
	}
}

func checkStreamAndHelpers(t *testing.T, ch *CrudHandler, ep scopeEntityPosture, cp scopeCallerPosture, ctx context.Context) {
	t.Helper()
	wantOwnerErr := ep.ownerField && !cp.hasOwner && !cp.allowCrossOwner
	if (ch.requireOwnerContext(ctx) != nil) != wantOwnerErr {
		t.Fatalf("requireOwnerContext mismatch for (%+v, %+v)", ep, cp)
	}
	wantTenantErr := ep.multiTenant && !cp.hasTenant && !cp.allowCrossTenant
	if (ch.requireTenantContext(ctx) != nil) != wantTenantErr {
		t.Fatalf("requireTenantContext mismatch for (%+v, %+v)", ep, cp)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/things/_events", nil).WithContext(ctx)
	_, ok := ch.requireStream(rec, req)
	if ok || rec.Code != expectedStreamStatus(ep, cp) {
		t.Fatalf("requireStream(%+v, %+v) = (%v, %d), want (false, %d)", ep, cp, ok, rec.Code, expectedStreamStatus(ep, cp))
	}
}

func TestExhaustiveScopeGatePostures(t *testing.T) {
	installFormalOwnerExtractor(t)
	db := sqltest.OpenMemory(t)
	pol := newFormalPolicies(t)
	entities := allEntityPostures()
	callers := allCallerPostures()
	ops := []crudOp{opRead, opCreate, opUpdate, opDelete}

	checked := 0
	for _, ep := range entities {
		ch := ep.handler(db)
		for _, cp := range callers {
			ctx := cp.context(pol)
			for _, op := range ops {
				checkScopeState(t, ch, ep, cp, ctx, op)
				checked++
			}
			checkStreamAndHelpers(t, ch, ep, cp, ctx)
		}
	}
	const wantStates = 48 * 3072 * 4
	if checked != wantStates {
		t.Fatalf("checked %d states, want %d", checked, wantStates)
	}
	checkAllAccessControlShapes(t, db, pol)
}

func checkAllAccessControlShapes(t *testing.T, db *sql.DB, pol formalPolicies) {
	t.Helper()
	readVals := []string{"", entity.Anyone, "things:read"}
	createVals := []string{"", entity.Anyone, "things:create"}
	updateVals := []string{"", entity.Anyone, "things:update"}
	deleteVals := []string{"", entity.Anyone, "things:delete"}
	roles := []formalRoleMode{
		formalRoleNone, formalRoleReadOnly, formalRoleCreateOnly,
		formalRoleUpdateOnly, formalRoleDeleteOnly, formalRoleWildcard,
	}
	decs := []formalDeciderMode{formalDeciderNil, formalDeciderAllow, formalDeciderDeny, formalDeciderAbstain}
	elevs := []formalElevMode{formalElevNone, formalElevThis, formalElevOther, formalElevReplacedAway}
	ops := []crudOp{opRead, opCreate, opUpdate, opDelete}

	checked := 0
	for _, rPerm := range readVals {
		for _, cPerm := range createVals {
			for _, uPerm := range updateVals {
				for _, dPerm := range deleteVals {
					ac := entity.AccessControl{Read: rPerm, Create: cPerm, Update: uPerm, Delete: dPerm}
					checked += checkOneAccessShape(t, db, pol, ac, roles, decs, elevs, ops)
				}
			}
		}
	}
	const wantAccessStates = 81 * 2 * 6 * 4 * 4 * 4
	if checked != wantAccessStates {
		t.Fatalf("checked %d access control states, want %d", checked, wantAccessStates)
	}
}

func checkOneAccessShape(
	t *testing.T, db *sql.DB, pol formalPolicies, ac entity.AccessControl,
	roles []formalRoleMode, decs []formalDeciderMode, elevs []formalElevMode, ops []crudOp,
) int {
	t.Helper()
	n := 0
	for _, pub := range []bool{false, true} {
		cfg := entity.EntityConfig{
			Fields:   []schema.Field{{Name: "title", Type: schema.String}},
			Scope:    &entity.ScopeConfig{},
			Exposure: &entity.ExposureConfig{CRUD: new(true), Public: pub, Access: ac},
		}.WithTimestamps(false)
		ent := entity.Define("things", cfg)
		ent.SetDB(db)
		ch := NewCrudHandler(ent, db)
		n += checkAccessShapeCallers(t, ch, ac, pol, pub, roles, decs, elevs, ops)
	}
	return n
}

func checkAccessShapeCallers(
	t *testing.T, ch *CrudHandler, ac entity.AccessControl, pol formalPolicies, pub bool,
	roles []formalRoleMode, decs []formalDeciderMode, elevs []formalElevMode, ops []crudOp,
) int {
	t.Helper()
	n := 0
	for _, role := range roles {
		for _, dec := range decs {
			for _, elev := range elevs {
				cp := scopeCallerPosture{hasUser: pub, role: role, decider: dec, elev: elev}
				n += checkAccessOps(t, ch, ac, pub, cp, cp.context(pol), ops)
			}
		}
	}
	return n
}

func checkAccessOps(t *testing.T, ch *CrudHandler, ac entity.AccessControl, pub bool, cp scopeCallerPosture, ctx context.Context, ops []crudOp) int {
	t.Helper()
	for _, op := range ops {
		want := expectedPermOutcome(ac, cp, op)
		if !formalAccessDeclared(ac) && !pub && !cp.hasUser {
			want = expectedOutcome{http.StatusUnauthorized, handler.ReasonAuthenticationRequired}
		}
		got := ch.scopeGate(ctx, op, "rec-1")
		var gotOut expectedOutcome
		if got != nil {
			gotOut = expectedOutcome{got.status, got.reason}
		}
		if gotOut != want {
			t.Fatalf("access(%+v, pub=%v, role=%d, dec=%d, elev=%d, op=%d) = %+v, want %+v",
				ac, pub, cp.role, cp.decider, cp.elev, op, gotOut, want)
		}
	}
	return len(ops)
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
	roles := []formalRoleMode{formalRoleNone, formalRoleReadOnly, formalRoleCrossRead, formalRoleWildcard}
	decs := []formalDeciderMode{formalDeciderNil, formalDeciderAllow, formalDeciderDeny, formalDeciderAbstain}
	elevs := []formalElevMode{formalElevNone, formalElevThis}
	for _, r := range roles {
		for _, d := range decs {
			for _, e := range elevs {
				for _, brokered := range []bool{false, true} {
					dst = append(dst, crossOwnerState{ownerField, crossPerm, hasOwner, allowCross, r, d, e, brokered})
				}
			}
		}
	}
	return dst
}

func checkOwnerBuilderArgs(t *testing.T, label string, s crossOwnerState, sqlStr string, args []any, wantBound bool, wantPH string) {
	t.Helper()
	gotBound := slices.Contains(args, any("u1"))
	if gotBound != wantBound {
		t.Fatalf("%s(%+v) bound u1=%v (sql=%q args=%v), want %v", label, s, gotBound, sqlStr, args, wantBound)
	}
	if wantBound {
		_, after, hasWhere := strings.Cut(sqlStr, "WHERE ")
		if !hasWhere || after != "(user_id = "+wantPH+")" {
			t.Fatalf("%s(%+v) unexpected owner predicate sql=%q, want %q", label, s, sqlStr, "(user_id = "+wantPH+")")
		}
		return
	}
	if strings.Contains(sqlStr, "WHERE ") {
		t.Fatalf("%s(%+v) unexpected WHERE clause sql=%q", label, s, sqlStr)
	}
}

func checkCrossOwnerState(t *testing.T, db *sql.DB, s crossOwnerState, pol formalPolicies) {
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

	ctx := applyRoleAndDecider(context.Background(), s.role, s.decider, pol)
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

	canRes := s.decider != formalDeciderDeny && (s.decider == formalDeciderAllow || s.role == formalRoleCrossRead || s.role == formalRoleWildcard)
	wantGranted := s.crossPerm && !s.brokered && canRes
	if got := ch.crossOwnerReadGranted(ctx); got != wantGranted {
		t.Fatalf("crossOwnerReadGranted(%+v) = %v, want %v", s, got, wantGranted)
	}

	req := httptest.NewRequest(http.MethodGet, "/things", nil).WithContext(ctx)
	wantReadBound := s.ownerField && s.hasOwner && !s.allowCrossOwner && !wantGranted
	wantWriteBound := s.ownerField && s.hasOwner && !s.allowCrossOwner

	qb := query.Select("id").From("things")
	ch.ApplyOwnerScope(qb, req)
	sqlStr, args := qb.Build()
	checkOwnerBuilderArgs(t, "ApplyOwnerScope", s, sqlStr, args, wantReadBound, "$1")

	cb := query.Count("things")
	ch.ApplyOwnerScopeCount(cb, req)
	sqlStr, args = cb.Build()
	checkOwnerBuilderArgs(t, "ApplyOwnerScopeCount", s, sqlStr, args, wantReadBound, "$1")

	ub := query.Update("things").Set("user_id", "other")
	ch.ApplyOwnerScopeUpdate(ub, req)
	sqlStr, args = ub.Build()
	checkOwnerBuilderArgs(t, "ApplyOwnerScopeUpdate", s, sqlStr, args, wantWriteBound, "$2")

	delb := query.Delete("things")
	ch.ApplyOwnerScopeDelete(delb, req)
	sqlStr, args = delb.Build()
	checkOwnerBuilderArgs(t, "ApplyOwnerScopeDelete", s, sqlStr, args, wantWriteBound, "$1")

	checkEagerOwnerFilter(t, ctx, ent, s, wantGranted)
	checkEventReadableCrossOwner(t, ch, ctx, s, wantGranted)
	checkBeforeScopeHiddenCrossOwner(t, ch, ctx, req, s)
}

func checkBeforeScopeHiddenCrossOwner(t *testing.T, ch *CrudHandler, ctx context.Context, req *http.Request, s crossOwnerState) {
	t.Helper()
	reg := hook.NewHookRegistry()
	reg.RegisterHook(hook.BeforeUpdate, func(context.Context, any) error { return nil })
	ch.Hooks = reg
	wantHidden := s.ownerField && s.hasOwner && !s.allowCrossOwner
	err := ch.refuseHiddenTarget(ctx, req, "r-foreign", targetLive, hook.BeforeUpdate)
	if (err != nil) != wantHidden {
		t.Fatalf("refuseHiddenTarget(%+v) err=%v, wantHidden=%v", s, err, wantHidden)
	}
}

func checkEventReadableCrossOwner(t *testing.T, ch *CrudHandler, ctx context.Context, s crossOwnerState, wantGranted bool) {
	t.Helper()
	evCtx := handler.SetUser(ctx, map[string]any{"id": "u1"})
	foreign := map[string]any{eventKeyOwnerID: "u2", eventKeyRecord: map[string]any{"id": "rec-1"}}
	want := (!s.ownerField || s.hasOwner) && (!s.ownerField || s.allowCrossOwner || wantGranted)
	if got := ch.eventReadable(evCtx, foreign); got != want {
		t.Fatalf("eventReadable(%+v) = %v, want %v", s, got, want)
	}
}

func checkEagerOwnerFilter(t *testing.T, ctx context.Context, ent *entity.Entity, s crossOwnerState, wantGranted bool) {
	t.Helper()
	f, applied := eagerOwnerFilter(ctx, ent)
	if !s.ownerField || s.allowCrossOwner || wantGranted {
		if applied {
			t.Fatalf("eagerOwnerFilter(%+v) applied unexpectedly: %+v", s, f)
		}
		return
	}
	if !applied {
		t.Fatalf("eagerOwnerFilter(%+v) did not apply", s)
	}
	if s.hasOwner {
		if f.Op != filter.OpEq || f.Value != "u1" {
			t.Fatalf("eagerOwnerFilter(%+v) = %+v, want OpEq u1", s, f)
		}
		return
	}
	if f.Op != readOpFailClosed {
		t.Fatalf("eagerOwnerFilter(%+v) = %+v, want readOpFailClosed", s, f)
	}
}

func TestExhaustiveCrossOwnerRead(t *testing.T) {
	installFormalOwnerExtractor(t)
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE things (id TEXT PRIMARY KEY, user_id TEXT); INSERT INTO things (id, user_id) VALUES ('r-foreign', 'u2')`); err != nil {
		t.Fatal(err)
	}
	pol := newFormalPolicies(t)
	states := allCrossOwnerStates()
	for _, s := range states {
		checkCrossOwnerState(t, db, s, pol)
	}
	const wantStates = 768
	if len(states) != wantStates {
		t.Fatalf("checked %d cross-owner states, want %d", len(states), wantStates)
	}
}
