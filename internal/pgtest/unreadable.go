package pgtest

import (
	"strings"
	"testing"
)

const unreadablePassword = "hunter2"

// UnreadableDSNs are addresses lib/pq refuses with an error quoting the password.
var UnreadableDSNs = []string{
	"postgres://u:hunter2#x@h:5432/db",
	"postgres://u:hunter2/x@h:5432/db",
	"postgres://u:hunter2@h:bad/db",
	"postgres://u:hunter2@h/%zz",
	"postgres://u:hunter2 x@h/db",
	`"postgres://u:hunter2@h/db"`,
}

// HidesUnreadableDSN checks text, the output for one of UnreadableDSNs.
func HidesUnreadableDSN(t testing.TB, what, text string) {
	t.Helper()
	if strings.Contains(text, unreadablePassword) {
		t.Errorf("%s printed the password:\n%s", what, text)
	}
	if !strings.Contains(text, "database address could not be read") {
		t.Errorf("%s does not say that the address could not be read:\n%s", what, text)
	}
}
