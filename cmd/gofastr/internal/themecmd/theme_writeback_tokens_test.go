package themecmd

import (
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

// Every token of every set reaches the file under its own field and type,
// with no Name, except an unset stroke, leading, tracking or opacity.
func TestWritebackEmitsEveryToken(t *testing.T) {
	t.Parallel()
	th := uitheme.Default()
	style.AutoFillNames(&th)
	th.Strokes.Focus = style.Stroke{}
	th.Leading.Tight = style.LineHeight{}
	th.Tracking.Wider = style.LetterSpacing{}
	th.Opacities.Muted = style.Opacity{}
	src, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.Join(strings.Fields(string(src)), " ")
	// Written out here, not read from optionalToken, so the test does not
	// grade the emitter by its own table.
	optional := map[reflect.Type]bool{
		reflect.TypeFor[style.Stroke]():        true,
		reflect.TypeFor[style.LineHeight]():    true,
		reflect.TypeFor[style.LetterSpacing](): true,
		reflect.TypeFor[style.Opacity]():       true,
	}
	tv := reflect.ValueOf(th)
	for i := range tv.NumField() {
		set := tv.Field(i)
		if set.Kind() != reflect.Struct {
			continue
		}
		for j := range set.NumField() {
			field, typ := set.Type().Field(j).Name, set.Field(j).Type().Name()
			want := field + ": style." + typ + "{Value: "
			has := strings.Contains(flat, want)
			unset := set.Field(j).FieldByName("Value").IsZero() && optional[set.Field(j).Type()]
			if has == unset {
				t.Errorf("%s.%s: emitted %v, unset optional %v", tv.Type().Field(i).Name, field, has, unset)
			}
		}
	}
	if strings.Contains(flat, "{Name: ") {
		t.Errorf("the emitted file sets a token Name:\n%s", src)
	}
}
