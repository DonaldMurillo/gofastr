package ui

import (
	"context"
	_ "embed"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

//go:embed filedropzone.js
var fileDropzoneJS string

var fileDropzoneBehOnce sync.Once

func ensureFileDropzoneBehavior() {
	headless.EnsureUploadPreviewRegistered()
	registry.RegisterBuiltinsOnce(&fileDropzoneBehOnce, func() {
		_ = registry.RegisterBehavior("filedropzone", fileDropzoneJS,
			registry.Markers("[data-fui-dropzone-preview]"),
			registry.Requires(headless.UploadPreviewBehaviorName))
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
	// ShowPreview adds a CSP-safe data-URL thumbnail strip for picked images.
	ShowPreview bool
	// PreviewMode selects the preview layout ("strip", "avatar", or "cover").
	// Setting a non-empty PreviewMode also enables preview rendering.
	PreviewMode FilePreviewMode
	// CurrentPreviewURL renders an existing saved preview image and restores it on clear.
	CurrentPreviewURL string
	// MaxSizeMB is announced in the help text; the server enforces it.
	MaxSizeMB int
	// Append keeps previously selected files when picking or dropping again (requires Multiple).
	Append bool
	// MaxFiles caps the total number of queued files.
	MaxFiles int
	// MaxTotalMB caps the combined size of queued files in MB.
	MaxTotalMB int
	// Paste accepts files pasted from the clipboard while focus is inside the dropzone.
	Paste bool
	// Removable renders per-file remove buttons beside each selected file.
	Removable bool
	// Upload enables opt-in demand-loaded XHR progress, direct, presigned, or chunked transfers.
	Upload *FileUploadTransfer
	Help   string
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
	showPreview := cfg.ShowPreview || cfg.PreviewMode != FilePreviewNone
	for _, flag := range []struct {
		on  bool
		key string
	}{
		{cfg.Multiple, "multiple"},
		{cfg.Required, "required"},
		{cfg.Disabled, "disabled"},
		{showPreview, "data-fui-dropzone-preview"},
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
	w := stringsForReadOnly(ctx)
	rootAttrs := headless.LimitDrop(headless.DropHooks(id, w), cfg.MaxSizeMB, w)
	rootAttrs = headless.QueueDrop(rootAttrs, headless.DropQueueOptions{
		Append:     cfg.Append,
		MaxFiles:   cfg.MaxFiles,
		MaxTotalMB: cfg.MaxTotalMB,
		Paste:      cfg.Paste,
		Removable:  cfg.Removable,
	}, w)
	if cfg.Upload != nil {
		rootAttrs = headless.TransferDrop(rootAttrs, *cfg.Upload.toHeadless(), w)
	}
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
	ctx := bgCtx(cfg.Ctx)
	id := cfg.ID
	if id == "" {
		id = cfg.Name
	}
	prompt := dropzonePrompt(cfg, ctx)
	help := dropzoneHelp(cfg, ctx)
	w := stringsForReadOnly(ctx)

	zone := dropzoneZone(cfg, id, prompt, help)
	children := []render.HTML{zone, dropzoneList(cfg)}
	if cfg.Removable || cfg.Upload != nil {
		children = append(children, uploadCardTemplate(false, cfg.Removable, cfg.Upload != nil && cfg.Multiple, cfg.Label))
	}
	if cfg.Upload != nil {
		children = append(children, uploadTransferControls(w, cfg.Label)...)
	}
	clear, status := headless.DropClearHooks(), headless.DropStatusHooks()
	clear["class"], status["class"] = "fui-drop__clear", "fui-drop__status"
	children = append(children, render.Tag("button", clear, render.Text(w.FileClear)), render.Tag("span", status))
	if prev := dropzonePreview(cfg, id); prev != "" {
		children = append(children, prev)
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

func dropzoneZone(cfg FileDropzoneConfig, id, prompt, help string) render.HTML {
	return render.Tag("label",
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
}

func dropzoneList(cfg FileDropzoneConfig) render.HTML {
	list := headless.DropListHooks()
	list["class"] = "fui-drop__list"
	if !cfg.Removable && cfg.Upload == nil {
		return render.Tag("ul", list)
	}
	list["class"] = "fui-drop__list fui-upload__list--cards"
	return fileUploadStyle.WrapHTML(render.Tag("ul", list))
}

func dropzonePreview(cfg FileDropzoneConfig, id string) render.HTML {
	if !cfg.ShowPreview && cfg.PreviewMode == FilePreviewNone {
		return ""
	}
	pAttrs := map[string]string{
		"class":                         "fui-drop__previews",
		"data-fui-dropzone-preview-for": id,
		"aria-live":                     "polite",
		"data-cui-internal":             "",
	}
	if cfg.PreviewMode != FilePreviewNone {
		pAttrs["class"] += " fui-drop__previews--" + string(cfg.PreviewMode)
		pAttrs["data-fui-dropzone-preview-mode"] = string(cfg.PreviewMode)
	}
	var initial render.HTML
	if clean := urlsafe.Clean(cfg.CurrentPreviewURL, urlsafe.ImageSource); clean != "" {
		pAttrs["data-fui-dropzone-preview-current"] = clean
		initial = render.Tag("img", map[string]string{"class": "fui-drop__preview", "src": clean, "alt": cfg.Label})
	}
	return render.Tag("div", pAttrs, initial)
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

var dropzoneStyle = registerStaticCSS("ui-dropzone", "dropzone.css")
