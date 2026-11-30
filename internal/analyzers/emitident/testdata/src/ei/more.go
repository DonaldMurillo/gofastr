package ei

import (
	"fmt"
	"go/token"
	"strings"
)

// A CSS string slot: a font family breaks out of its quotes.
func fontFace(family string) string {
	return fmt.Sprintf("font-family: '%s';", family) // want `identifier slot "'%s'"`
}

// A strings transform of an ungated name is still ungated.
func trimmed(name string) string {
	return fmt.Sprintf("var %s = 1", strings.TrimSpace(name)) // want `identifier slot "var %s"`
}

// A check's success arm gates the emits inside it, not the one after.
func afterSuccessArm(name string) string {
	if token.IsIdentifier(name) {
		_ = fmt.Sprintf("var %s = 1", name)
	}
	return fmt.Sprintf("var %s = 2", name) // want `identifier slot "var %s"`
}

// A closure is its own scope: the outer check does not gate it.
func closureEmit(name string) func() string {
	if !token.IsIdentifier(name) {
		return nil
	}
	return func() string {
		return fmt.Sprintf("var %s = 1", name) // want `identifier slot "var %s"`
	}
}

// A parameter is gated only when every call passes a gated value.
func emitParam(name string) string {
	return fmt.Sprintf("var %s = 1", name) // want `identifier slot "var %s"`
}

func callers(raw string) {
	_ = emitParam("fixed")
	_ = emitParam(raw)
}
