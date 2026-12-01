package auth

import (
	"reflect"
	"testing"
)

func TestPasskeyName(t *testing.T) {
	mac := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Safari/537.36"
	for _, c := range []struct {
		aaguid, ua string
		transports []string
		want       string
	}{
		{"bada5566-a7aa-401f-bd96-45619a55120d", mac, nil, "1Password"},
		{aaguidChromiumBrowser, mac + " Electron/30.0", nil, "macOS App"},
		{"", mac, []string{"usb"}, "Chrome on macOS (Security Key)"},
		{"", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X)", []string{"internal"}, "iPhone"},
		{"", "", []string{"hybrid"}, "Phone"},
		{"", "curl/8", nil, "Passkey"},
	} {
		if got := passkeyName(c.aaguid, c.ua, c.transports); got != c.want {
			t.Errorf("passkeyName(%q, %q, %v) = %q, want %q", c.aaguid, c.ua, c.transports, got, c.want)
		}
	}
}

func TestSetFormField(t *testing.T) {
	body := map[string]any{}
	setFormField(body, "id", "a")
	setFormField(body, "response[clientDataJSON]", "b")
	setFormField(body, "response[signature]", "c")
	want := map[string]any{"id": "a", "response": map[string]any{"clientDataJSON": "b", "signature": "c"}}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("got %v", body)
	}
}
