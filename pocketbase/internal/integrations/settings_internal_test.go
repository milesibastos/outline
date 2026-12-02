package integrations

import (
	"encoding/json"
	"reflect"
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
		{`{"measurementId":"G-1","instanceUrl":"nope"}`, ``, "settings"},
		{`{"serviceTeamId":"T1"}`, `{"serviceTeamId":"T1"}`, ""},
		{`{"diagrams":{"url":"https://draw.example.com","x":1}}`, `{"diagrams":{"url":"https://draw.example.com"}}`, ""},
		{`{"gitlab":{"url":"https://gitlab.example.com","installation":{"id":1,"account":{"id":2,"name":"n","avatarUrl":"a"}}}}`,
			`{"gitlab":{"url":"https://gitlab.example.com","installation":{"id":1,"account":{"id":2,"name":"n","avatarUrl":"a"}}}}`, ""},
		{`{"gitlab":{"installation":{"id":"1"}}}`, ``, "settings"},
		{`{"url":"not a url"}`, ``, "url"},
		{`{}`, ``, "settings"},
		{`"text"`, ``, "settings"},
	}
	for _, c := range cases {
		got, err := readSettings(api.Body{"settings": json.RawMessage(c.in)})
		if c.err != "" {
			if err == nil {
				t.Errorf("%s: no error, got %v", c.in, got)
			} else if want := c.err + ": "; err.Error()[:len(want)] != want {
				t.Errorf("%s: error %q", c.in, err)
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
