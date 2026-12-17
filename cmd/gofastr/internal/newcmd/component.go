package newcmd

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/internal/astbase"
	"github.com/DonaldMurillo/gofastr/internal/componentstarter"
)

func runNewComponent(args []string, overwrite bool) {
	if overwrite {
		cli.UsageFail("new component never overwrites a file")
		return
	}
	if len(args) == 0 {
		cli.Println(strings.Join(componentstarter.Slugs(), "\n"))
		return
	}
	var dryRun bool
	if _, err := cli.ParseFlags(args[1:], nil, map[string]*bool{"--dry-run": &dryRun}); err != nil {
		cli.UsageFail("%v", err)
		return
	}
	slug := strings.ToLower(args[0])
	if err := scaffoldComponent(slug, dryRun); err != nil {
		cli.Fail("%v", err)
		cli.OsExit(1)
	}
}

func scaffoldComponent(slug string, dryRun bool) error {
	filename := componentstarter.Filename(slug)
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer root.Close()
	pkg, declared, imports := dirPackage(root, filename)
	content, ok := componentstarter.Source(slug, pkg)
	if !ok {
		cli.UsageFail("unknown component %q; run `gofastr new component` to list names", slug)
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), filename, content, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	for _, name := range astbase.PackageNames(file) {
		if declared[name] || imports[name] != "" {
			return fmt.Errorf("package %s already uses %s", pkg, name)
		}
	}
	for name := range importNames(file, filename, nil) {
		if declared[name] {
			return fmt.Errorf("package %s already declares %s, needed by %s", pkg, name, filename)
		}
	}
	if dryRun {
		cli.Print(content)
		return nil
	}
	files := codegen.NewFileSet()
	if err := files.Add(codegen.GeneratedFile{Path: filename, Content: content, Mode: 0o644}); err != nil {
		return err
	}
	if err := codegen.WriteFiles(files, codegen.WriteOptions{OutputRoot: ".", SkipManifest: true, Conflict: codegen.ConflictRefuse}); err != nil {
		return err
	}
	cli.Success("Created %s in package %s", filename, pkg)
	return nil
}
