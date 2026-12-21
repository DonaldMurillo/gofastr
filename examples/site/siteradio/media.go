package siteradio

import (
	"net/http"
	"strings"

	"github.com/DonaldMurillo/gofastr/framework"
)

const mediaTracks = "https://media.gofastr.dev/radio/tracks/"

// MountMedia serves the public station's playlist and keeps embedded tracks
// available for tabs that loaded the demo playlist before deployment.
func MountMedia(app *framework.App) {
	mountManifest(app.Router(), manifestJSON(mediaCatalog()))
	mountTracks(app.Router(), nil)
	app.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			const header = "Content-Security-Policy"
			if policy := w.Header().Get(header); policy != "" && !strings.Contains(strings.ToLower(policy), "media-src") {
				w.Header().Set(header, policy+"; media-src 'self' "+mediaTracks)
			}
			next.ServeHTTP(w, r)
		})
	})
}

// Snapshot of https://media.gofastr.dev/radio/manifest.json for this release.
func mediaCatalog() []Track {
	return []Track{
		{ID: "full-control", Title: "Full Control", Vibe: "Original Rap", Duration: "3:03", File: mediaTracks + "01-full-control.mp3"},
		{ID: "breaking-the-spell", Title: "Breaking the Spell", Vibe: "Metalcore", Duration: "2:57", File: mediaTracks + "02-breaking-the-spell.mp3"},
		{ID: "trimming-the-evergreen", Title: "Trimming the Evergreen", Vibe: "Christmas Jingle", Duration: "2:29", File: mediaTracks + "03-trimming-the-evergreen.mp3"},
		{ID: "jagged-teeth", Title: "Jagged Teeth", Vibe: "8-Bit Techno Metalcore", Duration: "3:02", File: mediaTracks + "04-jagged-teeth.mp3"},
		{ID: "two-am-clarity", Title: "Two AM Clarity", Vibe: "Slow Lo-Fi", Duration: "3:00", File: mediaTracks + "05-two-am-clarity.mp3"},
		{ID: "rain-against-the-glass", Title: "Rain Against the Glass", Vibe: "Lo-Fi Instrumental", Duration: "2:57", File: mediaTracks + "06-rain-against-the-glass.mp3"},
		{ID: "beyond-the-morning-glow", Title: "Beyond the Morning Glow", Vibe: "J-Pop Anime Opening", Duration: "2:59", File: mediaTracks + "07-beyond-the-morning-glow.mp3"},
		{ID: "mirai-e-kakenukeru", Title: "Mirai e Kakenukeru", Vibe: "Japanese Version", Duration: "3:02", File: mediaTracks + "08-mirai-e-kakenukeru.mp3"},
		{ID: "a-gentle-december", Title: "A Gentle December", Vibe: "Slow Christmas", Duration: "3:01", File: mediaTracks + "09-a-gentle-december.mp3"},
		{ID: "lightning-on-the-track", Title: "Lightning on the Track", Vibe: "Upbeat Country", Duration: "3:02", File: mediaTracks + "10-lightning-on-the-track.mp3"},
		{ID: "no-looking-back", Title: "No Looking Back", Vibe: "Boy-Band Pop", Duration: "2:56", File: mediaTracks + "11-no-looking-back.mp3"},
		{ID: "zero-resistance", Title: "Zero Resistance", Vibe: "Pop Princess", Duration: "2:57", File: mediaTracks + "12-zero-resistance.mp3"},
		{ID: "the-hearth-stays-still", Title: "The Hearth Stays Still", Vibe: "Slavic Folk Chant", Duration: "2:45", File: mediaTracks + "13-the-hearth-stays-still.mp3"},
		{ID: "sin-freno-al-fuego", Title: "Sin Freno Al Fuego", Vibe: "Reggaeton", Duration: "2:45", File: mediaTracks + "14-sin-freno-al-fuego.mp3"},
		{ID: "pruning-back-the-light", Title: "Pruning Back the Light", Vibe: "Indie Soul Pop", Duration: "3:00", File: mediaTracks + "15-pruning-back-the-light.mp3"},
		{ID: "burn-the-bloat", Title: "Burn the Bloat", Vibe: "90s Punk", Duration: "3:02", File: mediaTracks + "16-burn-the-bloat.mp3"},
		{ID: "watch-the-old-world-die", Title: "Watch the Old World Die", Vibe: "Nu Metal", Duration: "3:03", File: mediaTracks + "17-watch-the-old-world-die.mp3"},
		{ID: "the-zenith-of-power", Title: "The Zenith of Power", Vibe: "Upbeat Symphonic Metal", Duration: "3:03", File: mediaTracks + "18-the-zenith-of-power.mp3"},
		{ID: "one-massive-coffee-refill", Title: "One Massive Coffee Refill", Vibe: "Animated Sidekick", Duration: "3:00", File: mediaTracks + "19-one-massive-coffee-refill.mp3"},
		{ID: "the-steady-hand", Title: "The Steady Hand", Vibe: "Slow Romantic Serenade", Duration: "3:02", File: mediaTracks + "20-the-steady-hand.mp3"},
		{ID: "renset-for-alt", Title: "Renset for Alt", Vibe: "Norwegian Doom Metal", Duration: "2:33", File: mediaTracks + "21-renset-for-alt.mp3"},
	}
}
