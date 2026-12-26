package main

import (
	"fmt"
	"go/format"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func TestStarterClassesCodeMatchesGoFormat(t *testing.T) {
	for _, spec := range headless.Specs() {
		got := starterClassesCode(spec)
		want := referenceStarterClassesCode(spec)
		if got != want {
			t.Errorf("%s: starterClassesCode differs from go/format:\ngot:\n%s\nwant:\n%s", spec.Name, got, want)
		}
	}
}

func referenceStarterClassesCode(spec headless.Spec) string {
	prefix := "my-" + headlessSlug(spec.Name)
	var b strings.Builder
	b.WriteString("package p\nfunc f() {\nclasses := headless.Classes{\n")
	for _, part := range spec.Anatomy {
		key := fmt.Sprintf("%q", string(part))
		if sym, ok := sharedPartSymbols[part]; ok {
			key = sym
		}
		cls := prefix
		if part != headless.PartRoot {
			cls = prefix + "__" + string(part)
		}
		b.WriteString(key)
		b.WriteString(": ")
		fmt.Fprintf(&b, "%q,\n", cls)
	}
	b.WriteString("}\n")
	if !slices.Contains(headlessNoPropsStruct, spec.Name) {
		fmt.Fprintf(&b, "\n// Pass classes (or nil for unstyled HTML) to headless.%s:\n// headless.%s(headless.%sProps{...}, classes)\n", spec.Name, spec.Name, spec.Name)
	}
	b.WriteString("}\n")
	formatted, err := format.Source([]byte(b.String()))
	if err != nil {
		return strings.TrimSpace(b.String())
	}
	body := string(formatted)
	_, body, _ = strings.Cut(body, "func f() {\n")
	body = strings.TrimSuffix(strings.TrimSpace(body), "}")
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	for i, line := range lines {
		lines[i] = strings.TrimPrefix(line, "\t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
