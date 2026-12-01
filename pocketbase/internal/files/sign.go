package files

import (
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// DefaultSignedURLExpires is the default lifetime of a download URL.
	DefaultSignedURLExpires = 300 * time.Second
	// uploadSignatureExpires is the lifetime of an upload signature.
	uploadSignatureExpires = time.Hour
	// maxSigningWindow is the longest period over which the signing
	// timestamp is held constant (see signingDate).
	maxSigningWindow = 15 * time.Minute

	tokenTypeDownload = "attachment"
	tokenTypeUpload   = "attachment-upload"
)

// ErrInvalidSignature is returned for signatures that are malformed,
// expired, signed with another key, or scoped to another key or purpose.
var ErrInvalidSignature = errors.New("invalid signature")

type fileClaims struct {
	Key  string `json:"key"`
	Type string `json:"type"`
	jwt.RegisteredClaims
}

// signingWindow mirrors BaseStorage.getSigningWindow.
func signingWindow(expiresIn time.Duration) time.Duration {
	return min(maxSigningWindow, (expiresIn / 2).Truncate(time.Second))
}

// signingDate rounds now down to a fixed window so that repeated signatures
// of the same key produce the same URL and caches can be reused.
func signingDate(now time.Time, expiresIn time.Duration) time.Time {
	window := signingWindow(expiresIn)
	if window < time.Second {
		return now
	}
	return now.Truncate(window)
}

// SignedURLMinimumLifetime is how long a signed URL is always valid for,
// after signing time alignment. Use it to cap caching of a redirect.
func SignedURLMinimumLifetime(expiresIn time.Duration) time.Duration {
	return expiresIn - signingWindow(expiresIn)
}

func sign(secret, key, typ string, issuedAt time.Time, expiresIn time.Duration) (string, error) {
	if secret == "" {
		return "", errors.New("SECRET_KEY is required to sign file URLs")
	}
	claims := fileClaims{
		Key:  key,
		Type: typ,
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(issuedAt),
			ExpiresAt: jwt.NewNumericDate(issuedAt.Add(expiresIn)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
}

// verify checks a signature and returns the key it is scoped to.
func verify(secret, token, typ string) (string, error) {
	if secret == "" {
		return "", ErrInvalidSignature
	}
	claims := &fileClaims{}
	_, err := jwt.ParseWithClaims(token, claims, func(*jwt.Token) (any, error) {
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}), jwt.WithExpirationRequired())
	if err != nil || claims.Type != typ || claims.Key == "" {
		return "", ErrInvalidSignature
	}
	return claims.Key, nil
}

// SignUpload returns a short-lived signature that authorizes uploading to key
// through files.create, without a session.
func (c Config) SignUpload(key string) (string, error) {
	return sign(c.SecretKey, key, tokenTypeUpload, time.Now(), uploadSignatureExpires)
}

// VerifyUpload checks that sig authorizes an upload to key.
func (c Config) VerifyUpload(sig, key string) error {
	signed, err := verify(c.SecretKey, sig, tokenTypeUpload)
	if err != nil {
		return err
	}
	if signed != key {
		return ErrInvalidSignature
	}
	return nil
}

// SignedURL returns a files.get URL that serves key to anyone holding it
// until it expires.
func (c Config) SignedURL(key string, expiresIn time.Duration) (string, error) {
	if expiresIn <= 0 {
		expiresIn = DefaultSignedURLExpires
	}
	sig, err := sign(c.SecretKey, key, tokenTypeDownload, signingDate(time.Now(), expiresIn), expiresIn)
	if err != nil {
		return "", err
	}
	return c.URL + "/api/files.get?sig=" + url.QueryEscape(sig), nil
}

// VerifyDownload returns the key a files.get signature grants access to.
func (c Config) VerifyDownload(sig string) (string, error) {
	return verify(c.SecretKey, sig, tokenTypeDownload)
}

// URLForKey returns the unsigned files.get URL of key, matching
// LocalStorage.getUrlForKey. It only works for files that need no
// authorization or with a session.
func URLForKey(key string) string {
	return "/api/files.get?key=" + strings.ReplaceAll(url.QueryEscape(key), "%2F", "/")
}
