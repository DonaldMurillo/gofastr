package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/live"
	ui "github.com/DonaldMurillo/gofastr/framework/ui"
)

// Commands are the only writes: each reads its target through the viewer's Reader inside one
// App.InTx, claims the row's version with a compare-and-set UPDATE, then writes. CRUD writes
// report to live themselves; the plain SQL ones call App.Live().Changed.

type statusErr struct {
	code int
	msg  string
}

func (e *statusErr) Error() string   { return e.msg }
func (e *statusErr) StatusCode() int { return e.code }

var (
	errConflict  = live.ErrConflict
	errNotFound  = &statusErr{http.StatusNotFound, "Not found."}
	errForbidden = &statusErr{http.StatusForbidden, "Only the team lead can change its members."}
	errInvalid   = &statusErr{http.StatusBadRequest, "That value is not allowed."}
)

// setIssueField is the status and priority mutation, at the version the caller saw.
func setIssueField(ctx context.Context, c live.Change) error {
	allowed := map[string][]string{"priority": issuePriorities, "status": issueStatuses}[c.Field]
	if allowed == nil || !slices.Contains(allowed, c.Value) || c.Version == "" {
		return errInvalid
	}
	return theApp.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rd, err := readsFor(ctx).reader("issues")
		if err != nil {
			return err
		}
		row, err := rd.Get(c.ID)
		if err != nil {
			return notFoundOr(err)
		}
		if theApp.Live().Version("issues", row) != c.Version {
			return errConflict
		}
		it := toIssue(row)
		// The integer version makes a concurrent writer of the same row lose the claim.
		if err := claim(ctx, tx, "issues", "version", it.ID, it.Version); err != nil {
			return err
		}
		if _, err := theApp.MustCrudHandler("issues").UpdateOne(crud.WithReadHooks(ctx), it.ID, map[string]any{c.Field: c.Value}); err != nil {
			return notFoundOr(err)
		}
		if c.Field != "status" || c.Value == it.Status {
			return nil
		}
		// A status change moves board cards and can open or close blockers in other projects.
		if err := bump(ctx, tx, "projects", "board_version", it.ProjectID); err != nil {
			return err
		}
		return touchBlocked(ctx, it.ID)
	})
}

// touchBlocked bumps the project channels of the issues id blocks. It reads links unscoped:
// only channel addresses and opaque record tags leave it, never a row.
func touchBlocked(ctx context.Context, id string) error {
	links, err := theApp.MustCrudHandler("issue_links").ListAll(ctx, crud.ListOptions{Filters: eq("blocker_id", id), Limit: 200})
	if err != nil {
		return err
	}
	issues := theApp.MustCrudHandler("issues")
	for _, l := range links {
		blocked, err := issues.GetOne(ctx, str(l["blockedId"]), nil)
		if err != nil {
			continue
		}
		theApp.Live().Changed(ctx, "issues", str(blocked["id"]), map[string]any{"project_id": str(blocked["projectId"])})
	}
	return nil
}

// moveCard applies a board commit; the board token is the project's board_version.
func moveCard(ctx context.Context, projectID, status, moved, boardVersion string, order []string) (newVersion int, err error) {
	if !slices.Contains(issueStatuses, status) {
		return 0, errInvalid
	}
	version, err := strconv.Atoi(boardVersion)
	if err != nil {
		return 0, errInvalid
	}
	err = theApp.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		r := readsFor(ctx)
		p, err := r.project(projectID)
		if err != nil {
			return notFoundOr(err)
		}
		if err := claim(ctx, tx, "projects", "board_version", p.ID, version); err != nil {
			return err
		}
		issues, err := r.projectIssues(p.ID)
		if err != nil {
			return err
		}
		byID := make(map[string]issue, len(issues))
		for _, it := range issues {
			byID[it.ID] = it
		}
		if moved != "" {
			it, ok := byID[moved]
			if !ok {
				return errNotFound
			}
			if it.Status != status {
				if err := bump(ctx, tx, "issues", "version", it.ID); err != nil {
					return err
				}
				if _, err := theApp.MustCrudHandler("issues").UpdateOne(crud.WithReadHooks(ctx), it.ID, map[string]any{"status": status}); err != nil {
					return notFoundOr(err)
				}
				if err := touchBlocked(ctx, it.ID); err != nil {
					return err
				}
			}
		}
		if err := rerank(ctx, tx, p.ID, order, byID); err != nil {
			return err
		}
		newVersion = version + 1
		return nil
	})
	return newVersion, err
}

// changeMembership adds or removes a team member; only the lead may, at the version they read.
func changeMembership(ctx context.Context, teamID, userID, action, teamVersion string) error {
	if action != "add" && action != "remove" {
		return errInvalid
	}
	version, err := strconv.Atoi(teamVersion)
	if err != nil {
		return errInvalid
	}
	return theApp.InTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		r := readsFor(ctx)
		teams, err := r.teams()
		if err != nil {
			return err
		}
		idx := slices.IndexFunc(teams, func(t team) bool { return t.ID == teamID })
		if idx < 0 {
			return errNotFound
		}
		t := teams[idx]
		me := viewerID(ctx)
		if !slices.ContainsFunc(t.Members, func(m member) bool { return m.UserID == me && m.Role == "lead" }) {
			return errForbidden
		}
		if err := claim(ctx, tx, "teams", "version", t.ID, version); err != nil {
			return err
		}
		people, err := r.people()
		if err != nil {
			return err
		}
		if _, ok := people[userID]; !ok {
			return errNotFound
		}
		at := slices.IndexFunc(t.Members, func(m member) bool { return m.UserID == userID })
		switch {
		case action == "add" && at >= 0:
			return nil
		case action == "add":
			_, err := theApp.MustCrudHandler("team_memberships").CreateOne(ctx, map[string]any{
				"team_id": t.ID, "user_id": userID, "role": "member",
			})
			return err
		case at < 0:
			return nil
		case userID == me:
			// A lead removing themselves would leave the team with no one who can change it.
			return errInvalid
		default:
			return theApp.MustCrudHandler("team_memberships").DeleteOne(ctx, t.Members[at].MembershipID)
		}
	})
}

// claim advances table.column for id only while it still holds want; no row is a lost race.
func claim(ctx context.Context, tx *sql.Tx, table, column, id string, want int) error {
	res, err := tx.ExecContext(ctx,
		fmt.Sprintf(`UPDATE %s SET %s = %s + 1 WHERE id = $1 AND %s = $2`, table, column, column, column), id, want)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return errConflict
	}
	return nil
}

func bump(ctx context.Context, tx *sql.Tx, table, column, id string) error {
	_, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET %s = %s + 1 WHERE id = $1`, table, column, column), id)
	return err
}

func notFoundOr(err error) error {
	if crud.IsNotFound(err) {
		return errNotFound
	}
	return err
}

// mountCommands registers the non-live commands. Each takes a JSON body or a plain form post,
// and a form post answers 303 to the page it came from.
func mountCommands(app *framework.App) {
	r := app.Router().Group("/commands", auth.RequireSession(auth.WithRedirectOnFail("/sign-in")))
	r.PostFunc("/teams/{id}/members", func(w http.ResponseWriter, req *http.Request) {
		in, ok := readCommand(w, req)
		if !ok {
			return
		}
		err := changeMembership(req.Context(), req.PathValue("id"), in.Get("user_id"), in.Get("action"), in.Get("v"))
		answer(w, req, in, err)
	})
	r.PostFunc("/projects/{id}/board", func(w http.ResponseWriter, req *http.Request) {
		in, ok := readCommand(w, req)
		if !ok {
			return
		}
		var order []string
		if o := in.Get("order"); o != "" {
			order = strings.Split(o, ",")
		}
		v, err := moveCard(req.Context(), req.PathValue("id"), in.Get("container"), in.Get("moved"), in.Get("version"), order)
		if err != nil {
			writeCommandError(w, req, err)
			return
		}
		ui.RenewSortableVersion(w, strconv.Itoa(v))
		ui.InvalidateScreens(w, projectPath(req.PathValue("id")))
		w.WriteHeader(http.StatusNoContent)
	})
	r.GetFunc("/projects/{id}/board/column", func(w http.ResponseWriter, req *http.Request) {
		ctx := req.Context()
		p, err := readsFor(ctx).project(req.PathValue("id"))
		if err != nil {
			writeCommandError(w, req, notFoundOr(err))
			return
		}
		col, err := boardColumn(ctx, p, req.URL.Query().Get("status"))
		if err != nil {
			writeCommandError(w, req, err)
			return
		}
		ui.RenewSortableVersion(w, strconv.Itoa(p.BoardVersion))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(ui.SortableListItems(col)))
	})
}

func readCommand(w http.ResponseWriter, req *http.Request) (url.Values, bool) {
	if handler.IsJSONContentType(req.Header.Get("Content-Type")) {
		var body map[string]any
		if err := handler.Bind(req, &body); err != nil {
			handler.WriteError(w, req, handler.Errorf(http.StatusBadRequest, "The request body is not valid JSON."))
			return nil, false
		}
		in := url.Values{}
		for k, v := range body {
			in.Set(k, str(v))
		}
		in.Set("_json", "1")
		return in, true
	}
	req.Body = http.MaxBytesReader(w, req.Body, 64<<10)
	if err := req.ParseForm(); err != nil {
		handler.WriteError(w, req, handler.Errorf(http.StatusBadRequest, "The form could not be read."))
		return nil, false
	}
	return req.PostForm, true
}

// answer replies with JSON, or for a form post a 303 back with a conflict notice.
func answer(w http.ResponseWriter, req *http.Request, in url.Values, err error) {
	back := handler.SafeRelativePathOr(in.Get("return"), "/")
	if in.Get("_json") == "" {
		switch {
		case err == nil:
		case errors.Is(err, errConflict):
			back = withNotice(back, "conflict")
		default:
			writeCommandError(w, req, err)
			return
		}
		http.Redirect(w, req, textsafe.SanitizeControlBytes(back), http.StatusSeeOther)
		return
	}
	if err != nil {
		writeCommandError(w, req, err)
		return
	}
	u, _ := url.Parse(back)
	ui.InvalidateScreens(w, u.Path)
	w.WriteHeader(http.StatusNoContent)
}

func writeCommandError(w http.ResponseWriter, req *http.Request, err error) {
	var se *statusErr
	switch {
	case errors.Is(err, errConflict):
		handler.WriteError(w, req, handler.Errorf(http.StatusConflict, "Someone else changed this first. Reload to see their change."))
	case errors.As(err, &se):
		handler.WriteError(w, req, handler.Errorf(se.code, "%s", se.msg))
	default:
		handler.WriteError(w, req, err)
	}
}

func withNotice(path, n string) string {
	u, err := url.Parse(path)
	if err != nil {
		return path
	}
	q := u.Query()
	q.Set("notice", n)
	u.RawQuery = q.Encode()
	return u.String()
}

// rerank sets each id's rank to its position in one UPDATE; every id must be the project's.
func rerank(ctx context.Context, tx *sql.Tx, projectID string, order []string, byID map[string]issue) error {
	var cases strings.Builder
	var args []any
	var moved []string
	for i, id := range order {
		it, ok := byID[id]
		if !ok {
			return errNotFound
		}
		if it.Rank == i+1 {
			continue
		}
		fmt.Fprintf(&cases, " WHEN $%d THEN %d", len(args)+1, i+1)
		args = append(args, id)
		moved = append(moved, id)
	}
	if len(moved) == 0 {
		return nil
	}
	in := make([]string, len(moved))
	for i := range moved {
		in[i] = "$" + strconv.Itoa(i+1)
	}
	q := `UPDATE issues SET rank = CASE id` + cases.String() + ` END WHERE id IN (` + strings.Join(in, ", ") + `)`
	if _, err := tx.ExecContext(ctx, q, args...); err != nil {
		return err
	}
	for _, id := range moved {
		theApp.Live().Changed(ctx, "issues", id, map[string]any{"project_id": projectID})
	}
	return nil
}
