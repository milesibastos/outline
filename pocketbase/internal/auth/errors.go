package auth

import (
	"net/http"
	"strings"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

// Error is a sign-in failure with Outline's error id, so the login page can
// show the same notices it does today (/?notice=<id with dashes>).
type Error struct {
	ID      string
	Status  int
	Message string
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.ID
}

// APIError is the error in the API's format, so api.Envelope writes it.
//
// @return the error with its status, id and message.
func (e *Error) APIError() *api.Error {
	return &api.Error{Status: e.Status, ID: e.ID, Message: e.Error()}
}

// Notice is the value of the login page's notice query parameter.
func (e *Error) Notice() string {
	return strings.ReplaceAll(e.ID, "_", "-")
}

func newError(id string, status int, message string) *Error {
	return &Error{ID: id, Status: status, Message: message}
}

// The ids match server/errors.ts in the Node server.
func errInvalidAuthentication(message string) *Error {
	if message == "" {
		message = "Invalid authentication"
	}
	return newError("invalid_authentication", http.StatusBadRequest, message)
}

func errAuthenticationRequired() *Error {
	return errAuthentication("Authentication required")
}

func errAuthentication(message string) *Error {
	return newError("authentication_required", http.StatusUnauthorized, message)
}

func errAuthorization(message string) *Error {
	return newError("authorization_error", http.StatusForbidden, message)
}

func errDomainNotAllowed() *Error {
	return newError("domain_not_allowed", http.StatusForbidden, "The domain is not allowed for this workspace")
}

func errInviteRequired() *Error {
	return newError("invite_required", http.StatusForbidden, "You need an invite to join this workspace")
}

func errProviderDisabled() *Error {
	return newError("authentication_provider_disabled", http.StatusForbidden, "Authentication method has been disabled by an admin")
}

func errTeamPendingDeletion() *Error {
	return newError("team_pending_deletion", http.StatusForbidden, "The workspace is pending deletion")
}

func errTeamDomainRequired() *Error {
	return newError("team_domain_required", http.StatusBadRequest, "Unable to determine workspace from current domain or subdomain")
}

func errGmailAccountCreation() *Error {
	return newError("gmail_account_creation", http.StatusBadRequest, "Cannot create account using personal gmail address")
}

func errUserSuspended() *Error {
	return newError("user_suspended", http.StatusForbidden, "Your access has been suspended by a workspace admin")
}

func errTeamSuspended() *Error {
	return newError("team_suspended", http.StatusForbidden, "This workspace has been suspended")
}

// errInvalidCode is a wrong or expired email sign-in code.
func errInvalidCode() *Error {
	return newError("invalid_code", http.StatusBadRequest, "")
}

func errAuth(message string) *Error {
	return newError("auth_error", http.StatusBadRequest, message)
}

// errProviderUnavailable is the sign-in error for an OAuth provider that
// answered 500 or more (server/middlewares/passport.ts). Its message is the
// provider's id, such as "oidc", which fail sends as the provider query
// parameter; the login page looks up the display name for that id in
// auth.config. Log the cause before this error replaces it.
func errProviderUnavailable(provider string) *Error {
	return newError("provider_unavailable", http.StatusServiceUnavailable, provider)
}

func errGraph(message string) *Error {
	return newError("graph_error", http.StatusBadRequest, message)
}

func errDiscordGuild() *Error {
	return newError("discord_guild_error", http.StatusBadRequest, "User is not a member of the required Discord server")
}

func errDiscordGuildRole() *Error {
	return newError("discord_guild_role_error", http.StatusBadRequest, "User does not have the required role from the Discord server")
}
