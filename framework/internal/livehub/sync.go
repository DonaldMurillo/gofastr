package livehub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// syncRegion is one region a page holds: its number in the request,
// its descriptor and the content tag it shows.
type syncRegion struct {
	I   int    `json:"i"`
	D   string `json:"d"`
	Tag string `json:"tag"`
}

type syncRequest struct {
	Regions []syncRegion                 `json:"regions"`
	Recs    map[string]map[string]string `json:"recs"`
	Fields  map[string][]string          `json:"fields"`
	Values  []string                     `json:"values"` // channel addresses whose value the page shows
}

type regionOut struct {
	Tag  string      `json:"tag"`
	HTML render.HTML `json:"html"`
}

type recordOut struct {
	V string                 `json:"v"`
	F map[string]render.HTML `json:"f,omitempty"`
}

// valueOut is a channel value as the viewer's audience reads it.
type valueOut struct {
	V string          `json:"v"`
	O json.RawMessage `json:"o"`
}

type syncResponse struct {
	Regions map[string]regionOut            `json:"regions"`
	Gone    []int                           `json:"gone"`
	Recs    map[string]map[string]recordOut `json:"recs"`
	Lost    map[string][]string             `json:"lost"`
	Values  map[string]valueOut             `json:"values"`
	Denied  []string                        `json:"denied"` // value addresses the viewer may not read
}

// errGone marks a region or record the caller may no longer read.
var errGone = errors.New("live: gone")

// statusCanceled answers a sync whose caller hung up mid-read. Nobody
// reads the answer; it is not a server fault, so it logs nothing.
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

// Sync bounds.
const (
	MaxRegionsPerSync = 256 // regions one sync renders
	// MaxSyncAnswer is the bytes of region HTML, record fields and
	// values one sync answers, counted as JSON encodes them; past it the
	// sync answers 413.
	MaxSyncAnswer = 4 << 20
	// syncDeadline bounds one sync's joins, renders and reads, as
	// admitDeadline bounds a stream's admission.
	syncDeadline = 5 * time.Second
)

// ServeSync answers POST /__gofastr/live. It holds no state: it runs the
// join of every channel a listed region follows, once per address, and
// renders as the viewer each region every join admits, returning only
// what changed; then it reads the held records through the scoped reader
// and the listed channel values as the viewer's audience.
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

// checkSync refuses, before anything is read, a sync past a bound (413)
// or naming an empty value address or one past MaxAddr (400). A held
// record nobody can hold is not refused: the sync answers it lost, as it
// answers a record the viewer may not read.
func (h *Hub) checkSync(req syncRequest) int {
	if len(req.Regions) > MaxRegionsPerSync || len(req.Values) > MaxJoin {
		return http.StatusRequestEntityTooLarge
	}
	for _, a := range req.Values {
		if a == "" || len(a) > MaxAddr {
			return http.StatusBadRequest
		}
	}
	return h.checkRecs(req.Recs)
}

// checkRecs checks a sync's held records against the bounds: more ids of
// one entity than an IN list takes, or more than MaxRecsPerSync in all.
func (h *Hub) checkRecs(recs map[string]map[string]string) int {
	n := 0
	for _, ids := range recs {
		if n += len(ids); n > MaxRecsPerSync || len(ids) > filter.MaxINListEntries {
			return http.StatusRequestEntityTooLarge
		}
	}
	return http.StatusOK
}

// holdableIDs splits held into the ids the read may take, well formed
// values of the key of an entity some field renders, and the rest,
// sorted. The read takes every held id of an entity in one IN list, so
// an id it would refuse never reaches it.
func (h *Hub) holdableIDs(entity string, held map[string]string) (ok map[string]string, bad []string) {
	if !h.holdable(entity) {
		return nil, sortedKeys(held)
	}
	ok = make(map[string]string, len(held))
	for id, v := range held {
		if validID(id) && (h.env.CheckID == nil || h.env.CheckID(entity, id) == nil) {
			ok[id] = v
		} else {
			bad = append(bad, id)
		}
	}
	sort.Strings(bad)
	return ok, bad
}

// syncRun is one sync request as it is answered.
type syncRun struct {
	h      *Hub
	ctx    context.Context
	uid    string
	req    syncRequest
	resp   syncResponse
	fields map[string][]*FieldSpec
	// renders is the name and params of each region the sync lists, at
	// most MaxRegionsPerSync, so a second entry of one is refused.
	renders map[renderKey]bool
	// size is the bytes the answer holds so far (MaxSyncAnswer).
	size int
}

// renderKey names a region render in one sync: its name and its params
// as JSON.
type renderKey struct{ name, params string }

// regionRender is a region rendered in a sync: its HTML and content tag,
// or gone.
type regionRender struct {
	html render.HTML
	tag  string
	gone bool
}

func (h *Hub) newSyncRun(ctx context.Context, req syncRequest) *syncRun {
	return &syncRun{h: h, ctx: ctx, uid: viewer(ctx), req: req, renders: map[renderKey]bool{},
		resp: syncResponse{Regions: map[string]regionOut{}, Gone: []int{}, Recs: map[string]map[string]recordOut{},
			Lost: map[string][]string{}, Values: map[string]valueOut{}, Denied: []string{}}}
}

// sync answers req within syncDeadline: past it 503, which the page
// splits and retries, and to a caller that hung up statusCanceled.
func (h *Hub) sync(ctx context.Context, req syncRequest) (syncResponse, int) {
	caller := ctx
	ctx, cancel := context.WithTimeout(WithJoinMemo(ctx), syncDeadline)
	defer cancel()
	resp, status := h.newSyncRun(ctx, req).answer()
	if status == statusCanceled && caller.Err() == nil {
		status = http.StatusServiceUnavailable
	}
	return resp, status
}

func (s *syncRun) answer() (syncResponse, int) {
	if status := s.renderRegions(); status != http.StatusOK {
		return s.resp, status
	}
	sort.Ints(s.resp.Gone)
	if status := s.readAllRecords(); status != http.StatusOK {
		return s.resp, status
	}
	if status := s.readValues(); status != http.StatusOK {
		return s.resp, status
	}
	// A caller that hung up mid-read gets nothing, and nothing logs.
	if s.ctx.Err() != nil {
		return s.resp, statusCanceled
	}
	return s.resp, http.StatusOK
}

// audience runs the join of ch at p once per address per request, for
// the regions nested in a listed one too.
func (s *syncRun) audience(ch *ChannelSpec, p map[string]string) (string, string) {
	addr, err := address(ch, p)
	if err != nil {
		return "", ""
	}
	return addr, s.h.joinOnce(s.ctx, ch, p, addr)
}

// admitted reports whether the viewer joins every channel spec follows
// at p.
func (s *syncRun) admitted(spec *RegionSpec, p map[string]string) bool {
	for _, ch := range spec.Channels {
		if _, aud := s.audience(ch, p); aud == "" {
			return false
		}
	}
	return true
}

// renderRegions renders each listed region the viewer is admitted to and
// keeps the ones whose content tag changed; a region whose descriptor
// does not verify, whose join refuses or whose render says gone is gone.
// A sync listing one name and params twice answers 400 before any join
// or render.
func (s *syncRun) renderRegions() int {
	ds, status := s.verifyRegions()
	if status != http.StatusOK {
		return status
	}
	for i, rg := range s.req.Regions {
		if s.ctx.Err() != nil {
			return statusCanceled
		}
		if status := s.renderRegion(rg, ds[i]); status != http.StatusOK {
			return status
		}
	}
	return http.StatusOK
}

// verifyRegions is the descriptor of each listed region, nil where it
// does not verify, or 400 when two name the same region and params.
func (s *syncRun) verifyRegions() ([]*descriptor, int) {
	ds := make([]*descriptor, len(s.req.Regions))
	for i, rg := range s.req.Regions {
		d, ok := s.h.verify(s.ctx, rg.D)
		if !ok {
			continue
		}
		params, _ := json.Marshal(d.Params)
		key := renderKey{d.Name, string(params)}
		if s.renders[key] {
			return nil, http.StatusBadRequest
		}
		if len(s.renders) < MaxRegionsPerSync {
			s.renders[key] = true
		}
		ds[i] = &d
	}
	return ds, http.StatusOK
}

// renderRegion renders one listed region, its verified descriptor d, into
// the response or lists it gone; a status other than 200 ends the sync
// with it, 413 once the answer passes MaxSyncAnswer.
func (s *syncRun) renderRegion(rg syncRegion, d *descriptor) int {
	if d == nil {
		s.resp.Gone = append(s.resp.Gone, rg.I)
		return http.StatusOK
	}
	out, status := s.render(*d)
	switch {
	case status != http.StatusOK:
		return status
	case out.gone:
		s.resp.Gone = append(s.resp.Gone, rg.I)
	case out.tag != rg.Tag:
		if s.over(jsonLen(string(out.html))) {
			return http.StatusRequestEntityTooLarge
		}
		s.resp.Regions[itoa(rg.I)] = regionOut{Tag: out.tag, HTML: out.html}
	}
	return http.StatusOK
}

// over adds n bytes to the answer's size and reports whether the answer
// passed MaxSyncAnswer.
func (s *syncRun) over(n int) bool {
	s.size += n
	return s.size > MaxSyncAnswer
}

// render runs the region d names as the viewer, after its joins.
func (s *syncRun) render(d descriptor) (regionRender, int) {
	spec := s.h.region(d.Name)
	if spec == nil || !s.admitted(spec, d.Params) {
		if s.ctx.Err() != nil {
			return regionRender{}, statusCanceled
		}
		return regionRender{gone: true}, http.StatusOK
	}
	html, err := spec.Render(s.ctx, d.Params)
	if err != nil {
		if s.ctx.Err() != nil {
			return regionRender{}, statusCanceled
		}
		if !gone(err) {
			s.h.env.Logger.Error("live: region render failed", "region", spec.Name, "err", err)
			return regionRender{}, http.StatusInternalServerError
		}
		return regionRender{gone: true}, http.StatusOK
	}
	return regionRender{html: html, tag: contentTag(html)}, http.StatusOK
}

// readValues reads each listed channel value as the viewer's audience; an
// address the viewer may not join is denied.
func (s *syncRun) readValues() int {
	for _, addr := range dedupe(s.req.Values) {
		if s.ctx.Err() != nil {
			return statusCanceled
		}
		ch, p, ok := s.h.channelFor(addr)
		if !ok || ch.values == nil {
			s.resp.Denied = append(s.resp.Denied, addr)
			continue
		}
		_, aud := s.audience(ch, p)
		if aud == "" {
			if s.ctx.Err() != nil {
				return statusCanceled
			}
			s.resp.Denied = append(s.resp.Denied, addr)
			continue
		}
		rev, raw, err := s.h.readValue(s.ctx, ch, p, aud)
		switch {
		case err == nil && s.over(len(raw)):
			return http.StatusRequestEntityTooLarge
		case err == nil:
			s.resp.Values[addr] = valueOut{V: utoa(rev), O: raw}
		case s.ctx.Err() != nil:
			return statusCanceled
		case gone(err):
			s.resp.Denied = append(s.resp.Denied, addr)
		default:
			s.h.env.Logger.Error("live: channel value read failed", "channel", ch.Pattern, "err", err)
			return http.StatusInternalServerError
		}
	}
	return http.StatusOK
}

func (s *syncRun) readAllRecords() int {
	for _, entity := range sortedKeys(s.req.Recs) {
		if s.ctx.Err() != nil {
			return statusCanceled
		}
		held, bad := s.h.holdableIDs(entity, s.req.Recs[entity])
		s.lose(entity, bad)
		if len(held) == 0 {
			continue
		}
		if err := s.readEntity(entity, held); err != nil {
			return s.readFailed(entity, err)
		}
	}
	return http.StatusOK
}

// errAnswerTooBig ends a record read whose fields passed MaxSyncAnswer.
var errAnswerTooBig = errors.New("live: sync answer too big")

// readFailed is the status a failed read of entity's records ends the
// sync with, logging the failures that are the server's.
func (s *syncRun) readFailed(entity string, err error) int {
	switch {
	case s.ctx.Err() != nil:
		return statusCanceled
	case errors.Is(err, errAnswerTooBig):
		return http.StatusRequestEntityTooLarge
	}
	s.h.env.Logger.Error("live: record read failed", "entity", entity, "err", err)
	return http.StatusInternalServerError
}

// readEntity answers the held records of entity: a new version with its
// fields, or lost when the caller can no longer read the record.
func (s *syncRun) readEntity(entity string, held map[string]string) error {
	rows, err := s.h.readRecords(s.ctx, entity, held)
	if gone(err) {
		s.lose(entity, sortedKeys(held))
		return nil
	}
	if err != nil {
		return err
	}
	var lost []string
	for _, id := range sortedKeys(held) {
		row, ok := rows[id]
		if !ok {
			lost = append(lost, id)
			continue
		}
		if v := s.h.Version(entity, row); v != held[id] && !s.putRecord(entity, id, v, row) {
			return errAnswerTooBig
		}
	}
	s.lose(entity, lost)
	return nil
}

// lose answers ids of entity lost, keeping the list sorted.
func (s *syncRun) lose(entity string, ids []string) {
	if len(ids) == 0 {
		return
	}
	s.resp.Lost[entity] = append(s.resp.Lost[entity], ids...)
	sort.Strings(s.resp.Lost[entity])
}

// putRecord answers a record's new version and fields, or reports false
// when they take the answer past MaxSyncAnswer.
func (s *syncRun) putRecord(entity, id, v string, row map[string]any) bool {
	out := recordOut{V: v, F: map[string]render.HTML{}}
	for _, f := range s.fieldsOf(entity) {
		out.F[f.Column] = f.Render(s.ctx, row)
		if s.over(jsonLen(string(out.F[f.Column]))) {
			return false
		}
	}
	if s.resp.Recs[entity] == nil {
		s.resp.Recs[entity] = map[string]recordOut{}
	}
	s.resp.Recs[entity][id] = out
	return true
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

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
