// Package dotenv parses .env files into a map and applies them to the process environment without overwriting it.
package dotenv

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/bom"
)

var errExpansionBudget = errors.New("dotenv: expansion budget exceeded")

const expansionFactor = 10

// Parse reads .env content from r; double-quoted ${NAME} reads only keys set earlier in r, and a duplicate key keeps its last value.
func Parse(r io.Reader) (map[string]string, error) {
	return parse(r, nil, nil)
}

func parse(r io.Reader, shadow map[string]string, envFn func(string) (string, bool)) (map[string]string, error) {
	out := map[string]string{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1024), 1<<20)
	lineNum := 0
	consumed, expanded := 0, 0
	external := map[string]bool{}
	for scanner.Scan() {
		lineNum++
		raw := scanner.Text()
		if lineNum == 1 {
			raw = bom.Trim(raw)
		}
		consumed += len(raw) + 1
		key, valRaw, err := validatedAssignment(raw)
		if err != nil {
			return nil, fmt.Errorf("dotenv: line %d: %w", lineNum, err)
		}
		if key == "" {
			continue
		}
		src := &sources{local: out, shadow: shadow, envFn: envFn, external: external}
		budget := expansionFactor*consumed - expanded
		val, err := parseValue(valRaw, src, max(budget, 0))
		consumed += src.credited
		budget += expansionFactor * src.credited
		if errors.Is(err, errExpansionBudget) || err == nil && len(val) > budget {
			return nil, fmt.Errorf("dotenv: line %d: ${...} expansion exceeded %dx the input size (over %d bytes of values from %d bytes read); a reference chain is multiplying",
				lineNum, expansionFactor, expansionFactor*consumed, consumed)
		}
		if err != nil {
			return nil, fmt.Errorf("dotenv: line %d: %w", lineNum, err)
		}
		out[key] = val
		expanded += len(val)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("dotenv: scanner: %w", err)
	}
	return out, nil
}

// ValidateLine rejects a line containing a NUL byte without quoting its contents.
func ValidateLine(line string) error {
	if strings.ContainsRune(line, '\x00') {
		return errors.New("NUL bytes cannot be stored in the process environment")
	}
	return nil
}

// SplitLine validates a raw line for NUL bytes, skips blank lines and '#'
// comments, and splits a non-comment line into its trimmed key and raw value
// (stripping an optional export prefix). ok is false for blank/comment lines.
func SplitLine(raw string) (key, val string, ok bool, err error) {
	if err := ValidateLine(raw); err != nil {
		return "", "", false, err
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false, nil
	}
	key, val, ok = SplitAssignment(trimmed)
	if !ok {
		return "", "", false, errors.New("missing '='")
	}
	return key, val, true, nil
}

func validatedAssignment(raw string) (string, string, error) {
	key, val, ok, err := SplitLine(raw)
	if err != nil || !ok {
		return "", "", err
	}
	if !isValidKey(key) {
		return "", "", errors.New("invalid key (want [A-Za-z_][A-Za-z0-9_]*)")
	}
	return key, val, nil
}

// SplitAssignment splits a trimmed, non-comment line on the first '=' after
// removing an optional export prefix. It does not validate the key.
func SplitAssignment(line string) (key, value string, ok bool) {
	if rest, found := strings.CutPrefix(line, "export "); found {
		line = rest
	} else if rest, found := strings.CutPrefix(line, "export\t"); found {
		line = rest
	}
	key, value, ok = strings.Cut(line, "=")
	return strings.TrimSpace(key), strings.TrimSpace(value), ok
}

func isValidKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if i == 0 {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_') {
				return false
			}
			continue
		}
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

type sources struct {
	local    map[string]string
	shadow   map[string]string
	envFn    func(string) (string, bool)
	external map[string]bool
	credited int
}

// ParseLiteralValue parses a trimmed assignment value with dotenv quoting and
// escapes but leaves variable references as written.
func ParseLiteralValue(value string) (string, error) {
	return parseValue(value, nil, -1)
}

func parseValue(v string, src *sources, budget int) (string, error) {
	if v == "" {
		return "", nil
	}
	switch v[0] {
	case '"':
		if len(v) < 2 || v[len(v)-1] != '"' {
			return "", fmt.Errorf("unterminated double-quoted value")
		}
		out, ok, err := expandDouble(v[1:len(v)-1], src, budget)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", errExpansionBudget
		}
		return out, nil
	case '\'':
		if len(v) < 2 || v[len(v)-1] != '\'' {
			return "", fmt.Errorf("unterminated single-quoted value")
		}
		return v[1 : len(v)-1], nil
	default:
		return v, nil
	}
}
