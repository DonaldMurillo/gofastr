package consent

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/urlsafe"
	"github.com/DonaldMurillo/gofastr/core/handler"
)

// Path is the endpoint a choice posts to; gated scripts are served below it.
const Path = "/__gofastr/consent"

const (
	cookieName       = "gofastr-consent"
	secureCookieName = "__Host-gofastr-consent"
	formatVersion    = "1"
	noGrants         = "none"
	necessaryName    = "necessary"
	defaultMaxAge    = 182 * 24 * time.Hour
	minMaxAge        = 24 * time.Hour
	maxMaxAge        = 395 * 24 * time.Hour
	futureSkew       = 5 * time.Minute
	maxCategories    = 32
)

// Mode picks what the banner asks.
type Mode int

const (
	// Consent asks before optional cookies or scripts run.
	Consent Mode = iota
	// NoticeOnly says the site sets only strictly necessary cookies.
	NoticeOnly
)

// Category is what a visitor grants or refuses as one. Name matches ^[a-z][a-z0-9]{0,23}$.
type Category struct {
	Name, Label, Description string
	// Cookies are the names the category's scripts set, "_ga" or "_ga_*". A choice that refuses the
	// category deletes them.
	Cookies []string
}

// Script is same-origin JavaScript that only a visitor who granted Category loads.
type Script struct {
	Category, Name string
	JS             []byte
}

// Config configures the battery.
type Config struct {
	Mode Mode
	// PolicyVersion matches ^[a-z0-9-]{1,16}$; changing it asks every visitor again.
	PolicyVersion string
	// PolicyHref is the cookie policy page the banner links: a path from the root, or a full address.
	PolicyHref string
	// NecessaryDescription says what the strictly necessary cookies do.
	NecessaryDescription string
	Categories           []Category
	Scripts              []Script
	// MaxAge is 182 days by default, between 24 hours and 395 days.
	MaxAge time.Duration
	// OnChoice hears a choice once its answer is sent, kept or not; its context ends after 30 seconds.
	OnChoice func(context.Context, Choice)
}

// Choice is what the visitor chose, read from the consent cookie.
type Choice struct {
	// Made is false when there is no valid choice for the current policy.
	Made    bool
	Policy  string
	Granted []string
	At      time.Time
}

// Battery records cookie consent and gates scripts on it.
type Battery struct {
	cfg  Config
	cats map[string]bool
}

var ownCookies = []string{"gofastr*", "__gofastr*", "__Host-*", "session_id", "auth_csrf", "csrf_token"}

type consentRegex struct {
	expr string
	once sync.Once
	re   *regexp.Regexp
}

func (p *consentRegex) MatchString(s string) bool {
	p.once.Do(func() { p.re = regexp.MustCompile(p.expr) })
	return p.re.MatchString(s)
}

var (
	categoryName = consentRegex{expr: `^[a-z][a-z0-9]{0,23}$`}
	scriptName   = consentRegex{expr: `^[a-z][a-z0-9-]{0,31}$`}
	policyHref   = consentRegex{expr: `^(/|(?i:https?)://)`}
	policyName   = consentRegex{expr: `^[a-z0-9-]{1,16}$`}
	cookieLike   = consentRegex{expr: `^[A-Za-z0-9!#$%&'+.^_|~\x60-]+\*?$`}
)

// New returns a consent battery; a config it cannot act on panics.
func New(cfg Config) *Battery {
	if !policyName.MatchString(cfg.PolicyVersion) {
		panic(fmt.Sprintf("consent: PolicyVersion %q must match ^[a-z0-9-]{1,16}$", cfg.PolicyVersion))
	}
	if !policyHref.MatchString(cfg.PolicyHref) || urlsafe.CleanAnchor(cfg.PolicyHref) == "" {
		panic(fmt.Sprintf("consent: PolicyHref %q must be a safe link to the cookie policy, starting with / or http(s)://", cfg.PolicyHref))
	}
	if cfg.MaxAge == 0 {
		cfg.MaxAge = defaultMaxAge
	}
	if cfg.MaxAge < minMaxAge || cfg.MaxAge > maxMaxAge {
		panic(fmt.Sprintf("consent: MaxAge %v is outside 24h..395 days", cfg.MaxAge))
	}
	checkMode(cfg)
	cfg.Categories, cfg.Scripts = slices.Clone(cfg.Categories), slices.Clone(cfg.Scripts)
	for i := range cfg.Categories {
		cfg.Categories[i].Cookies = slices.Clone(cfg.Categories[i].Cookies)
	}
	for i := range cfg.Scripts {
		cfg.Scripts[i].JS = slices.Clone(cfg.Scripts[i].JS)
	}
	cats := checkCategories(cfg.Categories)
	checkScripts(cfg.Scripts, cats)
	return &Battery{cfg: cfg, cats: cats}
}

func checkMode(cfg Config) {
	switch cfg.Mode {
	case NoticeOnly:
		if len(cfg.Categories) > 0 || len(cfg.Scripts) > 0 {
			panic("consent: NoticeOnly takes no Categories or Scripts; optional cookies need Mode Consent")
		}
	case Consent:
		if len(cfg.Categories) == 0 {
			panic("consent: Mode Consent with no Categories asks nothing; a site with only necessary cookies uses NoticeOnly")
		}
	default:
		panic(fmt.Sprintf("consent: unknown Mode %d", cfg.Mode))
	}
}

func checkCategories(categories []Category) map[string]bool {
	if len(categories) > maxCategories {
		panic(fmt.Sprintf("consent: %d categories; the consent cookie holds at most %d", len(categories), maxCategories))
	}
	cats := map[string]bool{}
	for _, c := range categories {
		if !categoryName.MatchString(c.Name) || c.Name == necessaryName || c.Name == noGrants {
			panic(fmt.Sprintf("consent: category name %q must match ^[a-z][a-z0-9]{0,23}$ and not be %q or %q", c.Name, necessaryName, noGrants))
		}
		if cats[c.Name] {
			panic("consent: category " + c.Name + " declared twice")
		}
		if c.Label == "" {
			panic("consent: category " + c.Name + " has no Label")
		}
		checkCookies(c)
		cats[c.Name] = true
	}
	return cats
}

func checkCookies(c Category) {
	for _, p := range c.Cookies {
		if !cookieLike.MatchString(p) {
			panic(fmt.Sprintf("consent: category %s: cookie %q must be a cookie name, with at most one * at its end", c.Name, p))
		}
		if slices.ContainsFunc(ownCookies, func(own string) bool {
			return namesCookie(own, strings.TrimSuffix(p, "*")) || namesCookie(p, strings.TrimSuffix(own, "*"))
		}) {
			panic(fmt.Sprintf("consent: category %s: cookie %q would delete GoFastr's own cookies", c.Name, p))
		}
	}
}

func checkScripts(scripts []Script, cats map[string]bool) {
	seen := map[string]bool{}
	for _, s := range scripts {
		if !cats[s.Category] {
			panic(fmt.Sprintf("consent: script %q names undeclared category %q", s.Name, s.Category))
		}
		if !scriptName.MatchString(s.Name) {
			panic(fmt.Sprintf("consent: script name %q must match ^[a-z][a-z0-9-]{0,31}$", s.Name))
		}
		if strings.TrimSpace(string(s.JS)) == "" {
			panic("consent: script " + s.Name + " has no JS")
		}
		if seen[s.path()] {
			panic("consent: script " + s.Name + " declared twice in category " + s.Category)
		}
		seen[s.path()] = true
	}
}

func (s Script) path() string { return Path + "/" + s.Category + "/" + s.Name + ".js" }

func (b *Battery) Name() string { return "consent" }

// Choice reads the visitor's choice from r's consent cookie; an expired one, or one made under
// another PolicyVersion, is not Made.
func (b *Battery) Choice(r *http.Request) Choice {
	var newest Choice
	if r == nil {
		return newest
	}
	for _, c := range r.CookiesNamed(cookieNameFor(r)) {
		if got := b.parse(c.Value); got.Made && (!newest.Made || got.At.After(newest.At) ||
			got.At.Equal(newest.At) && len(got.Granted) < len(newest.Granted)) {
			newest = got
		}
	}
	return newest
}

func (b *Battery) parse(value string) Choice {
	parts := strings.Split(value, ".")
	if len(parts) != 4 || parts[0] != formatVersion || parts[1] != b.cfg.PolicyVersion {
		return Choice{}
	}
	issued, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return Choice{}
	}
	at, now := time.Unix(issued, 0), time.Now()
	if now.Sub(at) > b.cfg.MaxAge || at.Sub(now) > futureSkew {
		return Choice{}
	}
	var granted []string
	if parts[3] != noGrants {
		for _, g := range strings.Split(parts[3], "_") {
			if b.cats[g] && !slices.Contains(granted, g) {
				granted = append(granted, g)
			}
		}
	}
	return Choice{Made: true, Policy: parts[1], Granted: granted, At: at}
}

// Granted reports whether the visitor granted category; an undeclared category panics.
func (b *Battery) Granted(r *http.Request, category string) bool {
	if !b.cats[category] {
		panic("consent: Granted asks about undeclared category " + strconv.Quote(category))
	}
	return slices.Contains(b.Choice(r).Granted, category)
}

func cookieNameFor(r *http.Request) string {
	if handler.IsHTTPS(r) {
		return secureCookieName
	}
	return cookieName
}

func (c Choice) encode() string {
	if !c.Made {
		return noGrants
	}
	grants := noGrants
	if len(c.Granted) > 0 {
		grants = strings.Join(c.Granted, "_")
	}
	return formatVersion + "." + c.Policy + "." + strconv.FormatInt(c.At.Unix(), 10) + "." + grants
}

func (b *Battery) setCookie(w http.ResponseWriter, r *http.Request, c Choice) {
	http.SetCookie(w, &http.Cookie{
		Name:     cookieNameFor(r),
		Value:    c.encode(),
		Path:     "/",
		MaxAge:   int(b.cfg.MaxAge / time.Second),
		HttpOnly: true,
		Secure:   handler.IsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	})
}
