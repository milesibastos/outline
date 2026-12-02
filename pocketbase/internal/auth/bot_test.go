package auth

import "testing"

func TestIsBot(t *testing.T) {
	for ua, want := range map[string]bool{
		"": false,
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36": false,
		"Mozilla/5.0 (compatible; Googlebot/2.1; +http://www.google.com/bot.html)":                                          true,
		"Slackbot-LinkExpanding 1.0 (+https://api.slack.com/robots)":                                                        true,
		"facebookexternalhit/1.1":            true,
		"WhatsApp/2.23.20.0":                 true,
		"curl/8.4.0":                         true,
		"python-requests/2.31.0":             true,
		"Go-http-client/1.1":                 true,
		"Mozilla/5.0 HeadlessChrome/120.0.0": true,
		"Mozilla/5.0 (compatible; Example/1.0; +https://example.com/about)": true,
		"okhttp/4.12.0":         true,
		"axios/1.7.2":           true,
		"PostmanRuntime/7.39.0": true,
	} {
		if got := IsBot(ua); got != want {
			t.Errorf("IsBot(%q) = %v, want %v", ua, got, want)
		}
	}
}
