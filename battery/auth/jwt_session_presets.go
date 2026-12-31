package auth

import (
	"errors"
	"slices"
	"strings"
)

// orgRolePrefix keeps a role someone holds in an organization apart from the app's own: whoever creates an
// organization is its admin, which must not open what RequireRole("admin") guards.
const orgRolePrefix = "org:"

// clerkSessionCategory is the cat header of Clerk session tokens. Its other tokens share the key and the issuer.
const clerkSessionCategory = "cl_B7d4PD111AAA"

// ClerkSessions configures Clerk's session token. frontendAPIURL is the instance's Frontend API URL, and
// origins are the web origins of this app, such as https://app.example.com.
func ClerkSessions(frontendAPIURL string, origins ...string) JWTSessionConfig {
	issuer := normalizeIssuer(frontendAPIURL)
	parties := make([]string, len(origins))
	for i, origin := range origins {
		parties[i] = strings.TrimSuffix(origin, "/")
	}
	return JWTSessionConfig{
		Provider: "clerk", Issuer: issuer, JWKSURL: issuer + "/.well-known/jwks.json",
		AuthorizedParties: parties,
		Cookies:           []string{"__session"}, Header: "Authorization",
		ReadClaims: readClerkClaims, accept: acceptClerkToken,
	}
}

func acceptClerkToken(t *signedJWT) error {
	if t.header.Cat != nil && t.header.Cat != clerkSessionCategory {
		return errors.New("cat is not that of a Clerk session token")
	}
	if sts, ok := t.claims["sts"]; ok && sts != "active" {
		return errors.New("sts is not active")
	}
	return nil
}

func readClerkClaims(claims map[string]any, user *ExternalUser) {
	readStandardClaims(claims, user)
	role := claimString(claims, "org_role")
	if org, ok := claims["o"].(map[string]any); ok {
		user.OrganizationID, role = claimString(org, "id"), claimString(org, "rol")
	}
	setOrgRoles(user, role)
}

// WorkOSSessions configures the AuthKit access token of the application clientID. Set Issuer when the
// environment publishes another one, and Cookies when the app keeps the access token in a cookie of its own.
func WorkOSSessions(clientID string) JWTSessionConfig {
	return JWTSessionConfig{
		Provider: "workos", Issuer: "https://api.workos.com/user_management/" + clientID,
		JWKSURL:           "https://api.workos.com/sso/jwks/" + clientID,
		AuthorizedParties: []string{clientID}, PartyClaim: "client_id",
		Header: "Authorization", ReadClaims: readWorkOSClaims,
	}
}

func readWorkOSClaims(claims map[string]any, user *ExternalUser) {
	readStandardClaims(claims, user)
	setOrgRoles(user, append(user.Roles, claimString(claims, "role"))...)
}

// setOrgRoles names each role org:<role>, and drops them all when the token names no organization to hold them in.
func setOrgRoles(user *ExternalUser, roles ...string) {
	user.Roles = nil
	if user.OrganizationID == "" {
		return
	}
	for _, role := range roles {
		role = strings.TrimPrefix(role, orgRolePrefix)
		if role != "" && !slices.Contains(user.Roles, orgRolePrefix+role) {
			user.Roles = append(user.Roles, orgRolePrefix+role)
		}
	}
}
