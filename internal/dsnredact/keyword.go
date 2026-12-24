package dsnredact

import (
	"errors"
	"strings"
)

// Assignment is one key=value of a keyword DSN; Raw is its text as written.
type Assignment struct{ Key, Value, Raw string }

// Assignments reads a Postgres keyword DSN, "host=db dbname='my app'".
func Assignments(dsn string) ([]Assignment, error) {
	var out []Assignment
	for _, raw := range splitFields(dsn) {
		key, text, found := strings.Cut(raw, "=")
		key = strings.TrimFunc(key, isDSNSpace)
		if !found || key == "" {
			return nil, errors.New(`the DSN has a part that is not "key=value"`)
		}
		value, closed := assignedValue(strings.TrimLeftFunc(text, isDSNSpace))
		if !closed {
			return nil, errors.New("the DSN has a quoted value that is not closed")
		}
		out = append(out, Assignment{Key: key, Value: value, Raw: raw})
	}
	return out, nil
}

func assignedValue(text string) (value string, closed bool) {
	text, quoted := strings.CutPrefix(text, "'")
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '\\' && i+1 < len(text):
			i++
		case text[i] == '\'' && quoted:
			return b.String(), true
		}
		b.WriteByte(text[i])
	}
	return b.String(), !quoted
}

func isDSNSpace(r rune) bool { return r < 0x80 && dsnSpace(byte(r)) }
