package ui

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// FileUploadConfig configures a file upload.
type FileUploadConfig struct {
	// Name and Label are required; Label is shown inside the drop zone.
	Name  string
	Label string
	// ID is the input's id. Defaults to Name.
	ID string
	// Accept lists extensions and MIME types; a file outside them is refused as it is chosen.
	// Windows can report a CSV as a spreadsheet, so list the extension too: ".csv,text/csv".
	Accept   string
	Multiple bool
	Required bool
	Disabled bool
	// MaxSizeMB is in the hint, and a larger file is refused as it is chosen; the server enforces it.
	MaxSizeMB int
	// Help is shown in the zone beside the size hint.
	Help string
	// Error marks the input invalid and renders below the zone as an alert the input's aria-describedby names.
	Error string
	Class string
	// ExtraAttrs forwards attributes to the root; keys the component owns, every data-hui-* key included, are dropped.
	ExtraAttrs html.Attrs
	// Ctx resolves the drop sentence and announcements. Nil means English.
	Ctx context.Context
}

// FileUpload renders a drag-drop file picker whose zone is a label for the real file input.
func FileUpload(cfg FileUploadConfig) render.HTML {
	headless.EnsureValidityRegistered()
	if cfg.Name == "" {
		panic("ui: FileUpload requires Name")
	}
	if cfg.Label == "" {
		panic("ui: FileUpload requires Label")
	}
	id := cfg.ID
	if id == "" {
		id = cfg.Name
	}
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	prompt := i18nui.FileUploadDrop.Text(ctx)
	if !cfg.Multiple {
		prompt = i18nui.FileUploadDropSingle.Text(ctx)
	}

	field := headless.FileUpload(headless.FileUploadProps{
		Name:      cfg.Name,
		ID:        id,
		Label:     cfg.Label,
		CTA:       prompt,
		Hint:      uploadHelpText(cfg),
		MaxMB:     cfg.MaxSizeMB,
		Clearable: true,
		Accept:    cfg.Accept,
		Multiple:  cfg.Multiple,
		Required:  cfg.Required,
		Disabled:  cfg.Disabled,
		Invalid:   cfg.Error != "",
		Strings:   stringsForReadOnly(ctx),
		DescribedBy: func() string {
			if cfg.Error != "" {
				return id + "-error"
			}
			return ""
		}(),
	}, uploadClasses.get())
	children := []render.HTML{headless.Own(field)}
	if cfg.Error != "" {
		children = append(children, render.Tag("p", html.Attrs{
			"id":                   id + "-error",
			"class":                "fui-upload__error",
			"data-hui-field-error": "filled",
			"data-cui-internal":    "",
		}, render.Text(cfg.Error)))
	}

	cls := "fui-upload-field"
	if cfg.Class != "" {
		cls += " " + cfg.Class
	}
	attrs := map[string]string{}
	for k, v := range html.SafeExtraAttrs(cfg.ExtraAttrs) {
		if strings.HasPrefix(strings.ToLower(k), "data-hui-") {
			continue
		}
		attrs[k] = v
	}
	attrs["class"] = cls
	attrs["data-hui-field"] = ""
	return fileUploadStyle.WrapHTML(render.Tag("div", attrs, children...))
}

// uploadHelpText joins the caller's Help with the localized size hint.
func uploadHelpText(cfg FileUploadConfig) string {
	ctx := cfg.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	bits := []string{}
	if cfg.Help != "" {
		bits = append(bits, cfg.Help)
	}
	if cfg.MaxSizeMB > 0 {
		bits = append(bits, i18nui.FileMaxSize.Text(ctx, map[string]any{"n": cfg.MaxSizeMB}))
	}
	return strings.Join(bits, " · ")
}

var fileUploadStyle = registry.LazyStyle{Name: "ui-fileupload", CSS: fileUploadCSS}

func fileUploadCSS(_ style.Theme) string {
	return staticCSS("fileUpload.css")
}
