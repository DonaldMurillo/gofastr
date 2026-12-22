//go:build js

package wasmdriver

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	openReadWrite = 0x2
	openCreate    = 0x4
	openURI       = 0x40
)

type config struct {
	name    string
	vfs     string
	pragmas []string
	busy    time.Duration
	times   timeOptions
	txLock  string
}

var (
	timeLayouts = map[string]string{
		"sqlite":              parseLayouts[0],
		"datetime":            "2006-01-02 15:04:05",
		"string_no_monotonic": "2006-01-02 15:04:05.999999999 -0700 MST",
	}
	// pragmaParams are the DSN parameters that set a pragma, in the order
	// modernc.org/sqlite applies them.
	pragmaParams = []struct {
		pragma string
		names  []string
	}{
		{"auto_vacuum", []string{"_vacuum", "_auto_vacuum"}},
		{"foreign_keys", []string{"_fk", "_foreign_keys"}},
		{"journal_mode", []string{"_journal", "_journal_mode"}},
		{"synchronous", []string{"_sync", "_synchronous"}},
		{"query_only", []string{"_query_only"}},
	}
	ownParams = []string{
		"_pragma", "_busy_timeout", "_timeout", "_time_format", "_time_integer_format",
		"_inttotime", "_texttotime", "_timezone", "_txlock", "_error_rc",
	}
	pragmaValue = regexp.MustCompile(`^-?[A-Za-z0-9_]+$`)
	// busyPragma is answered by the driver, which does the waiting itself.
	busyPragma = regexp.MustCompile("(?i)^[\\s;]*PRAGMA\\s+[\"'`\\[]?busy_timeout[\"'`\\]]?\\s*(?:[(=]\\s*[\"']?(-?\\d+)[\"']?\\s*\\)?)?\\s*;?\\s*$")
)

func parseDSN(dsn string) (*config, error) {
	path, query, _ := strings.Cut(dsn, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		return nil, fmt.Errorf("sqlite: DSN parameters: %w", err)
	}
	cfg := &config{}
	if err := cfg.setName(path, values); err != nil {
		return nil, err
	}
	if err := cfg.setTimes(values); err != nil {
		return nil, err
	}
	if err := cfg.setPragmas(values); err != nil {
		return nil, err
	}
	switch cfg.txLock = strings.ToLower(values.Get("_txlock")); cfg.txLock {
	case "", "deferred", "immediate", "exclusive":
	default:
		return nil, fmt.Errorf("sqlite: unknown _txlock %q", cfg.txLock)
	}
	return cfg, nil
}

// setName picks the SQLite VFS. unix-excl keeps the write-ahead log's shared
// index on the heap, where every connection of the one process sees it; memdb
// is what this build has in place of a shared cache.
func (cfg *config) setName(path string, values url.Values) error {
	bare, isURI := strings.CutPrefix(path, "file:")
	uri := url.Values{}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		switch {
		case !strings.HasPrefix(key, "_"):
			uri[key] = values[key]
		case !slices.Contains(ownParams, key) && !slices.ContainsFunc(pragmaParams, func(p struct {
			pragma string
			names  []string
		}) bool {
			return slices.Contains(p.names, key)
		}):
			return unsupported("the DSN parameter " + key)
		}
	}
	if isURI && uri.Has("vfs") {
		return unsupported("the DSN parameter vfs")
	}
	memory := bare == ":memory:" || bare == "" || isURI && uri.Get("mode") == "memory"
	switch {
	case memory && isURI && uri.Get("cache") == "shared":
		cfg.name, cfg.vfs = "file:/"+strings.Trim(bare, "/:"), "memdb"
	case memory:
		cfg.name = ":memory:"
	default:
		cfg.name, cfg.vfs = path, "unix-excl"
		uri.Del("cache")
		if isURI && len(uri) > 0 {
			cfg.name += "?" + uri.Encode()
		}
	}
	return nil
}

func (cfg *config) setTimes(values url.Values) error {
	t := &cfg.times
	if v := values.Get("_time_format"); v != "" {
		layout, ok := timeLayouts[v]
		if !ok {
			return fmt.Errorf("sqlite: unknown _time_format %q", v)
		}
		t.layout = layout
	}
	t.integer = values.Get("_time_integer_format")
	if !slices.Contains([]string{"", "unix", "unix_milli", "unix_micro", "unix_nano"}, t.integer) {
		return fmt.Errorf("sqlite: unknown _time_integer_format %q", t.integer)
	}
	if v := values.Get("_timezone"); v != "" {
		loc, err := time.LoadLocation(v)
		if err != nil {
			return fmt.Errorf("sqlite: unknown _timezone %q: %w", v, err)
		}
		t.loc = loc
	}
	for _, p := range []struct {
		key string
		dst *bool
	}{{"_inttotime", &t.fromInt}, {"_texttotime", &t.fromText}} {
		if v := values.Get(p.key); v != "" {
			on, err := strconv.ParseBool(v)
			if err != nil {
				return fmt.Errorf("sqlite: unknown %s %q", p.key, v)
			}
			*p.dst = on
		}
	}
	return nil
}

func (cfg *config) setPragmas(values url.Values) error {
	if busy := first(values, "_timeout", "_busy_timeout"); busy != "" {
		ms, err := strconv.ParseInt(busy, 10, 32)
		if err != nil || ms > math.MaxInt32 {
			return fmt.Errorf("sqlite: invalid _busy_timeout %q", busy)
		}
		cfg.busy = time.Duration(ms) * time.Millisecond
	}
	// Two megabytes a connection, modernc's default, where this build's is
	// sixteen: every connection's pages count against the worker's memory.
	cfg.pragmas = []string{"cache_size(-2000)"}
	for _, p := range pragmaParams {
		v := first(values, p.names...)
		if v == "" {
			continue
		}
		if !pragmaValue.MatchString(v) {
			return fmt.Errorf("sqlite: invalid %s %q", p.names[0], v)
		}
		cfg.pragmas = append(cfg.pragmas, p.pragma+"="+v)
	}
	// The timeout comes before the pragmas that may have to wait.
	isBusy := func(p string) bool { return busyPragma.MatchString("PRAGMA " + p) }
	for _, p := range values["_pragma"] {
		if isBusy(p) {
			cfg.pragmas = append(cfg.pragmas, p)
		}
	}
	for _, p := range values["_pragma"] {
		if !isBusy(p) {
			cfg.pragmas = append(cfg.pragmas, p)
		}
	}
	return nil
}

// first is the first value among names that is not empty.
func first(values url.Values, names ...string) string {
	for _, name := range names {
		if v := values.Get(name); v != "" {
			return v
		}
	}
	return ""
}

func (cfg *config) connect(ctx context.Context) (*conn, error) {
	a, err := host()
	if err != nil {
		return nil, err
	}
	handle, err := a.call("open", cfg.name, openReadWrite|openCreate|openURI, cfg.vfs)
	if err != nil {
		return nil, err
	}
	c := &conn{api: a, db: handle.Int(), busy: cfg.busy, times: cfg.times, begin: "BEGIN"}
	if cfg.txLock != "" {
		c.begin += " " + cfg.txLock
	}
	for _, p := range cfg.pragmas {
		if _, err := c.ExecContext(ctx, "PRAGMA "+p, nil); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	return c, nil
}
