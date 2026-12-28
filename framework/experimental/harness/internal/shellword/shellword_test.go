package shellword

import "testing"

func TestStripReadsEveryQuotedSpellingAsTheName(t *testing.T) {
	for _, w := range []string{`rm`, `'rm'`, `"rm"`, `\rm`, `r\m`, `r''m`, `"r"'m'`, `\\rm`, `r"\"m`} {
		if got := Strip(w); got != "rm" {
			t.Errorf("Strip(%q) = %q, want rm", w, got)
		}
	}
}
