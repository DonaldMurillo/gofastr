package componentstarter

import (
	"embed"
	"strings"
)

//go:embed templates/*.go
var templates embed.FS

func Slugs() []string {
	entries, err := templates.ReadDir("templates")
	if err != nil {
		panic(err)
	}
	slugs := make([]string, len(entries))
	for index, entry := range entries {
		slugs[index] = strings.TrimSuffix(entry.Name(), ".go")
	}
	return slugs
}

func Filename(slug string) string {
	return strings.ReplaceAll(slug, "-", "_") + "_component.go"
}

func Source(slug, pkg string) (string, bool) {
	data, err := templates.ReadFile("templates/" + slug + ".go")
	if err != nil {
		return "", false
	}
	return strings.Replace(string(data), "package components\n", "package "+pkg+"\n", 1), true
}
