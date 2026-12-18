package livehub

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/casing"
)

const (
	descriptorDomain = "gofastr/live/region/v1"
	maxDescriptor    = 2048
)

type descriptor struct {
	Name   string            `json:"n"`
	Params map[string]string `json:"p,omitempty"`
}

// mac binds payload to the viewer's tenant and user id.
func mac(key []byte, tnt, uid, payload string) string {
	m := hmac.New(sha256.New, key)
	for _, part := range []string{descriptorDomain, tnt, uid} {
		m.Write([]byte(part))
		m.Write([]byte{0})
	}
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:16])
}

// sign binds a region name and params to the viewer on ctx and its
// tenant, so a descriptor rendered for one user verifies for no other. A
// descriptor locates a region; the joins of its channels decide whether
// the viewer reads it.
func (h *Hub) sign(ctx context.Context, d descriptor) string {
	if len(h.env.Keys) == 0 {
		return ""
	}
	raw, _ := json.Marshal(d)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	return payload + "." + mac(h.env.Keys[0], tenant.GetTenantID(ctx), viewer(ctx), payload)
}

func (h *Hub) verify(ctx context.Context, s string) (descriptor, bool) {
	var d descriptor
	payload, sum, ok := strings.Cut(s, ".")
	if !ok || len(s) > maxDescriptor {
		return d, false
	}
	tnt, uid := tenant.GetTenantID(ctx), viewer(ctx)
	valid := false
	for _, k := range h.env.Keys {
		if hmac.Equal([]byte(mac(k, tnt, uid, payload)), []byte(sum)) {
			valid = true
			break
		}
	}
	if !valid {
		return d, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || json.Unmarshal(raw, &d) != nil || d.Name == "" {
		return descriptor{}, false
	}
	return d, true
}

// contentTag is a short hash of a region's HTML; a sync whose tag matches
// sends nothing back for that region (live/content-tag-copies-nothing).
func contentTag(html render.HTML) string {
	h := sha256.New()
	var buf [512]byte
	for s := string(html); s != ""; {
		n := copy(buf[:], s)
		h.Write(buf[:n])
		s = s[n:]
	}
	var sum [sha256.Size]byte
	return hex.EncodeToString(h.Sum(sum[:0])[:8])
}

// regionAddrs is every address spec follows at p. A pattern param p
// lacks panics, naming both: the region would otherwise follow nothing
// without saying so.
func regionAddrs(spec *RegionSpec, p map[string]string) []string {
	out := make([]string, 0, len(spec.Channels))
	for _, c := range spec.Channels {
		addr, err := address(c, p)
		if err != nil {
			panic(fmt.Sprintf("live: region %q follows channel %s, but its params cannot fill it: %v", spec.Name, c.Pattern, err))
		}
		if !contains(out, addr) {
			out = append(out, addr)
		}
	}
	if spec.recParam != "" {
		if _, ok := p[spec.recParam]; !ok {
			panic(fmt.Sprintf("live: region %q is ForRecord(%s, %s), but its params hold no %q", spec.Name, spec.recEntity, spec.recParam, spec.recParam))
		}
	}
	return out
}

// maxJoinMemo bounds the join answers one request keeps.
const maxJoinMemo = 1024

type joinMemoKey struct{}

// joinMemo is one request's join answers, by tenant, viewer and address.
type joinMemo struct {
	mu  sync.Mutex
	aud map[memoKey]string
}

type memoKey struct{ tenant, viewer, addr string }

// WithJoinMemo is ctx carrying a fresh join memo, or ctx itself when it
// already carries one. Every region rendered on it, nested ones
// included, shares one join answer per tenant, viewer and address.
func WithJoinMemo(ctx context.Context) context.Context {
	if _, ok := ctx.Value(joinMemoKey{}).(*joinMemo); ok {
		return ctx
	}
	return context.WithValue(ctx, joinMemoKey{}, &joinMemo{aud: map[memoKey]string{}})
}

// joinOnce is c's join at p, address addr, as the viewer on ctx, run once
// per tenant, viewer and address of the memo ctx carries. A full memo
// runs the join and keeps nothing more.
func (h *Hub) joinOnce(ctx context.Context, c *ChannelSpec, p map[string]string, addr string) string {
	m, _ := ctx.Value(joinMemoKey{}).(*joinMemo)
	if m == nil {
		return h.join(ctx, c, p)
	}
	key := memoKey{tenant.GetTenantID(ctx), viewer(ctx), addr}
	m.mu.Lock()
	aud, ok := m.aud[key]
	m.mu.Unlock()
	if ok {
		return aud
	}
	aud = h.join(ctx, c, p)
	m.mu.Lock()
	if len(m.aud) < maxJoinMemo {
		m.aud[key] = aud
	}
	m.mu.Unlock()
	return aud
}

// admits reports whether the viewer on ctx joins every channel spec
// follows at p.
func (h *Hub) admits(ctx context.Context, spec *RegionSpec, p map[string]string) bool {
	for _, c := range spec.Channels {
		addr, err := address(c, p)
		if err != nil || h.joinOnce(ctx, c, p, addr) == "" {
			return false
		}
	}
	return true
}

// RenderRegion renders region name with params as the caller on ctx and
// wraps it in the element core-ui/live syncs: its descriptor, content
// tag, the addresses it follows and, with ForRecord, its record's tag.
// The join of every channel it follows runs first; a refusal renders the
// empty element a failed render does, and the region's render never runs.
func (h *Hub) RenderRegion(ctx context.Context, spec *RegionSpec, p map[string]string) render.HTML {
	if p == nil {
		p = map[string]string{}
	}
	addrs := regionAddrs(spec, p)
	ctx = WithJoinMemo(ctx)
	if !h.admits(ctx, spec, p) {
		return render.Tag("div", nil, "")
	}
	html, err := spec.Render(ctx, p)
	if err != nil {
		h.env.Logger.Warn("live: region render failed", "region", spec.Name, "err", err)
		return render.Tag("div", nil, "")
	}
	if len(h.env.Keys) == 0 {
		return render.Tag("div", nil, html)
	}
	d := h.sign(ctx, descriptor{Name: spec.Name, Params: p})
	if len(d) > maxDescriptor {
		// verify refuses it, so a sync would empty the region as gone.
		h.env.Logger.Error("live: region params too long to sync; the region renders once and stays as rendered",
			"region", spec.Name, "descriptor_bytes", len(d), "max", maxDescriptor)
		return render.Tag("div", nil, html)
	}
	attrs := map[string]string{
		"data-cui-live":     d,
		"data-cui-live-tag": contentTag(html),
	}
	if len(addrs) > 0 {
		attrs["data-cui-live-ch"] = strings.Join(addrs, " ")
	}
	if spec.recEntity != "" {
		attrs["data-cui-live-rt"] = h.tag(tenant.GetTenantID(ctx), spec.recEntity, p[spec.recParam])
	}
	return render.Tag("div", attrs, html)
}

// RenderField renders column of row and binds it to the record.
func (h *Hub) RenderField(ctx context.Context, spec *FieldSpec, row map[string]any) render.HTML {
	if row == nil {
		row = map[string]any{}
	}
	attrs := map[string]string{"data-cui-live-field": spec.Entity + "." + spec.Column}
	if id, ok := rowKey(row, h.keyColumn(spec.Entity)); ok {
		attrs["data-cui-live-id"] = id
		attrs["data-cui-live-version"] = h.Version(spec.Entity, row)
		attrs["data-cui-live-rt"] = h.tag(tenant.GetTenantID(ctx), spec.Entity, id)
	}
	return render.Tag("span", attrs, spec.Render(ctx, row))
}

// OptionAttrs is the markup of a control that sets column of row to value
// through mutation: a submit button core-ui/live turns into an
// optimistic write, and a plain form post without script.
func (h *Hub) OptionAttrs(ctx context.Context, spec *FieldSpec, row map[string]any, m *MutationSpec, value string) map[string]string {
	id, _ := rowKey(row, h.keyColumn(spec.Entity))
	version := h.Version(spec.Entity, row)
	predicted := make(map[string]any, len(row)+2)
	for k, v := range row {
		predicted[k] = v
	}
	predicted[spec.Column] = value
	predicted[casing.ToCamel(spec.Column)] = value
	q := url.Values{"e": {spec.Entity}, "id": {id}, "field": {spec.Column}, "v": {version}}
	return map[string]string{
		"type":                  "submit",
		"name":                  "value",
		"value":                 value,
		"formmethod":            "post",
		"formaction":            MutationPath(m.Name) + "?" + q.Encode(),
		"data-cui-live-set":     spec.Entity + "." + spec.Column,
		"data-cui-live-id":      id,
		"data-cui-live-value":   value,
		"data-cui-live-version": version,
		"data-cui-live-m":       m.Name,
		"data-cui-live-html":    string(spec.Render(ctx, predicted)),
	}
}

// feedAttr is what a Feed element carries: the address, the key of the
// value it feeds ("" for the bump counter), the slice it fills, and the
// viewer's revision and object.
type feedAttr struct {
	A string          `json:"a"`
	K string          `json:"k"`
	S string          `json:"s"`
	V string          `json:"v"`
	O json.RawMessage `json:"o,omitempty"`
}

// RenderFeed is the inert element that wires slice to key of the value
// seed read: a template the runtime reads and never shows. A seed whose
// object does not encode renders nothing, so the page follows no
// channel it could not seed.
func RenderFeed(seed FeedSeed, key, slice string) render.HTML {
	raw, err := json.Marshal(feedAttr{A: seed.Addr, K: key, S: slice, V: strconv.FormatUint(seed.Rev, 10), O: seed.Obj})
	if err != nil {
		return ""
	}
	return render.Tag("template", map[string]string{"data-cui-live-feed": string(raw), "data-cui-live-ch": seed.Addr}, "")
}

// SyncPath and MutationPath are the live endpoints.
const SyncPath = "/__gofastr/live"

// MutationPath is the endpoint of mutation name.
func MutationPath(name string) string { return SyncPath + "/m/" + name }

func (h *Hub) keyColumn(entity string) string {
	if h.env.KeyColumn == nil {
		return "id"
	}
	if k := h.env.KeyColumn(entity); k != "" {
		return k
	}
	return "id"
}

// recordKey is the one column whose value is entity's record id, "" for
// an entity with no single key column.
func (h *Hub) recordKey(entity string) string {
	if h.env.KeyColumn == nil {
		return "id"
	}
	return h.env.KeyColumn(entity)
}

func rowValue(row map[string]any, col string) (any, bool) {
	if v, ok := row[col]; ok {
		return v, true
	}
	v, ok := row[casing.ToCamel(col)]
	return v, ok
}

func rowKey(row map[string]any, col string) (string, bool) {
	v, ok := rowValue(row, col)
	if !ok || v == nil {
		return "", false
	}
	return valueString(v), true
}

var timestampLayouts = []string{schema.TimestampLayout, time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999"}

// Version is a record of entity's version. An entity with a declared
// version column gets "w" and that column's value. Otherwise, or while
// the column holds no non-negative integer, it is "v" and updated_at in
// Unix microseconds, else "h" and a hash of the row, which changes with
// the row but does not order.
func (h *Hub) Version(entity string, row map[string]any) string {
	if col := h.versionColumn(entity); col != "" {
		if v, ok := rowValue(row, col); ok {
			if n, isInt := counter(v); isInt {
				return "w" + strconv.FormatUint(n, 10)
			}
		}
	}
	return timeVersion(row)
}

// counter reads v as a non-negative integer, as drivers and JSON return
// one.
func counter(v any) (uint64, bool) {
	switch n := v.(type) {
	case int64:
		return uint64(n), n >= 0
	case int:
		return uint64(n), n >= 0
	case int32:
		return uint64(n), n >= 0
	case uint64:
		return n, true
	case float64:
		return uint64(n), n >= 0 && n == math.Trunc(n) && n < 1<<63
	case []byte:
		u, err := strconv.ParseUint(string(n), 10, 64)
		return u, err == nil
	case string:
		u, err := strconv.ParseUint(n, 10, 64)
		return u, err == nil
	}
	return 0, false
}

// timeVersion is the version of a row without a version column.
func timeVersion(row map[string]any) string {
	if v, ok := rowValue(row, "updated_at"); ok {
		switch t := v.(type) {
		case time.Time:
			return "v" + strconv.FormatInt(t.UnixMicro(), 10)
		case *time.Time:
			if t != nil {
				return "v" + strconv.FormatInt(t.UnixMicro(), 10)
			}
		case string:
			for _, layout := range timestampLayouts {
				if parsed, err := time.Parse(layout, t); err == nil {
					return "v" + strconv.FormatInt(parsed.UnixMicro(), 10)
				}
			}
		}
	}
	raw, err := json.Marshal(row)
	if err != nil {
		raw = fmt.Append(nil, row)
	}
	sum := sha256.Sum256(raw)
	return "h" + hex.EncodeToString(sum[:8])
}
