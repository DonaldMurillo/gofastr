package framework

import (
	"bytes"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/scrubtest"
)

func openUnreadable(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// pingingPlugin keeps its own database, which the framework never probes.
type pingingPlugin struct{ db *sql.DB }

func (pingingPlugin) Name() string { return "pinging" }

func (p pingingPlugin) Init(*App) error { return p.db.Ping() }

type buildOverDB func(*testing.T, *sql.DB) (*App, error)

// The host opened the database itself, so the driver's error reaches Main
// as the driver worded it, from the build, the boot and the log.
func TestMainHidesAnUnreadableAddress(t *testing.T) {
	for name, build := range map[string]buildOverDB{
		"boot": func(_ *testing.T, db *sql.DB) (*App, error) { return NewApp(WithDB(db)), nil },
		"plugin": func(t *testing.T, db *sql.DB) (*App, error) {
			app := NewApp(WithDB(memDB(t)))
			app.RegisterPlugin(pingingPlugin{db})
			return app, nil
		},
		"build error": func(_ *testing.T, db *sql.DB) (*App, error) { return nil, fmt.Errorf("ping: %w", db.Ping()) },
		"build panic": func(_ *testing.T, db *sql.DB) (*App, error) { panic(db.Ping().Error()) },
	} {
		for args, dsn := range map[string]string{
			"app":                       pgtest.UnreadableDSNs[0],
			"app migrate":               pgtest.UnreadableDSNs[len(pgtest.UnreadableDSNs)-1],
			"app migrate generate init": pgtest.UnreadableDSNs[0],
		} {
			t.Run(name+"/"+args, func(t *testing.T) { checkMainHides(t, build, args, dsn) })
		}
	}
}

func checkMainHides(t *testing.T, build buildOverDB, args, dsn string) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	var sink scrubtest.Sink
	scrubtest.InstallDefault(t, &sink)
	code := runMainFunc(func() (*App, string, error) {
		app, err := build(t, openUnreadable(t, dsn))
		if app != nil {
			app.SetLogger(slog.Default())
		}
		return app, "127.0.0.1:0", err
	}, strings.Fields(args), &stdout, &stderr)
	if code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	pgtest.HidesUnreadableDSN(t, "stderr", stderr.String())
	if logged := fmt.Sprint(sink.Attrs()); strings.Contains(logged, "hunter2") {
		t.Errorf("the log holds the password:\n%s", logged)
	}
}

// These panic while the host's main builds the App, where nothing catches
// them and Go prints the message.
func TestSetupPanicsHideAnUnreadableAddress(t *testing.T) {
	var sink scrubtest.Sink
	scrubtest.InstallDefault(t, &sink)
	for name, setup := range map[string]func(*sql.DB){
		"WithOutbox":   func(db *sql.DB) { NewApp(WithDB(db), WithOutbox()) },
		"WithAuditLog": func(db *sql.DB) { NewApp(WithDB(db)).WithAuditLog(AuditConfig{}) },
		"EntityUI": func(db *sql.DB) {
			NewApp(WithDB(db)).EntityUI(entityui.Extensions{Jobs: &recordingJobs{}})
		},
		"RegisterProcessModule": func(db *sql.DB) {
			NewApp(WithDB(db)).RegisterProcessModule(ProcessModuleDescriptor{Name: "m"}, ApprovedGrants{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				pgtest.HidesUnreadableDSN(t, "panic", fmt.Sprint(recover()))
			}()
			setup(openUnreadable(t, pgtest.UnreadableDSNs[0]))
		})
	}
	if logged := fmt.Sprint(sink.Attrs()); strings.Contains(logged, "hunter2") {
		t.Errorf("the log holds the password:\n%s", logged)
	}
	// Best-effort DetectDialect still logs its probe failure; check that log too.
	_ = DetectDialect(openUnreadable(t, pgtest.UnreadableDSNs[0]))
	pgtest.HidesUnreadableDSN(t, "the log", sink.Get("err"))
}
