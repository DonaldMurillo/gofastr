package config_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/config"
)

type testConfig struct {
	Port     int           `config:"PORT" default:"8080"`
	DBURL    string        `config:"DATABASE_URL" required:"true"`
	Debug    bool          `config:"DEBUG" default:"false"`
	LogLevel string        `config:"LOG_LEVEL" default:"info"`
	Timeout  time.Duration `config:"TIMEOUT" default:"30s"`
	Rate     float64       `config:"RATE" default:"1.5"`
}

func TestLoadFromMap(t *testing.T) {
	var cfg testConfig
	if err := config.Load(&cfg, config.MapSource{
		"PORT": "3000", "DATABASE_URL": "postgres://localhost/test", "DEBUG": "true",
		"LOG_LEVEL": "debug", "TIMEOUT": "60s", "RATE": "2.5",
	}); err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 3000 || cfg.DBURL != "postgres://localhost/test" || !cfg.Debug || cfg.LogLevel != "debug" || cfg.Timeout != 60*time.Second || cfg.Rate != 2.5 {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestLoadDefaults(t *testing.T) {
	var cfg testConfig
	if err := config.Load(&cfg, config.MapSource{"DATABASE_URL": "postgres://localhost/test"}); err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8080 || cfg.Debug || cfg.LogLevel != "info" {
		t.Errorf("defaults = %+v", cfg)
	}
}

func TestLoadRequiredMissing(t *testing.T) {
	if err := config.Load(&testConfig{}, config.MapSource{}); err == nil {
		t.Fatal("expected error for missing required field")
	}
}

func TestLoadNonPointer(t *testing.T) {
	if err := config.Load(testConfig{}); err == nil {
		t.Fatal("expected error for non-pointer")
	}
}

func TestLoadChainedSources(t *testing.T) {
	var cfg testConfig
	if err := config.Load(&cfg, config.ChainedSource{
		config.MapSource{"PORT": "3000"},
		config.MapSource{"PORT": "4000", "DATABASE_URL": "sqlite://test"},
	}); err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 3000 || cfg.DBURL != "sqlite://test" {
		t.Errorf("chained = %+v", cfg)
	}
}

func TestLoadEnvSource(t *testing.T) {
	os.Setenv("TEST_GFASTR_PORT", "9999")
	os.Setenv("TEST_GFASTR_DB", "postgres://env")
	defer os.Unsetenv("TEST_GFASTR_PORT")
	defer os.Unsetenv("TEST_GFASTR_DB")
	var cfg struct {
		Port int    `config:"TEST_GFASTR_PORT"`
		DB   string `config:"TEST_GFASTR_DB"`
	}
	if err := config.Load(&cfg); err != nil || cfg.Port != 9999 || cfg.DB != "postgres://env" {
		t.Fatalf("Load env = %v, %+v", err, cfg)
	}
}

func TestEnvSourceDistinguishesEmpty(t *testing.T) {
	const key = "TEST_GFASTR_EMPTY"
	os.Setenv(key, "")
	defer os.Unsetenv(key)
	if v, ok := (config.EnvSource{}).Get(key); !ok || v != "" {
		t.Fatalf("Get = (%q, %v), want (\"\", true)", v, ok)
	}
}

func TestDurationParsesMillis(t *testing.T) {
	var c struct {
		Ms time.Duration `config:"MS"`
	}
	if err := config.Load(&c, config.MapSource{"MS": "500ms"}); err != nil || c.Ms != 500*time.Millisecond {
		t.Fatalf("Load = %v, Ms = %v", err, c.Ms)
	}
}

func TestDurationParsesNanosAndMicros(t *testing.T) {
	var c struct {
		A time.Duration `config:"A"`
		B time.Duration `config:"B"`
	}
	if err := config.Load(&c, config.MapSource{"A": "100ns", "B": "200us"}); err != nil || c.A != 100*time.Nanosecond || c.B != 200*time.Microsecond {
		t.Fatalf("Load = %v, %+v", err, c)
	}
}

func TestMustLoadPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("MustLoad should panic")
		}
	}()
	config.MustLoad(&testConfig{})
}

func TestRequiredErrorNamesFieldAndKey(t *testing.T) {
	var c struct {
		APIKey string `config:"API_KEY" required:"true"`
	}
	err := config.Load(&c, config.MapSource{})
	if err == nil || !strings.Contains(err.Error(), "APIKey") || !strings.Contains(err.Error(), "API_KEY") {
		t.Fatalf("err = %v", err)
	}
}

func TestNestedStructPrefixed(t *testing.T) {
	type DBConfig struct {
		Host string `config:"HOST" required:"true"`
		Port int    `config:"PORT" default:"5432"`
	}
	var a struct{ DB DBConfig }
	if err := config.Load(&a, config.MapSource{"DB_HOST": "db.example.com", "DB_PORT": "6543"}); err != nil || a.DB.Host != "db.example.com" || a.DB.Port != 6543 {
		t.Fatalf("Load = %v, %+v", err, a.DB)
	}
}

type trackingSource struct{ read bool }

func (s *trackingSource) Get(string) (string, bool) { s.read = true; return "", false }

func TestLoadRejectsValidationOnNestedStructBeforeReading(t *testing.T) {
	type DB struct{ Port int }
	for _, cfg := range []any{
		&struct {
			DB DB `validate:"min=1"`
		}{},
		&struct {
			DB *DB `validate:"min=1"`
		}{},
		&struct {
			DB `validate:"min=1"`
		}{},
		&struct {
			*DB `validate:"unsupported=1"`
		}{},
	} {
		var src trackingSource
		if err := config.Load(cfg, &src); err == nil || !strings.Contains(err.Error(), "field DB") || src.read {
			t.Errorf("Load(%T) = %v, read=%v", cfg, err, src.read)
		}
	}
}

func TestSensitiveValueRedacted(t *testing.T) {
	var c struct {
		Password int `config:"PASSWORD" sensitive:"true"`
	}
	if err := config.Load(&c, config.MapSource{"PASSWORD": "supersecret-not-an-int"}); err == nil || strings.Contains(err.Error(), "supersecret-not-an-int") {
		t.Fatalf("err = %v", err)
	}
}

type validatedConfig struct {
	Name string `config:"NAME"`
}

func (v *validatedConfig) Validate() error {
	if v.Name == "bad" {
		return errors.New("name rejected")
	}
	return nil
}

func TestValidateHookErrors(t *testing.T) {
	var c validatedConfig
	if err := config.Load(&c, config.MapSource{"NAME": "bad"}); err == nil || !strings.Contains(err.Error(), "name rejected") {
		t.Fatalf("err = %v", err)
	}
}

func TestMustLoadPanicsOnValidate(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("MustLoad should panic on Validate error")
		}
	}()
	config.MustLoad(&validatedConfig{}, config.MapSource{"NAME": "bad"})
}

func TestNonSecretParseErrorPreservesChain(t *testing.T) {
	var c struct {
		Port int `config:"PORT"`
	}
	if err := config.Load(&c, config.MapSource{"PORT": "invalid"}); !errors.Is(err, strconv.ErrSyntax) {
		t.Fatalf("err = %v, want ErrSyntax", err)
	}
}

type maskedSecret string

func (maskedSecret) String() string { return "[hidden]" }

func TestSensitiveNamedStringPresetRedacted(t *testing.T) {
	c := struct {
		Token maskedSecret `sensitive:"true"`
		Port  int          `config:"PORT"`
	}{Token: "named-string-credential"} // not-a-secret: fixture
	err := config.Load(&c, config.MapSource{"PORT": string(c.Token)})
	if err == nil || strings.Contains(err.Error(), string(c.Token)) || !strings.Contains(err.Error(), "(redacted)") {
		t.Fatalf("Load = %v", err)
	}
}

type nestedSecretCfg struct {
	DSN   string `config:"DSN" sensitive:"true"`
	Token string `config:"TOKEN" sensitive:"true"`
	Plain string `config:"PLAIN"`
}

func (c *nestedSecretCfg) Validate() error {
	return fmt.Errorf("conn %q with bearer %q (plain %q)", c.DSN, c.Token, c.Plain)
}

func TestPresetSensitiveRedactedInValidator(t *testing.T) {
	for _, src := range []config.MapSource{{}, {"DSN": ""}} {
		c := nestedSecretCfg{DSN: "preset-credential", Plain: "diagnostic-context"}
		err := config.Load(&c, src)
		if err == nil || strings.Contains(err.Error(), c.DSN) || !strings.Contains(err.Error(), "diagnostic-context") {
			t.Fatalf("Load = %v", err)
		}
	}
}

func TestSecretInOtherFieldParseError(t *testing.T) {
	for _, secret := range []string{"parse-credential", `quoted"credential`} {
		var c struct {
			Port  int    `config:"PORT"`
			Token string `config:"TOKEN" sensitive:"true"`
		}
		err := config.Load(&c, config.MapSource{"PORT": secret, "TOKEN": secret})
		if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "(redacted)") || !strings.Contains(err.Error(), "Port") {
			t.Fatalf("Load = %v", err)
		}
	}
}

func TestUnsetSecretIntKeepsParseErrorDigits(t *testing.T) {
	var c struct {
		Secret int `config:"SECRET" sensitive:"true"`
		Port   int `config:"PORT"`
	}
	if err := config.Load(&c, config.MapSource{"PORT": "0-invalid"}); err == nil || !strings.Contains(err.Error(), "0-invalid") || strings.Contains(err.Error(), "(redacted)") {
		t.Fatalf("Load = %v", err)
	}
}

func TestOverriddenSecretDefaultStaysReadable(t *testing.T) {
	var c struct {
		Pin  int `config:"PIN" sensitive:"true" default:"0"`
		Port int `config:"PORT"`
	}
	if err := config.Load(&c, config.MapSource{"PIN": "7", "PORT": "10x0"}); err == nil || !strings.Contains(err.Error(), "10x0") || strings.Contains(err.Error(), "(redacted)") {
		t.Fatalf("Load = %v", err)
	}
}

func TestShortSecretPlaceholderStaysIntact(t *testing.T) {
	var c struct {
		Token string `config:"TOKEN" sensitive:"true"`
		Other string `config:"OTHER" sensitive:"true"`
		Port  int    `config:"PORT"`
	}
	if err := config.Load(&c, config.MapSource{"TOKEN": "a", "OTHER": "aa", "PORT": "aa"}); err == nil || strings.Contains(err.Error(), "(red(redacted)cted)") || !strings.Contains(err.Error(), `"(redacted)"`) {
		t.Fatalf("Load = %v", err)
	}
}

func TestRequiredRejectsEmptyValue(t *testing.T) {
	type cfg struct {
		Secret string `config:"SECRET" required:"true"`
	}
	for _, src := range []config.MapSource{{}, {"SECRET": ""}} {
		if err := config.Load(&cfg{}, src); err == nil || !strings.Contains(err.Error(), "SECRET") {
			t.Errorf("Load(%v) = %v, want SECRET required error", src, err)
		}
	}
	var d struct {
		Port string `config:"PORT" required:"true" default:"8080"`
	}
	if err := config.Load(&d, config.MapSource{}); err != nil || d.Port != "8080" {
		t.Errorf("required+default: %v %q", err, d.Port)
	}
}

type sensitiveCfg struct {
	DBURL  string `config:"DB_URL" sensitive:"true"`
	Nested struct {
		Token string `config:"TOKEN" sensitive:"true"`
	}
	Public string `config:"PUBLIC"`
}

func (c *sensitiveCfg) Validate() error {
	return fmt.Errorf("bad DSN %q / token %q / public %q", c.DBURL, c.Nested.Token, c.Public)
}

func TestSensitiveRedactedInValidator(t *testing.T) {
	const secret = "postgres://u:hunter2@h/db"
	const token = "tok_live_abcdef" // not-a-secret: fixture
	err := config.Load(&sensitiveCfg{}, config.MapSource{"DB_URL": secret, "NESTED_TOKEN": token, "PUBLIC": "not-a-secret"})
	if err == nil {
		t.Fatal("expected validator error")
	}
	for _, leaked := range []string{secret, token, "hunter2"} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("validator error leaked %q: %s", leaked, err)
		}
	}
	if !strings.Contains(err.Error(), "not-a-secret") {
		t.Errorf("lost non-sensitive context: %s", err)
	}
}

func TestRedactLongestSecretFirst(t *testing.T) {
	const dsn = "postgres://svc:hunter2@db.internal:5432/prod?sslmode=require"
	const token = "hunter2" // fixture
	err := config.Load(&nestedSecretCfg{}, config.MapSource{"DSN": dsn, "TOKEN": token, "PLAIN": "diagnostic-context"})
	if err == nil {
		t.Fatal("expected validator error")
	}
	msg := err.Error()
	for _, leaked := range []string{dsn, token, "5432"} {
		if strings.Contains(msg, leaked) {
			t.Errorf("leaked %q in %s", leaked, msg)
		}
	}
	if !strings.Contains(msg, "(redacted)") || !strings.Contains(msg, "diagnostic-context") {
		t.Errorf("bad redaction: %s", msg)
	}
}

type ptrDBConfig struct {
	Host string `config:"HOST"`
	Port int    `config:"PORT"`
}
type ptrValueCfg struct {
	Name string       `config:"NAME" default:"app"`
	DB   ptrDBConfig  `config:"db"`
	Opts *ptrDBConfig `config:"opts"`
}
type ptrNestedCfg struct {
	Outer *ptrValueCfg `config:"outer"`
}

func TestPointerNestedStructBindsOrErrors(t *testing.T) {
	var val ptrValueCfg
	if err := config.Load(&val, config.MapSource{"NAME": "svc", "DB_HOST": "db.internal", "DB_PORT": "5432", "OPTS_HOST": "opts.internal"}); err != nil {
		t.Fatal(err)
	}
	if val.DB.Host != "db.internal" || val.DB.Port != 5432 || val.Opts == nil || val.Opts.Host != "opts.internal" {
		t.Fatalf("val = %+v", val)
	}
	var nested ptrNestedCfg
	if err := config.Load(&nested, config.MapSource{"NAME": "svc"}); err != nil || nested.Outer != nil {
		t.Fatalf("absent keys: %v %+v", err, nested.Outer)
	}
	if err := config.Load(&nested, config.MapSource{"OUTER_DB_HOST": "deep"}); err != nil || nested.Outer == nil || nested.Outer.DB.Host != "deep" {
		t.Fatalf("deep key: %v %+v", err, nested.Outer)
	}
}

type shadowedOneofBase struct {
	Token string `config:"TOKEN" default:"sh4dow" sensitive:"true" validate:"oneof=sh4dow-v2 other"`
}
type shadowedOneofCfg struct {
	shadowedOneofBase
	Token string `config:"TOKEN"`
}

func TestShadowedSensitiveDefaultOneofRedacted(t *testing.T) {
	err := config.Load(&shadowedOneofCfg{}, config.MapSource{"TOKEN": "x"})
	if want := "config: default of shadowed field shadowedOneofBase.Token: must be one of (redacted)-v2 other"; err == nil || err.Error() != want {
		t.Fatalf("Load = %v, want %q", err, want)
	}
}

func TestOtherFieldOneofErrorRedacted(t *testing.T) {
	var c struct {
		Token string `config:"TOKEN" sensitive:"true"`
		Mode  string `config:"MODE" validate:"oneof=alpha-key beta"`
	}
	err := config.Load(&c, config.MapSource{"TOKEN": "alpha-key", "MODE": "gamma"})
	if want := "config: field Mode: must be one of (redacted) beta"; err == nil || err.Error() != want {
		t.Fatalf("Load = %v, want %q", err, want)
	}
}

func TestMalformedRuleHidesSensitiveDefault(t *testing.T) {
	var bad struct {
		Key string `config:"KEY" sensitive:"true" default:"alpha-key" validate:"oneof:alpha-key beta"` // not-a-secret: fixture
	}
	if err := config.Load(&bad, config.MapSource{}); err == nil || strings.Contains(err.Error(), "alpha-key") || !strings.Contains(err.Error(), "field Key") {
		t.Fatalf("Load = %v", err)
	}
	var good struct {
		Key string `config:"KEY" sensitive:"true" default:"alpha-key" validate:"oneof=alpha-key beta"` // not-a-secret: fixture
	}
	if err := config.Load(&good, config.MapSource{}); err != nil || good.Key != "alpha-key" {
		t.Fatalf("Load = %v, Key=%q", err, good.Key)
	}
}

func TestShapeErrorHidesOtherFieldsSecret(t *testing.T) {
	for _, tc := range []struct {
		cfg      any
		wantText string
		forbid   string
	}{
		{&struct {
			Token string `config:"TOKEN" sensitive:"true" default:"alpha-key"` // not-a-secret: fixture
			Mode  string `config:"MODE" validate:"oneof:alpha-key beta"`
		}{}, "field Mode", "alpha-key"},
		{&struct {
			Token string `config:"TOKEN" sensitive:"true" default:"alpha-key"` // not-a-secret: fixture
			Mode  string `config:"MODE" validate:"alpha-key=1"`
		}{}, "unknown name", "alpha-key"},
		{&struct {
			Token string `config:"TOKEN" sensitive:"true" default:"secret"` // not-a-secret: fixture
			Mode  string `config:"MODE" validate:"secret=1"`
		}{}, "unknown name", "secret"},
	} {
		if err := config.Load(tc.cfg, config.MapSource{}); err == nil || strings.Contains(err.Error(), tc.forbid) || !strings.Contains(err.Error(), tc.wantText) {
			t.Fatalf("Load = %v, want %q without %q", err, tc.wantText, tc.forbid)
		}
	}
}

func TestLoadDurationOverflowRejected(t *testing.T) {
	type cfg struct {
		TTL time.Duration `config:"TTL"`
	}
	if err := config.Load(&cfg{}, config.MapSource{"TTL": "9223372036854775807"}); err == nil {
		t.Error("plain-seconds overflow accepted")
	}
	if err := config.Load(&cfg{}, config.MapSource{"TTL": "106752d"}); err == nil {
		t.Error("106752d overflow accepted")
	}
	var ok cfg
	if err := config.Load(&ok, config.MapSource{"TTL": "90s"}); err != nil || ok.TTL != 90*time.Second {
		t.Errorf("90s: %v %v", err, ok.TTL)
	}
}

func TestLoadFloatRejectsNonFinite(t *testing.T) {
	type cfg struct {
		Rate float64 `config:"RATE"`
	}
	for _, v := range []string{"NaN", "Inf", "+Inf", "-Inf", "Infinity"} {
		if err := config.Load(&cfg{}, config.MapSource{"RATE": v}); err == nil {
			t.Errorf("RATE=%s accepted", v)
		}
	}
	for _, tc := range []struct {
		in   string
		want float64
	}{{"1.5", 1.5}, {"1e3", 1000}} {
		var ok cfg
		if err := config.Load(&ok, config.MapSource{"RATE": tc.in}); err != nil || ok.Rate != tc.want {
			t.Errorf("RATE=%s: %v %v", tc.in, err, ok.Rate)
		}
	}
	var nan cfg
	if err := config.Load(&nan, config.MapSource{"RATE": "NaN"}); err == nil && !(nan.Rate < 0 || nan.Rate > 1) {
		t.Errorf("NaN slipped bound check: %v %v", nan.Rate, math.IsNaN(nan.Rate))
	}
}

func TestLoadIntHonorsTargetWidth(t *testing.T) {
	maximum := uint64(^uint(0) >> 1)
	for _, value := range []string{strconv.FormatUint(maximum+1, 10), strconv.FormatUint(maximum+19, 10), "-" + strconv.FormatUint(maximum+2, 10)} {
		var s struct {
			Limit int `config:"LIMIT"`
		}
		if err := config.Load(&s, config.MapSource{"LIMIT": value}); err == nil {
			t.Errorf("LIMIT=%s accepted as %d", value, s.Limit)
		}
	}
	for _, value := range []string{strconv.FormatUint(maximum, 10), "-" + strconv.FormatUint(maximum+1, 10), "0", "31337"} {
		var s struct {
			Limit int `config:"LIMIT"`
		}
		if err := config.Load(&s, config.MapSource{"LIMIT": value}); err != nil || strconv.Itoa(s.Limit) != value {
			t.Errorf("LIMIT=%s: %d %v", value, s.Limit, err)
		}
	}
	var wide struct {
		Limit int64 `config:"LIMIT"`
	}
	if err := config.Load(&wide, config.MapSource{"LIMIT": "4000000001"}); err != nil || wide.Limit != 4000000001 {
		t.Fatalf("int64 = %d %v", wide.Limit, err)
	}
}

type escapedSecretCfg struct {
	Token string `config:"TOKEN" sensitive:"true"`
	Plain string `config:"PLAIN"`
	spell func(string) string
}

func (c *escapedSecretCfg) Validate() error {
	return errors.New("bad token " + c.spell(c.Token) + " (plain " + c.Plain + ")")
}

func checkEscapedSpelling(t *testing.T, name, secret string, spell func(string) string) {
	t.Helper()
	err := config.Load(&escapedSecretCfg{spell: spell}, config.MapSource{"TOKEN": secret, "PLAIN": "diag"})
	if err == nil {
		t.Fatalf("%s: expected validator error", name)
	}
	msg := err.Error()
	for _, frag := range []string{"s3cr", "tail", "ss"} {
		if strings.Contains(msg, frag) {
			t.Errorf("%s leaked %q: %s", name, frag, msg)
		}
	}
	if !strings.Contains(msg, "(redacted)") || !strings.Contains(msg, "diag") {
		t.Errorf("%s bad redaction: %s", name, msg)
	}
}

func TestRedactEscapedSecretSpellings(t *testing.T) {
	const secret = `s3cr"et\pässwörd/tail&x=1`
	jsonSpell := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for name, spell := range map[string]func(string) string{
		"%q":         func(s string) string { return fmt.Sprintf("%q", s) },
		"%+q":        func(s string) string { return fmt.Sprintf("%+q", s) },
		"%#q":        func(s string) string { return fmt.Sprintf("%#q", s) },
		"%v nested":  func(s string) string { return fmt.Sprintf("%q", []string{s}) },
		"json":       jsonSpell,
		"query":      url.QueryEscape,
		"path":       url.PathEscape,
		"raw":        func(s string) string { return s },
		"%q of %q":   func(s string) string { return fmt.Sprintf("%q", fmt.Sprintf("%q", s)) },
		"json of %q": func(s string) string { return jsonSpell(fmt.Sprintf("%q", s)) },
	} {
		checkEscapedSpelling(t, name, secret, spell)
	}
}

type tier string

func (t *tier) UnmarshalText(b []byte) error {
	switch s := string(b); s {
	case "free", "pro":
		*t = tier(s)
		return nil
	}
	return errors.New("unknown tier")
}

func TestLoadBindsTextUnmarshaler(t *testing.T) {
	type cfg struct {
		Level   slog.Level  `config:"LEVEL"`
		Started time.Time   `config:"STARTED"`
		Addr    netip.Addr  `config:"ADDR"`
		Until   *time.Time  `config:"UNTIL"`
		Tier    tier        `config:"TIER"`
		Opt     *netip.Addr `config:"OPT"`
	}
	var c cfg
	err := config.Load(&c, config.MapSource{
		"LEVEL": "debug", "STARTED": "2026-11-02T10:00:00Z", "ADDR": "10.0.0.1",
		"UNTIL": "2026-12-01T00:00:00Z", "TIER": "pro",
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Level != slog.LevelDebug || !c.Started.Equal(time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)) || c.Addr != netip.MustParseAddr("10.0.0.1") || c.Until == nil || !c.Until.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) || c.Tier != "pro" || c.Opt != nil {
		t.Fatalf("c = %+v", c)
	}
	if err := config.Load(&cfg{}, config.MapSource{"TIER": "bogus"}); err == nil {
		t.Fatal("Load bound TIER=bogus")
	}
}
