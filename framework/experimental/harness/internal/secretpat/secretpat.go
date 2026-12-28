// Package secretpat holds the secret shapes the harness redacts from session events, on write and at export.
package secretpat

import "regexp"

// Pattern is one secret shape and the text that replaces a match; Repl may name submatches as ${1}.
type Pattern struct {
	Kind string
	Re   *regexp.Regexp
	Repl string
}

// SecretNameSuffixes are the variable-name endings that mark a value as a secret.
const SecretNameSuffixes = `API_KEY|TOKEN|SECRET|PASSWORD|PASSPHRASE|ACCESS_KEY|MACHINE_KEY`

// Secrets are the secret shapes the session store redacts on every write and the maintainer export redacts again.
var Secrets = []Pattern{
	{"aws-access-key", regexp.MustCompile(`AKIA[0-9A-Z]{16}`), "«redacted:aws-access-key»"},
	{"aws-session-key", regexp.MustCompile(`ASIA[0-9A-Z]{16}`), "«redacted:aws-session-key»"},
	{"github-pat", regexp.MustCompile(`ghp_[A-Za-z0-9]{36,}`), "«redacted:github-pat»"},
	{"github-oauth", regexp.MustCompile(`gho_[A-Za-z0-9]{30,}`), "«redacted:github-oauth»"},
	{"github-pat", regexp.MustCompile(`github_pat_[A-Za-z0-9_]{60,}`), "«redacted:github-pat»"},
	{"bearer", regexp.MustCompile(`Bearer\s+[A-Za-z0-9\-_\.=]{20,}`), "Bearer «redacted:bearer»"},
	{"private-key", regexp.MustCompile(`(?s)-----BEGIN [A-Z ]+PRIVATE KEY-----.*?-----END [A-Z ]+PRIVATE KEY-----`), "-----BEGIN «redacted:private-key»-----"},
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z ]+PRIVATE KEY-----`), "-----BEGIN «redacted:private-key»-----"},
	{"jwt", regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`), "«redacted:jwt»"},
	{"provider-key", regexp.MustCompile(`sk-(or-|ant-|proj-)?[A-Za-z0-9][A-Za-z0-9_\-]{15,}`), "«redacted:provider-key»"},
	{"secret-assignment", regexp.MustCompile(`([A-Z][A-Z0-9]*_(?:` + SecretNameSuffixes + `)=)['"]?[^\s'"]{6,}['"]?`), "${1}«redacted:secret-assignment»"},
}

// Redact replaces every match of pats in text, in order, and calls hit, when set, once per match with its kind.
func Redact(text string, pats []Pattern, hit func(kind string)) string {
	for _, p := range pats {
		if hit != nil {
			for range p.Re.FindAllStringIndex(text, -1) {
				hit(p.Kind)
			}
		}
		text = p.Re.ReplaceAllString(text, p.Repl)
	}
	return text
}
