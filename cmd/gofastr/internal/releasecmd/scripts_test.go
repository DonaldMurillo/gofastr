package releasecmd

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
	"text/template"
)

func scriptsFor(t *testing.T, targets ...target) ([]string, string) {
	t.Helper()
	dir := t.TempDir()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res := result{name: "hello"}
	for _, tg := range targets {
		res.artifacts = append(res.artifacts, artifact{target: tg, file: archiveName("hello", "1.0.0", tg), sha256: strings.Repeat("a", 64)})
	}
	written, err := writeScripts(&outDir{root: r}, scriptData(res, options{version: "1.0.0", baseURL: "https://example.com/dl"}))
	if err != nil {
		t.Fatal(err)
	}
	sh, _ := os.ReadFile(dir + "/install.sh")
	return written, string(sh)
}

func TestEachScriptOnlyForItsPlatforms(t *testing.T) {
	if got, _ := scriptsFor(t, target{"linux", "amd64"}); !slices.Equal(got, []string{"install.sh"}) {
		t.Errorf("a Unix-only release wrote %v", got)
	}
	if got, _ := scriptsFor(t, target{"windows", "amd64"}); !slices.Equal(got, []string{"install.ps1"}) {
		t.Errorf("a Windows-only release wrote %v", got)
	}
}

func TestRosettaShellGetsTheArm64Build(t *testing.T) {
	if _, sh := scriptsFor(t, target{"darwin", "amd64"}, target{"darwin", "arm64"}); !strings.Contains(sh, "proc_translated") {
		t.Error("with a darwin/arm64 build, install.sh does not send a Rosetta shell to it")
	}
	if _, sh := scriptsFor(t, target{"darwin", "amd64"}); strings.Contains(sh, "proc_translated") {
		t.Error("with no darwin/arm64 build, install.sh sends a Rosetta shell to one")
	}
}

func TestRenderScriptTemplateMatchesTextTemplate(t *testing.T) {
	shTmpl := template.Must(template.New("install.sh").Parse(installShTmpl))
	ps1Tmpl := template.Must(template.New("install.ps1").Parse(installPs1Tmpl))
	for mask := range 4 {
		v := sampleScriptValues(mask&1 != 0, mask&2 != 0)
		assertScriptTemplateParity(t, "install.sh", installShTmpl, shTmpl, v)
		assertScriptTemplateParity(t, "install.ps1", installPs1Tmpl, ps1Tmpl, v)
	}
}

func sampleScriptValues(svc, arm bool) scriptValues {
	return scriptValues{
		Name:        "my-app",
		Version:     "1.2.3",
		BaseURL:     "https://example.com/releases/v1.2.3",
		EnvPrefix:   "MY_APP",
		Service:     svc,
		DarwinArm64: arm,
		Unix: []scriptBuild{
			{Platform: "darwin/amd64", Arch: "amd64", File: "my-app_1.2.3_darwin_amd64.tar.gz", SHA256: strings.Repeat("a", 64)},
			{Platform: "linux/amd64", Arch: "amd64", File: "my-app_1.2.3_linux_amd64.tar.gz", SHA256: strings.Repeat("b", 64)},
		},
		Windows: []scriptBuild{
			{Platform: "windows/amd64", Arch: "amd64", File: "my-app_1.2.3_windows_amd64.zip", SHA256: strings.Repeat("c", 64)},
		},
	}
}

func assertScriptTemplateParity(t *testing.T, name, src string, tmpl *template.Template, v scriptValues) {
	t.Helper()
	var want bytes.Buffer
	if err := tmpl.Execute(&want, v); err != nil {
		t.Fatal(err)
	}
	got, err := renderScriptTemplate(src, v)
	if err != nil {
		t.Fatalf("%s (svc=%v arm=%v): %v", name, v.Service, v.DarwinArm64, err)
	}
	if got != want.String() {
		t.Fatalf("%s (svc=%v arm=%v) drifted from text/template", name, v.Service, v.DarwinArm64)
	}
}
