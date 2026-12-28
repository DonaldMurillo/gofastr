package uihost

import (
	"context"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var (
	reasonSitemapNotConfigured i18n.Phrase
	reasonRobotsNotConfigured  i18n.Phrase
	reasonEmbedSSE             i18n.Phrase
	reasonPWANotConfigured     i18n.Phrase
	reasonSessionMissing       i18n.Phrase
	reasonUnknownSession       i18n.Phrase
	reasonWidgetNotFound       i18n.Phrase
	reasonActionProcessed      i18n.Phrase
	reasonActionAcknowledged   i18n.Phrase
)

var (
	pageBackHome        i18n.Phrase
	pageNotFoundTitle   i18n.Phrase
	pageNotFoundBody    i18n.Phrase
	pageNoRoute         i18n.Phrase
	pageErrorTitle      i18n.Phrase
	pageErrorBody       i18n.Phrase
	pageMethodTitle     i18n.Phrase
	pageMethodBody      i18n.Phrase
	pageMethodAllowed   i18n.Phrase
	pageOfflineTitle    i18n.Phrase
	pageOfflineBody     i18n.Phrase
	pageOfflineDocTitle i18n.Phrase

	pageNotFoundDocTitle    i18n.Phrase
	pageServerErrorDocTitle i18n.Phrase
	pageServerErrorTitle    i18n.Phrase

	pageAppUpdated i18n.Phrase
	pageReloadPage i18n.Phrase
)

var (
	problemNotFound     i18n.Phrase
	problemNoRoute      i18n.Phrase
	problemServerError  i18n.Phrase
	problemRenderFailed i18n.Phrase

	problemMethodNotAllowed i18n.Phrase
	problemMethodRefused    i18n.Phrase
)

type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
	Reason string `json:"reason"`
}

func newProblem(ctx context.Context, status int, title, detail i18n.Phrase) problem {
	return problem{
		Type:   "about:blank",
		Title:  title.Text(ctx),
		Status: status,
		Detail: detail.Text(ctx),
		Reason: detail.Code(),
	}
}

func phraseAround(ctx context.Context, p i18n.Phrase, name string, node render.HTML, params map[string]any) render.HTML {
	before, after, ok := strings.Cut(p.Text(ctx), "{{"+name+"}}")
	if !ok {
		return render.Text(i18n.FillContext(ctx, before, params))
	}
	return render.Join(render.Text(i18n.FillContext(ctx, before, params)), node, render.Text(i18n.FillContext(ctx, after, params)))
}

func init() {
	i18n.DefineTable(phraseDsts_phrases[:], packedPhrases_phrases)
}

var phraseDsts_phrases = [...]*i18n.Phrase{
	&reasonSitemapNotConfigured,
	&reasonRobotsNotConfigured,
	&reasonEmbedSSE,
	&reasonPWANotConfigured,
	&reasonSessionMissing,
	&reasonUnknownSession,
	&reasonWidgetNotFound,
	&reasonActionProcessed,
	&reasonActionAcknowledged,
	&pageBackHome,
	&pageNotFoundTitle,
	&pageNotFoundBody,
	&pageNoRoute,
	&pageErrorTitle,
	&pageErrorBody,
	&pageMethodTitle,
	&pageMethodBody,
	&pageMethodAllowed,
	&pageOfflineTitle,
	&pageOfflineBody,
	&pageOfflineDocTitle,
	&pageNotFoundDocTitle,
	&pageServerErrorDocTitle,
	&pageServerErrorTitle,
	&pageAppUpdated,
	&pageReloadPage,
	&problemNotFound,
	&problemNoRoute,
	&problemServerError,
	&problemRenderFailed,
	&problemMethodNotAllowed,
	&problemMethodRefused,
}

const packedPhrases_phrases = "\x1fuihost.sitemap_not_configured\x00sitemap not configured\x1fuihost.robots_not_configured\x00robots not configured\x1fembed.sse_grant\x00embed: SSE cannot be authenticated by a grant: EventSource sends no request headers, so the frame's grant never reaches this endpoint. Use data-cui-poll (or widget Builder.Poll) for live updates inside a frame.\x1fuihost.pwa_not_configured\x00pwa not configured\x1fuihost.session_missing\x00missing session parameter\x1fuihost.unknown_session\x00unknown session\x1fuihost.widget_not_found\x00widget not found: {{id}}\x1fuihost.action_processed\x00Server action processed\x1fuihost.action_acknowledged\x00Server action acknowledged (no handler)\x1fuihost.back_home\x00Back to home\x1fuihost.not_found_title\x00404: Page not found\x1fuihost.not_found_body\x00This page does not exist.\x1fuihost.no_route\x00No route matched {{path}}.\x1fuihost.error_title\x00Something went wrong\x1fuihost.error_body\x00This page could not be loaded. Try again in a moment.\x1fuihost.method_title\x00405: Method Not Allowed\x1fuihost.method_body\x00Method {{method}} is not allowed for {{path}}.\x1fuihost.method_allowed\x00Allowed methods: {{methods}}.\x1fuihost.offline_title\x00You're offline\x1fuihost.offline_body\x00This page isn't available without a connection. Reconnect and try again.\x1fuihost.offline_doc_title\x00Offline — {{app}}\x1fuihost.not_found_doc_title\x00Not found: {{app}}\x1fuihost.server_error_doc_title\x00Server error: {{app}}\x1fuihost.server_error_title\x00500: Server error\x1fuihost.app_updated\x00This app was updated.\x1fuihost.reload_page\x00Reload the page.\x1fuihost.problem_not_found\x00Not Found\x1fuihost.problem_no_route\x00No route matches this request.\x1fuihost.problem_server_error\x00Internal Server Error\x1fuihost.problem_render_failed\x00The page failed to render.\x1fuihost.problem_method_not_allowed\x00Method Not Allowed\x1fuihost.problem_method_refused\x00This address does not accept the request's method; the Allow header lists the ones it does.\x1f"
