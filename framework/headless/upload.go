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
	if p.Name == "" {
		panic("headless: FileUpload requires Name")
	}
	if p.ID == "" {
		panic("headless: FileUpload requires ID — the zone is a label for it")
	}
	if p.Label == "" {
		panic("headless: FileUpload requires Label")
	}
	hintID := ""
	if p.Hint != "" {
		hintID = p.ID + "-accept"
	}
	describedBy := joinIDs(p.DescribedBy, hintID)

	input := Merge(Safe(p.ExtraAttrs, "type", "id", "name"), Attrs(map[string]string{
		"type": "file", "id": p.ID, "name": p.Name,
		"accept": p.Accept, "aria-describedby": describedBy,
	}))
	Flag(input, "multiple", p.Multiple)
	Flag(input, "required", p.Required)
	Flag(input, "disabled", p.Disabled)
	if p.Invalid {
		input["aria-invalid"] = "true"
	}

	zoneKids := []render.HTML{
		b.El("span", PartText, nil, render.Text(p.Label)),
	}
	if p.CTA != "" {
		zoneKids = append(zoneKids, b.El("span", PartDropCTA, nil, render.Text(p.CTA)))
	}
	if p.Hint != "" {
		zoneKids = append(zoneKids, b.El("span", PartDropHint,
			Attrs(map[string]string{"id": hintID}), render.Text(p.Hint)))
	}

	root := LimitDrop(DropHooks(p.ID, p.Strings), p.MaxMB, p.Strings)
	clear := render.HTML("")
	if p.Clearable {
		clear = b.El("button", PartDropClear, DropClearHooks(), render.Text(p.Strings.readOnly().FileClear))
	}
	return b.El("div", PartRoot, root,
		b.El("label", PartDropZone, Internal(Attrs(map[string]string{"for": p.ID})), zoneKids...),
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
	return Mark(Attrs(map[string]string{
		"data-hui-drop-input": inputID,
		"data-hui-drop-type":  w.FileWrongType,
		"data-hui-drop-one":   w.FileSelected,
		"data-hui-drop-many":  w.FilesSelected,
	}), "data-hui-drop")
}

// LimitDrop adds the size limit, in megabytes, to a drop root's hooks. 0 adds nothing.
func LimitDrop(root html.Attrs, maxMB int, s *Strings) html.Attrs {
	if maxMB > 0 {
		if root == nil {
			root = html.Attrs{}
		}
		root["data-hui-drop-max"] = strconv.Itoa(maxMB)
		root["data-hui-drop-big"] = s.readOnly().FileTooBig
	}
	return root
}

// DropClearHooks returns the attributes of the button that takes chosen files back; its words are Strings.FileClear.
func DropClearHooks() html.Attrs {
	return Internal(Mark(Attrs(map[string]string{"type": "button"}), "hidden", "data-hui-drop-clear"))
}

// DropListHooks returns the attributes of the list the drop module fills with the picked names.
func DropListHooks() html.Attrs {
	return Internal(Mark(Attrs(map[string]string{"role": "list"}), "data-hui-drop-list"))
}

// DropStatusHooks returns the attributes of the status the drop module announces a pick in.
func DropStatusHooks() html.Attrs {
	return Internal(Mark(Attrs(map[string]string{"role": "status"}), "data-hui-drop-status"))
}

func joinIDs(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + " " + b
	}
}

func registerSpec_upload_1() {
	registerBuiltin(Spec{
		Name:    "FileUpload",
		Anatomy: []Part{PartRoot, PartDropZone, PartText, PartDropCTA, PartDropHint, PartDropInput, PartDropList, PartDropClear, PartStatus},
		Hooks: []string{"data-hui-drop", "data-hui-drop-input", "data-hui-drop-list",
			"data-hui-drop-status", "data-hui-drop-one", "data-hui-drop-many",
			"data-hui-drop-type", "data-hui-drop-max", "data-hui-drop-big", "data-hui-drop-clear"},
		WithParts: func(s Classes, parts Parts) render.HTML {
			return FileUpload(FileUploadProps{Name: "seam-upload", ID: "seam-upload",
				Label: "Drag an archive here, or ", CTA: "choose a file", Clearable: true, Parts: parts}, s)
		},
		Cases: func(k Kit) []Case {
			s := k.Classes
			return []Case{{
				Name: "with a hint",
				Why:  "the zone is a label around a real input, so the whole target opens the picker — and the call to action is styled text, because a button inside a label swallows the label's click",
				HTML: FileUpload(FileUploadProps{Name: "backup", ID: "backup",
					Label: "Drag an archive here, or ", CTA: "choose a file",
					Hint: ".tar.gz up to 2 GB", Accept: ".tar.gz"}, s),
			}, {
				Name: "with a limit",
				Why:  "a file over the limit is refused as it is chosen, and the chosen one can be taken back",
				HTML: FileUpload(FileUploadProps{Name: "photo", ID: "photo",
					Label: "Drag a photo here, or ", CTA: "choose a file",
					Hint: "Up to 5 MB", MaxMB: 5, Clearable: true}, s),
			}}
		},
	})
}
