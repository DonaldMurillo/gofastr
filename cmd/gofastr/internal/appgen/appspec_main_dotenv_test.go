package appgen

import (
	"strings"
	"testing"
)

// A malformed .env fails the boot instead of opening a fallback database.
func TestMainReturnsDotenvError(t *testing.T) {
	t.Parallel()
	var sb strings.Builder
	writeAppSpecMainPrelude(&sb)
	got := sb.String()
	if strings.Contains(got, "_ = dotenv.LoadAndApply") {
		t.Fatalf("main.go drops the .env load error:\n%s", got)
	}
	if !strings.Contains(got, "if err := dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...); err != nil {\n\t\treturn nil, \"\", err") {
		t.Fatalf("main.go does not return the .env load error:\n%s", got)
	}
}
