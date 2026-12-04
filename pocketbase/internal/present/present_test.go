package present

import (
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// Expected colors come from Outline's stringToColor.
func TestStringToColorMatchesNode(t *testing.T) {
	cases := map[string]string{
		"3f2504e0-4f89-41d3-9a0c-0305e82c3301": "#1c9152",
		"00000000-0000-4000-8000-000000000000": "#e600e0",
		"a":                                    "#9E5CF7",
		"user-123":                             "#FF5C80",
	}
	for in, want := range cases {
		if got := StringToColor(in); got != want {
			t.Errorf("StringToColor(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestTime(t *testing.T) {
	dt, _ := types.ParseDateTime(time.Date(2026, 12, 1, 20, 0, 1, 5e6, time.UTC))
	if got := Time(dt); got != "2026-12-01T20:00:01.005Z" {
		t.Fatal(got)
	}
	if Time(types.DateTime{}) != nil {
		t.Fatal("zero time should be null")
	}
}

func TestTasks(t *testing.T) {
	data := []byte(`{"type":"doc","content":[{"type":"checkbox_list","content":[
		{"type":"checkbox_item","attrs":{"checked":true}},
		{"type":"checkbox_item","attrs":{"checked":false}}]},
		{"type":"blockquote","content":[{"type":"checkbox_list","content":[{"type":"checkbox_item","attrs":{"checked":true}}]}]}]}`)
	if got := Tasks(data); got != (TaskSummary{Completed: 2, Total: 3}) {
		t.Fatalf("%+v", got)
	}
}
