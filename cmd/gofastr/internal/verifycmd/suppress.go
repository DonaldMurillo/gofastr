package verifycmd

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/settingslock"
)

const maxAllowSettingsBytes = 4 << 20

func (v *verifyRun) suppressSettingsPath() string {
	if v.opts.configPath != "" {
		return v.opts.configPath
	}
	if v.cfg != nil && v.cfg.Path != "" {
		return v.cfg.Path
	}
	return filepath.Join(v.pass.Root, settings.FileName)
}

func (v *verifyRun) writeSuppressions() (int, error) {
	if len(v.report.Errors) > 0 {
		return 0, fmt.Errorf("cannot record suppressions while analyzer errors occurred: %s", strings.Join(v.report.Errors, "; "))
	}
	matched := v.selectSuppressDiagnostics()
	if len(matched) == 0 {
		return 0, fmt.Errorf("no matching findings to suppress")
	}
	target := v.suppressSettingsPath()
	settingsDir := filepath.Dir(target)
	entries := make([]contracts.AllowEntry, 0, len(matched))
	seen := map[string]bool{}
	for _, d := range matched {
		entry, err := allowEntryFromDiagnostic(v.pass, d, v.opts.reason, v.opts.match)
		if err != nil {
			return 0, err
		}
		entry, err = rebaseAllowEntry(entry, v.pass.Root, settingsDir)
		if err != nil {
			return 0, err
		}
		if k := entry.Key(); !seen[k] {
			seen[k] = true
			entries = append(entries, entry)
		}
	}
	added, err := appendAllowEntries(target, entries)
	if err != nil {
		return 0, err
	}
	return v.reportSuppressResult(target, added, entries)
}

func (v *verifyRun) selectSuppressDiagnostics() []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, d := range v.report.Diagnostics {
		if v.matchesSuppressFilters(d) {
			out = append(out, d)
		}
	}
	return out
}

func (v *verifyRun) matchesSuppressFilters(d contracts.Diagnostic) bool {
	if len(v.opts.files) > 0 && !suppressFilesMatch(v.opts.files, d) {
		return false
	}
	if len(v.opts.functions) > 0 && !suppressFunctionsMatch(v.opts.functions, v.pass, d) {
		return false
	}
	if v.opts.match != "" && !strings.Contains(d.Message, v.opts.match) {
		return false
	}
	return true
}

func suppressFilesMatch(patterns []string, d contracts.Diagnostic) bool {
	for _, f := range contracts.DiagnosticGroupFiles(d) {
		for _, pat := range patterns {
			if contracts.MatchPath(pat, f) {
				return true
			}
		}
	}
	return false
}

func suppressFunctionsMatch(patterns []string, p *contracts.Pass, d contracts.Diagnostic) bool {
	for _, fn := range contracts.DiagnosticGroupFunctions(p, d) {
		for _, pat := range patterns {
			if contracts.MatchFuncName(pat, fn) {
				return true
			}
		}
	}
	return false
}

func (v *verifyRun) reportSuppressResult(target string, added int, entries []contracts.AllowEntry) (int, error) {
	if !v.opts.json {
		if added == 0 {
			cli.Info("matching suppression(s) already recorded in %s", target)
			return 0, nil
		}
		cli.Success("recorded %d suppression(s) under contracts.allow in %s", added, target)
		return 0, nil
	}
	if err := cli.EmitJSON(map[string]any{
		"settingsFile": target,
		"added":        added,
		"entries":      entries,
		"notices":      v.notices,
	}); err != nil {
		cli.Fail("write JSON: %v", err)
		return 2, nil
	}
	return 0, nil
}

// allowEntryFromDiagnostic builds a line-number-independent AllowEntry that
// suppresses d without matching unrelated findings. Root-level single-segment
// paths are root-anchored with a leading `/` so they do not match same-named
// files in subdirectories.
func allowEntryFromDiagnostic(p *contracts.Pass, d contracts.Diagnostic, reason, matchOverride string) (contracts.AllowEntry, error) {
	if d.Unwaivable {
		return contracts.AllowEntry{}, fmt.Errorf("%s at %s is unwaivable and cannot be suppressed", d.RuleID, d.Location())
	}
	rule, ok := contracts.LookupRule(d.RuleID)
	if !ok {
		return contracts.AllowEntry{}, fmt.Errorf("unknown rule %q", d.RuleID)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return contracts.AllowEntry{}, fmt.Errorf("suppression reason must not be empty")
	}
	entry := contracts.AllowEntry{Rule: rule.ID, Reason: reason}
	switch rule.ID {
	case contracts.RuleCognitiveComplexity:
		entry.File = anchorAllowFile(d.File)
		if fn := contracts.DiagnosticFuncName(p, d); fn != "" {
			entry.Function = fn
			if s := strings.TrimSpace(matchOverride); s != "" {
				entry.Match = s
			}
		} else {
			entry.Match = pickAllowMatch(d.Message, matchOverride)
		}
	case contracts.RuleDuplicateCode:
		populateDuplicateAllowEntry(&entry, p, d, matchOverride)
	default:
		entry.File = anchorAllowFile(d.File)
		if fn := contracts.DiagnosticFuncName(p, d); fn != "" {
			entry.Function = fn
		}
		entry.Match = pickAllowMatch(d.Message, matchOverride)
	}
	if err := entry.Validate(); err != nil {
		return contracts.AllowEntry{}, err
	}
	return entry, nil
}

// rebaseAllowEntry rewrites entry's file selectors from subRoot-relative paths
// to settingsDir-relative paths when writing into an ancestor settings file.
func rebaseAllowEntry(entry contracts.AllowEntry, subRoot, settingsDir string) (contracts.AllowEntry, error) {
	absSub, err := filepath.Abs(subRoot)
	if err != nil {
		return contracts.AllowEntry{}, err
	}
	absSet, err := filepath.Abs(settingsDir)
	if err != nil {
		return contracts.AllowEntry{}, err
	}
	if resolved, rErr := filepath.EvalSymlinks(absSub); rErr == nil {
		absSub = resolved
	}
	if resolved, rErr := filepath.EvalSymlinks(absSet); rErr == nil {
		absSet = resolved
	}
	prefix, err := filepath.Rel(absSet, absSub)
	if err != nil || prefix == ".." || strings.HasPrefix(prefix, ".."+string(filepath.Separator)) {
		return contracts.AllowEntry{}, fmt.Errorf("cannot record %s-relative paths in %s: pass --config inside the project root", absSub, absSet)
	}
	prefix = filepath.ToSlash(prefix)
	if prefix == "." || prefix == "" {
		return entry, nil
	}
	if entry.File != "" {
		entry.File = rebaseAllowPath(prefix, entry.File)
	}
	if len(entry.Files) > 0 {
		rebased := make([]string, len(entry.Files))
		for i, f := range entry.Files {
			rebased[i] = rebaseAllowPath(prefix, f)
		}
		entry.Files = rebased
	}
	return entry, nil
}

func rebaseAllowPath(prefix, p string) string {
	trimmed := strings.TrimPrefix(strings.TrimPrefix(filepath.ToSlash(p), "/"), "./")
	return prefix + "/" + trimmed
}

func anchorAllowFile(rel string) string {
	clean := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(rel)), "./")
	if clean == "" {
		return ""
	}
	if !strings.Contains(clean, "/") {
		return "/" + clean
	}
	return clean
}

func populateDuplicateAllowEntry(entry *contracts.AllowEntry, p *contracts.Pass, d contracts.Diagnostic, matchOverride string) {
	files := contracts.DiagnosticGroupFiles(d)
	if len(files) > 0 {
		anchored := make([]string, len(files))
		for i, f := range files {
			anchored[i] = anchorAllowFile(f)
		}
		entry.Files = anchored
	} else {
		entry.File = anchorAllowFile(d.File)
	}
	if fns := contracts.DiagnosticGroupFunctions(p, d); len(fns) > 0 && allSitesHaveFuncs(p, d) {
		entry.Functions = fns
	}
	if s := strings.TrimSpace(matchOverride); s != "" {
		entry.Match = s
	}
}

func allSitesHaveFuncs(p *contracts.Pass, d contracts.Diagnostic) bool {
	if contracts.DiagnosticFuncName(p, d) == "" {
		return false
	}
	for _, peer := range contracts.DiagnosticPeerSites(d) {
		if peer.Line <= 0 || contracts.EnclosingFuncName(p, peer.File, peer.Line) == "" {
			return false
		}
	}
	return true
}

func pickAllowMatch(msg, override string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	return strings.TrimSpace(msg)
}

// appendAllowEntries appends new deduplicated entries under `contracts.allow`
// in the settings file at path, creating the file with mode 0600 when absent
// and preserving the existing file's mode, comments, line endings, and other
// sections when present.
func appendAllowEntries(path string, entries []contracts.AllowEntry) (int, error) {
	if len(entries) == 0 {
		return 0, nil
	}
	normalized, err := normalizeAllowBatch(entries)
	if err != nil {
		return 0, err
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return 0, fmt.Errorf("create %s: %w", dir, err)
		}
	}
	lock, err := settingslock.Acquire(path)
	if err != nil {
		return 0, err
	}
	defer lock.Close()

	mode, err := inspectAllowTarget(path)
	if err != nil {
		return 0, err
	}
	existing, hasBOM, existingKeys, err := readExistingAllowKeys(path)
	if err != nil {
		return 0, err
	}
	toAdd := filterNewAllowEntries(normalized, existingKeys)
	if len(toAdd) == 0 {
		return 0, nil
	}
	updated, err := spliceAllowEntries(existing, toAdd)
	if err != nil {
		return 0, err
	}
	if hasBOM {
		updated = bom.UTF8 + updated
	}
	if err := verifyUpdatedAllowSettings(path, []byte(updated), toAdd); err != nil {
		return 0, err
	}
	if _, err := atomicfile.WriteFileNoFollow(path, []byte(updated), atomicfile.Mode(mode)); err != nil {
		return 0, fmt.Errorf("write %s: %w", path, err)
	}
	return len(toAdd), nil
}

func inspectAllowTarget(path string) (os.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0o600, nil
		}
		return 0, fmt.Errorf("stat %s: %w", path, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return 0, fmt.Errorf("%s is a symlink: gofastr writes contracts.allow into the file itself, so put the file there instead of the link", path)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > maxAllowSettingsBytes {
		return 0, fmt.Errorf("%s exceeds %d byte settings limit", path, maxAllowSettingsBytes)
	}
	return info.Mode().Perm(), nil
}

func normalizeAllowBatch(entries []contracts.AllowEntry) ([]contracts.AllowEntry, error) {
	seen := map[string]bool{}
	out := make([]contracts.AllowEntry, 0, len(entries))
	for _, e := range entries {
		if err := e.Validate(); err != nil {
			return nil, err
		}
		k := e.Key()
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, e)
	}
	return out, nil
}

func readExistingAllowKeys(path string) (doc string, hasBOM bool, keys map[string]bool, err error) {
	keys = map[string]bool{}
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return "", false, keys, nil
		}
		return "", false, nil, fmt.Errorf("read %s: %w", path, readErr)
	}
	f, err := settings.Parse(path, data)
	if err != nil {
		return "", false, nil, err
	}
	cfg, err := contracts.ConfigFromSettings(f)
	if err != nil {
		return "", false, nil, err
	}
	for _, e := range cfg.Allow {
		keys[e.Key()] = true
	}
	doc, hasBOM = strings.CutPrefix(string(data), bom.UTF8)
	return doc, hasBOM, keys, nil
}

func filterNewAllowEntries(entries []contracts.AllowEntry, existing map[string]bool) []contracts.AllowEntry {
	var out []contracts.AllowEntry
	for _, e := range entries {
		if !existing[e.Key()] {
			out = append(out, e)
		}
	}
	return out
}

func verifyUpdatedAllowSettings(path string, data []byte, added []contracts.AllowEntry) error {
	f, err := settings.Parse(path, data)
	if err != nil {
		return fmt.Errorf("validate updated %s: %w", path, err)
	}
	cfg, err := contracts.ConfigFromSettings(f)
	if err != nil {
		return fmt.Errorf("validate updated %s: %w", path, err)
	}
	got := map[string]bool{}
	for _, e := range cfg.Allow {
		got[e.Key()] = true
	}
	for _, e := range added {
		if !got[e.Key()] {
			return fmt.Errorf("validate updated %s: could not append contracts.allow entry for %s", path, e.Rule)
		}
	}
	return nil
}

func spliceAllowEntries(doc string, entries []contracts.AllowEntry) (string, error) {
	nl := detectLineEnding(doc)
	if strings.TrimSpace(doc) == "" {
		return applyLineEnding("version: 1\ncontracts:\n  allow:\n"+formatAllowItems(entries, "    "), nl), nil
	}
	lines := splitSettingsLines(doc)
	cStart, cEnd := findTopLevelSection(lines, "contracts")
	if cStart < 0 {
		var b strings.Builder
		b.WriteString(doc)
		if !strings.HasSuffix(doc, "\n") && !strings.HasSuffix(doc, "\r") {
			b.WriteString(nl)
		}
		b.WriteString(applyLineEnding("\ncontracts:\n  allow:\n"+formatAllowItems(entries, "    "), nl))
		return b.String(), nil
	}
	childIndent := detectSectionChildIndent(lines, cStart, cEnd)
	aLine, aEnd, itemIndent, inlineEmpty := findAllowSubBlock(lines, cStart, cEnd, childIndent)
	if aLine >= 0 {
		return insertIntoExistingAllow(lines, aLine, aEnd, itemIndent, inlineEmpty, entries, nl), nil
	}
	insertAt := trimTrailingBlankLines(lines, cStart+1, cEnd)
	block := applyLineEnding(childIndent+"allow:\n"+formatAllowItems(entries, childIndent+"  "), nl)
	return insertLineBlock(lines, insertAt, block, nl), nil
}

func detectLineEnding(doc string) string {
	if strings.Contains(doc, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func applyLineEnding(s, nl string) string {
	if nl == "\n" {
		return s
	}
	return strings.ReplaceAll(s, "\n", nl)
}

func splitSettingsLines(doc string) []string {
	var out []string
	start := 0
	for i := 0; i < len(doc); i++ {
		if doc[i] == '\r' && i+1 < len(doc) && doc[i+1] == '\n' {
			out = append(out, doc[start:i+2])
			i++
			start = i + 1
		} else if doc[i] == '\n' || doc[i] == '\r' {
			out = append(out, doc[start:i+1])
			start = i + 1
		}
	}
	if start < len(doc) {
		out = append(out, doc[start:])
	}
	return out
}

func stripInlineComment(s string) string {
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func insertIntoExistingAllow(lines []string, aLine, aEnd int, itemIndent string, inlineEmpty bool, entries []contracts.AllowEntry, nl string) string {
	if inlineEmpty {
		lines = slicesClone(lines)
		lines[aLine] = leadingSpaces(lines[aLine]) + "allow:" + nl
		aEnd = aLine + 1
	}
	insertAt := trimTrailingBlankLines(lines, aLine+1, aEnd)
	return insertLineBlock(lines, insertAt, applyLineEnding(formatAllowItems(entries, itemIndent), nl), nl)
}

func slicesClone(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func insertLineBlock(lines []string, idx int, block, nl string) string {
	var b strings.Builder
	for i := 0; i < idx && i < len(lines); i++ {
		b.WriteString(lines[i])
	}
	if idx > 0 && idx <= len(lines) && !strings.HasSuffix(lines[idx-1], "\n") && !strings.HasSuffix(lines[idx-1], "\r") {
		b.WriteString(nl)
	}
	b.WriteString(block)
	for i := idx; i < len(lines); i++ {
		b.WriteString(lines[i])
	}
	return b.String()
}

func findTopLevelSection(lines []string, name string) (start, end int) {
	prefix := name + ":"
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r\n")
		if len(trimmed) == 0 || trimmed[0] == ' ' || trimmed[0] == '\t' || trimmed[0] == '#' {
			continue
		}
		if matchesYAMLKey(trimmed, prefix) {
			end = len(lines)
			for j := i + 1; j < len(lines); j++ {
				t := strings.TrimRight(lines[j], "\r\n")
				if len(t) > 0 && t[0] != ' ' && t[0] != '\t' && t[0] != '#' {
					end = j
					break
				}
			}
			return i, end
		}
	}
	return -1, -1
}

func matchesYAMLKey(trimmed, prefix string) bool {
	if !strings.HasPrefix(trimmed, prefix) {
		return false
	}
	rest := trimmed[len(prefix):]
	return rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '#'
}

func detectSectionChildIndent(lines []string, start, end int) string {
	for i := start + 1; i < end; i++ {
		t := strings.TrimSpace(lines[i])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if ind := leadingSpaces(lines[i]); ind != "" {
			return ind
		}
	}
	return "  "
}

func findAllowSubBlock(lines []string, cStart, cEnd int, childIndent string) (lineIdx, endIdx int, itemIndent string, inlineEmpty bool) {
	keyPrefix := childIndent + "allow:"
	for i := cStart + 1; i < cEnd; i++ {
		raw := strings.TrimRight(lines[i], "\r\n")
		if !matchesYAMLKey(raw, keyPrefix) {
			continue
		}
		rest := stripInlineComment(strings.TrimPrefix(raw, keyPrefix))
		if rest == "[]" {
			return i, i + 1, childIndent + "  ", true
		}
		if rest != "" {
			continue
		}
		end, indent := allowBlockBounds(lines, i, cEnd, len(childIndent))
		return i, end, indent, false
	}
	return -1, -1, "", false
}

func allowBlockBounds(lines []string, aLine, cEnd, parentIndent int) (end int, itemIndent string) {
	itemIndent = strings.Repeat(" ", parentIndent+2)
	end = cEnd
	foundItem := false
	for j := aLine + 1; j < cEnd; j++ {
		t := strings.TrimSpace(lines[j])
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		ind := len(leadingSpaces(lines[j]))
		if ind < parentIndent || (ind == parentIndent && !strings.HasPrefix(t, "-")) {
			end = j
			break
		}
		if !foundItem && strings.HasPrefix(t, "-") {
			itemIndent = leadingSpaces(lines[j])
			foundItem = true
		}
	}
	return end, itemIndent
}

func trimTrailingBlankLines(lines []string, minIdx, end int) int {
	i := end
	for i > minIdx && strings.TrimSpace(lines[i-1]) == "" {
		i--
	}
	return i
}

func leadingSpaces(line string) string {
	n := 0
	for n < len(line) && line[n] == ' ' {
		n++
	}
	return line[:n]
}

func formatAllowItems(entries []contracts.AllowEntry, indent string) string {
	var b strings.Builder
	for _, e := range entries {
		formatAllowItem(&b, e, indent)
	}
	return b.String()
}

func formatAllowItem(b *strings.Builder, e contracts.AllowEntry, indent string) {
	sub := indent + "  "
	fmt.Fprintf(b, "%s- rule: %s\n", indent, e.Rule)
	writeYAMLString(b, sub, "file", e.File)
	writeYAMLStringList(b, sub, "files", e.Files)
	writeYAMLString(b, sub, "function", e.Function)
	writeYAMLStringList(b, sub, "functions", e.Functions)
	writeYAMLString(b, sub, "match", e.Match)
	fmt.Fprintf(b, "%sreason: %s\n", sub, strconv.Quote(e.Reason))
}

func writeYAMLString(b *strings.Builder, indent, key, value string) {
	if value != "" {
		fmt.Fprintf(b, "%s%s: %s\n", indent, key, strconv.Quote(value))
	}
}

func writeYAMLStringList(b *strings.Builder, indent, key string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "%s%s:\n", indent, key)
	for _, item := range items {
		fmt.Fprintf(b, "%s  - %s\n", indent, strconv.Quote(item))
	}
}
