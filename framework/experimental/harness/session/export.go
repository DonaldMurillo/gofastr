package session

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/jsonredact"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/secretpat"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"
	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// RedactLevel controls how aggressively the export bundle redacts.
type RedactLevel int

const (
	// RedactStrict replaces every payload with {"redacted":"strict"}.
	RedactStrict RedactLevel = iota
	// RedactStandard exports payloads as stored, after the store's on-write redaction.
	RedactStandard
	// RedactMaintainer runs the deep secret patterns over stored payloads and adds redactions.json.
	RedactMaintainer
)

// ExportBundle writes one session as a zip of events.jsonl, a bundle.json manifest and, at RedactMaintainer, redactions.json.
type ExportBundle struct {
	Store   Store
	Session ids.SessionID
	Profile string
	Model   string
	Level   RedactLevel
	OutPath string
}

const exportPage = 1000

// Write writes the bundle to OutPath, owner-only, through an exclusive sibling temporary file and atomic replace.
func (e *ExportBundle) Write(ctx context.Context) (string, error) {
	if e.OutPath == "" {
		return "", fmt.Errorf("export: OutPath required")
	}
	f, err := os.CreateTemp(filepath.Dir(e.OutPath), "."+filepath.Base(e.OutPath)+".tmp-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	committed := false
	defer func() {
		if !committed {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := fileperm.RestrictOpenFile(f); err != nil {
		return "", err
	}
	if err := e.writeArchive(ctx, f); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := atomicfile.Replace(tmp, e.OutPath); err != nil {
		return "", err
	}
	committed = true
	return e.OutPath, nil
}

func (e *ExportBundle) writeArchive(ctx context.Context, f *os.File) error {
	zw := zip.NewWriter(f)
	report := newRedactionReport()
	skipped, err := e.writeEvents(ctx, zw, report)
	if err != nil {
		_ = zw.Close()
		return err
	}
	manifest := map[string]any{
		"schema_version": 1,
		"session_id":     string(e.Session),
		"profile":        e.Profile,
		"model":          e.Model,
		"redact_level":   levelString(e.Level),
		"exported_at":    time.Now().UTC().Format(time.RFC3339),
		"skipped_events": skipped,
	}
	if err := writeJSON(zw, "bundle.json", manifest); err != nil {
		_ = zw.Close()
		return err
	}
	if e.Level == RedactMaintainer {
		if err := writeJSON(zw, "redactions.json", report); err != nil {
			_ = zw.Close()
			return err
		}
	}
	return zw.Close()
}

func (e *ExportBundle) writeEvents(ctx context.Context, zw *zip.Writer, report *redactionReport) (int, error) {
	jsonl, err := zw.Create("events.jsonl")
	if err != nil {
		return 0, err
	}
	var since uint64
	skipped := 0
	for {
		events, err := e.Store.EventsSince(ctx, e.Session, since, exportPage)
		if err != nil || len(events) == 0 {
			return skipped, err
		}
		n, err := e.writeEventPage(jsonl, events, report)
		skipped += n
		if err != nil {
			return skipped, err
		}
		last := events[len(events)-1].ID
		if last <= since {
			return skipped, fmt.Errorf("session export: EventsSince returned id %d after %d", last, since)
		}
		since = last
	}
}

func (e *ExportBundle) writeEventPage(jsonl io.Writer, events []control.EventEnvelope, report *redactionReport) (int, error) {
	skipped := 0
	for _, env := range events {
		body, err := json.Marshal(applyExportRedaction(env, e.Level, report))
		if err != nil {
			skipped++
			continue
		}
		if _, err := jsonl.Write(append(body, '\n')); err != nil {
			return skipped, err
		}
	}
	return skipped, nil
}

func writeJSON(zw *zip.Writer, name string, body any) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(body)
}

func levelString(l RedactLevel) string {
	switch l {
	case RedactStrict:
		return "strict"
	case RedactStandard:
		return "standard"
	case RedactMaintainer:
		return "maintainer"
	}
	return "unknown"
}

func applyExportRedaction(env control.EventEnvelope, level RedactLevel, report *redactionReport) control.EventEnvelope {
	if level == RedactStrict {
		env.Payload = []byte(`{"redacted":"strict"}`)
		return env
	}
	if level == RedactMaintainer {
		redact := func(text string) string {
			out, hits := deepRedact(text)
			for k, v := range hits {
				report.Counts[k] += v
			}
			return out
		}
		if out, ok := jsonredact.Strings(env.Payload, redact); ok {
			env.Payload = out
		} else {
			env.Payload = []byte(redact(string(env.Payload)))
		}
	}
	return env
}

type redactionReport struct {
	Counts map[string]int `json:"counts"`
}

func newRedactionReport() *redactionReport {
	return &redactionReport{Counts: make(map[string]int)}
}

var deepPatterns = append(slices.Clone(secretpat.Secrets),
	secretpat.Pattern{Kind: "harness-token", Re: regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{40,}`), Repl: "«redacted:harness-token»"},
	secretpat.Pattern{Kind: "email", Re: regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`), Repl: "«redacted:email»"},
	secretpat.Pattern{Kind: "hex-token", Re: regexp.MustCompile(`(?i)[a-f0-9]{64,}`), Repl: "«redacted:hex-token»"},
)

func deepRedact(text string) (string, map[string]int) {
	hits := make(map[string]int)
	return secretpat.Redact(text, deepPatterns, func(kind string) { hits[kind]++ }), hits
}
