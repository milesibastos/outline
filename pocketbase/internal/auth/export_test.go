package auth

// Unexported pieces the tests in auth_test use.
var (
	NewSessionTokenFor = newSessionToken
	ValidateSSOAccess  = validateSSOAccess
)

// ValidateSSOProps are ValidateSSOAccessTask's props for a user.
func ValidateSSOProps(userID string) any { return validateSSOProps{UserID: userID} }
