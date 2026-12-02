package oauth

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/milesibastos/outline/pocketbase/internal/fetch"
	"github.com/milesibastos/outline/pocketbase/internal/files"
)

// Config holds the OAuth provider settings of the Node server's
// environment (server/env.ts).
type Config struct {
	// AccessTokenLifetime is OAUTH_PROVIDER_ACCESS_TOKEN_LIFETIME (seconds,
	// default an hour).
	AccessTokenLifetime time.Duration
	// RefreshTokenLifetime is OAUTH_PROVIDER_REFRESH_TOKEN_LIFETIME (seconds,
	// default 30 days).
	RefreshTokenLifetime time.Duration
	// CodeLifetime is OAUTH_PROVIDER_AUTHORIZATION_CODE_LIFETIME (seconds,
	// default 5 minutes).
	CodeLifetime time.Duration
	// DisableDCR turns off dynamic client registration (OAUTH_DISABLE_DCR).
	DisableDCR bool
	// DisableCIMD turns off client ID metadata documents
	// (OAUTH_DISABLE_CIMD).
	DisableCIMD bool

	// StorageURLs are the origins file storage serves from (CDN_URL,
	// AWS_S3_UPLOAD_BUCKET_URL and AWS_S3_ACCELERATE_URL). A metadata
	// document hosted there could have been uploaded by a user, so it is
	// never fetched.
	StorageURLs []string

	// Storage keeps the copies of client logos (default: PocketBase's
	// filesystem with FILE_STORAGE_PREFIX).
	Storage *files.Storage

	// HTTPClient fetches metadata documents and client logos. Redirects are
	// never followed. The default refuses every private address, even
	// those ALLOWED_PRIVATE_IP_ADDRESSES allows elsewhere.
	HTTPClient *http.Client
}

// ConfigFromEnv reads Config from the environment.
func ConfigFromEnv() Config {
	// Unset or invalid values are 0, which withDefaults replaces.
	seconds := func(key string) time.Duration {
		n, _ := strconv.Atoi(os.Getenv(key))
		return time.Duration(n) * time.Second
	}
	flag := func(key string) bool {
		v := strings.ToLower(os.Getenv(key))
		return v == "true" || v == "1"
	}
	return Config{
		AccessTokenLifetime:  seconds("OAUTH_PROVIDER_ACCESS_TOKEN_LIFETIME"),
		RefreshTokenLifetime: seconds("OAUTH_PROVIDER_REFRESH_TOKEN_LIFETIME"),
		CodeLifetime:         seconds("OAUTH_PROVIDER_AUTHORIZATION_CODE_LIFETIME"),
		DisableDCR:           flag("OAUTH_DISABLE_DCR"),
		DisableCIMD:          flag("OAUTH_DISABLE_CIMD"),
		StorageURLs: []string{
			os.Getenv("CDN_URL"), os.Getenv("AWS_S3_UPLOAD_BUCKET_URL"), os.Getenv("AWS_S3_ACCELERATE_URL"),
		},
	}.withDefaults()
}

func (c Config) withDefaults() Config {
	if c.AccessTokenLifetime <= 0 {
		c.AccessTokenLifetime = time.Hour
	}
	if c.RefreshTokenLifetime <= 0 {
		c.RefreshTokenLifetime = 30 * 24 * time.Hour
	}
	if c.CodeLifetime <= 0 {
		c.CodeLifetime = 300 * time.Second
	}
	client := c.HTTPClient
	if client == nil {
		client = fetch.NewClient(fetch.Options{AllowIPAddressList: []string{}})
	}
	noRedirects := *client
	noRedirects.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.HTTPClient = &noRedirects
	return c
}
