package permission

import "testing"

func TestExecFlagSeesEveryQuotedSpelling(t *testing.T) {
	for _, w := range []string{`'-exec'`, `"-exec"`, `\-exec`, `-e\xec`, `-ex''ec`, `"-ex"e'c'`, `\\-exec`} {
		if !hasExecArg("find . " + w + " sh {} +") {
			t.Errorf("hasExecArg missed %s", w)
		}
	}
}
