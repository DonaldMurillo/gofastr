package appgen

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
)

// The emitter also serves renders validation never saw: a hook handler
// that is not a Go identifier is neither stubbed nor registered.
func TestHookWithANonIdentifierHandlerIsNotWired(t *testing.T) {
	t.Parallel()
	bp := loadSpecYAML(t, wiringSpec)
	bp.Hooks = append(bp.Hooks,
		appspec.AppSpecHook{ID: "good", Entity: "posts", When: "before_create", Handler: "auditPost"},
		appspec.AppSpecHook{ID: "bad", Entity: "posts", When: "before_create", Handler: "os.Exit"})
	files := mustRenderAppSpecFiles(t, bp)
	main, stubs := fileContent(files, "main.go"), fileContent(files, "stubs.go")
	if !strings.Contains(main, "RegisterHook(framework.BeforeCreate, auditPost)") || !strings.Contains(stubs, "func auditPost(") {
		t.Fatalf("premise: the identifier handler is not wired:\n%s", main)
	}
	if strings.Contains(main, "os.Exit") || strings.Contains(stubs, "os.Exit") {
		t.Errorf("a non-identifier handler reached the generated code")
	}
}

// A hook's description lands in the stub's comment; a newline in it must
// not end the comment and put the rest at declaration position.
func TestHookDescriptionStaysInItsComment(t *testing.T) {
	t.Parallel()
	bp := loadSpecYAML(t, wiringSpec)
	bp.Hooks = append(bp.Hooks, appspec.AppSpecHook{ID: "h", Entity: "posts", When: "before_create", Handler: "auditPost",
		Description: "audit\nfunc injected() {}"})
	stubs := fileContent(mustRenderAppSpecFiles(t, bp), "stubs.go")
	if strings.Contains(stubs, "\nfunc injected()") {
		t.Errorf("the description escaped its comment:\n%s", stubs)
	}
}
