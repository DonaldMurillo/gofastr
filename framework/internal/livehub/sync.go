package livehub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sort"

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
// or holding a record of an entity no field renders or with an id that
// is not a value of the entity's key (400). The read takes every held id
// of an entity in one IN list, so an id it would refuse, or more ids than
// an IN list takes, is refused here.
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

// syncRun is one sync request as it is answered.
type syncRun struct {
	h      *Hub
	ctx    context.Context
	uid    string
	req    syncRequest
	resp   syncResponse
	joins  map[string]string // address → the viewer's audience, "" refused
	fields map[string][]*FieldSpec
}

func (h *Hub) sync(ctx context.Context, req syncRequest) (syncResponse, int) {
	run := &syncRun{h: h, ctx: ctx, uid: viewer(ctx), req: req, joins: map[string]string{},
		resp: syncResponse{Regions: map[string]regionOut{}, Gone: []int{}, Recs: map[string]map[string]recordOut{},
			Lost: map[string][]string{}, Values: map[string]valueOut{}, Denied: []string{}}}
	if status := run.renderRegions(); status != http.StatusOK {
		return run.resp, status
	}
	sort.Ints(run.resp.Gone)
	if status := run.readAllRecords(); status != http.StatusOK {
		return run.resp, status
	}
	if status := run.readValues(); status != http.StatusOK {
		return run.resp, status
	}
	// A caller that hung up mid-read gets nothing, and nothing logs.
	if ctx.Err() != nil {
		return run.resp, statusCanceled
	}
	return run.resp, http.StatusOK
}

// audience runs the join of ch at p once per address per request.
func (s *syncRun) audience(ch *ChannelSpec, p map[string]string) (string, string) {
	addr, err := address(ch, p)
	if err != nil {
		return "", ""
	}
	aud, done := s.joins[addr]
	if !done {
		aud = s.h.join(s.ctx, ch, p)
		s.joins[addr] = aud
	}
	return addr, aud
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
func (s *syncRun) renderRegions() int {
	for _, rg := range s.req.Regions {
		if status := s.renderRegion(rg); status != http.StatusOK {
			return status
		}
	}
	return http.StatusOK
}

// renderRegion renders one listed region into the response or lists it
// gone; a status other than 200 ends the sync with it.
func (s *syncRun) renderRegion(rg syncRegion) int {
	d, ok := s.h.verify(s.ctx, rg.D)
	spec := s.h.region(d.Name)
	if !ok || spec == nil || !s.admitted(spec, d.Params) {
		if s.ctx.Err() != nil {
			return statusCanceled
		}
		s.resp.Gone = append(s.resp.Gone, rg.I)
		return http.StatusOK
	}
	html, err := spec.Render(s.ctx, d.Params)
	if err != nil {
		if s.ctx.Err() != nil {
			return statusCanceled
		}
		if !gone(err) {
			s.h.env.Logger.Error("live: region render failed", "region", spec.Name, "err", err)
			return http.StatusInternalServerError
		}
		s.resp.Gone = append(s.resp.Gone, rg.I)
		return http.StatusOK
	}
	if tag := contentTag(html); tag != rg.Tag {
		s.resp.Regions[itoa(rg.I)] = regionOut{Tag: tag, HTML: html}
	}
	return http.StatusOK
}

// readValues reads each listed channel value as the viewer's audience; an
// address the viewer may not join is denied.
func (s *syncRun) readValues() int {
	for _, addr := range dedupe(s.req.Values) {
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

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
