package logging

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/fileperm"
)

// Level is a log level, ordered Trace < Debug < Info < Warn < Error.
type Level uint8

const (
	LevelTrace Level = iota
	LevelDebug
	LevelInfo
	LevelWarn
	LevelError
)

var (
	levelNames  = [...]string{LevelTrace: "trace", LevelDebug: "debug", LevelInfo: "info", LevelWarn: "warn", LevelError: "error"}
	parseLevels = map[string]Level{"trace": LevelTrace, "debug": LevelDebug, "info": LevelInfo, "warn": LevelWarn, "warning": LevelWarn, "error": LevelError}
)

// String returns the lowercase name, "info" for an unknown level.
func (l Level) String() string {
	if int(l) < len(levelNames) {
		return levelNames[l]
	}
	return "info"
}

// ParseLevel parses a level name, case-insensitive, accepting "warning" for warn.
func ParseLevel(s string) (Level, error) {
	if l, ok := parseLevels[strings.ToLower(s)]; ok {
		return l, nil
	}
	return LevelInfo, fmt.Errorf("logging: unknown level %q", s)
}

// Logger writes one JSON object per line, filtered by a default and per-component level.
type Logger struct {
	mu           *sync.Mutex
	out          io.Writer
	component    string
	level        Level
	perComponent map[string]Level
}

// New returns a Logger writing to out at the given default level.
func New(out io.Writer, defaultLevel Level) *Logger {
	return &Logger{mu: &sync.Mutex{}, out: out, level: defaultLevel, perComponent: map[string]Level{}}
}

// WithComponent returns a Logger that tags records with component and shares the parent's writer and overrides.
func (l *Logger) WithComponent(component string) *Logger {
	return &Logger{mu: l.mu, out: l.out, component: component, level: l.level, perComponent: l.perComponent}
}

// SetComponentLevel overrides the level for one component.
func (l *Logger) SetComponentLevel(component string, level Level) {
	l.mu.Lock()
	l.perComponent[component] = level
	l.mu.Unlock()
}

// ApplyOverrides applies a spec like "engine=debug,provider.openrouter=trace" as component levels.
func (l *Logger) ApplyOverrides(spec string) error {
	for part := range strings.SplitSeq(spec, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		comp, levelStr, ok := strings.Cut(p, "=")
		if !ok {
			return fmt.Errorf("logging: bad override %q (want component=level)", p)
		}
		lvl, err := ParseLevel(strings.TrimSpace(levelStr))
		if err != nil {
			return err
		}
		l.SetComponentLevel(strings.TrimSpace(comp), lvl)
	}
	return nil
}

func (l *Logger) effective() Level {
	if l.component != "" {
		l.mu.Lock()
		lvl, ok := l.perComponent[l.component]
		l.mu.Unlock()
		if ok {
			return lvl
		}
	}
	return l.level
}

// Log writes one record with ts, level, msg, component and fields when level passes the filter.
func (l *Logger) Log(level Level, msg string, fields map[string]any) {
	if level < l.effective() {
		return
	}
	rec := map[string]any{"ts": time.Now().UTC().Format(time.RFC3339Nano), "level": level.String(), "msg": msg}
	if l.component != "" {
		rec["component"] = l.component
	}
	maps.Copy(rec, fields)
	data, err := json.Marshal(rec)
	if err != nil {
		return
	}
	l.mu.Lock()
	_, _ = l.out.Write(append(data, '\n'))
	l.mu.Unlock()
}

// Trace, Debug, Info, Warn and Error log at their level with alternating key, value pairs.
func (l *Logger) Trace(msg string, kv ...any) { l.Log(LevelTrace, msg, kvToMap(kv)) }
func (l *Logger) Debug(msg string, kv ...any) { l.Log(LevelDebug, msg, kvToMap(kv)) }
func (l *Logger) Info(msg string, kv ...any)  { l.Log(LevelInfo, msg, kvToMap(kv)) }
func (l *Logger) Warn(msg string, kv ...any)  { l.Log(LevelWarn, msg, kvToMap(kv)) }
func (l *Logger) Error(msg string, kv ...any) { l.Log(LevelError, msg, kvToMap(kv)) }

func kvToMap(kv []any) map[string]any {
	if len(kv) == 0 {
		return nil
	}
	if len(kv)%2 != 0 {
		kv = append(kv, "<missing>")
	}
	m := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		m[fmt.Sprint(kv[i])] = kv[i+1]
	}
	return m
}

// DailyFileWriter appends to <dir>/harness-YYYYMMDD.log, switching file at UTC midnight.
type DailyFileWriter struct {
	dir, day string
	mu       sync.Mutex
	current  *os.File
}

// NewDailyFileWriter creates dir (0700) and returns a writer into it.
func NewDailyFileWriter(dir string) (*DailyFileWriter, error) {
	return &DailyFileWriter{dir: dir}, os.MkdirAll(dir, 0o700)
}

func (w *DailyFileWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if today := time.Now().UTC().Format("20060102"); w.current == nil || w.day != today {
		if w.current != nil {
			_ = w.current.Close()
		}
		f, err := fileperm.OpenOwnerOnly(filepath.Join(w.dir, "harness-"+today+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY)
		if err != nil {
			return 0, err
		}
		w.current, w.day = f, today
	}
	return w.current.Write(p)
}

// Close closes the underlying file.
func (w *DailyFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.current == nil {
		return nil
	}
	err := w.current.Close()
	w.current = nil
	return err
}
