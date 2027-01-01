package ui

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
)

// FileUploadVariant selects the interactive presentation surface of FileUpload.
type FileUploadVariant string

const (
	// FileUploadDropzone is the default dashed drag-and-drop box.
	FileUploadDropzone FileUploadVariant = ""
	// FileUploadButton renders a compact button trigger ("Add CV" style) paired
	// with the selected file list, optional previews, and status region.
	FileUploadButton FileUploadVariant = "button"
	// FileUploadAvatar renders a circular (or square) avatar preview surface;
	// tapping or dropping on it replaces the image in-place.
	FileUploadAvatar FileUploadVariant = "avatar"
	// FileUploadCover renders a wide banner/cover surface whose background
	// displays the picked (or existing) image with a hover/tap replace overlay.
	FileUploadCover FileUploadVariant = "cover"
)

// FilePreviewMode controls how local image previews are displayed.
type FilePreviewMode string

const (
	FilePreviewNone   FilePreviewMode = ""
	FilePreviewStrip  FilePreviewMode = "strip"
	FilePreviewAvatar FilePreviewMode = "avatar"
	FilePreviewCover  FilePreviewMode = "cover"
)

// FileUploadTransfer configures opt-in XHR upload progress, direct async,
// presigned PUT, or resumable chunked transfers on FileUpload and FileDropzone.
type FileUploadTransfer struct {
	// Mode is "form", "direct", "presigned", or "chunked".
	Mode string
	// URL is the same-origin endpoint for direct, presigned, or chunked transfers.
	URL string
	// AutoUpload begins uploading immediately when valid files are chosen or dropped.
	AutoUpload bool
	// FieldName is the multipart field name in "direct" mode (default "file").
	FieldName string
	// ValueName is the hidden input name written with uploaded storage keys (default input Name).
	ValueName string
	// ChunkSizeKB overrides the chunk size in KiB for "chunked" mode.
	ChunkSizeKB int
}

func (t *FileUploadTransfer) toHeadless() *headless.DropTransferOptions {
	if t == nil {
		return nil
	}
	return &headless.DropTransferOptions{
		Mode:        t.Mode,
		URL:         t.URL,
		AutoUpload:  t.AutoUpload,
		FieldName:   t.FieldName,
		ValueName:   t.ValueName,
		ChunkSizeKB: t.ChunkSizeKB,
	}
}

// FileTriggerConfig configures a standalone native <label for="..."> file trigger
// styled as a button. Works with zero JS and satisfies iOS Safari user-gesture rules.
type FileTriggerConfig struct {
	// For is the target <input type="file"> id. Required.
	For string
	// Label is the visible button text. Required.
	Label string
	// Variant selects the button visual style; defaults to ButtonSecondary.
	Variant ButtonVariant
	// Size selects the button size.
	Size ButtonSize
	// Icon is an optional leading icon name (e.g. "upload", "file-plus").
	Icon       string
	ID         string
	Class      string
	ExtraAttrs html.Attrs
}

// FileTrigger renders a native <label for="..."> styled as a button so callers
// can place a file-picker trigger anywhere relative to a file list or preview.
func FileTrigger(cfg FileTriggerConfig) render.HTML {
	if cfg.For == "" {
		panic("ui: FileTrigger requires For")
	}
	if cfg.Label == "" {
		panic("ui: FileTrigger requires Label")
	}
	variant := cfg.Variant
	if variant == "" {
		variant = ButtonSecondary
	}
	cls := joinNonEmpty(buttonClassTokens(variant, cfg.Size), "fui-file-trigger", cfg.Class)
	var kids []render.HTML
	if cfg.Icon != "" {
		kids = append(kids, Icon(cfg.Icon, IconConfig{Size: "16"}))
	}
	kids = append(kids, fileUploadStyle.WrapHTML(render.Tag("span", map[string]string{"data-cui-internal": ""}, render.Text(cfg.Label))))
	extra := html.Attrs{}
	for k, v := range html.SafeExtraAttrs(cfg.ExtraAttrs) {
		if strings.HasPrefix(strings.ToLower(k), "data-hui-") {
			continue
		}
		extra[k] = v
	}
	out := headless.FileTrigger(headless.FileTriggerProps{
		For:        cfg.For,
		Label:      cfg.Label,
		ID:         cfg.ID,
		ExtraAttrs: extra,
	}, headless.Classes{headless.PartRoot: cls}, kids...)
	return buttonStyle.WrapHTML(out)
}

// FileUploadConfig configures a file upload.
type FileUploadConfig struct {
	// Name and Label are required; Label names the input and labels the surface.
	Name  string
	Label string
	// ID is the input's id. Defaults to Name.
	ID string
	// Variant chooses the presentation surface (dropzone default, button, avatar, or cover).
	Variant FileUploadVariant
	// ButtonLabel overrides the trigger button or hover/tap overlay label (e.g. "Add CV", "Change photo").
	ButtonLabel string
	// Icon sets the icon name for FileUploadButton (defaults to "upload").
	Icon string
	// Square renders FileUploadAvatar with rounded-square corners instead of a circle.
	Square bool
	// Preview enables local CSP-safe data-URL image previews (strip, avatar, or cover).
	Preview FilePreviewMode
	// CurrentPreviewURL displays an existing saved image on SSR and restores it on clear.
	CurrentPreviewURL string
	// Accept lists extensions and MIME types; a file outside them is refused as it is chosen.
	// Windows can report a CSV as a spreadsheet, so list the extension too: ".csv,text/csv".
	Accept   string
	Multiple bool
	Required bool
	Disabled bool
	// MaxSizeMB is in the hint, and a larger file is refused as it is chosen; the server enforces it.
	MaxSizeMB int
	// Append keeps previously selected files when picking or dropping again (requires Multiple).
	Append bool
	// MaxFiles caps the total number of queued files.
	MaxFiles int
	// MaxTotalMB caps the combined size of queued files in MB.
	MaxTotalMB int
	// Paste accepts files pasted from the clipboard while focus is inside the upload root.
	Paste bool
	// Removable renders per-file remove buttons in the selected files list.
	Removable bool
	// Upload enables demand-loaded XHR progress, direct, presigned, or chunked transfers.
	Upload *FileUploadTransfer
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

// FileUpload renders a drag-drop, compact button, avatar, or cover file picker
// built around a native <input type="file"> and composable headless upload hooks.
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
	ctx := bgCtx(cfg.Ctx)
	w := stringsForReadOnly(ctx)

	// Fast path: keep default dropzone markup byte-for-byte identical to the golden fixture.
	if cfg.Variant == FileUploadDropzone && cfg.Preview == FilePreviewNone && cfg.CurrentPreviewURL == "" &&
		!cfg.Append && cfg.MaxFiles == 0 && cfg.MaxTotalMB == 0 && !cfg.Paste && !cfg.Removable && cfg.Upload == nil {
		return renderDefaultFileUpload(cfg, id, ctx, w)
	}

	return renderRichFileUpload(cfg, id, ctx, w)
}

func renderDefaultFileUpload(cfg FileUploadConfig, id string, ctx context.Context, w *headless.Strings) render.HTML {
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
		Strings:   w,
		DescribedBy: func() string {
			if cfg.Error != "" {
				return id + "-error"
			}
			return ""
		}(),
	}, uploadClasses.get())
	return wrapUploadField(cfg, id, headless.Own(field))
}

func renderRichFileUpload(cfg FileUploadConfig, id string, ctx context.Context, w *headless.Strings) render.HTML {
	help := uploadHelpText(cfg)
	hintID := ""
	if help != "" {
		hintID = id + "-accept"
	}
	rootAttrs := uploadRootAttrs(cfg, id, w)
	inputAttrs := uploadInputAttrs(cfg, id, hintID)
	surface := uploadSurface(cfg, id, ctx, help, hintID, w, inputAttrs)

	useCards := cfg.Preview == FilePreviewStrip || cfg.Removable || cfg.Upload != nil
	listAttrs := headless.DropListHooks()
	listAttrs["class"] = "fui-upload__list"
	if useCards {
		listAttrs["class"] += " fui-upload__list--cards"
	}
	clearAttrs := headless.DropClearHooks()
	clearAttrs["class"] = "fui-upload__clear"
	statusAttrs := headless.DropStatusHooks()
	statusAttrs["class"] = "fui-upload__status"

	kids := []render.HTML{surface, render.Tag("input", inputAttrs), render.Tag("ul", listAttrs)}
	if useCards {
		kids = append(kids, uploadCardTemplate(cfg.Preview == FilePreviewStrip, cfg.Removable || cfg.Preview == FilePreviewStrip, cfg.Upload != nil && cfg.Multiple, cfg.Label))
	}
	if prev := uploadStandalonePreview(cfg, id); prev != "" {
		kids = append(kids, prev)
	}
	if cfg.Upload != nil {
		kids = append(kids, uploadTransferControls(w, cfg.Label)...)
	}
	kids = append(kids, render.Tag("button", clearAttrs, render.Text(w.FileClear)), render.Tag("span", statusAttrs))
	return wrapUploadField(cfg, id, render.Tag("div", rootAttrs, kids...))
}

func uploadRootAttrs(cfg FileUploadConfig, id string, w *headless.Strings) map[string]string {
	queue := headless.DropQueueOptions{
		Append:     cfg.Append,
		MaxFiles:   cfg.MaxFiles,
		MaxTotalMB: cfg.MaxTotalMB,
		Paste:      cfg.Paste,
		Removable:  cfg.Removable || cfg.Preview == FilePreviewStrip,
	}
	attrs := headless.LimitDrop(headless.DropHooks(id, w), cfg.MaxSizeMB, w)
	attrs = headless.QueueDrop(attrs, queue, w)
	if cfg.Upload != nil {
		attrs = headless.TransferDrop(attrs, *cfg.Upload.toHeadless(), w)
	}
	attrs["class"] = uploadRootClass(cfg.Variant, cfg.Square)
	attrs["data-cui-internal"] = ""
	return attrs
}

func uploadRootClass(v FileUploadVariant, square bool) string {
	switch v {
	case FileUploadButton:
		return "fui-upload fui-upload--button"
	case FileUploadAvatar:
		if square {
			return "fui-upload fui-upload--avatar fui-upload--square"
		}
		return "fui-upload fui-upload--avatar"
	case FileUploadCover:
		return "fui-upload fui-upload--cover"
	default:
		return "fui-upload"
	}
}

func uploadInputAttrs(cfg FileUploadConfig, id, hintID string) map[string]string {
	attrs := map[string]string{
		"type":              "file",
		"id":                id,
		"name":              cfg.Name,
		"class":             "fui-upload__input",
		"data-cui-internal": "",
	}
	if cfg.Accept != "" {
		attrs["accept"] = cfg.Accept
	}
	for _, flag := range []struct {
		on  bool
		key string
	}{{cfg.Multiple, "multiple"}, {cfg.Required, "required"}, {cfg.Disabled, "disabled"}} {
		if flag.on {
			attrs[flag.key] = ""
		}
	}
	var desc []string
	if cfg.Error != "" {
		attrs["aria-invalid"] = "true"
		desc = append(desc, id+"-error")
	}
	if hintID != "" {
		desc = append(desc, hintID)
	}
	if len(desc) > 0 {
		attrs["aria-describedby"] = strings.Join(desc, " ")
	}
	return attrs
}

func uploadSurface(cfg FileUploadConfig, id string, ctx context.Context, help, hintID string, w *headless.Strings, inputAttrs map[string]string) render.HTML {
	switch cfg.Variant {
	case FileUploadButton:
		return uploadButtonSurface(cfg, id, help, hintID, inputAttrs)
	case FileUploadAvatar, FileUploadCover:
		return uploadMediaSurface(cfg, id, help, hintID, w)
	default:
		return uploadZoneSurface(cfg, id, ctx, help, hintID)
	}
}

func uploadButtonSurface(cfg FileUploadConfig, id, help, hintID string, inputAttrs map[string]string) render.HTML {
	btnLabel := cfg.ButtonLabel
	if btnLabel == "" {
		btnLabel = cfg.Label
	}
	iconName := cfg.Icon
	if iconName == "" {
		iconName = "upload"
	}
	trig := buttonStyle.WrapHTML(headless.FileTrigger(headless.FileTriggerProps{
		For: id, Label: btnLabel,
	}, headless.Classes{
		headless.PartRoot: joinNonEmpty(buttonClassTokens(ButtonSecondary, ""), "fui-file-trigger", "fui-upload__trigger"),
	}, Icon(iconName, IconConfig{Size: "16"}), render.Tag("span", nil, render.Text(btnLabel))))
	rowKids := []render.HTML{trig}
	if help != "" {
		rowKids = append(rowKids, render.Tag("span", map[string]string{"class": "fui-upload__hint", "id": hintID}, render.Text(help)))
	}
	row := render.Tag("div", map[string]string{"class": "fui-upload__trigger-row"}, rowKids...)
	if cfg.ButtonLabel == "" || cfg.ButtonLabel == cfg.Label {
		return row
	}
	labelID := id + "-label"
	inputAttrs["aria-labelledby"] = labelID
	return render.Tag("div", map[string]string{"class": "fui-upload__surface-wrap"},
		render.Tag("span", map[string]string{"class": "fui-upload__label", "id": labelID}, render.Text(cfg.Label)),
		row,
	)
}

func uploadMediaSurface(cfg FileUploadConfig, id, help, hintID string, w *headless.Strings) render.HTML {
	mode := "avatar"
	if cfg.Variant == FileUploadCover {
		mode = "cover"
	}
	overlayLabel := cfg.ButtonLabel
	if overlayLabel == "" {
		overlayLabel = w.FileChange
	}
	prevAttrs := headless.DropPreviewHooks(id, mode, cfg.CurrentPreviewURL)
	prevAttrs["class"] = "fui-upload__preview fui-upload__preview--" + mode
	var initial render.HTML
	if clean := urlsafe.Clean(cfg.CurrentPreviewURL, urlsafe.ImageSource); clean != "" {
		initial = render.Tag("img", map[string]string{"src": clean, "alt": ""})
	}
	placeholder := render.Tag("span", map[string]string{"class": "fui-upload__placeholder"},
		render.Tag("span", map[string]string{"aria-hidden": "true"}, Icon("upload", IconConfig{Size: "24"})),
		render.Tag("span", map[string]string{"class": "fui-upload__label"}, render.Text(cfg.Label)),
	)
	labelAttrs := map[string]string{
		"for":               id,
		"class":             "fui-upload__surface fui-upload__surface--" + mode,
		"data-cui-internal": "",
	}
	surfaceKids := []render.HTML{
		render.Tag("label", labelAttrs,
			render.Tag("span", prevAttrs, initial),
			placeholder,
			render.Tag("span", map[string]string{"class": "fui-upload__overlay"}, render.Text(overlayLabel)),
		),
	}
	if help != "" {
		surfaceKids = append(surfaceKids, render.Tag("span", map[string]string{"class": "fui-upload__hint", "id": hintID}, render.Text(help)))
	}
	return render.Tag("div", map[string]string{"class": "fui-upload__surface-wrap"}, surfaceKids...)
}

func uploadZoneSurface(cfg FileUploadConfig, id string, ctx context.Context, help, hintID string) render.HTML {
	prompt := i18nui.FileUploadDrop.Text(ctx)
	if !cfg.Multiple {
		prompt = i18nui.FileUploadDropSingle.Text(ctx)
	}
	zoneKids := []render.HTML{
		render.Tag("span", map[string]string{"class": "fui-upload__label"}, render.Text(cfg.Label)),
		render.Tag("span", map[string]string{"class": "fui-upload__cta"}, render.Text(prompt)),
	}
	if help != "" {
		zoneKids = append(zoneKids, render.Tag("span", map[string]string{"class": "fui-upload__hint", "id": hintID}, render.Text(help)))
	}
	return render.Tag("label", map[string]string{"for": id, "class": "fui-upload__zone", "data-cui-internal": ""}, zoneKids...)
}

func uploadStandalonePreview(cfg FileUploadConfig, id string) render.HTML {
	if cfg.Preview == FilePreviewNone || cfg.Variant == FileUploadAvatar || cfg.Variant == FileUploadCover {
		return ""
	}
	clean := urlsafe.Clean(cfg.CurrentPreviewURL, urlsafe.ImageSource)
	if cfg.Preview == FilePreviewStrip && clean == "" {
		return ""
	}
	prevAttrs := headless.DropPreviewHooks(id, string(cfg.Preview), cfg.CurrentPreviewURL)
	prevAttrs["class"] = "fui-upload__preview fui-upload__preview--" + string(cfg.Preview)
	var initial render.HTML
	if clean != "" {
		initial = render.Tag("img", map[string]string{"src": clean, "alt": cfg.Label})
	}
	return render.Tag("div", prevAttrs, initial)
}

func uploadProgressSlot(label string, hooks map[string]string) render.HTML {
	delete(hooks, "max")
	delete(hooks, "value")
	hooks["class"] = "fui-upload__progress-slot"
	hooks["data-cui-internal"] = ""
	if label == "" {
		label = "Upload progress"
	}
	return render.Tag("div", hooks, Progress(ProgressConfig{Value: 0, Max: 100, Label: label}))
}

func uploadCardTemplate(withThumb, withRemove, withProgress bool, label string) render.HTML {
	var rowKids []render.HTML
	if withThumb {
		p := headless.DropItemPreviewHooks()
		p["class"] = "fui-upload__card-thumb"
		rowKids = append(rowKids, render.Tag("span", p))
	}
	n := headless.DropItemNameHooks()
	n["class"] = "fui-upload__card-name"
	sz := headless.DropItemSizeHooks()
	sz["class"] = "fui-upload__card-size"
	metaKids := []render.HTML{render.Tag("span", n), render.Tag("span", sz)}
	if withProgress {
		st := headless.DropItemStatusHooks()
		st["class"] = "fui-upload__card-status"
		metaKids = append(metaKids, uploadProgressSlot(label, headless.DropItemProgressHooks()), render.Tag("span", st))
	}
	rowKids = append(rowKids, render.Tag("div", map[string]string{"class": "fui-upload__card-meta"}, metaKids...))
	if withRemove {
		rm := headless.DropItemRemoveHooks()
		rm["class"] = joinNonEmpty(buttonClassTokens(ButtonGhost, ""), "fui-button--icon", "fui-upload__card-remove")
		rowKids = append(rowKids, buttonStyle.WrapHTML(render.Tag("button", rm, render.Text("×"))))
	}
	return render.Tag("template", headless.DropItemTemplateHooks(),
		render.Tag("li", map[string]string{"class": "fui-upload__card"}, rowKids...),
	)
}

func uploadTransferControls(w *headless.Strings, label string) []render.HTML {
	progTxt := headless.DropProgressTextHooks()
	progTxt["class"] = "fui-upload__progress-text"
	start := headless.DropStartHooks()
	start["class"] = cls(buttonClassTokens(ButtonPrimary, ButtonSizeSmall), "fui-upload__action")
	pause := headless.DropPauseHooks()
	pause["class"] = cls(buttonClassTokens(ButtonSecondary, ButtonSizeSmall), "fui-upload__action")
	cancel := headless.DropCancelHooks()
	cancel["class"] = cls(buttonClassTokens(ButtonGhost, ButtonSizeSmall), "fui-upload__action")
	retry := headless.DropRetryHooks()
	retry["class"] = cls(buttonClassTokens(ButtonSecondary, ButtonSizeSmall), "fui-upload__action")
	vals := headless.DropValuesHooks()
	vals["class"] = "fui-upload__values"
	controls := buttonStyle.WrapHTML(render.Tag("div", map[string]string{"class": "fui-upload__controls", "data-cui-internal": ""},
		render.Tag("button", start, render.Text(w.FileStartUpload)),
		render.Tag("button", pause, render.Text(w.FilePause)),
		render.Tag("button", cancel, render.Text(w.FileCancel)),
		render.Tag("button", retry, render.Text(w.FileRetry)),
	))
	return []render.HTML{
		render.Tag("div", map[string]string{"class": "fui-upload__transfer", "data-cui-internal": ""},
			uploadProgressSlot(label, headless.DropProgressHooks()),
			render.Tag("span", progTxt),
			controls,
		),
		render.Tag("div", vals),
	}
}

func wrapUploadField(cfg FileUploadConfig, id string, body render.HTML) render.HTML {
	children := []render.HTML{body}
	if cfg.Error != "" {
		children = append(children, render.Tag("p", html.Attrs{
			"id":                   id + "-error",
			"class":                "fui-upload__error",
			"data-hui-field-error": "filled",
			"data-cui-internal":    "",
		}, render.Text(cfg.Error)))
	}

	cls := cls("fui-upload-field", cfg.Class)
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
	ctx := bgCtx(cfg.Ctx)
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
