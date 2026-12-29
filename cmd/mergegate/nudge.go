package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// nudge is what to tell an agent that is about to stop while the pull
// request of its branch is pushed and green but was never handed to the
// review app. It is empty when there is nothing to say: no pull request,
// work still local, checks running or failed, or a label that already says
// whose turn it is.
func (g gate) nudge(repo, branch, local string) (key, text string) {
	if !strings.EqualFold(repo, reviewed) || branch == "" || branch == "HEAD" {
		return "", ""
	}
	owner, _, _ := strings.Cut(repo, "/")
	var pulls []struct {
		Number int  `json:"number"`
		Draft  bool `json:"draft"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := g.get(&pulls, "repos/"+repo+"/pulls?state=open&head="+url.QueryEscape(owner+":"+branch)); err != nil || len(pulls) == 0 {
		return "", ""
	}
	pr := pulls[0]
	if pr.Draft || pr.Head.SHA != local {
		return "", ""
	}
	for _, l := range pr.Labels {
		if l.Name == ready || l.Name == "changes-needed" || l.Name == "needs-owner" {
			return "", ""
		}
	}
	if !g.checksPassed(repo, local) {
		return "", ""
	}
	if g.reviewSeen(repo, local) {
		return "", ""
	}
	return fmt.Sprintf("%s#%d@%s", repo, pr.Number, local), fmt.Sprintf(
		"Pull request #%[1]d is pushed and its checks passed, but it does not have %[3]s, so the %[4]s has not read it and it cannot merge.\n"+
			"If the work is finished, hand it over now:\n"+
			"  gh pr edit %[1]d -R %[2]s --remove-label agent-working --add-label %[3]s\n"+
			"That starts the review. Wait for its check, answer and resolve what it finds, and after a push take the label off and add it again.\n"+
			"If the work is not finished, say what is left and carry on.",
		pr.Number, repo, ready, review)
}

// checksPassed reports that the commit has check runs, all finished, none failed.
func (g gate) checksPassed(repo, sha string) bool {
	base := "repos/" + repo + "/commits/" + sha + "/check-runs?per_page=100"
	path := base
	for page, seen, total := 1, 0, 0; ; page++ {
		var runs struct {
			TotalCount int `json:"total_count"`
			CheckRuns  []struct {
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"check_runs"`
		}
		if err := g.get(&runs, path); err != nil || len(runs.CheckRuns) == 0 {
			return false
		}
		for _, r := range runs.CheckRuns {
			if r.Status != "completed" || !slices.Contains([]string{"success", "skipped", "neutral"}, r.Conclusion) {
				return false
			}
		}
		seen += len(runs.CheckRuns)
		total = max(total, runs.TotalCount)
		if seen >= total {
			return true
		}
		path = fmt.Sprintf("%s&page=%d", base, page+1)
	}
}

// reviewSeen reports that the review app set its check on the commit, in any
// state, or that the checks cannot be read.
func (g gate) reviewSeen(repo, sha string) bool {
	var checks struct {
		Statuses []struct {
			Context string `json:"context"`
		} `json:"statuses"`
	}
	if g.get(&checks, "repos/"+repo+"/commits/"+sha+"/status?per_page=100") != nil {
		return true
	}
	for _, s := range checks.Statuses {
		if s.Context == review {
			return true
		}
	}
	return false
}
