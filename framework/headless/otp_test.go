package headless

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestOneTimeCodeStructureAndDefaults(t *testing.T) {
	got := string(Field(FieldProps{Label: "Authentication code", For: "otp", Required: true}, nil,
		func(c FieldControl) render.HTML {
			return OneTimeCode(OneTimeCodeProps{
				Name:        "code",
				ID:          c.ID,
				Required:    c.Required,
				DescribedBy: c.DescribedBy,
				Placeholder: "042819",
			}, nil)
		}))
	for _, want := range []string{
		`data-hui-otp=""`,
		`data-hui-otp-cells=""`,
		`data-hui-otp-cell="0"`,
		`data-hui-otp-cell="5"`,
		`data-hui-otp-input=""`,
		`name="code"`,
		`id="otp"`,
		`for="otp"`,
		`autocomplete="one-time-code"`,
		`inputmode="numeric"`,
		`pattern="[0-9]{6}"`,
		`minlength="6"`,
		`maxlength="6"`,
		`aria-label="Digit 1 of 6"`,
		`aria-label="Digit 6 of 6"`,
		`placeholder="042819"`,
		`placeholder="0"`,
		`placeholder="9"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("OneTimeCode missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, `data-hui-otp-cell=`) != 6 {
		t.Errorf("expected 6 digit cells:\n%s", got)
	}
	if strings.Contains(got, `class=`) {
		t.Errorf("nil Classes must emit no class attribute:\n%s", got)
	}
}

func TestOneTimeCodeGroupSizeAndValueSanitization(t *testing.T) {
	got := string(OneTimeCode(OneTimeCodeProps{
		Name:        "recovery",
		ID:          "rec",
		Digits:      8,
		GroupSize:   4,
		Value:       "0042-8190abc",
		Placeholder: "Locked",
		Disabled:    true,
		Invalid:     true,
	}, nil))
	if gotSeps := strings.Count(got, `>–</span>`); gotSeps != 1 {
		t.Errorf("expected 1 separator for 8 digits with GroupSize=4, got %d:\n%s", gotSeps, got)
	}
	if !strings.Contains(got, `value="00428190"`) {
		t.Errorf("expected sanitized 8-digit value on canonical input:\n%s", got)
	}
	if !strings.Contains(got, `placeholder="Locked"`) {
		t.Errorf("expected canonical input placeholder:\n%s", got)
	}
	if strings.Contains(got, `placeholder="L"`) {
		t.Errorf("non-digit word placeholder must not be split across digit cells:\n%s", got)
	}
	if !strings.Contains(got, `data-invalid=""`) || !strings.Contains(got, `aria-invalid="true"`) {
		t.Errorf("expected invalid markers:\n%s", got)
	}
}

func TestOneTimeCodePanicsOnInvalidProps(t *testing.T) {
	cases := []struct {
		name string
		fn   func()
	}{
		{"missing name", func() { OneTimeCode(OneTimeCodeProps{}, nil) }},
		{"negative digits", func() { OneTimeCode(OneTimeCodeProps{Name: "code", Digits: -1}, nil) }},
		{"negative group size", func() { OneTimeCode(OneTimeCodeProps{Name: "code", GroupSize: -2}, nil) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("expected panic for %s", tc.name)
				}
			}()
			tc.fn()
		})
	}
}
