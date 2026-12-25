package appgen

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/codegen"
)

// ReportGenerateFailure prints a generator failure using the requested
// output format without exiting, so watch mode can continue after a failure.
func ReportGenerateFailure(args []string, err error, hints ...string) {
	failGenerateArgs(args, err, hints...)
}

func showGenerateHelp(args []string, usage string) bool {
	if !cli.HasHelpFlagBeforeTerminator(args) {
		return false
	}
	cli.Println(usage)
	return true
}

func failGenerateArgs(args []string, err error, hints ...string) {
	failGenerate(slices.Contains(args, "--json"), err, hints...)
}

func failGenerate(jsonMode bool, err error, hints ...string) {
	if jsonMode {
		defer cli.BeginJSON()()
		printGeneratedErrorsJSON(err)
	}
	cli.Fail("%v", err)
	for _, hint := range hints {
		cli.Info("%s", hint)
	}
}

func exitFail(jsonMode bool, err error, hints ...string) {
	failGenerate(jsonMode, err, hints...)
	cli.OsExit(1)
}

func exitOnErr(jsonMode bool, err error, hints ...string) bool {
	if err == nil {
		return false
	}
	exitFail(jsonMode, err, hints...)
	return true
}

// resolveModuleImportBase returns dir's absolute path and Go import path
// relative to its enclosing go.mod (empty importBase when no go.mod encloses dir).
func resolveModuleImportBase(dir string) (abs, importBase string, err error) {
	abs, err = filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	modulePath, moduleRoot := project.FindEnclosingGoMod(abs)
	if modulePath == "" {
		return abs, "", nil
	}
	importBase = modulePath
	if rel, relErr := filepath.Rel(moduleRoot, abs); relErr == nil && rel != "." {
		importBase = modulePath + "/" + filepath.ToSlash(rel)
	}
	return abs, importBase, nil
}

// discoverGeneratorEntries finds gofastr.settings.yml rooted at dir and decodes
// every non-extension generator entry matching name.
func discoverGeneratorEntries[T any](dir, name string, decode func(int, codegen.GeneratorConfig) (T, error)) (codegen.Discovery, []T, bool, error) {
	discovery, err := codegen.DiscoverConfig(dir)
	if err != nil {
		return discovery, nil, false, err
	}
	if !discovery.Found || !sameDir(discovery.ProjectDir, dir) {
		return discovery, nil, false, nil
	}
	var entries []T
	for i, gen := range discovery.Config.Codegen.Generators {
		if gen.Name != name || gen.Extension != "" {
			continue
		}
		decoded, err := decode(i, gen)
		if err != nil {
			return discovery, nil, false, err
		}
		entries = append(entries, decoded)
	}
	return discovery, entries, true, nil
}

func printDryRunFiles(outDir string, files []GeneratedFile) {
	cli.Info("Would generate %d file(s) in %s:", len(files), outDir)
	for _, f := range files {
		cli.Printf("    %s\n", filepath.Join(outDir, f.Name))
	}
}

func warnEditedDerivedFiles(kind, outDir, source string, files []GeneratedFile) {
	for _, f := range files {
		if existing, rerr := readFileUnder(outDir, f.Name); rerr == nil {
			warnDerivedEdit(kind, filepath.Join(outDir, f.Name), string(existing), source)
		}
	}
}

func writeDerivedFileSet(kind, outDir, genPrefix, writePrefix string, files []GeneratedFile) error {
	fileSet, err := FileSetFromGeneratedFiles(files, kind)
	if err != nil {
		return fmt.Errorf("%s: %w", genPrefix, err)
	}
	writeOpts := codegen.WriteOptions{
		OutputRoot:   outDir,
		SkipManifest: true,
		Conflict:     codegen.ConflictOverwrite,
	}
	if err := codegen.WriteFiles(fileSet, writeOpts); err != nil {
		return fmt.Errorf("%s: %w", writePrefix, err)
	}
	return nil
}

func parseLongFlags(args []string, bools map[string]*bool, vals map[string]func(string)) (map[string]bool, error) {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if dst, ok := bools[arg]; ok {
			*dst = true
			continue
		}
		name, val, hasEq := strings.Cut(arg, "=")
		setter, ok := vals[name]
		if !ok {
			return seen, fmt.Errorf("unknown flag: %s", arg)
		}
		if !hasEq {
			if i+1 >= len(args) || cli.IsFlagToken(args[i+1]) {
				return seen, cli.NeedsValue(arg)
			}
			i++
			val = args[i]
		}
		setter(val)
		seen[strings.TrimPrefix(name, "--")] = true
	}
	return seen, nil
}

type importSpec struct {
	on    bool
	alias string
	path  string
}

func imp(path string) importSpec            { return importSpec{on: true, path: path} }
func impIf(on bool, path string) importSpec { return importSpec{on: on, path: path} }
func impAs(on bool, alias, path string) importSpec {
	return importSpec{on: on, alias: alias, path: path}
}

type importKey struct {
	alias string
	path  string
}

func filterImportGroup(group []importSpec, seen map[importKey]bool) []string {
	var lines []string
	for _, s := range group {
		if !s.on {
			continue
		}
		key := importKey{alias: s.alias, path: s.path}
		if seen[key] {
			continue
		}
		seen[key] = true
		if s.alias != "" {
			lines = append(lines, fmt.Sprintf("\t%s %q\n", s.alias, s.path))
		} else {
			lines = append(lines, fmt.Sprintf("\t%q\n", s.path))
		}
	}
	return lines
}

func writeImportGroups(sb *strings.Builder, groups ...[]importSpec) {
	seen := map[importKey]bool{}
	var blocks [][]string
	for _, group := range groups {
		if lines := filterImportGroup(group, seen); len(lines) > 0 {
			blocks = append(blocks, lines)
		}
	}
	if len(blocks) == 0 {
		return
	}
	sb.WriteString("import (\n")
	for i, lines := range blocks {
		if i > 0 {
			sb.WriteString("\n")
		}
		for _, line := range lines {
			sb.WriteString(line)
		}
	}
	sb.WriteString(")\n\n")
}

type generatedFileJSON struct {
	Path string `json:"path"`
	Size int    `json:"size"`
}

func generatedFilesJSON(files []GeneratedFile) []generatedFileJSON {
	output := make([]generatedFileJSON, 0, len(files))
	for _, file := range files {
		output = append(output, generatedFileJSON{Path: file.Name, Size: len(file.Content)})
	}
	return output
}

func printGeneratedFilesJSON(files []GeneratedFile) {
	emitGeneratedJSON(struct {
		Files []generatedFileJSON `json:"files"`
	}{Files: generatedFilesJSON(files)})
}

func printAdditiveFilesJSON(written []GeneratedFile, skipped, updated []string) {
	printAdditiveFilesWithRegistrationJSON(written, skipped, updated, "")
}

func printAdditiveFilesWithRegistrationJSON(written []GeneratedFile, skipped, updated []string, manual string) {
	emitGeneratedJSON(struct {
		Files              []generatedFileJSON `json:"files"`
		ManualRegistration string              `json:"manual_registration,omitempty"`
		SkippedExisting    []string            `json:"skipped_existing"`
		Updated            []string            `json:"updated"`
	}{
		Files:              generatedFilesJSON(written),
		ManualRegistration: manual,
		SkippedExisting:    append([]string{}, skipped...),
		Updated:            append([]string{}, updated...),
	})
}

func printCodegenFilesJSON(files []codegen.GeneratedFile) {
	output := make([]generatedFileJSON, 0, len(files))
	for _, file := range files {
		output = append(output, generatedFileJSON{Path: file.Path, Size: len(file.Content)})
	}
	emitGeneratedJSON(struct {
		Files []generatedFileJSON `json:"files"`
	}{Files: output})
}

func printGeneratedErrorsJSON(errs ...error) {
	type generatedError struct {
		Message string `json:"message"`
	}
	output := make([]generatedError, 0, len(errs))
	for _, err := range errs {
		output = append(output, generatedError{Message: err.Error()})
	}
	emitGeneratedJSON(struct {
		Files  []generatedFileJSON `json:"files"`
		Errors []generatedError    `json:"errors"`
	}{Files: []generatedFileJSON{}, Errors: output})
}

func emitGeneratedJSON(document any) {
	defer cli.BeginJSON()()
	if err := cli.EmitJSON(document); err != nil {
		cli.Fail("write JSON: %v", err)
		cli.OsExit(1)
	}
}
