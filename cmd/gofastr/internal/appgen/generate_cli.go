package appgen

import (
	_ "embed"
	"fmt"
	"go/token"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core/mountpath"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

var cliVerbs = []string{
	"list", "get", "create", "update", "patch", "delete",
	"batch-create", "batch-update", "batch-delete", "watch",
}

var cliReservedFlags = map[string]bool{
	"url": true, "token": true, "o": true, "json": true, "param": true,
	"sort": true, "page": true, "limit": true, "cursor": true,
	"include": true, "fields": true, "q": true, "trashed": true,
	"help": true, "h": true, "with-token": true,
}

var cliEndpointReservedFlags = map[string]bool{"url": true, "json": true, "o": true, "help": true, "h": true}

type CliOptions struct {
	OutDir        string
	Binary        string
	ApiPrefix     string
	only          []string
	exclude       []string
	verbs         string
	force         bool
	dryRun        bool
	json          bool
	FromOpenAPI   string
	apiPrefixSet  bool
	fromSettings  bool
	flagSet       map[string]bool
	settingsEntry bool
	entryIndex    int
}

func (o CliOptions) selectionSource(flag string) string {
	if o.fromSettings || (o.settingsEntry && !o.flagSet[flag]) {
		return fmt.Sprintf("codegen.generators[%d] (cli): config.%s", o.entryIndex, flag)
	}
	return "--" + flag
}

type cliField struct {
	Snake    string
	Wire     string
	Flag     string
	Type     string
	GoType   string
	ReadOnly bool
	NoQuery  bool
	// FilterOps are the suffixed operator flags the list verb offers.
	FilterOps []cliFilterOp
	// NoEq marks a type that refuses equality, so the list verb offers no bare flag.
	NoEq   bool
	Values []string
}

type cliFilterOp struct {
	Flag  string
	Param string
	Help  string
	Op    filter.FilterOp
}

var cliOpHelp = map[filter.FilterOp]string{
	filter.OpNe:   "not equal",
	filter.OpGt:   "greater than",
	filter.OpGte:  "greater than or equal",
	filter.OpLt:   "less than",
	filter.OpLte:  "less than or equal",
	filter.OpLike: "contains",
	filter.OpIn:   "in (comma list)",
}

func cliFilterOps(t schema.FieldType) []cliFilterOp {
	var ops []cliFilterOp
	for _, s := range filter.FilterSuffixes {
		if !filter.OpSuitsType(s.Op, t) {
			continue
		}
		ops = append(ops, cliFilterOp{
			Flag:  "-" + strings.TrimPrefix(s.Suffix, "_"),
			Param: s.Suffix,
			Help:  cliOpHelp[s.Op],
			Op:    s.Op,
		})
	}
	return ops
}

type cliTransition struct {
	Key     string
	Summary string
}

type cliEntity struct {
	Struct      string
	Command     string
	Table       string
	Keys        []string
	Verbs       []string
	Fields      []cliField
	Uploads     []cliField
	Transitions []cliTransition
	Endpoints   []cliEndpoint
	Search      bool
	SoftDelete  bool
	// StateField names the enforced state column, which has a create flag only.
	StateField string
	filterKeys filter.KeySpeller
}

type cliEndpoint struct {
	Command string
	Func    string
	Method  string
	Segs    []string
	Query   bool
	Fields  []cliEndpointField
	Summary string
}

type cliEndpointField struct {
	Flag     string
	Wire     string
	Kind     string
	Usage    string
	Required bool
}

type cliSpec struct {
	Binary       string
	EnvPrefix    string
	APIPrefix    string
	ClientImport string
	Entities     []cliEntity

	// Ops, SelfClient, DefaultURL, TokenHeader and TokenPrefix are the --from-openapi mode.
	Ops         []cliOp
	SelfClient  bool
	DefaultURL  string
	TokenHeader string
	TokenPrefix string
}

// RunGenerateCLI implements `gofastr generate cli`.
func RunGenerateCLI(args []string) {
	const usage = "Usage: gofastr generate cli [--from-openapi=<spec.json|url>] [--out=cmd/<binary>] [--binary=<name>] [--api-prefix=api] [--only=a,b] [--exclude=c] [--verbs=list,get | --verbs='posts=list,get;users=*'] [--force] [--dry-run] [--json]"
	if showGenerateHelp(args, usage) {
		return
	}
	opts, err := parseCLIOptions(args)
	if err != nil {
		failGenerateArgs(args, err, usage, "--force only matters once, to replace an edited CLI written before the CLI became derived.")
		cli.OsExit(2)
		return
	}
	used, err := ApplyCLIConfigDefaults(&opts)
	if exitOnErr(opts.json, err) {
		return
	}
	opts.settingsEntry = used
	generateCLI(opts)
}

func generateCLI(opts CliOptions) {
	if opts.FromOpenAPI != "" {
		runGenerateCLIFromOpenAPI(opts)
		return
	}

	decls, err := ReadAppDecls(".")
	if err != nil {
		exitFail(opts.json, fmt.Errorf("read entities: %v", err))
		return
	}
	if len(decls) == 0 {
		failGenerate(opts.json, fmt.Errorf("no entities package found in the current directory"))
		cli.Fprintln(os.Stderr, "Run from your app root (the directory holding entities/), or generate the app first: gofastr generate app <spec.yml>.")
		cli.OsExit(1)
		return
	}

	abs, importBase, err := resolveModuleImportBase(".")
	if exitOnErr(opts.json, err) {
		return
	}
	if importBase == "" {
		exitFail(opts.json, fmt.Errorf("no enclosing go.mod: the generated CLI imports your entities/client package by module path"))
		return
	}
	if opts.Binary == "" {
		opts.Binary = strings.ToLower(filepath.Base(abs))
	}
	if opts.OutDir == "" {
		opts.OutDir = filepath.ToSlash(filepath.Join("cmd", opts.Binary))
	}

	spec, err := buildCLISpec(decls, opts, importBase+"/entities/client")
	if exitOnErr(opts.json, err) {
		return
	}
	emitCLIFiles(opts, spec)
}

type cliEmitPlan struct {
	files        []GeneratedFile
	removals     []cliRemoval
	backupCustom bool
	editedLegacy []string
	skip         bool
}

func failCLI(jsonMode bool, err error) {
	if jsonMode {
		printGeneratedErrorsJSON(err)
	} else {
		failGenerate(jsonMode, err)
	}
	cli.OsExit(1)
}

func planCLIEmit(opts CliOptions, spec cliSpec) (cliEmitPlan, error) {
	files, err := stampCLIFiles(RenderCLIFiles(spec))
	if err == nil {
		err = refuseDuplicateDecls(files)
	}
	if err != nil {
		return cliEmitPlan{}, err
	}
	if err := validateOutputDir(opts.OutDir); err != nil {
		return cliEmitPlan{}, err
	}
	backupCustom, err := checkCLICustomConflict(opts, spec)
	if err != nil {
		return cliEmitPlan{}, err
	}
	kept := files[:0]
	for _, f := range files {
		if f.Name == cliCustomFile && !backupCustom && fileExistsUnder(opts.OutDir, f.Name) {
			continue
		}
		kept = append(kept, f)
	}
	files = kept
	removals, err := planCLIRemovals(opts.OutDir, files)
	if err != nil {
		return cliEmitPlan{}, err
	}
	if opts.fromSettings {
		files = dropUnchangedFiles(opts.OutDir, files)
		if len(files) == 0 && len(removals) == 0 {
			return cliEmitPlan{skip: true}, nil
		}
	}
	editedLegacy, err := checkEditedLegacyCLI(opts, removals)
	if err != nil {
		return cliEmitPlan{}, err
	}
	return cliEmitPlan{files: files, removals: removals, backupCustom: backupCustom, editedLegacy: editedLegacy}, nil
}

func checkCLICustomConflict(opts CliOptions, spec cliSpec) (bool, error) {
	stale := staleCustomClient(opts.OutDir, opts.OutDir, spec)
	if stale == "" {
		return false, nil
	}
	customPath := filepath.Join(opts.OutDir, cliCustomFile)
	if !opts.force {
		return false, fmt.Errorf("%s imports %s, the client of the other `gofastr generate cli` mode, so it does not build beside the CLI this run generates from %s. Re-run with --force: it moves the file to %s and writes a fresh custom.go. Then copy your customCommands entries and configureClient body from the backup and delete it", customPath, stale, cliSourceName(spec), cliCustomBackup)
	}
	if fileExistsUnder(opts.OutDir, cliCustomBackup) {
		return false, fmt.Errorf("%s was written for the other `gofastr generate cli` mode, and --force would move it to %s, which already exists. Move or delete %s, then re-run", customPath, filepath.Join(opts.OutDir, cliCustomBackup), cliCustomBackup)
	}
	return true, nil
}

func checkEditedLegacyCLI(opts CliOptions, removals []cliRemoval) ([]string, error) {
	var edited []string
	for _, r := range removals {
		if r.legacy && r.edited {
			edited = append(edited, filepath.Join(opts.OutDir, r.name))
		}
	}
	if len(edited) > 0 && !opts.force {
		return nil, fmt.Errorf("%s: written by an earlier `gofastr generate cli`, and edited since or too old to carry the marker that would show it was not. The CLI is derived now: *.gen.go files replace these and every run rebuilds them. Move the edits into custom.go (customCommands can replace any command, login and logout included), then re-run with --force to remove the old files", strings.Join(edited, ", "))
	}
	return edited, nil
}

func printCLIDryRun(opts CliOptions, plan cliEmitPlan) {
	if opts.json {
		printGeneratedFilesJSON(plan.files)
		return
	}
	if plan.backupCustom {
		cli.Info("Would move %s to %s", filepath.Join(opts.OutDir, cliCustomFile), cliCustomBackup)
	}
	printDryRunFiles(opts.OutDir, plan.files)
	if len(plan.removals) > 0 {
		cli.Info("Would remove %d file(s) the CLI no longer produces:", len(plan.removals))
		for _, r := range plan.removals {
			cli.Printf("    %s\n", filepath.Join(opts.OutDir, r.name))
		}
	}
}

func warnCLIChanges(opts CliOptions, spec cliSpec, plan cliEmitPlan) {
	warnForceOverwrite(plan.editedLegacy)
	warnEditedDerivedFiles("cli", opts.OutDir, cliSourceName(spec), plan.files)
	for _, r := range plan.removals {
		if !r.legacy && r.edited {
			cli.Warn("%s was edited since `gofastr generate cli` wrote it; the CLI no longer produces it, so this run removes it and the edit is lost", filepath.Join(opts.OutDir, r.name))
		}
	}
}

func emitCLIFiles(opts CliOptions, spec cliSpec) {
	plan, err := planCLIEmit(opts, spec)
	if err != nil {
		failCLI(opts.json, err)
		return
	}
	if plan.skip {
		return
	}
	if opts.dryRun {
		printCLIDryRun(opts, plan)
		return
	}
	if !opts.json {
		warnCLIChanges(opts, spec, plan)
	}
	if plan.backupCustom {
		if err := backupCLICustom(opts.OutDir); err != nil {
			failCLI(opts.json, err)
			return
		}
		if !opts.json {
			cli.Warn("%s was written for the other `gofastr generate cli` mode; moved it to %s and wrote a fresh one. Copy your commands across, then delete the backup", filepath.Join(opts.OutDir, cliCustomFile), cliCustomBackup)
		}
	}
	if err := writeDerivedFileSet("cli", opts.OutDir, "CLI code generation failed", "failed to write generated files", plan.files); err != nil {
		failCLI(opts.json, err)
		return
	}
	if err := removeCLIFiles(opts.OutDir, plan.removals); err != nil {
		failCLI(opts.json, err)
		return
	}
	if opts.json {
		printGeneratedFilesJSON(plan.files)
		return
	}
	reportCLISuccess(opts, spec, plan)
}

func reportCLISuccess(opts CliOptions, spec cliSpec, plan cliEmitPlan) {
	if opts.fromSettings {
		cli.Success("Rebuilt %d file(s) in %s", len(plan.files), opts.OutDir)
	} else {
		cli.Success("Generated %d file(s) in %s", len(plan.files), opts.OutDir)
	}
	if len(plan.removals) > 0 {
		cli.Info("Removed %d file(s) the CLI no longer produces", len(plan.removals))
	}
	if opts.fromSettings {
		return
	}
	fmt.Println()
	fmt.Println("  Next steps:")
	cli.Printf("    go build -o %s ./%s   : build the CLI\n", spec.Binary, opts.OutDir)
	cli.Printf("    ./%s login --url https://your-app.example.com --with-token   : store a scoped API token\n", spec.Binary)
	fmt.Println("    custom.go is yours: add or override commands there. The *.gen.go files are rebuilt on every run")
	if opts.settingsEntry {
		fmt.Println("    gofastr build rebuilds it from the cli entry in gofastr.settings.yml")
		return
	}
	entry, err := cliEntryYAML(opts, spec.Binary)
	if err != nil {
		cli.Printf("    no gofastr.settings.yml entry reproduces this run: %v\n", err)
		return
	}
	fmt.Println("    add this entry to codegen.generators in gofastr.settings.yml and gofastr build keeps the CLI current (gofastr docs app-cli):")
	fmt.Println()
	for _, line := range strings.Split(strings.TrimRight(entry, "\n"), "\n") {
		cli.Println("      " + line)
	}
}

func splitCommaList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseCLIOptions(args []string) (CliOptions, error) {
	opts := CliOptions{ApiPrefix: "api"}
	seen, err := parseLongFlags(args,
		map[string]*bool{
			"--force":   &opts.force,
			"--dry-run": &opts.dryRun,
			"--json":    &opts.json,
		},
		map[string]func(string){
			"--out":          func(v string) { opts.OutDir = v },
			"--binary":       func(v string) { opts.Binary = v },
			"--api-prefix":   func(v string) { opts.ApiPrefix = v; opts.apiPrefixSet = true },
			"--only":         func(v string) { opts.only = splitCommaList(v) },
			"--exclude":      func(v string) { opts.exclude = splitCommaList(v) },
			"--verbs":        func(v string) { opts.verbs = v },
			"--from-openapi": func(v string) { opts.FromOpenAPI = v },
		},
	)
	opts.flagSet = seen
	if err != nil {
		return opts, err
	}
	return opts, checkCLIOptions(opts)
}

func checkCLIOptions(opts CliOptions) error {
	if opts.FromOpenAPI != "" {
		if len(opts.only) > 0 || len(opts.exclude) > 0 || opts.verbs != "" {
			return fmt.Errorf("--from-openapi is spec-driven: --only/--exclude/--verbs apply to entity generation only")
		}
	}
	return nil
}

// apiMountPrefix spells an API prefix the way framework.App mounts the entity API under it.
func apiMountPrefix(p string) string {
	return mountpath.NormalizePrefix(strings.TrimSpace(p))
}

func isControlByte(r rune) bool { return r < 0x20 || r == 0x7f }

func validateCLIVerbs(verbs []string) error {
	for _, v := range verbs {
		if !slices.Contains(cliVerbs, v) {
			return fmt.Errorf("--verbs: unknown verb %q (valid: %s)", v, strings.Join(cliVerbs, ", "))
		}
	}
	return nil
}

func parseVerbSelection(s string) ([]string, map[string][]string, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil, nil
	}
	if !strings.Contains(s, "=") {
		verbs := splitCommaList(s)
		return verbs, nil, validateCLIVerbs(verbs)
	}
	per := map[string][]string{}
	for _, pair := range strings.Split(s, ";") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		name, list, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, nil, fmt.Errorf("--verbs: malformed pair %q (want entity=verb,verb or entity=*)", pair)
		}
		key := strings.ToLower(strings.TrimSpace(name))
		if strings.TrimSpace(list) == "*" {
			per[key] = append([]string(nil), cliVerbs...)
			continue
		}
		verbs := splitCommaList(list)
		if err := validateCLIVerbs(verbs); err != nil {
			return nil, nil, err
		}
		per[key] = verbs
	}
	return nil, per, nil
}

func cliEntityMatches(decl framework.EntityDeclaration, name string) bool {
	n := asciicase.Lower(strings.TrimSpace(name))
	table := declTable(decl)
	return n == asciicase.Lower(decl.Name) ||
		n == asciicase.Lower(table) ||
		n == asciicase.Lower(strings.ReplaceAll(table, "_", "-"))
}

func cliAnyEntityMatches(decls []framework.EntityDeclaration, name string) bool {
	for _, d := range decls {
		if cliEntityMatches(d, name) {
			return true
		}
	}
	return false
}

func selectDeclarations(decls []framework.EntityDeclaration, only, exclude []string, source func(string) string) ([]framework.EntityDeclaration, error) {
	for _, sel := range []struct {
		flag  string
		names []string
	}{{"only", only}, {"exclude", exclude}} {
		for _, name := range sel.names {
			if !cliAnyEntityMatches(decls, name) {
				return nil, fmt.Errorf("%s: no entity named %q", source(sel.flag), name)
			}
		}
	}
	matchesAny := func(decl framework.EntityDeclaration, names []string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return cliEntityMatches(decl, name) })
	}
	var selected []framework.EntityDeclaration
	for _, decl := range decls {
		if (len(only) == 0 || matchesAny(decl, only)) && !matchesAny(decl, exclude) {
			selected = append(selected, decl)
		}
	}
	return selected, nil
}

func buildCLISpec(decls []framework.EntityDeclaration, opts CliOptions, clientImport string) (cliSpec, error) {
	globalVerbs, perEntityVerbs, err := parseVerbSelection(opts.verbs)
	if err != nil {
		return cliSpec{}, err
	}
	selected, err := selectDeclarations(decls, opts.only, opts.exclude, opts.selectionSource)
	if err != nil {
		return cliSpec{}, err
	}
	for _, name := range slices.Sorted(maps.Keys(perEntityVerbs)) {
		if !cliAnyEntityMatches(decls, name) {
			return cliSpec{}, fmt.Errorf("%s: no entity named %q", opts.selectionSource("verbs"), name)
		}
	}
	binary, err := validateCLIBinaryAndPrefix(opts)
	if err != nil {
		return cliSpec{}, err
	}
	spec := cliSpec{
		Binary: binary, EnvPrefix: CLIEnvPrefix(binary),
		APIPrefix: apiMountPrefix(opts.ApiPrefix), ClientImport: clientImport,
	}
	if spec.Entities, err = buildCLIEntities(selected, globalVerbs, perEntityVerbs); err != nil {
		return cliSpec{}, err
	}
	if err := checkEndpointReturns(selected); err != nil {
		return cliSpec{}, err
	}
	return spec, nil
}

func validateCLIBinaryAndPrefix(opts CliOptions) (string, error) {
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		return "", fmt.Errorf("--binary must not be empty")
	}
	if strings.ContainsFunc(binary, isControlByte) {
		return "", fmt.Errorf("--binary %q contains a control character: it becomes a file name and a Go identifier's value", binary)
	}
	if strings.ContainsFunc(opts.ApiPrefix, isControlByte) {
		return "", fmt.Errorf("--api-prefix must not contain control characters: %q", opts.ApiPrefix)
	}
	return binary, nil
}

func buildCLIEntities(selected []framework.EntityDeclaration, globalVerbs []string, perEntityVerbs map[string][]string) ([]cliEntity, error) {
	structOwners := map[string]string{}
	entities := make([]cliEntity, 0, len(selected))
	for _, decl := range selected {
		ent, err := buildCLIEntity(decl, entityCLIVerbs(decl, globalVerbs, perEntityVerbs))
		if err != nil {
			return nil, err
		}
		if prev, dup := structOwners[ent.Struct]; dup {
			return nil, fmt.Errorf("entities %q and %q both derive the Go struct name %s: their generated command funcs collide and the CLI cannot compile. Rename one entity", prev, decl.Name, ent.Struct)
		}
		structOwners[ent.Struct] = decl.Name
		entities = append(entities, ent)
	}
	if len(entities) == 0 {
		return nil, fmt.Errorf("selection matches no entities: nothing to generate")
	}
	return entities, nil
}

func entityCLIVerbs(decl framework.EntityDeclaration, globalVerbs []string, perEntityVerbs map[string][]string) []string {
	for name, v := range perEntityVerbs {
		if cliEntityMatches(decl, name) {
			return v
		}
	}
	if globalVerbs != nil {
		return globalVerbs
	}
	return append([]string(nil), cliVerbs...)
}

var cliReservedCommands = map[string]bool{
	"main": true, "config": true, "auth": true, "output": true, "custom": true,
	"verbs": true,
	"login": true, "logout": true, "version": true, "help": true,
}

func buildEntityModel(decl framework.EntityDeclaration, verbs []string) cliEntity {
	table := declTable(decl)
	ent := cliEntity{
		Struct: appspec.ToCamelCase(decl.Name), Command: strings.ReplaceAll(strings.ToLower(table), "_", "-"),
		Table: table, Keys: keyColumnNames(decl), Verbs: verbs,
		Search: len(decl.SearchFields) > 0, SoftDelete: appspec.EntityDeclarationScope(decl).SoftDelete,
	}
	if decl.States != nil && !decl.States.Advisory {
		ent.StateField = decl.States.Field
	}
	ent.filterKeys = entityFilterSpeller(decl)
	populateEntityFields(&ent, decl)
	for _, t := range crud.RoutableTransitions(decl.States) {
		summary := "move " + decl.States.Field + " from " + strings.Join(t.From, " or ") + " to " + t.To
		if t.Stamp != "" {
			summary += ", stamps " + t.Stamp
		}
		ent.Transitions = append(ent.Transitions, cliTransition{Key: t.Key, Summary: textsafe.StripUnsafe(summary)})
	}
	for _, ep := range sdkEndpoints(decl) {
		ent.Endpoints = append(ent.Endpoints, buildCLIEndpoint(ep, table))
	}
	return ent
}

func entityFilterSpeller(decl framework.EntityDeclaration) filter.KeySpeller {
	names := []string{"id", "created_at", "updated_at"}
	for _, fd := range decl.Fields {
		if !fd.Hidden {
			names = append(names, fd.Name)
		}
	}
	return filter.NewKeySpeller(names...)
}

func populateEntityFields(ent *cliEntity, decl framework.EntityDeclaration) {
	stamps, _ := statesWriteDrops(decl.States)
	uploads := uploadFields(decl)
	keyIsID := appspec.DeclKeyIsID(decl)
	for _, fd := range decl.Fields {
		if (keyIsID && fd.Name == "id") || fd.Hidden {
			continue
		}
		typ := strings.ToLower(fd.Type)
		if typ == "image" || typ == "file" {
			if slices.ContainsFunc(uploads, func(u framework.FieldDeclaration) bool { return u.Name == fd.Name }) {
				ent.Uploads = append(ent.Uploads, cliField{Snake: fd.Name, Wire: appspec.WireKey(fd.Name), Flag: strings.ReplaceAll(fd.Name, "_", "-"), Type: typ})
			}
			continue
		}
		ent.Fields = append(ent.Fields, buildCLIField(fd, typ, stamps[fd.Name]))
	}
}

func buildCLIField(fd framework.FieldDeclaration, typ string, stamped bool) cliField {
	f := cliField{
		Snake: fd.Name, Wire: appspec.WireKey(fd.Name), Flag: strings.ReplaceAll(fd.Name, "_", "-"),
		Type: typ, GoType: goTypeForField(fd.Type), ReadOnly: fd.ReadOnly || stamped,
		NoQuery: fd.NoQuery, Values: fd.Values,
	}
	if !f.NoQuery {
		sf, err := fd.Field()
		if err != nil {
			sf = schema.Field{Type: schema.String}
		}
		f.FilterOps = cliFilterOps(sf.Type)
		f.NoEq = !filter.OpSuitsType(filter.OpEq, sf.Type)
	}
	return f
}

func buildCLIEndpoint(ep framework.Endpoint, table string) cliEndpoint {
	_, rest, inQuery := endpointInput(ep)
	summary := ep.Description
	if summary == "" {
		summary = ep.Method + " /" + table + "/" + ep.Path
	}
	ce := cliEndpoint{
		Command: strings.ReplaceAll(ep.Name, "_", "-"),
		Func:    appspec.ToCamelCase(ep.Name),
		Method:  ep.Method,
		Segs:    strings.Split(ep.Path, "/"),
		Query:   inQuery,
		Summary: textsafe.StripUnsafe(summary),
	}
	for _, f := range rest {
		usage := f.Name + " (" + strings.ToLower(strings.TrimPrefix(schemaTypeNames[f.Type], "schema.")) + ")"
		if f.Required {
			usage += ", required"
		}
		ce.Fields = append(ce.Fields, cliEndpointField{
			Flag:     strings.ReplaceAll(f.Name, "_", "-"),
			Wire:     f.Name,
			Kind:     cliEndpointKind(f.Type),
			Usage:    usage,
			Required: f.Required,
		})
	}
	return ce
}

func cliEndpointKind(t schema.FieldType) string {
	switch t {
	case schema.Int:
		return "fieldInt"
	case schema.Float:
		return "fieldFloat"
	case schema.Bool:
		return "fieldBool"
	case schema.JSON:
		return "fieldJSON"
	default:
		return "fieldString"
	}
}

func buildCLIEntity(decl framework.EntityDeclaration, verbs []string) (cliEntity, error) {
	ent := buildEntityModel(decl, verbs)
	if !project.IsGoIdentifier(ent.Struct) {
		return cliEntity{}, fmt.Errorf("entity %q does not produce a valid Go identifier (%q); it is emitted as generated function names. Rename it to letters, digits and underscores starting with a letter", decl.Name, ent.Struct)
	}
	if strings.ContainsFunc(ent.Table, func(r rune) bool { return r == '"' || r == '\\' || r < 0x20 || r == 0x7f }) {
		return cliEntity{}, fmt.Errorf("entity %q table %q contains a character that cannot survive the Go string literals it is emitted into. Rename the table", decl.Name, ent.Table)
	}
	if cliReservedCommands[ent.Command] {
		return cliEntity{}, fmt.Errorf("entity %q: its command form %q collides with a CLI built-in. Exclude it with --exclude=%s, or rename the table", decl.Name, ent.Command, decl.Name)
	}
	if err := validateCLIFieldFlags(decl.Name, ent); err != nil {
		return cliEntity{}, err
	}
	if err := validateDeclarationStates(decl); err != nil {
		return cliEntity{}, fmt.Errorf("entity %q: %w", decl.Name, err)
	}
	return ent, validateCLIEndpointFlags(decl.Name, ent.Endpoints)
}

func validateCLIFieldFlags(entityName string, ent cliEntity) error {
	seen := map[string]string{}
	for _, f := range ent.Fields {
		if !token.IsIdentifier(appspec.ToCamelCase(f.Flag)) {
			return fmt.Errorf("entity %q: field %s does not derive a valid Go identifier (it is emitted as generated variable names); rename it to letters, digits and underscores starting with a letter", entityName, f.Snake)
		}
		flags := []string{f.Flag}
		for _, op := range f.FilterOps {
			flags = append(flags, f.Flag+op.Flag)
		}
		if err := claimCLIFlags(entityName, f.Snake, flags, seen); err != nil {
			return err
		}
	}
	for _, f := range ent.Uploads {
		if !token.IsIdentifier(appspec.ToCamelCase(f.Flag)) {
			return fmt.Errorf("entity %q: field %s does not derive a usable CLI flag; rename it to letters, digits and underscores starting with a letter", entityName, f.Snake)
		}
		if err := claimCLIFlags(entityName, f.Snake, []string{f.Flag}, seen); err != nil {
			return err
		}
	}
	return nil
}

func claimCLIFlags(entityName, snake string, flags []string, seen map[string]string) error {
	for _, name := range flags {
		if cliReservedFlags[name] {
			return fmt.Errorf("entity %q: field %q derives CLI flag --%s, which is reserved. Rename the field, or exclude the entity with --exclude=%s", entityName, snake, name, entityName)
		}
		if prev, dup := seen[name]; dup {
			return fmt.Errorf("entity %q: fields %q and %q both derive CLI flag --%s: rename one", entityName, prev, snake, name)
		}
		seen[name] = snake
	}
	return nil
}

func validateCLIEndpointFlags(entityName string, eps []cliEndpoint) error {
	for _, ep := range eps {
		for _, f := range ep.Fields {
			if cliEndpointReservedFlags[f.Flag] {
				return fmt.Errorf("entity %q: endpoint %s: input %q derives CLI flag --%s, which is reserved; rename the input", entityName, ep.Command, f.Wire, f.Flag)
			}
		}
	}
	return nil
}

func validateDeclarationStates(decl framework.EntityDeclaration) error {
	if decl.States == nil {
		return nil
	}
	cfg, err := decl.Config()
	if err != nil {
		return err
	}
	return entity.ValidateStates(decl.Name, cfg)
}

// CLIEnvPrefix turns a binary name into the UPPER_SNAKE env-var prefix:
// "my-app" → "MY_APP".
func CLIEnvPrefix(binary string) string {
	var sb strings.Builder
	for _, r := range strings.ToUpper(binary) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		} else {
			sb.WriteRune('_')
		}
	}
	out := strings.Trim(sb.String(), "_")
	if out == "" {
		return "APP"
	}
	return out
}

// RenderCLIFiles renders the CLI tree; every file but custom.go is derived and named *.gen.go.
func RenderCLIFiles(spec cliSpec) []GeneratedFile {
	files := []GeneratedFile{
		{Name: "main.gen.go", Content: renderCLIMain(spec)},
		{Name: "config.gen.go", Content: renderCLIConfig(spec)},
		{Name: "auth.gen.go", Content: renderCLIAuth(spec)},
		{Name: "output.gen.go", Content: renderCLIOutput(spec)},
		{Name: cliCustomFile, Content: renderCLICustom(spec)},
	}
	if cliAnyVerb(spec, "list") || cliAnyVerb(spec, "get") || cliAnyVerb(spec, "delete") ||
		cliAnyVerb(spec, "create") || cliAnyVerb(spec, "update") || cliAnyVerb(spec, "patch") ||
		cliAnyVerb(spec, "batch-create") || cliAnyVerb(spec, "batch-update") ||
		cliAnyVerb(spec, "batch-delete") || cliAnyVerb(spec, "watch") || cliAnyTransition(spec) ||
		cliAnyEndpoint(spec) {
		files = append(files, GeneratedFile{
			Name:    "verbs.gen.go",
			Content: renderCLIVerbsFile(spec),
		})
	}
	for _, ent := range spec.Entities {
		if len(ent.Verbs) == 0 && len(ent.Transitions) == 0 && len(ent.Endpoints) == 0 {
			continue
		}
		files = append(files, GeneratedFile{
			Name:    ent.Command + ".gen.go",
			Content: renderCLIEntityFile(spec, ent),
		})
	}
	if spec.SelfClient {
		files = append(files, GeneratedFile{
			Name:    "internal/client/client.gen.go",
			Content: renderCLISelfClient(spec),
		})
	}
	if len(spec.Ops) > 0 {
		files = append(files, GeneratedFile{
			Name:    "operations.gen.go",
			Content: renderCLIOpsFile(spec),
		})
	}
	for i, f := range files {
		if f.Name != cliCustomFile {
			files[i].Content = cliGeneratedLine + f.Content
		}
	}
	return files
}

func renderCLIMain(spec cliSpec) string {
	source := "the current entity set"
	if len(spec.Ops) > 0 {
		source = "the OpenAPI document"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, `// %s is a terminal client for your app's HTTP API, generated by
// `+"`gofastr generate cli`"+` from `+source+`. Every run rebuilds the
// *.gen.go files; custom.go, your extension seam, is never overwritten.
package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

const (
	binaryName = %q
	envPrefix  = %q
	apiPrefix  = %q
)

// version is the release this binary was built as. `+"`gofastr release`"+`
// sets it with -X main.version=<version>; a plain go build leaves "dev".
var version = "dev"

// command is one dispatchable CLI command. name is the space-joined path
// ("login", %q); the longest match wins, and entries from customCommands()
// (custom.go) override generated ones with the same name.
type command struct {
	name    string
	summary string
	run     func(args []string) int
}

func main() { os.Exit(run(os.Args[1:])) }

// commandMap merges customCommands() over the generated set: a custom
// entry with a generated name replaces it.
func commandMap() map[string]command {
	cmds := map[string]command{}
	for _, c := range builtinCommands() {
		cmds[c.name] = c
	}
	for _, c := range customCommands() {
		cmds[c.name] = c
	}
	return cmds
}

func run(args []string) int {
	cmds := commandMap()
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		printUsage(cmds)
		return 0
	}
	if args[0] == "version" || args[0] == "--version" {
		fmt.Printf("%%s %%s (generated by gofastr)\n", binaryName, version)
		return 0
	}
	if len(args) >= 2 {
		if c, ok := cmds[args[0]+" "+args[1]]; ok {
			return c.run(args[2:])
		}
	}
	if c, ok := cmds[args[0]]; ok {
		return c.run(args[1:])
	}
	fmt.Fprintf(os.Stderr, "%%s: unknown command %%q\n\n", binaryName, strings.Join(args[:min(2, len(args))], " "))
	printUsage(cmds)
	return 2
}

func builtinCommands() []command {
	cmds := []command{
		{name: "login", summary: "store the server URL and a scoped API token", run: runLogin},
		{name: "logout", summary: "remove the stored API token", run: runLogout},
	}
`, spec.Binary, spec.Binary, spec.EnvPrefix, spec.APIPrefix, exampleCommandName(spec))
	for _, ent := range spec.Entities {
		if len(ent.Verbs) == 0 && len(ent.Transitions) == 0 && len(ent.Endpoints) == 0 {
			continue
		}
		fmt.Fprintf(&sb, "\tcmds = append(cmds, %sCommands()...)\n", lowerFirst(ent.Struct))
	}
	if len(spec.Ops) > 0 {
		sb.WriteString("\tcmds = append(cmds, operationCommands()...)\n")
	}
	sb.WriteString(`	return cmds
}

func printUsage(cmds map[string]command) {
	fmt.Printf("Usage: %s <command> [args]\n\nCommands:\n", binaryName)
	names := make([]string, 0, len(cmds))
	for name := range cmds {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Printf("  %-28s %s\n", name, cmds[name].summary)
	}
	fmt.Printf("\nConnection: --url flag, %s_URL/%s_TOKEN env vars, or ` + "`%s login`" + ` (no --token flag: tokens never ride argv).\n", envPrefix, envPrefix, binaryName)
}

// groupUsage prints one command group's subcommands (the bare entity
// command lands here). A stray argument means an unknown subcommand:
// usage still prints, exit is 2.
func groupUsage(group string, args []string) int {
	code := 0
	if len(args) > 0 && args[0] != "--help" && args[0] != "-h" && args[0] != "help" {
		fmt.Fprintf(os.Stderr, "%s %s: unknown subcommand %q\n\n", binaryName, group, args[0])
		code = 2
	}
	cmds := commandMap()
	fmt.Printf("Usage: %s %s <subcommand> [flags]\n\nSubcommands:\n", binaryName, group)
	names := make([]string, 0, len(cmds))
	for name := range cmds {
		if strings.HasPrefix(name, group+" ") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Printf("  %-28s %s\n", name, cmds[name].summary)
	}
	return code
}
`)
	return sb.String()
}

func exampleCommandName(spec cliSpec) string {
	for _, ent := range spec.Entities {
		if len(ent.Verbs) > 0 {
			return ent.Command + " " + ent.Verbs[0]
		}
	}
	if len(spec.Ops) > 0 {
		return spec.Ops[0].Command
	}
	return "entity list"
}

func renderCLIConfig(spec cliSpec) string {
	return `package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// storedConfig is what ` + "`" + spec.Binary + ` login` + "`" + ` persists: the server URL and a
// scoped API token, at <user-config-dir>/` + spec.Binary + `/config.json (0600).
type storedConfig struct {
	URL   string ` + "`json:\"url,omitempty\"`" + `
	Token string ` + "`json:\"token,omitempty\"`" + `
}

func configPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, binaryName, "config.json"), nil
}

// loadConfig returns the stored config, or the zero value when there is
// none: a missing or unreadable file is not an error, it just means the
// caller falls through to flags/env. A CORRUPT file is refused loudly
// instead: the zero value would march on as data, silently dropping the
// stored token so every call runs unauthenticated against the
// operator's assumption.
func loadConfig() storedConfig {
	cfg, err := readConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v; delete it or run '%s login --url <url>' again\n", binaryName, err, binaryName)
		os.Exit(1)
	}
	return cfg
}

// readConfig is loadConfig with a corrupt file returned as an error, so
// login and logout, which replace the file, can still run over one.
func readConfig() (storedConfig, error) {
	var cfg storedConfig
	path, err := configPath()
	if err != nil {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, nil
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return storedConfig{}, fmt.Errorf("config file %s is corrupt (%v)", path, err)
	}
	return cfg, nil
}

func saveConfig(cfg storedConfig) (string, error) {
	path, err := configPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", err
	}
	// 0600 on CREATE and OVERWRITE alike: os.WriteFile applies its mode
	// only when creating, so a pre-existing 0644 config.json (operator
	// chmod, restored backup, dotfiles manager) would be truncated and
	// refilled with the bearer token while still world-readable. Open,
	// chmod the handle, then write — the credential bytes land only
	// after the mode is fixed.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}
`
}

func renderCLIAuth(spec cliSpec) string {
	return `package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// defaultServerURL is the spec's servers[0].url (--from-openapi mode);
// empty otherwise. Flags, env, and stored config all win over it.
const defaultServerURL = ` + fmt.Sprintf("%q", spec.DefaultURL) + `

// parseOrHelp parses args, mapping --help to exit 0 and bad flags to 2.
func parseOrHelp(fs *flag.FlagSet, args []string) (ok bool, code int) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return false, 0
		}
		return false, 2
	}
	return true, 0
}

// runLogin stores the server URL and an API token. Tokens are minted in the
// app (a logged-in browser session POSTs /auth/tokens); the CLI only stores
// one. --with-token reads it from stdin so it never appears in shell history
// or on screen:
//
//	echo "$TOKEN" | ` + spec.Binary + ` login --url https://app.example.com --with-token
func runLogin(args []string) int {
	fs := newFlagSet("login")
	urlF := fs.String("url", "", "server URL to store (e.g. https://app.example.com)")
	withToken := fs.Bool("with-token", false, "read the API token from stdin")
	if ok, code := parseOrHelp(fs, args); !ok {
		return code
	}
	// A corrupt config is replaced when --url names the server; without
	// one there is no URL to keep, and the refusal stands.
	cfg, err := readConfig()
	if err != nil && *urlF == "" {
		fmt.Fprintf(os.Stderr, "%v: run '%s login --url <url>' to replace it\n", err, binaryName)
		return 1
	}
	if *urlF != "" {
		cfg.URL = strings.TrimRight(strings.TrimSpace(*urlF), "/")
	}
	if cfg.URL == "" {
		fmt.Fprintf(os.Stderr, "no server URL: pass --url https://your-app.example.com\n")
		return 2
	}
	if err := checkServerURL(cfg.URL); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	var token string
	if *withToken {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		token = strings.TrimSpace(string(data))
	} else {
		// No termios in the stdlib, so interactive input echoes; warn and
		// point at the pipe-friendly path.
		fmt.Fprintf(os.Stderr, "Paste an API token minted in the app (input will echo, so prefer --with-token via a pipe): ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		token = strings.TrimSpace(line)
	}
	if token == "" {
		fmt.Fprintln(os.Stderr, "no token provided")
		return 2
	}
	cfg.Token = token
	path, err := saveConfig(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("Logged in to %s. Config stored at %s\n", cfg.URL, path)
	return 0
}

// runLogout removes the stored token (the URL is kept for the next login).
func runLogout(args []string) int {
	fs := newFlagSet("logout")
	if ok, code := parseOrHelp(fs, args); !ok {
		return code
	}
	// A corrupt file may still hold a token in plain text: logout writes
	// an empty config over it rather than refusing.
	cfg, err := readConfig()
	if err == nil && cfg.Token == "" {
		fmt.Println("not logged in")
		return 0
	}
	cfg.Token = ""
	if _, err := saveConfig(cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("Logged out. Stored token removed. Revoke it in the app to invalidate it server-side.")
	return 0
}
`
}

func cliInvisibleRunes() string {
	var cases []string
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if textsafe.IsInvisible(r) {
			cases = append(cases, fmt.Sprintf("%#x", r))
		}
	}
	return strings.Join(cases, ", ")
}

//go:embed generate_cli_json.go.txt
var cliJSONControlsSource string

func renderCLIOutput(spec cliSpec) string {
	return `package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"text/tabwriter"

	client "` + spec.ClientImport + `"
)

// global carries the per-invocation context and the authenticated API
// client. parseGlobals builds it after the verb registered its own flags.
type global struct {
	ctx    context.Context
	client *client.Client
	stop   context.CancelFunc
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(binaryName+" "+name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

// parseGlobals registers the connection flags, parses args, and builds the
// client. Resolution order: env > stored config (the API token never
// rides argv: there is deliberately no --token flag, the credential
// would sit in ps/procfs world-readable state for the whole call;
// ` + "`login --with-token`" + ` reads it from stdin instead). The stored
// token goes only to the origin login stored it for: a --url or $<APP>_URL
// naming another host gets no credential. A nil *global means don't
// proceed: exit 0 for --help, 2 for usage/resolution failures.
func parseGlobals(fs *flag.FlagSet, args []string) (*global, int) {
	urlF := fs.String("url", "", "server URL (default $"+envPrefix+"_URL, then stored config)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, 0
		}
		return nil, 2
	}
	cfg := loadConfig()
	base := firstNonEmpty(*urlF, os.Getenv(envPrefix+"_URL"), cfg.URL, defaultServerURL)
	if base == "" {
		fmt.Fprintf(os.Stderr, "no server URL: pass --url, set %s_URL, or run ` + "`%s login`" + `\n", envPrefix, binaryName)
		return nil, 2
	}
	if err := checkServerURL(base); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return nil, 2
	}
	// $<APP>_TOKEN is the caller's explicit choice and goes wherever
	// the call does. The stored token is tied to the URL it was stored
	// with: sending it to whatever --url names would hand a production
	// credential to a local or hostile server.
	token := os.Getenv(envPrefix + "_TOKEN")
	if token == "" && cfg.Token != "" {
		if sameOrigin(base, cfg.URL) {
			token = cfg.Token
		} else {
			fmt.Fprintf(os.Stderr, "%s: not sending the stored token: it was stored for %s, and this call goes to %s; run ` + "`%s login --url <url>`" + ` or set %s_TOKEN\n", binaryName, originOf(cfg.URL), originOf(base), binaryName, envPrefix)
		}
	}
	c := client.NewClient(apiBase(base), nil)
	c.Token = token
	configureClient(c)
	// Every verb runs under a cancellable ctx: Ctrl-C cancels the
	// in-flight request instead of raw process death mid-write. stop is
	// held on the global; the process exits when the verb returns, which
	// is the signal goroutine's whole lifetime.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	return &global{ctx: ctx, client: c, stop: stop}, 0
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// checkServerURL refuses a server URL the client cannot call: anything but
// an absolute http(s) URL with a host. "127.0.0.1:8080" parses with the
// scheme "127.0.0.1", so login stored it and every later call failed on a
// URL parse error, the stored token withheld under an empty origin.
func checkServerURL(raw string) error {
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		return nil
	}
	return fmt.Errorf("server URL %q is not an absolute http(s) URL: write it as https://app.example.com", raw)
}

// apiBase is base with the API prefix joined on. A base whose path
// already ends in the prefix is used as it is: the CLI generated from an
// OpenAPI document once kept the server URL's path in its default and
// in what login stored, https://pets.example/api/v3 say, and appending
// the prefix again would request /api/v3/api/v3/....
func apiBase(base string) string {
	base = strings.TrimRight(base, "/")
	if apiPrefix == "" {
		return base
	}
	if u, err := url.Parse(base); err == nil && strings.HasSuffix(u.EscapedPath(), apiPrefix) {
		return base
	}
	return base + apiPrefix
}

// originOf is raw's scheme://host:port, the port spelled out (80 for
// http, 443 for https when raw names none), or "" when raw is not an
// absolute http(s) URL. The host folds ASCII case only, and a host with
// any other byte has no origin, so the stored token goes nowhere: Go's
// Unicode case folding is not the IDNA mapping net/http dials through
// (strings.ToLower folds U+0130 to "i", while net/http sends that host
// to xn--i-9bb), so folding it would let a token stored for i.test reach
// another host. An IPv6 zone is compared as written.
func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	switch {
	case port != "":
	case scheme == "http":
		port = "80"
	case scheme == "https":
		port = "443"
	default:
		return ""
	}
	host, zone, _ := strings.Cut(u.Hostname(), "%")
	folded := []byte(host)
	for i, c := range folded {
		switch {
		case c >= 0x80:
			return ""
		case 'A' <= c && c <= 'Z':
			folded[i] = c + ('a' - 'A')
		}
	}
	if zone != "" {
		zone = "%" + zone
	}
	host = string(folded) + zone
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host + ":" + port
}

// sameOrigin reports whether a and b name the same scheme, host and port.
func sameOrigin(a, b string) bool {
	oa := originOf(a)
	return oa != "" && oa == originOf(b)
}

// singleResponse / listResponse mirror the server's envelopes with raw maps,
// so output is presence-faithful (a typed struct's omitempty would hide
// zero-valued fields from display).
type singleResponse struct {
	Data map[string]any ` + "`json:\"data\"`" + `
}

type listResponse struct {
	Data       []map[string]any ` + "`json:\"data\"`" + `
	Total      int              ` + "`json:\"total\"`" + `
	Page       int              ` + "`json:\"page\"`" + `
	PerPage    int              ` + "`json:\"perPage\"`" + `
	TotalPages int              ` + "`json:\"totalPages\"`" + `
	Cursor     string           ` + "`json:\"cursor\"`" + `
	HasMore    bool             ` + "`json:\"hasMore\"`" + `
}

func printJSON(v any) int {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(string(escapeJSONControls(data)))
	return 0
}

// printRawJSON prints a response body as the server sent it, indented: its
// keys, their order and every digit of its numbers.
func printRawJSON(raw []byte) int {
	var buf bytes.Buffer
	if err := json.Indent(&buf, raw, "", "  "); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(string(escapeJSONControls(buf.Bytes())))
	return 0
}

` + cliJSONControlsSource + `
// printListTable renders rows as an aligned table. keys are the JSON wire
// keys in column order; headers the matching titles.
func printListTable(headers, keys []string, rows []map[string]any) {
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	titles := make([]string, len(headers))
	for i, h := range headers {
		titles[i] = scrubTerminal(h)
	}
	fmt.Fprintln(w, strings.Join(titles, "\t"))
	for _, row := range rows {
		cells := make([]string, len(keys))
		for i, k := range keys {
			if v, ok := row[k]; ok && v != nil {
				cells[i] = tableCell(v)
			}
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	w.Flush()
}

// tableCell is one table cell's text: an object or array in its compact
// JSON spelling (fmt's %v printed a Go map[a:[1 2]]), each tab and line
// break a space, so a multi-line value keeps its words apart and a tab
// does not open a column of its own, then scrubbed for the terminal.
func tableCell(v any) string {
	s := fmt.Sprintf("%v", v)
	switch v.(type) {
	case map[string]any, []any:
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if enc.Encode(v) == nil {
			s = strings.TrimSuffix(buf.String(), "\n")
		}
	}
	return scrubTerminal(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(s))
}

// apiFail prints err and maps it to an exit code: 4 for auth failures
// (401/403), 1 for every other API or transport error.
func apiFail(err error) int {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		fmt.Fprintln(os.Stderr, scrubTerminal(apiErr.Error()))
		if apiErr.Status == 401 || apiErr.Status == 403 {
			fmt.Fprintf(os.Stderr, "auth failed: mint a token in the app and run ` + "`%s login`" + `\n", binaryName)
			return 4
		}
		return 1
	}
	fmt.Fprintln(os.Stderr, scrubTerminal(err.Error()))
	return 1
}

// scrubTerminal drops what a terminal acts on instead of printing: C0
// controls but tab, DEL, C1 controls (0x9b is a one-byte CSI), and the
// bidi overrides and zero-width runes that reorder or hide text, with an
// invalid byte read as U+FFFD. Record text, table headers and server
// error bodies pass through it before a human-format line: a stored
// title "\x1b[2J..." cleared the screen of whoever ran list -o table.
// JSON output doesn't use this lossy scrub: it escapes DEL and C1
// that the JSON encoder leaves literal, preserving the data values.
func scrubTerminal(s string) string {
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\t') || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return -1
		}
		switch r {
		case ` + cliInvisibleRunes() + `:
			return -1
		}
		return r
	}, s)
}

// decodeJSON is json.Unmarshal with UseNumber: a number landing in an
// any keeps its digits as a json.Number. Decoded as a float64,
// 9007199254740993 went to the server as ...992. Like json.Unmarshal, it
// refuses bytes after the value.
func decodeJSON(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("invalid data after the JSON value")
	}
	return nil
}

// takeKey pops the record's key: one leading positional argument per key
// column, <verb> <id> [flags] or <verb> <a> <b> [flags]. It returns the
// record's path tail, one escaped segment per value, and the id the
// server knows the record by: the value itself for a one-column key, the
// path tail for a longer one. A key left out for --help yields ok with a
// bare -h as rest, so the caller's flag parse prints the verb's flag
// reference and exits 0 before any request.
func takeKey(verb string, keys, args []string) (tail, id string, rest []string, ok bool) {
	short := len(args) < len(keys)
	for i := 0; !short && i < len(keys); i++ {
		short = strings.HasPrefix(args[i], "-")
	}
	if short {
		names := make([]string, len(keys))
		for i, k := range keys {
			names[i] = "<" + k + ">"
		}
		fmt.Fprintf(os.Stderr, "usage: %s %s %s [flags]\n", binaryName, verb, strings.Join(names, " "))
		if askedHelp(args) {
			return "", "", []string{"-h"}, true
		}
		return "", "", nil, false
	}
	segs := make([]string, len(keys))
	for i := range keys {
		segs[i] = url.PathEscape(args[i])
	}
	tail = strings.Join(segs, "/")
	if id = tail; len(keys) == 1 {
		id = args[0]
	}
	return tail, id, args[len(keys):], true
}

// strayArgs reports, and explains on stderr, an argument left after a
// verb's flags. The flag package stops at the first positional, so
// "--published false --views 3" read false as an argument: the call went
// out with published=true and without --views, and exited 0.
func strayArgs(cmd string, fs *flag.FlagSet) bool {
	if fs.NArg() == 0 {
		return false
	}
	fmt.Fprintf(os.Stderr, "%s %s: unexpected argument %q; the flags after it were not read\n", binaryName, cmd, fs.Arg(0))
	if fs.Arg(0) == "true" || fs.Arg(0) == "false" {
		fmt.Fprintln(os.Stderr, "a bool flag takes its value after =, as in --flag=false")
	}
	return true
}

// askedHelp reports whether args holds one of the flag package's help
// spellings.
func askedHelp(args []string) bool {
	for _, a := range args {
		switch a {
		case "-h", "-help", "--h", "--help":
			return true
		}
	}
	return false
}

// readJSONArg resolves a --json value: "-" reads stdin, "@path" reads a
// file, anything else is inline JSON.
func readJSONArg(v string) ([]byte, error) {
	switch {
	case v == "-":
		return io.ReadAll(os.Stdin)
	case strings.HasPrefix(v, "@"):
		return os.ReadFile(strings.TrimPrefix(v, "@"))
	default:
		return []byte(v), nil
	}
}

// buildBody assembles a mutation payload: either the --json argument
// verbatim, or a map built from the explicitly-set field flags (via
// fs.Visit, so unset flags stay absent and PATCH semantics hold). The two
// sources are mutually exclusive.
func buildBody(fs *flag.FlagSet, jsonArg string, apply func(flagName string, body map[string]any) error) (map[string]any, int) {
	var visited []string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "url", "json", "o":
			return
		}
		visited = append(visited, f.Name)
	})
	if jsonArg != "" {
		if len(visited) > 0 {
			fmt.Fprintln(os.Stderr, "--json and field flags are mutually exclusive")
			return nil, 2
		}
		raw, err := readJSONArg(jsonArg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return nil, 2
		}
		var body map[string]any
		if err := decodeJSON(raw, &body); err != nil {
			fmt.Fprintf(os.Stderr, "--json: %v\n", err)
			return nil, 2
		}
		return body, 0
	}
	if len(visited) == 0 {
		fmt.Fprintln(os.Stderr, "nothing to send: pass field flags or --json")
		return nil, 2
	}
	body := map[string]any{}
	for _, name := range visited {
		if err := apply(name, body); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return nil, 2
		}
	}
	return body, 0
}

// readJSONArrayArg reads a --json value that must be a JSON array (batch
// verbs), returned raw so element shapes pass through untouched.
func readJSONArrayArg(v string) (json.RawMessage, int) {
	if v == "" {
		fmt.Fprintln(os.Stderr, "batch verbs need --json with a JSON array (inline, @file, or - for stdin)")
		return nil, 2
	}
	raw, err := readJSONArg(v)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return nil, 2
	}
	var probe []json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		fmt.Fprintf(os.Stderr, "--json: expected a JSON array: %v\n", err)
		return nil, 2
	}
	return json.RawMessage(raw), 0
}

// doBatch sends a _batch request. The server answers a rolled-back batch
// with 400 and the same {committed, results[]} envelope, so that case is
// decoded and returned as a response; printBatch then surfaces it on
// stdout and exit code 1, rather than treated as a transport error.
func doBatch(g *global, method, path string, body any) (client.BatchResponse, int) {
	var resp client.BatchResponse
	if err := g.client.Do(g.ctx, method, path, body, &resp); err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Status == 400 {
			if decodeJSON(apiErr.Body, &resp) == nil && len(resp.Results) > 0 {
				return resp, 0
			}
		}
		return resp, apiFail(err)
	}
	return resp, 0
}

// printBatch prints the batch envelope; a rolled-back batch exits 1 so
// scripts can gate on success.
func printBatch(resp client.BatchResponse) int {
	if code := printJSON(resp); code != 0 {
		return code
	}
	if !resp.Committed {
		return 1
	}
	return 0
}

// paramFlags collects repeatable --param key=value pairs: the escape hatch
// for query params the generated flags don't cover (e.g. created_at_gt on
// timestamp-managed columns).
type paramFlags struct {
	pairs [][2]string
}

func (p *paramFlags) String() string { return "" }

func (p *paramFlags) Set(v string) error {
	key, value, ok := strings.Cut(v, "=")
	if !ok || key == "" {
		return fmt.Errorf("--param wants key=value, got %q", v)
	}
	p.pairs = append(p.pairs, [2]string{key, value})
	return nil
}
`
}

func renderCLICustom(spec cliSpec) string {
	return `package main

import (
	client "` + spec.ClientImport + `"
)

// This file is yours: ` + "`gofastr generate cli`" + ` creates it once and never
// overwrites it. The *.gen.go files beside it are rebuilt on every run.

// customCommands is merged OVER the generated command set: an entry whose
// name matches a generated command ("` + exampleCommandName(spec) + `") replaces it, and new
// names become new commands. The built-in login and logout can be replaced
// the same way. To wrap rather than replace a generated verb, call its run
// function (runPostsList-style) from your own.
func customCommands() []command {
	return nil
}

// configureClient runs on every request-bearing command right after the
// client is built: set default headers via a custom c.HTTP transport,
// tweak timeouts, or point at a mock during tests.
func configureClient(c *client.Client) {}
`
}

func renderCLIEntityFile(spec cliSpec, ent cliEntity) string {
	var sb strings.Builder
	has := func(verb string) bool { return slices.Contains(ent.Verbs, verb) }
	writeCLIEntityHeader(&sb, spec.ClientImport, has("batch-create") || has("batch-update"), has("watch"))
	base := "/" + url.PathEscape(ent.Table)
	writeCLIEntityCommands(&sb, ent, has)
	hasWrapper := len(ent.Transitions) > 0 || len(ent.Endpoints) > 0 ||
		slices.ContainsFunc([]string{"list", "get", "delete", "batch-create", "batch-update", "batch-delete", "watch"}, has)
	if hasWrapper {
		fmt.Fprintf(&sb, "// Verb wrappers: each binds this entity's command names and pre-escaped\n// base path %q to the shared verb bodies in verbs.go.\n\n", base)
	}
	keys := "[]string{" + quoteList(ent.Keys) + "}"
	writeCLIEntityVerbs(&sb, ent, base, keys, has)
	for _, tr := range ent.Transitions {
		fmt.Fprintf(&sb, "func run%s%s(args []string) int {\n\treturn runTransitionVerb(%q, %q, %q, %s, args)\n}\n\n",
			ent.Struct, appspec.ToCamelCase(tr.Key), ent.Command+" "+tr.Key, base, tr.Key, keys)
	}
	for _, ep := range ent.Endpoints {
		renderCLIEndpoint(&sb, ent, ep, base)
	}
	return sb.String()
}

func writeCLIEntityHeader(sb *strings.Builder, clientImport string, needsHTTP, needsClient bool) {
	var imports []string
	if needsHTTP {
		imports = append(imports, "\t\"net/http\"")
	}
	if needsClient {
		imports = append(imports, "\n\tclient `"+clientImport+"`")
	}
	if len(imports) > 0 {
		sb.WriteString("package main\n\nimport (\n" + strings.Join(imports, "\n") + "\n)\n\n")
		return
	}
	sb.WriteString("package main\n\n")
}

func writeCLIEntityCommands(sb *strings.Builder, ent cliEntity, has func(string) bool) {
	fmt.Fprintf(sb, "func %sCommands() []command {\n\treturn []command{\n", lowerFirst(ent.Struct))
	fmt.Fprintf(sb, "\t\t{name: %q, summary: %q, run: func(args []string) int { return groupUsage(%q, args) }},\n",
		ent.Command, "manage "+ent.Table+" (run for subcommands)", ent.Command)
	keyWords, batchIDNote := "id", ""
	if len(ent.Keys) > 1 || ent.Keys[0] != "id" {
		keyWords = "key (" + strings.Join(ent.Keys, ", ") + ")"
	}
	if len(ent.Keys) > 1 {
		batchIDNote = ", each " + strings.Join(ent.Keys, "/") + " path-escaped"
	}
	summaries := map[string]string{
		"list":         "list " + ent.Table + " (filters, sort, pagination)",
		"get":          "fetch one record by " + keyWords,
		"create":       "create a record from field flags or --json",
		"update":       "update fields on a record (PUT)",
		"patch":        "patch fields on a record (PATCH)",
		"delete":       "delete a record by " + keyWords,
		"batch-create": "create up to 100 records atomically (--json array)",
		"batch-update": "patch up to 100 records atomically (--json array)",
		"batch-delete": "delete ids atomically (positional ids" + batchIDNote + ")",
		"watch":        "stream live create/update/delete events (SSE)",
	}
	for _, verb := range cliVerbs {
		if has(verb) {
			fmt.Fprintf(sb, "\t\t{name: %q, summary: %q, run: run%s%s},\n",
				ent.Command+" "+verb, summaries[verb], ent.Struct, verbFuncSuffix(verb))
		}
	}
	for _, tr := range ent.Transitions {
		fmt.Fprintf(sb, "\t\t{name: %q, summary: %q, run: run%s%s},\n",
			ent.Command+" "+tr.Key, tr.Summary, ent.Struct, appspec.ToCamelCase(tr.Key))
	}
	for _, ep := range ent.Endpoints {
		fmt.Fprintf(sb, "\t\t{name: %q, summary: %q, run: run%s%s},\n",
			ent.Command+" "+ep.Command, ep.Summary, ent.Struct, ep.Func)
	}
	sb.WriteString("\t}\n}\n\n")
}

func writeCLIEntityVerbs(sb *strings.Builder, ent cliEntity, base, keys string, has func(string) bool) {
	lower := lowerFirst(ent.Struct)
	if has("list") {
		renderCLIListTables(sb, ent)
		fmt.Fprintf(sb, "func run%sList(args []string) int {\n\treturn runListVerb(%q, %q, %sListFilters, %sListHeaders, %sListKeys, args)\n}\n\n",
			ent.Struct, ent.Command+" list", base, lower, lower, lower)
	}
	if has("get") {
		fmt.Fprintf(sb, "func run%sGet(args []string) int {\n\treturn runGetVerb(%q, %q, %s, args)\n}\n\n",
			ent.Struct, ent.Command+" get", base, keys)
	}
	changeFields := writeCLIEntityMutationTables(sb, ent, has)
	writeCLIEntityVerbStubs(sb, ent, base, keys, lower, changeFields, has)
}

func writeCLIEntityMutationTables(sb *strings.Builder, ent cliEntity, has func(string) bool) string {
	lower := lowerFirst(ent.Struct)
	changeFields := lower + "MutationFields"
	if !has("create") && !has("update") && !has("patch") {
		return changeFields
	}
	renderCLIMutationFields(sb, ent, false)
	hasKeyFlag := slices.ContainsFunc(ent.Fields, func(f cliField) bool { return slices.Contains(ent.Keys, f.Snake) })
	if (has("update") || has("patch")) && (hasKeyFlag || ent.StateField != "") {
		renderCLIMutationFields(sb, ent, true)
		changeFields = lower + "ChangeFields"
	}
	return changeFields
}

func writeCLIEntityVerbStubs(sb *strings.Builder, ent cliEntity, base, keys, lower, changeFields string, has func(string) bool) {
	stubs := []struct {
		verb, suffix, body string
	}{
		{"create", "Create", fmt.Sprintf("runCreateVerb(%q, %q, %sMutationFields, args)", ent.Command+" create", base, lower)},
		{"update", "Update", fmt.Sprintf("runUpdateVerb(%q, %q, %s, %s, args)", ent.Command+" update", base, keys, changeFields)},
		{"patch", "Patch", fmt.Sprintf("runPatchVerb(%q, %q, %s, %s, args)", ent.Command+" patch", base, keys, changeFields)},
		{"delete", "Delete", fmt.Sprintf("runDeleteVerb(%q, %q, %s, args)", ent.Command+" delete", base, keys)},
		{"batch-create", "BatchCreate", fmt.Sprintf("runBatchJSONVerb(%q, %q, http.MethodPost, args)", ent.Command+" batch-create", base)},
		{"batch-update", "BatchUpdate", fmt.Sprintf("runBatchJSONVerb(%q, %q, http.MethodPatch, args)", ent.Command+" batch-update", base)},
		{"batch-delete", "BatchDelete", fmt.Sprintf("runBatchDeleteVerb(%q, %q, args)", ent.Command+" batch-delete", base)},
		{"watch", "Watch", fmt.Sprintf("runWatchVerb(%q, (*client.Client).Watch%s, args)", ent.Command+" watch", ent.Struct)},
	}
	for _, s := range stubs {
		if has(s.verb) {
			fmt.Fprintf(sb, "func run%s%s(args []string) int {\n\treturn %s\n}\n\n", ent.Struct, s.suffix, s.body)
		}
	}
}

func renderCLIEndpoint(sb *strings.Builder, ent cliEntity, ep cliEndpoint, base string) {
	v := lowerFirst(ent.Struct) + ep.Func + "Call"
	if !project.IsGoIdentifier(v) {
		return
	}
	fmt.Fprintf(sb, "// %s is the route and flag table behind `%s %s`.\n", v, goCommentSafe(ent.Command), goCommentSafe(ep.Command))
	fmt.Fprintf(sb, "var %s = endpointCall{\n\tmethod: %q,\n\tsegs:   []string{%s},\n", v, ep.Method, quoteList(ep.Segs))
	if ep.Query {
		sb.WriteString("\tquery:  true,\n")
	}
	if len(ep.Fields) > 0 {
		sb.WriteString("\tfields: []mutationField{\n")
		for _, f := range ep.Fields {
			fmt.Fprintf(sb, "\t\t{flag: %q, wire: %q, kind: %s, usage: %q", f.Flag, f.Wire, f.Kind, f.Usage)
			if f.Required {
				sb.WriteString(", required: true")
			}
			sb.WriteString("},\n")
		}
		sb.WriteString("\t},\n")
	}
	sb.WriteString("}\n\n")
	fmt.Fprintf(sb, "func run%s%s(args []string) int {\n\treturn runEndpointVerb(%q, %q, %s, args)\n}\n\n",
		ent.Struct, ep.Func, ent.Command+" "+ep.Command, base, v)
}

func verbFuncSuffix(verb string) string {
	switch verb {
	case "batch-create":
		return "BatchCreate"
	case "batch-update":
		return "BatchUpdate"
	case "batch-delete":
		return "BatchDelete"
	default:
		return strings.ToUpper(verb[:1]) + verb[1:]
	}
}

func renderCLIListTables(sb *strings.Builder, ent cliEntity) {
	p := lowerFirst(ent.Struct)
	fmt.Fprintf(sb, "// %sListFilters is the filter-flag table behind `%s list`: one entry\n// per flag, in help order, each bound to the query param it sets.\n", p, goCommentSafe(ent.Command))
	fmt.Fprintf(sb, "var %sListFilters = []filterFlag{\n", p)
	if ent.Search {
		fmt.Fprintf(sb, "\t{flag: %q, param: %q, help: %q},\n", "q", "q", "free-text search over the declared search fields")
	}
	if ent.SoftDelete {
		fmt.Fprintf(sb, "\t{flag: %q, param: %q, help: %q, isBool: true},\n", "trashed", "trashed", "include soft-deleted rows")
	}
	for _, f := range ent.Fields {
		if f.NoQuery || f.NoEq {
			continue
		}
		help := "filter: " + f.Snake + " equals"
		if len(f.Values) > 0 {
			help += " [" + strings.Join(f.Values, "|") + "]"
		}
		fmt.Fprintf(sb, "\t{flag: %q, param: %q, help: %q},\n", f.Flag, ent.filterKeys.Key(f.Snake, filter.OpEq), help)
		for _, op := range f.FilterOps {
			fmt.Fprintf(sb, "\t{flag: %q, param: %q, help: %q},\n", f.Flag+op.Flag, ent.filterKeys.Key(f.Snake, op.Op), "filter: "+f.Snake+" "+op.Help)
		}
	}
	sb.WriteString("}\n\n")
	var headers, keys []string
	if slices.Equal(ent.Keys, []string{"id"}) {
		headers, keys = []string{"id"}, []string{"id"}
	}
	for _, f := range ent.Fields {
		headers = append(headers, f.Snake)
		keys = append(keys, f.Wire)
	}
	fmt.Fprintf(sb, "// Table columns for `%s list -o table`: %sListHeaders are the display\n// titles, %sListKeys the JSON wire keys each column reads.\n", goCommentSafe(ent.Command), p, p)
	fmt.Fprintf(sb, "var (\n\t%sListHeaders = []string{%s}\n\t%sListKeys    = []string{%s}\n)\n\n", p, quoteList(headers), p, quoteList(keys))
}

func renderCLIMutationFields(sb *strings.Builder, ent cliEntity, change bool) {
	p := lowerFirst(ent.Struct)
	if change {
		fmt.Fprintf(sb, "// %sChangeFields is %sMutationFields less the key columns and any\n// enforced state field, behind `%s update/patch`: the path names the\n// record, and transitions own the state.\n", p, p, goCommentSafe(ent.Command))
		fmt.Fprintf(sb, "var %sChangeFields = []mutationField{\n", p)
	} else {
		fmt.Fprintf(sb, "// %sMutationFields is the field-flag table behind `%s create/update/patch`:\n// one entry per writable field, each bound to the JSON wire key it sets.\n", p, goCommentSafe(ent.Command))
		if len(ent.Uploads) > 0 {
			sb.WriteString("// A file flag sends the write as multipart, where every part goes by its\n// column.\n")
		}
		fmt.Fprintf(sb, "var %sMutationFields = []mutationField{\n", p)
	}
	for _, f := range ent.Fields {
		if f.ReadOnly || (change && (slices.Contains(ent.Keys, f.Snake) || f.Snake == ent.StateField)) {
			continue
		}
		help := f.Snake + " (" + f.Type + ")"
		if len(f.Values) > 0 {
			help += " [" + strings.Join(f.Values, "|") + "]"
		}
		if len(ent.Uploads) > 0 {
			fmt.Fprintf(sb, "\t{flag: %q, wire: %q, column: %q, kind: %s, usage: %q},\n",
				f.Flag, f.Wire, f.Snake, cliFieldKindConst(f.GoType), help)
			continue
		}
		fmt.Fprintf(sb, "\t{flag: %q, wire: %q, kind: %s, usage: %q},\n",
			f.Flag, f.Wire, cliFieldKindConst(f.GoType), help)
	}
	for _, f := range ent.Uploads {
		fmt.Fprintf(sb, "\t{flag: %q, wire: %q, column: %q, kind: fieldFile, usage: %q},\n",
			f.Flag, f.Wire, f.Snake, f.Snake+" ("+f.Type+"): a file path, or - for stdin")
	}
	sb.WriteString("}\n\n")
}

func cliFieldKindConst(goType string) string {
	switch goType {
	case "int":
		return "fieldInt"
	case "float64":
		return "fieldFloat"
	case "bool":
		return "fieldBool"
	case "any":
		return "fieldJSON"
	default:
		return "fieldString"
	}
}

func cliAnyTransition(spec cliSpec) bool {
	for _, ent := range spec.Entities {
		if len(ent.Transitions) > 0 {
			return true
		}
	}
	return false
}

func cliAnyEndpoint(spec cliSpec) bool {
	for _, ent := range spec.Entities {
		if len(ent.Endpoints) > 0 {
			return true
		}
	}
	return false
}

func cliAnyUpload(spec cliSpec) bool {
	for _, ent := range spec.Entities {
		if len(ent.Uploads) > 0 && (slices.Contains(ent.Verbs, "create") || slices.Contains(ent.Verbs, "update") || slices.Contains(ent.Verbs, "patch")) {
			return true
		}
	}
	return false
}

func cliAnyVerb(spec cliSpec, verb string) bool {
	for _, ent := range spec.Entities {
		for _, v := range ent.Verbs {
			if v == verb {
				return true
			}
		}
	}
	return false
}

func fileFlagConst(uploads bool) string {
	if !uploads {
		return ""
	}
	return "\tfieldFile\n"
}

func fileFlagArm(uploads bool) string {
	if !uploads {
		return ""
	}
	return `			case fieldFile:
				body[f.wire] = uploadPath(*strVals[i])
`
}

func mutationSend(uploads bool) string {
	if !uploads {
		return `	if err := g.client.Do(g.ctx, method, path, body, &out); err != nil {
		return apiFail(err)
	}
`
	}
	return `	var err error
	if hasUpload(body) {
		err = sendMultipart(g.ctx, g.client, method, path, fields, body, &out)
	} else {
		err = g.client.Do(g.ctx, method, path, body, &out)
	}
	if err != nil {
		return apiFail(err)
	}
`
}

const cliUploadHelpers = `// uploadPath is a file flag's value in a mutation body: a path, or - for
// stdin. A body holding one goes out as multipart.
type uploadPath string

// hasUpload reports whether body holds a file flag.
func hasUpload(body map[string]any) bool {
	for _, v := range body {
		if _, ok := v.(uploadPath); ok {
			return true
		}
	}
	return false
}

// sendMultipart sends body as one multipart request, each value under its
// column: a file flag as the file it names, any other value as text. The
// client refuses a file over the server's limit before sending it.
func sendMultipart(ctx context.Context, c *client.Client, method, path string, fields []mutationField, body map[string]any, out any) error {
	values := map[string]any{}
	files := map[string]client.FilePart{}
	stdin := ""
	for _, f := range fields {
		v, ok := body[f.wire]
		if !ok {
			continue
		}
		p, isFile := v.(uploadPath)
		if !isFile {
			values[f.column] = v
			continue
		}
		if p == "-" {
			if stdin != "" {
				return fmt.Errorf("--%s and --%s both read stdin; pass one of them a file path", stdin, f.flag)
			}
			stdin = f.flag
			files[f.column] = client.FilePart{Name: f.flag, Body: os.Stdin}
			continue
		}
		file, err := os.Open(string(p))
		if err != nil {
			return fmt.Errorf("--%s: %w", f.flag, err)
		}
		defer file.Close()
		files[f.column] = client.FilePart{Name: filepath.Base(string(p)), Body: file}
	}
	return c.DoMultipart(ctx, method, path, values, files, out)
}

`

//go:embed generate_cli_watch.go.txt
var cliWatchVerbSource string

type cliVerbUse struct {
	list, get, del, mutation, batchJSON, batchDel, watch, transition, endpoint, uploads bool
}

func cliVerbUseOf(spec cliSpec) cliVerbUse {
	return cliVerbUse{
		list:       cliAnyVerb(spec, "list"),
		get:        cliAnyVerb(spec, "get"),
		del:        cliAnyVerb(spec, "delete"),
		mutation:   cliAnyVerb(spec, "create") || cliAnyVerb(spec, "update") || cliAnyVerb(spec, "patch"),
		batchJSON:  cliAnyVerb(spec, "batch-create") || cliAnyVerb(spec, "batch-update"),
		batchDel:   cliAnyVerb(spec, "batch-delete"),
		watch:      cliAnyVerb(spec, "watch"),
		transition: cliAnyTransition(spec),
		endpoint:   cliAnyEndpoint(spec),
		uploads:    cliAnyUpload(spec),
	}
}

func (u cliVerbUse) fields() bool { return u.mutation || u.endpoint }

func (u cliVerbUse) imports(client string) string {
	var lines []string
	for _, imp := range []struct {
		used bool
		line string
	}{
		{u.watch, `"bytes"`},
		{u.watch || u.uploads, `"context"`},
		{u.list || u.watch, `"encoding/json"`},
		{u.list || u.fields(), `"flag"`},
		{u.list || u.del || u.batchDel || u.watch || u.fields(), `"fmt"`},
		{u.list || u.get || u.del || u.batchDel || u.mutation || u.transition, `"net/http"`},
		{u.list || u.transition || u.endpoint, `"net/url"`},
		{u.list || u.batchDel || u.endpoint || u.uploads, `"os"`},
		{u.uploads, `"path/filepath"`},
		{u.list, `"slices"`},
		{u.list || u.endpoint, `"strings"`},
	} {
		if imp.used {
			lines = append(lines, "\t"+imp.line)
		}
	}
	if u.watch || u.uploads {
		lines = append(lines, "\n\tclient `"+client+"`")
	}
	return strings.Join(lines, "\n")
}

func renderCLIVerbsFile(spec cliSpec) string {
	use := cliVerbUseOf(spec)
	uploads := use.uploads
	var sb strings.Builder
	add := func(used bool, source string) {
		if used {
			sb.WriteString(source)
		}
	}
	sb.WriteString("package main\n\nimport (\n" + use.imports(spec.ClientImport) + "\n)\n\n")

	add(use.list, `// filterFlag binds one list flag to the query param it sets. String
// filters (the default) only set their param when non-empty; isBool
// filters (soft-delete trashed) set theirs to "true" when given.
type filterFlag struct {
	flag   string
	param  string
	help   string
	isBool bool
}

// runListVerb is the shared list body: the pagination/output flags, the
// entity's filter table (filters), the query string, and the JSON or
// table print.
func runListVerb(cmd, base string, filters []filterFlag, headers, keys []string, args []string) int {
	fs := newFlagSet(cmd)
	sortF := fs.String("sort", "", "sort field(s), comma-separated, - prefix for desc")
	page := fs.String("page", "", "page number (offset pagination)")
	limit := fs.String("limit", "", "page size")
	cursor := fs.String("cursor", "", "keyset cursor (from a prior response; --cursor \"\" starts at the first page)")
	include := fs.String("include", "", "relations to eager-load (comma, dots for nesting)")
	fieldsF := fs.String("fields", "", "sparse field projection (comma-separated)")
	outF := fs.String("o", "json", "output format: json|table")
	var params paramFlags
	fs.Var(&params, "param", "extra query param key=value (repeatable)")
	strVals := make([]*string, len(filters))
	boolVals := make([]*bool, len(filters))
	for i, f := range filters {
		if f.isBool {
			boolVals[i] = fs.Bool(f.flag, false, f.help)
		} else {
			strVals[i] = fs.String(f.flag, "", f.help)
		}
	}
	g, code := parseGlobals(fs, args)
	if g == nil {
		return code
	}
	if strayArgs(cmd, fs) {
		return 2
	}
	if *outF != "json" && *outF != "table" {
		fmt.Fprintf(os.Stderr, "%s %s: -o %q: the output format is json|table\n", binaryName, cmd, *outF)
		return 2
	}
	q := url.Values{}
	set := func(key, val string) {
		if val != "" {
			q.Set(key, val)
		}
	}
	set("sort", *sortF)
	set("page", *page)
	set("limit", *limit)
	// The server enters keyset mode on the cursor key's presence, so a
	// given --cursor goes even when empty: --cursor "" fetches page one.
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "cursor" {
			q.Set("cursor", *cursor)
		}
	})
	set("include", *include)
	set("fields", *fieldsF)
	for i, f := range filters {
		if f.isBool {
			if *boolVals[i] {
				q.Set(f.param, "true")
			}
		} else {
			set(f.param, *strVals[i])
		}
	}
	for _, kv := range params.pairs {
		q.Set(kv[0], kv[1])
	}
	path := base
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	// The envelope stays raw so -o json prints the server's own: a keyset
	// page carries no total, and a struct printed "total": 0 for it.
	var raw json.RawMessage
	if err := g.client.Do(g.ctx, http.MethodGet, path, nil, &raw); err != nil {
		return apiFail(err)
	}
	if *outF == "json" {
		return printRawJSON(raw)
	}
	var resp listResponse
	if err := decodeJSON(raw, &resp); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if asked := q.Get("fields"); asked != "" {
		headers, keys = projectedColumns(headers, keys, strings.Split(asked, ","), resp.Data)
	}
	printListTable(headers, keys, resp.Data)
	switch {
	case resp.Cursor != "" || resp.HasMore:
		fmt.Printf("%d rows, next cursor: %s\n", len(resp.Data), scrubTerminal(resp.Cursor))
	case resp.Page == 0: // a keyset page is not numbered
		fmt.Printf("%d rows, last page\n", len(resp.Data))
	default:
		fmt.Printf("page %d/%d, %d total\n", resp.Page, resp.TotalPages, resp.Total)
	}
	return 0
}

// projectedColumns is the table's columns under --fields: each one asked
// for or present in an answered row, then what was asked for that the
// table has no column of its own for, such as created_at.
func projectedColumns(headers, keys, asked []string, rows []map[string]any) (outHeaders, outKeys []string) {
	bare := func(name string) string { return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(name), "_", "")) }
	answered := map[string]string{}
	for _, row := range rows {
		for key := range row {
			answered[bare(key)] = key
		}
	}
	for i, key := range keys {
		_, shown := answered[bare(key)]
		if shown || slices.ContainsFunc(asked, func(name string) bool { return bare(name) == bare(key) }) {
			outHeaders, outKeys = append(outHeaders, headers[i]), append(outKeys, key)
		}
	}
	for _, name := range asked {
		if key := answered[bare(name)]; key != "" && !slices.Contains(outKeys, key) {
			outHeaders, outKeys = append(outHeaders, strings.TrimSpace(name)), append(outKeys, key)
		}
	}
	return outHeaders, outKeys
}

`)
	add(use.get, `// runGetVerb is the shared get body: take the positional key, GET
// base/{key}, print the record.
func runGetVerb(cmd, base string, keys, args []string) int {
	tail, _, rest, ok := takeKey(cmd, keys, args)
	if !ok {
		return 2
	}
	fs := newFlagSet(cmd)
	g, code := parseGlobals(fs, rest)
	if g == nil {
		return code
	}
	if strayArgs(cmd, fs) {
		return 2
	}
	var out singleResponse
	if err := g.client.Do(g.ctx, http.MethodGet, base+"/"+tail, nil, &out); err != nil {
		return apiFail(err)
	}
	return printJSON(out.Data)
}

`)
	add(use.fields(), `// fieldKind is the flag type a mutation field declares.
type fieldKind int

const (
	fieldString fieldKind = iota
	fieldInt
	fieldFloat
	fieldBool
	fieldJSON
`+fileFlagConst(uploads)+`)

// mutationField describes one field flag behind create/update/patch or an
// endpoint command: the CLI flag, the JSON wire key it sets, the column a
// multipart write names it by (entities with file fields only), the flag
// type, the usage line, and (endpoints only) whether the call needs it.
// Field names are data bound at generate time (string literals), never
// identifiers.
type mutationField struct {
	flag     string
	wire     string
	column   string
	kind     fieldKind
	usage    string
	required bool
}

// fieldFlags registers one flag per field on fs and returns the func
// buildBody calls for each flag the caller set, which writes the flag's
// value under its wire key.
func fieldFlags(fs *flag.FlagSet, fields []mutationField) func(name string, body map[string]any) error {
	strVals := make([]*string, len(fields))
	intVals := make([]*int, len(fields))
	floatVals := make([]*float64, len(fields))
	boolVals := make([]*bool, len(fields))
	for i, f := range fields {
		switch f.kind {
		case fieldInt:
			intVals[i] = fs.Int(f.flag, 0, f.usage)
		case fieldFloat:
			floatVals[i] = fs.Float64(f.flag, 0, f.usage)
		case fieldBool:
			boolVals[i] = fs.Bool(f.flag, false, f.usage)
		default: // string and json-typed fields both arrive as strings
			strVals[i] = fs.String(f.flag, "", f.usage)
		}
	}
	return func(name string, body map[string]any) error {
		for i, f := range fields {
			if f.flag != name {
				continue
			}
			switch f.kind {
			case fieldInt:
				body[f.wire] = *intVals[i]
			case fieldFloat:
				body[f.wire] = *floatVals[i]
			case fieldBool:
				body[f.wire] = *boolVals[i]
			case fieldJSON:
				var v any
				if err := decodeJSON([]byte(*strVals[i]), &v); err != nil {
					return fmt.Errorf("--%s: %w", f.flag, err)
				}
				body[f.wire] = v
`+fileFlagArm(uploads)+`			default:
				body[f.wire] = *strVals[i]
			}
		}
		return nil
	}
}

`)
	add(use.mutation, `// runCreateVerb is the shared create body over the entity's field table.
func runCreateVerb(cmd, base string, fields []mutationField, args []string) int {
	return runMutationVerb(cmd, http.MethodPost, nil, base, fields, args)
}

// runUpdateVerb is the shared update body over the entity's field table.
func runUpdateVerb(cmd, base string, keys []string, fields []mutationField, args []string) int {
	return runMutationVerb(cmd, http.MethodPut, keys, base, fields, args)
}

// runPatchVerb is the shared patch body over the entity's field table.
func runPatchVerb(cmd, base string, keys []string, fields []mutationField, args []string) int {
	return runMutationVerb(cmd, http.MethodPatch, keys, base, fields, args)
}

// runMutationVerb is the shared create/update/patch body: per-field flags
// from the entity's field table OR --json, sent as a presence-faithful map
// so explicit zero values survive. keys selects the item form:
// update/patch pop the positional key first and address base/{key};
// create passes none and posts the collection itself.
func runMutationVerb(cmd, method string, keys []string, base string, fields []mutationField, args []string) int {
	path := base
	if keys != nil {
		tail, _, rest, ok := takeKey(cmd, keys, args)
		if !ok {
			return 2
		}
		path += "/" + tail
		args = rest
	}
	fs := newFlagSet(cmd)
	jsonBody := fs.String("json", "", "raw JSON body: inline, @file, or - for stdin")
	apply := fieldFlags(fs, fields)
	g, code := parseGlobals(fs, args)
	if g == nil {
		return code
	}
	if strayArgs(cmd, fs) {
		return 2
	}
	body, code := buildBody(fs, *jsonBody, apply)
	if code != 0 {
		return code
	}
	var out singleResponse
`+mutationSend(uploads)+`	return printJSON(out.Data)
}

`)
	add(use.mutation && uploads, cliUploadHelpers)
	add(use.del, `// runDeleteVerb is the shared delete body: take the positional key,
// DELETE base/{key}, confirm on stdout.
func runDeleteVerb(cmd, base string, keys, args []string) int {
	tail, id, rest, ok := takeKey(cmd, keys, args)
	if !ok {
		return 2
	}
	fs := newFlagSet(cmd)
	g, code := parseGlobals(fs, rest)
	if g == nil {
		return code
	}
	if strayArgs(cmd, fs) {
		return 2
	}
	if err := g.client.Do(g.ctx, http.MethodDelete, base+"/"+tail, nil, nil); err != nil {
		return apiFail(err)
	}
	fmt.Printf("deleted %s\n", id)
	return 0
}

`)
	add(use.transition, `// runTransitionVerb is the shared move body: take the positional key,
// POST base/{key}/transitions/{move}, print the moved record. The route
// takes no payload but requires the JSON content type (its cross-site
// gate), so the request carries an empty JSON body.
func runTransitionVerb(cmd, base, key string, keys, args []string) int {
	tail, _, rest, ok := takeKey(cmd, keys, args)
	if !ok {
		return 2
	}
	fs := newFlagSet(cmd)
	g, code := parseGlobals(fs, rest)
	if g == nil {
		return code
	}
	if strayArgs(cmd, fs) {
		return 2
	}
	var out singleResponse
	path := base + "/" + tail + "/transitions/" + url.PathEscape(key)
	if err := g.client.Do(g.ctx, http.MethodPost, path, map[string]any{}, &out); err != nil {
		return apiFail(err)
	}
	return printJSON(out.Data)
}

`)
	add(use.endpoint, `// endpointCall is one gofastr.settings.yml endpoint behind its command:
// the method, the route segments ("{name}" takes the next positional
// argument), and the flag table. query sends the flags as the query
// string; otherwise they, or --json, are the JSON body.
type endpointCall struct {
	method string
	segs   []string
	query  bool
	fields []mutationField
}

// runEndpointVerb is the shared endpoint body: fill the path values from
// the positional arguments, send the flags, print the JSON response.
func runEndpointVerb(cmd, base string, call endpointCall, args []string) int {
	var names []string
	for _, seg := range call.segs {
		if strings.HasPrefix(seg, "{") {
			names = append(names, "<"+strings.Trim(seg, "{}")+">")
		}
	}
	path := base
	for _, seg := range call.segs {
		if !strings.HasPrefix(seg, "{") {
			path += "/" + seg
			continue
		}
		if len(args) == 0 || strings.HasPrefix(args[0], "-") {
			fmt.Fprintf(os.Stderr, "usage: %s %s %s [flags]\n", binaryName, cmd, strings.Join(names, " "))
			if !askedHelp(args) {
				return 2
			}
			// --help in place of a path value: the flag parse below
			// prints the flag reference and exits 0 before any request.
			args = []string{"-h"}
			break
		}
		path += "/" + url.PathEscape(args[0])
		args = args[1:]
	}
	fs := newFlagSet(cmd)
	jsonBody := new(string)
	if !call.query {
		jsonBody = fs.String("json", "", "raw JSON body: inline, @file, or - for stdin")
	}
	apply := fieldFlags(fs, call.fields)
	g, code := parseGlobals(fs, args)
	if g == nil {
		return code
	}
	if strayArgs(cmd, fs) {
		return 2
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	anyField := false
	for _, f := range call.fields {
		if given[f.flag] {
			anyField = true
		} else if f.required && *jsonBody == "" {
			fmt.Fprintf(os.Stderr, "%s %s: --%s is required\n", binaryName, cmd, f.flag)
			return 2
		}
	}
	var body any
	switch {
	case call.query:
		values := map[string]any{}
		q := url.Values{}
		for _, f := range call.fields {
			if !given[f.flag] {
				continue
			}
			if err := apply(f.flag, values); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			q.Set(f.wire, fmt.Sprint(values[f.wire]))
		}
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
	case !anyField && *jsonBody == "":
		// Every field is optional and none was given. buildBody would
		// refuse that ("nothing to send"), which suits update but not an
		// endpoint. Send an empty JSON object rather than no body: a write
		// with no Content-Type counts as form-shaped
		// (handler.IsForgeableRequest), and a CSRF gate in front of the
		// route would demand a token for it.
		body = map[string]any{}
	default:
		b, code := buildBody(fs, *jsonBody, apply)
		if code != 0 {
			return code
		}
		body = b
	}
	var out any
	if err := g.client.Do(g.ctx, call.method, path, body, &out); err != nil {
		return apiFail(err)
	}
	return printJSON(out)
}

`)
	add(use.batchJSON, `// runBatchJSONVerb is the shared batch-create/batch-update body: send a
// --json array through the atomic _batch route wrapped into the
// {items: [...]} envelope. A rolled-back batch prints its
// {committed, results[]} envelope and exits 1.
func runBatchJSONVerb(cmd, base, method string, args []string) int {
	fs := newFlagSet(cmd)
	jsonBody := fs.String("json", "", "JSON array of items: inline, @file, or - for stdin")
	g, code := parseGlobals(fs, args)
	if g == nil {
		return code
	}
	if strayArgs(cmd, fs) {
		return 2
	}
	items, code := readJSONArrayArg(*jsonBody)
	if code != 0 {
		return code
	}
	resp, code := doBatch(g, method, base+"/_batch", map[string]any{"items": items})
	if code != 0 {
		return code
	}
	return printBatch(resp)
}

`)
	add(use.batchDel, `// runBatchDeleteVerb deletes the positional ids in one transaction. Ids
// may appear before or after flags: flag.Parse stops at the first
// positional, so the trailing ones are collected from fs.Args().
func runBatchDeleteVerb(cmd, base string, args []string) int {
	var ids []string
	for len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		ids = append(ids, args[0])
		args = args[1:]
	}
	fs := newFlagSet(cmd)
	g, code := parseGlobals(fs, args)
	if g == nil {
		return code
	}
	for _, id := range fs.Args() {
		if id != "" && id[0] == '-' {
			fmt.Fprintln(os.Stderr, binaryName+" "+cmd+": flags must precede trailing ids (got "+id+" after an id)")
			return 2
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		fmt.Fprintln(os.Stderr, "usage: "+binaryName+" "+cmd+" <id> [id...]")
		return 2
	}
	resp, code := doBatch(g, http.MethodDelete, base+"/_batch", map[string]any{"ids": ids})
	if code != 0 {
		return code
	}
	return printBatch(resp)
}

`)
	add(use.watch, cliWatchVerbSource)
	return sb.String()
}

func quoteList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(quoted, ", ")
}
