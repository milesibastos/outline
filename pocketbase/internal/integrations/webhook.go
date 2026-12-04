package integrations

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"net/http"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
)

// webhookBodyKey keeps the body ValidateWebhook read.
const webhookBodyKey = "outlineWebhookBody"

// WebhookBody is the body of a webhook, which ValidateWebhook already read
// when it checked an HMAC.
func WebhookBody(e *core.RequestEvent) ([]byte, error) {
	if raw, ok := e.Get(webhookBodyKey).([]byte); ok {
		return raw, nil
	}
	return io.ReadAll(e.Request.Body)
}

// WebhookCheck configures ValidateWebhook.
type WebhookCheck struct {
	// SecretKey returns the secret the request is checked with; an empty
	// one refuses it.
	SecretKey func(e *core.RequestEvent) (string, error)

	// Signature reads the signature the service sent.
	Signature func(e *core.RequestEvent) string

	// Plain compares the signature with the secret itself, instead of an
	// HMAC-SHA256 of the body (hmacSign: false).
	Plain bool
}

// ValidateWebhook is the validateWebhook middleware: it refuses a service's
// webhook with 401 unless its signature matches. The HMAC is of the body
// as sent, which is what services sign; Node signs the body parsed and
// serialized again, which is the same for the compact JSON they send.
func ValidateWebhook(c WebhookCheck) *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{Func: func(e *core.RequestEvent) error {
		signature := c.Signature(e)
		if signature == "" {
			return e.String(http.StatusUnauthorized, "Missing signature header")
		}
		key, err := c.SecretKey(e)
		if err != nil {
			return err
		}
		if key == "" {
			return e.String(http.StatusUnauthorized, "Invalid signature")
		}
		expected := key
		if !c.Plain {
			raw, err := io.ReadAll(e.Request.Body)
			if err != nil {
				return err
			}
			e.Request.Body = io.NopCloser(bytes.NewReader(raw))
			e.Set(webhookBodyKey, raw)
			mac := hmac.New(sha256.New, []byte(key))
			mac.Write(raw)
			expected = hex.EncodeToString(mac.Sum(nil))
		}
		if subtle.ConstantTimeCompare([]byte(expected), []byte(signature)) != 1 {
			return e.String(http.StatusUnauthorized, "Invalid signature")
		}
		return e.Next()
	}}
}
