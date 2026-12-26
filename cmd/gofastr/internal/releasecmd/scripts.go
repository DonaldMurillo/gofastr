package releasecmd

import (
	_ "embed"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
)

//go:embed install.sh.tmpl
var installShTmpl string

//go:embed install.ps1.tmpl
var installPs1Tmpl string

type scriptBuild struct {
	Platform string
	Arch     string
	File     string
	SHA256   string
}

type scriptValues struct {
	Name        string
	Version     string
	BaseURL     string
	EnvPrefix   string
	Service     bool
	DarwinArm64 bool
	Unix        []scriptBuild
	Windows     []scriptBuild
}

func envPrefix(name string) string { return appgen.CLIEnvPrefix(name) }

func scriptData(res result, opts options) scriptValues {
	v := scriptValues{
		Name:      res.name,
		Version:   opts.version,
		BaseURL:   opts.baseURL,
		EnvPrefix: envPrefix(res.name),
		Service:   opts.service,
	}
	for _, a := range res.artifacts {
		b := scriptBuild{Platform: a.target.String(), Arch: a.target.goarch, File: a.file, SHA256: a.sha256}
		v.DarwinArm64 = v.DarwinArm64 || a.target == target{"darwin", "arm64"}
		if a.target.goos == "windows" {
			v.Windows = append(v.Windows, b)
		} else {
			v.Unix = append(v.Unix, b)
		}
	}
	return v
}

var (
	envPrefixRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	sha256Re    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	fileRe      = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func checkScriptValues(v scriptValues) error {
	ok := nameRe.MatchString(v.Name) &&
		validVersion(v.Version) &&
		urlCharsRe.MatchString(v.BaseURL) && strings.HasPrefix(v.BaseURL, "https://") &&
		envPrefixRe.MatchString(v.EnvPrefix)
	for _, b := range append(append([]scriptBuild{}, v.Unix...), v.Windows...) {
		ok = ok && fileRe.MatchString(b.File) && sha256Re.MatchString(b.SHA256) &&
			fileRe.MatchString(b.Arch) && strings.Count(b.Platform, "/") == 1 && fileRe.MatchString(strings.Replace(b.Platform, "/", "", 1))
	}
	if !ok {
		return fmt.Errorf("release: refusing to write install scripts from a value outside the safe character set")
	}
	return nil
}

func writeScripts(root *outDir, v scriptValues) ([]string, error) {
	if err := checkScriptValues(v); err != nil {
		return nil, err
	}
	var written []string
	render := func(tmpl, name string, mode os.FileMode, crlf bool) error {
		out, err := renderScriptTemplate(tmpl, v)
		if err != nil {
			return fmt.Errorf("release: %s: %v", name, err)
		}
		if crlf {
			out = strings.ReplaceAll(out, "\n", "\r\n")
		}
		if err := writeNew(root, name, []byte(out), mode); err != nil {
			return err
		}
		written = append(written, name)
		return nil
	}
	if len(v.Unix) > 0 {
		//gofastr:allow(worldreadable) the install script is a public download meant to be run, holds no state or secret
		if err := render(installShTmpl, "install.sh", 0o755, false); err != nil {
			return nil, err
		}
	}
	if len(v.Windows) > 0 {
		//gofastr:allow(worldreadable) the install script is a public download, holds no state or secret
		if err := render(installPs1Tmpl, "install.ps1", 0o644, true); err != nil {
			return nil, err
		}
	}
	return written, nil
}

// renderScriptTemplate expands the embedded install.{sh,ps1}.tmpl syntax
// without importing text/template (which disables Go linker method DCE).
func renderScriptTemplate(src string, v scriptValues) (string, error) {
	s, err := expandScriptBlocks(src, v)
	if err != nil {
		return "", err
	}
	r := strings.NewReplacer(
		`{{"${"}}`, "${",
		"{{.Name}}", v.Name,
		"{{.Version}}", v.Version,
		"{{.BaseURL}}", v.BaseURL,
		"{{.EnvPrefix}}", v.EnvPrefix,
	)
	return r.Replace(s), nil
}

func expandScriptBlocks(src string, v scriptValues) (string, error) {
	var out strings.Builder
	out.Grow(len(src))
	rest := src
	for {
		start := strings.Index(rest, "{{-")
		if start < 0 {
			out.WriteString(rest)
			return out.String(), nil
		}
		out.WriteString(strings.TrimRight(rest[:start], " \t\r\n"))
		tagEnd := strings.Index(rest[start:], "}}")
		if tagEnd < 0 {
			return "", fmt.Errorf("unclosed directive")
		}
		tag := strings.TrimSpace(rest[start+3 : start+tagEnd])
		afterTag := rest[start+tagEnd+2:]
		endIdx := strings.Index(afterTag, "{{- end}}")
		if endIdx < 0 {
			return "", fmt.Errorf("unclosed %q block", tag)
		}
		body := strings.TrimRight(afterTag[:endIdx], " \t\r\n")
		if err := writeScriptBlock(&out, tag, body, v); err != nil {
			return "", err
		}
		rest = afterTag[endIdx+len("{{- end}}"):]
	}
}

func writeScriptBlock(out *strings.Builder, tag, body string, v scriptValues) error {
	switch tag {
	case "if .Service":
		if v.Service {
			out.WriteString(body)
		}
	case "if .DarwinArm64":
		if v.DarwinArm64 {
			out.WriteString(body)
		}
	case "range .Unix":
		writeBuildRange(out, body, v.Unix)
	case "range .Windows":
		writeBuildRange(out, body, v.Windows)
	default:
		return fmt.Errorf("unsupported template directive %q", tag)
	}
	return nil
}

func writeBuildRange(out *strings.Builder, body string, builds []scriptBuild) {
	for _, b := range builds {
		r := strings.NewReplacer(
			"{{.Platform}}", b.Platform,
			"{{.Arch}}", b.Arch,
			"{{.File}}", b.File,
			"{{.SHA256}}", b.SHA256,
		)
		out.WriteString(r.Replace(body))
	}
}
