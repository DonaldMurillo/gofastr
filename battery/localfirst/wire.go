package localfirst

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math/bits"
	"slices"

	"github.com/DonaldMurillo/gofastr/core/bodylimit"
)

// Path is the route a browser copy syncs through.
const Path = "/__gofastr/localfirst"

const (
	maxOps      = 500
	maxOpBytes  = int(bodylimit.MaxJSONBodyBytes) - 4<<10 // the rest is for who sends them
	answerBytes = 4 << 20
	bucketRows  = 32
	maxBits     = 10
)

// person is who is signed in, as each side's request context carries them.
type person struct {
	ID    string   `json:"id"`
	Email string   `json:"email,omitempty"`
	Roles []string `json:"roles,omitempty"`
}

func (p *person) GetID() string      { return p.ID }
func (p *person) GetEmail() string   { return p.Email }
func (p *person) GetRoles() []string { return p.Roles }

// op is one row the browser copy changed.
type op struct {
	Entity string `json:"entity"`
	ID     string `json:"id"`
	// New says the server has never confirmed the row, so a missing one is
	// created rather than refused.
	New    bool                       `json:"new,omitempty"`
	Delete bool                       `json:"delete,omitempty"`
	Set    map[string]json.RawMessage `json:"set,omitempty"`
}

// held is what a copy holds of one entity: a digest for each of 1<<Bits
// buckets, "" for an empty one.
type held struct {
	Bits    int      `json:"bits"`
	Digests []string `json:"digests"`
}

type syncRequest struct {
	User   string          `json:"user"`
	Tenant string          `json:"tenant,omitempty"`
	Ops    []op            `json:"ops,omitempty"`
	Have   map[string]held `json:"have"`
}

// refusal is an op the server did not apply. Status 500 and up is a failure
// worth trying again.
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
}

// bucket is every row the caller may read whose id falls in bucket N of
// 1<<Bits. A row the copy holds there and does not find here is gone.
type bucket struct {
	Bits int   `json:"bits"`
	N    int   `json:"n"`
	Rows []row `json:"rows"`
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
	// More says buckets were left out to keep the answer small.
	More bool `json:"more,omitempty"`
}

func bucketOf(id string, bits int) int {
	if bits == 0 {
		return 0
	}
	sum := sha256.Sum256([]byte(id))
	return int(binary.BigEndian.Uint32(sum[:4]) >> (32 - bits))
}

func bitsFor(n int) int {
	return min(bits.Len(uint(n/bucketRows)), maxBits)
}

func versionOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return base64.RawStdEncoding.EncodeToString(sum[:12])
}

// split sorts rows into 1<<bits buckets, each ordered by id.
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

func (h held) valid() bool {
	return h.Bits >= 0 && h.Bits <= maxBits && len(h.Digests) == 1<<h.Bits
}
