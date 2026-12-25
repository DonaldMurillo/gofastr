package appgen

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
)

func TestSDKAppPrefixDefaults(t *testing.T) {
	for _, test := range []struct {
		name, spec, settings, flag, want string
		flagSet                          bool
	}{
		{name: "NoSpec"},
		{name: "AppDefault", spec: "app:\n  name: repo\n", want: "/api"},
		{name: "AppCustom", spec: "app:\n  name: repo\n  api_prefix: v2\n", want: "/v2"},
		{name: "AppEmpty", spec: "app:\n  name: repo\n  api_prefix: ''\n"},
		{name: "Setting", spec: "app:\n  name: repo\n", settings: "v3", want: "/v3"},
		{name: "EmptySetting", spec: "app:\n  name: repo\n", settings: "''"},
		{name: "Flag", spec: "app:\n  name: repo\n", settings: "v3", flagSet: true, flag: "v4", want: "/v4"},
		{name: "EmptyFlag", spec: "app:\n  name: repo\n", settings: "v3", flagSet: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			t.Chdir(directory)
			if test.spec != "" {
				clitest.WriteTestFile(t, filepath.Join(directory, "gofastr.yml"), test.spec)
			}
			if test.settings != "" {
				clitest.WriteSettings(t, directory, "codegen:\n  generators:\n    - name: sdk\n      config:\n        api_prefix: "+test.settings+"\n")
			}
			var arguments []string
			if test.flagSet {
				arguments = []string{"--api-prefix=" + test.flag}
			}
			opts, err := parseSDKOptions(arguments)
			if err != nil {
				t.Fatal(err)
			}
			if err := ApplySDKConfigDefaults(&opts); err != nil {
				t.Fatal(err)
			}
			spec, err := buildSDKSpec(sdkFixtureDecls(), &opts)
			if err != nil {
				t.Fatal(err)
			}
			if spec.APIPrefix != test.want {
				t.Fatalf("prefix = %q, want %q", spec.APIPrefix, test.want)
			}
			if !test.flagSet {
				config := codegen.GeneratorConfig{Name: "sdk", Config: map[string]any{}}
				if test.settings != "" {
					prefix := test.settings
					if prefix == "''" {
						prefix = ""
					}
					config.Config["api_prefix"] = prefix
				}
				entry, err := decodeSDKEntry(-1, config)
				if err != nil {
					t.Fatal(err)
				}
				if err := applySDKAppDefaults(directory, &entry); err != nil {
					t.Fatal(err)
				}
				generated, err := buildSDKSpec(sdkFixtureDecls(), &entry)
				if err != nil {
					t.Fatal(err)
				}
				if generated.APIPrefix != test.want {
					t.Fatalf("entry prefix = %q, want %q", generated.APIPrefix, test.want)
				}
			}
		})
	}
}

func TestSDKAppPrefixProgrammaticOverride(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(directory, "gofastr.yml"), "app:\n  name: repo\n")
	opts := SdkOptions{apiPrefix: "owned"}
	if err := applySDKAppDefaults(directory, &opts); err != nil {
		t.Fatal(err)
	}
	if opts.apiPrefix != "owned" {
		t.Fatalf("programmatic prefix overwritten: %q", opts.apiPrefix)
	}
}

func TestSDKAppPrefixMalformedSpec(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(directory, "gofastr.yml"), "app: [not-an-app]\n")
	if err := applySDKAppDefaults(directory, &SdkOptions{}); err == nil {
		t.Fatal("malformed spec silently became an unprefixed SDK")
	}
}

func TestSDKAppPrefixFromJSONSpec(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(directory, "gofastr.json"), `{"app": {"name": "repo"}}`)
	opts := SdkOptions{}
	if err := applySDKAppDefaults(directory, &opts); err != nil {
		t.Fatal(err)
	}
	if opts.apiPrefix != "api" {
		t.Fatalf("gofastr.json prefix = %q, want %q", opts.apiPrefix, "api")
	}
}

// Two root specs left the prefix to probe order (PR #666 review): an
// entity-only gofastr.yml hid a gofastr.json that set api_prefix, and the
// Local client called the unprefixed path. The SDK cannot tell which file
// the app was generated from, so it asks for the prefix instead.
func TestSDKAppPrefixTwoRootSpecs(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(directory, "gofastr.yml"), "entities: []\n")
	clitest.WriteTestFile(t, filepath.Join(directory, "gofastr.json"), `{"app": {"name": "repo", "api_prefix": "v2"}}`)
	if err := applySDKAppDefaults(directory, &SdkOptions{}); err == nil || !strings.Contains(err.Error(), "--api-prefix") {
		t.Fatalf("two root specs: err = %v, want a refusal naming --api-prefix", err)
	}
	opts := SdkOptions{set: map[string]bool{"api-prefix": true}, apiPrefix: "v2"}
	if err := applySDKAppDefaults(directory, &opts); err != nil || opts.apiPrefix != "v2" {
		t.Fatalf("explicit prefix beside two specs: %q, %v", opts.apiPrefix, err)
	}
}

// The Go SDK and the generated CLI call the path framework.App mounts the
// entity API at, whichever spelling of the prefix they were given.
func TestGeneratedClientsUseTheFrameworkAPIMount(t *testing.T) {
	t.Parallel()
	for prefix, want := range map[string]string{
		"v1/api": "/v1/api", "/v1/api/": "/v1/api", "v1//api": "/v1/api", "./v1/api": "/v1/api",
		"v1/api/.": "/v1/api", "v1/x/../api": "/v1/api", " v1/api ": "/v1/api", "": "", "/": "", "./": "",
	} {
		sdk, err := buildSDKSpec(sdkFixtureDecls(), &SdkOptions{name: "app", apiPrefix: prefix})
		if err != nil {
			t.Fatal(err)
		}
		opts := defaultCLIOptions()
		opts.ApiPrefix = prefix
		cli, err := buildCLISpec(cliFixtureDecls(), opts, "example.com/app/entities/client")
		if err != nil {
			t.Fatal(err)
		}
		doc := decodeJSONMap(t, `{"openapi":"3.0.3","servers":[{"url":"https://pets.example/`+strings.TrimSpace(prefix)+`"}],"paths":{"/pets":{"get":{"operationId":"listPets","responses":{"200":{"description":"ok"}}}}}}`)
		served, err := BuildOpenAPICLISpec(doc, defaultCLIOptions(), "example.com/app/internal/client")
		if err != nil {
			t.Fatal(err)
		}
		flagged := defaultCLIOptions()
		flagged.ApiPrefix, flagged.apiPrefixSet = prefix, true
		overridden, err := BuildOpenAPICLISpec(doc, flagged, "example.com/app/internal/client")
		if err != nil {
			t.Fatal(err)
		}
		for name, got := range map[string]string{"go sdk": sdk.APIPrefix, "cli": cli.APIPrefix, "openapi cli servers[0].url": served.APIPrefix, "openapi cli --api-prefix": overridden.APIPrefix} {
			if got != want {
				t.Errorf("%s with prefix %q calls %q, want %q, the framework's mount", name, prefix, got, want)
			}
		}
	}
}
