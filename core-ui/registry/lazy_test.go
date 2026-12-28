package registry

import (
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

func TestLazyStyleRegistersOnFirstUse(t *testing.T) {
	css := func(style.Theme) string { return ".lazy{}" }
	for name, use := range map[string]func(*LazyStyle){
		"Register": func(s *LazyStyle) { s.Register() },
		"Entry":    func(s *LazyStyle) { s.Entry() },
		"WrapHTML": func(s *LazyStyle) { s.WrapHTML("<p>x</p>") },
	} {
		t.Run(name, func(t *testing.T) {
			IsolateForTest(t)
			s := &LazyStyle{Name: "lazy", CSS: css, Load: LoadAlways}
			if _, ok := Lookup("lazy"); ok {
				t.Fatal("declaring a lazy style registered it")
			}
			Freeze()
			use(s)
			e, ok := Lookup("lazy")
			if !ok {
				t.Fatal("using a lazy style after Freeze did not register it")
			}
			if e != s.Entry() || e.Load != LoadAlways || e.StyleFn(style.Theme{}) != ".lazy{}" {
				t.Errorf("catalog entry = %+v, want the declared name, stylesheet and load mode", e)
			}
			if got, want := s.WrapHTML("<p>x</p>"), render.HTML(`<p data-cui-comp="lazy">x</p>`); got != want {
				t.Errorf("WrapHTML = %s, want %s", got, want)
			}
		})
	}
}

func TestLazyStyleRegistersOnceForEveryCaller(t *testing.T) {
	IsolateForTest(t)
	s := &LazyStyle{Name: "lazy", CSS: func(style.Theme) string { return "" }}
	handles := make([]*Style, 8)
	var wg sync.WaitGroup
	for i := range handles {
		wg.Go(func() { handles[i] = s.Register() })
	}
	wg.Wait()
	for i, h := range handles {
		if h == nil || h != handles[0] {
			t.Errorf("caller %d got handle %p, the first got %p", i, h, handles[0])
		}
	}
}

func TestRegisterBuiltinsOnceRunsOncePastTheFreeze(t *testing.T) {
	IsolateForTest(t)
	Freeze()
	var once sync.Once
	runs := 0
	for range 2 {
		RegisterBuiltinsOnce(&once, func() {
			runs++
			_ = RegisterBehavior("late-kit", "export {}", Markers("[data-late-kit]"))
		})
	}
	if runs != 1 {
		t.Errorf("ran %d times, want 1", runs)
	}
}
