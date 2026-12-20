package headless

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
)

func TestInputAndTextareaDictateProps(t *testing.T) {
	in := string(Input(InputProps{
		Name:          "q",
		Dictate:       true,
		DictateModel:  "whisper-tiny.en",
		DictateWorker: "speech-whisper",
		DictateLang:   "es",
		DictateStatus: "none",
	}, nil))
	for _, want := range []string{
		`data-cui-dictate="whisper-tiny.en"`,
		`data-cui-dictate-worker="speech-whisper"`,
		`data-cui-dictate-lang="es"`,
		`data-cui-dictate-status="none"`,
	} {
		if !strings.Contains(in, want) {
			t.Errorf("Input missing %s in %s", want, in)
		}
	}

	ta := string(Textarea(TextareaProps{
		Name:         "notes",
		DictateModel: "whisper-base",
	}, nil))
	if !strings.Contains(ta, `data-cui-dictate="whisper-base"`) {
		t.Errorf("Textarea missing data-cui-dictate in %s", ta)
	}
	off := string(Input(InputProps{
		Name:          "plain",
		DictateStatus: "none",
	}, nil))
	if strings.Contains(off, "data-cui-dictate") {
		t.Errorf("DictateStatus alone must not enable dictation: %s", off)
	}
}

func TestButtonDictateTriggerWiring(t *testing.T) {
	okBtn := string(Button(ButtonProps{
		Label:  "Dictate",
		Action: html.Attrs{"data-cui-dictate-trigger": "note-id"},
	}, nil))
	if !strings.Contains(okBtn, `data-cui-dictate-trigger="note-id"`) {
		t.Fatalf("Button dropped valid data-cui-dictate-trigger: %s", okBtn)
	}

	for _, tc := range []struct {
		name  string
		props ButtonProps
	}{
		{"empty trigger id", ButtonProps{Label: "Dictate", Action: html.Attrs{"data-cui-dictate-trigger": ""}}},
		{"control byte in trigger id", ButtonProps{Label: "Dictate", Action: html.Attrs{"data-cui-dictate-trigger": "a\nb"}}},
		{"trigger on link button", ButtonProps{Label: "Dictate", Href: "/go", Action: html.Attrs{"data-cui-dictate-trigger": "note-id"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s: expected panic", tc.name)
				}
			}()
			_ = Button(tc.props, nil)
		})
	}
}
