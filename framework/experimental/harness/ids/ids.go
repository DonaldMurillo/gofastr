package ids

import (
	"errors"
	"fmt"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/internal/ulid"
)

// Prefixes of the ID types, joined to a ULID with "_".
const (
	PrefixSession = "sess"
	PrefixLog     = "log"
	PrefixCall    = "call"
	PrefixToken   = "tok"
	PrefixClient  = "cli"
)

// Typed ID strings, one Go type per prefix.
type (
	SessionID string
	LogID     string
	CallID    string
	JTI       string
	ClientID  string
)

// Principal is who drives a control client: a verified token's JTI, or a ClientID when no token is in play.
type Principal string

// NewSessionID, NewLogID, NewCallID, NewJTI and NewClientID return fresh prefixed ULIDs.
func NewSessionID() SessionID { return SessionID(ulid.MustNewPrefixed(PrefixSession)) }
func NewLogID() LogID         { return LogID(ulid.MustNewPrefixed(PrefixLog)) }
func NewCallID() CallID       { return CallID(ulid.MustNewPrefixed(PrefixCall)) }
func NewJTI() JTI             { return JTI(ulid.MustNewPrefixed(PrefixToken)) }
func NewClientID() ClientID   { return ClientID(ulid.MustNewPrefixed(PrefixClient)) }

// ValidSession, ValidLog, ValidCall, ValidJTI and ValidClient report whether an ID is syntactically valid.
func ValidSession(s SessionID) bool { return validPrefixed(string(s), PrefixSession) }
func ValidLog(s LogID) bool         { return validPrefixed(string(s), PrefixLog) }
func ValidCall(s CallID) bool       { return validPrefixed(string(s), PrefixCall) }
func ValidJTI(s JTI) bool           { return validPrefixed(string(s), PrefixToken) }
func ValidClient(s ClientID) bool   { return validPrefixed(string(s), PrefixClient) }

// ParseSession, ParseLog, ParseCall, ParseJTI and ParseClient parse and validate an ID's prefix.
func ParseSession(s string) (SessionID, error) { return parseID[SessionID](s, PrefixSession) }
func ParseLog(s string) (LogID, error)         { return parseID[LogID](s, PrefixLog) }
func ParseCall(s string) (CallID, error)       { return parseID[CallID](s, PrefixCall) }
func ParseJTI(s string) (JTI, error)           { return parseID[JTI](s, PrefixToken) }
func ParseClient(s string) (ClientID, error)   { return parseID[ClientID](s, PrefixClient) }

func validPrefixed(s, want string) bool {
	_, err := parseID[string](s, want)
	return err == nil
}

func parseID[T ~string](s, want string) (T, error) {
	prefix, _, err := ulid.SplitPrefixed(s)
	if err != nil {
		return "", fmt.Errorf("ids: %w", err)
	}
	if prefix != want {
		return "", fmt.Errorf("ids: prefix %q, want %q", prefix, want)
	}
	return T(s), nil
}

// ErrInvalidPrefix is returned when a parsed ID has the wrong prefix.
var ErrInvalidPrefix = errors.New("ids: invalid prefix")
