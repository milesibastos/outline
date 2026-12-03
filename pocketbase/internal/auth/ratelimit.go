package auth

import (
	"strings"
	"time"

	"github.com/pocketbase/pocketbase/core"
	"github.com/pocketbase/pocketbase/tools/security"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
)

// rateLimitUserTTL is how long RateLimitIdentifiers remembers the user of a
// session token (RateLimiter.TOKEN_CACHE_TTL_SECONDS).
const rateLimitUserTTL = time.Hour

// RateLimitIdentifiers returns the keys of api.DefaultRateLimit, as
// getRateLimiterIdentifiers in the Node server's rateLimiter middleware.
//
// A session token counts against its user, so that users behind one address
// do not share an allowance; its user is remembered for an hour, so the
// token is verified once. An API key or OAuth access token counts against
// the request's address and then the credential, as one credential may be
// used from many addresses, and it is not verified yet: a forged one must
// not get a fresh allowance. Any other request, or one whose token does not
// verify, counts against its address.
func RateLimitIdentifiers(cfg Config) func(e *core.RequestEvent) []string {
	users := cache.New()
	return func(e *core.RequestEvent) []string {
		ip := e.RealIP()
		token, _, err := requestToken(e)
		switch {
		case err != nil || token == "":
			return []string{ip}
		case strings.HasPrefix(token, OAuthAccessTokenPrefix) || isAPIKey(token):
			return []string{ip, CredentialRateLimitKey(token)}
		}
		// A token that does not verify is remembered for a minute, so that
		// replaying it does not cost a lookup per request.
		userID, _, _ := cache.GetOrSetTTL(users, security.SHA256(token), func() (string, time.Duration, bool, error) {
			s, err := UserForToken(e.App, cfg, token, requestHost(e))
			if err != nil {
				return "", time.Minute, true, nil
			}
			return s.User.Id, rateLimitUserTTL, true, nil
		})
		if userID == "" {
			return []string{ip}
		}
		return []string{userID}
	}
}

// CredentialRateLimitKey is RateLimiter.identifierForCredential: the key of
// an API key or OAuth access token, which holds a hash of the credential so
// that the credential itself is not kept.
func CredentialRateLimitKey(token string) string {
	return "cred:" + security.SHA256(token)
}
