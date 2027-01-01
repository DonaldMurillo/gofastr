// Package radioadmin adds the private GoFastr FM playlist management screen
// to battery/admin without pulling battery/admin into the public site binary.
package radioadmin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/admin"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/siteradio"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)

const (
	pagePath          = "/radio"
	maxActionBodySize = 16 << 10
)

var (
	pageTitle = i18n.Define("siteradio.admin.title", "Radio Playlist")

	statusMessages = map[string]string{
		"saved":      "Playlist order and visibility saved.",
		"reset":      "Playlist reset to default order with all tracks visible.",
		"tag-hidden": "Tagged tracks hidden from gofastr.dev.",
		"tag-shown":  "Tagged tracks shown on gofastr.dev.",
		"all-shown":  "All tracks are now visible on gofastr.dev.",
	}
)

// Page returns the admin.Page that configures store's track order and visibility.
func Page(store *siteradio.MediaStore, adminPrefix string) admin.Page {
	if store == nil {
		panic("radioadmin: nil MediaStore")
	}
	prefix := strings.TrimRight(adminPrefix, "/")
	uiScreen := &screen{
		store:     store,
		pageURL:   prefix + pagePath,
		actionURL: admin.PageActionPath(prefix, pagePath),
	}
	return admin.Page{
		Path:    pagePath,
		Title:   pageTitle,
		Nav:     &entity.EntityNav{Group: "site", Icon: icons.Radio, Order: 10},
		Access:  platformOnly,
		NoCache: true,
		Build:   uiScreen.build,
		Action:  uiScreen.handleAction,
	}
}

func platformOnly(ctx context.Context) bool { return tenant.GetTenantID(ctx) == "" }

type screen struct {
	store     *siteradio.MediaStore
	pageURL   string
	actionURL string
}

type pageComp struct {
	component.ContextOnly
	draw func(context.Context) render.HTML
}

func (p pageComp) RenderCtx(ctx context.Context) render.HTML { return p.draw(ctx) }

func (s *screen) build(r *http.Request) (component.Component, error) {
	status := r.URL.Query().Get("status")
	return pageComp{draw: func(ctx context.Context) render.HTML {
		return s.render(ctx, status)
	}}, nil
}

func (s *screen) render(ctx context.Context, status string) render.HTML {
	entries := s.store.Entries()
	visibleCount := 0
	for _, e := range entries {
		if e.Visible {
			visibleCount++
		}
	}

	badgeTone := ui.StatusSuccess
	if visibleCount == 0 {
		badgeTone = ui.StatusNeutral
	}
	parts := []render.HTML{
		ui.PageHeader(ui.PageHeaderConfig{
			Title:    "GoFastr FM Playlist",
			Subtitle: "Drag handles (or Space + Arrow keys) to reorder tracks and toggle which songs appear on gofastr.dev.",
			Badge: ui.StatusBadge(ui.StatusBadgeConfig{
				Label:   fmt.Sprintf("%d / %d live on site", visibleCount, len(entries)),
				Variant: badgeTone,
				Dot:     true,
			}),
		}),
	}
	if msg, ok := statusMessages[status]; ok {
		parts = append(parts, ui.Banner(ui.BannerConfig{Title: msg, Variant: ui.BannerSuccess, Ctx: ctx}))
	}
	if visibleCount == 0 {
		parts = append(parts, ui.Banner(ui.BannerConfig{
			Title:   "All tracks are hidden",
			Body:    "The radio trigger is currently hidden on gofastr.dev until at least one track is turned back on.",
			Variant: ui.BannerWarn,
			Ctx:     ctx,
		}))
	}

	parts = append(parts, s.quickActionsCard(ctx, entries, visibleCount))
	parts = append(parts, s.playlistCard(ctx, entries))
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG}, parts...)
}

func (s *screen) quickActionsCard(ctx context.Context, entries []siteradio.PlaylistEntry, visibleCount int) render.HTML {
	var controls []render.HTML
	for _, tag := range s.store.Tags() {
		if tag.Visible > 0 {
			controls = append(controls, s.quickOpForm(ctx, "hide-tag", tag.Tag,
				fmt.Sprintf("Hide %s (%d)", tag.Tag, tag.Visible), ui.ButtonSecondary))
		}
		if tag.Visible < tag.Total {
			controls = append(controls, s.quickOpForm(ctx, "show-tag", tag.Tag,
				fmt.Sprintf("Show %s (%d)", tag.Tag, tag.Total-tag.Visible), ui.ButtonSecondary))
		}
	}
	if visibleCount < len(entries) {
		controls = append(controls, s.quickOpForm(ctx, "show-all", "", "Show all tracks", ui.ButtonSecondary))
	}
	controls = append(controls, s.quickOpForm(ctx, "reset", "", "Reset default order", ui.ButtonGhost))

	return ui.Card(ui.CardConfig{
		Heading:     "Quick actions",
		Description: "Toggle tagged groups (such as seasonal songs) or restore the default catalog order.",
		Variant:     ui.CardOutlined,
	}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, controls...))
}

func (s *screen) quickOpForm(ctx context.Context, op, tag, label string, variant ui.ButtonVariant) render.HTML {
	fields := []render.HTML{
		html.Input(html.InputConfig{Type: "hidden", Name: "op", Value: op}),
	}
	if tag != "" {
		fields = append(fields, html.Input(html.InputConfig{Type: "hidden", Name: "tag", Value: tag}))
	}
	fields = append(fields, ui.Button(ui.ButtonConfig{
		Type:    "submit",
		Label:   label,
		Variant: variant,
		Size:    ui.ButtonSizeSmall,
	}))
	return ui.Form(ui.FormConfig{
		Ctx:          ctx,
		Method:       http.MethodPost,
		Action:       s.actionURL,
		NativeSubmit: true,
		HideSubmit:   true,
	}, fields...)
}

func (s *screen) playlistCard(ctx context.Context, entries []siteradio.PlaylistEntry) render.HTML {
	items := make([]ui.SortableItem, len(entries))
	for i, entry := range entries {
		items[i] = trackRow(ctx, i+1, entry)
	}
	form := ui.Form(ui.FormConfig{
		Ctx:          ctx,
		Method:       http.MethodPost,
		Action:       s.actionURL,
		NativeSubmit: true,
		HideSubmit:   true,
		Wide:         true,
	},
		html.Input(html.InputConfig{Type: "hidden", Name: "op", Value: "save"}),
		ui.Stack(ui.StackConfig{Gap: ui.GapMD},
			ui.SortableList(ui.SortableListConfig{
				ID:               "radio-playlist",
				Label:            "GoFastr FM track order",
				Name:             "order",
				InteractiveItems: true,
				Items:            items,
				Ctx:              ctx,
			}),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter},
				ui.Button(ui.ButtonConfig{Type: "submit", Label: "Save playlist", Variant: ui.ButtonPrimary}),
				ui.Button(ui.ButtonConfig{Type: "reset", Label: "Discard changes", Variant: ui.ButtonSecondary}),
			),
		),
	)
	return ui.Card(ui.CardConfig{
		Heading:     "Track order and visibility",
		Description: "Changes take effect immediately on gofastr.dev/radio/manifest.json.",
		Variant:     ui.CardOutlined,
	}, form)
}

func trackRow(ctx context.Context, pos int, entry siteradio.PlaylistEntry) ui.SortableItem {
	tr := entry.Track
	metaParts := []string{tr.Vibe, tr.Duration}
	if tr.Lang != "" {
		metaParts = append(metaParts, tr.Lang)
	}

	titleBits := []render.HTML{
		ui.Muted(render.Text(fmt.Sprintf("%02d", pos))),
		html.Strong(html.TextConfig{}, render.Text(tr.Title)),
	}
	if !entry.Visible {
		titleBits = append(titleBits, ui.StatusBadge(ui.StatusBadgeConfig{
			Label:   "Hidden",
			Variant: ui.StatusNeutral,
		}))
	}
	for _, tag := range tr.Tags {
		titleBits = append(titleBits, ui.Tag(ui.TagConfig{
			Label:   tag,
			Variant: tagVariant(tag),
			Ctx:     ctx,
		}))
	}

	info := ui.Stack(ui.StackConfig{Gap: ui.GapXS},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignCenter}, titleBits...),
		ui.Muted(render.Text(strings.Join(metaParts, " · "))),
	)
	toggle := ui.Switch(ui.ToggleConfig{
		Ctx:     ctx,
		ID:      "radio-visible-" + tr.ID,
		Name:    "visible",
		Value:   tr.ID,
		Label:   "On site",
		Checked: entry.Visible,
		ExtraAttrs: html.Attrs{
			"aria-label": fmt.Sprintf("Show %s on gofastr.dev", tr.Title),
		},
	})
	return ui.SortableItem{
		Key:     tr.ID,
		Label:   tr.Title,
		Content: render.Join(info, ui.Spacer(), toggle),
	}
}

func tagVariant(tag string) ui.StatusVariant {
	switch tag {
	case "christmas", "holiday":
		return ui.StatusWarning
	default:
		return ui.StatusNeutral
	}
}

func (s *screen) handleAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		i18n.HTTPError(w, r, http.StatusMethodNotAllowed, i18n.StatusPhrase(http.StatusMethodNotAllowed))
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/x-www-form-urlencoded" {
		i18n.HTTPError(w, r, http.StatusUnsupportedMediaType, i18n.StatusPhrase(http.StatusUnsupportedMediaType))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxActionBodySize)
	if err := r.ParseForm(); err != nil {
		status := http.StatusBadRequest
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			status = http.StatusRequestEntityTooLarge
		}
		i18n.HTTPError(w, r, status, i18n.StatusPhrase(status))
		return
	}

	redirectStatus, err := s.applyOp(r)
	if err != nil {
		if errors.Is(err, errInvalidInput) || errors.Is(err, siteradio.ErrUnknownTrack) ||
			errors.Is(err, siteradio.ErrDuplicateTrack) || errors.Is(err, siteradio.ErrUnknownTag) {
			i18n.HTTPError(w, r, http.StatusBadRequest, i18n.StatusPhrase(http.StatusBadRequest))
			return
		}
		slog.ErrorContext(r.Context(), "radioadmin: persist playlist", "err", err)
		i18n.HTTPError(w, r, http.StatusInternalServerError, i18n.StatusPhrase(http.StatusInternalServerError))
		return
	}
	http.Redirect(w, r, s.pageURL+"?status="+redirectStatus, http.StatusSeeOther)
}

var errInvalidInput = errors.New("radioadmin: invalid input")

func (s *screen) applyOp(r *http.Request) (string, error) {
	switch strings.TrimSpace(r.PostForm.Get("op")) {
	case "save":
		order := r.PostForm["order"]
		if len(order) == 0 {
			return "", errInvalidInput
		}
		visible := make(map[string]bool, len(r.PostForm["visible"]))
		for _, id := range r.PostForm["visible"] {
			visible[id] = true
		}
		if err := s.store.Save(order, visible); err != nil {
			return "", err
		}
		return "saved", nil
	case "hide-tag":
		if err := s.store.SetTagVisible(strings.TrimSpace(r.PostForm.Get("tag")), false); err != nil {
			return "", err
		}
		return "tag-hidden", nil
	case "show-tag":
		if err := s.store.SetTagVisible(strings.TrimSpace(r.PostForm.Get("tag")), true); err != nil {
			return "", err
		}
		return "tag-shown", nil
	case "show-all":
		if err := s.store.SetAllVisible(true); err != nil {
			return "", err
		}
		return "all-shown", nil
	case "reset":
		if err := s.store.Reset(); err != nil {
			return "", err
		}
		return "reset", nil
	default:
		return "", errInvalidInput
	}
}
