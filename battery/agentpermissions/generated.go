package agentpermissions

import (
	"errors"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/auth/authui"
	"github.com/DonaldMurillo/gofastr/framework"
)

func adminPrefix(cfg *admin.Config) string {
	if cfg.PathPrefix == "" {
		return "/admin"
	}
	return strings.TrimRight(cfg.PathPrefix, "/")
}

// MountGenerated runs in the generated admin configurator, after registerAuth
// and the UI mount. Use it once on a fresh plugin with Directory and Actions.
// For apps already using the auth plugin and CSRF, use ConfigureAdmin instead.
func (p *Plugin) MountGenerated(fw *framework.App, mgr *auth.AuthManager, cfg *admin.Config, opts ...auth.CSRFOption) error {
	if fw == nil || mgr == nil || cfg == nil || cfg.DB == nil || p.manager != nil {
		return errors.New("permissions: generated integration requires an app, auth manager, admin database and fresh plugin")
	}
	if _, exists := mgr.Plugin(p.Name()); exists {
		return errors.New("permissions: already registered with auth, use ConfigureAdmin")
	}
	if p.Host == nil {
		h, err := mountedHost(fw)
		if err != nil {
			return err
		}
		p.Host = h
	}
	p.DB = cfg.DB
	if err := p.Init(mgr); err != nil {
		return err
	}
	base := mgr.Config().BasePath
	prefix := adminPrefix(cfg)
	action := admin.PageActionPath(prefix, policyPage)
	csrf := auth.CSRF(opts...)
	fw.Use(func(next http.Handler) http.Handler {
		protected := csrf(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimRight(r.URL.Path, "/")
			if (r.Method == http.MethodGet && path == prefix+policyPage) || (r.Method == http.MethodPost && path == action) {
				protected.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	p.RegisterRoutes(fw.Router().Group("", csrf), base)
	p.ConfigureAdmin(cfg)
	return nil
}

func mountedHost(fw *framework.App) (authui.Host, error) {
	var selected authui.Host
	for _, mount := range fw.Mountables() {
		if h, ok := mount.(authui.Host); ok {
			if selected != nil {
				return nil, errors.New("permissions: select a UI host explicitly when multiple hosts are mounted")
			}
			selected = h
		}
	}
	if selected == nil {
		return nil, errors.New("permissions: mount the UI host first")
	}
	return selected, nil
}
