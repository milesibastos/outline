package filter

import (
	"testing"
	"time"
)

func TestIsDuration(t *testing.T) {
	for s, want := range map[string]bool{
		"P1D": true, "-P1W": true, "PT1H": true, "P1Y2M3DT4H5M6S": true,
		"P": false, "P1DT": false, "P1W1D": false, "1D": false, "P1.5D": false,
	} {
		if got := IsDuration(s); got != want {
			t.Errorf("IsDuration(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestFromDuration(t *testing.T) {
	base := time.Date(2024, 3, 31, 12, 0, 0, 0, time.UTC)
	for s, want := range map[string]time.Time{
		"-P1D":     time.Date(2024, 3, 30, 12, 0, 0, 0, time.UTC),
		"P1W":      time.Date(2024, 4, 7, 12, 0, 0, 0, time.UTC),
		"-P1M":     base.AddDate(0, -1, 0),
		"PT1H30M":  time.Date(2024, 3, 31, 13, 30, 0, 0, time.UTC),
		"-P1YT10S": time.Date(2023, 3, 31, 11, 59, 50, 0, time.UTC),
	} {
		if got := FromDuration(base, s); !got.Equal(want) {
			t.Errorf("FromDuration(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestParseLimits(t *testing.T) {
	s := Schema{"name": {Kind: String}}
	deep := `{"field":"name","operator":"eq","value":"x"}`
	for range 5 {
		deep = `{"operator":"AND","filters":[` + deep + `]}`
	}
	if _, err := Parse([]byte(`[`+deep+`]`), s); err == nil {
		t.Fatal("expected a depth error")
	}
	nodes, err := Parse([]byte(`[{"operator":"OR","filters":[{"field":"name","operator":"in","value":["a","b"]}]}]`), s)
	if err != nil || !HasField(Combine(nodes), "name") {
		t.Fatalf("unexpected %v %v", nodes, err)
	}
}
