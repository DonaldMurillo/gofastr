package dsnredact

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

const (
	unreadableURL = "the database address could not be read: check its host and port, " +
		"and percent-encode special characters in the user name and password (# is %23)"
	unreadableKeywords = "the database address could not be read: it must start with postgres:// in lower case, " +
		"with no quote or space before it, or be key=value pairs, with single quotes around a value that has spaces"
)

var (
	reURLInText = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)(parse )?["' ]*postgres(?:ql)?://[^\n]*`)
	})
	reKeywordInText = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`missing "=" after "(?:[^"\\]|\\.)*" in connection info string`)
	})
	reSettingInText = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`(?i)unrecognized configuration parameter ["' ]*postgres(?:ql)?://[^\n]*`)
	})
)

// Text is Error for an error that is only text.
func Text(s string) string {
	s = reSettingInText().ReplaceAllLiteralString(s, unreadableKeywords)
	s = reKeywordInText().ReplaceAllLiteralString(s, unreadableKeywords)
	return reURLInText().ReplaceAllStringFunc(s, func(part string) string {
		if strings.HasPrefix(part, "parse ") || HasSecret(strings.TrimLeft(part, `"' `)) {
			return unreadableURL
		}
		return part
	})
}

// Error is err without the unreadable database address its text quotes.
func Error(err error) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	if clean := Text(text); clean != text {
		return &addressError{text: clean, err: err}
	}
	return err
}

type addressError struct {
	text string
	err  error
}

func (e *addressError) Error() string { return e.text }

func (e *addressError) Is(target error) bool { return errors.Is(e.err, target) }

func (e *addressError) As(target any) bool {
	if _, address := target.(**url.Error); address {
		return false
	}
	return errors.As(e.err, target)
}
