// Package fixture is the deterministic data set of the reactive benchmark.
// The SUT seeds its database from it and the load generator derives every
// expected audience from it, so neither side guesses at the other's state.
package fixture

import (
	"fmt"
	"strings"
)

const (
	Users            = 100
	Teams            = 4
	ProjectsPerTeam  = 2
	Projects         = Teams * ProjectsPerTeam
	IssuesPerProject = 100
	DocBodyBytes     = 4096
)

var (
	Statuses   = []string{"todo", "doing", "done"}
	Priorities = []string{"low", "medium", "high", "urgent"}
)

// PrimaryTeam puts 25 users in each team.
func PrimaryTeam(user int) int { return (user-1)%Teams + 1 }

// SecondaryTeam is the second team of the 30 users (30%) whose audiences
// overlap another team's, or 0.
func SecondaryTeam(user int) int {
	switch user % 10 {
	case 1, 4, 7:
		return PrimaryTeam(user)%Teams + 1
	}
	return 0
}

// Overlapping reports whether user belongs to two teams.
func Overlapping(user int) bool { return SecondaryTeam(user) != 0 }

// ViewTeam is the team whose project user's screen shows. An overlapping
// user looks at the other team's work, so membership churn on the
// secondary team takes that screen away and gives it back.
func ViewTeam(user int) int {
	if t := SecondaryTeam(user); t != 0 {
		return t
	}
	return PrimaryTeam(user)
}

// ViewProject splits each team's viewers across its two projects.
func ViewProject(user int) int {
	t := ViewTeam(user)
	return (t-1)*ProjectsPerTeam + 1 + ((user-1)/Teams)%ProjectsPerTeam
}

// ProjectTeam is the team that owns project.
func ProjectTeam(project int) int { return (project-1)/ProjectsPerTeam + 1 }

// ProjectOfIssue and IssueID convert between global issue ids and the
// 1-based position k of an issue within its project.
func ProjectOfIssue(issue int) int { return (issue-1)/IssuesPerProject + 1 }
func IssueID(project, k int) int   { return (project-1)*IssuesPerProject + k }

// Members lists every user of team at seed time, ascending.
func Members(team int) []int {
	var out []int
	for u := 1; u <= Users; u++ {
		if PrimaryTeam(u) == team || SecondaryTeam(u) == team {
			out = append(out, u)
		}
	}
	return out
}

// Viewers lists the users whose screen shows project, ascending.
func Viewers(project int) []int {
	var out []int
	for u := 1; u <= Users; u++ {
		if ViewProject(u) == project {
			out = append(out, u)
		}
	}
	return out
}

// WriterIssue is the one issue user writes to, in the project on its
// screen. Writers never share an issue, so a steady workload has no
// version conflicts by construction.
func WriterIssue(user int) int {
	p := ViewProject(user)
	for i, u := range Viewers(p) {
		if u == user {
			return IssueID(p, i+1)
		}
	}
	panic(fmt.Sprintf("fixture: user %d does not view project %d", user, p))
}

// ContendedIssue is the one issue of project that every contending writer
// changes in the optimistic-contention workload.
func ContendedIssue(project int) int { return IssueID(project, 1) }

// Contenders are the first n viewers of each project, each with its index
// among its project's contenders.
func Contenders(n int) map[int]int {
	out := map[int]int{}
	for p := 1; p <= Projects; p++ {
		for i, u := range Viewers(p) {
			if i < n {
				out[u] = i
			}
		}
	}
	return out
}

// Link is "Blocker blocks Blocked". Links stay inside one project.
type Link struct{ Blocker, Blocked int }

// Links: in every group of four issues, k blocks k+1 and k+2, and k+3
// blocks k+1. The writer issues (low k) sit inside this structure, so a
// status change on them moves other rows' blocker counts.
func Links(project int) []Link {
	var out []Link
	for k := 1; k+3 <= IssuesPerProject; k += 4 {
		id := func(n int) int { return IssueID(project, n) }
		out = append(out, Link{id(k), id(k + 1)}, Link{id(k), id(k + 2)}, Link{id(k + 3), id(k + 1)})
	}
	return out
}

// Issue is the seeded state of one issue.
type Issue struct {
	ID, Project, Assignee int
	Title, Status         string
	Priority              string
}

func SeedIssue(project, k int) Issue {
	members := Members(ProjectTeam(project))
	return Issue{
		ID: IssueID(project, k), Project: project,
		Title:    fmt.Sprintf("Issue %d-%d", project, k),
		Status:   Statuses[k%len(Statuses)],
		Priority: Priorities[k%len(Priorities)],
		Assignee: members[k%len(members)],
	}
}

// DocOfProject: every project has one collaborative document with the
// same id.
func DocOfProject(project int) int { return project }

// DocBody is a deterministic snapshot of about DocBodyBytes bytes.
func DocBody(doc, revision int) string {
	var b strings.Builder
	line := fmt.Sprintf("Doc %d revision %d. The quick brown fox jumps over the lazy dog.\n", doc, revision)
	for b.Len()+len(line) <= DocBodyBytes {
		b.WriteString(line)
	}
	return b.String()
}

// WriteAction is the nth property change a writer makes: priority and
// status alternate, so every other write can flip a blocker open or
// closed and move the blocked count of other rows.
func WriteAction(n int) (field, value string) {
	if n%2 == 0 {
		return "priority", Priorities[(n/2+1)%len(Priorities)]
	}
	return "status", Statuses[(n/2+1)%len(Statuses)]
}

// Open reports whether a status counts as an open blocker.
func Open(status string) bool { return status != "done" }
