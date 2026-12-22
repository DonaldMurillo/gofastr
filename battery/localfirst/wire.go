package localfirst

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math/bits"
	"slices"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// Path is the route a browser copy syncs through.
const Path = "/__gofastr/localfirst"

const (
	maxOps      = 500                                     // the writes one request may ask for
	maxOpBytes  = int(bodylimit.MaxJSONBodyBytes) - 4<<10 // the rest is for who sends them
	answerBytes = 4 << 20
	bucketRows  = 32
	bucketBytes = 256 << 10 // of a large entity, so that one new row does not bring many MB again
	maxBits     = 10
	maxCopyID   = 64
)

// person is who is signed in, as each side's request context carries them.
type person struct {
	ID    string   `json:"id"`
	Email string   `json:"email,omitempty"`
	Roles []string `json:"roles,omitempty"`
	// Factor is "" for no second factor, or how it stands in the server's session.
	Factor string `json:"factor,omitempty"`
}

const (
	factorOn     = "on" // and not asked for yet
	factorPassed = "passed"
)

func (p *person) GetID() string      { return p.ID }
func (p *person) GetEmail() string   { return p.Email }
func (p *person) GetRoles() []string { return p.Roles }

// op is one row the browser copy changed.
type op struct {
	// N numbers the changes one copy sends.
	N      int64  `json:"n"`
	Entity string `json:"entity"`
	ID     string `json:"id"`
	// New says the server has never confirmed the row.
	New    bool                       `json:"new,omitempty"`
	Delete bool                       `json:"delete,omitempty"`
	Set    map[string]json.RawMessage `json:"set,omitempty"`
	// Moves is the moves that led to the state in Set, the first one first.
	Moves []move `json:"moves,omitempty"`
}

// move is a transition the person ran and the state it left.
type move struct {
	Key  string `json:"key"`
	From string `json:"from"`
}

func (o op) steps() int { return 1 + len(o.Moves) }

// held is a digest for each of 1<<Bits buckets of an entity, "" for an empty one.
type held struct {
	Bits    int      `json:"bits"`
	Digests []string `json:"digests"`
}

type syncRequest struct {
	User   string          `json:"user"`
	Tenant string          `json:"tenant,omitempty"`
	Copy   string          `json:"copy,omitempty"`
	Ops    []op            `json:"ops,omitempty"`
	Have   map[string]held `json:"have"`
	// From is Next of the last answer when this request goes on from it.
	From *cursor `json:"from,omitempty"`
}

// cursor is a place in the comparison, before bucket N of 1<<Bits of Entity.
type cursor struct {
	Entity string `json:"entity"`
	Bits   int    `json:"bits"`
	N      int    `json:"n"`
}

// passed reports whether the comparison is past bucket n of 1<<bits.
func (c *cursor) passed(bits, n int) bool {
	return (n+1)<<(maxBits-bits) <= c.N<<(maxBits-c.Bits)
}

// refusal is an op the server did not apply. Status 500 and up is a failure.
type refusal struct {
	Entity string              `json:"entity"`
	ID     string              `json:"id"`
	Status int                 `json:"status"`
	Text   string              `json:"text"`
	Fields map[string][]string `json:"fields,omitempty"`
}

type row struct {
	ID      string          `json:"id"`
	Version string          `json:"v"`
	Row     json.RawMessage `json:"row"`
	size    int
}

// bucket is every row the caller may read whose id falls in bucket N of 1<<Bits.
type bucket struct {
	Bits int   `json:"bits"`
	N    int   `json:"n"`
	Rows []row `json:"rows"`
}

// tooDeep reports JSON nested deeper than a syncResponse, with six levels of its own, can hold.
func tooDeep(raw []byte) bool {
	const many = 1000 // fewer than JSON allows, and few rows hold as many
	return bytes.Count(raw, []byte("["))+bytes.Count(raw, []byte("{")) > many &&
		!json.Valid(slices.Concat([]byte("[[[[[["), raw, []byte("]]]]]]")))
}

type hello struct {
	User *person `json:"user,omitempty"`
	// SignedOut says so in words, so a stranger's empty JSON is no sign-out.
	SignedOut bool   `json:"signed_out,omitempty"`
	Tenant    string `json:"tenant,omitempty"`
	CSRF      string `json:"csrf,omitempty"`
}

type syncResponse struct {
	hello
	Refused []refusal           `json:"refused,omitempty"`
	Buckets map[string][]bucket `json:"buckets,omitempty"`
	// Bits is how finely the copy should split each entity next time.
	Bits map[string]int `json:"bits,omitempty"`
	// Next is where to go on when buckets were left out to keep the answer small.
	Next *cursor `json:"next,omitempty"`
	// Problem says why some entities are missing from Buckets and Bits.
	Problem string `json:"problem,omitempty"`
}

func bucketOf(id string, bits int) int {
	if bits == 0 {
		return 0
	}
	sum := sha256.Sum256([]byte(id))
	return int(binary.BigEndian.Uint32(sum[:4]) >> (32 - bits))
}

func bitsFor(rows, size int) int {
	return min(bits.Len(uint(max(rows/bucketRows, size/bucketBytes))), maxBits)
}

func versionOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return base64.RawStdEncoding.EncodeToString(sum[:12])
}

func split(rows []row, bits int) [][]row {
	out := make([][]row, 1<<bits)
	for _, r := range rows {
		n := bucketOf(r.ID, bits)
		out[n] = append(out[n], r)
	}
	for _, b := range out {
		slices.SortFunc(b, func(x, y row) int { return cmp.Compare(x.ID, y.ID) })
	}
	return out
}

func digests(rows []row, bits int) []string {
	out := make([]string, 1<<bits)
	for n, b := range split(rows, bits) {
		if len(b) == 0 {
			continue
		}
		h := sha256.New()
		for _, r := range b {
			h.Write([]byte(r.ID + "\x00" + r.Version + "\n"))
		}
		out[n] = base64.RawStdEncoding.EncodeToString(h.Sum(nil)[:9])
	}
	return out
}

// valid reports whether each op has a number higher than the one before it.
func (r *syncRequest) valid() bool {
	last, steps := int64(0), 0
	for _, o := range r.Ops {
		if o.N <= last {
			return false
		}
		last, steps = o.N, steps+o.steps()
	}
	for _, h := range r.Have {
		if !h.valid() {
			return false
		}
	}
	if c := r.From; c != nil && (c.Bits < 0 || c.Bits > maxBits || c.N < 0 || c.N >= 1<<c.Bits) {
		return false
	}
	return steps <= maxOps && (len(r.Ops) == 0 || r.Copy != "" && len(r.Copy) <= maxCopyID && textsafe.Storable(r.Copy))
}

func (h held) valid() bool {
	return h.Bits >= 0 && h.Bits <= maxBits && len(h.Digests) == 1<<h.Bits
}
