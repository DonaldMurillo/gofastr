package ui

import (
	"context"
	_ "embed"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

//go:embed filedropzone.js
var fileDropzoneJS string

var fileDropzoneBehOnce sync.Once

func ensureFileDropzoneBehavior() {
	fileDropzoneBehOnce.Do(func() {
		registry.RegisterBuiltins(func() {
			_ = registry.RegisterBehavior("filedropzone", fileDropzoneJS,
				registry.Markers("[data-fui-dropzone-preview]"))
		})
	})
}

// FileDropzoneConfig configures a FileDropzone.
type FileDropzoneConfig struct {
	// Name and Label are required; Label names the input and heads the zone.
	Name  string
	Label string
	// Prompt overrides the localized call to action.
	Prompt string
	// Accept lists extensions and MIME types; a file outside them is refused as it is chosen.
	// Windows can report a CSV as a spreadsheet, so list the extension too: ".csv,text/csv".
	Accept   string
	Multiple bool
	Required bool
	Disabled bool
	// ShowPreview adds a thumbnail strip for picked images.
	ShowPreview bool
	// MaxSizeMB is announced in the help text; the server enforces it.
	MaxSizeMB int
	Help      string
	// Error shows below Help (which stays visible), marks the input
	// invalid, and leads its aria-describedby: "<id>-error <id>-help".
	Error string
	ID    string
	Class string

	// ExtraAttrs forwards attributes to the root div; keys the
	// component owns, every data-hui-* key included, are dropped.
	ExtraAttrs html.Attrs

	// Ctx resolves the prompt, size hint and announcements. Nil means English.
	Ctx context.Context
}

func dropzoneInputAttrs(cfg FileDropzoneConfig, id, help string) map[string]string {
	attrs := map[string]string{
		"type":       "file",
		"name":       cfg.Name,
		"id":         id,
		"class":      "fui-drop__input",
		"aria-label": cfg.Label,
	}
	if cfg.Accept != "" {
		attrs["accept"] = cfg.Accept
	}
	for _, flag := range []struct {
		on  bool
		key string
	}{
		{cfg.Multiple, "multiple"},
		{cfg.Required, "required"},
		{cfg.Disabled, "disabled"},
		{cfg.ShowPreview, "data-fui-dropzone-preview"},
	} {
		if flag.on {
			attrs[flag.key] = ""
		}
	}
	var described []string
	if cfg.Error != "" {
		attrs["aria-invalid"] = "true"
		described = append(described, id+"-error")
	}
	if help != "" {
		described = append(described, id+"-help")
	}
	if len(described) > 0 {
		attrs["aria-describedby"] = strings.Join(described, " ")
	}
	return attrs
}

func dropzoneRootAttrs(cfg FileDropzoneConfig, id string, ctx context.Context) map[string]string {
	cls := "fui-drop"
	if cfg.Error != "" {
		cls += " is-error"
	}
	if cfg.Disabled {
		cls += " is-disabled"
	}
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	rootAttrs := headless.LimitDrop(headless.DropHooks(id, stringsForReadOnly(ctx)), cfg.MaxSizeMB, stringsForReadOnly(ctx))
	rootAttrs["data-hui-field"] = ""
	rootAttrs["class"] = cls
	merged := map[string]string{}
	for k, v := range html.SafeExtraAttrs(cfg.ExtraAttrs) {
		if !strings.HasPrefix(strings.ToLower(k), "data-hui-") {
			merged[k] = v
		}
	}
	for k, v := range rootAttrs {
		merged[k] = v
	}
	return merged
}

// FileDropzone renders a hero file-drop surface.
func FileDropzone(cfg FileDropzoneConfig) render.HTML {
	ensureFileDropzoneBehavior()
	headless.EnsureValidityRegistered()
	if cfg.Name == "" {
		panic("ui: FileDropzone requires Name")
	}
	if cfg.Label == "" {
		panic("ui: FileDropzone requires Label")
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	id := cfg.ID
	if id == "" {
		id = cfg.Name
	}
	prompt := dropzonePrompt(cfg, ctx)
	help := dropzoneHelp(cfg, ctx)

	zone := render.Tag("label",
		map[string]string{"for": id, "class": "fui-drop__label-wrap", "data-cui-internal": ""},
		render.Tag("span", map[string]string{
			"class":      "fui-drop__zone",
			"role":       "region",
			"aria-label": cfg.Label,
		},
			render.Tag("input", dropzoneInputAttrs(cfg, id, help)),
			render.Tag("span", map[string]string{"class": "fui-drop__icon", "aria-hidden": "true"},
				render.HTML(dropzoneIcon())),
			render.Tag("span", map[string]string{"class": "fui-drop__label"}, render.Text(cfg.Label)),
			render.Tag("span", map[string]string{"class": "fui-drop__prompt"}, render.Text(prompt)),
		),
	)

	list, status := headless.DropListHooks(), headless.DropStatusHooks()
	clear := headless.DropClearHooks()
	list["class"], status["class"], clear["class"] = "fui-drop__list", "fui-drop__status", "fui-drop__clear"
	children := []render.HTML{zone, render.Tag("ul", list), render.Tag("button", clear, render.Text(stringsForReadOnly(ctx).FileClear)), render.Tag("span", status)}
	if cfg.ShowPreview {
		children = append(children, render.Tag("div", map[string]string{
			"class":                         "fui-drop__previews",
			"data-fui-dropzone-preview-for": id,
			"aria-live":                     "polite",
			"data-cui-internal":             "",
		}))
	}
	if help != "" {
		children = append(children, render.Tag("p", map[string]string{
			"id": id + "-help", "class": "fui-drop__help", "data-cui-internal": "",
		}, render.Text(help)))
	}
	if cfg.Error != "" {
		children = append(children, render.Tag("p", map[string]string{
			"id": id + "-error", "class": "fui-drop__error", "data-hui-field-error": "filled", "data-cui-internal": "",
		}, render.Text(cfg.Error)))
	}
	return dropzoneStyle.WrapHTML(render.Tag("div", dropzoneRootAttrs(cfg, id, ctx), children...))
}

func dropzonePrompt(cfg FileDropzoneConfig, ctx context.Context) string {
	if cfg.Prompt != "" {
		return cfg.Prompt
	}
	if cfg.Multiple {
		return i18nui.DropzoneDropFiles.Text(ctx)
	}
	return i18nui.DropzoneDropFile.Text(ctx)
}

// dropzoneHelp joins the caller's Help with the localized size hint.
func dropzoneHelp(cfg FileDropzoneConfig, ctx context.Context) string {
	if cfg.MaxSizeMB <= 0 {
		return cfg.Help
	}
	if cfg.Help == "" {
		return i18nui.DropzoneMaxSize.Text(ctx, map[string]any{"n": cfg.MaxSizeMB})
	}
	return cfg.Help + i18nui.DropzoneMaxSizeSuffix.Text(ctx, map[string]any{"n": cfg.MaxSizeMB})
}

func dropzoneIcon() string {
	return string(Icon("upload", IconConfig{Size: "40"}))
}

var dropzoneStyle = lazyStyle{name: "ui-dropzone", fn: dropzoneCSS}

func dropzoneCSS(_ style.Theme) string {
	return staticCSS("dropzone.css")
}
