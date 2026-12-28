package ids

import "testing"

func TestNewIDsAreValid(t *testing.T) {
	checks := []struct {
		name string
		ok   bool
	}{
		{"Session", ValidSession(NewSessionID())},
		{"Log", ValidLog(NewLogID())},
		{"Call", ValidCall(NewCallID())},
		{"JTI", ValidJTI(NewJTI())},
		{"Client", ValidClient(NewClientID())},
	}
	for _, c := range checks {
		if !c.ok {
			t.Errorf("New%sID not valid", c.name)
		}
	}
}

func TestParseRejectsWrongPrefix(t *testing.T) {
	if _, err := ParseSession(string(NewLogID())); err == nil {
		t.Error("ParseSession accepted log_ prefix")
	}
}
