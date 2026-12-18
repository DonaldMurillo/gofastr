// Package wire is what the SUT and the load generator agree on.
package wire

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/procstat"
)

// Island ids. data-cause is "<entity id>:<version>" of the causing write.
const (
	IssueIsland  = "issue-"  // + issue id
	DocIsland    = "doc-"    // + doc id
	CursorIsland = "cursor-" // + user id
	ScreenIsland = "screen"
)

const (
	ScreenOK      = "ok"
	ScreenDenied  = "denied"
	ScreenRevoked = "revoked"
	ScreenRefresh = "refresh"
)

const (
	// SessionHeader lets the delivery path leave the writer's own tab out.
	SessionHeader = "X-Bench-Session"
	AuthScheme    = "Bench"
)

var attr = regexp.MustCompile(`data-([a-z]+)="([^"]*)"`)

// Attrs reads data-* attributes; SUT values need no entity decoding.
func Attrs(fragment string) map[string]string {
	out := map[string]string{}
	for _, m := range attr.FindAllStringSubmatch(fragment, -1) {
		out[m[1]] = m[2]
	}
	return out
}

func Elements(markup, key string) []map[string]string {
	var out []map[string]string
	marker := `data-` + key + `="`
	for {
		i := strings.Index(markup, marker)
		if i < 0 {
			return out
		}
		start := strings.LastIndexByte(markup[:i], '<')
		end := strings.IndexByte(markup[i:], '>')
		if start < 0 || end < 0 {
			return out
		}
		out = append(out, Attrs(markup[start:i+end]))
		markup = markup[i+end:]
	}
}

func Int(m map[string]string, key string) int {
	n, _ := strconv.Atoi(m[key])
	return n
}

func Cause(m map[string]string) (id, version int) {
	a, b, _ := strings.Cut(m["cause"], ":")
	id, _ = strconv.Atoi(a)
	version, _ = strconv.Atoi(b)
	return id, version
}

// Stats is /__bench/stats; counters are cumulative since process start.
type Stats struct {
	Delivery   string `json:"delivery"`
	GOMAXPROCS int    `json:"gomaxprocs"`
	GOMEMLIMIT int64  `json:"gomemlimit"`
	NumCPU     int    `json:"num_cpu"`

	HeapAlloc    uint64    `json:"heap_alloc"`
	HeapInuse    uint64    `json:"heap_inuse"`
	Sys          uint64    `json:"sys"`
	TotalAlloc   uint64    `json:"total_alloc"`
	Mallocs      uint64    `json:"mallocs"`
	NumGC        uint32    `json:"num_gc"`
	PauseTotalNs uint64    `json:"pause_total_ns"`
	Goroutines   int       `json:"goroutines"`
	GCPauses     Histogram `json:"gc_pauses"`

	DB      DBStats         `json:"db"`
	Push    PushStats       `json:"push"`
	HTTP    HTTPStats       `json:"http"`
	Process procstat.Sample `json:"process"`
}

type Histogram struct {
	Counts  []uint64  `json:"counts"`
	Buckets []float64 `json:"buckets"`
}

type DBStats struct {
	Queries uint64 `json:"queries"`
	Execs   uint64 `json:"execs"`
	// Prepares counts driver-level prepares, database/sql fallbacks included.
	Prepares  uint64 `json:"prepares"`
	Begins    uint64 `json:"begins"`
	Commits   uint64 `json:"commits"`
	Rollbacks uint64 `json:"rollbacks"`
	Conns     uint64 `json:"conns"`
}

type PushStats struct {
	Events          uint64 `json:"events"`           // changes handed to the delivery path
	Pushes          uint64 `json:"pushes"`           // per-session updates queued
	PushBytes       uint64 `json:"push_bytes"`       // island HTML bytes queued
	Dropped         int64  `json:"dropped"`          // updates the bus dropped on a full queue
	AudienceQueries uint64 `json:"audience_queries"` // permission lookups made to route
}

type HTTPStats struct {
	Mutations       uint64 `json:"mutations"`
	MutationErrors  uint64 `json:"mutation_errors"`
	Conflicts       uint64 `json:"conflicts"`
	Lists           uint64 `json:"lists"`
	DocReads        uint64 `json:"doc_reads"`
	CursorPosts     uint64 `json:"cursor_posts"`
	Pages           uint64 `json:"pages"`
	MembershipEdits uint64 `json:"membership_edits"`
	// LiveSyncs, LiveSyncBytes and LiveMutations count the live endpoints.
	LiveSyncs     uint64 `json:"live_syncs"`
	LiveSyncBytes uint64 `json:"live_sync_bytes"`
	LiveSyncNanos uint64 `json:"live_sync_nanos"`
	LiveMutations uint64 `json:"live_mutations"`
}
