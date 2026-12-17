package load

import (
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
)

// Scenario is one workload. Every scenario connects all fixture.Users
// clients; the fields say what they do once connected.
type Scenario struct {
	Name        string `json:"name"`
	Description string `json:"description"`

	// Writers are users 1..Writers, each changing its own issue at
	// WriteRate actions per second. Burst fires every writer at the same
	// instant instead of spreading them over the interval.
	Writers   int     `json:"writers"`
	WriteRate float64 `json:"write_rate"`
	Burst     bool    `json:"burst,omitempty"`

	// DocClients puts users 61..100 on their project's document screen.
	// One of them per document is its editor and saves a snapshot at
	// DocEditRate; every document client posts its caret at CursorRate.
	DocClients  bool    `json:"doc_clients,omitempty"`
	DocEditRate float64 `json:"doc_edit_rate,omitempty"`
	CursorRate  float64 `json:"cursor_rate,omitempty"`

	// QueryClients are users after the writers that run the relational
	// list query at QueryRate.
	QueryClients int     `json:"query_clients,omitempty"`
	QueryRate    float64 `json:"query_rate,omitempty"`

	// Churn users lose and regain their membership of the team whose
	// project their screen shows, once per ChurnPeriod.
	Churn       []int         `json:"churn,omitempty"`
	ChurnPeriod time.Duration `json:"churn_period,omitempty"`

	// Slow clients read their stream at slowBytesPerSecond. Reconnect
	// clients drop their stream every ReconnectEvery, reconnect and read
	// the screen again.
	Slow           []int         `json:"slow,omitempty"`
	Reconnect      []int         `json:"reconnect,omitempty"`
	ReconnectEvery time.Duration `json:"reconnect_every,omitempty"`

	// Contention puts this many viewers of each project on its contended
	// issue's screen, each setting its status or priority at WriteRate
	// through the live mutation endpoint with the version it shows. They
	// fire at the same instant.
	Contention int `json:"contention,omitempty"`

	// Ops runs every operation serially, alone, to count its statements.
	Ops bool `json:"ops,omitempty"`

	// Pending marks a workload the harness does not run, on every delivery
	// path, or only on the paths other than OnlyFor when that is set.
	Pending string `json:"pending,omitempty"`
	OnlyFor string `json:"only_for,omitempty"`
}

// pendingOn is the reason the scenario does not run on delivery, or "".
func (s Scenario) pendingOn(delivery string) string {
	if s.OnlyFor != "" && s.OnlyFor == delivery {
		return ""
	}
	return s.Pending
}

func span91to100() []int { return []int{91, 92, 93, 94, 95, 96, 97, 98, 99, 100} }
func span81to90() []int  { return []int{81, 82, 83, 84, 85, 86, 87, 88, 89, 90} }

// churnUsers are overlapping users that neither write nor query, so a
// revoked membership never fails a scheduled action.
func churnUsers(after, n int) []int {
	var out []int
	for u := after + 1; u <= fixture.Users && len(out) < n; u++ {
		if fixture.Overlapping(u) {
			out = append(out, u)
		}
	}
	return out
}

// Scenarios is the suite, in run order.
func Scenarios() []Scenario {
	return []Scenario{
		{Name: "ops", Description: "100 idle clients connected; every operation run serially, alone, to count statements, prepares and pushes per operation", Ops: true},
		{Name: "idle-100", Description: "100 connected clients, no writes: the resting cost of open subscriptions"},
		{Name: "writers-20", Description: "100 clients, 20 writers changing their own issue's property at 1 action/s", Writers: 20, WriteRate: 1},
		{Name: "writers-50", Description: "100 clients, 50 writers at 1 action/s", Writers: 50, WriteRate: 1},
		{Name: "burst-50", Description: "100 clients, 50 writers firing at the same instant once per second", Writers: 50, WriteRate: 1, Burst: true},
		{Name: "hot-properties", Description: "100 clients, 20 writers at 5 actions/s: frequent property changes", Writers: 20, WriteRate: 5},
		{Name: "collab-docs", Description: "60 list clients with 20 writers at 1/s; 40 document clients on 8 documents, one editor per document saving a snapshot every 250ms, every document client posting its caret every 100ms",
			Writers: 20, WriteRate: 1, DocClients: true, DocEditRate: 4, CursorRate: 10},
		{Name: "relational-queries", Description: "100 clients, 20 writers at 1/s, 20 more clients running the permission-aware blocks/blocked-by list query at 2/s each",
			Writers: 20, WriteRate: 1, QueryClients: 20, QueryRate: 2},
		{Name: "membership-churn", Description: "100 clients, 20 writers at 1/s; 10 overlapping users lose and regain the membership behind their open screen every 2s",
			Writers: 20, WriteRate: 1, Churn: churnUsers(20, 10), ChurnPeriod: 2 * time.Second},
		{Name: "slow-and-reconnect", Description: "100 clients, 50 writers at 1/s; 10 clients drain their stream at 2 KiB/s, 10 others drop and reopen it every 5s and read their screen again",
			Writers: 50, WriteRate: 1, Slow: span91to100(), Reconnect: span81to90(), ReconnectEvery: 5 * time.Second},
		{Name: "optimistic-contention", Description: "3 viewers of each project on its first issue's screen set its status or priority at the same instant, 2 times a second, through the live mutation endpoint with the version they show; the other 76 clients watch their project screens",
			WriteRate: 2, Burst: true, Contention: 3, OnlyFor: "native",
			Pending: "the baseline has no optimistic mutation endpoint to drive; the workload runs on the native path"},
	}
}

// Select returns the named scenarios, or all of them for "all".
func Select(names []string) []Scenario {
	all := Scenarios()
	if len(names) == 0 || slices.Contains(names, "all") {
		return all
	}
	var out []Scenario
	for _, s := range all {
		if slices.Contains(names, s.Name) {
			out = append(out, s)
		}
	}
	return out
}
