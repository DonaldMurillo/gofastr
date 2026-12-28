// Package secrets loads provider API keys from a repository's .harness-secrets/env file into unset env vars.
package secrets

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// ApprovalsFile is the name of the file, in the harness config directory, that remembers approved repositories and keys.
const (
	// ApprovalsFile is the name of the file, in the harness config directory, that remembers approved repositories and keys.
	ApprovalsFile       = "repo-secrets.json"
	maxSecretsFileBytes = 1 << 20
)

var (
	secretsRelPath = filepath.Join(".harness-secrets", "env")
	// ErrInvalid reports a malformed secrets file.
	ErrInvalid = errors.New("secrets: invalid file format")
	// ErrRefused is returned when nothing approved the keys the file would supply; none are set.
	ErrRefused = errors.New("secrets: repository-supplied provider keys not approved")
)

type (
	// Request is what a consent prompt shows: the secrets file, its repository and the sorted key names it would set.
	Request struct {
		Path, Dir string
		Keys      []string
	}
	// Ask decides a Request; true approves and remembers it. A nil Ask means nobody can be asked.
	Ask func(Request) (approve bool, err error)
	// Result says what LoadWithConsent did: Applied when keys were set, Remembered when an earlier approval allowed it.
	Result struct {
		Request
		Applied, Remembered bool
	}
	pair     struct{ key, val string }
	approval struct {
		Dir  string   `json:"dir"`
		Keys []string `json:"keys"`
	}
	approvalList struct {
		Approvals []approval `json:"approvals"`
	}
)

// LoadRepo / LoadFrom / LoadWithConsent load repository .harness-secrets/env files into unset env vars.
func LoadRepo() (string, error) {
	start, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return LoadFrom(start)
}

// LoadFrom walks up from dir to the repository root for .harness-secrets/env, loads it, and returns its path, or "" when there is none.
func LoadFrom(dir string) (string, error) {
	_, path, pending, found, err := findAndReadPending(dir)
	if !found || err != nil {
		return path, err
	}
	return path, apply(pending)
}

// LoadWithConsent sets the keys .harness-secrets/env above dir would supply only when an approval in approvalsPath covers them,
// allow is true, or ask approves (and is remembered); otherwise it returns ErrRefused.
func LoadWithConsent(dir, approvalsPath string, allow bool, ask Ask) (Result, error) {
	repoDir, path, pending, found, err := findAndReadPending(dir)
	if !found || err != nil || len(pending) == 0 {
		return Result{}, err
	}
	keys := make([]string, len(pending))
	for i, p := range pending {
		keys[i] = p.key
	}
	slices.Sort(keys)
	res := Result{Request: Request{Path: path, Dir: canonicalRepoDir(repoDir), Keys: slices.Compact(keys)}}
	approvals, err := readApprovals(approvalsPath)
	if err != nil {
		return res, err
	}
	if err := decideConsent(&res, approvals, approvalsPath, allow, ask); err != nil {
		return res, err
	}
	err = apply(pending)
	res.Applied = err == nil
	return res, err
}
func decideConsent(res *Result, approvals approvalList, approvalsPath string, allow bool, ask Ask) error {
	if approvals.covers(res.Request) {
		res.Remembered = true
		return nil
	}
	if allow {
		return nil
	}
	if ask == nil {
		return ErrRefused
	}
	approve, err := ask(res.Request)
	if err != nil || !approve {
		return cmp.Or(err, ErrRefused)
	}
	return approvals.remember(approvalsPath, res.Request)
}
func findAndReadPending(start string) (string, string, []pair, bool, error) {
	for dir := start; ; dir = filepath.Dir(dir) {
		if p, ok, rerr := openRootSecrets(dir); ok {
			return dir, filepath.Join(dir, secretsRelPath), p, true, rerr
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); filepath.Dir(dir) == dir || err == nil {
			return "", "", nil, false, nil
		}
	}
}
func openRootSecrets(dir string) ([]pair, bool, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, false, nil
	}
	defer root.Close()
	if info, err := root.Stat(secretsRelPath); err != nil || !info.Mode().IsRegular() {
		return nil, false, nil
	}
	path := filepath.Join(dir, secretsRelPath)
	f, err := root.Open(secretsRelPath)
	if err != nil {
		return nil, true, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, true, cmp.Or(err, fmt.Errorf("secrets: %s: not a regular file", path))
	}
	p, err := readPending(f, path)
	return p, true, err
}
func apply(pending []pair) error {
	for _, p := range pending {
		if _, present := os.LookupEnv(p.key); !present {
			if err := os.Setenv(p.key, p.val); err != nil {
				return fmt.Errorf("secrets: setenv %q: %w", p.key, err)
			}
		}
	}
	return nil
}
func pendingFromFile(path string) ([]pair, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readPending(f, path)
}
func readPending(r io.Reader, path string) ([]pair, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxSecretsFileBytes+1))
	if len(body) > maxSecretsFileBytes {
		return nil, fmt.Errorf("secrets: %s: file exceeds %d-byte limit", path, maxSecretsFileBytes)
	}
	if err != nil {
		return nil, fmt.Errorf("secrets: %s: %w", path, err)
	}
	var pending []pair
	lineNo := 0
	for raw := range strings.Lines(bom.Trim(string(body))) {
		lineNo++
		key, valRaw, ok, err := dotenv.SplitLine(raw)
		if err != nil {
			return nil, fmt.Errorf("secrets: %s:%d: %w", path, lineNo, err)
		}
		if !ok || !isProviderCredentialKey(key) {
			continue
		}
		val, err := dotenv.ParseLiteralValue(valRaw)
		if err != nil {
			return nil, fmt.Errorf("secrets: %s:%d: %w", path, lineNo, err)
		}
		if _, present := os.LookupEnv(key); val != "" && !present {
			pending = append(pending, pair{key, val})
		}
	}
	return pending, nil
}
func isProviderCredentialKey(key string) bool {
	return key != "" && key[0] >= 'A' && key[0] <= 'Z' && !strings.HasPrefix(key, "GOFASTR_") &&
		(strings.HasSuffix(key, "_API_KEY") || strings.HasSuffix(key, "_TOKEN")) &&
		strings.Trim(key, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == ""
}
func canonicalRepoDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return dir
}
func readApprovals(path string) (list approvalList, err error) {
	if path == "" {
		return list, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return list, nil
	}
	if err != nil {
		return list, err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxSecretsFileBytes))
	if err != nil {
		return list, err
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return approvalList{}, fmt.Errorf("secrets: %s: %w", path, err)
	}
	return list, nil
}
func (l approvalList) covers(req Request) bool {
	return slices.ContainsFunc(l.Approvals, func(a approval) bool {
		return a.Dir == req.Dir && !slices.ContainsFunc(req.Keys, func(k string) bool { return !slices.Contains(a.Keys, k) })
	})
}
func (l approvalList) remember(path string, req Request) error {
	if path == "" {
		return nil
	}
	keys := slices.Clone(req.Keys)
	l.Approvals = slices.DeleteFunc(slices.Clone(l.Approvals), func(a approval) bool {
		if a.Dir == req.Dir {
			keys = append(keys, a.Keys...)
			return true
		}
		return false
	})
	slices.Sort(keys)
	l.Approvals = append(l.Approvals, approval{req.Dir, slices.Compact(keys)})
	body, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	if err := fileperm.MkdirPrivate(filepath.Dir(path)); err != nil {
		return err
	}
	return fileperm.ReplaceOwnerOnly(path, body)
}
