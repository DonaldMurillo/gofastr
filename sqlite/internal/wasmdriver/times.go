//go:build js

package wasmdriver

import (
	"strings"
	"time"
)

// parseLayouts are the text layouts modernc.org/sqlite reads as a time from a
// DATE, DATETIME or TIMESTAMP column. The first is GoFastr's canonical one.
var parseLayouts = []string{
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02T15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04",
	"2006-01-02T15:04",
	"2006-01-02",
}

type timeOptions struct {
	layout            string
	integer           string
	loc               *time.Location
	fromInt, fromText bool
}

func (o timeOptions) in(t time.Time) time.Time {
	if o.loc == nil {
		return t
	}
	return t.In(o.loc)
}

func (o timeOptions) bind(t time.Time) any {
	switch o.integer {
	case "unix":
		return t.Unix()
	case "unix_milli":
		return t.UnixMilli()
	case "unix_micro":
		return t.UnixMicro()
	case "unix_nano":
		return t.UnixNano()
	}
	if o.layout == "" {
		return o.in(t).String()
	}
	return o.in(t).Format(o.layout)
}

func (o timeOptions) parse(s string) (time.Time, bool) {
	text := s
	if i := strings.Index(text, "m="); i > 0 {
		text = text[:i]
	}
	if t, err := time.Parse(timeLayouts["string_no_monotonic"], strings.TrimSpace(text)); err == nil {
		return o.in(t), true
	}
	text, utc := strings.CutSuffix(s, "Z")
	loc := time.UTC
	if o.loc != nil && !utc {
		loc = o.loc
	}
	for _, layout := range parseLayouts {
		if t, err := time.ParseInLocation(layout, text, loc); err == nil {
			return o.in(t), true
		}
	}
	return time.Time{}, false
}

func (o timeOptions) integerTime(v int64) time.Time {
	var t time.Time
	switch {
	case o.integer == "unix_micro":
		t = time.UnixMicro(v)
	case o.integer == "unix_nano":
		t = time.Unix(0, v)
	case v > 1e12 || v < -1e12:
		t = time.UnixMilli(v)
	default:
		t = time.Unix(v, 0)
	}
	return o.in(t.UTC())
}

func isTimeType(decl string) bool {
	return decl == "DATE" || decl == "DATETIME" || decl == "TIMESTAMP"
}
