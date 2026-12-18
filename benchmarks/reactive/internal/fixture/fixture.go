// Package fixture is the benchmark's deterministic data set; the SUT seeds
// from it and the load generator derives every expected audience from it.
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

func PrimaryTeam(user int) int { return (user-1)%Teams + 1 }

// SecondaryTeam is the second team of the 30 overlapping users, or 0.
func SecondaryTeam(user int) int {
	switch user % 10 {
	case 1, 4, 7:
		return PrimaryTeam(user)%Teams + 1
	}
	return 0
}

func Overlapping(user int) bool { return SecondaryTeam(user) != 0 }

// ViewTeam: an overlapping user watches the other team's project, so churn
// on that team takes the screen away and back.
func ViewTeam(user int) int {
	if t := SecondaryTeam(user); t != 0 {
		return t
	}
	return PrimaryTeam(user)
}

func ViewProject(user int) int {
	t := ViewTeam(user)
	return (t-1)*ProjectsPerTeam + 1 + ((user-1)/Teams)%ProjectsPerTeam
}

func ProjectTeam(project int) int { return (project-1)/ProjectsPerTeam + 1 }

func ProjectOfIssue(issue int) int { return (issue-1)/IssuesPerProject + 1 }
func IssueID(project, k int) int   { return (project-1)*IssuesPerProject + k }

func Members(team int) []int {
	var out []int
	for u := 1; u <= Users; u++ {
		if PrimaryTeam(u) == team || SecondaryTeam(u) == team {
			out = append(out, u)
		}
	}
	return out
}

func Viewers(project int) []int {
	var out []int
	for u := 1; u <= Users; u++ {
		if ViewProject(u) == project {
			out = append(out, u)
		}
	}
	return out
}

// WriterIssue: writers never share an issue, so a steady run has no
// version conflicts.
func WriterIssue(user int) int {
	p := ViewProject(user)
	for i, u := range Viewers(p) {
		if u == user {
			return IssueID(p, i+1)
		}
	}
	panic(fmt.Sprintf("fixture: user %d does not view project %d", user, p))
}

func ContendedIssue(project int) int { return IssueID(project, 1) }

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

// Link is "Blocker blocks Blocked", inside one project.
type Link struct{ Blocker, Blocked int }

// Links: in each group of four, k blocks k+1 and k+2, and k+3 blocks k+1.
func Links(project int) []Link {
	var out []Link
	for k := 1; k+3 <= IssuesPerProject; k += 4 {
		id := func(n int) int { return IssueID(project, n) }
		out = append(out, Link{id(k), id(k + 1)}, Link{id(k), id(k + 2)}, Link{id(k + 3), id(k + 1)})
	}
	return out
}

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

func DocOfProject(project int) int { return project }

func DocBody(doc, revision int) string {
	var b strings.Builder
	line := fmt.Sprintf("Doc %d revision %d. The quick brown fox jumps over the lazy dog.\n", doc, revision)
	for b.Len()+len(line) <= DocBodyBytes {
		b.WriteString(line)
	}
	return b.String()
}

// WriteAction alternates priority and status, so writes move blocker counts.
func WriteAction(n int) (field, value string) {
	if n%2 == 0 {
		return "priority", Priorities[(n/2+1)%len(Priorities)]
	}
	return "status", Statuses[(n/2+1)%len(Statuses)]
}

func Open(status string) bool { return status != "done" }
