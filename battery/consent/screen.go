package consent

import (
	"context"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// SettingsScreen is the page to mount at Config.PolicyHref: the policy, and in Consent mode the form
// that changes or withdraws a choice.
func SettingsScreen(b *Battery, policy render.HTML) component.Component {
	return &settingsScreen{b: b, policy: policy}
}

type settingsScreen struct {
	component.ContextOnly
	b      *Battery
	policy render.HTML
}

func (s *settingsScreen) ScreenTitle(ctx context.Context) string { return phraseScreenTitle.Text(ctx) }

func (s *settingsScreen) RenderCtx(ctx context.Context) render.HTML {
	body := []render.HTML{ui.PageHeader(ui.PageHeaderConfig{Title: phraseScreenTitle.Text(ctx)})}
	r := coreapp.RequestFromContext(ctx)
	live := !uihost.IsStaticExport(ctx)
	if live {
		switch coreapp.QueryFromContext(ctx).Get("saved") {
		case savedOK:
			body = append(body, ui.Callout(ui.CalloutConfig{Variant: ui.StatusSuccess}, render.Text(phraseSavedNote.Text(ctx))))
		case savedStale:
			body = append(body, ui.Callout(ui.CalloutConfig{Variant: ui.StatusWarning}, render.Text(phraseStaleNote.Text(ctx))))
		}
	}
	body = append(body, s.policy)
	if live && s.b.cfg.Mode == Consent {
		choice := s.b.Choice(r)
		cfg := s.b.bannerConfig(ctx, savedPath(currentPage(ctx, r), savedOK), choice)
		cfg.From = choice.encode()
		cfg.Title, cfg.Body = phraseChoices.Text(ctx), phraseChoicesBody.Text(ctx)
		body = append(body, ui.ConsentSettings(cfg))
	}
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage},
		ui.Stack(ui.StackConfig{Gap: ui.GapLG}, body...))
}
