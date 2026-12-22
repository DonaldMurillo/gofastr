package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const ready = "ready-to-merge"

var (
	blocking = []string{"agent-working", "changes-needed", "needs-owner"}
	// gated are the repositories that use the merge labels.
	gated = []string{"donaldmurillo/gofastr", "donaldmurillo/gofastr-native"}
)

type gate struct {
	gh     func(args ...string) ([]byte, error)
	origin func(dir string) string
}

// check returns every reason the merges in a hook event must wait. A merge
// it cannot identify or look up waits too.
func (g gate) check(payload []byte) []string {
	var ev event
	if err := json.Unmarshal(payload, &ev); err != nil {
		return []string{"the hook event cannot be read: " + err.Error()}
	}
	var reasons []string
	for _, m := range merges(ev, g.origin) {
		if m.repo != "" && !slices.Contains(gated, strings.ToLower(m.repo)) {
			continue
		}
		if m.repo == "" || m.number == "" {
			reasons = append(reasons, "write the repository (-R owner/name) and pull request number out in the command, without variables, and use REST rather than GraphQL, so the labels can be checked first")
			continue
		}
		if m.permitted {
			continue
		}
		numbers := []string{m.number}
		if m.stack {
			var err error
			if numbers, err = g.stackUpTo(m); err != nil {
				reasons = append(reasons, err.Error())
				continue
			}
		}
		for _, n := range numbers {
			why, err := g.pull(m.repo, n)
			if err != nil {
				why = append(why, "its state cannot be read: "+err.Error())
			}
			for _, w := range why {
				reasons = append(reasons, fmt.Sprintf("%s#%s: %s", m.repo, n, w))
			}
		}
	}
	return reasons
}

func (g gate) get(into any, path string) error {
	out, err := g.gh("api", path)
	if err != nil {
		return err
	}
	return json.Unmarshal(out, into)
}

// stackUpTo lists the open pull requests a stack merge lands: those below
// m and m itself.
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
	return []string{m.number}, nil
}

func (g gate) pull(repo, number string) ([]string, error) {
	base := "repos/" + repo
	var pr struct {
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Head struct {
			SHA string `json:"sha"`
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
	if isReady {
		pushed, err := g.pushedAt(base, pr.Head.SHA)
		if err != nil {
			return why, err
		}
		marked, err := g.markedAt(base, number)
		if err != nil {
			return why, err
		}
		if marked.Before(pushed) {
			why = append(why, "commits were pushed after "+ready+" was added; review them, then take the label off and add it again")
		}
	} else {
		why = append(why, "it does not have the "+ready+" label")
	}
	open, err := g.openThreads(repo, number)
	if err != nil {
		return why, err
	}
	if open > 0 {
		why = append(why, fmt.Sprintf("%d review threads are unresolved; answer and resolve each one", open))
	}
	return why, nil
}

// pushedAt is when GitHub first saw the commit: its oldest check suite. The
// commit's own date is only used without one, since the author sets it.
func (g gate) pushedAt(base, sha string) (time.Time, error) {
	var suites struct {
		CheckSuites []struct {
			CreatedAt time.Time `json:"created_at"`
		} `json:"check_suites"`
	}
	if err := g.get(&suites, base+"/commits/"+sha+"/check-suites?per_page=100"); err != nil {
		return time.Time{}, err
	}
	var first time.Time
	for _, s := range suites.CheckSuites {
		if first.IsZero() || s.CreatedAt.Before(first) {
			first = s.CreatedAt
		}
	}
	if !first.IsZero() {
		return first, nil
	}
	var c struct {
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	err := g.get(&c, base+"/commits/"+sha)
	return c.Commit.Committer.Date, err
}

// markedAt is when ready-to-merge was last added.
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

// openThreads counts unresolved review threads. A sandbox whose
// proxy refuses GraphQL offers a REST route for them instead.
func (g gate) openThreads(repo, number string) (int, error) {
	owner, name, _ := strings.Cut(repo, "/")
	out, err := g.gh("api", "graphql", "--paginate", "-f", "query="+threadsQuery,
		"-F", "owner="+owner, "-F", "name="+name, "-F", "pr="+number,
		"--jq", ".data.repository.pullRequest.reviewThreads.nodes[].isResolved")
	if err == nil {
		return strings.Count(string(out), "false"), nil
	}
	var threads []struct {
		Resolved bool `json:"resolved"`
	}
	if err := g.get(&threads, "repos/"+repo+"/pulls/"+number+"/ccr/review_threads"); err != nil {
		return 0, err
	}
	open := 0
	for _, t := range threads {
		if !t.Resolved {
			open++
		}
	}
	return open, nil
}
