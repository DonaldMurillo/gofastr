package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

const (
	ready = "ready-to-merge"
	// review is the check that the review started by ready sets on a commit.
	review   = "GoFastr Agent Review"
	reviewed = "donaldmurillo/gofastr"
)

var (
	blocking = []string{"agent-working", "changes-needed", "needs-owner"}
	gated    = []string{"donaldmurillo/gofastr", "donaldmurillo/gofastr-native"}
)

type gate struct {
	gh     func(args ...string) ([]byte, error)
	origin func(dir string) string
}

func readEvent(payload []byte) (ev event, err error) {
	if err = handler.CheckObjectKeys(payload, handler.FoldJSONKey); err != nil {
		return ev, err
	}
	err = jsonexact.Unmarshal(payload, &ev) //gofastr:allow(GOFASTR1407) CheckObjectKeys above refused duplicate and case-folded keys
	return ev, err
}

// check returns every reason the merges in a hook event must wait.
func (g gate) check(payload []byte) []string {
	ev, err := readEvent(payload)
	if err != nil {
		return []string{"the hook event cannot be read: " + err.Error()}
	}
	var reasons []string
	for _, m := range merges(ev, g.origin) {
		reasons = append(reasons, g.hold(m)...)
	}
	return reasons
}

func (g gate) hold(m merge) []string {
	if m.repo != "" && !slices.Contains(gated, strings.ToLower(m.repo)) {
		return nil
	}
	if m.repo == "" || m.number == "" {
		return []string{"write the repository (-R owner/name) and pull request number out in the command or the merge tool's input, without variables, and use REST rather than GraphQL, so the labels can be checked first"}
	}
	if m.permitted {
		return nil
	}
	numbers, err := g.lands(m)
	if err != nil {
		return []string{err.Error()}
	}
	var reasons []string
	for _, n := range numbers {
		why, err := g.pull(m.repo, n)
		if err != nil {
			why = append(why, "its state cannot be read: "+err.Error())
		}
		for _, w := range why {
			reasons = append(reasons, fmt.Sprintf("%s#%s: %s", m.repo, n, w))
		}
	}
	return reasons
}

// advice says what the review of each pull request that a merge lands still
// needs from the agent. It never holds a merge: a state that cannot be read
// gives no advice.
func (g gate) advice(payload []byte) []string {
	ev, err := readEvent(payload)
	if err != nil {
		return nil
	}
	var advice []string
	for _, m := range merges(ev, g.origin) {
		if !strings.EqualFold(m.repo, reviewed) || m.number == "" {
			continue
		}
		numbers, err := g.lands(m)
		if err != nil {
			continue
		}
		for _, n := range numbers {
			if next := g.afterMerge(m.repo, n); next != "" {
				advice = append(advice, fmt.Sprintf("%s#%s: %s", m.repo, n, next))
			}
		}
	}
	return advice
}

func (g gate) afterMerge(repo, number string) string {
	var pr struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	var checks struct {
		Statuses []struct {
			Context string `json:"context"`
			State   string `json:"state"`
		} `json:"statuses"`
	}
	if g.get(&pr, "repos/"+repo+"/pulls/"+number) != nil ||
		g.get(&checks, "repos/"+repo+"/commits/"+pr.Head.SHA+"/status?per_page=100") != nil {
		return ""
	}
	const start = "comment \"@gofastr-agent-review review\" on the pull request"
	const unfinished = "the " + review + " of this commit has not finished. It goes on after the merge: read its summary comment in a few minutes, and fix what must be fixed in a new pull request. If no review is running, " + start + "."
	for _, s := range checks.Statuses {
		switch {
		case s.Context != review:
		case s.State == "success":
			return ""
		case s.State == "pending":
			return unfinished
		case s.State == "error":
			return "the " + review + " of this commit broke off. To start it again, also after the merge, " + start + "."
		default:
			return "the " + review + " did not approve this commit. Read its summary comment, and fix what must be fixed in a new pull request."
		}
	}
	return unfinished
}

func (g gate) get(into any, path string) error {
	out, err := g.gh("api", path)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, into)
}

// lands lists the pull requests that a merge lands.
func (g gate) lands(m merge) ([]string, error) {
	if m.stack {
		return g.stackUpTo(m)
	}
	return []string{m.number}, nil
}

// stackUpTo lists the open pull requests a stack merge lands.
func (g gate) stackUpTo(m merge) ([]string, error) {
	var stacks []struct {
		PullRequests []struct {
			Number int    `json:"number"`
			State  string `json:"state"`
		} `json:"pull_requests"`
	}
	if err := g.get(&stacks, "repos/"+m.repo+"/stacks?pull_request="+m.number); err != nil {
		return nil, err
	}
	for _, s := range stacks {
		var numbers []string
		for _, p := range s.PullRequests {
			n := fmt.Sprint(p.Number)
			if p.State == "open" || n == m.number {
				numbers = append(numbers, n)
			}
			if n == m.number {
				return numbers, nil
			}
		}
	}
	if m.layered {
		return nil, fmt.Errorf("%s#%s: GitHub lists no stack for it, so the layers below it cannot be checked; merge it without the stack option", m.repo, m.number)
	}
	return []string{m.number}, nil
}

func (g gate) pull(repo, number string) ([]string, error) {
	base := "repos/" + repo
	var pr struct {
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Head struct {
			SHA  string `json:"sha"`
			Ref  string `json:"ref"`
			Repo struct {
				FullName string `json:"full_name"`
			} `json:"repo"`
		} `json:"head"`
	}
	if err := g.get(&pr, base+"/pulls/"+number); err != nil {
		return nil, err
	}
	var why []string
	isReady := false
	for _, l := range pr.Labels {
		isReady = isReady || l.Name == ready
		if slices.Contains(blocking, l.Name) {
			why = append(why, "it has the "+l.Name+" label")
		}
	}
	readyWhy, err := g.checkReadyFreshness(base, number, isReady, pr.Head.Repo.FullName, pr.Head.Ref, pr.Head.SHA)
	if err != nil {
		return append(why, readyWhy...), err
	}
	why = append(why, readyWhy...)
	reviewWhy, err := g.checkReviewBlocks(repo, base, number)
	return append(why, reviewWhy...), err
}

func (g gate) checkReadyFreshness(base, number string, isReady bool, headRepo, headRef, headSHA string) ([]string, error) {
	if !isReady {
		return []string{"it does not have the " + ready + " label"}, nil
	}
	pushed, err := g.pushedAt(headRepo, headRef, headSHA)
	if err != nil {
		return nil, err
	}
	marked, err := g.markedAt(base, number)
	if err != nil {
		return nil, err
	}
	if marked.Before(pushed) {
		return []string{"commits were pushed after " + ready + " was added; review them, then take the label off and add it again"}, nil
	}
	return nil, nil
}

func (g gate) checkReviewBlocks(repo, base, number string) ([]string, error) {
	var why []string
	open, err := g.openThreads(repo, number)
	if err != nil {
		return why, err
	}
	if open > 0 {
		why = append(why, fmt.Sprintf("%d review threads are unresolved; answer and resolve each one", open))
	}
	cr, err := g.changesRequested(base, number)
	if err != nil {
		return why, err
	}
	if len(cr) > 0 {
		why = append(why, fmt.Sprintf("active CHANGES_REQUESTED review from %s; address it and get re-approval or dismissal", strings.Join(cr, ", ")))
	}
	return why, nil
}

// changesRequested returns reviewers whose latest decisive review state
// (CHANGES_REQUESTED, APPROVED, or DISMISSED) is still CHANGES_REQUESTED.
func (g gate) changesRequested(base, number string) ([]string, error) {
	active := map[string]bool{}
	for page := 1; ; page++ {
		var reviews []struct {
			State string `json:"state"`
			User  struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		if err := g.get(&reviews, fmt.Sprintf("%s/pulls/%s/reviews?per_page=100&page=%d", base, number, page)); err != nil {
			return nil, err
		}
		for _, r := range reviews {
			login := r.User.Login
			if login == "" {
				continue
			}
			switch r.State {
			case "CHANGES_REQUESTED":
				active[login] = true
			case "APPROVED", "DISMISSED":
				delete(active, login)
			}
		}
		if len(reviews) < 100 {
			break
		}
	}
	if len(active) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(active))
	for login := range active {
		out = append(out, login)
	}
	slices.Sort(out)
	return out, nil
}

// pushedAt is when the branch last moved to the commit.
func (g gate) pushedAt(repo, branch, sha string) (time.Time, error) {
	var moves []struct {
		After     string    `json:"after"`
		Timestamp time.Time `json:"timestamp"`
	}
	path := "repos/" + repo + "/activity?per_page=100&ref=" + url.QueryEscape("refs/heads/"+branch)
	if err := g.get(&moves, path); err != nil {
		return time.Time{}, err
	}
	var last time.Time
	for _, m := range moves {
		if m.After == sha && m.Timestamp.After(last) {
			last = m.Timestamp
		}
	}
	if last.IsZero() {
		return last, fmt.Errorf("GitHub lists no push of %s to %s", sha, branch)
	}
	return last, nil
}

func (g gate) markedAt(base, number string) (time.Time, error) {
	var last time.Time
	for page := 1; ; page++ {
		var events []struct {
			Event     string    `json:"event"`
			CreatedAt time.Time `json:"created_at"`
			Label     struct {
				Name string `json:"name"`
			} `json:"label"`
		}
		if err := g.get(&events, fmt.Sprintf("%s/issues/%s/events?per_page=100&page=%d", base, number, page)); err != nil {
			return last, err
		}
		for _, e := range events {
			if e.Event == "labeled" && e.Label.Name == ready && e.CreatedAt.After(last) {
				last = e.CreatedAt
			}
		}
		if len(events) < 100 {
			return last, nil
		}
	}
}

const threadsQuery = `query($owner: String!, $name: String!, $pr: Int!, $endCursor: String) {
  repository(owner: $owner, name: $name) { pullRequest(number: $pr) {
    reviewThreads(first: 100, after: $endCursor) { pageInfo { hasNextPage endCursor } nodes { isResolved } } } } }`

// openThreads falls back to the REST route of sandboxes that refuse GraphQL.
func (g gate) openThreads(repo, number string) (int, error) {
	owner, name, _ := strings.Cut(repo, "/")
	out, err := g.gh("api", "graphql", "--paginate", "-f", "query="+threadsQuery,
		"-F", "owner="+owner, "-F", "name="+name, "-F", "pr="+number,
		"--jq", ".data.repository.pullRequest.reviewThreads.nodes[].isResolved")
	if err == nil {
		return strings.Count(string(out), "false"), nil
	}
	out, err = g.gh("api", "repos/"+repo+"/pulls/"+number+"/ccr/review_threads", "--paginate", "--jq", ".[].resolved")
	if err != nil {
		return 0, err
	}
	return strings.Count(string(out), "false"), nil
}
