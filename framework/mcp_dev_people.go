package framework

import (
	"context"
	"errors"
	"net/http"

	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

// DevUser is an account as the dev tools show it.
type DevUser struct {
	ID    string   `json:"id"`
	Email string   `json:"email"`
	Roles []string `json:"roles"`
}

// DevPeople lets the dev tools list and create accounts and act as one. battery/auth provides it.
type DevPeople interface {
	DevUsers(ctx context.Context, limit int) (users []DevUser, total int, err error)
	// DevCreateUser gives the account the roles of a new sign-up when roles is nil, and none when it is empty.
	DevCreateUser(ctx context.Context, email, password string, roles []string) (DevUser, error)
	// DevSession signs in the user with this email or id and returns the cookie the app reads the session from.
	DevSession(ctx context.Context, who string) (*http.Cookie, error)
}

// DevPeople is what SetDevPeople was given, to wrap or to leave in place, or nil.
func (a *App) DevPeople() DevPeople {
	if a.devInspect == nil {
		return nil
	}
	return a.devInspect.people
}

// SetDevPeople hands the dev tools the app's accounts. It does nothing outside gofastr dev.
func (a *App) SetDevPeople(p DevPeople) {
	if a.devInspect != nil {
		a.devInspect.people = p
		a.devPeopleToolsFn = a.devPeopleTools
	}
}

var errNoDevPeople = errors.New("signing in as a user needs battery/auth: this app has no auth manager attached")

func (a *App) devSession(ctx context.Context, who string) (*http.Cookie, error) {
	if a.devInspect.people == nil {
		return nil, errNoDevPeople
	}
	return a.devInspect.people.DevSession(ctx, who)
}

const devUsersMax = 200

func (a *App) devPeopleTools() []mcpToolSpec {
	return []mcpToolSpec{
		{
			name:        "dev_users",
			description: "List the app's accounts: id, email and roles. Pass an email or id as `as` to dev_request or browser_open to act as that user without a password.",
			schema:      toolSchema(nil, map[string]any{"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": devUsersMax, "description": "Default 50."}}),
			handler:     a.toolDevUsers,
			hints:       readOnlyToolHints(),
		},
		{
			name:        "dev_user_create",
			description: "Create an account in the dev database, with any roles, to test what each kind of user sees. It skips the app's sign-up page and its emails.",
			schema: toolSchema([]string{"email"}, map[string]any{
				"email":    prop("string", "Its email."),
				"password": prop("string", "Omit for a random one nobody knows; `as` needs none."),
				"roles":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Default: the roles a new sign-up gets. An empty list makes an account with none."},
			}),
			handler: a.toolDevUserCreate,
			hints:   actingToolHints(false),
		},
		{
			name:        devstate.SessionTool,
			description: "Sign in as a user and return the session cookie. gofastr dev mcp calls it for browser_open.",
			schema:      toolSchema([]string{"as"}, map[string]any{"as": prop("string", "Email or id.")}),
			handler:     a.toolDevSession,
			hints:       actingToolHints(false),
		},
	}
}

func (a *App) toolDevUsers(ctx context.Context, params map[string]any) (any, error) {
	limit := float64(50)
	if err := devstate.Arg(params, "limit", &limit); err != nil {
		return nil, err
	}
	users, total, err := a.devInspect.people.DevUsers(ctx, within(limit, 1, devUsersMax))
	if err != nil {
		return nil, err
	}
	return map[string]any{"users": users, "total": total}, nil
}

func (a *App) toolDevUserCreate(ctx context.Context, params map[string]any) (any, error) {
	var email, password string
	var list []any
	if err := errors.Join(devstate.Arg(params, "email", &email), devstate.Arg(params, "password", &password), devstate.Arg(params, "roles", &list)); err != nil {
		return nil, err
	}
	var roles []string
	if list != nil {
		roles = make([]string, 0, len(list))
	}
	for _, v := range list {
		role, ok := v.(string)
		if !ok {
			return nil, errors.New("roles must be strings")
		}
		roles = append(roles, role)
	}
	return a.devInspect.people.DevCreateUser(ctx, email, password, roles)
}

func (a *App) toolDevSession(ctx context.Context, params map[string]any) (any, error) {
	var who string
	if err := devstate.Arg(params, "as", &who); err != nil {
		return nil, err
	}
	cookie, err := a.devSession(ctx, who)
	if err != nil {
		return nil, err
	}
	return devstate.Session{Name: cookie.Name, Value: cookie.Value, Secure: cookie.Secure}, nil
}
