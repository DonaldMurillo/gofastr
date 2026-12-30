package analyzers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/internal/cappedbuf"
	"github.com/DonaldMurillo/gofastr/internal/childexit"
)

const (
	maxExternalStdout = 16 << 20
	maxExternalStderr = 256 << 10
)

var (
	externalAnalyzerTimeout   = 60 * time.Second
	externalAnalyzerWaitDelay = 10 * time.Second
)

type externalAnalyzerRequest struct {
	RuleID       string   `json:"rule_id"`
	Root         string   `json:"root"`
	Threshold    int      `json:"threshold"`
	IncludeTests bool     `json:"include_tests"`
	Files        []string `json:"files"`
}

type externalDiagnosticItem struct {
	File       string            `json:"file"`
	Line       int               `json:"line"`
	Column     int               `json:"column,omitempty"`
	Message    string            `json:"message"`
	Suggestion string            `json:"suggestion,omitempty"`
	Evidence   map[string]string `json:"evidence,omitempty"`
}

type externalDiagnosticEnvelope struct {
	Diagnostics []externalDiagnosticItem `json:"diagnostics"`
}

func runExternalQualityCommand(p *contracts.Pass, rule contracts.Rule, command []string, threshold int, includeTests bool, files []contracts.SourceFile) ([]contracts.Diagnostic, error) {
	if err := p.Config.CheckRuleCommand(rule.ID); err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, nil
	}
	relFiles := make([]string, len(files))
	allowed := make(map[string]bool, len(files))
	for i, f := range files {
		relFiles[i] = f.Rel
		allowed[f.Rel] = true
	}
	argv, stdin, err := prepareExternalInvocation(command, externalAnalyzerRequest{
		RuleID: rule.ID, Root: p.Root, Threshold: threshold, IncludeTests: includeTests, Files: relFiles,
	})
	if err != nil {
		return nil, err
	}
	stdout, stderr, runErr := execExternalCommand(p.Root, argv, stdin)
	if stdout.Truncated {
		return nil, fmt.Errorf("external analyzer %q output exceeded %d byte limit", argv[0], stdout.Limit)
	}
	diags, parseErr := parseExternalOutput(p.Root, allowed, rule.ID, threshold, stdout.Bytes())
	return settleExternalResult(argv[0], diags, parseErr, runErr, stdout.Bytes(), stderr.Bytes())
}

func prepareExternalInvocation(command []string, req externalAnalyzerRequest) ([]string, io.Reader, error) {
	if len(command) == 0 || command[0] == "{files}" {
		return nil, nil, fmt.Errorf("external analyzer command[0] must name an executable, not {files}")
	}
	threshStr := strconv.Itoa(req.Threshold)
	argv := make([]string, 0, len(command)+len(req.Files))
	usedFilesArg := false
	usedFilesStdin := false
	for _, part := range command {
		if part == "{files}" {
			for _, f := range req.Files {
				argv = append(argv, safeArgFile(f))
			}
			usedFilesArg = true
			continue
		}
		if part == "-files" {
			usedFilesStdin = true
		}
		part = strings.ReplaceAll(part, "{threshold}", threshStr)
		part = strings.ReplaceAll(part, "{root}", req.Root)
		argv = append(argv, part)
	}
	if usedFilesArg {
		return argv, nil, nil
	}
	if usedFilesStdin {
		return argv, strings.NewReader(strings.Join(req.Files, "\n") + "\n"), nil
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, nil, err
	}
	return argv, bytes.NewReader(body), nil
}

func safeArgFile(rel string) string {
	if strings.HasPrefix(rel, "-") {
		return "./" + rel
	}
	return rel
}

func execExternalCommand(dir string, argv []string, stdin io.Reader) (*cappedbuf.Buffer, *cappedbuf.Buffer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), externalAnalyzerTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = externalAnalyzerEnv()
	cmd.WaitDelay = externalAnalyzerWaitDelay
	cmd.Stdin = stdin
	stdout := &cappedbuf.Buffer{Limit: maxExternalStdout}
	stderr := &cappedbuf.Buffer{Limit: maxExternalStderr}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return stdout, stderr, childexit.Err(cmd.Run())
}

func settleExternalResult(bin string, diags []contracts.Diagnostic, parseErr, runErr error, stdout, stderr []byte) ([]contracts.Diagnostic, error) {
	if runErr != nil {
		if parseErr == nil && len(diags) > 0 && exitStatus(runErr) == 1 {
			return diags, nil
		}
		detail := scrubbedOutputTail(stderr, stdout)
		if detail != "" {
			return nil, fmt.Errorf("external analyzer %q failed: %w: %s", bin, runErr, detail)
		}
		return nil, fmt.Errorf("external analyzer %q failed: %w", bin, runErr)
	}
	if parseErr != nil {
		return nil, fmt.Errorf("external analyzer %q output: %w", bin, parseErr)
	}
	return diags, nil
}

func exitStatus(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func scrubbedOutputTail(stderr, stdout []byte) string {
	raw := strings.TrimSpace(string(stderr))
	if raw == "" {
		raw = strings.TrimSpace(string(stdout))
	}
	if len(raw) > 512 {
		raw = raw[len(raw)-512:]
	}
	return textsafe.ScrubTerminal(raw)
}

func parseExternalOutput(root string, allowed map[string]bool, ruleID string, threshold int, data []byte) ([]contracts.Diagnostic, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return parseExternalJSON(root, allowed, ruleID, trimmed)
	}
	return parseExternalText(root, allowed, ruleID, threshold, string(trimmed))
}

func parseExternalJSON(root string, allowed map[string]bool, ruleID string, raw []byte) ([]contracts.Diagnostic, error) {
	items, err := decodeExternalJSONItems(raw)
	if err != nil {
		return nil, err
	}
	var out []contracts.Diagnostic
	for _, item := range items {
		d, ok := externalItemToDiag(root, allowed, ruleID, item)
		if ok {
			out = append(out, d)
		}
	}
	return out, nil
}

func decodeExternalJSONItems(raw []byte) ([]externalDiagnosticItem, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if raw[0] == '[' {
		var items []externalDiagnosticItem
		if err := dec.Decode(&items); err != nil {
			return nil, err
		}
		return items, expectJSONEOF(dec)
	}
	var env externalDiagnosticEnvelope
	if err := dec.Decode(&env); err != nil {
		return nil, err
	}
	if err := expectJSONEOF(dec); err != nil {
		return nil, err
	}
	if env.Diagnostics == nil {
		return nil, fmt.Errorf(`JSON object must contain a "diagnostics" array`)
	}
	return env.Diagnostics, nil
}

func expectJSONEOF(dec *json.Decoder) error {
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("unexpected trailing JSON content")
	}
	return nil
}

func externalItemToDiag(root string, allowed map[string]bool, ruleID string, item externalDiagnosticItem) (contracts.Diagnostic, bool) {
	rel, ok := normalizeExternalFile(root, allowed, item.File)
	if !ok {
		return contracts.Diagnostic{}, false
	}
	line := item.Line
	if line < 1 {
		line = 1
	}
	msg := textsafe.ScrubTerminal(strings.TrimSpace(item.Message))
	if msg == "" {
		msg = "reported by external analyzer"
	}
	return contracts.Diagnostic{
		RuleID:     ruleID,
		File:       rel,
		Line:       line,
		Column:     max(0, item.Column),
		Message:    msg,
		Suggestion: textsafe.ScrubTerminal(strings.TrimSpace(item.Suggestion)),
		Evidence:   scrubEvidenceMap(item.Evidence),
	}, true
}

func scrubEvidenceMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		sk := textsafe.ScrubTerminal(strings.TrimSpace(k))
		if sk != "" {
			out[sk] = textsafe.ScrubTerminal(strings.TrimSpace(v))
		}
	}
	return out
}

func parseExternalText(root string, allowed map[string]bool, ruleID string, threshold int, text string) ([]contracts.Diagnostic, error) {
	lines := strings.Split(text, "\n")
	if ds := parseDuplBlockOutput(root, allowed, ruleID, lines); len(ds) > 0 {
		return ds, nil
	}
	var out []contracts.Diagnostic
	var unrecognized string
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "Found total ") {
			continue
		}
		if d, ok := parseExternalTextLine(root, allowed, ruleID, threshold, line); ok {
			out = append(out, d)
			continue
		}
		if unrecognized == "" {
			unrecognized = textsafe.ScrubTerminal(line)
		}
	}
	if len(out) == 0 && unrecognized != "" {
		return nil, fmt.Errorf("unrecognized output format (first line: %q)", unrecognized)
	}
	return out, nil
}

func parseExternalTextLine(root string, allowed map[string]bool, ruleID string, threshold int, line string) (contracts.Diagnostic, bool) {
	if d, ok := parseDuplPlumbingLine(root, allowed, ruleID, line); ok {
		return d, true
	}
	if d, ok := parseCognitLine(root, allowed, ruleID, threshold, line); ok {
		return d, true
	}
	return parseColonDiagLine(root, allowed, ruleID, line)
}

// parseCognitLine parses gocognit / gocyclo lines:
// `<score> <pkg> <func> <file>:<line>[:<col>]`.
func parseCognitLine(root string, allowed map[string]bool, ruleID string, threshold int, line string) (contracts.Diagnostic, bool) {
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return contracts.Diagnostic{}, false
	}
	score, err := strconv.Atoi(fields[0])
	if err != nil || score < 0 {
		return contracts.Diagnostic{}, false
	}
	rel, ln, col, ok := parseFileLineCol(root, allowed, fields[len(fields)-1])
	if !ok {
		return contracts.Diagnostic{}, false
	}
	fn := textsafe.ScrubTerminal(strings.Join(fields[2:len(fields)-1], " "))
	return contracts.Diagnostic{
		RuleID:  ruleID,
		File:    rel,
		Line:    ln,
		Column:  col,
		Message: fmt.Sprintf("function %s has complexity %d (max %d)", fn, score, threshold),
		Evidence: map[string]string{
			"function":   fn,
			"complexity": strconv.Itoa(score),
			"max":        strconv.Itoa(threshold),
		},
	}, true
}

// parseDuplPlumbingLine parses `dupl -plumbing` lines:
// `<file>:<start>-<end> duplicate of <file2>:<start2>-<end2>`.
func parseDuplPlumbingLine(root string, allowed map[string]bool, ruleID, line string) (contracts.Diagnostic, bool) {
	left, right, ok := strings.Cut(line, " duplicate of ")
	if !ok {
		return contracts.Diagnostic{}, false
	}
	rel, start, end, ok := parseFileLineRange(root, allowed, left, "-")
	if !ok {
		return contracts.Diagnostic{}, false
	}
	peerRel, peerStart, peerEnd, ok := parseFileLineRange(root, allowed, right, "-")
	if !ok {
		return contracts.Diagnostic{}, false
	}
	peer := fmt.Sprintf("%s:%d-%d", peerRel, peerStart, peerEnd)
	return contracts.Diagnostic{
		RuleID:  ruleID,
		File:    rel,
		Line:    start,
		Message: fmt.Sprintf("duplicate code block (lines %d-%d) matches %s", start, end, peer),
		Evidence: map[string]string{
			"lines":   fmt.Sprintf("%d-%d", start, end),
			"matches": peer,
		},
	}, true
}

// parseDuplBlockOutput parses default `dupl` output:
//
//	found N clones:
//	  fileA.go:10,28
//	  fileB.go:40,58
func parseDuplBlockOutput(root string, allowed map[string]bool, ruleID string, lines []string) []contracts.Diagnostic {
	var groups [][]cloneSite
	var cur []cloneSite
	inGroup := false
	flush := func() {
		if len(cur) >= 2 {
			groups = append(groups, cur)
		}
		cur = nil
	}
	for _, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "found ") && strings.HasSuffix(trimmed, " clones:") {
			flush()
			inGroup = true
			continue
		}
		if !inGroup || !strings.HasPrefix(raw, "  ") {
			continue
		}
		if rel, start, end, ok := parseFileLineRange(root, allowed, trimmed, ","); ok {
			cur = append(cur, cloneSite{file: rel, startLine: start, endLine: end})
		}
	}
	flush()
	return duplBlockDiagnostics(ruleID, groups)
}

func duplBlockDiagnostics(ruleID string, groups [][]cloneSite) []contracts.Diagnostic {
	var out []contracts.Diagnostic
	for _, sites := range groups {
		sortSites(sites)
		for i, s := range sites {
			others := otherSiteLabels(sites, i)
			out = append(out, contracts.Diagnostic{
				RuleID:  ruleID,
				File:    s.file,
				Line:    s.startLine,
				Message: fmt.Sprintf("duplicate code block (lines %d-%d) matches %s", s.startLine, s.endLine, formatPeerSummary(others)),
				Evidence: map[string]string{
					"lines":   fmt.Sprintf("%d-%d", s.startLine, s.endLine),
					"matches": strings.Join(others, ", "),
				},
			})
		}
	}
	return out
}

// parseColonDiagLine parses standard `<file>:<line>[:<col>]: <message>` lines.
func parseColonDiagLine(root string, allowed map[string]bool, ruleID, line string) (contracts.Diagnostic, bool) {
	loc, msg, ok := strings.Cut(line, ": ")
	if !ok {
		return contracts.Diagnostic{}, false
	}
	rel, ln, col, ok := parseFileLineCol(root, allowed, loc)
	if !ok {
		return contracts.Diagnostic{}, false
	}
	return contracts.Diagnostic{
		RuleID:  ruleID,
		File:    rel,
		Line:    ln,
		Column:  col,
		Message: textsafe.ScrubTerminal(strings.TrimSpace(msg)),
	}, true
}

func parseFileLineCol(root string, allowed map[string]bool, loc string) (rel string, line, col int, ok bool) {
	parts := strings.Split(loc, ":")
	if len(parts) < 2 {
		return "", 0, 0, false
	}
	n := len(parts)
	last, err := strconv.Atoi(parts[n-1])
	if err != nil || last < 1 {
		return "", 0, 0, false
	}
	if n >= 3 {
		if prev, pErr := strconv.Atoi(parts[n-2]); pErr == nil && prev >= 1 {
			filePart := strings.Join(parts[:n-2], ":")
			rel, ok = normalizeExternalFile(root, allowed, filePart)
			return rel, prev, last, ok
		}
	}
	filePart := strings.Join(parts[:n-1], ":")
	rel, ok = normalizeExternalFile(root, allowed, filePart)
	return rel, last, 0, ok
}

func parseFileLineRange(root string, allowed map[string]bool, loc, sep string) (rel string, start, end int, ok bool) {
	idx := strings.LastIndexByte(loc, ':')
	if idx <= 0 {
		return "", 0, 0, false
	}
	filePart, rangePart := loc[:idx], loc[idx+1:]
	a, b, found := strings.Cut(rangePart, sep)
	if !found {
		return "", 0, 0, false
	}
	start, errA := strconv.Atoi(a)
	end, errB := strconv.Atoi(b)
	if errA != nil || errB != nil || start < 1 || end < start {
		return "", 0, 0, false
	}
	rel, ok = normalizeExternalFile(root, allowed, filePart)
	return rel, start, end, ok
}

func normalizeExternalFile(root string, allowed map[string]bool, raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || textsafe.ScrubTerminal(s) != s {
		return "", false
	}
	if rel, ok := relativizeExternalPath(root, s); ok {
		s = rel
	} else if filepath.IsAbs(s) || hasWindowsDrivePrefix(s) {
		return "", false
	}
	clean := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(s, "\\", "/")))
	clean = strings.TrimPrefix(clean, "./")
	if clean == "" || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") || hasWindowsDrivePrefix(clean) {
		return "", false
	}
	if len(allowed) > 0 && !allowed[clean] {
		return "", false
	}
	return clean, true
}

func relativizeExternalPath(root, s string) (string, bool) {
	if !filepath.IsAbs(s) {
		return "", false
	}
	if rel, err := filepath.Rel(root, s); err == nil && !strings.HasPrefix(rel, "..") && rel != ".." {
		return rel, true
	}
	if resolved, err := filepath.EvalSymlinks(s); err == nil {
		if rel, err := filepath.Rel(root, resolved); err == nil && !strings.HasPrefix(rel, "..") && rel != ".." {
			return rel, true
		}
	}
	return "", false
}

func hasWindowsDrivePrefix(s string) bool {
	return len(s) >= 2 && s[1] == ':' && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z'))
}

var externalEnvAllowlist = map[string]bool{
	"PATH": true, "HOME": true, "TMPDIR": true, "TMP": true, "TEMP": true,
	"USER": true, "LOGNAME": true, "SHELL": true, "LANG": true, "LC_ALL": true,
	"LC_CTYPE": true, "TERM": true, "XDG_CACHE_HOME": true, "XDG_CONFIG_HOME": true,
	"GOROOT": true, "GOPATH": true, "GOBIN": true, "GOCACHE": true,
	"GOMODCACHE": true, "GOTMPDIR": true, "GOFLAGS": true, "GOPROXY": true,
	"GOPRIVATE": true, "GONOPROXY": true, "GONOSUMDB": true, "GOSUMDB": true,
	"GONOSUMCHECK": true, "GOOS": true, "GOARCH": true, "GOARM": true,
	"GOAMD64": true, "GOEXPERIMENT": true, "GOTOOLCHAIN": true, "GOWORK": true,
	"GOENV": true, "GODEBUG": true, "CGO_ENABLED": true, "CC": true, "CXX": true,
}

var externalEnvAllowlistWindows = map[string]bool{
	"SYSTEMROOT": true, "SYSTEMDRIVE": true, "WINDIR": true, "PATHEXT": true,
	"COMSPEC": true, "USERPROFILE": true, "APPDATA": true, "LOCALAPPDATA": true,
	"PROCESSOR_ARCHITECTURE": true, "NUMBER_OF_PROCESSORS": true,
}

func externalAnalyzerEnv() []string {
	out := []string{}
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if externalEnvAllowed(key) {
			out = append(out, entry)
		}
	}
	return out
}

func externalEnvAllowed(key string) bool {
	if runtime.GOOS == "windows" {
		upper := strings.ToUpper(key)
		return externalEnvAllowlist[upper] || externalEnvAllowlistWindows[upper]
	}
	return externalEnvAllowlist[key]
}
