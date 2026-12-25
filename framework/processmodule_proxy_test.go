package framework

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/moduleproto"
	"github.com/DonaldMurillo/gofastr/framework/access"
)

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
