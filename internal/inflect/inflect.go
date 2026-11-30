// Package inflect holds the repository's one English singularizer for
// entity display names.
package inflect

import (
	"strings"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// Singular turns a plural English noun into its singular form with a few
// suffix rules and short exception lists; a word that already reads as
// singular comes back unchanged.
func Singular(s string) string {
	if ieNounPlural(s) {
		return s[:len(s)-1]
	}
	if invariantPlural(s) {
		return s
	}
	for _, cut := range []int{1, 2, 3} {
		if endsInWord(s, cutPlurals[cut], "") {
			return s[:len(s)-cut]
		}
	}
	switch {
	case strings.HasSuffix(s, "ies") && len(s) > 3:
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "sses"),
		strings.HasSuffix(s, "statuses"),
		strings.HasSuffix(s, "viruses"),
		s == "buses" || s == "Buses",
		strings.HasSuffix(s, "xes"),
		strings.HasSuffix(s, "ches"),
		strings.HasSuffix(s, "shes"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "ss"),
		strings.HasSuffix(s, "us"),
		strings.HasSuffix(s, "is"):
		return s
	case strings.HasSuffix(s, "s"):
		return s[:len(s)-1]
	}
	return s
}

var ieNouns = []string{
	"auntie", "birdie", "brownie", "calorie", "cookie", "freebie", "genie",
	"goalie", "hoodie", "lie", "movie", "newbie", "pie", "prairie", "rookie",
	"selfie", "smoothie", "sortie", "tie", "zombie",
}

func ieNounPlural(s string) bool {
	return endsInWord(s, ieNouns, "s")
}

func invariantPlural(s string) bool {
	return endsInWord(s, []string{"series", "species", "news"}, "")
}

var cutPlurals = map[int][]string{
	1: {"caches", "niches", "headaches", "menus"},
	2: {
		"aliases", "atlases", "biases", "canvases", "gases", "lenses",
		"echoes", "heroes", "potatoes", "tomatoes",
	},
	3: {"quizzes"},
}

func endsInWord(s string, words []string, suffix string) bool {
	lower := asciicase.Lower(s)
	for _, w := range words {
		tail := w + suffix
		if !strings.HasSuffix(lower, tail) {
			continue
		}
		start := len(s) - len(tail)
		if start == 0 {
			return true
		}
		if prev := s[start-1]; prev == '_' || prev == '-' || prev == ' ' {
			return true
		}
		if prev, first := s[start-1], s[start]; first >= 'A' && first <= 'Z' && prev >= 'a' && prev <= 'z' {
			return true
		}
	}
	return false
}
