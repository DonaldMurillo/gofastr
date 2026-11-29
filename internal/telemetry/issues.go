package telemetry

import (
	"encoding/binary"
	"encoding/hex"
	"hash/fnv"
	"slices"
	"strings"
	"time"
)

// Issue is one way requests are failing: the failed requests with the
// same route, status and error, the changing parts of the error set
// aside.
type Issue struct {
	// ID names the issue in a URL and in TraceQuery.Issue.
	ID     string
	Route  string
	Status int
	// Err is the error with its changing parts replaced; Example is the
	// latest failure's error as written.
	Err     string
	Example string
	Count   int
	First   time.Time
	Last    time.Time
	// LastTraceID is the latest failure.
	LastTraceID string
}

// IssueRow is one issue as telemetry_issues and `gofastr telemetry
// issues --json` print it.
func IssueRow(is Issue) map[string]any {
	return map[string]any{
		"id": is.ID, "route": is.Route, "status": is.Status, "error": is.Err, "example": is.Example, "count": is.Count,
		"first": is.First.UTC().Format(time.RFC3339Nano), "last": is.Last.UTC().Format(time.RFC3339Nano), "last_trace_id": is.LastTraceID,
	}
}

// MaxIssues bounds how many distinct issues one listing tracks.
const MaxIssues = 2000

type issueKey struct {
	route  string
	status int
	err    string
}

func stableErr(s string) string {
	isHex := func(c byte) bool {
		return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		j, digits := i, 0
		for j < len(s) && (isHex(s[j]) || (s[j] == '-' && j > i)) {
			if s[j] >= '0' && s[j] <= '9' {
				digits++
			}
			j++
		}
		switch {
		case j-i >= 8 && digits > 0:
			out = append(out, "ID"...)
			i = j
		case s[i] >= '0' && s[i] <= '9':
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			out = append(out, 'N')
		default:
			out = append(out, s[i])
			i++
		}
	}
	return string(out)
}

func (k issueKey) id() string {
	h := fnv.New64a()
	var n [8]byte
	for _, part := range []string{k.route, k.err} {
		binary.LittleEndian.PutUint64(n[:], uint64(len(part)))
		h.Write(n[:])
		h.Write([]byte(part))
	}
	binary.LittleEndian.PutUint64(n[:], uint64(k.status))
	h.Write(n[:])
	return hex.EncodeToString(h.Sum(nil))
}

func keyOf(sum TraceSummary) issueKey {
	return issueKey{route: sum.Route, status: sum.Status, err: stableErr(sum.Err)}
}

// IssueID returns the ID of the issue a failed trace belongs to.
func IssueID(sum TraceSummary) string { return keyOf(sum).id() }

// Issues groups the failed requests that ended in [from, to] and
// returns up to limit groups, the most recently seen first; leftOut
// counts the failures past MaxIssues distinct issues.
func (s *Store) Issues(from, to time.Time, limit int) (issues []Issue, leftOut int, err error) {
	if limit <= 0 {
		return nil, 0, nil
	}
	groups := map[issueKey]*Issue{}
	err = s.scan(KindTraces, from, to, true, true, func(line []byte) bool {
		sum, ok := summary(line)
		if !ok || !sum.Error || !inWindow(sum.Time, from, to) {
			return true
		}
		k := keyOf(sum)
		g := groups[k]
		if g == nil {
			if len(groups) >= MaxIssues {
				leftOut++
				return true
			}
			g = &Issue{ID: k.id(), Route: sum.Route, Status: sum.Status, Err: k.err, Example: sum.Err,
				First: sum.Time, Last: sum.Time, LastTraceID: sum.TraceID}
			groups[k] = g
		}
		g.Count++
		if sum.Time.Before(g.First) {
			g.First = sum.Time
		}
		if sum.Time.After(g.Last) {
			g.Last, g.LastTraceID, g.Example = sum.Time, sum.TraceID, sum.Err
		}
		return true
	})
	if err != nil {
		return nil, 0, err
	}
	issues = make([]Issue, 0, len(groups))
	for _, g := range groups {
		issues = append(issues, *g)
	}
	slices.SortFunc(issues, func(a, b Issue) int {
		if c := b.Last.Compare(a.Last); c != 0 {
			return c
		}
		if a.Count != b.Count {
			if a.Count > b.Count {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return issues[:min(len(issues), limit)], leftOut, nil
}
