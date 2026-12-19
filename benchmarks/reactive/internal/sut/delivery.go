package sut

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
)

// Delivery is the seam between the workloads and the realtime path,
// picked by name with -delivery.
type Delivery interface {
	// IssuesChanged lists every row that changed, dependents included.
	IssuesChanged(ctx context.Context, c IssueChange)
	DocChanged(ctx context.Context, c DocChange)
	// CursorMoved returns ErrDenied when the poster may not read the document.
	CursorMoved(ctx context.Context, c CursorMove) error
	MembershipChanged(ctx context.Context, c MembershipChange)
	Stats() wire.PushStats
}

// Screens is a delivery that renders the screens itself as the viewer.
type Screens interface {
	ProjectScreen(ctx context.Context, project int) render.HTML
	DocScreen(ctx context.Context, doc int) render.HTML
}

// IssueScreens shows one issue with write controls; without it, denied.
type IssueScreens interface {
	IssueScreen(ctx context.Context, issue int) render.HTML
}

var ErrDenied = errors.New("denied")

type IssueChange struct {
	Issue, Project, Version int
	Affected                []int
	Origin                  string // writer's transport session
}

type DocChange struct {
	Doc, Revision int
	Origin        string
}

type CursorMove struct {
	Doc, User, Seq, Pos int
	Origin              string
}

type MembershipChange struct {
	User, Team int
	Member     bool
}

// Env is what a Delivery may use.
type Env struct {
	DB  *sql.DB
	App *framework.App
	Bus *island.Manager
	// Seq orders every fragment, so a tab keeps the newest copy of a row.
	Seq *atomic.Uint64
	// Rows is a trusted read: the caller filters the audience.
	Rows func(ctx context.Context, ids []int) ([]Row, error)
}

var (
	deliveriesMu sync.Mutex
	deliveries   = map[string]func(*Env) (Delivery, error){}
)

func RegisterDelivery(name string, ctor func(*Env) (Delivery, error)) {
	deliveriesMu.Lock()
	defer deliveriesMu.Unlock()
	if _, dup := deliveries[name]; dup {
		panic("sut: delivery " + name + " registered twice")
	}
	deliveries[name] = ctor
}

func Deliveries() []string {
	deliveriesMu.Lock()
	defer deliveriesMu.Unlock()
	out := make([]string, 0, len(deliveries))
	for name := range deliveries {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func newDelivery(name string, env *Env) (Delivery, error) {
	deliveriesMu.Lock()
	ctor := deliveries[name]
	deliveriesMu.Unlock()
	if ctor == nil {
		return nil, fmt.Errorf("sut: unknown delivery %q (have %v)", name, Deliveries())
	}
	return ctor(env)
}

type Row struct {
	ID       int    `json:"id"`
	Project  int    `json:"project"`
	Assignee int    `json:"assignee"`
	Version  int    `json:"version"`
	Blocked  int    `json:"open_blockers"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
}

// ProjectTopic names the user too: the bus has no session-to-user index.
func ProjectTopic(project, user int) string { return "p:" + itoa(project) + ":u:" + itoa(user) }
func DocTopic(doc, user int) string         { return "d:" + itoa(doc) + ":u:" + itoa(user) }

func itoa(n int) string { return strconv.Itoa(n) }

// RenderRow is the one row renderer for the page and every push.
func RenderRow(r Row, seq uint64, cause string) render.HTML {
	return render.Tag("li", map[string]string{
		"data-issue":    itoa(r.ID),
		"data-v":        itoa(r.Version),
		"data-seq":      strconv.FormatUint(seq, 10),
		"data-status":   r.Status,
		"data-priority": r.Priority,
		"data-assignee": itoa(r.Assignee),
		"data-blocked":  itoa(r.Blocked),
		"data-cause":    cause,
	}, render.Text(r.Title))
}

func RenderScreenState(screen, state string, seq uint64) render.HTML {
	return render.Tag("div", map[string]string{
		"data-screen": screen,
		"data-state":  state,
		"data-seq":    strconv.FormatUint(seq, 10),
	})
}

func RenderDocState(doc, revision int, seq uint64, cause string) render.HTML {
	return render.Tag("div", map[string]string{
		"data-doc":   itoa(doc),
		"data-rev":   itoa(revision),
		"data-seq":   strconv.FormatUint(seq, 10),
		"data-cause": cause,
	})
}

func RenderCursor(c CursorMove) render.HTML {
	return render.Tag("span", map[string]string{
		"data-cursor": itoa(c.User),
		"data-doc":    itoa(c.Doc),
		"data-cseq":   itoa(c.Seq),
		"data-pos":    itoa(c.Pos),
	})
}
