package oauth

import (
	"os"
	"strconv"
	"strings"
	"time"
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
	// AppName names the protected resource (APP_NAME, default "Outline").
	AppName string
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
		AppName:              os.Getenv("APP_NAME"),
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
	if c.AppName == "" {
		c.AppName = "Outline"
	}
	return c
}
