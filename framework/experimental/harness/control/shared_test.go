package control

import (
	"errors"
	"reflect"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

func TestParseEventIDIsTheOneResumeCursor(t *testing.T) {
	for raw, want := range map[string]struct {
		since  uint64
		resume bool
		err    bool
	}{
		"":                     {},
		"0":                    {0, true, false},
		"42":                   {42, true, false},
		"18446744073709551615": {18446744073709551615, true, false},
		"18446744073709551616": {err: true},
		"-1":                   {err: true},
		"abc":                  {err: true},
		"1e3":                  {err: true},
		" 1":                   {err: true},
	} {
		since, resume, err := ParseEventID(raw)
		if (err != nil) != want.err || since != want.since || resume != want.resume {
			t.Errorf("ParseEventID(%q) = %d, %v, %v; want %d, %v, err %v", raw, since, resume, err, want.since, want.resume, want.err)
		}
		if err != nil && !errors.Is(err, ErrBadEventID) {
			t.Errorf("ParseEventID(%q) error %v is not ErrBadEventID", raw, err)
		}
	}
}

func TestCommandSessionCoversEveryCommand(t *testing.T) {
	cmds := []Command{SendInput{}, CancelTurn{}, AnswerPermission{}, CreateSession{}, AttachSession{},
		DetachSession{}, SetModel{}, EnterPlanMode{}, ExitPlanMode{}, CustomCommand{}}
	if len(cmds) != len(AllCommandKinds()) {
		t.Fatalf("command list is stale: %d commands, %d kinds", len(cmds), len(AllCommandKinds()))
	}
	sess := ids.NewSessionID()
	for _, c := range cmds {
		v := reflect.New(reflect.TypeOf(c)).Elem()
		f := v.FieldByName("SessionID")
		if f.IsValid() {
			f.Set(reflect.ValueOf(sess))
		}
		got, ok := CommandSession(v.Interface().(Command))
		if ok != f.IsValid() || got != map[bool]ids.SessionID{true: sess}[f.IsValid()] {
			t.Errorf("CommandSession(%s) = %q, %v; it has a SessionID field: %v", c.CommandKind(), got, ok, f.IsValid())
		}
	}
}
