package integrations

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/milesibastos/outline/pocketbase/internal/api"
)

func TestReadSettingsFollowsTheZodUnion(t *testing.T) {
	cases := []struct {
		in, want string
		err      string
	}{
		{`{"url":"https://example.com","channel":"#a","channelId":"C1"}`, `{"url":"https://example.com"}`, ""},
		{`{"measurementId":"G-1","scriptName":"s.js","extra":1}`, `{"measurementId":"G-1","scriptName":"s.js"}`, ""},
		{`{"serviceTeamId":"T1"}`, `{"serviceTeamId":"T1"}`, ""},
		{`{"diagrams":{"url":"https://draw.example.com","x":1}}`, `{"diagrams":{"url":"https://draw.example.com"}}`, ""},
		{`{"gitlab":{"url":"https://gitlab.example.com","installation":{"id":1,"account":{"id":2,"name":"n","avatarUrl":"a"}}}}`,
			`{"gitlab":{"url":"https://gitlab.example.com","installation":{"id":1,"account":{"id":2,"name":"n","avatarUrl":"a"}}}}`, ""},

		// Nested objects drop the keys they do not name too.
		{`{"gitlab":{"installation":{"id":1,"x":1,"account":{"id":2,"name":"n","avatarUrl":"a","token":"t"}}}}`,
			`{"gitlab":{"installation":{"id":1,"account":{"id":2,"name":"n","avatarUrl":"a"}}}}`, ""},
		{`{"gitlab":{"installation":{"id":"1"}}}`, ``, "settings: Invalid input"},
		{`{}`, ``, "settings: Invalid input"},
		{`"text"`, ``, "settings: "},

		// zod reports the issue of the only option that failed nothing but a
		// url's format, else that the input is invalid.
		{`{"url":"not a url"}`, ``, "url: Invalid URL"},
		{`{"measurementId":"G-1","instanceUrl":"nope"}`, ``, "instanceUrl: Invalid URL"},
		{`{"diagrams":{"url":"nope"}}`, ``, "url: Invalid URL"},
		{`{"gitlab":{"url":"nope"}}`, ``, "url: Invalid URL"},
		{`{"url":"nope","channel":"#a","channelId":"C1"}`, ``, "settings: Invalid input"},
		{`{"url":1}`, ``, "settings: Invalid input"},
	}
	for _, c := range cases {
		got, err := readSettings(api.Body{"settings": json.RawMessage(c.in)})
		if c.err != "" {
			if err == nil {
				t.Errorf("%s: no error, got %v", c.in, got)
			} else if !strings.HasPrefix(err.Error(), c.err) {
				t.Errorf("%s: error %q, want %q", c.in, err, c.err)
			}
			continue
		}
		var want map[string]any
		_ = json.Unmarshal([]byte(c.want), &want)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, %v", c.in, got, err)
		}
	}
}
