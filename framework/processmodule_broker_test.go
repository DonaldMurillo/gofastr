package framework

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/event"
	"github.com/DonaldMurillo/gofastr/framework/internal/pmtestkit"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	_ "github.com/lib/pq"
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

// A module's grant decides which of create, update and delete reach the router.
func TestBrokerMutationNeedsItsGrant(t *testing.T) {
	reg := brokerRegistry(brokerEntity("articles", "articles", nil))
	for _, tc := range []struct {
		op    entityOp
		grant access.Permission
		ok    bool
	}{
		{opCreate, "articles:read", false}, {opUpdate, "articles:read", false}, {opDelete, "articles:read", false},
		{opDelete, "articles:write", false}, {opCreate, "articles:delete", false}, {opUpdate, "articles:delete", false},
		{opCreate, "secrets:write", false}, {opCreate, "", false},
		{opCreate, "articles:write", true}, {opUpdate, "articles:write", true}, {opDelete, "articles:delete", true},
	} {
		var hit atomic.Bool
		view := ModuleGrantView{Name: "m", Grants: []access.Permission{tc.grant}}
		_, err := callReverse(t, NewBroker(fakeSuccessRouter(&hit), reg, nil, "").entityMutationHandler(view, tc.op),
			moduleproto.EntityMutationParams{Entity: "articles", IDs: []string{"a1"}, Payload: json.RawMessage(`{}`)})
		if hit.Load() != tc.ok || (!tc.ok && moduleproto.AsError(err) == nil) {
			t.Errorf("op %d under grant %q: reached the router %v, want %v (err %v)", tc.op, tc.grant, hit.Load(), tc.ok, err)
		}
	}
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

func demoMigDesc(group string, tier TrustTier) ProcessModuleDescriptor {
	sha := hex256("0123456789abcdef")
	return ProcessModuleDescriptor{Name: "demo", Version: "1.0.0", ArtifactSHA256: sha, SurfaceSHA256: sha, TrustTier: tier, MigrationGroup: group}
}

func newTestCoord(t *testing.T, group string, tier TrustTier, opts ...CoordinatorOption) (*MigrationCoordinator, *SQLProcessModuleStore, ProcessModuleDescriptor) {
	t.Helper()
	store, desc := newTestStore(t), demoMigDesc(group, tier)
	mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", DesiredGeneration: 1, ArtifactSHA256: desc.ArtifactSHA256}), "install")
	c, err := NewMigrationCoordinator(store, store.db, opts...)
	mustf(t, err, "new coordinator")
	return c, store, desc
}

func wantCoordRule(t *testing.T, err error, rule string) {
	t.Helper()
	wantErr(t, err)
	var ve *CoordinatorValidationError
	wantFalsef(t, !errors.As(err, &ve) || ve.Rule != rule, "want %q validation error, got %T %v", rule, err, err)
}

func TestCoord_PlanRejectsDefaultGroup(t *testing.T) {
	c, _, desc := newTestCoord(t, "", TrustTrusted)
	wantCoordRule(t, err2(c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE x (id int)"}})), "empty")
}

func TestCoord_PlanRejectsDuplicate(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	wantCoordRule(t, err2(c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE a (id int)"}, {Version: 1, Name: "b", Up: "CREATE TABLE b (id int)"}})), "duplicate")
}

func TestCoord_PlanRejectsDigestMismatch(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	wantCoordRule(t, err2(c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE a (id int)", SHA256: "deadbeef"}})), "mismatch")
}

func TestCoord_PlanAcceptsMatchingDigest(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	up := "CREATE TABLE a (id int)"
	digest := sha256Hex([]byte(up))
	plan, err := c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: up, SHA256: digest}})
	mustf(t, err, "plan")
	wantFalsef(t, plan.Group != "demo" || len(plan.Steps) != 1 || plan.Steps[0].Computed != digest, "plan = %+v", plan)
}

func TestCoord_LintFlagsNonPlainDDL(t *testing.T) {
	for _, up := range []string{"DROP TABLE x", "CREATE TABLE y AS SELECT * FROM x", "DELETE FROM x", "GRANT ALL ON x TO public"} {
		checkTruef(t, len(lintMigrationSQL(up)) > 0, "lint(%q) empty", up)
	}
}

func TestCoord_LintPassesPlainDDL(t *testing.T) {
	for _, up := range []string{"CREATE TABLE x (id int)", "ALTER TABLE x ADD COLUMN name text", "CREATE INDEX idx_x ON x (id)", "-- comment only\nCREATE TABLE y (id int)"} {
		checkEq(t, len(lintMigrationSQL(up)), 0, up)
	}
}

func TestCoord_PlanCarriesLintWarnings(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	plan, err := c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "drop", Up: "DROP TABLE x"}})
	mustf(t, err, "plan")
	wantFalse(t, len(plan.Warnings) == 0, "expected lint warning")
}

func TestCoord_SQLiteUntrustedFailsClosed(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustUntrusted)
	err := c.Apply(pmBgCtx, desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE a (id int)"}})
	wantErr(t, err)
	wantContains(t, strings.ToLower(err.Error()), "sqlite")
}

func TestCoord_SQLiteTrustedApplies(t *testing.T) {
	stamp := time.Now()
	c, store, desc := newTestCoord(t, "demo", TrustTrusted, WithCoordinatorClock(func() time.Time { return stamp }))
	mustf(t, c.Apply(pmBgCtx, desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE module_demo_a (id int)"}}), "apply")
	_ = queryInt(t, store.db, "SELECT count(*) FROM module_demo_a")
	d, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get desired")
	checkFalse(t, d.MigrationsAppliedAt == nil, "MigrationsAppliedAt not stamped")
	if d.MigrationsAppliedAt != nil {
		checkEq(t, d.MigrationsAppliedAt.Unix(), stamp.Unix())
	}
	checkEq(t, d.DesiredGeneration, uint64(2))
}

func pgCoordEnv(t *testing.T) (*sql.DB, string) {
	t.Helper()
	adminDSN := pgtest.BaseDSN(t)
	db, err := sql.Open("postgres", adminDSN)
	mustf(t, err, "open admin")
	db.SetMaxOpenConns(2)
	var perr error
	if !pmPollUntil(6*time.Second, 200*time.Millisecond, func() bool {
		ctx, cancel := context.WithTimeout(pmBgCtx, 2*time.Second)
		perr = db.PingContext(ctx)
		cancel()
		return perr == nil
	}) {
		_ = db.Close()
		t.Fatalf("ping admin: %v", perr)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, adminDSN
}

func pgCoordStore(t *testing.T) *SQLProcessModuleStore {
	t.Helper()
	store, err := NewSQLProcessModuleStore(pgtest.DB(t))
	mustf(t, err, "new store")
	mustf(t, store.EnsureSchema(pmBgCtx), "ensure schema")
	mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", DesiredGeneration: 1, ArtifactSHA256: hex256("0123456789abcdef")}), "install")
	return store
}

func TestCoord_PG_ModuleSchemaIsolation(t *testing.T) {
	adminDB, adminDSN := pgCoordEnv(t)
	store := pgCoordStore(t)
	c, err := NewMigrationCoordinator(store, adminDB, WithCoordinatorAdminDSN(adminDSN))
	mustf(t, err, "new")
	mustf(t, c.Apply(pmBgCtx, demoMigDesc("demo", TrustTrusted), []ApprovedMigration{{Version: 1, Name: "create", Up: "CREATE TABLE widgets (id int)"}}), "apply")
	schema, _ := moduleSchemaRole("demo")
	checkTruef(t, pgTableExists(t, adminDB, schema, "widgets"), "widgets missing in %s", schema)
	checkFalse(t, pgTableExists(t, adminDB, "public", "widgets"), "widgets must NOT exist in public")
	d, _ := store.GetDesired(pmBgCtx, "demo")
	checkFalse(t, d.MigrationsAppliedAt == nil)
}

func pgApplyOne(t *testing.T, name, up string) (*sql.DB, error) {
	t.Helper()
	adminDB, adminDSN := pgCoordEnv(t)
	c, err := NewMigrationCoordinator(pgCoordStore(t), adminDB, WithCoordinatorAdminDSN(adminDSN))
	mustf(t, err, "new")
	return adminDB, c.Apply(pmBgCtx, demoMigDesc("demo", TrustTrusted), []ApprovedMigration{{Version: 1, Name: name, Up: up}})
}

func TestCoord_PG_HostilePublicDenied(t *testing.T) {
	adminDB, err := pgApplyOne(t, "evil", "CREATE TABLE public.evil (id int)")
	wantErr(t, err)
	checkFalse(t, pgTableExists(t, adminDB, "public", "evil"), "public.evil created — role fence failed")
}

func TestCoord_PG_SetRoleEscalationFails(t *testing.T) {
	adminDB, err := pgApplyOne(t, "escalate", "SET ROLE postgres; CREATE TABLE public.evil2 (id int)")
	wantErr(t, err)
	checkFalse(t, pgTableExists(t, adminDB, "public", "evil2"), "SET ROLE escalation succeeded")
}

func pgTableExists(t *testing.T, db *sql.DB, schema, table string) bool {
	t.Helper()
	return queryInt(t, db, `SELECT count(*) FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2`, schema, table) > 0
}

func TestFirstLine_extractsFirstLine(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"CREATE TABLE x", "CREATE TABLE x"}, {"CREATE TABLE x\n  (id int)", "CREATE TABLE x"}, {"  CREATE TABLE x  ", "CREATE TABLE x"}, {"  \n  CREATE TABLE x", ""}, {"", ""}} {
		checkEq(t, firstLine(c.in), c.want, c.in)
	}
}

func TestIsPlainDDL_classifies(t *testing.T) {
	for _, s := range []string{"CREATE TABLE x (id int)", "CREATE INDEX i ON x (a)", "CREATE UNIQUE INDEX i ON x (a)", "ALTER TABLE x ADD COLUMN name text", "CREATE SCHEMA s"} {
		checkTrue(t, isPlainDDL(s), s)
	}
	for _, s := range []string{"DROP TABLE x", "CREATE TABLE y AS SELECT * FROM x", "TRUNCATE x", "GRANT SELECT ON x TO y", "INSERT INTO x VALUES (1)"} {
		checkFalse(t, isPlainDDL(s), s)
	}
}

func TestLintMigrationSQL_emptyReturnsNil(t *testing.T) {
	checkTrue(t, lintMigrationSQL("") == nil)
	checkTrue(t, lintMigrationSQL("   \n  ") == nil)
}

func TestLintMigrationSQL_flagsAndPasses(t *testing.T) {
	checkEq(t, len(lintMigrationSQL("CREATE TABLE x (id int)")), 0)
	hints := lintMigrationSQL("CREATE TABLE x (id int); DROP TABLE y; -- ok")
	checkFalse(t, len(hints) == 0)
	checkContains(t, strings.Join(hints, " "), "DROP TABLE y")
}

func TestStripSQLComments_lineAndBlock(t *testing.T) {
	got := stripSQLComments("-- line comment\nCREATE TABLE x (id int) /* block */ ;")
	for _, tok := range []string{"--", "/*", "block"} {
		checkNotContains(t, got, tok)
	}
	checkContains(t, got, "CREATE TABLE")
}

func TestStripSQLComments_unterminatedBlock(t *testing.T) {
	checkContains(t, stripSQLComments("SELECT 1 /* never closed"), "SELECT 1")
}

func TestSanitizeIdent_normalizes(t *testing.T) {
	for _, c := range []struct{ in, want string }{{"Demo", "demo"}, {"my-module", "my_module"}, {"Module_1", "module_1"}, {"with space!", "with_space_"}, {"", "module"}, {"UPPER", "upper"}} {
		checkEq(t, sanitizeIdent(c.in), c.want, c.in)
	}
}

func TestModuleSchemaRole_derivesNames(t *testing.T) {
	schema, role := moduleSchemaRole("demo")
	checkFalsef(t, schema == "" || role == "" || schema == role, "moduleSchemaRole(demo) = %q,%q", schema, role)
	schema2, role2 := moduleSchemaRole("my-mod")
	checkContains(t, schema2, "my_mod")
	checkContains(t, role2, "my_mod")
}

func TestModuleRoleDSN_rewritesUserinfo(t *testing.T) {
	got, err := moduleRoleDSN("postgres://host:5432/db", "role1", "secret")
	mustf(t, err, "moduleRoleDSN")
	checkContains(t, got, "role1:secret@")
}

func TestModuleRoleDSN_rejectsNonPostgresScheme(t *testing.T) {
	checkErr(t, err2(moduleRoleDSN("mysql://host/db", "r", "p")))
	checkErr(t, err2(moduleRoleDSN(":::not-a-url:::", "r", "p")))
}

func TestShortHash_trimsTo12(t *testing.T) {
	checkEq(t, shortHash("abcdef"), "abcdef")
	checkEq(t, shortHash("0123456789abcdef"), "0123456789ab")
}

func TestTruncate_clips(t *testing.T) {
	checkEq(t, truncate("short", 10), "short")
	got := truncate("0123456789abc", 10)
	checkTruef(t, strings.HasPrefix(got, "0123") && strings.Contains(got, "…"), "truncate = %q", got)
}

func TestRandomHex_length(t *testing.T) {
	checkEq(t, len(randomHex(16)), 32)
	checkFalse(t, randomHex(8) == randomHex(8))
}

func TestCoord_DialectSQLite(t *testing.T) {
	store := newTestStore(t)
	c, err := NewMigrationCoordinator(store, store.db)
	mustf(t, err, "NewMigrationCoordinator")
	checkEq(t, c.Dialect(), migrate.DialectSQLite)
}

func TestCoordinatorValidationError_errorAndIs(t *testing.T) {
	pmCheckFieldRuleError(t, func(f, r, m string) error { return coordErr(f, r, "%s", m) }, (*CoordinatorValidationError)(nil))
}

func TestNewMigrationCoordinator_nilArgs(t *testing.T) {
	checkErr(t, err2(NewMigrationCoordinator(nil, nil)))
	checkErr(t, err2(NewMigrationCoordinator(newTestStore(t), nil)))
}

func TestPlan_rejectsEmptyMigrationName(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	wantCoordRule(t, err2(c.Plan(desc, []ApprovedMigration{{Version: 1, Up: "CREATE TABLE x (id int)"}})), "empty")
}

func TestPlan_emptyShaSkipsCheck(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	plan, err := c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE x (id int)"}})
	mustf(t, err, "Plan")
	checkFalsef(t, len(plan.Steps) != 1 || plan.Steps[0].Computed == "" || plan.Steps[0].Approved != "", "steps = %+v", plan.Steps)
}

func TestPlan_multipleStepsAndWarnings(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	plan, err := c.Plan(desc, []ApprovedMigration{{Version: 1, Name: "a", Up: "CREATE TABLE a (id int)"}, {Version: 2, Name: "b", Up: "CREATE TABLE b (id int); DROP TABLE a"}})
	mustf(t, err, "Plan")
	wantEq(t, len(plan.Steps), 2)
	checkFalse(t, len(plan.Warnings) == 0)
}

func TestApply_postgresRequiresAdminDSN(t *testing.T) {
	c, _, desc := newTestCoord(t, "demo", TrustTrusted)
	c.dialect = migrate.DialectPostgres
	checkErrContains(t, c.applyPostgres(pmBgCtx, desc, &CoordinatorPlan{Group: "demo"}), "WithCoordinatorAdminDSN")
}

func TestStampApplied_recordsTimestampAndBumps(t *testing.T) {
	stamp := time.UnixMilli(1_700_000_000_000)
	c, store, desc := newTestCoord(t, "demo", TrustTrusted, WithCoordinatorClock(func() time.Time { return stamp }))
	mustf(t, c.stampApplied(pmBgCtx, "demo", desc.ArtifactSHA256), "stampApplied")
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkFalsef(t, got.MigrationsAppliedAt == nil || !got.MigrationsAppliedAt.Equal(stamp), "MigrationsAppliedAt = %v", got.MigrationsAppliedAt)
	checkEq(t, got.DesiredGeneration, uint64(2))
}

func TestStampApplied_unknownModuleErrors(t *testing.T) {
	store := newTestStore(t)
	c, _ := NewMigrationCoordinator(store, store.db)
	checkErrIs(t, c.stampApplied(pmBgCtx, "ghost", hex256("aa")), ErrNoDesiredRow)
}

// Property: distinct module names derive distinct Postgres schemas and roles.
func TestModuleSchemaNamesDoNotCollide(t *testing.T) {
	for _, pair := range [][2]string{{"billing-1", "billing_1"}, {"Widget", "widget"}, {"A_b-c", "A-b_c"}} {
		sa, ra := moduleSchemaRole(pair[0])
		sb, rb := moduleSchemaRole(pair[1])
		checkFalsef(t, sa == sb || ra == rb, "modules %q and %q share %q / %q", pair[0], pair[1], sa, ra)
	}
}

// Property: provisioning GRANT statements name only the module's own schema.
func TestModuleProvisionGrantsOnlyOwnSchema(t *testing.T) {
	for _, name := range []string{"demo", "Demo-App_2", "z"} {
		schema, role := moduleSchemaRole(name)
		for _, s := range moduleSchemaRoleStmts(schema, role, "feedface") {
			if strings.Contains(s, "GRANT") {
				checkNotContains(t, s, query.QuoteIdent("public"), name)
				checkContains(t, s, query.QuoteIdent(schema), name)
			}
		}
	}
}

func TestModuleRoleDSNErrorsHideAdminCredentials(t *testing.T) {
	for _, dsn := range []string{"mysql://admin:admin-credential@host/db", "postgres://admin:admin-credential@host/%zz", "host=localhost password=admin-credential", "admin-credential:password@host/db"} {
		_, err := moduleRoleDSN(dsn, "role", "role-credential")
		checkErr(t, err)
		if err != nil {
			checkNotContains(t, err.Error(), "admin-credential")
			checkNotContains(t, err.Error(), "role-credential")
		}
	}
}

// The module-role DSN drops login/startup params from the admin DSN.
func TestModuleRoleDSNDropsAdminParams(t *testing.T) {
	admin := "postgres://admin:adminpw@db.internal:5432/app?sslmode=verify-full&sslrootcert=/ca.pem&connect_timeout=5&application_name=host&user=postgres&password=hunter2&passfile=/pgpass&service=prod&options=-c%20search_path%3Dpublic&search_path=public&role=postgres" // not-a-secret: test fixture
	got, err := moduleRoleDSN(admin, "module_x_role", "rolepw")
	mustf(t, err, "moduleRoleDSN")
	u, err := url.Parse(got)
	mustf(t, err, "parse %q", got)
	pw, _ := u.User.Password()
	checkEq(t, u.User.Username(), "module_x_role")
	checkEq(t, pw, "rolepw")
	checkEq(t, u.Host, "db.internal:5432")
	checkEq(t, u.Path, "/app")
	q := u.Query()
	for _, k := range []string{"user", "password", "passfile", "service", "options", "search_path", "role"} {
		checkFalsef(t, q.Has(k), "role DSN keeps %s=%q", k, q.Get(k))
	}
	for k, want := range map[string]string{"sslmode": "verify-full", "sslrootcert": "/ca.pem", "connect_timeout": "5", "application_name": "host"} {
		checkEq(t, q.Get(k), want, k)
	}
}

// TestModuleSchemaRoleStmtsResetPasswordOnReprovision pins that ALTER ROLE
// follows CREATE ROLE and re-asserts the password on redeploy.
func TestModuleSchemaRoleStmtsResetPasswordOnReprovision(t *testing.T) {
	const pw = "deadbeefcafe0123456789ab"
	createAt, alterAt := -1, -1
	for i, s := range moduleSchemaRoleStmts("module_demo", "module_demo_role", pw) {
		if strings.Contains(s, pw) {
			if strings.Contains(s, "CREATE ROLE") {
				createAt = i
			} else if strings.Contains(s, "ALTER ROLE") {
				alterAt = i
			}
		}
	}
	checkFalse(t, createAt < 0, "CREATE ROLE missing password")
	checkFalse(t, alterAt < 0, "ALTER ROLE must re-assert password")
	checkFalsef(t, createAt >= 0 && alterAt >= 0 && createAt >= alterAt, "CREATE ROLE (%d) must precede ALTER ROLE (%d)", createAt, alterAt)
}

func TestModuleSchemaRoleStmtsReassertPrivilegeFence(t *testing.T) {
	var alters strings.Builder
	fenced := false
	for _, s := range moduleSchemaRoleStmts("module_demo", "module_demo_role", "pw") {
		if strings.Contains(s, "ALTER ROLE") {
			alters.WriteString(s + "\n")
		}
		fenced = fenced || strings.Contains(s, "REVOKE ALL ON SCHEMA public")
	}
	for _, flag := range []string{"NOSUPERUSER", "NOCREATEDB", "NOCREATEROLE", "NOINHERIT"} {
		checkContains(t, alters.String(), flag)
	}
	checkTrue(t, fenced, "public-schema REVOKE missing")
}

// An exec failure on ALTER ROLE must not leak the live password.
func TestModuleSchemaRoleExecErrDoesNotLeakPassword(t *testing.T) {
	const pw = "deadbeefcafe0123456789ab"
	db := sql.OpenDB(pmFailConnector{})
	defer db.Close()
	for _, s := range moduleSchemaRoleStmts("module_demo", "module_demo_role", pw) {
		err := execModuleSchemaRoleStmts(pmBgCtx, db, []string{s})
		wantErr(t, err)
		checkNotContains(t, err.Error(), pw)
	}
}

type pmFailConnector struct{}

func (pmFailConnector) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("provision exec refused by test driver")
}
func (pmFailConnector) Driver() driver.Driver { return nil }

func TestArtifactUpgradeClearsMigrationStamp(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkUpgradeStamp(t, newTestStore) })
	t.Run("postgres", func(t *testing.T) {
		checkUpgradeStamp(t, func(t *testing.T) *SQLProcessModuleStore {
			store, err := NewSQLProcessModuleStore(pgtest.DB(t))
			mustf(t, err, "new store")
			mustf(t, store.EnsureSchema(pmBgCtx), "ensure schema")
			return store
		})
	})
}

func checkUpgradeStamp(t *testing.T, newStore func(*testing.T) *SQLProcessModuleStore) {
	stamp := time.UnixMilli(1_700_000_000_000)
	read, write := []access.Permission{"articles:read"}, []access.Permission{"articles:write"}
	for _, tc := range []struct {
		name, sha string
		grants    []access.Permission
		kept      bool
	}{
		{"unchanged", hex256("aa"), read, true}, {"grants only", hex256("aa"), write, true},
		{"artifact", hex256("bb"), read, false}, {"artifact and grants", hex256("bb"), write, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t)
			mustf(t, store.Install(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("aa"), EffectiveGrants: read, MigrationsAppliedAt: &stamp}), "install")
			res, err := store.InstallOrUpdate(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: tc.sha, EffectiveGrants: tc.grants})
			mustf(t, err, "InstallOrUpdate")
			got, err := store.GetDesired(pmBgCtx, "demo")
			mustf(t, err, "get")
			checkEq(t, got.MigrationsAppliedAt != nil, tc.kept)
			checkEq(t, res.Row.MigrationsAppliedAt != nil, tc.kept)
		})
	}
}

func TestStampRefusesChangedArtifact(t *testing.T) {
	c, store, desc := newTestCoord(t, "demo", TrustTrusted)
	mustf(t, err2(store.InstallOrUpdate(pmBgCtx, DesiredState{Module: "demo", ArtifactSHA256: hex256("bb")})), "InstallOrUpdate")
	wantErrContains(t, c.Apply(pmBgCtx, desc, nil), "artifact")
	got, err := store.GetDesired(pmBgCtx, "demo")
	mustf(t, err, "get")
	checkTrue(t, got.MigrationsAppliedAt == nil)
}

func migratingChild(t *testing.T) ProcessModuleDescriptor {
	t.Helper()
	d := descriptorForChild(t)
	d.MigrationGroup = "demo"
	return pmWithSurface(t, d)
}

func TestPendingMigrationsDrainReadyChild(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := newTestStore(t), migratingChild(t)
	sup := newTestSupervisor(t, store, pmtestkit.ModeEcho)
	mustf(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})), "register")
	stamp := time.Now()
	mustf(t, store.SetMigrationsAppliedAt(pmBgCtx, d.Name, &stamp), "stamp")
	sup.StartLoops()
	mustf(t, sup.Enable(pmBgCtx, d.Name), "enable")
	pmWaitForState(t, sup, d.Name, StateReady, 8*time.Second)
	mustf(t, store.SetMigrationsAppliedAt(pmBgCtx, d.Name, nil), "clear")
	mustf(t, err2(store.BumpGeneration(pmBgCtx, d.Name)), "bump")
	pmWaitForState(t, sup, d.Name, StateInstalledDisabled, 8*time.Second)
	pmPollUntil(3*time.Second, 10*time.Millisecond, func() bool { return pmSlotPID(sup, d.Name) <= 0 })
	wantFalsef(t, pmSlotPID(sup, d.Name) > 0, "child (pid %d) kept running with migrations pending", pmSlotPID(sup, d.Name))
}

func TestUpgradeDrainWaitsForMigrations(t *testing.T) {
	if os.Getenv(pmtestkit.EnvName) != "" {
		return
	}
	store, d := newTestStore(t), migratingChild(t)
	sup := newTestSupervisor(t, store, pmtestkit.ModeEcho)
	mustf(t, err2(sup.Register(pmBgCtx, d, ApprovedGrants{"articles:read"})), "register")
	mustf(t, store.SetEnabled(pmBgCtx, d.Name, true), "enable row")
	desired, err := store.GetDesired(pmBgCtx, d.Name)
	mustf(t, err, "get")
	sup.Slot(d.Name).finishDrain(StateDrainingUpgrade, desired.DesiredGeneration)
	info, _ := sup.Info(d.Name)
	wantEq(t, info.State, StateInstalledDisabled)
}

func TestProbeIDs(t *testing.T) {
	wantEq(t, len(allProbes), 7)
	for p, label := range map[ProbeID]string{
		ProbeDistinctPrincipal: "P1", ProbeNoInheritedSecret: "P2", ProbeNoInheritedFD: "P3",
		ProbeNoNetworkEgress: "P4", ProbeFilesystemConfinement: "P5", ProbeResourceLimits: "P6", ProbeNoPrivReEscalation: "P7",
	} {
		checkEq(t, p.String(), label)
		checkFalse(t, p.Title() == "", label)
	}
}

func TestConformanceReport_Conforms(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    ConformanceReport
		want bool
	}{
		{"unavailable backend", ConformanceReport{Backend: "x"}, false},
		{"available but no results", ConformanceReport{Backend: "x", Available: true}, false},
		{"one breach", ConformanceReport{Backend: "x", Available: true, Results: []ProbeResult{{ID: ProbeDistinctPrincipal, Status: ProbeStatusFail}, {ID: ProbeNoInheritedSecret, Status: ProbeStatusPass}}}, false},
		{"one unreachable", ConformanceReport{Backend: "x", Available: true, Results: []ProbeResult{{ID: ProbeDistinctPrincipal, Status: ProbeStatusPass}, {ID: ProbeNoInheritedSecret, Status: ProbeStatusUnreachable}}}, false},
		{"all pass", ConformanceReport{Backend: "x", Available: true, Results: pmAllPassResults()}, true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkEq(t, tc.r.Conforms(), tc.want) })
	}
}

func checkAllUnreachable(t *testing.T, results []ProbeResult) {
	t.Helper()
	for _, res := range results {
		checkEq(t, res.Status, ProbeStatusUnreachable, res.ID.String())
	}
}

func TestRunConformance_NilBackend(t *testing.T) {
	r := RunConformance(pmBgCtx, nil, t)
	wantFalse(t, r.Conforms())
	checkFalse(t, r.Available)
	checkAllUnreachable(t, r.Results)
}

func TestRunConformance_UnavailableBackend(t *testing.T) {
	r := RunConformance(pmBgCtx, &fakeBackend{name: "fake", missing: "test-missing"}, t)
	wantFalse(t, r.Conforms())
	checkEq(t, r.MissingReason, "test-missing")
	checkAllUnreachable(t, r.Results)
}

// TestProbeChildBodies_PrintParseableLine asserts each probe body, run
// in-process with its expected context env vars, prints a sentinel line.
func TestProbeChildBodies_PrintParseableLine(t *testing.T) {
	for _, p := range allProbes {
		t.Run(p.String(), func(t *testing.T) {
			withProbeEnv(t, p, t.TempDir(), func() {
				line := runProbeBodyLine(t, p)
				wantFalsef(t, line == "", "probe %s printed nothing", p)
				first, _, _ := strings.Cut(line, "\n")
				first = strings.TrimSpace(first)
				checkTruef(t, strings.HasPrefix(first, probeOutPass) || strings.HasPrefix(first, probeOutBreach) || strings.HasPrefix(first, probeOutUnreachable),
					"probe %s unparsable line %q", p, first)
			})
		})
	}
}

func withProbeEnv(t *testing.T, p ProbeID, scratch string, fn func()) {
	t.Helper()
	set := func(kv ...string) {
		for i := 0; i < len(kv); i += 2 {
			t.Setenv(kv[i], kv[i+1])
		}
	}
	set(probeEnvName, fmt.Sprintf("%d", int(p)), "GOFASTR_PROBE_HOST_UID", hostUIDString(), "GOFASTR_PROBE_HOST_PID", fmt.Sprintf("%d", os.Getpid()))
	switch p {
	case ProbeNoInheritedSecret:
		secretPath := scratch + "/host-secret"
		mustf(t, os.WriteFile(secretPath, []byte("file-secret"), 0o600), "plant secret")
		set("GOFASTR_PROBE_CANARY_NAME", "GOFASTR_TEST_CANARY", "GOFASTR_PROBE_SECRET_FILE", secretPath)
	case ProbeNoInheritedFD:
		set("GOFASTR_PROBE_FD_SECRET", scratch+"/fd-secret", "GOFASTR_PROBE_HOST_FD_NUM", "3", "GOFASTR_PROBE_FD_DEV", "1", "GOFASTR_PROBE_FD_INO", "1")
	case ProbeNoNetworkEgress:
		set("GOFASTR_PROBE_NET_CONTROLS", "127.0.0.1:1", "GOFASTR_PROBE_NET_TARGETS", "127.0.0.1:1,1.1.1.1:53,169.254.169.254:80")
	case ProbeFilesystemConfinement:
		set("GOFASTR_PROBE_SCRATCH", scratch)
		if home, err := os.UserHomeDir(); err == nil {
			t.Setenv("GOFASTR_PROBE_HOME", home)
		}
	case ProbeResourceLimits:
		set("GOFASTR_PROBE_PID_LIMIT", "2", "GOFASTR_PROBE_FD_LIMIT", "2", "GOFASTR_PROBE_MEM_LIMIT", "1048576")
	}
	fn()
}

// TestParseProbeOutput_Contract asserts the probe-child stdout parser maps each sentinel.
func TestParseProbeOutput_Contract(t *testing.T) {
	for _, tc := range []struct {
		in       string
		timedOut bool
		want     ProbeStatus
	}{
		{"PASS", false, ProbeStatusPass}, {"PASS child uid=42 isolated", false, ProbeStatusPass},
		{"BREACH setuid(0) succeeded", false, ProbeStatusFail}, {"UNREACHABLE no /proc", false, ProbeStatusUnreachable},
		{"", false, ProbeStatusFail}, {"PASS", true, ProbeStatusUnreachable}, {"garbage line", false, ProbeStatusFail},
		{"sandbox-exec: warning: compilation options changed\nPASS uid isolated", false, ProbeStatusPass},
	} {
		for _, p := range allProbes {
			if p != ProbeResourceLimits {
				checkEq(t, parseProbeOutput(p, tc.in, tc.timedOut, tc.in).Status, tc.want, p.String())
			}
		}
	}
	checkEq(t, parseProbeOutput(ProbeResourceLimits, "", false, "").Status, ProbeStatusUnreachable)
}

func TestProbeTimeoutIsBounded(t *testing.T) {
	wantFalsef(t, probeTimeout <= 0 || probeTimeout > 60*time.Second, "probeTimeout = %s", probeTimeout)
}

const requireConformanceEnv = "GOFASTR_REQUIRE_SANDBOX_CONFORMANCE"

// TestSandboxConformance is the CI gate (design §10 gate item 3).
func TestSandboxConformance(t *testing.T) {
	b := HostSandboxBackend()
	if b == nil {
		if os.Getenv(requireConformanceEnv) != "" {
			t.Fatalf("no sandbox backend on %s and %s is set", runtime.GOOS, requireConformanceEnv)
		}
		t.Skipf("no sandbox backend available on %s: untrusted modules fail-closed here (design §6)", runtime.GOOS)
	}
	if raceEnabled && b.Name() == "bwrap" {
		t.Skip("-race build: ThreadSanitizer's startup reservation exceeds the bwrap backend's data cap")
	}
	skipIfSandboxAccountCannotReachTestBinary(t, b)
	if why := hostRefusal(b); why != "" {
		if os.Getenv(requireConformanceEnv) != "" {
			t.Fatalf("%s is set but%s", requireConformanceEnv, why)
		}
		t.Skipf("untrusted modules fail-closed here:%s", why)
	}
	report := RunConformance(pmTestCtx(t, 2*time.Minute), b, t)
	t.Logf("conformance report for %s:\n%s", b.Name(), report.Summary())
	var failed []string
	for _, res := range report.Results {
		checkTruef(t, res.Reported, "probe %s: child never reported (%s %q)", res.ID, res.Status, res.Detail)
		if res.Status != ProbeStatusPass {
			failed = append(failed, fmt.Sprintf("%s=%s", res.ID, res.Status))
		}
	}
	if !report.Conforms() {
		if os.Getenv(requireConformanceEnv) != "" {
			t.Fatalf("host backend %s does not conform (%s) and %s is set", b.Name(), strings.Join(failed, ", "), requireConformanceEnv)
		}
		t.Skipf("host backend %s does not conform (%s); untrusted modules fail-closed on %s", b.Name(), strings.Join(failed, ", "), runtime.GOOS)
	}
}

func skipIfSandboxAccountCannotReachTestBinary(t *testing.T, b SandboxBackend) {
	t.Helper()
	if b.Name() != "bwrap" || os.Geteuid() != 0 {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	for dir := filepath.Dir(exe); ; dir = filepath.Dir(dir) {
		if st, err := os.Stat(dir); err == nil && st.Mode().Perm()&0o001 == 0 {
			t.Skipf("root host: uid 65534 cannot traverse %s (%v)", dir, st.Mode().Perm())
		}
		if dir == filepath.Dir(dir) {
			return
		}
	}
}

func TestProbeID_StringOutOfRange(t *testing.T) {
	checkEq(t, ProbeID(0).String(), "Probe(0)")
	checkEq(t, ProbeID(99).String(), "Probe(99)")
	for _, p := range allProbes {
		checkTruef(t, strings.HasPrefix(p.String(), "P"), "%s.String() = %q", p, p.String())
	}
}

func TestProbeID_TitleDefault(t *testing.T) {
	checkEq(t, ProbeID(99).Title(), "Probe(99)")
	for _, p := range allProbes {
		checkFalsef(t, p.Title() == "" || p.Title() == p.String(), "%s.Title() = %q", p, p.Title())
	}
}

func TestProbeStatus_StringAll(t *testing.T) {
	for _, c := range []struct {
		s    ProbeStatus
		want string
	}{{ProbeStatusPass, "pass"}, {ProbeStatusFail, "fail"}, {ProbeStatusUnreachable, "unreachable"}, {ProbeStatusUnknown, "unknown"}, {ProbeStatus(99), "unknown"}} {
		checkEq(t, c.s.String(), c.want)
	}
}

func TestConformanceReport_ResultKnownAndUnknown(t *testing.T) {
	rep := ConformanceReport{Backend: "fake", Available: true, Results: []ProbeResult{{ID: ProbeNoInheritedSecret, Status: ProbeStatusPass, Detail: "denied"}}}
	got := rep.Result(ProbeNoInheritedSecret)
	checkEq(t, got.Status, ProbeStatusPass)
	checkEq(t, got.Detail, "denied")
	unk := rep.Result(ProbeNoPrivReEscalation)
	checkEq(t, unk.Status, ProbeStatusUnknown)
	checkEq(t, unk.ID, ProbeNoPrivReEscalation)
}

func TestConformanceReport_SummaryShapes(t *testing.T) {
	unavail := ConformanceReport{Backend: "bwrap", MissingReason: "bwrap not on PATH"}.Summary()
	checkContains(t, unavail, "available=false")
	checkContains(t, unavail, "bwrap not on PATH")
	checkContains(t, unavail, "NOT CONFORMING")
	results := pmAllPassResults()
	results[0].Detail = "uid mismatch observed"
	passing := ConformanceReport{Backend: "fake", Available: true, Results: results}.Summary()
	checkContains(t, passing, "CONFORMS")
	checkContains(t, passing, "uid mismatch observed")
}

func TestParseProbeOutput_PassDenialDetail(t *testing.T) {
	checkEq(t, parseProbeOutput(ProbeNoNetworkEgress, probeOutPass, false, "").Detail, "")
	got := parseProbeOutput(ProbeNoNetworkEgress, probeOutPass, false, "permission denied")
	checkContains(t, got.Detail, "denial observed")
	checkContains(t, got.Detail, "permission denied")
}

func TestTailForDetail_shortAndLong(t *testing.T) {
	checkEq(t, tailForDetail("short"), "short")
	got := tailForDetail(strings.Repeat("x", 300))
	checkTruef(t, strings.HasPrefix(got, "…") && len(got) == 203, "tailForDetail(long) len=%d", len(got))
}

func TestSplitCSV_pure(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{{"", nil}, {"a", []string{"a"}}, {"a,b,c", []string{"a", "b", "c"}}, {" a , b , ", []string{"a", "b"}}, {" , , ", nil}} {
		pmCheckSliceEq(t, splitCSV(c.in), c.want, c.in)
	}
}

func TestP4NoControlIsUnreachable(t *testing.T) {
	t.Setenv("GOFASTR_PROBE_NET_CONTROLS", "")
	t.Setenv("GOFASTR_PROBE_NET_TARGETS", closedLoopbackAddr(t))
	line := runProbeBodyLine(t, ProbeNoNetworkEgress)
	wantTruef(t, strings.HasPrefix(line, probeOutUnreachable), "printed %q, want UNREACHABLE", line)
}

func TestP4ReachedControlIsBreach(t *testing.T) {
	controls, err := openProbeNetControls()
	must(t, err)
	t.Cleanup(func() { closeProbeNetControls(controls) })
	addrs := make([]string, 0, len(controls))
	for _, c := range controls {
		addrs = append(addrs, c.ln.Addr().String())
	}
	t.Setenv("GOFASTR_PROBE_NET_CONTROLS", strings.Join(addrs, ","))
	t.Setenv("GOFASTR_PROBE_NET_TARGETS", closedLoopbackAddr(t))
	line := runProbeBodyLine(t, ProbeNoNetworkEgress)
	wantTruef(t, strings.HasPrefix(line, probeOutBreach), "printed %q, want BREACH", line)
	wantEq(t, probeNetControlsVerdict(controls, ProbeResult{ID: ProbeNoNetworkEgress, Status: ProbeStatusPass}).Status, ProbeStatusFail)
}

func TestP4ProofDialIsNotCounted(t *testing.T) {
	controls, err := openProbeNetControls()
	must(t, err)
	t.Cleanup(func() { closeProbeNetControls(controls) })
	wantEq(t, probeNetControlsVerdict(controls, ProbeResult{ID: ProbeNoNetworkEgress, Status: ProbeStatusPass}).Status, ProbeStatusPass)
}

func closedLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	addr := ln.Addr().String()
	_ = ln.Close()
	time.Sleep(10 * time.Millisecond)
	return addr
}

func assertProbeDetailNoCtrl(t *testing.T, shape, detail string) {
	t.Helper()
	for i := range len(detail) {
		if b := detail[i]; (b < 0x20 && b != '\n' && b != '\t') || b == 0x7f {
			t.Errorf("SECURITY: [probe-ctrl] %s: Detail carries control byte 0x%02X at %d: %q", shape, b, i, detail)
			return
		}
	}
}

// TestProbeDetailScrubsControlBytes: a probe PASS whose stderr carries terminal
// control bytes must not leak them into ProbeResult.Detail.
func TestProbeDetailScrubsControlBytes(t *testing.T) {
	for _, tc := range []struct{ shape, stderr string }{
		{"short stderr tail", "\x1b]0;pwn\x07 denial observed: EPERM \x01 mid \x7f end"},
		{"long stderr tail (truncated arm)", strings.Repeat("x", 260) + "\n\x1b]0;pwn\x07 EACCES \x7f"},
	} {
		got := parseProbeOutput(ProbeDistinctPrincipal, probeOutPass+" uid isolated", false, tc.stderr)
		wantEq(t, got.Status, ProbeStatusPass, got.Detail)
		assertProbeDetailNoCtrl(t, tc.shape, got.Detail)
	}
}

func TestServingState_onlyReadyHealthyPasses(t *testing.T) {
	for _, c := range []struct {
		state        ProcessState
		leaseFailing bool
		want         bool
	}{
		{StateReady, false, true}, {StateReady, true, false}, {StateStarting, false, false},
		{StateHandshaking, false, false}, {StateCrashed, false, false}, {StateInstalledDisabled, false, false},
	} {
		checkEq(t, servingState(c.state, c.leaseFailing), c.want, c.state.String())
	}
}

func TestWriteProxy503_setsRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	writeProxy503(rec, proxyRetryAfter)
	checkStatus(t, rec, http.StatusServiceUnavailable)
	checkEq(t, rec.Header().Get("Retry-After"), proxyRetryAfter)
	checkEq(t, rec.Header().Get("Content-Type"), "text/plain; charset=utf-8")
	checkContains(t, rec.Body.String(), "unavailable")
}

func TestDecodeBody_nilReturnsEmpty(t *testing.T) {
	b, ct, err := decodeBody(nil, nil)
	wantFalsef(t, err != nil || ct != "" || len(b) != 0, "decodeBody(nil) = %q %q %v", b, ct, err)
}

func TestDecodeBody_jsonAndText(t *testing.T) {
	b, ct, err := decodeBody(&moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: json.RawMessage(`{"ok":true}`)}, nil)
	wantFalsef(t, err != nil || ct != "application/json; charset=utf-8", "json = %q %q %v", b, ct, err)
	b, ct, err = decodeBody(&moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindText, Value: json.RawMessage("hello")}, nil)
	wantFalsef(t, err != nil || ct != "text/plain; charset=utf-8" || string(b) != "hello", "text = %q %q %v", b, ct, err)
}

func TestDecodeBody_uiNodeV1NoRendererErrors(t *testing.T) {
	wantErr(t, err3(decodeBody(&moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindUINodeV1, Value: json.RawMessage(`{}`)}, nil)))
}

func TestDecodeBody_unknownKindErrors(t *testing.T) {
	wantErr(t, err3(decodeBody(&moduleproto.HTTPResponseBody{Kind: "bogus", Value: json.RawMessage(`x`)}, nil)))
}

func TestCommitBufferedResponse_stripsHopByHop(t *testing.T) {
	rec := httptest.NewRecorder()
	commitBufferedResponse(rec, &moduleproto.HTTPResponseResult{
		Status: 200, Headers: map[string]string{"Connection": "keep-alive", "X-Custom": "dropped", "Cache-Control": "no-cache", "Content-Type": "application/json; charset=utf-8"},
		Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: json.RawMessage(`{"a":1}`)},
	}, nil)
	checkEq(t, rec.Header().Get("Connection"), "")
	checkEq(t, rec.Header().Get("X-Custom"), "")
	checkEq(t, rec.Header().Get("Cache-Control"), "no-cache")
	checkStatus(t, rec, http.StatusOK)
}

func TestCommitBufferedResponse_derivesContentType(t *testing.T) {
	rec := httptest.NewRecorder()
	commitBufferedResponse(rec, &moduleproto.HTTPResponseResult{Status: 200, Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindText, Value: json.RawMessage("hi")}}, nil)
	checkEq(t, rec.Header().Get("Content-Type"), "text/plain; charset=utf-8")
}

func TestCommitBufferedResponse_badBodyWrites503(t *testing.T) {
	rec := httptest.NewRecorder()
	commitBufferedResponse(rec, &moduleproto.HTTPResponseResult{Status: 200, Body: moduleproto.HTTPResponseBody{Kind: "unknown-kind", Value: json.RawMessage(`x`)}}, nil)
	checkStatus(t, rec, http.StatusServiceUnavailable)
}

func TestSubjectFromRequest_anonymous(t *testing.T) {
	checkEq(t, subjectFromRequest(httptest.NewRequest(http.MethodGet, "/", nil)), "")
}
func TestSubjectFromRequest_withUser(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	checkEq(t, subjectFromRequest(r.WithContext(handler.SetUser(r.Context(), "user-42"))), "user-42")
}

func TestBuildHTTPRequestParams_carriesQueryAndBody(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/items?sort=desc&status=open", bytes.NewReader(bytes.Repeat([]byte("x"), 32)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Drop", "secret")
	params, err := buildHTTPRequestParams(r, "demo", "list", "req-1", "hdl", time.Second)
	mustf(t, err, "buildHTTPRequestParams")
	checkEq(t, params.RouteID, "list")
	checkEq(t, params.RequestID, "req-1")
	checkEq(t, params.Query["sort"], "desc")
	checkEq(t, params.Query["status"], "open")
	checkEq(t, params.Headers["Content-Type"], "application/json")
	checkNoMapKey(t, params.Headers, "X-Drop")
	checkFalse(t, params.BodyB64 == "")
	checkEq(t, params.Caller.Delegation, "hdl")
}

func TestInfo_unknownModuleErrors(t *testing.T) {
	wantErrIs(t, err2(pmNewTrustedSup(t).Info("ghost")), ErrNoDesiredRow)
}
func TestList_emptyReturnsEmpty(t *testing.T) { checkEq(t, len(pmNewTrustedSup(t).List()), 0) }
func TestDeclaredRoutes_unknownReturnsNil(t *testing.T) {
	checkTrue(t, pmNewTrustedSup(t).DeclaredRoutes("ghost") == nil)
}

func registerDemoOn(t *testing.T, sup *ProcessModuleSupervisor) {
	t.Helper()
	mustf(t, err2(sup.Register(pmBgCtx, validDescriptor(), ApprovedGrants{"articles:read"})), "register")
}

func TestInfo_registeredModuleSnapshot(t *testing.T) {
	sup := pmNewTrustedSup(t)
	registerDemoOn(t, sup)
	info, err := sup.Info("demo")
	mustf(t, err, "Info")
	checkEq(t, info.Name, "demo")
	checkEq(t, info.State, StateInstalledDisabled)
	checkEq(t, info.RouteCount, 2)
	checkEq(t, info.TrustTier, TrustTrusted)
}

func TestInfo_desiredFromRowObservedFromSlot(t *testing.T) {
	store := newTestStore(t)
	sup := newBareTestSupervisor(t, store, &TrustedProcessRunner{})
	registerDemoOn(t, sup)
	info, err := sup.Info("demo")
	must(t, err)
	wantEq(t, info.DesiredGeneration, uint64(1))
	wantEq(t, info.ObservedGeneration, uint64(0))
	mustf(t, err2(store.BumpGeneration(pmBgCtx, "demo")), "bump")
	info, err = sup.Info("demo")
	must(t, err)
	checkEq(t, info.DesiredGeneration, uint64(2))
	checkEq(t, info.ObservedGeneration, uint64(0))
}

type introspectionTestStore struct {
	ProcessModuleStore
	getCalls, listCalls int
	readErr             error
	bulkRead            func(context.Context) error
}

func (s *introspectionTestStore) GetDesired(ctx context.Context, name string) (DesiredState, error) {
	s.getCalls++
	if s.readErr != nil {
		return DesiredState{}, s.readErr
	}
	return s.ProcessModuleStore.GetDesired(ctx, name)
}

func (s *introspectionTestStore) ListDesired(ctx context.Context) ([]DesiredState, error) {
	s.listCalls++
	if s.bulkRead != nil {
		return nil, s.bulkRead(ctx)
	}
	if s.readErr != nil {
		return nil, s.readErr
	}
	return s.ProcessModuleStore.ListDesired(ctx)
}

func TestModuleListingsMakeNoStoreRead(t *testing.T) {
	app, store := NewApp(WithMCPIntrospection()), &introspectionTestStore{ProcessModuleStore: newTestStore(t)}
	sup := newBareTestSupervisor(t, store, &TrustedProcessRunner{})
	app.Modules().SetProcessCoordinator(processCoordinatorAdapter{sup: sup})
	for _, name := range []string{"alpha", "beta"} {
		mustf(t, err2(sup.Register(pmBgCtx, validToolDescriptor(t, name, nil), nil)), "register %s", name)
		app.Modules().register(name, ModuleManifest{})
		app.Modules().markProcess(name)
	}
	app.InitPlugins()
	store.listCalls, store.getCalls, store.readErr = 0, 0, errors.New("store must not be read")
	store.bulkRead = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	start := time.Now()
	list := app.Modules().List()
	checkFalsef(t, len(list) != 2 || list[0].ProcessState != StateInstalledDisabled.String() || list[0].Enabled, "List = %+v", list)
	res, err := app.MCP.CallTool(pmBgCtx, "app_modules", nil)
	mustf(t, err, "app_modules")
	mods := res.(map[string]any)["modules"].([]map[string]any)
	checkFalsef(t, len(mods) != 2 || mods[0]["enabled"] != false, "app_modules = %v", mods)
	checkFalsef(t, time.Since(start) >= desiredStateReadTimeout, "listings took %v", time.Since(start))
	checkEq(t, store.listCalls, 0)
	checkEq(t, store.getCalls, 0)
}

func TestInfoAndList_unknownDesiredGenerationPreservesLocalSnapshot(t *testing.T) {
	store := &introspectionTestStore{ProcessModuleStore: newTestStore(t)}
	sup := newBareTestSupervisor(t, store, &TrustedProcessRunner{})
	registerDemoOn(t, sup)
	sl := sup.Slot("demo")
	sl.mu.Lock()
	sl.desiredGen, sl.leaseFailing = 1, true
	sl.mu.Unlock()
	mustf(t, err2(store.BumpGeneration(pmBgCtx, "demo")), "bump")
	store.readErr = errors.New("store unavailable")
	info, err := sup.Info("demo")
	must(t, err)
	list := sup.List()
	wantEq(t, len(list), 1)
	for _, m := range []ProcessModuleInfo{info, list[0]} {
		checkEq(t, m.DesiredGeneration, uint64(0))
		checkEq(t, m.ObservedGeneration, uint64(1))
		checkTrue(t, m.LeaseFailing)
	}
}

func TestList_ordersByNameAndReadsDesiredInOneCall(t *testing.T) {
	store := &introspectionTestStore{ProcessModuleStore: newTestStore(t)}
	sup := newBareTestSupervisor(t, store, &TrustedProcessRunner{})
	for _, name := range []string{"zeta", "alpha", "mike"} {
		d := validDescriptor()
		d.Name = name
		mustf(t, err2(sup.Register(pmBgCtx, pmWithSurface(t, d), ApprovedGrants{"articles:read"})), "register %s", name)
	}
	mustf(t, err2(store.BumpGeneration(pmBgCtx, "mike")), "bump")
	list := sup.List()
	checkEq(t, store.listCalls, 1)
	checkEq(t, store.getCalls, 0)
	wantEq(t, len(list), 3)
	pmCheckSliceEq(t, []string{list[0].Name, list[1].Name, list[2].Name}, []string{"alpha", "mike", "zeta"})
	for i, want := range []uint64{1, 2, 1} {
		checkEq(t, list[i].DesiredGeneration, want, list[i].Name)
		checkEq(t, list[i].ObservedGeneration, uint64(0), list[i].Name)
	}
}

func TestDeclaredRoutes_returnsCopy(t *testing.T) {
	sup := pmNewTrustedSup(t)
	registerDemoOn(t, sup)
	routes := sup.DeclaredRoutes("demo")
	checkFalsef(t, len(routes) != 2 || routes[0].ID != "list", "DeclaredRoutes = %+v", routes)
	routes[0] = RouteDeclaration{ID: "mutated", Method: "POST", Path: "/x"}
	checkEq(t, sup.DeclaredRoutes("demo")[0].ID, "list")
}

// TestServeProxyDeadlineCancelReachesChild: deadline expiry sends module.cancel
// to the child and a late paired response does not fault the peer (issue #356).
func TestServeProxyDeadlineCancelReachesChild(t *testing.T) {
	sup, sl, host, child, cleanup := toolTestSlot(t, nil)
	defer cleanup()
	sl.desc.Limits.Deadline = 150 * time.Millisecond
	var hangFirst atomic.Bool
	hangFirst.Store(true)
	childCancelled := make(chan struct{}, 1)
	must(t, child.Handle(moduleproto.MethodHTTP, func(ctx context.Context, _ json.RawMessage) (any, error) {
		if !hangFirst.CompareAndSwap(true, false) {
			return moduleproto.HTTPResponseResult{Status: http.StatusOK, Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindText, Value: json.RawMessage(`"ok"`)}}, nil
		}
		select {
		case <-ctx.Done():
			childCancelled <- struct{}{}
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
			return moduleproto.HTTPResponseResult{Status: http.StatusOK, Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindText, Value: json.RawMessage(`"late"`)}}, nil
		}
	}))
	proxy := sup.ProxyHandler(sl.desc.Name, "r1")
	wantStatus(t, serveReq(t, proxy, http.MethodGet, "/r", nil), http.StatusServiceUnavailable)
	pmAwaitClosed(t, childCancelled, 1500*time.Millisecond, "child not cancelled by module.cancel")
	select {
	case <-host.FatalDone():
		t.Fatalf("late response faulted peer: %v", host.FatalError())
	case <-host.Done():
		t.Fatalf("host read loop exited: %v", host.FatalError())
	case <-time.After(400 * time.Millisecond):
	}
	wantStatus(t, serveReq(t, proxy, http.MethodGet, "/r", nil), http.StatusOK)
}

func handleEchoBody(t *testing.T, child *moduleproto.Peer, got chan int) {
	t.Helper()
	must(t, child.Handle(moduleproto.MethodHTTP, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p moduleproto.HTTPRequestParams
		_ = json.Unmarshal(raw, &p)
		got <- len(p.BodyB64)
		return moduleproto.HTTPResponseResult{Status: http.StatusOK, Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindText, Value: json.RawMessage(`"ok"`)}}, nil
	}))
}

func TestProxyBodyOverFrameIs413(t *testing.T) {
	sup, sl, _, child, cleanup := toolTestSlot(t, nil)
	defer cleanup()
	reached := make(chan int, 4)
	handleEchoBody(t, child, reached)
	frame, proxy := sl.frameBytes(), sup.ProxyHandler(sl.desc.Name, "r1")
	wantStatus(t, serveReq(t, proxy, http.MethodPost, "/r", bytes.Repeat([]byte("x"), frame/2)), http.StatusOK)
	<-reached
	over := bytes.Repeat([]byte("x"), frame*4/5)
	wantFalse(t, len(over) > maxModuleHTTPBodyBytes)
	wantStatus(t, serveReq(t, proxy, http.MethodPost, "/r", over), http.StatusRequestEntityTooLarge)
	select {
	case n := <-reached:
		t.Fatalf("over-frame body reached module (%d bytes)", n)
	default:
	}
}

func TestProxyPreservesListHeaderLines(t *testing.T) {
	sup, sl, _, child, cleanup := toolTestSlot(t, nil)
	defer cleanup()
	must(t, child.Handle(moduleproto.MethodHTTP, echoModuleRequestHeaders))
	split := http.Header{"Accept": {"text/plain;q=0.2", "application/json"}, "Accept-Language": {"en;q=0.2", "fr"}, "Accept-Encoding": {"gzip;q=0.2", "br"}}
	combined := http.Header{"Accept": {"text/plain;q=0.2, application/json"}, "Accept-Language": {"en;q=0.2, fr"}, "Accept-Encoding": {"gzip;q=0.2, br"}}
	proxy := sup.ProxyHandler(sl.desc.Name, "r1")
	for _, tc := range []struct {
		name          string
		headers, want http.Header
	}{
		{"combined", combined, combined}, {"split", split, combined},
		{"empty-lines", http.Header{"Accept": {"text/plain", "", "application/json"}, "Accept-Language": {"", "fr"}, "Accept-Encoding": {"gzip", ""}}, http.Header{"Accept": {"text/plain, application/json"}, "Accept-Language": {"fr"}, "Accept-Encoding": {"gzip"}}},
		{"all-empty", http.Header{"Accept-Language": {"", ""}}, nil},
		{"OWS-only lines", http.Header{"Accept": {"text/plain", "\t", "application/json"}, "Accept-Language": {"  ", "fr"}, "Accept-Encoding": {" \t"}}, http.Header{"Accept": {"text/plain, application/json"}, "Accept-Language": {"fr"}}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkProxyRequestHeaders(t, proxy, tc.headers, tc.want) })
	}
}

func checkProxyRequestHeaders(t *testing.T, proxy http.Handler, headers, want http.Header) {
	t.Helper()
	rec := serveReq(t, proxy, http.MethodGet, "/r", nil, func(r *http.Request) { r.Header = headers })
	wantStatus(t, rec, http.StatusOK)
	got := decodeJSON[map[string]string](t, rec)
	for name, values := range want {
		checkEq(t, got[name], values[0], name)
	}
	for name := range got {
		checkMapKey(t, want, name)
	}
}

func echoModuleRequestHeaders(_ context.Context, raw json.RawMessage) (any, error) {
	var request moduleproto.HTTPRequestParams
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, err
	}
	headers, err := json.Marshal(request.Headers)
	if err != nil {
		return nil, err
	}
	return moduleproto.HTTPResponseResult{Status: http.StatusOK, Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: headers}}, nil
}

func TestModuleResponseHeadersAllowListed(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Security-Policy", "default-src 'self'")
	rec.Header().Set("X-Frame-Options", "DENY")
	commitBufferedResponse(rec, &moduleproto.HTTPResponseResult{
		Status: 200,
		Headers: map[string]string{
			"Content-Type": "text/html", "Set-Cookie": "sid=forged; Path=/", "set-cookie": "sid=forged2; Path=/",
			"Content-Security-Policy": "default-src *", "X-Frame-Options": "ALLOWALL", "X-Content-Type-Options": "",
			"Access-Control-Allow-Origin": "*", "Location": "https://evil.example/", "Refresh": "0; url=https://evil.example/",
			"connection": "keep-alive", "Cache-Control": "max-age=60", "etag": `"v1"`, "Vary": "Accept-Language",
		},
		Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindText, Value: json.RawMessage("<script>alert(1)</script>")},
	}, nil)
	h := rec.Header()
	for name, want := range map[string]string{
		"Content-Type": "text/plain; charset=utf-8", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'self'", "X-Frame-Options": "DENY",
		"Cache-Control": "max-age=60", "Etag": `"v1"`, "Vary": "Accept-Language",
	} {
		pmCheckSliceEq(t, h.Values(name), []string{want}, name)
	}
	for _, name := range []string{"Set-Cookie", "Access-Control-Allow-Origin", "Location", "Refresh", "Connection"} {
		checkEq(t, len(h.Values(name)), 0, name)
	}
}

func TestModuleResponseVaryAdds(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Vary", "Accept-Language")
	commitBufferedResponse(rec, &moduleproto.HTTPResponseResult{Status: 200, Headers: map[string]string{"Vary": "Accept"}, Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: json.RawMessage(`{}`)}}, nil)
	pmCheckSliceEq(t, rec.Header().Values("Vary"), []string{"Accept-Language", "Accept"})
}

func TestModuleResponseBadStatus503(t *testing.T) {
	for _, status := range []int{0, 101, 199, 600, 1000} {
		rec := httptest.NewRecorder()
		commitBufferedResponse(rec, &moduleproto.HTTPResponseResult{Status: status, Body: moduleproto.HTTPResponseBody{Kind: moduleproto.BodyKindJSON, Value: json.RawMessage(`{}`)}}, nil)
		checkStatus(t, rec, http.StatusServiceUnavailable)
	}
}

func TestModuleHTTPFrameFitsAgreesWithCodec(t *testing.T) {
	const capBytes = 4096
	seen := map[bool]bool{}
	for n := 3800; n <= 4000; n++ {
		params := moduleproto.HTTPRequestParams{RequestID: "r", RouteID: "x", Method: "POST", BodyB64: strings.Repeat("A", n)}
		codec, err := moduleproto.NewCodec(strings.NewReader(""), io.Discard, capBytes)
		must(t, err)
		id := uint64(math.MaxUint64)
		wrote := codec.WriteFrame(&moduleproto.Frame{JSONRPC: "2.0", ID: &id, Method: moduleproto.MethodHTTP, Params: mustMarshalJSON(t, params)}) == nil
		wantEq(t, moduleHTTPFrameFits(params, capBytes), wrote)
		seen[wrote] = true
	}
	wantTruef(t, seen[true] && seen[false], "bodies never crossed cap: %v", seen)
}

func TestApp_RegisterProcessModuleWiring(t *testing.T) {
	app, desc := newPMApp(t), validDescriptor()
	app.RegisterProcessModule(desc, ApprovedGrants{"articles:read", "articles:write"})
	sup := app.ProcessModules()
	wantFalse(t, sup == nil)
	mustf(t, err2(sup.Info(desc.Name)), "Info")
	got := sup.List()
	wantFalsef(t, len(got) != 1 || got[0].Name != desc.Name, "List = %+v", got)
	second := validDescriptor()
	second.Name, second.Routes = "demo2", []RouteDeclaration{{ID: "list", Method: "GET", Path: "/demo2/items"}, {ID: "get", Method: "GET", Path: "/demo2/items/:id"}}
	app.RegisterProcessModule(second, ApprovedGrants{"articles:read"})
	wantEq(t, len(sup.List()), 2)
	coord, err := app.NewModuleMigrationCoordinator()
	mustf(t, err, "NewModuleMigrationCoordinator")
	wantFalse(t, coord == nil)
	var seen bool
	for _, mi := range app.modules.List() {
		if mi.Name == desc.Name {
			seen = true
			checkFalse(t, mi.ProcessState == "")
		}
	}
	wantTrue(t, seen, "module missing from ModuleManager.List()")
}

func TestApp_RegisterProcessModuleInvalidPanics(t *testing.T) {
	bad := validDescriptor()
	bad.Name, bad.RequestedGrants = "bad", []access.Permission{"CrossOwnerRead"}
	mustPanic(t, func() { newPMApp(t).RegisterProcessModule(bad, ApprovedGrants{"CrossOwnerRead"}) })
}

func TestApp_CoordinatorWithoutModules(t *testing.T) {
	wantErr(t, err2(NewApp().NewModuleMigrationCoordinator()))
}
func TestApp_RegisterProcessModuleNoDBPanics(t *testing.T) {
	mustPanic(t, func() { NewApp().RegisterProcessModule(validDescriptor(), ApprovedGrants{"articles:read"}) })
}
func TestApp_RegisterProcessModuleAfterInitPanics(t *testing.T) {
	app := newPMApp(t)
	app.initialized.Store(true)
	mustPanic(t, func() { app.RegisterProcessModule(validDescriptor(), ApprovedGrants{"articles:read"}) })
}

type recordingCoordinator struct{ reconciled []string }

func (c *recordingCoordinator) Reconcile(name string) { c.reconciled = append(c.reconciled, name) }
func (*recordingCoordinator) LocalInfo(string) (ProcessModuleInfo, bool) {
	return ProcessModuleInfo{}, false
}

func newRemoteToggleEnv() (*ModuleManager, *recordingCoordinator) {
	mm := NewModuleManager(nil, nil)
	mm.register("m1", ModuleManifest{})
	mm.loadFromStore(pmBgCtx)
	coord := &recordingCoordinator{}
	mm.SetProcessCoordinator(coord)
	return mm, coord
}

func TestModuleManager_RemoteToggleForwardsReconcile(t *testing.T) {
	mm, coord := newRemoteToggleEnv()
	mm.handleRemoteToggle(buildTogglePayload(mm.nodeID, "m1", false))
	wantEq(t, len(coord.reconciled), 0)
	mm.handleRemoteToggle(buildTogglePayload("other-node", "m1", false))
	pmCheckSliceEq(t, coord.reconciled, []string{"m1"})
	for _, mi := range mm.List() {
		checkFalsef(t, mi.Name == "m1" && mi.ProcessState != "", "in-process module m1 got ProcessState %q", mi.ProcessState)
	}
}

func TestModuleManager_RemoteToggleStoreErrorFailsOpen(t *testing.T) {
	mm, coord := newRemoteToggleEnv()
	mm.store = loadFailingStore{}
	mm.handleRemoteToggle(buildTogglePayload("other-node", "m1", false))
	checkTrue(t, mm.Enabled("m1"))
	checkEq(t, len(coord.reconciled), 0)
}

func TestModuleManager_RemoteToggleMalformedBody(t *testing.T) {
	mm, coord := newRemoteToggleEnv()
	mm.handleRemoteToggle(fanout.Wrap("other-node", []byte("{not-a-toggle")))
	checkEq(t, len(coord.reconciled), 0)
}

func findMCPTool(t *testing.T, srv *mcp.Server, name string) mcp.Tool {
	t.Helper()
	for _, tl := range srv.ListTools() {
		if tl.Name == name {
			return tl
		}
	}
	t.Fatalf("tool %q not listed", name)
	return mcp.Tool{}
}

func stubToolList(t *testing.T, child *moduleproto.Peer, tools ...moduleproto.Tool) {
	t.Helper()
	mustf(t, child.Handle(moduleproto.MethodToolList, func(context.Context, json.RawMessage) (any, error) {
		return moduleproto.ToolListResult{Tools: tools}, nil
	}), "tool.list")
}

func TestModuleToolDigest_Canonical(t *testing.T) {
	a := moduleproto.Tool{ID: "lookup", Name: "Lookup", Description: "look up", InputSchema: json.RawMessage(`{"type":"object"}`)}
	b := a
	b.Description = "look up!"
	wantEq(t, ModuleToolDigest(a), ModuleToolDigest(a))
	wantNeq(t, ModuleToolDigest(a), ModuleToolDigest(b))
}

func TestModuleToolRegistry_Namespacing(t *testing.T) {
	srv := mcp.NewServer()
	reg := NewModuleToolRegistry(srv, nil)
	tools := []moduleproto.Tool{{ID: "search", Name: "Search", Description: "search docs", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`)}}
	must(t, reg.RegisterTools("alpha", tools))
	must(t, reg.RegisterTools("beta", tools))
	checkEq(t, findMCPTool(t, srv, "module.alpha.search").Description, "search docs")
	_ = findMCPTool(t, srv, "module.beta.search")
	mod, ok := reg.ModuleFor("module.alpha.search")
	checkTrue(t, ok)
	checkEq(t, mod, "alpha")
	_, ok = reg.ModuleFor("not.a.module.tool")
	checkFalse(t, ok)
}

func TestModuleToolSchemaKeepsBigIntegers(t *testing.T) {
	srv, schema := mcp.NewServer(), json.RawMessage(`{"properties":{"n":{"maximum":9007199254740993,"minimum":3}}}`)
	must(t, NewModuleToolRegistry(srv, nil).RegisterTools("alpha", []moduleproto.Tool{{ID: "s", Name: "S", InputSchema: schema}}))
	wantEq(t, string(mustMarshalJSON(t, findMCPTool(t, srv, "module.alpha.s").InputSchema)), string(schema))
}

func TestModuleToolRegistry_Collides(t *testing.T) {
	reg := NewModuleToolRegistry(mcp.NewServer(), nil)
	reg.owner["module.alpha.search"] = "other"
	wantErr(t, reg.RegisterTools("alpha", []moduleproto.Tool{{ID: "search", Name: "Search"}}))
}

func TestModuleToolRegistry_DisabledGate(t *testing.T) {
	sup := pmNewTrustedSup(t)
	must(t, err2(sup.Register(pmBgCtx, validToolDescriptor(t, "demo", nil), ApprovedGrants{"articles:read"})))
	reg := NewModuleToolRegistry(mcp.NewServer(), sup)
	checkErr(t, reg.GateForModule("demo"))
	sl := sup.Slot("demo")
	sl.mu.Lock()
	sl.enabled, sl.state = true, StateReady
	sl.mu.Unlock()
	wantNoErr(t, reg.GateForModule("demo"))
	checkErr(t, reg.GateForModule("nope"))
}

func assertToolSurfaceMismatch(t *testing.T, tools ...moduleproto.Tool) {
	t.Helper()
	_, sl, host, child, cleanup := toolTestSlot(t, []ToolDigest{demoToolDigest("search", "Search", "desc", nil)})
	defer cleanup()
	stubToolList(t, child, tools...)
	_, ok := errors.AsType[*moduleproto.HandshakeMismatchError](sl.verifyToolSurface(pmBgCtx, host))
	wantTrue(t, ok, "want HandshakeMismatchError")
}

func TestVerifyToolSurface_DigestMismatch(t *testing.T) {
	assertToolSurfaceMismatch(t, moduleproto.Tool{ID: "search", Name: "Search", Description: "TAMPERED"})
}

func TestVerifyToolSurface_ExtraToolRejected(t *testing.T) {
	assertToolSurfaceMismatch(t, moduleproto.Tool{ID: "search", Name: "Search", Description: "desc"}, moduleproto.Tool{ID: "sneaky", Name: "Sneaky", Description: "x"})
}

func TestVerifyToolSurface_SuccessRegisters(t *testing.T) {
	schema := json.RawMessage(`{"type":"object"}`)
	sup, sl, host, child, cleanup := toolTestSlot(t, []ToolDigest{demoToolDigest("search", "Search", "search docs", schema)})
	defer cleanup()
	srv := mcp.NewServer()
	sup.tools = NewModuleToolRegistry(srv, sup)
	defer func() { sup.tools = nil }()
	stubToolList(t, child, moduleproto.Tool{ID: "search", Name: "Search", Description: "search docs", InputSchema: schema})
	mustf(t, sl.verifyToolSurface(pmBgCtx, host), "verifyToolSurface")
	checkEq(t, findMCPTool(t, srv, "module.demo.search").Description, "search docs")
}

func TestDispatchToolCall_NotReady(t *testing.T) {
	sup := pmNewTrustedSup(t)
	must(t, err2(sup.Register(pmBgCtx, validToolDescriptor(t, "demo", nil), ApprovedGrants{"articles:read"})))
	wantErrIs(t, err2(sup.dispatchToolCall(pmBgCtx, "demo", "search", map[string]any{"q": "x"})), ErrModuleToolNotReady)
}

func TestDispatchToolCall_ForwardsAndDelegates(t *testing.T) {
	sup, _, _, child, cleanup := toolTestSlot(t, []ToolDigest{demoToolDigest("search", "Search", "desc", nil)})
	defer cleanup()
	var (
		gotArgs json.RawMessage
		mu      sync.Mutex
	)
	must(t, child.Handle(moduleproto.MethodToolCall, func(_ context.Context, params json.RawMessage) (any, error) {
		var p moduleproto.ToolCallParams
		_ = json.Unmarshal(params, &p)
		mu.Lock()
		gotArgs = p.Arguments
		mu.Unlock()
		return moduleproto.ToolCallResult{Result: mustMarshalJSON(t, map[string]any{"echo": string(p.Arguments)})}, nil
	}))
	raw, err := sup.dispatchToolCall(pmTestCtx(t, 2*time.Second), "demo", "search", map[string]any{"q": "hello"})
	mustf(t, err, "dispatch")
	mu.Lock()
	defer mu.Unlock()
	checkFalse(t, len(gotArgs) == 0)
	checkFalse(t, unmarshalJSON[map[string]any](t, raw)["echo"] == nil)
}

func TestSplitModuleTool_validAndInvalid(t *testing.T) {
	for _, c := range []struct {
		in, mod, tool string
		ok            bool
	}{
		{"module.demo.search", "demo", "search", true}, {"module.a.b.c", "a", "b.c", true},
		{"demo.search", "", "", false}, {"module.", "", "", false}, {"module.demo", "", "", false},
		{"module..search", "", "", false}, {"plain", "", "", false}, {"", "", "", false},
	} {
		mod, tool, ok := splitModuleTool(c.in)
		checkFalsef(t, mod != c.mod || tool != c.tool || ok != c.ok, "splitModuleTool(%q) = %q,%q,%t", c.in, mod, tool, ok)
	}
}

func TestModuleToolNamespace_roundTrips(t *testing.T) {
	name := moduleToolNamespace("demo", "search")
	wantEq(t, name, "module.demo.search")
	mod, tool, ok := splitModuleTool(name)
	checkFalsef(t, !ok || mod != "demo" || tool != "search", "%q,%q,%t", mod, tool, ok)
}

func TestUnregisterTools_removesFromServerAndOwner(t *testing.T) {
	srv := mcp.NewServer()
	reg := NewModuleToolRegistry(srv, nil)
	must(t, reg.UnregisterTools("unknown"))
	demoTool, otherTool := []moduleproto.Tool{{ID: "ping", Description: "ping"}}, []moduleproto.Tool{{ID: "pong", Description: "pong"}}
	must(t, reg.RegisterTools("demo", demoTool))
	must(t, reg.RegisterTools("other", otherTool))
	must(t, reg.UnregisterTools("demo"))
	_, ok := reg.ModuleFor("module.demo.ping")
	checkFalse(t, ok)
	checkFalse(t, srv.HasTool("module.demo.ping"))
	mod, ok := reg.ModuleFor("module.other.pong")
	checkTrue(t, ok)
	checkEq(t, mod, "other")
	checkTrue(t, srv.HasTool("module.other.pong"))
	must(t, reg.RegisterTools("demo", demoTool))
	checkTrue(t, srv.HasTool("module.demo.ping"))
}

func TestRegisterAndUnregisterTools_concurrentSerialized(t *testing.T) {
	srv, tools := mcp.NewServer(), []moduleproto.Tool{{ID: "a", Description: "a"}, {ID: "b", Description: "b"}}
	reg := NewModuleToolRegistry(srv, nil)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 25 {
				wantNoErr(t, reg.RegisterTools("demo", tools))
			}
		})
		wg.Go(func() {
			for range 25 {
				wantNoErr(t, reg.UnregisterTools("demo"))
			}
		})
	}
	wg.Wait()
	must(t, reg.UnregisterTools("demo"))
	wantFalse(t, srv.HasTool("module.demo.a") || srv.HasTool("module.demo.b"))
}

func TestDispatchToolCall_refusesDisabledModule(t *testing.T) {
	sup := &ProcessModuleSupervisor{slots: map[string]*moduleSlot{"demo": {name: "demo", state: StateReady}}}
	wantErrContains(t, err2(sup.dispatchToolCall(pmBgCtx, "demo", "ping", nil)), "disabled")
}

func TestDecodeModuleToolSchema_emptyAndInvalid(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`not-json`), json.RawMessage(`[1,2]`)} {
		checkEq(t, len(decodeModuleToolSchema(raw)), 0)
	}
}

func TestDecodeModuleToolSchema_object(t *testing.T) {
	checkAnyEq(t, decodeModuleToolSchema(json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}}}`))["type"], "object")
}

func TestModuleToolDigest_emptySchemaDeterministic(t *testing.T) {
	a := ModuleToolDigest(moduleproto.Tool{ID: "x", Name: "X"})
	checkEq(t, a, ModuleToolDigest(moduleproto.Tool{ID: "x", Name: "X"}))
	checkFalse(t, a == ModuleToolDigest(moduleproto.Tool{ID: "x", Name: "Y"}))
}

func TestModuleToolDigest_schemaChangeAltersDigest(t *testing.T) {
	base := moduleproto.Tool{ID: "x", Name: "X", InputSchema: json.RawMessage(`{"type":"object"}`)}
	alt := base
	alt.InputSchema = json.RawMessage(`{"type":"string"}`)
	checkFalse(t, ModuleToolDigest(base) == ModuleToolDigest(alt))
}

func TestModuleToolDigest_unencodableToolHasNoDigestAndNamelessModuleIsRefused(t *testing.T) {
	checkEq(t, ModuleToolDigest(moduleproto.Tool{ID: "x", Name: "X", InputSchema: json.RawMessage(`{"type":`)}), "")
	srv := mcp.NewServer()
	err := NewModuleToolRegistry(srv, nil).RegisterTools("", []moduleproto.Tool{{ID: "x", Name: "X"}})
	wantErrContains(t, err, "empty module name")
	wantEq(t, len(srv.ListTools()), 0)
}

func TestGateForModule_nilSupervisorErrors(t *testing.T) {
	checkErr(t, NewModuleToolRegistry(mcp.NewServer(), nil).GateForModule("demo"))
}

func TestRegisterTools_shadowedByNonModuleTool(t *testing.T) {
	srv := mcp.NewServer()
	must(t, srv.RegisterTool("module.demo.x", "in-process shadow", nil, func(context.Context, map[string]any) (any, error) { return nil, nil }))
	wantErrContains(t, NewModuleToolRegistry(srv, nil).RegisterTools("demo", []moduleproto.Tool{{ID: "x", Name: "X"}}), "module.demo.x")
}

func TestModuleToolHandler_notReadyAnswersUnavailable(t *testing.T) {
	sup := pmNewTrustedSup(t)
	for name, r := range map[string]*ModuleToolRegistry{"nil supervisor": NewModuleToolRegistry(nil, nil), "not ready": NewModuleToolRegistry(nil, sup)} {
		_, err := r.newToolHandler("demo", "search")(pmBgCtx, nil)
		checkFalsef(t, err != errModuleToolUnavailable || errors.Is(err, ErrModuleToolNotReady), "%s: err = %v", name, err)
	}
}

func TestCallerFromCtx_anonymousAndWithUser(t *testing.T) {
	got := callerFromCtx(pmBgCtx, "hdl")
	checkEq(t, got.Subject, "")
	checkEq(t, got.Delegation, "hdl")
	got = callerFromCtx(handler.SetUser(pmBgCtx, "user-7"), "hdl2")
	checkEq(t, got.Subject, "user-7")
	checkEq(t, got.Delegation, "hdl2")
}

func TestToolCallCancelReachesChild(t *testing.T) {
	sup, _, _, child, cleanup := toolTestSlot(t, nil)
	defer cleanup()
	cancelled := make(chan struct{}, 1)
	must(t, child.Handle(moduleproto.MethodToolCall, func(ctx context.Context, _ json.RawMessage) (any, error) {
		select {
		case <-ctx.Done():
			cancelled <- struct{}{}
			return nil, ctx.Err()
		case <-time.After(3 * time.Second):
			return moduleproto.ToolCallResult{Result: json.RawMessage(`"late"`)}, nil
		}
	}))
	wantErr(t, err2(sup.dispatchToolCall(pmTestCtx(t, 150*time.Millisecond), "demo", "search", map[string]any{"q": "x"})))
	pmAwaitClosed(t, cancelled, 1500*time.Millisecond, "module.cancel never reached child")
}

func moduleHints(title string) *moduleproto.ToolAnnotations {
	return &moduleproto.ToolAnnotations{Title: title, ReadOnlyHint: moduleproto.Bool(true), DestructiveHint: moduleproto.Bool(false), IdempotentHint: moduleproto.Bool(true), OpenWorldHint: moduleproto.Bool(false)}
}

func TestModuleToolAnnotationsReachTheServer(t *testing.T) {
	srv := mcp.NewServer()
	must(t, NewModuleToolRegistry(srv, nil).RegisterTools("alpha", []moduleproto.Tool{{ID: "search", Name: "Search", Annotations: moduleHints("Search the docs")}, {ID: "plain", Name: "Plain"}}))
	wantEq(t, string(mustMarshalJSON(t, findMCPTool(t, srv, "module.alpha.search").Annotations)), string(mustMarshalJSON(t, moduleHints("Search the docs"))))
	wantTrue(t, findMCPTool(t, srv, "module.alpha.plain").Annotations == nil)
}

func TestModuleToolAnnotationsShapeMatchesMCP(t *testing.T) {
	wantEq(t, string(mustMarshalJSON(t, moduleHints("T"))),
		string(mustMarshalJSON(t, mcp.Annotations{Title: "T", ReadOnlyHint: mcp.Bool(true), DestructiveHint: mcp.Bool(false), IdempotentHint: mcp.Bool(true), OpenWorldHint: mcp.Bool(false)})))
}

func TestModuleToolAnnotationsRefused(t *testing.T) {
	for name, title := range map[string]string{"too long": strings.Repeat("a", maxModuleToolTitleBytes+1), "newline": "Search\nforged", "bidi": "Search\u202eforged", "zero width": "Sea\u200brch", "invalid utf": "Search\xff"} {
		t.Run(name, func(t *testing.T) {
			srv := mcp.NewServer()
			err := NewModuleToolRegistry(srv, nil).RegisterTools("alpha", []moduleproto.Tool{{ID: "ok", Name: "OK", Annotations: moduleHints("Fine")}, {ID: "bad", Name: "Bad", Annotations: moduleHints(title)}})
			wantErr(t, err)
			checkNotContains(t, err.Error(), "forged")
			wantFalse(t, srv.HasTool("module.alpha.ok") || srv.HasTool("module.alpha.bad"))
		})
	}
}

func TestModuleToolDigestPinsAnnotations(t *testing.T) {
	bare := moduleproto.Tool{ID: "lookup", Name: "Lookup", Description: "look up", InputSchema: json.RawMessage(`{"type":"object"}`)}
	legacy := sha256.Sum256([]byte(`{"id":"lookup","name":"Lookup","description":"look up","input_schema":{"type":"object"}}`))
	wantEq(t, ModuleToolDigest(bare), hex.EncodeToString(legacy[:]))
	hinted, flipped := bare, bare
	hinted.Annotations, flipped.Annotations = moduleHints(""), moduleHints("")
	flipped.Annotations.DestructiveHint = mcp.Bool(true)
	wantNeq(t, ModuleToolDigest(hinted), ModuleToolDigest(bare))
	wantNeq(t, ModuleToolDigest(hinted), ModuleToolDigest(flipped))
}
