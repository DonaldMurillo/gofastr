package uihost

import "testing"

var socialHeads = []string{
	``,
	`<meta name="description" content="Ship: now"><link rel="canonical" href="https://x.test/a">`,
	`<meta property="og:title" content="T">`,
	`<META NAME = "TWITTER:CARD" content=x>`,
	`<meta property=" og:image ">`,
	`<meta property="&#111;g:title">`,
	`<meta name="tw` + "\u0130" + `tter:card">`,
	`<!-- <meta property="og:type"> -->`,
	`<meta property="blog:title">`,
	`<meta property="og` + "\r\n" + `:title">`,
	`<meta property="OG:TITLE" content="T">`,
}

// The host reads every page's head for social tags. A head that holds
// none skips the tokenizer, and that shortcut must never miss a tag the
// tokenizer would have found.
func TestSocialKeyShortcutMissesNoTag(t *testing.T) {
	for _, head := range socialHeads {
		if keys := readSocialKeys(head); len(keys) > 0 && !mayHoldSocialKey(head) {
			t.Errorf("%q sets %v and the shortcut skipped it", head, keys)
		}
	}
	if n := testing.AllocsPerRun(10, func() { socialKeys(socialHeads[1]) }); n != 0 {
		t.Errorf("a head with a description and a canonical link still runs the tokenizer: %v allocations", n)
	}
}

func FuzzSocialKeyShortcut(f *testing.F) {
	for _, head := range socialHeads {
		f.Add(head)
	}
	f.Fuzz(func(t *testing.T, head string) {
		if keys := readSocialKeys(head); len(keys) > 0 && !mayHoldSocialKey(head) {
			t.Fatalf("%q sets %v and the shortcut skipped it", head, keys)
		}
	})
}
