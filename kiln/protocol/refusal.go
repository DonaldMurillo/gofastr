package protocol

import (
	"cmp"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
)

var brokenConstraint = regexp.MustCompile(`(UNIQUE|NOT NULL) constraint failed: (\w+\.\w+(?:, \w+\.\w+)*) \(\d+\)`)

var repeatedColumn = regexp.MustCompile(`duplicate column name: (\w+)|fields \w+ and (\w+) name one column`)

var repeatedIndex = regexp.MustCompile(`declares two different indexes named "([^"]+)"|index name "([^"]+)" is used on both`)

// rowsRefusal words what the database's rows or columns refuse, by table and column and never by value.
func rowsRefusal(op journal.Op, err error) (Result, bool) {
	text := err.Error()
	if m := brokenConstraint.FindAllStringSubmatch(text, -1); len(m) > 0 {
		constraint, columns := m[len(m)-1][1], m[len(m)-1][2]
		if constraint == "UNIQUE" {
			return invalid("the edit was refused: rows repeat a value in %s, which must be unique", columns).
				withHint("change or delete the repeating rows, or send the edit without the unique"), true
		}
		return invalid("the edit was refused: a row has no value for %s, which is required", columns).
			withHint("give every row a value, or make the field optional, then send the edit again"), true
	}
	if m := repeatedColumn.FindStringSubmatch(text); m != nil {
		return conflict("the edit was refused: the table already has a column named %s", cmp.Or(m[1], m[2])).
			withHint("column names are compared without case, and the runtime adds id, created_at, updated_at and deleted_at itself"), true
	}
	if m := repeatedIndex.FindStringSubmatch(text); m != nil {
		return conflict("the edit was refused: the database already has another index named %s", cmp.Or(m[1], m[2])).
			withHint("index names are shared by every table: name this one differently, or leave its name out"), true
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
