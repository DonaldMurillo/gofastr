package headless

import (
	"strconv"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
)

// FileUpload parts.
const (
	PartDropZone  Part = "drop-zone"
	PartDropCTA   Part = "drop-cta"
	PartDropHint  Part = "drop-hint"
	PartDropInput Part = "drop-input"
	PartDropList  Part = "drop-list"
	PartDropClear Part = "drop-clear"
)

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

	zoneKids := []render.HTML{b.El("span", PartText, nil, render.Text(p.Label))}
	if p.CTA != "" {
		zoneKids = append(zoneKids, b.El("span", PartDropCTA, nil, render.Text(p.CTA)))
	}
	if p.Hint != "" {
		zoneKids = append(zoneKids, b.El("span", PartDropHint, kv("id", hintID), render.Text(p.Hint)))
	}

	var clear render.HTML
	if p.Clearable {
		clear = b.El("button", PartDropClear, DropClearHooks(), render.Text(p.Strings.readOnly().FileClear))
	}
	return b.El("div", PartRoot, LimitDrop(DropHooks(p.ID, p.Strings), p.MaxMB, p.Strings),
		b.El("label", PartDropZone, internalKV("for", p.ID), zoneKids...),
		b.El("input", PartDropInput, Internal(input)),
		b.El("ul", PartDropList, DropListHooks()),
		clear,
		b.El("span", PartStatus, DropStatusHooks()),
	)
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
		Name:    "FileUpload",
		Anatomy: []Part{PartRoot, PartDropZone, PartText, PartDropCTA, PartDropHint, PartDropInput, PartDropList, PartDropClear, PartStatus},
		Hooks:   []string{"data-hui-drop", "data-hui-drop-input", "data-hui-drop-list", "data-hui-drop-status", "data-hui-drop-one", "data-hui-drop-many", "data-hui-drop-type", "data-hui-drop-max", "data-hui-drop-big", "data-hui-drop-clear"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return FileUpload(FileUploadProps{Name: "seam-upload", ID: "seam-upload", Label: "Drag an archive here, or ", CTA: "choose a file", Clearable: true, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{
				specCase("with a hint", "the zone is a label around a real input, so the whole target opens the picker — and the call to action is styled text, because a button inside a label swallows the label's click",
					FileUpload(FileUploadProps{Name: "backup", ID: "backup", Label: "Drag an archive here, or ", CTA: "choose a file", Hint: ".tar.gz up to 2 GB", Accept: ".tar.gz"}, s)),
				specCase("with a limit", "a file over the limit is refused as it is chosen, and the chosen one can be taken back",
					FileUpload(FileUploadProps{Name: "photo", ID: "photo", Label: "Drag a photo here, or ", CTA: "choose a file", Hint: "Up to 5 MB", MaxMB: 5, Clearable: true}, s)),
			}
		},
	})
}
