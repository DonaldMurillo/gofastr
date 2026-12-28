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
	RedactStrict     RedactLevel = iota // replaces every payload with {"redacted":"strict"}
	RedactStandard                      // exports payloads as stored, after on-write redaction
	RedactMaintainer                    // runs deep secret patterns over payloads and adds redactions.json
)

// ExportBundle writes one session as a zip of events.jsonl, a bundle.json manifest and, at RedactMaintainer, redactions.json.
type ExportBundle struct {
	Store                   Store
	Session                 ids.SessionID
	Profile, Model, OutPath string
	Level                   RedactLevel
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
	tmp, committed := f.Name(), false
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
	zw, counts := zip.NewWriter(f), map[string]int{}
	skipped, err := e.writeEvents(ctx, zw, counts)
	if err == nil {
		err = writeJSON(zw, "bundle.json", map[string]any{
			"schema_version": 1, "session_id": string(e.Session), "profile": e.Profile, "model": e.Model,
			"redact_level": levelString(e.Level), "exported_at": time.Now().UTC().Format(time.RFC3339), "skipped_events": skipped,
		})
	}
	if err == nil && e.Level == RedactMaintainer {
		err = writeJSON(zw, "redactions.json", struct {
			Counts map[string]int `json:"counts"`
		}{Counts: counts})
	}
	if err != nil {
		_ = zw.Close()
		return err
	}
	return zw.Close()
}

func (e *ExportBundle) writeEvents(ctx context.Context, zw *zip.Writer, counts map[string]int) (int, error) {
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
		n, err := e.writeEventPage(jsonl, events, counts)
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

func (e *ExportBundle) writeEventPage(jsonl io.Writer, events []control.EventEnvelope, counts map[string]int) (int, error) {
	skipped := 0
	for _, env := range events {
		body, err := json.Marshal(applyExportRedaction(env, e.Level, counts))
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

var levelNames = [...]string{RedactStrict: "strict", RedactStandard: "standard", RedactMaintainer: "maintainer"}

func levelString(l RedactLevel) string {
	if l >= 0 && int(l) < len(levelNames) {
		return levelNames[l]
	}
	return "unknown"
}

func applyExportRedaction(env control.EventEnvelope, level RedactLevel, counts map[string]int) control.EventEnvelope {
	switch level {
	case RedactStrict:
		env.Payload = []byte(`{"redacted":"strict"}`)
	case RedactMaintainer:
		redact := func(text string) string {
			return secretpat.Redact(text, deepPatterns, func(kind string) { counts[kind]++ })
		}
		if out, ok := jsonredact.Strings(env.Payload, redact); ok {
			env.Payload = out
		} else {
			env.Payload = []byte(redact(string(env.Payload)))
		}
	}
	return env
}

var deepPatterns = append(slices.Clone(secretpat.Secrets),
	secretpat.Pattern{Kind: "harness-token", Re: regexp.MustCompile(`eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{40,}`), Repl: "«redacted:harness-token»"},
	secretpat.Pattern{Kind: "email", Re: regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`), Repl: "«redacted:email»"},
	secretpat.Pattern{Kind: "hex-token", Re: regexp.MustCompile(`(?i)[a-f0-9]{64,}`), Repl: "«redacted:hex-token»"},
)
