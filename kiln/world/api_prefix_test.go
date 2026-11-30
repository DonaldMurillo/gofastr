package world

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/mountpath"
)

func TestAPIPrefixIsTheFrameworkMount(t *testing.T) {
	for _, raw := range []string{"v1//api", "/api/", "a/./b", "//x//", `v1\api`, "/v1/../api", "/", "", "api"} {
		mount := mountpath.NormalizePrefix(raw)
		if mount == "" {
			mount = "/api"
		}
		c := AppConfig{APIPrefix: raw}
		NormalizeAPIPrefix(&c)
		if "/"+c.APIPrefix != mount {
			t.Errorf("NormalizeAPIPrefix(%q) = %q, framework mounts %q", raw, c.APIPrefix, mount)
		}
		w := New()
		w.App.APIPrefix = raw
		e := &Entity{Name: "posts", Fields: []Field{{Name: "title", Type: "string"}}}
		w.Entities["posts"] = e
		if got := PageCollidesWithEntity(w, mount+"/posts"); got != "posts" {
			t.Errorf("api_prefix %q: page %s/posts collides with %q, want posts", raw, mount, got)
		}
		if got, want := EntityMountPath(raw, e), mountpath.NormalizePrefix(raw)+"/posts"; got != want {
			t.Errorf("EntityMountPath(%q) = %q, want %q", raw, got, want)
		}
	}
}
