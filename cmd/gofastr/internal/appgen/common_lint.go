package appgen

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
)

// LintOrder selects the position of module collision warnings.
type LintOrder uint8

const ModuleCollisionsFirst LintOrder = 1

// CommonLintFindings returns the shared app-spec warnings, module collisions last unless order asks for them first.
func CommonLintFindings(bp appspec.AppSpec, navRoot string, order ...LintOrder) []string {
	collisions := messages(LintModuleCollision(bp))
	var out []string
	out = append(out, messages(LintOwnerScopedUnique(bp))...)
	out = append(out, messages(LintSignedOutScreens(bp))...)
	out = append(out, messages(LintPostFormsOnScreens(bp))...)
	out = append(out, messages(LintUploadFields(bp))...)
	out = append(out, messages(LintNavHrefs(bp, navRoot))...)
	out = append(out, messages(LintLocaleRoutes(bp))...)
	out = append(out, messages(lintScreenFiles(bp))...)
	out = append(out, messages(lintEndpointFiles(bp))...)
	if slices.Contains(order, ModuleCollisionsFirst) {
		return slices.Insert(out, 0, collisions...)
	}
	return append(out, collisions...)
}

func messages[F interface{ Message() string }](findings []F) []string {
	out := make([]string, len(findings))
	for i, f := range findings {
		out[i] = f.Message()
	}
	return out
}

type screenFileFinding struct {
	Screen, Route, File string
}

func (f screenFileFinding) Message() string {
	return fmt.Sprintf("screen %q is generated into %s. Go reads the end of that name as an operating system, a CPU type or a test and leaves the file out of the other builds, where %s answers 404. Give the screen another name, such as %s_page.", f.Screen, f.File, f.Route, f.Screen)
}

func lintScreenFiles(bp appspec.AppSpec) []screenFileFinding {
	var findings []screenFileFinding
	for _, screen := range bp.Screens {
		file := appspec.ScreenFileName(screen.Name)
		if _, crud := appspec.ScreenEntityRef(screen); !crud && !project.BuiltOnEverySystem(file) {
			findings = append(findings, screenFileFinding{screen.Name, screen.Route, file})
		}
	}
	return findings
}

type endpointFileFinding struct {
	Endpoint, File, Func string
}

func (f endpointFileFinding) Message() string {
	return fmt.Sprintf("endpoint %q has its handler in %s. Go reads the end of that name as an operating system or a CPU type and leaves the file out of the other builds, which then stop at \"undefined: %s\". Give the file another name, such as %s_endpoint.go.", f.Endpoint, f.File, f.Func, strings.TrimSuffix(f.File, ".go"))
}

func lintEndpointFiles(bp appspec.AppSpec) []endpointFileFinding {
	var findings []endpointFileFinding
	for _, e := range bp.Endpoints {
		if file := e.HandlerFile(); !project.BuiltOnEverySystem(path.Base(file)) {
			findings = append(findings, endpointFileFinding{e.Name, file, e.HandlerName()})
		}
	}
	return findings
}
