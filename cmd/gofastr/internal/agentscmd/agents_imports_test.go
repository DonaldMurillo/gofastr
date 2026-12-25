package agentscmd

// Blank-import every battery and framework package that registers an agents.md
// with agentsinv so TestBatteryAgentsMDIsRegistered verifies every package's
// embedded markdown without linking all 22 batteries into the gofastr binary.
import (
	_ "github.com/DonaldMurillo/gofastr/battery/admin"
	_ "github.com/DonaldMurillo/gofastr/battery/ai"
	_ "github.com/DonaldMurillo/gofastr/battery/auth"
	_ "github.com/DonaldMurillo/gofastr/battery/cache"
	_ "github.com/DonaldMurillo/gofastr/battery/consent"
	_ "github.com/DonaldMurillo/gofastr/battery/desktop"
	_ "github.com/DonaldMurillo/gofastr/battery/email"
	_ "github.com/DonaldMurillo/gofastr/battery/log"
	_ "github.com/DonaldMurillo/gofastr/battery/mdns"
	_ "github.com/DonaldMurillo/gofastr/battery/notify"
	_ "github.com/DonaldMurillo/gofastr/battery/print"
	_ "github.com/DonaldMurillo/gofastr/battery/queue"
	_ "github.com/DonaldMurillo/gofastr/battery/relay"
	_ "github.com/DonaldMurillo/gofastr/battery/rtc"
	_ "github.com/DonaldMurillo/gofastr/battery/search"
	_ "github.com/DonaldMurillo/gofastr/battery/semantic"
	_ "github.com/DonaldMurillo/gofastr/battery/service"
	_ "github.com/DonaldMurillo/gofastr/battery/setup"
	_ "github.com/DonaldMurillo/gofastr/battery/sitesearch"
	_ "github.com/DonaldMurillo/gofastr/battery/storage"
	_ "github.com/DonaldMurillo/gofastr/battery/telemetry"
	_ "github.com/DonaldMurillo/gofastr/battery/webhook"
	_ "github.com/DonaldMurillo/gofastr/framework"
	_ "github.com/DonaldMurillo/gofastr/framework/headless"
	_ "github.com/DonaldMurillo/gofastr/framework/localentity"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
)
