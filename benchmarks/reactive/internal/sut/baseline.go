package sut

import (
	"context"
	"log/slog"
	"strconv"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
)

func init() {
	RegisterDelivery("baseline", func(env *Env) (Delivery, error) { return &baseline{env: env}, nil })
}

// baseline is permission-filtered delivery written by hand with today's
// APIs: a query lists the readers and each change goes out whole.
type baseline struct {
	env   *Env
	stats struct{ events, pushes, bytes, audience atomic.Uint64 }
}

const readersOfProject = `SELECT m.member FROM memberships m JOIN projects p ON p.team = m.team WHERE p.id = ?`
const readersOfDoc = `SELECT m.member FROM memberships m JOIN projects p ON p.team = m.team JOIN documents d ON d.project = p.id WHERE d.id = ?`

func (b *baseline) readers(ctx context.Context, query string, id int) ([]int, error) {
	b.stats.audience.Add(1)
	rows, err := b.env.DB.QueryContext(ctx, query, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var u int
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (b *baseline) push(id, html, sid string) {
	b.env.Bus.PushUpdate(island.IslandUpdate{IslandID: id, HTML: html}, sid)
	b.stats.pushes.Add(1)
	b.stats.bytes.Add(uint64(len(html)))
}

func (b *baseline) IssuesChanged(ctx context.Context, c IssueChange) {
	b.stats.events.Add(1)
	// Take the sequence before reading, so the highest sequence is the newest row.
	seq := b.env.Seq.Add(1)
	rows, err := b.env.Rows(ctx, c.Affected)
	if err != nil {
		slog.Error("baseline: read rows", "err", err)
		return
	}
	readers, err := b.readers(ctx, readersOfProject, c.Project)
	if err != nil {
		slog.Error("baseline: readers", "err", err)
		return
	}
	cause := itoa(c.Issue) + ":" + itoa(c.Version)
	ids := make([]string, len(rows))
	frags := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = wire.IssueIsland + itoa(r.ID)
		frags[i] = string(RenderRow(r, seq, cause))
	}
	for _, u := range readers {
		for _, sid := range b.env.Bus.PresenceSessions(ProjectTopic(c.Project, u)) {
			for i, r := range rows {
				if sid == c.Origin && r.ID == c.Issue {
					continue
				}
				b.push(ids[i], frags[i], sid)
			}
		}
	}
}

func (b *baseline) DocChanged(ctx context.Context, c DocChange) {
	b.stats.events.Add(1)
	readers, err := b.readers(ctx, readersOfDoc, c.Doc)
	if err != nil {
		slog.Error("baseline: doc readers", "err", err)
		return
	}
	frag := string(RenderDocState(c.Doc, c.Revision, b.env.Seq.Add(1), itoa(c.Doc)+":"+itoa(c.Revision)))
	for _, u := range readers {
		for _, sid := range b.env.Bus.PresenceSessions(DocTopic(c.Doc, u)) {
			if sid != c.Origin {
				b.push(wire.DocIsland+itoa(c.Doc), frag, sid)
			}
		}
	}
}

func (b *baseline) CursorMoved(ctx context.Context, c CursorMove) error {
	b.stats.events.Add(1)
	readers, err := b.readers(ctx, readersOfDoc, c.Doc)
	if err != nil {
		return err
	}
	allowed := false
	for _, u := range readers {
		if u == c.User {
			allowed = true
			break
		}
	}
	if !allowed {
		return ErrDenied
	}
	frag := string(RenderCursor(c))
	id := wire.CursorIsland + itoa(c.User)
	for _, u := range readers {
		if u == c.User {
			continue
		}
		for _, sid := range b.env.Bus.PresenceSessions(DocTopic(c.Doc, u)) {
			b.push(id, frag, sid)
		}
	}
	return nil
}

func (b *baseline) MembershipChanged(ctx context.Context, c MembershipChange) {
	b.stats.events.Add(1)
	rows, err := b.env.DB.QueryContext(ctx, `SELECT id FROM projects WHERE team = ?`, c.Team)
	if err != nil {
		slog.Error("baseline: team projects", "err", err)
		return
	}
	var projects []int
	for rows.Next() {
		var p int
		if rows.Scan(&p) == nil {
			projects = append(projects, p)
		}
	}
	if err := rows.Err(); err != nil {
		slog.Error("baseline: team projects", "err", err)
	}
	rows.Close()
	state := wire.ScreenRevoked
	if c.Member {
		state = wire.ScreenRefresh
	}
	seq := b.env.Seq.Add(1)
	for _, p := range projects {
		screen := "p:" + strconv.Itoa(p)
		frag := string(RenderScreenState(screen, state, seq))
		for _, sid := range b.env.Bus.PresenceSessions(ProjectTopic(p, c.User)) {
			b.push(wire.ScreenIsland, frag, sid)
		}
		docFrag := string(RenderScreenState("d:"+strconv.Itoa(p), state, seq))
		for _, sid := range b.env.Bus.PresenceSessions(DocTopic(p, c.User)) {
			b.push(wire.ScreenIsland, docFrag, sid)
		}
	}
}

func (b *baseline) Stats() wire.PushStats {
	return wire.PushStats{
		Events: b.stats.events.Load(), Pushes: b.stats.pushes.Load(), PushBytes: b.stats.bytes.Load(),
		Dropped: b.env.Bus.DroppedUpdates(), AudienceQueries: b.stats.audience.Load(),
	}
}
