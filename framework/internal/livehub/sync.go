package livehub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

type syncSub struct {
	I   int    `json:"i"`
	D   string `json:"d"`
	Tag string `json:"tag"`
}

type syncRequest struct {
	C      string                       `json:"c"`
	G      uint64                       `json:"g"` // the page's sync number, so every replica orders its syncs
	Subs   []syncSub                    `json:"subs"`
	Recs   map[string]map[string]string `json:"recs"`
	Fields map[string][]string          `json:"fields"`
	Drop   []int                        `json:"drop"`
}

type regionOut struct {
	Tag  string      `json:"tag"`
	HTML render.HTML `json:"html"`
}

type recordOut struct {
	V string                 `json:"v"`
	F map[string]render.HTML `json:"f,omitempty"`
}

type syncResponse struct {
	Subs map[string]regionOut            `json:"subs"`
	Gone []int                           `json:"gone"`
	Recs map[string]map[string]recordOut `json:"recs"`
	Lost map[string][]string             `json:"lost"`
}

// errGone marks a region or record the caller may no longer read.
var errGone = errors.New("live: gone")

// statusCanceled answers a sync whose caller hung up mid-read. Nobody
// reads the answer; it is not a server fault, so it logs nothing, and
// like any failure it takes back what the sync registered.
const statusCanceled = 499

// statusError is an error carrying the HTTP status a handler answers.
type statusError interface{ StatusCode() int }

// gone reports whether err means the caller cannot read what it asked
// for: not found, refused, 401 or 403.
func gone(err error) bool {
	if errors.Is(err, errGone) || errors.Is(err, sql.ErrNoRows) || errors.Is(err, crud.ErrForbidden) || crud.IsNotFound(err) {
		return true
	}
	var se statusError
	if errors.As(err, &se) {
		switch se.StatusCode() {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return true
		}
	}
	return false
}

// crossSite reports a request another origin made. The live endpoints
// answer it 403, so a forged form post cannot write as its victim.
func crossSite(r *http.Request) bool {
	return !netguard.OriginAllowed(r, nil) || handler.IsCrossSiteRequest(r)
}

// reasonUpdatedElsewhere is the error a 409 mutation answer carries.
var reasonUpdatedElsewhere = i18n.Define("live.updated_elsewhere", "Updated elsewhere")

// reasonBackToPage links a failed form post back to its page.
var reasonBackToPage = i18n.Define("live.back_to_page", "Back to the page")

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(`{"error":"internal server error"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

// errorJSON answers status with the shared error body, in the request's
// locale.
func errorJSON(w http.ResponseWriter, r *http.Request, status int) {
	msg := i18n.StatusPhrase(status).Text(r.Context())
	if msg == "" {
		msg = http.StatusText(status)
	}
	writeJSON(w, handler.ErrorStatus(status), handler.ErrorBody(status, msg, ""))
}

// ServeSync answers POST /__gofastr/live: it registers the listed
// subscriptions' topics on the caller's connection, then renders each one
// as the caller and returns only what changed.
func (h *Hub) ServeSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		errorJSON(w, r, http.StatusMethodNotAllowed)
		return
	}
	if crossSite(r) {
		errorJSON(w, r, http.StatusForbidden)
		return
	}
	if !handler.IsJSONContentType(r.Header.Get("Content-Type")) {
		errorJSON(w, r, http.StatusUnsupportedMediaType)
		return
	}
	var req syncRequest
	if err := handler.DecodeStrict(http.MaxBytesReader(w, r.Body, MaxSyncBody), &req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			errorJSON(w, r, http.StatusRequestEntityTooLarge)
			return
		}
		errorJSON(w, r, http.StatusBadRequest)
		return
	}
	if status := h.checkSync(req); status != http.StatusOK {
		errorJSON(w, r, status)
		return
	}
	resp, status := h.sync(r.Context(), req)
	if status != http.StatusOK {
		errorJSON(w, r, status)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// checkSync refuses, before anything registers, a sync past a bound
// (413) or holding a record of an entity no field renders or with an id
// that is not a value of the entity's key (400). The read that follows
// registration takes every held id of an entity in one IN list, so an id
// it would refuse, or more ids than an IN list takes, is refused here.
func (h *Hub) checkSync(req syncRequest) int {
	if len(req.Subs) > MaxSubsPerConn || len(req.Drop) > MaxSubsPerConn {
		return http.StatusRequestEntityTooLarge
	}
	if status := h.checkRecs(req.Recs); status != http.StatusOK {
		return status
	}
	if req.C != "" && req.G == 0 {
		return http.StatusBadRequest
	}
	return http.StatusOK
}

// checkRecs checks a sync's held records against the bounds and each
// entity's key.
func (h *Hub) checkRecs(recs map[string]map[string]string) int {
	n := 0
	for entity, ids := range recs {
		if n += len(ids); n > MaxRecsPerSync || len(ids) > filter.MaxINListEntries {
			return http.StatusRequestEntityTooLarge
		}
		if !h.holdable(entity) || !h.validIDs(entity, ids) {
			return http.StatusBadRequest
		}
	}
	return http.StatusOK
}

// validIDs reports whether every id is well formed and a value of
// entity's key.
func (h *Hub) validIDs(entity string, ids map[string]string) bool {
	for id := range ids {
		if !validID(id) || h.env.CheckID != nil && h.env.CheckID(entity, id) != nil {
			return false
		}
	}
	return true
}

type plannedSub struct {
	num    int
	tag    string
	spec   *RegionSpec
	params map[string]string
}

// syncRun is one sync request as it is answered.
type syncRun struct {
	h       *Hub
	ctx     context.Context
	uid     string
	req     syncRequest
	resp    syncResponse
	cs      *connState // the caller's stream, when this replica holds it
	tracked bool       // the sync registers on cs before it reads
	remote  bool       // another replica holds the stream: install there after the read
	seen    map[string]uint64
	reg     map[int]*subState // what this sync registered on cs
	planned []plannedSub
	drops   []int // the drop list and the regions found gone
	fields  map[string][]*FieldSpec
}

func (h *Hub) sync(ctx context.Context, req syncRequest) (_ syncResponse, status int) {
	uid := viewer(ctx)
	run := &syncRun{h: h, ctx: ctx, uid: uid, req: req,
		resp: syncResponse{Subs: map[string]regionOut{}, Gone: []int{}, Recs: map[string]map[string]recordOut{}, Lost: map[string][]string{}}}
	// A replica that cannot hear the others would register what no write
	// elsewhere ever marks: the page retries the sync.
	if req.C != "" && h.fan.active() && h.listen() != nil {
		return run.resp, http.StatusServiceUnavailable
	}
	run.locate()
	run.plan()
	// Register before read: a write that commits after this point marks
	// the subscription stale, so a read that missed it is read again.
	if run.tracked {
		switch err := run.register(); {
		case errors.Is(err, errTooMany):
			return run.resp, http.StatusRequestEntityTooLarge
		case errors.Is(err, errSuperseded):
			return run.resp, http.StatusConflict
		case err != nil:
			run.tracked = false
		}
		defer run.dropRegisteredUnless(&status)
	}
	if run.remote {
		// What this replica heard before the read: the stream's replica
		// matches every later change against what the install puts there.
		run.seen = h.fan.heardSoFar()
	}
	if h.afterRegister != nil {
		h.afterRegister()
	}
	if status := run.renderRegions(); status != http.StatusOK {
		return run.resp, status
	}
	sort.Ints(run.resp.Gone)
	if status = run.readAllRecords(); status != http.StatusOK {
		return run.resp, status
	}
	return run.resp, run.settle()
}

// locate finds the caller's stream: held here for the caller, tracked;
// held by another replica, remote; and the regions it drops.
func (s *syncRun) locate() {
	if cs, held := s.h.conn(s.req.C); held {
		s.cs, s.tracked = cs, cs.conn.UserID() == s.uid
	} else {
		s.remote = s.req.C != "" && s.h.fan.active()
	}
	for _, num := range s.req.Drop {
		if num != recordsSub {
			s.drops = append(s.drops, num)
		}
	}
}

// settle, after a read that succeeded, stops listening to the records
// the caller lost, or sends the install to the stream's replica; an
// install that did not leave answers 503 and the page retries.
func (s *syncRun) settle() int {
	if s.tracked && len(s.resp.Lost) > 0 {
		s.forgetLost()
	}
	if !s.remote {
		return http.StatusOK
	}
	if err := s.install(); err != nil {
		s.h.env.Logger.Warn("live: an install for another replica's stream did not leave; the page retries", "err", err)
		return http.StatusServiceUnavailable
	}
	return http.StatusOK
}

// plan verifies each listed region; one that fails is gone.
func (s *syncRun) plan() {
	for _, sub := range s.req.Subs {
		if sub.I == recordsSub {
			continue
		}
		d, ok := s.h.verify(s.uid, sub.D)
		spec := s.h.region(d.Name)
		if !ok || spec == nil {
			s.markGone(sub.I)
			continue
		}
		s.planned = append(s.planned, plannedSub{num: sub.I, tag: sub.Tag, spec: spec, params: d.Params})
	}
}

func (s *syncRun) markGone(num int) {
	s.resp.Gone = append(s.resp.Gone, num)
	s.drops = append(s.drops, num)
}

// forget unregisters a region the render found gone, unless a newer sync
// of the stream has registered it since.
func (s *syncRun) forget(num int) {
	s.resp.Gone = append(s.resp.Gone, num)
	s.drops = append(s.drops, num)
	if s.tracked {
		s.h.settleSub(s.cs, num, s.reg[num], nil)
	}
}

// subscriptions is every planned region's topics, less the gone ones,
// and the held records' topics, less lost.
func (s *syncRun) subscriptions(lost map[string][]string) map[int][]string {
	out := make(map[int][]string, len(s.planned)+1)
	for _, p := range s.planned {
		if !slices.Contains(s.drops, p.num) {
			out[p.num] = s.h.regionTopics(p.spec, p.params, s.uid)
		}
	}
	// recs, when present, is every record the page holds.
	if s.req.Recs != nil {
		out[recordsSub] = s.recordTopics(lost)
	}
	return out
}

// register drops the regions that left or are gone and puts every planned
// region's topics, and the held records' topics, on the connection, all
// or nothing.
func (s *syncRun) register() error {
	reg, err := s.h.admit(s.cs, s.subscriptions(nil), s.drops, s.req.G)
	s.reg = reg
	return err
}

// install sends what this sync registers to the replica holding the
// stream, after the read, and waits until the backend took it.
func (s *syncRun) install() error {
	subs := s.subscriptions(s.resp.Lost)
	if len(subs) == 0 && len(s.drops) == 0 {
		return nil
	}
	return s.h.fan.publishInstall(wireInstall{Conn: s.req.C, User: s.uid, Gen: s.req.G, Subs: subs, Drop: s.drops, Seen: s.seen})
}

// recordTopics are the topics of the held records, less lost ones.
func (s *syncRun) recordTopics(lost map[string][]string) []string {
	var out []string
	for _, entity := range sortedKeys(s.req.Recs) {
		for _, id := range sortedKeys(s.req.Recs[entity]) {
			if !contains(lost[entity], id) {
				out = append(out, recordTopic(entity, id))
			}
		}
	}
	return out
}

// forgetLost stops listening to the records the caller can no longer
// read, so their writes stop reaching its stream, unless a newer sync of
// the stream has registered its records since.
func (s *syncRun) forgetLost() {
	if s.req.Recs == nil {
		return
	}
	s.h.settleSub(s.cs, recordsSub, s.reg[recordsSub], s.recordTopics(s.resp.Lost))
}

// dropRegisteredUnless takes back every subscription this sync
// registered when it fails after registering: it never learned which
// regions and records the viewer may still read, and the page syncs
// again. A subscription a newer sync has registered since stays.
func (s *syncRun) dropRegisteredUnless(status *int) {
	if *status == http.StatusOK || !s.tracked {
		return
	}
	for num, own := range s.reg {
		s.h.settleSub(s.cs, num, own, nil)
	}
}

// renderRegions renders each planned region as the caller and keeps
// the ones whose content tag changed.
func (s *syncRun) renderRegions() int {
	for _, p := range s.planned {
		html, err := p.spec.Render(s.ctx, p.params)
		if err != nil {
			if s.ctx.Err() != nil {
				return statusCanceled
			}
			if !gone(err) {
				s.h.env.Logger.Error("live: region render failed", "region", p.spec.Name, "err", err)
				return http.StatusInternalServerError
			}
			s.forget(p.num)
			continue
		}
		if tag := contentTag(html); tag != p.tag {
			s.resp.Subs[itoa(p.num)] = regionOut{Tag: tag, HTML: html}
		}
	}
	return http.StatusOK
}

func (s *syncRun) readAllRecords() int {
	for _, entity := range sortedKeys(s.req.Recs) {
		held := s.req.Recs[entity]
		if len(held) == 0 {
			continue
		}
		if err := s.readEntity(entity, held); err != nil {
			if s.ctx.Err() != nil {
				return statusCanceled
			}
			s.h.env.Logger.Error("live: record read failed", "entity", entity, "err", err)
			return http.StatusInternalServerError
		}
	}
	return http.StatusOK
}

// readEntity answers the held records of entity: a new version with its
// fields, or lost when the caller can no longer read the record.
func (s *syncRun) readEntity(entity string, held map[string]string) error {
	rows, err := s.h.readRecords(s.ctx, entity, held)
	if gone(err) {
		s.resp.Lost[entity] = sortedKeys(held)
		return nil
	}
	if err != nil {
		return err
	}
	for _, id := range sortedKeys(held) {
		row, ok := rows[id]
		if !ok {
			s.resp.Lost[entity] = append(s.resp.Lost[entity], id)
			continue
		}
		if v := s.h.Version(entity, row); v != held[id] {
			s.putRecord(entity, id, v, row)
		}
	}
	return nil
}

func (s *syncRun) putRecord(entity, id, v string, row map[string]any) {
	out := recordOut{V: v, F: map[string]render.HTML{}}
	for _, f := range s.fieldsOf(entity) {
		out.F[f.Column] = f.Render(s.ctx, row)
	}
	if s.resp.Recs[entity] == nil {
		s.resp.Recs[entity] = map[string]recordOut{}
	}
	s.resp.Recs[entity][id] = out
}

// fieldsOf is the registered fields the sync asked for on entity, each
// once, worked out once per entity.
func (s *syncRun) fieldsOf(entity string) []*FieldSpec {
	if fs, ok := s.fields[entity]; ok {
		return fs
	}
	var fs []*FieldSpec
	seen := map[string]bool{}
	for _, col := range s.req.Fields[entity] {
		if f := s.h.field(entity, col); f != nil && !seen[col] {
			seen[col] = true
			fs = append(fs, f)
		}
	}
	if s.fields == nil {
		s.fields = map[string][]*FieldSpec{}
	}
	s.fields[entity] = fs
	return fs
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// readRecords loads the held records of entity in one scoped list read.
func (h *Hub) readRecords(ctx context.Context, entity string, held map[string]string) (map[string]map[string]any, error) {
	rd, err := h.env.Reader(ctx, entity)
	if err != nil {
		return nil, err
	}
	key := h.keyColumn(entity)
	ids := sortedKeys(held)
	rows, err := rd.List(crud.ListOptions{Where: &filter.Predicate{Field: key, Op: filter.OpIn, Values: ids}, Limit: len(ids)})
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		if id, ok := rowKey(row, key); ok {
			out[id] = row
		}
	}
	return out, nil
}

// regionTopics is what a region subscription listens to for viewer uid.
func (h *Hub) regionTopics(spec *RegionSpec, params map[string]string, uid string) []string {
	var out []string
	for _, d := range spec.Deps {
		specific := false
		for _, col := range d.By {
			if v, ok := params[col]; ok {
				out = append(out, h.valueTopic(d.Entity, col, v))
				specific = true
			}
		}
		if d.Actor != "" && uid != "" {
			out = append(out, h.valueTopic(d.Entity, d.Actor, uid))
			specific = true
		}
		if !specific {
			out = append(out, entityTopic(d.Entity))
		}
	}
	return out
}

func (h *Hub) unregister(cs *connState, num int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropSubLocked(cs, num)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
