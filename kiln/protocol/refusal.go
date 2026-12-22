package protocol

import (
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
)

var brokenConstraint = regexp.MustCompile(`(UNIQUE|NOT NULL) constraint failed: (\w+\.\w+(?:, \w+\.\w+)*) \(\d+\)`)

// rowsRefusal words the constraint the database's rows break, by table and column and never by value.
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
