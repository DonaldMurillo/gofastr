// Package telemetry keeps an app's logs and traces in capped plain files on its own machine.
package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/framework"
	itel "github.com/DonaldMurillo/gofastr/internal/telemetry"
	"github.com/DonaldMurillo/gofastr/internal/telemetry/otelspan"
)

// Config holds the plugin's settings.
type Config struct {
	// Dir is where the files go.
	Dir string
	// Retention is how long a day's files are kept.
	Retention time.Duration
	// MaxDiskBytes caps the directory's size.
	MaxDiskBytes int64
	// SampleRate is the share of ordinary traces kept, from 0 to 1.
	SampleRate float64
	// KeepNoOrdinary keeps only failed and slow traces.
	KeepNoOrdinary bool
	// SlowThreshold is how long a trace takes to count as slow.
	SlowThreshold time.Duration
	// MaxMemoryBytes caps the spans held for requests still running.
	MaxMemoryBytes int64
	// QuietPaths are path prefixes whose requests are kept only when they fail or are slow.
	QuietPaths []string
	// Alerts are the rules checked every fifteen seconds.
	Alerts []AlertRule
	// Notify is told when a rule starts firing and when it resolves.
	Notify func(ctx context.Context, a Alert) error
	// NoAlerts turns alerts off, the default rules included.
	NoAlerts bool
	// Heartbeat is a monitor's check-in URL the app asks for once a minute.
	Heartbeat string
	// EnableMCP adds the five telemetry MCP tools. With it off, gofastr dev
	// enables them for loopback listeners unless GOFASTR_DEV_MCP=0.
	EnableMCP bool
	// MCPGate replaces the tools' default gate, an admin with no tenant.
	MCPGate func(ctx context.Context) error
	// ExternalTracerProvider leaves the global OpenTelemetry TracerProvider
	// alone.
	ExternalTracerProvider bool
}

// Stats counts what the plugin has written and what it has dropped.
type Stats struct {
	// LogLines and LogBytes are the log lines written to day files.
	LogLines, LogBytes int64
	// Traces and TraceBytes are the traces written.
	Traces, TraceBytes int64
	// TracesSampledOut is the finished ordinary traces not kept.
	TracesSampledOut int64
	// TracesDropped is the traces given up unfinished.
	TracesDropped int64
	// SpansDropped is the spans past one trace's span limit.
	SpansDropped int64
	// LinesDropped is the lines refused.
	LinesDropped int64
	// FilesRemoved is the day files deleted for age or for the cap.
	FilesRemoved int64
	// DaysSealed is the finished days packed into compressed blocks.
	DaysSealed int64
	// TracesTrimmed is the traces written cut down to fit a megabyte.
	TracesTrimmed int64
}

// Plugin is the telemetry plugin.
type Plugin struct {
	cfg           Config
	writer        atomic.Pointer[itel.Writer]
	collector     atomic.Pointer[itel.Collector]
	processor     atomic.Pointer[otelspan.Processor]
	store         atomic.Pointer[itel.Store]
	alerts        atomic.Pointer[itel.Alerts]
	heartbeat     *url.URL
	heartbeatDown bool
	dir           string
	run           context.Context
	inited        atomic.Bool
	notifyTimeout time.Duration
	readHost      func(time.Time) itel.HostReading
	hostMinute    int64
	latestHost    atomic.Pointer[itel.HostReading]
	slow          atomic.Int64
	quiet         []string
	unwritten     atomic.Int64
	stopped       atomic.Bool
	closeMu       sync.Mutex
	logBound      bool
	logClosed     bool
	telStopped    bool
	filesClosed   bool
}

// New returns the plugin.
func New(cfg Config) *Plugin {
	return &Plugin{cfg: cfg, quiet: append([]string{"/__gofastr/", "/core-ui/"}, cfg.QuietPaths...)}
}

// QuietPaths returns the framework's quiet prefixes and Config.QuietPaths.
func (p *Plugin) QuietPaths() []string { return slices.Clone(p.quiet) }

// Name implements framework.Plugin.
func (*Plugin) Name() string { return "telemetry" }

// Init opens the files and installs a TracerProvider unless told not to.
func (p *Plugin) Init(app *framework.App) error {
	if !p.inited.CompareAndSwap(false, true) {
		return errors.New("telemetry: Init was already called on this plugin")
	}
	beat, err := parseHeartbeat(p.cfg.Heartbeat)
	if err != nil {
		return err
	}
	p.heartbeat = beat
	dir := p.cfg.Dir
	if dir == "" {
		dir, err = DefaultDir(app.Config.Name)
		if err != nil {
			return fmt.Errorf("telemetry: %w", err)
		}
	}
	p.dir = dir
	cfg, err := itel.Config{
		Dir: dir, Retention: p.cfg.Retention, MaxDiskBytes: p.cfg.MaxDiskBytes,
		SampleRate: p.cfg.SampleRate, KeepNoOrdinary: p.cfg.KeepNoOrdinary,
		SlowThreshold: p.cfg.SlowThreshold, MaxMemoryBytes: p.cfg.MaxMemoryBytes,
	}.Resolve()
	if err != nil {
		return err
	}
	w, err := itel.NewWriter(cfg)
	if err != nil {
		return err
	}
	c, err := itel.NewCollector(cfg, w.WriteTrace)
	if err != nil {
		_ = w.Close()
		return err
	}
	store, err := itel.Open(cfg)
	if err != nil {
		_ = w.Close()
		return err
	}
	alerts, err := p.newAlerts()
	if err != nil {
		_ = w.Close()
		_ = store.Close()
		return err
	}
	if alerts != nil {
		c.WatchAlerts(alerts)
		p.alerts.Store(alerts)
	}
	counts := itel.NewRollup()
	c.WatchStats(counts)
	p.readHost = itel.NewHostSampler(cfg.Dir).Read
	p.slow.Store(int64(cfg.SlowThreshold))
	p.store.Store(store)
	p.writer.Store(w)
	p.collector.Store(c)
	p.processor.Store(otelspan.New(c, p.quiet...))

	if err := p.registerMCPTools(app); err != nil {
		p.store.Store(nil)
		p.writer.Store(nil)
		p.collector.Store(nil)
		p.processor.Store(nil)
		p.alerts.Store(nil)
		_ = w.Close()
		_ = store.Close()
		return err
	}

	var provider *sdktrace.TracerProvider
	if !p.cfg.ExternalTracerProvider {
		provider = sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(p.SpanProcessor()))
		otel.SetTracerProvider(provider)
	}
	stopAlerts, alertsDone := make(chan struct{}), make(chan struct{})
	run, stopRun := context.WithCancel(context.Background())
	p.run = run
	go p.watch(app, w, counts, alerts, stopAlerts, alertsDone)
	p.registerShutdown(app, w, counts, provider, stopRun, stopAlerts, alertsDone)
	return nil
}

func (p *Plugin) registerShutdown(
	app *framework.App,
	w *itel.Writer,
	counts *itel.Rollup,
	provider *sdktrace.TracerProvider,
	stopRun context.CancelFunc,
	stopAlerts chan struct{},
	alertsDone <-chan struct{},
) {
	app.OnStopFirst(func() error {
		stopRun()
		close(stopAlerts)
		<-alertsDone
		if provider != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = provider.Shutdown(ctx)
		}
		flushed := w.FlushStats(counts, true)
		p.closeMu.Lock()
		p.telStopped = true
		var closeErr error
		if !p.logBound || p.logClosed {
			closeErr = p.closeFilesLocked()
		}
		p.closeMu.Unlock()
		return errors.Join(flushed, closeErr)
	})
}

func (p *Plugin) closeFilesLocked() error {
	if p.filesClosed {
		return nil
	}
	p.filesClosed = true
	p.stopped.Store(true)
	var errs []error
	if w := p.writer.Load(); w != nil {
		errs = append(errs, w.Close())
	}
	if s := p.store.Load(); s != nil {
		errs = append(errs, s.Close())
	}
	return errors.Join(errs...)
}

// DefaultDir returns $XDG_STATE_HOME/<app>/telemetry or ~/.local/state/<app>/telemetry.
// It requires an app name and either XDG_STATE_HOME or a resolvable home directory.
func DefaultDir(appName string) (string, error) {
	if appName == "" {
		return "", errors.New("set Config.Dir or framework.AppConfig.Name: the default directory is named after the app")
	}
	if x := os.Getenv("XDG_STATE_HOME"); x != "" {
		return filepath.Join(x, appName, "telemetry"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", appName, "telemetry"), nil
}

// Stats returns the counters.
func (p *Plugin) Stats() Stats {
	st := Stats{LinesDropped: p.unwritten.Load()}
	if w := p.writer.Load(); w != nil {
		ws := w.Stats()
		st.LogLines, st.LogBytes, st.Traces, st.TraceBytes = ws.LogLines, ws.LogBytes, ws.Traces, ws.TraceBytes
		st.LinesDropped += ws.Dropped
		st.FilesRemoved, st.DaysSealed, st.TracesTrimmed = ws.FilesRemoved, ws.DaysSealed, ws.Trimmed
	}
	if c := p.collector.Load(); c != nil {
		cs := c.Stats()
		st.TracesSampledOut, st.TracesDropped, st.SpansDropped = cs.SampledOut, cs.Dropped, cs.SpansDropped
		st.LinesDropped += cs.WriteErrors
	}
	return st
}

// Reader returns the store the screens and tools read, or nil before Init.
func (p *Plugin) Reader() *itel.Store { return p.store.Load() }

// Host returns the latest machine reading, or nil before the first.
func (p *Plugin) Host() *itel.HostReading { return p.latestHost.Load() }

// SlowThreshold returns the slow-trace line, or zero before Init.
func (p *Plugin) SlowThreshold() time.Duration { return time.Duration(p.slow.Load()) }

// LogSink returns the sink that writes log lines to the day files.
func (p *Plugin) LogSink() log.Sink { return logSink{p} }

type logSink struct{ p *Plugin }

func (s logSink) Write(entry []byte) error {
	w := s.p.writer.Load()
	if w == nil || s.p.stopped.Load() {
		s.p.unwritten.Add(1)
		if w == nil {
			return nil
		}
		return log.ErrSinkClosed
	}
	if bytes.Contains(entry, []byte(`"level":"ERROR`)) {
		if c := s.p.collector.Load(); c != nil {
			if id, text, stack, ok := itel.LoggedError(entry); ok {
				c.NoteError(id, text, stack)
			}
		}
	}
	return w.WriteLog(entry)
}

// BoundToLogger records that battery/log manages this sink so telemetry waits
// for battery/log to write app.stop and close it before closing day files.
func (s logSink) BoundToLogger() {
	s.p.closeMu.Lock()
	s.p.logBound = true
	s.p.closeMu.Unlock()
}

// Close closes telemetry's files if the telemetry shutdown hook already ran;
// otherwise it signals that battery/log has finished writing app.stop.
func (s logSink) Close() error {
	s.p.closeMu.Lock()
	defer s.p.closeMu.Unlock()
	s.p.logClosed = true
	if !s.p.telStopped {
		return nil
	}
	return s.p.closeFilesLocked()
}

// SpanProcessor returns the processor that records finished spans.
func (p *Plugin) SpanProcessor() sdktrace.SpanProcessor { return spanProcessor{p} }

type spanProcessor struct{ p *Plugin }

func (spanProcessor) OnStart(context.Context, sdktrace.ReadWriteSpan) {}

func (s spanProcessor) OnEnd(span sdktrace.ReadOnlySpan) {
	if proc := s.p.processor.Load(); proc != nil && !s.p.stopped.Load() {
		proc.OnEnd(span)
	}
}

func (spanProcessor) Shutdown(context.Context) error   { return nil }
func (spanProcessor) ForceFlush(context.Context) error { return nil }

// CheckDeployShape warns where telemetry's files, alerts or heartbeat do
// not fit the shape. Each warning only loses history or adds noise.
func (p *Plugin) CheckDeployShape(shape deploy.Shape) []deploy.Finding {
	var out []deploy.Finding
	if shape.Disk == deploy.Ephemeral {
		out = append(out, deploy.Finding{
			Problem: "Telemetry keeps traces, logs and stats in " + p.dir + ", which an ephemeral disk loses on every redeploy.",
			Fix:     "Set telemetry.Config.Dir to a persistent volume and declare the disk persistent, or accept that history starts over at each deploy.",
		})
	}
	if shape.Replicated() && shape.Disk == deploy.Shared {
		out = append(out, deploy.Finding{
			Problem: "If " + p.dir + " is on the shared disk, every replica writes and seals the same telemetry day files.",
			Fix:     "Give each replica its own telemetry.Config.Dir.",
		})
	}
	if shape.Replicated() && !p.cfg.NoAlerts {
		out = append(out, deploy.Finding{
			Problem: fmt.Sprintf("Each of the %d replicas checks telemetry alerts against its own share of the traffic and notifies on its own.", shape.Replicas),
			Fix:     "Set NoAlerts on all but one replica, or alert from a tool that reads every replica.",
		})
	}
	if shape.ScaleToZero && p.heartbeat != nil {
		out = append(out, deploy.Finding{
			Problem: "The telemetry heartbeat stops while the host has the app stopped, so the monitor reports an outage.",
			Fix:     "Drop Heartbeat, or keep one copy running.",
		})
	}
	return out
}
