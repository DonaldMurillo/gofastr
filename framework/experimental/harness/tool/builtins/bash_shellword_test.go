package builtins

import "testing"

func TestBlocklistSeesEveryQuotedSpelling(t *testing.T) {
	for _, w := range []string{`'security'`, `"security"`, `\security`, `s\ecurity`, `se''curity`, `"se"cu'ri'ty`, `\\security`} {
		if got := segmentCommands(w + " dump-keychain"); len(got) != 1 || got[0] != "security" {
			t.Errorf("segmentCommands(%s dump-keychain) = %q, want [security]", w, got)
		}
	}
}
