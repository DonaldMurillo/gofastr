package config

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

type scopeRecursiveConfig struct {
	Value string
	Next  *scopeRecursiveConfig
}

func TestRecursiveConfigTerminates(t *testing.T) {
	if os.Getenv("GOFASTR_SCOPE_CONFIG_CHILD") == "1" {
		if Load(&scopeRecursiveConfig{}, MapSource{}) == nil {
			t.Fatal("expected recursive shape error")
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRecursiveConfigTerminates$")
	cmd.Env = append(os.Environ(), "GORACE=atexit_sleep_ms=0", "GOFASTR_SCOPE_CONFIG_CHILD=1")
	if err := cmd.Run(); err != nil {
		t.Fatalf("recursive config did not safely refuse: %v", err)
	}
}

type embedBase struct {
	Port  int    `config:"PORT"`
	Token string `config:"TOKEN" sensitive:"true"`
}
type EmbedPtrBase struct {
	Port int    `config:"PORT"`
	Mode string `config:"MODE" default:"fast"`
}
type embedPtrHidden struct {
	Port int `config:"PORT"`
}
type embedLoop struct {
	*embedLoop
	Port int
}
type EmbedLoop struct {
	*EmbedLoop
	Port int
}
type EmbedPtrNeeds struct {
	Need string `config:"NEED" required:"true"`
	Port int    `config:"PORT"`
}

func TestEmbeddedStructFieldsArePromoted(t *testing.T) {
	var c struct {
		embedBase
		Name string `config:"NAME"`
	}
	if err := Load(&c, MapSource{"PORT": "9000", "TOKEN": "t", "NAME": "n"}); err != nil || c.Port != 9000 || c.Token != "t" || c.Name != "n" {
		t.Fatalf("promoted fields: %v %+v", err, c)
	}
}

func TestEmbeddedPrefixedKeyIsNotRead(t *testing.T) {
	type Base struct {
		Port int `config:"PORT"`
	}
	var c struct{ Base }
	if err := Load(&c, MapSource{"BASE_PORT": "9000"}); err != nil || c.Port != 0 {
		t.Fatalf("BASE_PORT: %v %d", err, c.Port)
	}
	if err := Load(&c, MapSource{"PORT": "9001"}); err != nil || c.Port != 9001 {
		t.Fatalf("PORT: %v %d", err, c.Port)
	}
}

func TestUnexportedEmbedPromotes(t *testing.T) {
	var c struct{ embedBase }
	if err := Load(&c, MapSource{"PORT": "7"}); err != nil || c.Port != 7 {
		t.Fatalf("unexported embed: %v %d", err, c.Port)
	}
}

func TestPointerEmbedAllocatedWhenKeyPresent(t *testing.T) {
	type cfg struct {
		*EmbedPtrBase
		Name string `config:"NAME"`
	}
	var absent, present, prefixed cfg
	if err := Load(&absent, MapSource{"NAME": "x"}); err != nil || absent.EmbedPtrBase != nil {
		t.Fatalf("absent: %v %+v", err, absent.EmbedPtrBase)
	}
	if err := Load(&present, MapSource{"PORT": "8"}); err != nil || present.EmbedPtrBase == nil || present.Port != 8 || present.Mode != "fast" {
		t.Fatalf("present: %v %+v", err, present.EmbedPtrBase)
	}
	if err := Load(&prefixed, MapSource{"EMBEDPTRBASE_PORT": "8"}); err != nil || prefixed.EmbedPtrBase != nil {
		t.Fatalf("prefixed: %v %+v", err, prefixed.EmbedPtrBase)
	}
}

func TestUnexportedPointerEmbed(t *testing.T) {
	type cfg struct{ *embedPtrHidden }
	if err := Load(&cfg{}, MapSource{}); err != nil {
		t.Fatalf("absent: %v", err)
	}
	if err := Load(&cfg{}, MapSource{"PORT": "5"}); err == nil || !strings.Contains(err.Error(), "embedPtrHidden") {
		t.Fatalf("present = %v", err)
	}
	preset := cfg{&embedPtrHidden{}}
	if err := Load(&preset, MapSource{"PORT": "5"}); err != nil || preset.Port != 5 {
		t.Fatalf("preset: %v %d", err, preset.Port)
	}
}

func TestShallowerFieldWins(t *testing.T) {
	type Inner struct {
		Port int `config:"PORT" required:"true"`
	}
	var c struct {
		Inner
		Port int `config:"PORT" default:"80"`
	}
	if err := Load(&c, MapSource{}); err != nil || c.Port != 80 || c.Inner.Port != 0 {
		t.Fatalf("default: %v %+v", err, c)
	}
	if err := Load(&c, MapSource{"PORT": "1"}); err != nil || c.Port != 1 || c.Inner.Port != 0 {
		t.Fatalf("bound: %v %+v", err, c)
	}
}

func TestSameDepthKeyIsAmbiguous(t *testing.T) {
	type A struct {
		Port int `config:"PORT"`
	}
	type B struct {
		Listen int `config:"PORT"`
	}
	type cfg struct {
		A
		B
	}
	for _, src := range []MapSource{{}, {"PORT": "1"}} {
		err := Load(&cfg{}, src)
		if err == nil {
			t.Fatalf("Load(%v) accepted ambiguous PORT", src)
		}
		for _, want := range []string{"PORT", "A.Port", "B.Listen", "ambiguous"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q lacks %q", err, want)
			}
		}
	}
	type C struct{ A }
	type D struct{ A }
	if Load(&struct {
		C
		D
	}{}, MapSource{}) == nil {
		t.Fatal("A promoted twice accepted")
	}
	var r struct {
		A
		B
		Port int `config:"PORT"`
	}
	if err := Load(&r, MapSource{"PORT": "3"}); err != nil || r.Port != 3 {
		t.Fatalf("resolved: %v %+v", err, r)
	}
}

func TestNamedStructFieldKeepsPrefix(t *testing.T) {
	type Base struct {
		Port int `config:"PORT"`
	}
	var c struct{ DB Base }
	if err := Load(&c, MapSource{"PORT": "1", "DB_PORT": "2"}); err != nil || c.DB.Port != 2 {
		t.Fatalf("named: %v %+v", err, c)
	}
	var n struct{ DB struct{ Base } }
	if err := Load(&n, MapSource{"DB_PORT": "3", "DB_BASE_PORT": "4"}); err != nil || n.DB.Port != 3 {
		t.Fatalf("nested: %v %+v", err, n)
	}
	type withDB struct{ Cache Base }
	var o struct{ withDB }
	if err := Load(&o, MapSource{"CACHE_PORT": "5"}); err != nil || o.Cache.Port != 5 {
		t.Fatalf("promoted named: %v %+v", err, o)
	}
}

func TestRequiredPromotedFieldNamesKey(t *testing.T) {
	type Base struct {
		DBURL string `config:"DATABASE_URL" required:"true"`
	}
	err := Load(&struct{ Base }{}, MapSource{"BASE_DATABASE_URL": "x"})
	if err == nil || !strings.Contains(err.Error(), "(DATABASE_URL)") || strings.Contains(err.Error(), "BASE_DATABASE_URL") {
		t.Fatalf("err = %v", err)
	}
}

func TestTaggedEmbedRefused(t *testing.T) {
	type Base struct {
		Port int `config:"PORT"`
	}
	if err := Load(&struct {
		Base `config:"BASE"`
	}{}, MapSource{"PORT": "1"}); err == nil || !strings.Contains(err.Error(), "Base") {
		t.Fatalf("err = %v", err)
	}
}

func TestRecursiveEmbedRefused(t *testing.T) {
	if Load(&embedLoop{}, MapSource{"PORT": "1"}) == nil || Load(&EmbedLoop{}, MapSource{"PORT": "1"}) == nil {
		t.Fatal("recursive embed accepted")
	}
}

func TestPointerEmbedEnforcesEarlierRequired(t *testing.T) {
	if err := Load(&struct{ *EmbedPtrNeeds }{}, MapSource{"PORT": "1"}); err == nil || !strings.Contains(err.Error(), "(NEED)") {
		t.Fatalf("err = %v", err)
	}
}

type shadowDB struct {
	Host string `config:"HOST" default:"localhost"`
}
type shadowBase struct {
	Port int `config:"PORT" default:"8080"`
	DB   shadowDB
}

func (b shadowBase) addr() int { return b.Port }

type Legacy struct {
	Port int `config:"PORT"`
	DB   shadowDB
}

func captureWarnings(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	legacyWarned.Clear()
	t.Cleanup(func() { slog.SetDefault(prev); legacyWarned.Clear() })
	return &buf
}

func TestShadowedFieldTakesItsDefault(t *testing.T) {
	var c struct {
		shadowBase
		Port int `config:"PORT"`
		DB   shadowDB
	}
	if err := Load(&c, MapSource{"PORT": "9", "DB_HOST": "db"}); err != nil {
		t.Fatal(err)
	}
	if c.Port != 9 || c.shadowBase.addr() != 8080 || c.DB.Host != "db" || c.shadowBase.DB.Host != "localhost" {
		t.Errorf("shadowed defaults = %+v", c)
	}
}

func TestShadowedFieldBadDefaultFails(t *testing.T) {
	type Inner struct {
		Port int `config:"PORT" default:"eighty"`
	}
	if err := Load(&struct {
		Inner
		Port int `config:"PORT"`
	}{}, MapSource{"PORT": "1"}); err == nil || !strings.Contains(err.Error(), "eighty") {
		t.Fatalf("err = %v", err)
	}
}

func TestLegacyEmbedKeyWarns(t *testing.T) {
	buf := captureWarnings(t)
	var c struct{ Legacy }
	src := MapSource{"LEGACY_PORT": "1", "LEGACY_DB_HOST": "h"}
	for range 2 {
		if err := Load(&c, src); err != nil {
			t.Fatal(err)
		}
	}
	out := buf.String()
	for _, want := range []string{"key=LEGACY_PORT", "reads=PORT", "key=LEGACY_DB_HOST", "reads=DB_HOST"} {
		if !strings.Contains(out, want) {
			t.Errorf("warnings %q lack %q", out, want)
		}
	}
	if strings.Count(out, "key=LEGACY_PORT") != 1 || c.Port != 0 {
		t.Errorf("count=%d Port=%d", strings.Count(out, "key=LEGACY_PORT"), c.Port)
	}
}

func TestLegacyKeyThroughEmbedChainWarns(t *testing.T) {
	buf := captureWarnings(t)
	type Mid struct{ Legacy }
	if err := Load(&struct{ Mid }{}, MapSource{"MID_LEGACY_PORT": "1"}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "key=MID_LEGACY_PORT") || !strings.Contains(out, "reads=PORT") {
		t.Errorf("warnings = %q", out)
	}
}

func TestLegacyEmbedKeyQuietCases(t *testing.T) {
	buf := captureWarnings(t)
	var o struct {
		Legacy
		Old int `config:"LEGACY_PORT"`
	}
	if err := Load(&o, MapSource{"LEGACY_PORT": "3"}); err != nil || o.Old != 3 {
		t.Fatalf("outer: %v %d", err, o.Old)
	}
	if err := Load(&struct{ Legacy }{}, MapSource{"PORT": "4"}); err != nil {
		t.Fatal(err)
	}
	if err := Load(&struct{ shadowDB }{}, MapSource{"SHADOWDB_HOST": "x"}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("unexpected warnings: %s", buf.String())
	}
}

func TestLegacyKeyOfShadowedFieldWarns(t *testing.T) {
	buf := captureWarnings(t)
	if err := Load(&struct {
		Legacy
		Port int `config:"PORT"`
	}{}, MapSource{"LEGACY_PORT": "5"}); err != nil {
		t.Fatal(err)
	}
	if out := buf.String(); !strings.Contains(out, "key=LEGACY_PORT") || !strings.Contains(out, "shadowed") {
		t.Errorf("warnings = %q", out)
	}
}

func TestShadowedPointerEmbedStaysNil(t *testing.T) {
	type Inner struct {
		Port int `config:"PORT" default:"80"`
	}
	var c struct {
		*Inner
		Port int `config:"PORT"`
	}
	if err := Load(&c, MapSource{"PORT": "1"}); err != nil || c.Inner != nil || c.Port != 1 {
		t.Fatalf("got %v %+v", err, c)
	}
}

func TestShadowedFieldDefaultIsValidated(t *testing.T) {
	type Inner struct {
		Mode string `config:"MODE" default:"loud" validate:"oneof=quiet normal"`
	}
	if err := Load(&struct {
		Inner
		Mode string `config:"MODE"`
	}{}, MapSource{"MODE": "quiet"}); err == nil || !strings.Contains(err.Error(), "must be one of quiet normal") {
		t.Errorf("leaf = %v", err)
	}
	type DB struct {
		Pool int `config:"POOL" default:"500" validate:"max=100"`
	}
	type Base struct{ DB DB }
	if err := Load(&struct {
		Base
		DB struct {
			Pool int `config:"POOL"`
		}
	}{}, MapSource{"DB_POOL": "5"}); err == nil || !strings.Contains(err.Error(), "must be at most 100") {
		t.Errorf("nested = %v", err)
	}
	type NoDefault struct {
		Port int `config:"PORT" validate:"min=1"`
	}
	if err := Load(&struct {
		NoDefault
		Port int `config:"PORT"`
	}{}, MapSource{"PORT": "1"}); err != nil {
		t.Errorf("no default = %v", err)
	}
}

func TestUnboundFieldRuleRefused(t *testing.T) {
	type Inner struct {
		Mode string `config:"MODE" validate:"bogus=1"`
	}
	if err := Load(&struct {
		Inner
		Mode string `config:"MODE"`
	}{}, MapSource{"MODE": "quiet"}); err == nil || !strings.Contains(err.Error(), "validation rule 1 has an unknown name") {
		t.Errorf("shadowed = %v", err)
	}
	type DB struct {
		Pool int `config:"POOL" validate:"oneof=1 2"`
	}
	if err := Load(&struct{ DB *DB }{}, MapSource{}); err == nil || !strings.Contains(err.Error(), "oneof requires a string") {
		t.Errorf("nil pointer = %v", err)
	}
}

func TestShadowedDefaultErrorNamesEmbeddedField(t *testing.T) {
	type Inner struct {
		Mode string `config:"MODE" default:"loud" validate:"oneof=quiet normal"`
	}
	err := Load(&struct {
		Inner
		Mode string `config:"MODE"`
	}{}, MapSource{"MODE": "quiet"})
	if want := "config: default of shadowed field Inner.Mode: must be one of quiet normal"; err == nil || err.Error() != want {
		t.Errorf("leaf = %v, want %q", err, want)
	}
	type DB struct {
		Pool int `config:"POOL" default:"500" validate:"max=100"`
	}
	type Base struct{ DB DB }
	err = Load(&struct {
		Base
		DB struct {
			Pool int `config:"POOL"`
		}
	}{}, MapSource{"DB_POOL": "5"})
	if want := "config: default of shadowed field Base.DB.Pool: must be at most 100"; err == nil || err.Error() != want {
		t.Errorf("nested = %v, want %q", err, want)
	}
}

func TestIntegerBindingHonorsWidth(t *testing.T) {
	for _, text := range []string{"2147483648", "3000000000", "4000000001", "-2147483649"} {
		var dst int32
		if setIntegerField(reflect.ValueOf(&dst).Elem(), text, "LIMIT") == nil {
			t.Errorf("int32 accepted %s as %d", text, dst)
		}
	}
	for _, text := range []string{"2147483647", "-2147483648", "0"} {
		var dst int32
		if err := setIntegerField(reflect.ValueOf(&dst).Elem(), text, "LIMIT"); err != nil {
			t.Errorf("int32 refused %s: %v", text, err)
		}
	}
}

func TestEmptyValueKeepsHostValue(t *testing.T) {
	c := struct {
		Token   string
		Port    int
		Debug   bool
		Timeout time.Duration
	}{"kept", 8080, true, time.Second}
	if err := Load(&c, MapSource{"TOKEN": "", "PORT": "", "DEBUG": "", "TIMEOUT": ""}); err != nil || c.Token != "kept" || c.Port != 8080 || !c.Debug || c.Timeout != time.Second {
		t.Fatalf("empty values mutated config: %v %+v", err, c)
	}
}

func TestEmptyValueStillValidated(t *testing.T) {
	var c struct {
		LogLevel string `config:"LOG_LEVEL" default:"info" validate:"oneof=debug info"`
	}
	if Load(&c, MapSource{"LOG_LEVEL": ""}) == nil {
		t.Fatal("empty LOG_LEVEL passed oneof")
	}
}

func TestDocumentedValidationTags(t *testing.T) {
	for _, src := range []MapSource{{"PORT": "0", "MODE": "info"}, {"PORT": "80", "MODE": "bad"}} {
		var c struct {
			Port int    `validate:"min=1,max=65535"`
			Mode string `validate:"oneof=info debug"`
		}
		if Load(&c, src) == nil {
			t.Fatalf("accepted %v", src)
		}
	}
}

type boundKindCase struct {
	name                    string
	strictFirst, strictLast any
	below, min, max, above  string
	belowBoth, aboveBoth    string
	minBound, maxBound      string
}

func runRepeatedBoundKind(t *testing.T, k boundKindCase) {
	t.Helper()
	for _, order := range []struct {
		name string
		cfg  any
	}{{"strict-first", k.strictFirst}, {"strict-last", k.strictLast}} {
		for _, tc := range []struct{ name, value, want string }{
			{"below-both", k.belowBoth, "must be at least " + k.minBound},
			{"below", k.below, "must be at least " + k.minBound},
			{"min", k.min, ""}, {"max", k.max, ""},
			{"above", k.above, "must be at most " + k.maxBound},
			{"above-both", k.aboveBoth, "must be at most " + k.maxBound},
		} {
			t.Run(k.name+"/"+order.name+"/"+tc.name, func(t *testing.T) {
				err := Load(order.cfg, MapSource{"LIMIT": tc.value})
				if tc.want == "" && err != nil {
					t.Fatalf("Load(%q) = %v, want nil", tc.value, err)
				}
				if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
					t.Fatalf("Load(%q) = %v, want %q", tc.value, err, tc.want)
				}
			})
		}
	}
}

func TestRepeatedBounds(t *testing.T) {
	for _, k := range []boundKindCase{
		{"string", &struct {
			Limit string `validate:"min=2,max=3,min=1,max=4"`
		}{}, &struct {
			Limit string `validate:"min=1,max=4,min=2,max=3"`
		}{}, "é", "éé", "ééé", "éééé", "", "ééééé", "2 characters", "3 characters"},
		{"int", &struct {
			Limit int `validate:"min=5,max=6,min=1,max=7"`
		}{}, &struct {
			Limit int `validate:"min=1,max=7,min=5,max=6"`
		}{}, "1", "5", "6", "7", "0", "8", "5", "6"},
		{"duration", &struct {
			Limit time.Duration `validate:"min=2s,max=3s,min=1s,max=4s"`
		}{}, &struct {
			Limit time.Duration `validate:"min=1s,max=4s,min=2s,max=3s"`
		}{}, "1s", "2s", "3s", "4s", "0s", "5s", "2s", "3s"},
		{"float", &struct {
			Limit float64 `validate:"min=0.5,max=2.5,min=0,max=3"`
		}{}, &struct {
			Limit float64 `validate:"min=0,max=3,min=0.5,max=2.5"`
		}{}, "0.25", "0.5", "2.5", "2.75", "-0.5", "3.5", "0.5", "2.5"},
	} {
		runRepeatedBoundKind(t, k)
	}
}

func runContradictoryKind(t *testing.T, name string, typ reflect.Type, low, maxV, minV, high, atLimit string) {
	t.Helper()
	strict, loose := "min="+minV+",max="+maxV, "min="+low+",max="+high
	for _, tc := range []struct {
		name, tag string
		invalid   bool
	}{
		{"single", strict, true}, {"strict-first", strict + "," + loose, true},
		{"strict-last", loose + "," + strict, true}, {"equal", loose + ",min=" + minV + ",max=" + minV, false},
	} {
		t.Run(name+"/"+tc.name, func(t *testing.T) {
			st := reflect.StructOf([]reflect.StructField{{Name: "Limit", Type: typ, Tag: reflect.StructTag(`validate:"` + tc.tag + `"`)}})
			err := Load(reflect.New(st).Interface(), MapSource{"LIMIT": atLimit})
			if !tc.invalid {
				if err != nil {
					t.Fatalf("equal bounds refused: %v", err)
				}
				return
			}
			if want := "config: field Limit: min=" + minV + " exceeds max=" + maxV; err == nil || err.Error() != want {
				t.Fatalf("Load = %v, want %q", err, want)
			}
		})
	}
}

func TestContradictoryBounds(t *testing.T) {
	for _, k := range []struct {
		name                         string
		typ                          reflect.Type
		low, max, min, high, atLimit string
	}{
		{"string", reflect.TypeFor[string](), "1", "2", "3", "4", "ééé"},
		{"int", reflect.TypeFor[int](), "1", "2", "3", "4", "3"},
		{"int64", reflect.TypeFor[int64](), "1", "9007199254740992", "9007199254740993", "9007199254740994", "9007199254740993"},
		{"duration", reflect.TypeFor[time.Duration](), "1s", "9007199254740992ns", "9007199254740993ns", "9007199254740994ns", "9007199254740993ns"},
		{"float", reflect.TypeFor[float64](), "0.5", "1.5", "2.5", "3.5", "2.5"},
	} {
		runContradictoryKind(t, k.name, k.typ, k.low, k.max, k.min, k.high, k.atLimit)
	}
	t.Run("unbound-nested", func(t *testing.T) {
		var cfg struct {
			Optional *struct {
				Limit int `validate:"min=3,max=2"`
			}
		}
		if err := Load(&cfg, MapSource{}); err == nil || err.Error() != "config: field Limit: min=3 exceeds max=2" {
			t.Fatalf("Load = %v", err)
		}
	})
}

func TestValidationTagsCheckUnboundDefaults(t *testing.T) {
	var c struct {
		Port int `validate:"min=1"`
	}
	if Load(&c, MapSource{}) == nil {
		t.Fatal("unset port zero bypassed min")
	}
	c.Port = 80
	if err := Load(&c, MapSource{}); err != nil {
		t.Fatal(err)
	}
}

func TestDurationBoundsReadAsDurations(t *testing.T) {
	type cfg struct {
		Timeout time.Duration `validate:"min=1s,max=5m"`
	}
	if err := Load(&cfg{}, MapSource{"TIMEOUT": "30s"}); err != nil {
		t.Fatalf("30s refused: %v", err)
	}
	for _, v := range []string{"10m", "500ms"} {
		if Load(&cfg{}, MapSource{"TIMEOUT": v}) == nil {
			t.Fatalf("%s accepted", v)
		}
	}
}

func TestUnappliableValidationRulesRefused(t *testing.T) {
	for _, c := range []any{
		&struct {
			URL string `validate:"required,url"`
		}{"x"},
		&struct {
			On bool `validate:"min=1"`
		}{},
		&struct {
			N int `validate:"oneof=1 2"`
		}{1},
	} {
		if Load(c, MapSource{}) == nil {
			t.Fatalf("%T accepted", c)
		}
	}
}

func TestIntegerBoundsCompareExactly(t *testing.T) {
	if Load(&struct {
		Wait time.Duration `validate:"min=9007199254740993ns"`
	}{}, MapSource{"WAIT": "9007199254740992ns"}) == nil {
		t.Fatal("duration below min accepted")
	}
	var n struct {
		N int64 `validate:"max=9007199254740992"`
	}
	if Load(&n, MapSource{"N": "9007199254740993"}) == nil {
		t.Fatal("int above max accepted")
	}
	if err := Load(&n, MapSource{"N": "9007199254740992"}); err != nil {
		t.Fatalf("int at max refused: %v", err)
	}
}

func TestSweepConfigEnvBool(t *testing.T) {
	for val, want := range map[string]bool{"1": true, "true": true, "TRUE": true, "t": true, "0": false, "false": false, "yes": false, "on": false, "": false} {
		t.Setenv("GOFASTR_SWEEP_ENVBOOL", val)
		if got := EnvBool("GOFASTR_SWEEP_ENVBOOL"); got != want {
			t.Errorf("EnvBool(%q) = %v, want %v", val, got, want)
		}
	}
	if EnvBool("GOFASTR_SWEEP_ENVBOOL_UNSET") {
		t.Error("unset var read true")
	}
}

func TestSweepConfigDefaultSatisfiesRequired(t *testing.T) {
	var cfg struct {
		Port int `config:"PORT" default:"8080" required:"true"`
	}
	if err := Load(&cfg, MapSource{}); err != nil || cfg.Port != 8080 {
		t.Fatalf("Load = %v, Port=%d", err, cfg.Port)
	}
}

func TestSweepConfigSensitiveBadDefaultRedacted(t *testing.T) {
	type base struct {
		Token int `config:"TOKEN" default:"s3cret-not-an-int" sensitive:"true"`
	}
	if err := Load(&struct {
		base
		Token string `config:"TOKEN"`
	}{}, MapSource{"TOKEN": "x"}); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("Load = %v", err)
	}
}

func TestSweepConfigEmptyValueSkipsDefault(t *testing.T) {
	cfg := struct {
		Level string `config:"LEVEL" default:"info"`
	}{"set-by-host"}
	if err := Load(&cfg, MapSource{"LEVEL": ""}); err != nil || cfg.Level != "set-by-host" {
		t.Fatalf("Load = %v, Level=%q", err, cfg.Level)
	}
}

func TestSweepConfigUnknownRuleRefused(t *testing.T) {
	if Load(&struct {
		Name string `config:"NAME" validate:"regex=^a"`
	}{}, MapSource{"NAME": "abc"}) == nil {
		t.Fatal("unknown rule ignored")
	}
}

func TestSweepConfigPointerToNonStructRefused(t *testing.T) {
	n := 0
	if Load(&n, MapSource{}) == nil {
		t.Fatal("Load accepted *int")
	}
}

func TestSweepConfigUntaggedFieldReadsUpperName(t *testing.T) {
	var cfg struct{ Region string }
	if err := Load(&cfg, MapSource{"REGION": "eu", "Region": "us"}); err != nil || cfg.Region != "eu" {
		t.Fatalf("Load = %v, Region=%q", err, cfg.Region)
	}
}

type sweepDB struct {
	Host string `config:"HOST" default:"localhost"`
}
type sweepBase struct{ DB *sweepDB }

func TestSweepConfigShadowedNestedPointerStaysNil(t *testing.T) {
	var cfg struct {
		sweepBase
		DB sweepDB
	}
	if err := Load(&cfg, MapSource{"DB_HOST": "db.internal"}); err != nil || cfg.DB.Host != "db.internal" || cfg.sweepBase.DB != nil {
		t.Fatalf("got %v %+v", err, cfg)
	}
}

type shadowedSecretBase struct {
	Token string `config:"TOKEN" default:"sh4dow-secret" sensitive:"true"`
}
type shadowedSecretCfg struct {
	shadowedSecretBase
	Token string `config:"TOKEN"`
}

func (c *shadowedSecretCfg) Validate() error {
	return fmt.Errorf("token %q rejected", c.shadowedSecretBase.Token)
}

func TestSweepConfigShadowedSensitiveDefaultRedactedInValidator(t *testing.T) {
	var cfg shadowedSecretCfg
	err := Load(&cfg, MapSource{"TOKEN": "x"})
	if cfg.shadowedSecretBase.Token != "sh4dow-secret" || err == nil || strings.Contains(err.Error(), "sh4dow-secret") {
		t.Fatalf("got token=%q err=%v", cfg.shadowedSecretBase.Token, err)
	}
}
