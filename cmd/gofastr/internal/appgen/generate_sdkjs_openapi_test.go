package appgen

import (
	"github.com/DonaldMurillo/gofastr/framework"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestJSClientsShareOneSendDo(t *testing.T) {
	opts := SdkOptions{name: "share", sdkVersion: "0.0.1"}
	spec, err := buildSDKSpec([]framework.EntityDeclaration{{
		Name: "posts", Table: "posts",
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}}, &opts)
	mustNoErr(t, err)
	entity := renderSDKJSFiles(spec)[0]
	oaSpec, err := oaSDKSpecFor(t, oaSDKDoc(`{"/ping":{"get":{"operationId":"ping"}}}`))
	mustNoErr(t, err)
	oa := renderOASDKJSFiles(oaSpec)[0]
	for name, f := range map[string]GeneratedFile{"entity": entity, "openapi": oa} {
		if f.Name != "client.js" {
			t.Fatalf("%s: first file is %s, want client.js", name, f.Name)
		}
		if n := strings.Count(f.Content, jsSendDo); n != 1 {
			t.Errorf("%s client.js carries jsSendDo %d times, want once", name, n)
		}
		rest := strings.Replace(f.Content, jsSendDo, "", 1)
		assertNotContains(t, rest, "async do(", "async _send(", "redirect:")
		assertContains(t, f.Content, "const tokenHeader = ")
	}
}

const oaTSUse = `import { Client, APIPrefix, ApiError, type GenerateRequest, type ValidateResult } from "./client.js";

type AdmitsNull<T> = null extends T ? true : false;
export const nullable: [AdmitsNull<Awaited<ReturnType<Client["validateData"]>>>, AdmitsNull<Awaited<ReturnType<Client["uploadOpt"]>>>] = [true, true];

const api = new Client({ baseURL: "https://barc.example.com" + APIPrefix, token: "t", maxBlobBytes: 1024 });

export async function use(): Promise<void> {
  const req: GenerateRequest = { data: "x", symbology: "qr" };
  const png: Blob = await api.generateBarcode(req);
  const zip: Blob = await api.batchZip([req]);
  const v: ValidateResult | null = await api.validateData({ data: "d" });
  if (v !== null) {
    const ok: boolean = v.valid;
    const serial: number | string | undefined = v.serial;
    void ok;
    void serial;
  }
  await api.validateData();
  const spec = await api.getSpec({ symbology: "qr", limit: 1, "X-Trace": "t" });
  const lengths = spec?.lengths;
  await api.postOpt(undefined, { width: 1 });
  await api.postOpt({ dryRun: true }, { width: 1 });
  const n: number | string | null = await api.uploadOpt(undefined, new Blob(["x"]));
  const gone: null = await api.ping();
  void png; void zip; void lengths; void n; void gone;
  try {
    await api.do("GET", "/x");
  } catch (e) {
    if (e instanceof ApiError) {
      const status: number = e.status;
      void status;
    }
  }
}
`

func TestOpenAPISDKTypesCompile(t *testing.T) {
	wantVersion := os.Getenv("GOFASTR_TSC_VERSION")
	tsc, err := exec.LookPath("tsc")
	if err != nil {
		if os.Getenv("GOFASTR_REQUIRE_TSC") != "" {
			t.Fatal("tsc is not on PATH and GOFASTR_REQUIRE_TSC is set")
		}
		t.Skip("tsc is not on PATH")
	}
	got, err := exec.Command(tsc, "--version").Output()
	mustNoErr(t, err, "tsc --version")
	version := strings.TrimSpace(string(got))
	if wantVersion != "" {
		if version != "Version "+wantVersion {
			t.Fatalf("tsc reports %q, but GOFASTR_TSC_VERSION is %s", version, wantVersion)
		}
	} else if !tscSupportsBundler(version) {
		if os.Getenv("GOFASTR_REQUIRE_TSC") != "" {
			t.Fatalf("tsc reports %q, which predates TypeScript 5.0 (--moduleResolution bundler) and GOFASTR_REQUIRE_TSC is set", version)
		}
		t.Skipf("tsc reports %q, which predates TypeScript 5.0 (--moduleResolution bundler)", version)
	}
	out := oaSDKGenerate(t, oaSDKFixture)
	dir := t.TempDir()
	dts := mustReadFile(t, filepath.Join(out, "js", "client.d.ts"))
	for name, content := range map[string]string{"client.d.ts": dts, "use.ts": oaTSUse} {
		mustNoErr(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	cmd := exec.Command(tsc, "--strict", "--noEmit", "--target", "es2022", "--lib", "es2022,dom",
		"--module", "esnext", "--moduleResolution", "bundler", "client.d.ts", "use.ts")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tsc over the generated client.d.ts: %v\n%s\n%s", err, output, dts)
	}
}

func tscSupportsBundler(version string) bool {
	rest, ok := strings.CutPrefix(version, "Version ")
	if !ok {
		return true
	}
	majorStr, _, _ := strings.Cut(rest, ".")
	major, err := strconv.Atoi(majorStr)
	return err != nil || major >= 5
}
