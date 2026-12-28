package appgen

import (
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/framework"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppSpecRejectsInvisibleEnumChars(t *testing.T) {
	t.Parallel()
	shapes := map[string]string{
		"c1_csi":     "open\u009b31;31mRED",
		"bidi_rlo":   "open\u202eevades",
		"zero_width": "open\u200bsneak",
		"bom":        "open\ufeffbom",
	}
	for label, shape := range shapes {
		bp := appspec.AppSpec{
			App: appspec.AppSpecApp{Name: "app"},
			Entities: []framework.EntityDeclaration{{
				Name: "tickets",
				Fields: []framework.FieldDeclaration{
					{Name: "title", Type: "string"},
					{Name: "status", Type: "string", Values: []string{shape}},
				},
			}},
			Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Type: "page"}},
		}
		if appspec.ValidateAppSpec(bp) != nil {
			continue
		}
		if _, err := RenderAppSpecFiles(bp); err != nil {
			continue
		}
		t.Errorf("SECURITY: [invisible-enum] %s: enum value %q carries a terminal-invisible character and was accepted", label, shape)
	}
}

func TestJSClientBoundsEveryBodyRead(t *testing.T) {
	t.Parallel()
	decl := framework.EntityDeclaration{
		Name:   "posts",
		Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}},
	}
	spec := sdkSpec{
		App: "app", SDKVersion: "0.0.0", GofastrVersion: "dev", Module: "local/app-sdk",
		Decls:    []framework.EntityDeclaration{decl},
		Entities: []cliEntity{buildEntityModel(decl, cliVerbs)},
	}
	js := filesByName(renderSDKJSFiles(spec))["client.js"]
	if js == "" {
		t.Fatal("renderSDKJSFiles emitted no client.js")
	}
	for i, line := range strings.Split(js, "\n") {
		if strings.Contains(line, "resp.text(") || strings.Contains(line, "resp.json(") {
			t.Errorf("SECURITY: [sdkjs-bodycap] emitted client.js buffers response body unbounded (line %d):\n%s", i+1, strings.TrimSpace(line))
		}
	}
}

func seedWalkRootFixtures(t *testing.T, root, outside string) {
	t.Helper()
	mustWriteFile(t, filepath.Join(root, "entities", "real.go"),
		"package entities\nfunc init() { registrars = append(registrars, registrar{order: 3, fn: registerReal}) }\nfunc registerReal(app *framework.App) { app.Entity(\"real\", framework.EntityConfig{Table: \"real\"}) }\n")
	mustWriteFile(t, filepath.Join(root, "screen_real.go"),
		"package main\nfunc init() { screenRegistrars = append(screenRegistrars, screenRegistrar{order: 3, fn: mountReal}) }\nfunc mountReal(site *Site) { site.Register(\"/real-screen\", nil) }\n")
	outsideEntity := filepath.Join(outside, "outsider.go")
	mustWriteFile(t, outsideEntity,
		"package entities\nfunc init() { registrars = append(registrars, registrar{order: 41, fn: registerOutsider}) }\nfunc registerOutsider(app *framework.App) { app.Entity(\"outsider\", framework.EntityConfig{Table: \"outsider\"}) }\n")
	outsideScreen := filepath.Join(outside, "screen_outside.go")
	mustWriteFile(t, outsideScreen,
		"package main\nfunc init() { screenRegistrars = append(screenRegistrars, screenRegistrar{order: 41, fn: mountOutside}) }\nfunc mountOutside(site *Site) { site.Register(\"/outside-screen\", nil) }\n")
	mustNoErr(t, os.Symlink(outsideEntity, filepath.Join(root, "entities", "outsider.go")))
	mustNoErr(t, os.Symlink(outsideScreen, filepath.Join(root, "screen_outside.go")))
}

func TestDirWalksRefuseSymlinkedLeaves(t *testing.T) {
	outside, root := t.TempDir(), t.TempDir()
	seedWalkRootFixtures(t, root, outside)
	routes := registeredScreenRoutes(root)
	if !routes["/real-screen"] || routes["/outside-screen"] {
		t.Errorf("SECURITY: [walkroot] registeredScreenRoutes = %v", routes)
	}
	if got := maxExistingEntityOrder(root); got != 4 {
		t.Errorf("SECURITY: [walkroot] maxExistingEntityOrder = %d, want 4", got)
	}
	if got := maxExistingScreenOrder(root); got != 4 {
		t.Errorf("SECURITY: [walkroot] maxExistingScreenOrder = %d, want 4", got)
	}
	decls, err := PackReadEntities(root)
	mustNoErr(t, err, "PackReadEntities")
	if len(decls) != 1 || decls[0].Name != "real" {
		t.Errorf("SECURITY: [walkroot] PackReadEntities = %v, want only real", decls)
	}
}

func TestEndpointSourceRefusesSymlinkedLeaves(t *testing.T) {
	t.Parallel()
	outside, root := t.TempDir(), t.TempDir()
	mustWriteFile(t, filepath.Join(root, "entities", "real.go"), "package entities\n")
	mustWriteFile(t, filepath.Join(outside, "x.go"), "package entities\n")
	if err := os.Symlink(filepath.Join(outside, "x.go"), filepath.Join(root, "entities", "outsider.go")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	files, err := readEntitiesFiles(root)
	mustNoErr(t, err)
	if _, ok := files["entities/real.go"]; !ok {
		t.Fatalf("control: real.go not read: %v", files)
	}
	if _, ok := files["entities/outsider.go"]; ok {
		t.Error("SECURITY: [walkroot] the endpoint resolver read a leaf symlinked out of the project")
	}
}
