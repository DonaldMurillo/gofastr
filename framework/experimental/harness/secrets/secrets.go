// Package secrets loads provider API keys from a repository's .harness-secrets/env file
// into environment variables not already set.
package secrets

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/bom"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
)

// LoadRepo is LoadFrom the working directory.
func LoadRepo() (string, error) {
	start, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return LoadFrom(start)
}

// LoadFrom walks up from dir to the repository root for .harness-secrets/env, loads it, and returns its path, or "" when there is none.
func LoadFrom(dir string) (string, error) {
	repoDir, path, ok := findSecretsFile(dir)
	if !ok {
		return "", nil
	}
	pending, err := pendingFromRoot(repoDir, path)
	if err != nil {
		return path, err
	}
	if err := apply(pending); err != nil {
		return path, err
	}
	return path, nil
}

var secretsRelPath = filepath.Join(".harness-secrets", "env")

func findSecretsFile(start string) (repoDir, path string, ok bool) {
	dir := start
	for {
		if rootedRegularFile(dir, secretsRelPath) {
			return dir, filepath.Join(dir, secretsRelPath), true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", false
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return "", "", false
		}
		dir = parent
	}
}

func rootedRegularFile(dir, rel string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Stat(rel)
	return err == nil && info.Mode().IsRegular()
}

func pendingFromRoot(repoDir, path string) ([]pair, error) {
	root, err := os.OpenRoot(repoDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(secretsRelPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("secrets: %s: not a regular file", path)
	}
	return readPending(f, path)
}

type pair struct{ key, val string }

const maxSecretsFileBytes = 1 << 20

func apply(pending []pair) error {
	for _, p := range pending {
		if _, present := os.LookupEnv(p.key); present {
			continue
		}
		if err := os.Setenv(p.key, p.val); err != nil {
			return fmt.Errorf("secrets: setenv %q: %w", p.key, err)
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
	return parsePending(bom.Trim(string(body)), path)
}

func parsePending(body, path string) ([]pair, error) {
	var pending []pair
	lineNo := 0
	for raw := range strings.Lines(body) {
		lineNo++
		p, err := parseCredential(raw)
		if err != nil {
			return nil, fmt.Errorf("secrets: %s:%d: %w", path, lineNo, err)
		}
		if p.val == "" {
			continue
		}
		if _, present := os.LookupEnv(p.key); present {
			continue
		}
		pending = append(pending, p)
	}
	return pending, nil
}

func parseCredential(raw string) (pair, error) {
	key, valRaw, ok, err := dotenv.SplitLine(raw)
	if err != nil || !ok {
		return pair{}, err
	}
	if !isProviderCredentialKey(key) {
		return pair{}, nil
	}
	val, err := dotenv.ParseLiteralValue(valRaw)
	return pair{key, val}, err
}

func isProviderCredentialKey(key string) bool {
	if !isEnvVarName(key) {
		return false
	}
	if strings.HasPrefix(key, "GOFASTR_") {
		return false
	}
	return strings.HasSuffix(key, "_API_KEY") || strings.HasSuffix(key, "_TOKEN")
}

func isEnvVarName(k string) bool {
	if k == "" || k[0] < 'A' || k[0] > 'Z' {
		return false
	}
	for i := 1; i < len(k); i++ {
		c := k[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// ErrInvalid reports a malformed secrets file.
var ErrInvalid = errors.New("secrets: invalid file format")
