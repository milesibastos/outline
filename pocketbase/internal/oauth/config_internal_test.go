package oauth

import "testing"

// TestEnvFlag mirrors toBoolean in server/env.ts, which reads the value as
// JSON by truthiness.
func TestEnvFlag(t *testing.T) {
	for value, want := range map[string]bool{
		"": false, "true": true, "false": false, "1": true, "0": false,
		"2": true, `"x"`: true, `""`: false, "null": false, "yes": false,
	} {
		if got := envFlag(value); got != want {
			t.Errorf("envFlag(%q) = %v, want %v", value, got, want)
		}
	}
}
