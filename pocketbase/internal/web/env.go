package web

import (
	"cmp"
	"encoding/json"
	"strings"
)

// publicEnv returns the environment variables that the Node server marks
// @Public (server/env.ts and plugins/*/server/env.ts), with the same
// defaults. Optional variables that are not set are left out, as
// JSON.stringify drops undefined values. EMAIL_ENABLED depends on the
// mailer settings, so render adds it. Nothing secret belongs here: it is
// written into every page.
func publicEnv(cfg Config, appName, lang string) map[string]any {
	getenv := cfg.getenv
	env := map[string]any{
		"ENVIRONMENT":                  cfg.Environment,
		"APP_NAME":                     appName,
		"DEFAULT_LANGUAGE":             lang,
		"AWS_S3_ACCELERATE_URL":        getenv("AWS_S3_ACCELERATE_URL"),
		"AWS_S3_UPLOAD_BUCKET_URL":     getenv("AWS_S3_UPLOAD_BUCKET_URL"),
		"FILE_STORAGE_IMPORT_MAX_SIZE": cfg.Files.ImportMaxSize,
	}
	if u := cfg.Auth.URL; u != "" {
		env["URL"] = u
		env["COLLABORATION_URL"] = collaborationURL(cmp.Or(getenv("COLLABORATION_URL"), u))
	}
	optional := map[string]string{
		"CDN_URL":             cfg.CDNURL,
		"DROPBOX_APP_KEY":     getenv("DROPBOX_APP_KEY"),
		"SENTRY_DSN":          getenv("SENTRY_DSN"),
		"SENTRY_TUNNEL":       getenv("SENTRY_TUNNEL"),
		"GOOGLE_ANALYTICS_ID": getenv("GOOGLE_ANALYTICS_ID"),
		"VERSION":             cmp.Or(getenv("SOURCE_COMMIT"), getenv("SOURCE_VERSION")),
		"FIGMA_CLIENT_ID":     getenv("FIGMA_CLIENT_ID"),
		"GITHUB_CLIENT_ID":    getenv("GITHUB_CLIENT_ID"),
		"GITHUB_APP_NAME":     getenv("GITHUB_APP_NAME"),
		"GITLAB_CLIENT_ID":    getenv("GITLAB_CLIENT_ID"),
		"LINEAR_CLIENT_ID":    getenv("LINEAR_CLIENT_ID"),
		"NOTION_CLIENT_ID":    getenv("NOTION_CLIENT_ID"),
		"OIDC_LOGOUT_URI":     getenv("OIDC_LOGOUT_URI"),
		"SLACK_CLIENT_ID":     cmp.Or(getenv("SLACK_CLIENT_ID"), getenv("SLACK_KEY")),
		"SLACK_APP_ID":        getenv("SLACK_APP_ID"),
	}
	for k, v := range optional {
		if v != "" {
			env[k] = v
		}
	}
	// toOptionalBoolean: any JSON value, by truthiness.
	var disableRedirect any
	if v := getenv("OIDC_DISABLE_REDIRECT"); v != "" && json.Unmarshal([]byte(v), &disableRedirect) == nil {
		env["OIDC_DISABLE_REDIRECT"] = truthy(disableRedirect)
	}
	return env
}

// collaborationURL is COLLABORATION_URL in server/env.ts: the websocket
// form of the URL.
func collaborationURL(u string) string {
	u = strings.TrimSuffix(u, "/")
	if strings.HasPrefix(u, "http") {
		u = "ws" + strings.TrimPrefix(u, "http")
	}
	return u
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	default:
		return true
	}
}
