package auditcmd

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
)

func TestAuditTasteHelpAndValidationExits(t *testing.T) {
	origExit := cli.OsExit
	defer func() { cli.OsExit = origExit }()

	runExit := func(args []string) (code int) {
		cli.OsExit = func(c int) {
			code = c
			panic("osExit")
		}
		defer func() {
			if r := recover(); r != nil && r != "osExit" {
				panic(r)
			}
		}()
		runAuditTaste(args)
		return code
	}

	if got := runExit([]string{"--help"}); got != 0 {
		t.Fatalf("audit taste --help exited %d, want 0", got)
	}
	if got := runExit(nil); got != 2 {
		t.Fatalf("bare audit taste exited %d, want 2", got)
	}
	if got := runExit([]string{"bogus"}); got != 2 {
		t.Fatalf("audit taste bogus exited %d, want 2", got)
	}
	if got := runExit([]string{"profile", "--help"}); got != 0 {
		t.Fatalf("audit taste profile --help exited %d, want 0", got)
	}
	if got := runExit([]string{"label", "--better", "only-one.png"}); got != 2 {
		t.Fatalf("audit taste label missing --worse exited %d, want 2", got)
	}
	for _, badLambda := range []string{"NaN", "+Inf", "-Inf", "Inf", "0", "-1"} {
		if got := runExit([]string{"train", "--lambda", badLambda}); got != 2 {
			t.Fatalf("audit taste train --lambda %s exited %d, want 2", badLambda, got)
		}
	}
	for _, badFolds := range []string{"0", "-1", "26", "abc"} {
		if got := runExit([]string{"train", "--folds", badFolds}); got != 2 {
			t.Fatalf("audit taste train --folds %s exited %d, want 2", badFolds, got)
		}
	}
}

func TestExtractTasteVectorRejectsAuditGraphJSON(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit-graph.json")
	if err := os.WriteFile(p, []byte(`{"base_url":"http://127.0.0.1:8080","nodes":[{"id":"n1","taste":{"profile":"default","score":0.9}}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := extractTasteVectorFromInput(p, "light")
	if err == nil || !strings.Contains(err.Error(), "TasteVector/PageSnapshot") {
		t.Fatalf("expected clear error for AuditGraph JSON, got %v", err)
	}
}

func TestExtractTasteVectorAcceptsPartialTasteVectorJSON(t *testing.T) {
	dir := t.TempDir()
	partial := filepath.Join(dir, "partial-taste.json")
	if err := os.WriteFile(partial, []byte(`{"min_body_apca_lc":48.5,"max_pills_per_card":4}`), 0o644); err != nil {
		t.Fatal(err)
	}
	vec, err := extractTasteVectorFromInput(partial, "light")
	if err != nil {
		t.Fatalf("expected partial TasteVector JSON to be accepted, got %v", err)
	}
	if vec.MinBodyAPCALc != 48.5 || vec.MaxPillsPerCard != 4 {
		t.Fatalf("unexpected decoded partial TasteVector: %+v", vec)
	}
}

func TestAuditTasteLabelAndTrainEndToEnd(t *testing.T) {
	dir := t.TempDir()
	writePNG := func(name string, bg, box color.RGBA, boxW, boxH int) string {
		img := image.NewRGBA(image.Rect(0, 0, 640, 400))
		draw.Draw(img, img.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)
		draw.Draw(img, image.Rect(40, 40, 40+boxW, 40+boxH), &image.Uniform{C: box}, image.Point{}, draw.Src)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	good1 := writePNG("good1.png", color.RGBA{255, 255, 255, 255}, color.RGBA{37, 99, 235, 255}, 120, 40)
	bad1 := writePNG("bad1.png", color.RGBA{255, 255, 255, 255}, color.RGBA{255, 0, 128, 255}, 560, 320)
	pairs := filepath.Join(dir, "pairs.jsonl")
	outWeights := filepath.Join(dir, "weights.json")

	for i, app := range []string{"app1", "app1", "app2", "app2"} {
		_ = i
		runAuditTaste([]string{"label", "--better", good1, "--worse", bad1, "--pairs", pairs, "--app", app, "--scheme", "light"})
	}
	if code := clitest.CovT_capExit(t, func() {
		runAuditTaste([]string{"label", "--better", good1, "--worse", bad1, "--pairs", pairs, "--scheme", "drak"})
	}); code != 2 {
		t.Errorf("audit taste label --scheme drak exited %d, want 2", code)
	}
	runAuditTaste([]string{"train", "--pairs", pairs, "--out", outWeights, "--folds", "3"})

	raw, err := os.ReadFile(outWeights)
	if err != nil {
		t.Fatalf("expected trained weights file %s: %v", outWeights, err)
	}
	if !strings.Contains(string(raw), `"base_weights"`) || !strings.Contains(string(raw), `"ensemble"`) {
		t.Fatalf("unexpected weights file content:\n%s", string(raw))
	}
}

func TestParseUIArgsTasteAndVisionFlags(t *testing.T) {
	got := parseUIArgs([]string{
		"--url", "http://127.0.0.1:8080",
		"--taste-profile", "swiss-editorial",
		"--no-taste",
		"--vision-url=http://127.0.0.1:9000/embed",
		"--vision-model", "mobileclip-s0",
	})
	if got.badFlag != "" || got.missingValue != "" {
		t.Fatalf("unexpected parse error: bad=%q missing=%q", got.badFlag, got.missingValue)
	}
	if got.tasteProfile != "swiss-editorial" || !got.noTaste || got.visionURL != "http://127.0.0.1:9000/embed" || got.visionModel != "mobileclip-s0" {
		t.Fatalf("unexpected parsed flags: %+v", got)
	}
}
