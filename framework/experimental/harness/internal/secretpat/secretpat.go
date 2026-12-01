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
	{Kind: "aws-access-key", Re: regexp.MustCompile(`AKIA[0-9A-Z]{16}`), Repl: "«redacted:aws-access-key»"},
	{Kind: "aws-session-key", Re: regexp.MustCompile(`ASIA[0-9A-Z]{16}`), Repl: "«redacted:aws-session-key»"},
	{Kind: "github-pat", Re: regexp.MustCompile(`ghp_[A-Za-z0-9]{36,}`), Repl: "«redacted:github-pat»"},
	{Kind: "github-oauth", Re: regexp.MustCompile(`gho_[A-Za-z0-9]{30,}`), Repl: "«redacted:github-oauth»"},
	{Kind: "github-pat", Re: regexp.MustCompile(`github_pat_[A-Za-z0-9_]{60,}`), Repl: "«redacted:github-pat»"},
	{Kind: "bearer", Re: regexp.MustCompile(`Bearer\s+[A-Za-z0-9\-_\.=]{20,}`), Repl: "Bearer «redacted:bearer»"},
	{Kind: "private-key", Re: regexp.MustCompile(`(?s)-----BEGIN [A-Z ]+PRIVATE KEY-----.*?-----END [A-Z ]+PRIVATE KEY-----`), Repl: "-----BEGIN «redacted:private-key»-----"},
	{Kind: "private-key", Re: regexp.MustCompile(`-----BEGIN [A-Z ]+PRIVATE KEY-----`), Repl: "-----BEGIN «redacted:private-key»-----"},
	{Kind: "jwt", Re: regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`), Repl: "«redacted:jwt»"},
	{Kind: "provider-key", Re: regexp.MustCompile(`sk-(or-|ant-|proj-)?[A-Za-z0-9][A-Za-z0-9_\-]{15,}`), Repl: "«redacted:provider-key»"},
	{Kind: "secret-assignment", Re: regexp.MustCompile(`([A-Z][A-Z0-9]*_(?:` + SecretNameSuffixes + `)=)['"]?[^\s'"]{6,}['"]?`), Repl: "${1}«redacted:secret-assignment»"},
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
