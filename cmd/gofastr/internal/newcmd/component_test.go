package newcmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/componentstarter"
)

func runComponent(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	output := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunNew(append([]string{"component"}, args...)) })
	})
	return code, output
}

func TestNewComponent(t *testing.T) {
	t.Chdir(clitest.WriteModule(t, map[string]string{"views.go": "package views\n"}))
	if code, list := runComponent(t); code != -1 || !strings.Contains(list, "datatable") {
		t.Fatalf("list: exit %d: %s", code, list)
	}
	code, preview := runComponent(t, "datatable", "--dry-run")
	if code != -1 || !strings.HasPrefix(preview, "package views\n") || !strings.Contains(preview, "ui.DataTable(") || strings.Count(preview, "ui.TextColumn(") != 2 {
		t.Fatalf("preview: exit %d: %s", code, preview)
	}
	const target = "datatable_component.go"
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("preview wrote %s: %v", target, err)
	}
	if code, output := runComponent(t, "DataTable"); code != -1 {
		t.Fatalf("write: exit %d: %s", code, output)
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != preview {
		t.Fatalf("generated file differs from preview: %v\n%s", err, content)
	}
	clitest.WriteTestFile(t, target, "package views\n")
	for _, args := range [][]string{{"datatable"}, {"datatable", "--overwrite"}, {"../datatable"}, {"unknown"}, {"datatable", "button"}} {
		if code, output := runComponent(t, args...); code < 1 {
			t.Errorf("accepted %q: %s", args, output)
		}
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != "package views\n" {
		t.Fatalf("lost local edits: %v\n%s", err, content)
	}
}

func TestNewComponentRefusesDeclaredName(t *testing.T) {
	t.Chdir(clitest.WriteModule(t, map[string]string{"views.go": "package views\nfunc DataTable() {}\n"}))
	if code, output := runComponent(t, "datatable"); code != 1 || !strings.Contains(output, "DataTable") {
		t.Fatalf("name conflict: exit %d: %s", code, output)
	}
}

func TestNewComponentStartersBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a module of generated components")
	}
	root := t.TempDir()
	clitest.WriteTestModule(t, root)
	if err := clitest.CopyGoSum(clitest.RepoRootDir(t), root); err != nil {
		t.Fatal(err)
	}
	code, list := runComponent(t)
	if code != -1 || list == "" {
		t.Fatalf("list: exit %d: %s", code, list)
	}
	for slug := range strings.FieldsSeq(list) {
		t.Run(slug, func(t *testing.T) {
			dir := filepath.Join(root, slug)
			clitest.WriteFileAll(t, filepath.Join(dir, "views.go"), "package views\n")
			t.Chdir(dir)
			if code, output := runComponent(t, slug); code != -1 {
				t.Fatalf("exit %d: %s", code, output)
			}
			source, ok := componentstarter.Source(slug, "views")
			if content, err := os.ReadFile(componentstarter.Filename(slug)); err != nil || !ok || string(content) != source {
				t.Fatalf("generated file differs from starter: %v", err)
			}
		})
	}
	clitest.BuildGenerated(t, root)
	t.Chdir(root)
	checkRenderedStarters(t)
}

func checkRenderedStarters(t *testing.T) {
	t.Helper()
	for _, slug := range []string{"datatable", "button", "combobox", "selection", "globalsearch"} {
		if code, output := runComponent(t, slug); code != -1 {
			t.Fatalf("%s: exit %d: %s", slug, code, output)
		}
	}
	clitest.WriteTestFile(t, "screen_test.go", `package main

import (
	"context"
	"strings"
	"testing"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func TestScreen(t *testing.T) {
	ctx := context.Background()
	invoices := string(DataTable([]InvoiceRow{{Customer: "North & Pier", Amount: "$85.00"}}))
	selection := string(Selection(ctx, "/archive", "Archive", []ui.SelectOption{{Value: "1048", Text: "North Pier"}}))
	rows := string(GlobalSearchRows([]ui.ComboboxOption{{Label: "Invoices", Href: "/invoices"}}))
	for want, markup := range map[string]string{
		"North &amp; Pier":           invoices,
		"$85.00":                     invoices,
		"scope=\"row\"":              invoices,
		"Save":                       string(Button("Save")),
		"Juniper":                    string(Combobox("customer", "Customer", []headless.ComboboxOption{{Label: "Juniper"}})),
		"Marble":                     string(Combobox("vendor", "Vendor", []ui.ComboboxOption{{Label: "Marble"}})),
		"form=\"bulk-selection-form\"":       selection,
		"id=\"global-search-listbox-opt-0\"": rows,
		"id=\"global-search\"":               string(GlobalSearch(ctx, "/api/search", "/search")),
	} {
		if !strings.Contains(markup, want) {
			t.Errorf("missing %q in %s", want, markup)
		}
	}
}
`)
	if output, err := exec.Command("go", "test", "-mod=mod", ".").CombinedOutput(); err != nil {
		t.Fatalf("render generated starters: %v\n%s", err, output)
	}
}
