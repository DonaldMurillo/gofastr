package appspec

import (
	"strings"
	"testing"
)

// seedRefSpec seeds people, then tasks; a row of either is one line, its keys
// apart by "; ".
func seedRefSpec(people, tasks, rest string) string {
	rows := func(s string) string {
		if s == "" || strings.HasPrefix(s, "count:") {
			return "    " + s + "\n"
		}
		return "    rows:\n      - " + strings.ReplaceAll(strings.ReplaceAll(s, "; ", "\n        "), " | ", "\n      - ") + "\n"
	}
	return `app:
  name: Demo
  module: example.com/demo
entities:
  - name: people
    fields:
      - name: email
        type: string
        required: true
      - name: badge
        type: int
      - name: level
        type: enum
        values: [low, high]
      - name: joined
        type: date
      - name: boss_id
        type: relation
        to: people
  - name: tasks
    fields:
      - name: title
        type: string
        required: true
      - name: person_id
        type: relation
        to: people
seed:
  - entity: people
` + rows(people) + "  - entity: tasks\n" + rows(tasks) + rest
}

const seedRefID = "00000000-0000-4000-8000-00000000000"

func TestSeedRefusesAReferenceNoRowAnswers(t *testing.T) {
	const ada = "email: ada@example.com; badge: 7; id: " + seedRefID + "1"
	for name, tc := range map[string]struct{ people, tasks, want string }{
		"no such value":        {ada, `title: a; person_id: "@people.email=eva@example.com"`, `seed row 1 for entity "tasks" sets "person_id" to "@people.email=eva@example.com", but no row seeded before it is a people row with email "eva@example.com"`},
		"no such number":       {ada, `title: a; person_id: "@people.badge=8"`, `badge "8"`},
		"no such column":       {ada, `title: a; person_id: "@people.mail=ada@example.com"`, `a people row with mail`},
		"no such id":           {ada, "title: a; person_id: " + seedRefID + "2", `a people row with id "` + seedRefID + `2"`},
		"ids the app makes":    {"email: ada@example.com", "title: a; person_id: " + seedRefID + "1", `a people row with id`},
		"generated rows":       {"count: 3", `title: a; person_id: "@people.email=ada@example.com"`, `a people row with email "ada@example.com"`},
		"a later row":          {`email: a@example.com; boss_id: "@people.email=b@example.com" | email: b@example.com`, "title: a", `seed row 1 for entity "people" sets "boss_id"`},
		"the row itself":       {`email: a@example.com; boss_id: "@people.email=a@example.com"`, "title: a", `seed row 1 for entity "people" sets "boss_id"`},
		"an id of a later row": {"email: a@example.com; id: " + seedRefID + "1; boss_id: " + seedRefID + "2 | email: b@example.com; id: " + seedRefID + "2", "title: a", `seed row 1 for entity "people" sets "boss_id"`},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := validateSeedSpec(t, seedRefSpec(tc.people, tc.tasks, "")); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("validate error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestSeedAcceptsAReferenceARowMayAnswer(t *testing.T) {
	const ada = "email: ada@example.com; badge: 7; id: " + seedRefID + "1; joined: 2026-01-15"
	hook := func(entity, when string) string {
		return "hooks:\n  - id: h\n    entity: " + entity + "\n    when: " + when + "\n    handler: fillHook\n"
	}
	missing := `title: a; person_id: "@people.email=eva@example.com"`
	for name, tc := range map[string]struct{ people, tasks, rest string }{
		"a value":            {ada, `title: a; person_id: "@people.email=ada@example.com"`, ""},
		"a number":           {ada, `title: a; person_id: "@people.badge=7"`, ""},
		"an id":              {ada, "title: a; person_id: " + seedRefID + "1", ""},
		"an earlier row":     {`email: a@example.com | email: b@example.com; boss_id: "@people.email=a@example.com"`, "title: a", ""},
		"its own id":         {"email: a@example.com; id: " + seedRefID + "1; boss_id: " + seedRefID + "1", "title: a", ""},
		"a generated row":    {"count: 3", `title: a; person_id: "@people.level=low"`, ""},
		"a date":             {ada, `title: a; person_id: "@people.joined=2026-01-15T00:00:00Z"`, ""},
		"a hook on people":   {ada, missing, hook("people", "before_create")},
		"a hook adding rows": {ada, missing, hook("tasks", "after_create")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := validateSeedSpec(t, seedRefSpec(tc.people, tc.tasks, tc.rest)); err != nil {
				t.Errorf("validate refused a seed the app takes: %v", err)
			}
		})
	}
}
