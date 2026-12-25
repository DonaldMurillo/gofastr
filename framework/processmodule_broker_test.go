package framework

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/internal/pmtestkit"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// The broker fixtures live in pmtestkit, shared with processmoduletest.
var (
	brokerSetupDB = pmtestkit.OpenDB
	brokerSeedRow = pmtestkit.SeedRow
	brokerEntity  = pmtestkit.Entity
)

func newCrudBrokerEnv(t *testing.T, name, table string, configure func(*entity.EntityConfig), policy *access.RolePolicy, rolesFor func(string) []string) (*Broker, *access.RolePolicy) {
	t.Helper()
	pmtestkit.InstallOwnerExtractor(t)
	db := brokerSetupDB(t, `CREATE TABLE `+table+` (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, subject TEXT)`)
	ent := brokerEntity(name, table, configure)
	ent.SetDB(db)
	reg := brokerRegistry(ent)
	if policy == nil {
		policy = access.NewRolePolicy()
	}
	return NewBroker(pmtestkit.CrudRoutes(db, reg, policy, rolesFor, ent), reg, nil, "", WithBrokerPolicy(policy)), policy
}

func brokerMint(t *testing.T, b *Broker, policy *access.RolePolicy, sid string, roles []string) (string, func()) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/proxy/"+sid, nil)
	ctx := req.Context()
	if policy != nil {
		ctx = access.WithPolicy(ctx, policy)
	}
	if sid != "" {
		req.Header.Set("Cookie", "sid="+sid)
		ctx = handler.SetUser(ctx, &pmtestkit.User{ID: sid})
	}
	if len(roles) > 0 {
		ctx = access.WithRoles(ctx, roles)
	}
	return b.MintDelegation(req.WithContext(ctx), 1)
}

func queryEntity(t *testing.T, b *Broker, mod string, grants []access.Permission, params moduleproto.EntityQueryParams) (any, error) {
	t.Helper()
	return callReverse(t, b.entityQueryHandler(ModuleGrantView{Name: mod, Grants: grants}), params)
}

func queryDelegated(t *testing.T, b *Broker, mod string, grant access.Permission, entName, handle string) (any, error) {
	t.Helper()
	return queryEntity(t, b, mod, []access.Permission{grant}, moduleproto.EntityQueryParams{Entity: entName, Caller: moduleproto.CallerRef{Delegation: handle}})
}

func assertDeniedQuery(t *testing.T, reg *Registry, grants []access.Permission, params moduleproto.EntityQueryParams) {
	t.Helper()
	var hit atomic.Bool
	_, err := queryEntity(t, NewBroker(fakeSuccessRouter(&hit), reg, nil, ""), "m", grants, params)
	wantDenied(t, err)
	wantNotHit(t, &hit)
}

func TestBrokerGrantScopeMatchDenies(t *testing.T) {
	assertDeniedQuery(t, brokerRegistry(brokerEntity("articles", "articles", nil)), []access.Permission{"articles:write"}, moduleproto.EntityQueryParams{Entity: "articles"})
}

func TestBrokerIgnoresChildCapability(t *testing.T) {
	assertDeniedQuery(t, brokerRegistry(brokerEntity("articles", "articles", nil)), []access.Permission{"unrelated:read"}, moduleproto.EntityQueryParams{Entity: "articles"})
}

// TestBrokerStripsCrossOwnerRead: a module CANNOT obtain CrossOwnerRead by riding a delegated caller.
func TestBrokerStripsCrossOwnerRead(t *testing.T) {
	reg := brokerRegistry(brokerEntity("tix", "tix", func(c *entity.EntityConfig) {
		if c.Scope == nil {
			c.Scope = &entity.ScopeConfig{}
		}
		c.Scope.CrossOwnerRead = "tix:read:all"
	}))
	policy := access.NewRolePolicy()
	must(t, policy.Grant("staff", "tix:read", "tix:read:all"))
	var hit atomic.Bool
	b := NewBroker(fakeSuccessRouter(&hit), reg, nil, "")
	handle, release := brokerMint(t, b, policy, "staff-user", []string{"staff"})
	defer release()
	_, err := queryDelegated(t, b, "m", "tix:read", "tix", handle)
	wantErr(t, err)
	we := moduleproto.AsError(err)
	checkFalsef(t, we == nil || !strings.Contains(we.Message, "CrossOwnerRead"), "denial must name CrossOwnerRead, got: %v", err)
	wantNotHit(t, &hit)
}

func TestBrokerEntityOutsideGrantDenies(t *testing.T) {
	assertDeniedQuery(t, brokerRegistry(brokerEntity("articles", "articles", nil), brokerEntity("secrets", "secrets", nil)),
		[]access.Permission{"articles:*"}, moduleproto.EntityQueryParams{Entity: "secrets"})
}

func TestBrokerUnknownEntityDenies(t *testing.T) {
	assertDeniedQuery(t, brokerRegistry(brokerEntity("articles", "articles", nil)),
		[]access.Permission{"*:read"}, moduleproto.EntityQueryParams{Entity: "nope"})
}

func TestBrokerUnknownHandleDenies(t *testing.T) {
	assertDeniedQuery(t, brokerRegistry(brokerEntity("articles", "articles", nil)),
		[]access.Permission{"articles:read"}, moduleproto.EntityQueryParams{Entity: "articles", Caller: moduleproto.CallerRef{Delegation: "deadbeef-not-a-real-handle"}})
}

func TestBrokerReleasedHandleDenies(t *testing.T) {
	var hit atomic.Bool
	b := NewBroker(fakeSuccessRouter(&hit), brokerRegistry(brokerEntity("articles", "articles", nil)), nil, "")
	handle, release := brokerMint(t, b, access.NewRolePolicy(), "alice", []string{"x"})
	release()
	wantDenied(t, err2(queryDelegated(t, b, "m", "articles:read", "articles", handle)))
	wantNotHit(t, &hit)
}

func TestBrokerExpiredHandleDenies(t *testing.T) {
	var hit atomic.Bool
	now := time.Now()
	b := NewBroker(fakeSuccessRouter(&hit), brokerRegistry(brokerEntity("articles", "articles", nil)), nil, "", WithBrokerHandleTTL(time.Minute), WithBrokerClock(func() time.Time { return now }))
	handle, release := brokerMint(t, b, access.NewRolePolicy(), "alice", []string{"x"})
	defer release()
	b.now = func() time.Time { return now.Add(2 * time.Minute) }
	wantDenied(t, err2(queryDelegated(t, b, "m", "articles:read", "articles", handle)))
	wantNotHit(t, &hit)
}

func TestBrokerCallerAuthorityDenies(t *testing.T) {
	policy := access.NewRolePolicy()
	must(t, policy.Grant("member", access.Permission("other:read")))
	b, _ := newCrudBrokerEnv(t, "logs", "logs", func(c *entity.EntityConfig) { c.Exposure.Access.Read = "logs:read" }, policy, func(string) []string { return []string{"member"} })
	handle, release := brokerMint(t, b, policy, "alice", []string{"member"})
	defer release()
	wantDenied(t, err2(queryDelegated(t, b, "m", "logs:read", "logs", handle)))
}

func TestBrokerAmbientOwnerScopedDenies(t *testing.T) {
	policy := access.NewRolePolicy()
	must(t, policy.Grant("module/m", "logs:read"))
	b, _ := newCrudBrokerEnv(t, "logs", "logs", nil, policy, nil)
	wantDenied(t, err2(queryDelegated(t, b, "m", "logs:read", "logs", "")))
}

func TestBrokerDelegatedReadSucceeds(t *testing.T) {
	policy := access.NewRolePolicy()
	must(t, policy.Grant("owner", "logs:read"))
	b, _ := newCrudBrokerEnv(t, "logs", "logs", func(c *entity.EntityConfig) { c.Exposure.Access.Read = "logs:read" }, policy, func(string) []string { return []string{"owner"} })
	logsEnt, err := b.entities.Get("logs")
	must(t, err)
	brokerSeedRow(t, logsEnt.DB, "logs", "l-a", "alice", "Alpha")
	brokerSeedRow(t, logsEnt.DB, "logs", "l-b", "bob", "Beta")
	handle, release := brokerMint(t, b, policy, "alice", []string{"owner"})
	defer release()
	res, err := queryDelegated(t, b, "m", "logs:read", "logs", handle)
	wantOK(t, err)
	qr, ok := res.(moduleproto.EntityQueryResult)
	wantTruef(t, ok, "result type %T", res)
	checkEq(t, qr.Total, 1)
	checkContains(t, string(qr.Rows), "Alpha")
	checkNotContains(t, string(qr.Rows), "Beta")
}

func TestBrokerFilterKeepsBigIntegers(t *testing.T) {
	reg := brokerRegistry(brokerEntity("tix", "tix", func(c *entity.EntityConfig) {
		c.Fields = append(c.Fields, schema.Field{Name: "n", Type: schema.Int}, schema.Field{Name: "m", Type: schema.Int})
	}))
	var query atomic.Value
	rec := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query.Store(r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[],"total":0}`))
	})
	b := NewBroker(rec, reg, nil, "")
	handle, release := brokerMint(t, b, nil, "alice", nil)
	defer release()
	wantOK(t, err2(queryEntity(t, b, "m", []access.Permission{"tix:read"}, moduleproto.EntityQueryParams{
		Entity: "tix", Filter: json.RawMessage(`{"n":9007199254740993,"m":1234567,"m_gt":3}`), Caller: moduleproto.CallerRef{Delegation: handle},
	})))
	got, _ := query.Load().(string)
	wantEq(t, got, "m=1234567&m_gt=3&n=9007199254740993")
}

func emitTestEvent(t *testing.T, topic, payload string) event.Event {
	t.Helper()
	bus, received := event.NewEventBus(), make(chan event.Event, 1)
	bus.On(topic, func(_ context.Context, e event.Event) error { received <- e; return nil })
	b := NewBroker(nil, nil, bus, "")
	wantOK(t, err2(callReverse(t, b.eventHandler(ModuleGrantView{Name: "m", Grants: []access.Permission{access.Permission(topic + ":emit")}}),
		moduleproto.EventEmitParams{Topic: topic, Payload: json.RawMessage(payload)})))
	select {
	case ev := <-received:
		return ev
	case <-time.After(time.Second):
		t.Fatal("event not delivered to bus within 1s")
		return event.Event{}
	}
}

func TestBrokerEventKeepsBigIntegers(t *testing.T) {
	ev := emitTestEvent(t, "alerts.fired", `{"id":9007199254740993,"n":3}`)
	wantEq(t, string(mustMarshalJSON(t, ev.Data)), `{"id":9007199254740993,"n":3}`)
}

func TestBrokerSearchOutsideGrantDenies(t *testing.T) {
	wantDenied(t, err2(callReverse(t, NewBroker(nil, nil, nil, "").searchHandler(ModuleGrantView{Name: "m", Grants: []access.Permission{"articles:read"}}), moduleproto.SearchQueryParams{Query: "hi"})))
}

func TestBrokerTopicOutsideGrantDenies(t *testing.T) {
	wantDenied(t, err2(callReverse(t, NewBroker(nil, nil, event.NewEventBus(), "").eventHandler(ModuleGrantView{Name: "m", Grants: []access.Permission{"alerts:emit"}}), moduleproto.EventEmitParams{Topic: "billing", Payload: json.RawMessage(`{}`)})))
}

func TestBrokerEventEmitsWithGrant(t *testing.T) {
	checkEq(t, emitTestEvent(t, "alerts.fired", `{"k":"v"}`).Type, "alerts.fired")
}

func TestSortParam_decodesStringAndList(t *testing.T) {
	for _, c := range []struct{ in, want string }{{`"name"`, "name"}, {`["a","b"]`, "a,b"}, {`[]`, ""}, {``, ""}, {`not-json`, ""}, {`123`, ""}} {
		checkEq(t, csvOrStringParam(json.RawMessage(c.in)), c.want, c.in)
	}
}

func TestSelectParam_decodesStringAndList(t *testing.T) {
	for _, c := range []struct{ in, want string }{{`"id,title"`, "id,title"}, {`["id","title"]`, "id,title"}, {`[]`, ""}, {``, ""}, {`{}`, ""}} {
		checkEq(t, csvOrStringParam(json.RawMessage(c.in)), c.want, c.in)
	}
}

func TestSingleID_rejectsEmptyReturnsDenial(t *testing.T) {
	for _, ids := range [][]string{nil, {""}} {
		wantDenied(t, err2(singleID(ids)))
	}
}

func TestSingleID_returnsFirst(t *testing.T) {
	id, err := singleID([]string{"a", "b"})
	must(t, err)
	wantEq(t, id, "a")
}

func TestRawBody_nilAndValue(t *testing.T) {
	checkAnyEq(t, rawBody(nil), nil)
	checkEq(t, string(rawBody(json.RawMessage(`{"a":1}`)).(json.RawMessage)), `{"a":1}`)
}

func TestMapMutationResult_envelope(t *testing.T) {
	res, err := mapMutationResult(map[string]any{"data": map[string]any{"id": 7}})
	must(t, err)
	checkEq(t, res.Affected, 1)
	checkContains(t, string(res.Rows), `"id":7`)
}

func TestMapMutationResult_nil(t *testing.T) {
	res, err := mapMutationResult(nil)
	must(t, err)
	checkEq(t, res.Affected, 1)
	checkTrue(t, res.Rows == nil)
}

func TestMapMutationResult_rawValue(t *testing.T) {
	res, err := mapMutationResult("plain")
	must(t, err)
	checkEq(t, res.Affected, 1)
	checkEq(t, string(res.Rows), `"plain"`)
}

func TestMapSearchResult_envelopeData(t *testing.T) {
	v, err := mapSearchResult(map[string]any{"data": []any{"x"}, "total": json.Number("3")})
	must(t, err)
	r := v.(moduleproto.SearchQueryResult)
	checkEq(t, r.Total, 3)
	checkFalse(t, len(r.Results) == 0)
}

func TestMapSearchResult_envelopeWithoutData(t *testing.T) {
	v, err := mapSearchResult(map[string]any{"results": []any{"y"}, "total": json.Number("2")})
	must(t, err)
	r := v.(moduleproto.SearchQueryResult)
	checkEq(t, r.Total, 2)
	checkEq(t, string(r.Results), "null")
}

func TestMapSearchResult_rawValue(t *testing.T) {
	v, err := mapSearchResult(42)
	must(t, err)
	checkEq(t, string(v.(moduleproto.SearchQueryResult).Results), "42")
}

func TestMapQueryResult_envelopeWithTotal(t *testing.T) {
	res, err := mapQueryResult(map[string]any{"data": []any{map[string]any{"id": 1}}, "total": json.Number("5")})
	must(t, err)
	qr := res.(moduleproto.EntityQueryResult)
	checkEq(t, qr.Total, 5)
	checkFalse(t, len(qr.Rows) == 0)
}

func TestMapQueryResult_nonEnvelope(t *testing.T) {
	res, err := mapQueryResult("just-a-string")
	must(t, err)
	qr := res.(moduleproto.EntityQueryResult)
	checkEq(t, qr.Total, 0)
	checkEq(t, string(qr.Rows), `"just-a-string"`)
}

func TestParamErr_codeInvalidParams(t *testing.T) {
	we := pmWantProtoCode(t, paramErr("bad %s", "input"), moduleproto.CodeInvalidParams)
	checkContains(t, we.Message, "bad input")
	checkContains(t, we.Message, "broker")
}

func TestBrokerDeny_codeCapabilityDenied(t *testing.T) {
	checkContains(t, pmWantProtoCode(t, brokerDeny("denied %s", "x"), moduleproto.CodeCapabilityDenied).Message, "denied x")
}

func TestMapRedispatchErr_classifies401asDenial(t *testing.T) {
	pmWantProtoCode(t, mapRedispatchErr(errors.New("crud: status 401 Unauthorized")), moduleproto.CodeCapabilityDenied)
}
func TestMapRedispatchErr_classifies403asDenial(t *testing.T) {
	pmWantProtoCode(t, mapRedispatchErr(errors.New("crud: status 403 Forbidden")), moduleproto.CodeCapabilityDenied)
}
func TestMapRedispatchErr_otherIsInternal(t *testing.T) {
	pmWantProtoCode(t, mapRedispatchErr(errors.New("connection refused")), moduleproto.CodeInternalError)
}

func TestExpandRaw_setsObjectKeys(t *testing.T) {
	q := url.Values{}
	expandRaw(q, json.RawMessage(`{"status":"open","n":3}`))
	checkEq(t, q.Get("status"), "open")
	checkEq(t, q.Get("n"), "3")
}

func TestExpandRaw_ignoresNonObject(t *testing.T) {
	q := url.Values{}
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`"x"`), json.RawMessage(`[1,2]`), json.RawMessage(`garbage`)} {
		expandRaw(q, raw)
	}
	checkEq(t, len(q), 0)
}

func TestEntityQuerySuffix_emptyReturnsEmpty(t *testing.T) {
	checkEq(t, entityQuerySuffix(moduleproto.EntityQueryParams{}), "")
}

func TestEntityQuerySuffix_assemblesAllParams(t *testing.T) {
	suffix := entityQuerySuffix(moduleproto.EntityQueryParams{Filter: json.RawMessage(`{"status":"open"}`), Sort: json.RawMessage(`"created_at"`), Select: json.RawMessage(`["id","title"]`), Limit: 10, Offset: 5})
	wantTruef(t, strings.HasPrefix(suffix, "?"), "suffix missing ?: %q", suffix)
	parsed, err := url.ParseQuery(strings.TrimPrefix(suffix, "?"))
	mustf(t, err, "parse suffix")
	for k, want := range map[string]string{"status": "open", "sort": "created_at", "fields": "id,title", "limit": "10", "offset": "5"} {
		checkEq(t, parsed.Get(k), want, k)
	}
}

func TestUnmarshalParams_emptyErrors(t *testing.T) { checkErr(t, unmarshalParams(nil, &struct{}{})) }
func TestUnmarshalParams_malformedErrors(t *testing.T) {
	checkErr(t, unmarshalParams(json.RawMessage(`not-json`), &struct{ X int }{}))
}
func TestUnmarshalParams_validPasses(t *testing.T) {
	var dst struct{ X int }
	must(t, unmarshalParams(json.RawMessage(`{"x":7}`), &dst))
	wantEq(t, dst.X, 7)
}

func TestEntityOp_verbMapping(t *testing.T) {
	for _, c := range []struct {
		op   entityOp
		verb string
	}{{opCreate, "write"}, {opUpdate, "write"}, {opDelete, "delete"}, {entityOp(99), "write"}} {
		checkEq(t, c.op.verb(), c.verb)
	}
}

func TestParseEntityCall_queryShape(t *testing.T) {
	var p moduleproto.EntityQueryParams
	must(t, unmarshalParams(mustMarshalJSON(t, moduleproto.EntityQueryParams{Entity: "articles", Caller: moduleproto.CallerRef{Delegation: "h1"}}), &p))
	wantEq(t, p.Entity, "articles")
	wantEq(t, p.Caller.Delegation, "h1")
}

func TestParseEntityCall_mutationShape(t *testing.T) {
	var p moduleproto.EntityMutationParams
	must(t, unmarshalParams(mustMarshalJSON(t, moduleproto.EntityMutationParams{Entity: "articles", IDs: []string{"9"}}), &p))
	wantEq(t, p.Entity, "articles")
}

func TestParseEntityCall_emptyParamsErrors(t *testing.T) {
	checkErr(t, unmarshalParams(nil, &moduleproto.EntityQueryParams{}))
}
func TestSnapshotRequest_emptyHasNoHeaders(t *testing.T) {
	checkEq(t, len(snapshotRequest(delegationEntry{}).Header), 0)
}
func TestLookupEntity_nilRegistryDenies(t *testing.T) {
	checkTrue(t, NewBroker(nil, nil, nil, "").lookupEntity("anything") == nil)
}
func TestLookupEntity_emptyNameDenies(t *testing.T) {
	checkTrue(t, NewBroker(nil, brokerRegistry(), nil, "").lookupEntity("") == nil)
}

func TestSnapshotRequest_carriesCredentials(t *testing.T) {
	r := snapshotRequest(delegationEntry{credentials: http.Header{"Cookie": {"sid=x"}, "Authorization": {"Bearer t"}}})
	checkEq(t, r.Header.Get("Cookie"), "sid=x")
	checkEq(t, r.Header.Get("Authorization"), "Bearer t")
}

func TestWithBrokerPolicy_wiresPolicy(t *testing.T) {
	p := access.NewRolePolicy()
	for _, tc := range []struct {
		name string
		b    *Broker
		want *access.RolePolicy
	}{{"with", NewBroker(nil, nil, nil, "", WithBrokerPolicy(p)), p}, {"without", NewBroker(nil, nil, nil, ""), nil}} {
		rctx, entry, err := tc.b.resolveCaller(pmBgCtx, moduleproto.CallerRef{}, ModuleGrantView{Name: "m"})
		wantFalsef(t, err != nil || entry != nil, "%s: (%v, %v)", tc.name, entry, err)
		checkEq(t, access.PolicyFromContext(rctx), tc.want, tc.name)
	}
}

func TestEntityPath_prefixAndNoPrefix(t *testing.T) {
	ent := brokerEntity("items", "items", nil)
	checkEq(t, NewBroker(nil, brokerRegistry(ent), nil, "").entityPath(ent), "/items")
	checkEq(t, NewBroker(nil, brokerRegistry(ent), nil, "/api").entityPath(ent), "/api/items")
}

func TestMintDelegation_ambientIsCallerless(t *testing.T) {
	b := NewBroker(nil, nil, nil, "")
	handle, release := b.MintDelegation(nil, 1)
	defer release()
	wantFalse(t, handle == "")
	b.mu.Lock()
	entry, ok := b.handles[handle]
	b.mu.Unlock()
	wantTrue(t, ok)
	checkEq(t, len(snapshotRequest(entry).Header), 0)
}

func TestMintDelegation_withRequestStash(t *testing.T) {
	b, req := NewBroker(nil, nil, nil, ""), httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Cookie", "sid=abc")
	handle, release := b.MintDelegation(req, 2)
	defer release()
	wantFalse(t, handle == "")
	b.mu.Lock()
	entry, ok := b.handles[handle]
	b.mu.Unlock()
	wantTrue(t, ok)
	checkEq(t, snapshotRequest(entry).Header.Get("Cookie"), "sid=abc")
}

func TestDispatchEntity_nilRouterDenies(t *testing.T) {
	b := NewBroker(nil, brokerRegistry(brokerEntity("articles", "articles", nil)), nil, "")
	wantDenied(t, err2(queryEntity(t, b, "m", []access.Permission{"articles:read"}, moduleproto.EntityQueryParams{Entity: "articles"})))
	wantDenied(t, err2(b.dispatchMutation(opCreate, b.lookupEntity("articles"), pmBgCtx, moduleproto.EntityMutationParams{Entity: "articles"})))
}

func fakeEnvelopeRouter(hit *bool, lastMethod, lastPath *string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hit, *lastMethod, *lastPath = true, r.Method, r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"id":1,"ok":true}}`))
	})
}

func dispatchArticlesMutation(t *testing.T, op entityOp, p moduleproto.EntityMutationParams, wantMethod, wantPath string) moduleproto.EntityMutationResult {
	t.Helper()
	var hit bool
	var method, path string
	b := NewBroker(fakeEnvelopeRouter(&hit, &method, &path), brokerRegistry(brokerEntity("articles", "articles", nil)), nil, "")
	res, err := b.dispatchMutation(op, b.lookupEntity("articles"), pmBgCtx, p)
	mustf(t, err, "mutation %v", op)
	checkTrue(t, hit)
	checkEq(t, method, wantMethod)
	checkEq(t, path, wantPath)
	mr, ok := res.(moduleproto.EntityMutationResult)
	wantTruef(t, ok, "result = %+v", res)
	return mr
}

func TestDispatchEntity_createMapsEnvelope(t *testing.T) {
	mr := dispatchArticlesMutation(t, opCreate, moduleproto.EntityMutationParams{Entity: "articles", Payload: json.RawMessage(`{"title":"x"}`)}, http.MethodPost, "/articles")
	checkEq(t, mr.Affected, 1)
	checkFalse(t, len(mr.Rows) == 0)
}

func TestDispatchEntity_updateUsesSingleID(t *testing.T) {
	_ = dispatchArticlesMutation(t, opUpdate, moduleproto.EntityMutationParams{Entity: "articles", IDs: []string{"42"}, Payload: json.RawMessage(`{"title":"y"}`)}, http.MethodPatch, "/articles/42")
}

func TestDispatchEntity_deleteUsesSingleID(t *testing.T) {
	checkEq(t, dispatchArticlesMutation(t, opDelete, moduleproto.EntityMutationParams{Entity: "articles", IDs: []string{"7"}}, http.MethodDelete, "/articles/7").Affected, 1)
}

func TestDispatchEntity_updateEmptyIDsErrors(t *testing.T) {
	b := NewBroker(fakeEnvelopeRouter(new(bool), new(string), new(string)), brokerRegistry(brokerEntity("articles", "articles", nil)), nil, "")
	wantErr(t, err2(b.dispatchMutation(opUpdate, b.lookupEntity("articles"), pmBgCtx, moduleproto.EntityMutationParams{Entity: "articles"})))
}

func TestDispatchEntity_queryMapsEnvelope(t *testing.T) {
	var hit bool
	b := NewBroker(fakeEnvelopeRouter(&hit, new(string), new(string)), brokerRegistry(brokerEntity("articles", "articles", nil)), nil, "")
	res, err := queryEntity(t, b, "m", []access.Permission{"articles:read"}, moduleproto.EntityQueryParams{Entity: "articles"})
	mustf(t, err, "query")
	checkTrue(t, hit)
	qr, ok := res.(moduleproto.EntityQueryResult)
	checkFalsef(t, !ok || len(qr.Rows) == 0, "query result = %+v", res)
}

func TestSearchHandler_succeedsWithEndpoint(t *testing.T) {
	var hit bool
	var qs string
	b := NewBroker(nil, nil, nil, "", WithBrokerSearchEndpoint(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit, qs = true, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":["r1"],"total":1}`))
	})))
	res, err := callReverse(t, b.searchHandler(ModuleGrantView{Name: "m", Grants: []access.Permission{"search:query"}}), moduleproto.SearchQueryParams{Query: "hello", Limit: 5})
	mustf(t, err, "search")
	checkTrue(t, hit)
	checkContains(t, qs, "q=hello")
	checkContains(t, qs, "limit=5")
	sr, ok := res.(moduleproto.SearchQueryResult)
	checkFalsef(t, !ok || sr.Total != 1 || len(sr.Results) == 0, "search result = %+v", res)
}

func TestEventHandler_badPayloadErrors(t *testing.T) {
	b := NewBroker(nil, nil, event.NewEventBus(), "")
	h := b.eventHandler(ModuleGrantView{Name: "m", Grants: []access.Permission{"alerts:emit"}})
	checkErr(t, err2(h(pmBgCtx, json.RawMessage(`{"topic":"alerts.fired","payload":not-json}`))))
}

func lastSIDCookie(h http.Header) string {
	var sid string
	for _, field := range h.Values("Cookie") {
		for part := range strings.SplitSeq(field, ";") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(part), "sid="); ok && v != "" {
				sid = v
			}
		}
	}
	return sid
}

func resolveDelegationUser(h http.Header) string {
	if g := h.Get("X-Gofastr-Embed"); g != "" {
		return "embeduser-" + g
	}
	if k := h.Get("X-API-Key"); k != "" {
		return "keyuser-" + k
	}
	return lastSIDCookie(h)
}

// delegationCredMiddleware mirrors how the framework's real auth surfaces
// resolve identity: X-Gofastr-Embed (final), X-API-Key, or every Cookie field.
func delegationCredMiddleware(policy *access.RolePolicy, saw func(http.Header)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if saw != nil {
				saw(r.Header.Clone())
			}
			ctx := r.Context()
			if policy != nil {
				ctx = access.WithPolicy(ctx, policy)
			}
			if uid := resolveDelegationUser(r.Header); uid != "" {
				ctx = access.WithRoles(handler.SetUser(ctx, &pmtestkit.User{ID: uid}), []string{"owner"})
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func newDelegationCredEnv(t *testing.T, saw func(http.Header), rows ...[3]string) *Broker {
	t.Helper()
	pmtestkit.InstallOwnerExtractor(t)
	db := brokerSetupDB(t, `CREATE TABLE logs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, subject TEXT)`)
	for _, row := range rows {
		brokerSeedRow(t, db, "logs", row[0], row[1], row[2])
	}
	ent := brokerEntity("logs", "logs", func(c *entity.EntityConfig) { c.Exposure.Access.Read = "logs:read" })
	ent.SetDB(db)
	reg := brokerRegistry(ent)
	ch := crud.NewCrudHandler(ent, db)
	ch.Registry, ch.JSONCase = reg, crud.CaseSnake
	inner := router.New()
	crud.RegisterCrudRoutes(inner, ch, "/logs", crud.CrudRouteOptions{NoLLMMD: true})
	policy := access.NewRolePolicy()
	must(t, policy.Grant("owner", "logs:read"))
	return NewBroker(delegationCredMiddleware(policy, saw)(inner), reg, nil, "", WithBrokerPolicy(policy))
}

func mintDelegationFor(t *testing.T, b *Broker, shape reqOpt) (string, func()) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/m/logs", nil)
	if shape != nil {
		shape(req)
	}
	return b.MintDelegation(req.WithContext(withDelegationModule(req.Context(), "m")), 1)
}

func queryDelegatedLogs(t *testing.T, b *Broker, shape reqOpt) moduleproto.EntityQueryResult {
	t.Helper()
	handle, release := mintDelegationFor(t, b, shape)
	defer release()
	res, err := queryDelegated(t, b, "m", "logs:read", "logs", handle)
	mustf(t, err, "brokered reverse query")
	qr, ok := res.(moduleproto.EntityQueryResult)
	wantTruef(t, ok, "result type %T", res)
	return qr
}

func TestBrokerDelegationReattachesAPIKeyCredential(t *testing.T) {
	b, shape := newDelegationCredEnv(t, nil, [3]string{"l-1", "keyuser-ak-alice", "Alpha"}), withHeader("X-API-Key", "ak-alice")
	wantStatus(t, serveReq(t, b.router, http.MethodGet, "/logs", nil, shape), http.StatusOK)
	wantEq(t, queryDelegatedLogs(t, b, shape).Total, 1)
}

func TestBrokerDelegationReattachesEmbedGrant(t *testing.T) {
	b, shape := newDelegationCredEnv(t, nil, [3]string{"l-1", "embeduser-emg-alice", "Alpha"}), withHeader("X-Gofastr-Embed", "emg-alice")
	wantStatus(t, serveReq(t, b.router, http.MethodGet, "/logs", nil, shape), http.StatusOK)
	orig := httptest.NewRequest(http.MethodGet, "/logs", nil)
	shape(orig)
	mustf(t, err2(crud.Redispatch(mcp.WithRequest(pmBgCtx, orig), b.router, http.MethodGet, "/logs", nil)), "redispatch control")
	_ = queryDelegatedLogs(t, b, shape)
}

func TestBrokerDelegationPreservesEveryCookieField(t *testing.T) {
	b := newDelegationCredEnv(t, nil, [3]string{"l-1", "alice", "Alpha"})
	shape := func(r *http.Request) { r.Header.Add("Cookie", "edge=blue"); r.Header.Add("Cookie", "sid=alice") }
	wantStatus(t, serveReq(t, b.router, http.MethodGet, "/logs", nil, shape), http.StatusOK)
	_ = queryDelegatedLogs(t, b, shape)
}

func TestBrokerDelegationSnapshotCarriesEveryMintedCredentialField(t *testing.T) {
	b := NewBroker(nil, nil, nil, "")
	handle, release := b.MintDelegation(httptest.NewRequest(http.MethodGet, "/m/anything", nil), 1)
	defer release()
	minted := httptest.NewRequest(http.MethodGet, "/m/logs", nil)
	minted.Header.Add("Cookie", "edge=blue")
	minted.Header.Add("Cookie", "sid=alice")
	for k, v := range map[string]string{"Authorization": "Bearer jwt-alice", "X-API-Key": "ak-alice", "X-Gofastr-Embed": "emg-alice", "X-Internal-Debug": "1"} {
		minted.Header.Set(k, v)
	}
	handle2, release2 := b.MintDelegation(minted, 2)
	defer release2()
	b.mu.Lock()
	entry, ambient := b.handles[handle2], b.handles[handle]
	b.mu.Unlock()
	snap := snapshotRequest(entry)
	wantEq(t, snap.Header.Get("X-API-Key"), "ak-alice")
	wantEq(t, snap.Header.Get("X-Gofastr-Embed"), "emg-alice")
	wantEq(t, snap.Header.Get("Authorization"), "Bearer jwt-alice")
	pmCheckSliceEq(t, snap.Header.Values("Cookie"), []string{"edge=blue", "sid=alice"})
	wantEq(t, snap.Header.Get("X-Internal-Debug"), "")
	wantEq(t, len(snap.Header), 4)
	wantEq(t, len(snapshotRequest(ambient).Header), 0)
	// Clone guard: mutating snap must not poison the stashed entry.
	snap.Header.Del("Cookie")
	snap.Header.Set("Authorization", "Bearer mutated")
	again := snapshotRequest(entry)
	wantEq(t, again.Header.Get("Authorization"), "Bearer jwt-alice")
	wantEq(t, len(again.Header.Values("Cookie")), 2)
}

func TestBrokerDelegationSnapshotGrantsNoExtraAuthority(t *testing.T) {
	var mu sync.Mutex
	var saw http.Header
	b := newDelegationCredEnv(t, func(h http.Header) { mu.Lock(); saw = h; mu.Unlock() },
		[3]string{"l-mine", "alice", "Alpha"}, [3]string{"l-not-mine", "keyuser-ak-stolen", "Stolen"})
	wantEq(t, queryDelegatedLogs(t, b, func(r *http.Request) { r.Header.Add("Cookie", "sid=alice"); r.Header.Set("X-Internal-Debug", "1") }).Total, 1)
	mu.Lock()
	defer mu.Unlock()
	wantFalse(t, saw == nil)
	pmCheckSliceEq(t, saw.Values("Cookie"), []string{"sid=alice"})
	for _, name := range []string{"Authorization", "X-API-Key", "X-Gofastr-Embed", "X-Internal-Debug"} {
		wantEq(t, saw.Get(name), "", name)
	}
}

func TestBrokerFilterCannotSetControlKeys(t *testing.T) {
	ent := brokerEntity("docs", "docs", func(c *entity.EntityConfig) {
		c.Fields = []schema.Field{
			{Name: "id", Type: schema.String}, {Name: "status", Type: schema.String}, {Name: "created_at", Type: schema.String},
			{Name: "ssn", Type: schema.String, NoQuery: true}, {Name: "secret", Type: schema.String, Hidden: true},
		}
	})
	got, err := sanitizeFilter(ent, json.RawMessage(`{"include":"author","trashed":true,"where":"x","limit":1,"page":2,"sort":"id","fields":"id","q":"pw","offset":3,"cursor":"c","direction":"asc","stream":1,"per_page":5,"status":"open","created_at_gte":"2026-01-01","status_ne":"void","ssn":"111-22-3333","secret":"x","bogus":"y"}`))
	mustf(t, err, "sanitizeFilter")
	m := unmarshalJSON[map[string]any](t, got)
	for _, k := range []string{"include", "trashed", "where", "limit", "page", "sort", "fields", "q", "offset", "cursor", "direction", "stream", "per_page", "ssn", "secret", "bogus"} {
		checkNoMapKey(t, m, k)
	}
	checkAnyEq(t, m["status"], "open")
	checkAnyEq(t, m["created_at_gte"], "2026-01-01")
	checkAnyEq(t, m["status_ne"], "void")
	checkEq(t, len(m), 3)
	got, err = sanitizeFilter(ent, json.RawMessage(`{"status[ne]":"void","created_at[gte]":"2026-01-01","secret[eq]":"x","ssn[like]":"1","bogus[eq]":"y","include[eq]":"author","status[within]":"x"}`))
	mustf(t, err, "sanitizeFilter brackets")
	m = unmarshalJSON[map[string]any](t, got)
	checkEq(t, len(m), 2)
	checkAnyEq(t, m["status[ne]"], "void")
	checkAnyEq(t, m["created_at[gte]"], "2026-01-01")
}

func TestBrokerFilterBracketsControlNamedField(t *testing.T) {
	ent := brokerEntity("transfers", "transfers", func(c *entity.EntityConfig) {
		c.Fields = []schema.Field{{Name: "id", Type: schema.String}, {Name: "direction", Type: schema.String}, {Name: "q", Type: schema.String}}
	})
	got, err := sanitizeFilter(ent, json.RawMessage(`{"direction":"in","q":"x"}`))
	must(t, err)
	m := unmarshalJSON[map[string]any](t, got)
	checkEq(t, len(m), 2)
	checkAnyEq(t, m["direction[eq]"], "in")
	checkAnyEq(t, m["q"], "x")
	ent.Config.SearchFields = []string{"id"}
	got, err = sanitizeFilter(ent, json.RawMessage(`{"q":"x"}`))
	must(t, err)
	checkEq(t, string(got), `{"q[eq]":"x"}`)
}

func TestBrokerNeverLiftsOwnerScope(t *testing.T) {
	mkReg := func() *Registry {
		return brokerRegistry(brokerEntity("logs", "logs", func(c *entity.EntityConfig) { c.Scope.CrossOwnerRead = "logs:read:all" }))
	}
	policy := access.NewRolePolicy()
	must(t, policy.Grant("super", "logs:read", "logs:read:all"))
	t.Run("caller_holds_crossowner_denies", func(t *testing.T) {
		var hit atomic.Bool
		b := NewBroker(fakeSuccessRouter(&hit), mkReg(), nil, "")
		handle, release := brokerMint(t, b, policy, "alice", []string{"super"})
		defer release()
		wantDenied(t, err2(queryDelegated(t, b, "m", "logs:read", "logs", handle)))
		wantNotHit(t, &hit)
	})
	t.Run("mint_time_policy_nil_fail_closed", func(t *testing.T) {
		var hit atomic.Bool
		b, req := NewBroker(fakeSuccessRouter(&hit), mkReg(), nil, ""), httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Header.Set("Cookie", "sid=alice")
		handle, release := b.MintDelegation(req.WithContext(access.WithRoles(req.Context(), []string{"super"})), 1)
		defer release()
		wantDenied(t, err2(queryDelegated(t, b, "m", "logs:read", "logs", handle)))
		wantNotHit(t, &hit)
	})
	t.Run("redispatch_context_stamped", func(t *testing.T) {
		var sawMarker atomic.Bool
		r := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sawMarker.Store(crud.IsBrokeredCall(r.Context()))
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[],"total":0}`))
		})
		b := NewBroker(r, brokerRegistry(brokerEntity("notes", "notes", nil)), nil, "")
		handle, release := brokerMint(t, b, access.NewRolePolicy(), "alice", nil)
		defer release()
		wantOK(t, err2(queryDelegated(t, b, "m", "notes:read", "notes", handle)))
		wantTrue(t, sawMarker.Load(), "re-dispatch context not stamped brokeredCall")
	})
}

func TestBrokerHandleBoundToModule(t *testing.T) {
	var hit atomic.Bool
	b, req := NewBroker(fakeSuccessRouter(&hit), brokerRegistry(brokerEntity("docs", "docs", nil)), nil, ""), httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Cookie", "sid=alice")
	handle, release := b.MintDelegation(req.WithContext(withDelegationModule(req.Context(), "moduleA")), 1)
	defer release()
	wantDenied(t, err2(queryDelegated(t, b, "moduleB", "docs:read", "docs", handle)))
	wantNotHit(t, &hit)
	hit.Store(false)
	wantOK(t, err2(queryDelegated(t, b, "moduleA", "docs:read", "docs", handle)))
	wantTrue(t, hit.Load())
}

func TestBrokerNonPositiveHandleTTLKeepsDefault(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Minute} {
		var hit atomic.Bool
		now := time.Now()
		b := NewBroker(fakeSuccessRouter(&hit), brokerRegistry(brokerEntity("articles", "articles", nil)), nil, "", WithBrokerHandleTTL(d), WithBrokerClock(func() time.Time { return now }))
		handle, release := b.MintDelegation(nil, 1)
		b.mu.Lock()
		expires := b.handles[handle].expires
		b.mu.Unlock()
		release()
		checkTruef(t, expires.Equal(now.Add(5*time.Minute)), "TTL(%s) expires +%s", d, expires.Sub(now))
	}
}

func TestProcessModuleDelegationReleasePanicContained(t *testing.T) {
	called := false
	(&ProcessModuleSupervisor{}).releaseDelegationSafely(func() { called = true; panic("release boom") })
	wantTrue(t, called)
}
