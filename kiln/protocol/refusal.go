package protocol

import (
	"cmp"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
)

var brokenConstraint = regexp.MustCompile(`(UNIQUE|NOT NULL) constraint failed: (\w+\.\w+(?:, \w+\.\w+)*) \(\d+\)`)

const quoted = `("(?:[^"\\]|\\.)+")`

// namesRefusals word an error by the table, column, index, entity and relation names in it, which the agent chose.
var namesRefusals = []struct {
	find *regexp.Regexp
	word func(names []string) Result
}{{
	regexp.MustCompile(`duplicate column name: (\w+)|fields \w+ and (\w+) name one column`),
	func(n []string) Result {
		return conflict("the edit was refused: the table already has a column named %s", cmp.Or(n...)).
			withHint("column names are compared without case, and the runtime adds id, created_at, updated_at and deleted_at itself")
	},
}, {
	regexp.MustCompile(`declares two different indexes named "([^"]+)"|index name "([^"]+)" is used on both`),
	func(n []string) Result {
		return conflict("the edit was refused: the database already has another index named %s", cmp.Or(n...)).
			withHint("index names are shared by every table: name this one differently, or leave its name out")
	},
}, {
	regexp.MustCompile(`there is already (a table|an index) named (\w+)`),
	func(n []string) Result {
		return conflict("the edit was refused: the database already has %s named %s", n[0], n[1]).
			withHint("tables and indexes share one set of names: name this one differently, or leave an index's name out")
	},
}, {
	regexp.MustCompile(`rebuild (\w+): copy rows: datatype mismatch|seed \d+ \(([^)]+)\): insert (?s:.*): datatype mismatch`),
	func(n []string) Result {
		return invalid("the edit was refused: a row's %s.id is not a whole number, which an int id has to be", cmp.Or(n...)).
			withHint("make id a uuid or a string, or give every row a whole number as its id")
	},
}, {
	regexp.MustCompile(`relation ` + quoted + ` references unknown entity ` + quoted),
	func(n []string) Result {
		return invalid("the edit was refused: the many_to_many relation %s needs entity %s, which the app would not have", n[0], n[1]).
			withHint("add that entity first, or remove the relation with update_entity")
	},
}, {
	regexp.MustCompile(`entity ` + quoted + ` relation ` + quoted + `: join entity ` + quoted + ` declares no column ` + quoted),
	func(n []string) Result {
		return invalid("the edit was refused: relation %s of entity %s goes through the table of entity %s, which has no field %s", n[1], n[0], n[2], n[3]).
			withHint("the entity a relation goes through needs both its local_key and its foreign_key_target as fields; or name a table no entity uses in through")
	},
}, {
	regexp.MustCompile(`relation ` + quoted + `: through table ` + quoted + ` and join entity ` + quoted + `'s table ` + quoted),
	func(n []string) Result {
		return invalid("the edit was refused: relation %s goes through %s, and entity %s spells that table %s", n[0], n[1], n[2], n[3]).
			withHint("spell through the way that entity spells its table")
	},
}}

// rowsRefusal words what the database refuses, by the names involved and never by a row's value.
func rowsRefusal(op journal.Op, err error) (Result, bool) {
	text := err.Error()
	if m := brokenConstraint.FindAllStringSubmatch(text, -1); len(m) > 0 {
		constraint, columns := m[len(m)-1][1], m[len(m)-1][2]
		if constraint == "UNIQUE" {
			return invalid("the edit was refused: rows repeat a value in %s, which must be unique", columns).
				withHint(uniqueConstraintHint(op)), true
		}
		return invalid("the edit was refused: a row has no value for %s, which is required", columns).
			withHint("give every row a value, or make the field optional, then send the edit again"), true
	}
	for _, refusal := range namesRefusals {
		if m := refusal.find.FindStringSubmatch(text); m != nil {
			return refusal.word(m[1:]), true
		}
	}
	if !strings.Contains(text, "FOREIGN KEY constraint failed") {
		return Result{}, false
	}
	if op == journal.OpDeleteEntity {
		return invalid("the edit was refused: rows of another entity still point at rows of this one").
			withHint("delete those rows, or remove the relation with update_entity, then send delete_entity again"), true
	}
	return invalid("the edit was refused: a row points at a related row that does not exist").
		withHint("add the related row first, or fix the id"), true
}

func uniqueConstraintHint(op journal.Op) string {
	if op == journal.OpAddSeed {
		return "give each seed row a distinct value that is not already in the table, then send add_seed again"
	}
	return "change or delete the repeating rows, or send the edit without the unique"
}
