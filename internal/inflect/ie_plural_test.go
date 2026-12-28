package inflect

import (
	"testing"
)

func TestSingularIeNouns(t *testing.T) {
	for plural, singular := range map[string]string{
		"cookies": "cookie", "brownies": "brownie", "calories": "calorie",
		"zombies": "zombie", "rookies": "rookie", "pies": "pie",
		"fortune_cookies": "fortune_cookie", "home_movies": "home_movie", "bow_ties": "bow_tie", "UserTies": "UserTie", "Cookies": "Cookie",
		"series": "series", "species": "species", "Series": "Series",
		// -y stems whose tail spells an -ie noun stay -y stems.
		"parties": "party", "copies": "copy", "allies": "ally",
		"families": "family", "puppies": "puppy", "lies": "lie",
		// An uppercase run is one word: its interior capital starts nothing.
		"PARTies": "PARTy", "COPies": "COPy", "ALLies": "ALLy",
		"PARTIES": "PARTIES", "COPIES": "COPIES", "COOKIES": "COOKIE",
	} {
		if got := Singular(plural); got != singular {
			t.Errorf("Singular(%q) = %q, want %q", plural, got, singular)
		}
	}
}

func TestSingularSuffixRules(t *testing.T) {
	for in, want := range map[string]string{
		"categories": "category",
		"statuses":   "status",
		"boxes":      "box",
		"batches":    "batch",
		"wishes":     "wish",
		"classes":    "class",
		"users":      "user",
		"Users":      "User",
		"status":     "status",
		"address":    "address",
		"analysis":   "analysis",
		"people":     "people",
		"":           "",
	} {
		if got := Singular(in); got != want {
			t.Errorf("Singular(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSingularWordsEndingInUse(t *testing.T) {
	for input, want := range map[string]string{"houses": "house", "causes": "cause", "abuses": "abuse", "statuses": "status", "buses": "bus", "viruses": "virus"} {
		if got := Singular(input); got != want {
			t.Errorf("Singular(%q) = %q, want %q", input, got, want)
		}
	}
}

// Regular plurals whose suffix rule cut the wrong letters: an admin
// heading read "New Aliase", "New Quizze", "New Cach". Each comes back as
// its singular, in any position a word can end an entity name.
func TestSingularWordsTheSuffixRulesMangled(t *testing.T) {
	for plural, singular := range map[string]string{
		"aliases": "alias", "canvases": "canvas", "biases": "bias", "atlases": "atlas",
		"gases": "gas", "lenses": "lens", "quizzes": "quiz", "caches": "cache",
		"niches": "niche", "heroes": "hero", "potatoes": "potato", "tomatoes": "tomato",
		"echoes": "echo", "menus": "menu", "news": "news",
		"Aliases": "Alias", "email_aliases": "email_alias", "Email Aliases": "Email Alias",
		"userQuizzes": "userQuiz", "page-caches": "page-cache", "MENUS": "MENU",
		// The neighbours the rules already had right stay right.
		"databases": "database", "cases": "case", "phases": "phase", "licenses": "license",
		"expenses": "expense", "matches": "match", "coaches": "coach", "shoes": "shoe",
		"statuses": "status", "bonus": "bonus", "views": "view",
	} {
		if got := Singular(plural); got != singular {
			t.Errorf("Singular(%q) = %q, want %q", plural, got, singular)
		}
	}
}

func TestSingularRegularPlurals(t *testing.T) {
	for plural, singular := range map[string]string{
		"houses": "house", "causes": "cause", "blouses": "blouse", "pauses": "pause",
		"movies": "movie", "ties": "tie", "Movies": "Movie", "Ties": "Tie",
		"parties": "party", "cities": "city", "properties": "property", "statuses": "status",
	} {
		if got := Singular(plural); got != singular {
			t.Errorf("Singular(%q) = %q, want %q", plural, got, singular)
		}
	}
}
