// Package wire holds what the SUT and the load generator must agree on:
// the island ids and data attributes a push carries, and the shape of the
// SUT's counters endpoint.
package wire

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/procstat"
)

// Island ids. Every pushed fragment names the write that caused it in
// data-cause, "<entity id>:<version>", so the load generator can time it
// against that write.
const (
	IssueIsland  = "issue-"  // + issue id
	DocIsland    = "doc-"    // + doc id
	CursorIsland = "cursor-" // + user id
	ScreenIsland = "screen"
)

// Screen states.
const (
	ScreenOK      = "ok"
	ScreenDenied  = "denied"
	ScreenRevoked = "revoked"
	ScreenRefresh = "refresh"
)

// Headers.
const (
	// SessionHeader names the transport session a write came from, so the
	// delivery path can leave the writer's own tab out: the RPC response
	// answers the writer.
	SessionHeader = "X-Bench-Session"
	// AuthScheme is the Authorization scheme carrying the bench token.
	AuthScheme = "Bench"
)

var attr = regexp.MustCompile(`data-([a-z]+)="([^"]*)"`)

// Attrs reads the data-* attributes of a pushed or rendered fragment.
// Values are never escaped beyond what the SUT emits (digits and short
// words), so no entity decoding is needed.
func Attrs(fragment string) map[string]string {
	out := map[string]string{}
	for _, m := range attr.FindAllStringSubmatch(fragment, -1) {
		out[m[1]] = m[2]
	}
	return out
}

// Elements splits rendered markup into the fragments that carry key, so a
// page with 100 rows yields 100 attribute maps.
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

// Int parses an attribute, 0 when absent.
func Int(m map[string]string, key string) int {
	n, _ := strconv.Atoi(m[key])
	return n
}

// Cause splits data-cause.
func Cause(m map[string]string) (id, version int) {
	a, b, _ := strings.Cut(m["cause"], ":")
	id, _ = strconv.Atoi(a)
	version, _ = strconv.Atoi(b)
	return id, version
}

// Stats is the SUT's /__bench/stats document. Counters are cumulative
// since process start; the load generator diffs two snapshots.
type Stats struct {
	Delivery   string `json:"delivery"`
	GOMAXPROCS int    `json:"gomaxprocs"`
	GOMEMLIMIT int64  `json:"gomemlimit"`
	NumCPU     int    `json:"num_cpu"`

	HeapAlloc    uint64 `json:"heap_alloc"`
	HeapInuse    uint64 `json:"heap_inuse"`
	Sys          uint64 `json:"sys"`
	TotalAlloc   uint64 `json:"total_alloc"`
	Mallocs      uint64 `json:"mallocs"`
	NumGC        uint32 `json:"num_gc"`
	PauseTotalNs uint64 `json:"pause_total_ns"`
	Goroutines   int    `json:"goroutines"`
	// GCPauses is runtime/metrics /sched/pauses/total/gc:seconds.
	GCPauses Histogram `json:"gc_pauses"`

	DB      DBStats         `json:"db"`
	Push    PushStats       `json:"push"`
	HTTP    HTTPStats       `json:"http"`
	Process procstat.Sample `json:"process"`
}

// Histogram is a cumulative runtime/metrics float64 histogram.
type Histogram struct {
	Counts  []uint64  `json:"counts"`
	Buckets []float64 `json:"buckets"`
}

// DBStats counts calls at the database/sql driver boundary.
type DBStats struct {
	// Queries and Execs are statements run, prepared or not.
	Queries uint64 `json:"queries"`
	Execs   uint64 `json:"execs"`
	// Prepares counts driver-level statement prepares: explicit
	// db.Prepare and any fallback database/sql takes.
	Prepares  uint64 `json:"prepares"`
	Begins    uint64 `json:"begins"`
	Commits   uint64 `json:"commits"`
	Rollbacks uint64 `json:"rollbacks"`
	Conns     uint64 `json:"conns"`
}

// PushStats counts the delivery path's work.
type PushStats struct {
	Events          uint64 `json:"events"`           // changes handed to the delivery path
	Pushes          uint64 `json:"pushes"`           // per-session updates queued
	PushBytes       uint64 `json:"push_bytes"`       // island HTML bytes queued
	Dropped         int64  `json:"dropped"`          // updates the bus dropped on a full queue
	AudienceQueries uint64 `json:"audience_queries"` // permission lookups made to route
}

// HTTPStats counts the SUT's own handlers.
type HTTPStats struct {
	Mutations       uint64 `json:"mutations"`
	MutationErrors  uint64 `json:"mutation_errors"`
	Conflicts       uint64 `json:"conflicts"`
	Lists           uint64 `json:"lists"`
	DocReads        uint64 `json:"doc_reads"`
	CursorPosts     uint64 `json:"cursor_posts"`
	Pages           uint64 `json:"pages"`
	MembershipEdits uint64 `json:"membership_edits"`
	// LiveSyncs and LiveSyncBytes count POST /__gofastr/live and the
	// bytes it answered; LiveMutations counts POST /__gofastr/live/m/*.
	// All three stay zero on a path that does not use live data.
	LiveSyncs     uint64 `json:"live_syncs"`
	LiveSyncBytes uint64 `json:"live_sync_bytes"`
	// LiveSyncNanos is the wall time the SUT spent in those syncs.
	LiveSyncNanos uint64 `json:"live_sync_nanos"`
	LiveMutations uint64 `json:"live_mutations"`
}
