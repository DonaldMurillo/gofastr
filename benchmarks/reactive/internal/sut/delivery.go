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

// Delivery is the seam between the workloads and the realtime path. The
// handlers commit a change, then hand it here; everything that decides
// who sees it, renders it and moves it to a tab lives behind this
// interface. "baseline" is the path an app writes by hand with today's
// APIs. A later implementation registers under another name and is picked
// with -delivery, so the workloads and the load generator stay unchanged.
type Delivery interface {
	// IssuesChanged runs after the write committed. Affected lists every
	// issue whose rendered row changed: the written one and any whose
	// open-blocker count moved.
	IssuesChanged(ctx context.Context, c IssueChange)
	// DocChanged runs after a snapshot commit.
	DocChanged(ctx context.Context, c DocChange)
	// CursorMoved relays an ephemeral caret position to the other readers
	// of the document. It returns ErrDenied when the poster may not read it.
	CursorMoved(ctx context.Context, c CursorMove) error
	// MembershipChanged runs after a membership row was added or removed.
	MembershipChanged(ctx context.Context, c MembershipChange)
	Stats() wire.PushStats
}

// Screens is implemented by a delivery that renders the screens itself,
// as live regions do. The screen still counts the page and resolves the
// route; the delivery renders its content as the viewer on ctx.
type Screens interface {
	ProjectScreen(ctx context.Context, project int) render.HTML
	DocScreen(ctx context.Context, doc int) render.HTML
}

// IssueScreens is implemented by a delivery that can show one issue with
// optimistic write controls (/i/{id}). Without it the screen is denied.
type IssueScreens interface {
	IssueScreen(ctx context.Context, issue int) render.HTML
}

// ErrDenied is a permission refusal.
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

// Env is what a Delivery may use. Bus is the framework's one SSE bus
// (/__gofastr/sse), reached through the UI host's island manager.
type Env struct {
	DB  *sql.DB
	App *framework.App
	Bus *island.Manager
	// Seq orders every fragment the SUT emits, initial renders included,
	// so a tab keeps the newest copy of a row whatever order pushes and
	// reads land in.
	Seq *atomic.Uint64
	// Rows reads rendered-row data for ids with no caller scope. It is a
	// trusted read: the caller filters the audience.
	Rows func(ctx context.Context, ids []int) ([]Row, error)
}

var (
	deliveriesMu sync.Mutex
	deliveries   = map[string]func(*Env) (Delivery, error){}
)

// RegisterDelivery makes a delivery path selectable by name.
func RegisterDelivery(name string, ctor func(*Env) (Delivery, error)) {
	deliveriesMu.Lock()
	defer deliveriesMu.Unlock()
	if _, dup := deliveries[name]; dup {
		panic("sut: delivery " + name + " registered twice")
	}
	deliveries[name] = ctor
}

// Deliveries lists the registered names.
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

// Row is one issue as a list shows it.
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

// ProjectTopic and DocTopic name the presence topics a screen declares.
// The bus has no session-to-user index, so the user is part of the
// topic: routing a change to "readers of project P" means one topic
// lookup per reader.
func ProjectTopic(project, user int) string { return "p:" + itoa(project) + ":u:" + itoa(user) }
func DocTopic(doc, user int) string         { return "d:" + itoa(doc) + ":u:" + itoa(user) }

func itoa(n int) string { return strconv.Itoa(n) }

// RenderRow is the one row renderer: the page and every push use it.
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

// RenderScreenState is the marker a screen carries and a membership push
// replaces.
func RenderScreenState(screen, state string, seq uint64) render.HTML {
	return render.Tag("div", map[string]string{
		"data-screen": screen,
		"data-state":  state,
		"data-seq":    strconv.FormatUint(seq, 10),
	})
}

// RenderDocState is a document's revision marker.
func RenderDocState(doc, revision int, seq uint64, cause string) render.HTML {
	return render.Tag("div", map[string]string{
		"data-doc":   itoa(doc),
		"data-rev":   itoa(revision),
		"data-seq":   strconv.FormatUint(seq, 10),
		"data-cause": cause,
	})
}

// RenderCursor is a peer caret.
func RenderCursor(c CursorMove) render.HTML {
	return render.Tag("span", map[string]string{
		"data-cursor": itoa(c.User),
		"data-doc":    itoa(c.Doc),
		"data-cseq":   itoa(c.Seq),
		"data-pos":    itoa(c.Pos),
	})
}
