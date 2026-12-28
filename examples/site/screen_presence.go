package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	presenceDemoTopic      = "presence-demo"
	presenceRosterIslandID = "presence-roster-" + presenceDemoTopic
)

func renderPresenceRoster(members []island.PresenceMember) render.HTML {
	if len(members) == 0 {
		return html.Paragraph(html.TextConfig{}, ui.Muted(render.Text("No one is here yet. Open this page in a second browser to see a viewer appear live.")))
	}
	avatars := make([]ui.AvatarConfig, len(members))
	for i, m := range members {
		avatars[i] = ui.AvatarConfig{Name: m.DisplayName, Status: ui.AvatarOnline}
	}
	return ui.AvatarGroup(ui.AvatarGroupConfig{Avatars: avatars})
}

type PresenceScreen struct {
	islands *island.Manager
}

func (*PresenceScreen) ScreenTitle(context.Context) string { return "Live Presence" }
func (*PresenceScreen) ScreenDescription(context.Context) string {
	return "Live viewer roster via SSE presence topics"
}
func (*PresenceScreen) ScreenType() app.ScreenType              { return app.ScreenPage }
func (*PresenceScreen) PresenceTopics(context.Context) []string { return []string{presenceDemoTopic} }

func (s *PresenceScreen) Render() render.HTML {
	var members []island.PresenceMember
	if s.islands != nil {
		members = s.islands.PresenceRoster(presenceDemoTopic)
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.PageHeader(ui.PageHeaderConfig{
			Eyebrow: "Example · Live presence", Title: "Who's viewing this page, right now",
			Subtitle: "A live roster built on the SSE presence topic. Each open connection joins the \"presence-demo\" topic; the server pushes an updated avatar stack to every viewer when someone joins or leaves.",
		}),
		ui.Card(ui.CardConfig{Heading: "Viewing now", HeadingLevel: 2},
			html.Div(html.DivConfig{
				ExtraAttrs: html.Attrs{"data-cui-push": "", "data-island": presenceRosterIslandID},
				Role:       "status", AriaLabel: "Currently viewing this page",
			}, renderPresenceRoster(members))),
		ui.Section(ui.SectionConfig{Heading: "Try it", Compact: true}, textList(
			"Open this URL in a second browser (or a private window). A second avatar appears within a second.",
			"Close the second tab. Its avatar drops from the roster.",
			"Two tabs of the SAME browser share one session, so they show as one viewer (correct: it's the same person).",
		)),
		ui.Section(ui.SectionConfig{Heading: "How identity works", Compact: true},
			hubP("The name under each avatar is SERVER-DERIVED. On an authenticated app it comes from the request-context user (battery/auth); this demo site has no auth, so each browser gets a stable pseudo-identity synthesized from its session id. A client can name a topic but can never claim another user's identity."),
			hubP("This demo configures no fanout, so its roster reflects only connections on this server. Configure framework.WithFanout in your app to aggregate presence rosters across replicas; see the Presence guide."),
		),
	)
}
