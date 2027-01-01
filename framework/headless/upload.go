package headless

import (
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// FileUpload parts.
const (
	PartDropZone         Part = "drop-zone"
	PartDropCTA          Part = "drop-cta"
	PartDropHint         Part = "drop-hint"
	PartDropInput        Part = "drop-input"
	PartDropList         Part = "drop-list"
	PartDropClear        Part = "drop-clear"
	PartDropPreview      Part = "drop-preview"
	PartDropProgress     Part = "drop-progress"
	PartDropProgressText Part = "drop-progress-text"
	PartDropCancel       Part = "drop-cancel"
	PartDropPause        Part = "drop-pause"
	PartDropRetry        Part = "drop-retry"
	PartDropStart        Part = "drop-start"
	PartDropValues       Part = "drop-values"
)

// DropQueueOptions configures multi-file queue management on a drop root.
type DropQueueOptions struct {
	// Append keeps previously selected files when picking or dropping again.
	Append bool
	// MaxFiles caps the total number of queued files. 0 is no limit.
	MaxFiles int
	// MaxTotalMB caps the combined size of all queued files in megabytes. 0 is no limit.
	MaxTotalMB int
	// Paste accepts files pasted from the clipboard while focus is inside the upload root.
	Paste bool
	// Removable renders a per-file remove button beside each queued file.
	Removable bool
}

// DropTransferOptions configures opt-in XHR upload progress, direct async,
// presigned PUT, or resumable chunked transfers on a drop root.
type DropTransferOptions struct {
	// Mode selects the transfer protocol: "form", "direct", "presigned", or "chunked".
	Mode string
	// URL is the same-origin endpoint for direct, presigned, or chunked transfers.
	// Optional in "form" mode (defaults to the enclosing form's action).
	URL string
	// AutoUpload begins transferring as soon as valid files are chosen or dropped.
	AutoUpload bool
	// FieldName is the multipart field name in "direct" mode (defaults to "file").
	FieldName string
	// ValueName is the hidden input name written with uploaded storage key(s) in
	// direct, presigned, and chunked modes (defaults to the file input's name).
	ValueName string
	// ChunkSizeKB overrides the chunk size in KiB for "chunked" mode (0 uses server default).
	ChunkSizeKB int
}

// FileUploadProps is a file picker with a drop target.
type FileUploadProps struct {
	Name string
	// ID is the input's id, which the zone's label points at.
	ID string
	// Label is the instruction inside the zone; CTA its action part.
	Label string
	CTA   string
	// Hint is the accepted types and size, described as ID+"-accept".
	Hint string
	// MaxMB refuses a larger file as it is chosen; the server still checks. 0 is no limit.
	MaxMB int
	// Accept lists extensions and MIME types; a file outside them is refused as it is chosen.
	// Windows can report a CSV as a spreadsheet, so list the extension too: ".csv,text/csv".
	Accept   string
	Multiple bool
	Required bool
	Disabled bool
	// Clearable adds a button that takes the chosen files back.
	Clearable   bool
	Invalid     bool
	DescribedBy string

	// Queue configures optional multi-file accumulation, limits, clipboard paste, and per-file removal.
	Queue DropQueueOptions
	// PreviewMode enables an optional CSP-safe data-URL preview container ("strip", "avatar", or "cover").
	PreviewMode string
	// CurrentPreviewURL renders an existing saved preview image (safe URL only).
	CurrentPreviewURL string
	// ItemTemplate is an optional custom <template data-hui-drop-item-template> cloned per file.
	ItemTemplate render.HTML
	// Transfer enables opt-in demand-loaded XHR progress, direct, presigned, or chunked upload behavior.
	Transfer *DropTransferOptions

	Parts Parts
	// Strings are the words it says; nil means the English defaults.
	Strings *Strings

	ExtraAttrs html.Attrs
}

// FileUpload renders a file input whose label is the drop zone; it panics without Name, ID or Label.
func FileUpload(p FileUploadProps, s Classes) render.HTML {
	b := p.Parts.Box(s)
	requireNonEmpty("FileUpload", "Name", p.Name, "")
	requireNonEmpty("FileUpload", "ID", p.ID, "the zone is a label for it")
	requireNonEmpty("FileUpload", "Label", p.Label, "")
	hintID := ""
	if p.Hint != "" {
		hintID = p.ID + "-accept"
	}
	input := Flag(putKV(Safe(p.ExtraAttrs, "type", "id", "name"), "type", "file", "accept", p.Accept), "multiple", p.Multiple)
	applyControlAttrs(input, p.Name, p.ID, joinClasses2(p.DescribedBy, hintID), p.Required, p.Disabled, p.Invalid)

	w := p.Strings.readOnly()
	cta := p.CTA
	if cta == "" && (p.PreviewMode == "avatar" || p.PreviewMode == "cover") {
		cta = w.FileChange
	}
	zoneKids := []render.HTML{b.El("span", PartText, nil, render.Text(p.Label))}
	if cta != "" {
		zoneKids = append(zoneKids, b.El("span", PartDropCTA, nil, render.Text(cta)))
	}
	if p.Hint != "" {
		zoneKids = append(zoneKids, b.El("span", PartDropHint, kv("id", hintID), render.Text(p.Hint)))
	}

	rootAttrs := LimitDrop(DropHooks(p.ID, p.Strings), p.MaxMB, p.Strings)
	rootAttrs = QueueDrop(rootAttrs, p.Queue, p.Strings)
	if p.Transfer != nil {
		rootAttrs = TransferDrop(rootAttrs, *p.Transfer, p.Strings)
	}

	kids := []render.HTML{
		b.El("label", PartDropZone, internalKV("for", p.ID), zoneKids...),
		b.El("input", PartDropInput, Internal(input)),
		b.El("ul", PartDropList, DropListHooks()),
	}
	if p.ItemTemplate != "" {
		kids = append(kids, p.ItemTemplate)
	}
	if p.PreviewMode != "" {
		var initial render.HTML
		if clean := urlsafe.Clean(p.CurrentPreviewURL, urlsafe.ImageSource); clean != "" {
			initial = render.VoidTag("img", kv("src", clean, "alt", p.Label))
		}
		kids = append(kids, b.El("div", PartDropPreview, DropPreviewHooks(p.ID, p.PreviewMode, p.CurrentPreviewURL), initial))
	}
	if p.Transfer != nil {
		progAttrs := DropProgressHooks()
		progAttrs["aria-label"] = p.Label
		kids = append(kids,
			b.El("progress", PartDropProgress, progAttrs),
			b.El("span", PartDropProgressText, DropProgressTextHooks()),
			b.El("button", PartDropStart, DropStartHooks(), render.Text(w.FileStartUpload)),
			b.El("button", PartDropPause, DropPauseHooks(), render.Text(w.FilePause)),
			b.El("button", PartDropCancel, DropCancelHooks(), render.Text(w.FileCancel)),
			b.El("button", PartDropRetry, DropRetryHooks(), render.Text(w.FileRetry)),
			b.El("div", PartDropValues, DropValuesHooks()),
		)
	}
	if p.Clearable {
		kids = append(kids, b.El("button", PartDropClear, DropClearHooks(), render.Text(w.FileClear)))
	}
	kids = append(kids, b.El("span", PartStatus, DropStatusHooks()))
	return b.El("div", PartRoot, rootAttrs, kids...)
}

// FileTriggerProps configures a standalone native <label for="..."> file trigger.
type FileTriggerProps struct {
	// For is the target file input's id. Required.
	For string
	// Label is the visible text when no custom children are passed.
	Label      string
	ID         string
	Parts      Parts
	ExtraAttrs html.Attrs
}

// FileTrigger renders a native <label for="..."> trigger that activates a file
// input with zero JavaScript and satisfies iOS Safari user-gesture rules.
func FileTrigger(p FileTriggerProps, s Classes, content ...render.HTML) render.HTML {
	requireNonEmpty("FileTrigger", "For", p.For, "the trigger is a native label for a file input")
	if p.Label == "" && len(content) == 0 {
		panic("headless: FileTrigger requires Label or child content")
	}
	ensureUploadBehavior()
	b := p.Parts.Box(s)
	own := Merge(rootAttrs(p.ExtraAttrs, p.ID, "for"), DropTriggerHooks(p.For))
	kids := content
	if len(kids) == 0 {
		kids = []render.HTML{render.Text(p.Label)}
	}
	return b.El("label", PartRoot, own, kids...)
}

// DropHooks returns the attributes the drop module finds a drop root by:
// the root mark, the id of the input it watches and the sentences it says.
func DropHooks(inputID string, s *Strings) html.Attrs {
	ensureUploadBehavior()
	ensureBehavior()
	w := s.readOnly()
	return Mark(kv("data-hui-drop-input", inputID, "data-hui-drop-type", w.FileWrongType, "data-hui-drop-one", w.FileSelected, "data-hui-drop-many", w.FilesSelected), "data-hui-drop")
}

// LimitDrop adds the size limit, in megabytes, to a drop root's hooks. 0 adds nothing.
func LimitDrop(root html.Attrs, maxMB int, s *Strings) html.Attrs {
	if maxMB > 0 {
		root = putKV(root, "data-hui-drop-max", strconv.Itoa(maxMB), "data-hui-drop-big", s.readOnly().FileTooBig)
	}
	return root
}

// QueueDrop attaches optional queue-management hooks (append, count/total limits,
// clipboard paste, per-item removal) to a drop root's attributes.
func QueueDrop(root html.Attrs, opts DropQueueOptions, s *Strings) html.Attrs {
	w := s.readOnly()
	if opts.Append {
		root = Mark(root, "data-hui-drop-append")
	}
	if opts.MaxFiles > 0 {
		root = putKV(root, "data-hui-drop-max-files", strconv.Itoa(opts.MaxFiles), "data-hui-drop-many-err", w.FileTooMany)
	}
	if opts.MaxTotalMB > 0 {
		root = putKV(root, "data-hui-drop-max-total", strconv.Itoa(opts.MaxTotalMB), "data-hui-drop-total-err", w.FileTotalTooBig)
	}
	if opts.Paste {
		root = Mark(root, "data-hui-drop-paste")
	}
	if opts.Removable {
		ensureUploadPreviewBehavior()
		root = putKV(Mark(root, "data-hui-drop-removable"), "data-hui-drop-remove-label", w.FileRemoveOne)
	}
	return root
}

// TransferDrop attaches opt-in XHR upload progress, direct async, presigned PUT,
// or resumable chunked transfer hooks to a drop root's attributes and registers
// the demand-loaded headless-upload-transfer behavior module.
func TransferDrop(root html.Attrs, opts DropTransferOptions, s *Strings) html.Attrs {
	mode := strings.ToLower(strings.TrimSpace(opts.Mode))
	if mode == "" {
		if opts.URL != "" {
			mode = "direct"
		} else {
			mode = "form"
		}
	}
	switch mode {
	case "form", "direct", "presigned", "chunked":
	default:
		panic("headless: TransferDrop Mode must be form, direct, presigned, or chunked, got " + strconv.Quote(opts.Mode))
	}
	if mode != "form" && opts.URL == "" {
		panic("headless: TransferDrop requires URL for " + mode + " mode")
	}
	if opts.URL != "" && !isSameOriginPath(opts.URL) {
		panic("headless: TransferDrop URL " + strconv.Quote(opts.URL) + " must be a same-origin path starting with /")
	}
	ensureUploadTransferBehavior()
	if mode == "form" {
		ensureUploadFormBehavior()
	} else {
		ensureUploadChunkedBehavior()
	}
	w := s.readOnly()
	root = putKV(root,
		"data-hui-upload-mode", mode,
		"data-hui-upload-url", opts.URL,
		"data-hui-upload-field", opts.FieldName,
		"data-hui-upload-value-name", opts.ValueName,
		"data-hui-upload-progress-fmt", w.FileUploading,
		"data-hui-upload-done", w.FileUploadDone,
		"data-hui-upload-paused", w.FileUploadPaused,
		"data-hui-upload-canceled", w.FileUploadCanceled,
		"data-hui-upload-failed", w.FileUploadFailed,
		"data-hui-upload-pause-label", w.FilePause,
		"data-hui-upload-resume-label", w.FileResume,
	)
	if opts.AutoUpload {
		root = Mark(root, "data-hui-upload-auto")
	}
	if opts.ChunkSizeKB > 0 {
		root = putKV(root, "data-hui-upload-chunk-kb", strconv.Itoa(opts.ChunkSizeKB))
	}
	return root
}

func isSameOriginPath(u string) bool {
	return strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//") && !strings.ContainsAny(u, "\\\r\n")
}

// DropTriggerHooks returns the attributes for a standalone native <label for="..."> file trigger.
func DropTriggerHooks(inputID string) html.Attrs {
	ensureUploadBehavior()
	return Mark(kv("for", inputID), "data-hui-drop-trigger")
}

// DropPreviewHooks returns the attributes for a CSP-safe data-URL image preview container.
// Mode must be "", "strip", "avatar", or "cover".
func DropPreviewHooks(inputID, mode, currentURL string) html.Attrs {
	ensureUploadBehavior()
	ensureUploadPreviewBehavior()
	if mode == "" {
		mode = "strip"
	}
	switch mode {
	case "strip", "avatar", "cover":
	default:
		panic("headless: DropPreviewHooks mode must be strip, avatar, or cover, got " + strconv.Quote(mode))
	}
	attrs := kv("data-hui-drop-preview-for", inputID, "data-hui-drop-preview-mode", mode)
	if clean := urlsafe.Clean(currentURL, urlsafe.ImageSource); clean != "" {
		attrs["data-hui-drop-preview-current"] = clean
		attrs["data-hui-drop-preview-state"] = "ready"
	} else {
		attrs["data-hui-drop-preview-state"] = "empty"
	}
	return Internal(attrs)
}

// DropItemTemplateHooks returns the attributes for a custom per-file <template> inside a drop root.
func DropItemTemplateHooks() html.Attrs {
	ensureUploadPreviewBehavior()
	return Internal(Mark(nil, "data-hui-drop-item-template"))
}

// DropItemNameHooks marks the filename slot inside a custom file item template.
func DropItemNameHooks() html.Attrs { return Internal(Mark(nil, "data-hui-drop-item-name")) }

// DropItemSizeHooks marks the formatted byte-size slot inside a custom file item template.
func DropItemSizeHooks() html.Attrs { return Internal(Mark(nil, "data-hui-drop-item-size")) }

// DropItemPreviewHooks marks the image preview slot inside a custom file item template.
func DropItemPreviewHooks() html.Attrs {
	ensureUploadPreviewBehavior()
	return Internal(Mark(nil, "data-hui-drop-item-preview"))
}

// DropItemRemoveHooks marks the per-file remove button inside a custom file item template.
func DropItemRemoveHooks() html.Attrs {
	return Internal(Mark(kv("type", "button"), "data-hui-drop-item-remove"))
}

// DropItemProgressHooks marks a per-file <progress> element inside a custom file item template.
func DropItemProgressHooks() html.Attrs {
	return Internal(Mark(kv("max", "100", "value", "0"), "data-hui-drop-item-progress"))
}

// DropItemStatusHooks marks a per-file status text slot inside a custom file item template.
func DropItemStatusHooks() html.Attrs { return Internal(Mark(nil, "data-hui-drop-item-status")) }

// DropProgressHooks returns the attributes for the native <progress> bar updated during transfers.
func DropProgressHooks() html.Attrs {
	return Internal(Mark(kv("max", "100", "value", "0"), "hidden", "data-hui-upload-progress"))
}

// DropProgressTextHooks returns the attributes for the live progress readout beside the progress bar.
func DropProgressTextHooks() html.Attrs {
	return Internal(Mark(nil, "hidden", "data-hui-upload-progress-text"))
}

// DropCancelHooks returns the attributes for the button that aborts an active upload.
func DropCancelHooks() html.Attrs {
	return Internal(Mark(kv("type", "button"), "hidden", "data-hui-upload-cancel"))
}

// DropPauseHooks returns the attributes for the button that pauses/resumes a chunked upload.
func DropPauseHooks() html.Attrs {
	ensureUploadChunkedBehavior()
	return Internal(Mark(kv("type", "button"), "hidden", "data-hui-upload-pause"))
}

// DropRetryHooks returns the attributes for the button that retries a failed upload.
func DropRetryHooks() html.Attrs {
	return Internal(Mark(kv("type", "button"), "hidden", "data-hui-upload-retry"))
}

// DropStartHooks returns the attributes for the button that starts a manual async upload.
func DropStartHooks() html.Attrs {
	return Internal(Mark(kv("type", "button"), "hidden", "data-hui-upload-start"))
}

// DropValuesHooks returns the attributes for the hidden-input container that stores uploaded keys.
func DropValuesHooks() html.Attrs {
	return Internal(Mark(nil, "data-hui-upload-values"))
}

// DropClearHooks returns the attributes of the button that takes chosen files back; its words are Strings.FileClear.
func DropClearHooks() html.Attrs {
	return Internal(Mark(kv("type", "button"), "hidden", "data-hui-drop-clear"))
}

// DropListHooks returns the attributes of the list the drop module fills with the picked names.
func DropListHooks() html.Attrs { return Internal(Mark(kv("role", "list"), "data-hui-drop-list")) }

// DropStatusHooks returns the attributes of the status the drop module announces a pick in.
func DropStatusHooks() html.Attrs {
	return Internal(Mark(kv("role", "status"), "data-hui-drop-status"))
}

func registerSpec_upload_1() {
	registerBuiltin(Spec{
		Name: "FileUpload",
		Anatomy: []Part{
			PartRoot, PartDropZone, PartText, PartDropCTA, PartDropHint, PartDropInput,
			PartDropList, PartDropPreview, PartDropProgress, PartDropProgressText,
			PartDropStart, PartDropPause, PartDropCancel, PartDropRetry, PartDropValues,
			PartDropClear, PartStatus,
		},
		Hooks: []string{
			"data-hui-drop", "data-hui-drop-input", "data-hui-drop-list", "data-hui-drop-status",
			"data-hui-drop-one", "data-hui-drop-many", "data-hui-drop-type", "data-hui-drop-max",
			"data-hui-drop-big", "data-hui-drop-clear",
			"data-hui-drop-append", "data-hui-drop-max-files", "data-hui-drop-many-err",
			"data-hui-drop-max-total", "data-hui-drop-total-err", "data-hui-drop-paste",
			"data-hui-drop-removable", "data-hui-drop-remove-label",
			"data-hui-drop-item-template", "data-hui-drop-item-name", "data-hui-drop-item-size",
			"data-hui-drop-item-preview", "data-hui-drop-item-remove",
			"data-hui-drop-item-progress", "data-hui-drop-item-status",
			"data-hui-drop-preview-for", "data-hui-drop-preview-mode",
			"data-hui-drop-preview-current", "data-hui-drop-preview-state",
			"data-hui-upload-mode", "data-hui-upload-url", "data-hui-upload-auto",
			"data-hui-upload-field", "data-hui-upload-value-name", "data-hui-upload-chunk-kb",
			"data-hui-upload-progress-fmt", "data-hui-upload-done", "data-hui-upload-paused",
			"data-hui-upload-canceled", "data-hui-upload-failed",
			"data-hui-upload-pause-label", "data-hui-upload-resume-label",
			"data-hui-upload-progress", "data-hui-upload-progress-text",
			"data-hui-upload-cancel", "data-hui-upload-pause", "data-hui-upload-retry",
			"data-hui-upload-start", "data-hui-upload-values",
		},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return FileUpload(FileUploadProps{Name: "seam-upload", ID: "seam-upload", Label: "Drag an archive here, or ", CTA: "choose a file", Clearable: true, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			rmAttrs := DropItemRemoveHooks()
			if c := s.Class(PartDropClear); c != "" {
				rmAttrs["class"] = c
			}
			tpl := render.Tag("template", DropItemTemplateHooks(),
				render.Tag("li", nil,
					render.Tag("span", DropItemPreviewHooks()),
					render.Tag("span", DropItemNameHooks()),
					render.Tag("span", DropItemSizeHooks()),
					render.Tag("progress", DropItemProgressHooks()),
					render.Tag("span", DropItemStatusHooks()),
					render.Tag("button", rmAttrs, render.Text("×")),
				),
			)
			return []Case{
				specCase("with a hint", "the zone is a label around a real input, so the whole target opens the picker — and the call to action is styled text, because a button inside a label swallows the label's click",
					FileUpload(FileUploadProps{Name: "backup", ID: "backup", Label: "Drag an archive here, or ", CTA: "choose a file", Hint: ".tar.gz up to 2 GB", Accept: ".tar.gz"}, s)),
				specCase("with a limit", "a file over the limit is refused as it is chosen, and the chosen one can be taken back",
					FileUpload(FileUploadProps{Name: "photo", ID: "photo", Label: "Drag a photo here, or ", CTA: "choose a file", Hint: "Up to 5 MB", MaxMB: 5, Clearable: true}, s)),
				specCase("queue, preview, template and chunked transfer", "composable queue limits, object-URL cover preview, custom item template, and resumable chunked upload controls",
					FileUpload(FileUploadProps{
						Name: "media", ID: "media", Label: "Cover media", Accept: "image/*", Multiple: true, Clearable: true,
						Queue:             DropQueueOptions{Append: true, MaxFiles: 5, MaxTotalMB: 25, Paste: true, Removable: true},
						PreviewMode:       "cover",
						CurrentPreviewURL: "/img/cover.jpg",
						ItemTemplate:      tpl,
						Transfer: &DropTransferOptions{
							Mode: "chunked", URL: "/api/upload/chunked", AutoUpload: true,
							FieldName: "file", ValueName: "media_keys", ChunkSizeKB: 512,
						},
					}, s)),
			}
		},
	})
	registerBuiltin(Spec{
		Name:    "FileTrigger",
		Anatomy: []Part{PartRoot},
		Hooks:   []string{"data-hui-drop-trigger"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return FileTrigger(FileTriggerProps{For: "seam-file", Label: "Add CV", Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("native label trigger", "a native label targeting the file input works with zero JavaScript and satisfies iOS Safari user-gesture rules",
					render.Tag("div", nil,
						FileTrigger(FileTriggerProps{For: "cv-file", Label: "Add CV"}, s),
						Input(InputProps{ID: "cv-file", Name: "cv", Type: "file"}, k.For("Input")),
					)),
			}
		},
	})
}
