package eifix

import "fmt"

// A custom-property spelling with no declaration after it is CLI prose.
func flagHelp(name string) string {
	return fmt.Sprintf("--%s: rename one", name)
}

type literalCfg struct{ Table string }

var fixedCfg = literalCfg{Table: "widgets"}

// A field only ever set from a literal carries no input.
func literalField() string {
	return fmt.Sprintf("CREATE TABLE %s (id INTEGER)", fixedCfg.Table)
}

// A composite of constants carries no input.
func constantParts() string {
	parts := []string{"a", "b"}
	return fmt.Sprintf("var %s = 1", parts[0])
}

// A Sprintf of numeric verbs only is no payload.
func numericName(n int) string {
	return fmt.Sprintf("var %s = 1", fmt.Sprintf("v%d", n))
}

// A sanitize-named call is a gate.
func sanitizeName(s string) string { return s }

func namedGate(raw string) string {
	return fmt.Sprintf("var %s = 1", sanitizeName(raw))
}

// A parameter every caller passes a gated value is gated.
func emitGatedParam(name string) string {
	return fmt.Sprintf("var %s = 1", name)
}

func gatedCallers() {
	_ = emitGatedParam("fixed")
	_ = emitGatedParam("other")
}
