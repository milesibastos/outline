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
		"-P1M":     time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC),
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

func TestScalar(t *testing.T) {
	b := &builder{now: time.Date(2024, 3, 31, 12, 0, 0, 0, time.UTC)}
	for _, c := range []struct {
		kind     Kind
		operator string
		value    any
		want     any
	}{
		// Every datetime matchesKind accepts compares as a stored datetime.
		{Date, "lt", "2024-01-01T10:00Z", "2024-01-01 10:00:00.000Z"},
		{Date, "lt", "2024-01-01T10:00+02:00", "2024-01-01 08:00:00.000Z"},
		{Date, "lt", "2024-01-01T10:00+0200", "2024-01-01 08:00:00.000Z"},
		{Date, "lt", "2024-01-01T10:00:00.5-01:00", "2024-01-01 11:00:00.500Z"},
		{Date, "eq", "2024-01-01", "2024-01-01 00:00:00.000Z"},
		{Date, "gte", "-P1D", "2024-03-30 12:00:00.000Z"},

		// Ids are stored in lowercase.
		{UUID, "eq", "0F8FAD5B-D9CB-469F-A165-70867728950E", "0f8fad5b-d9cb-469f-a165-70867728950e"},
	} {
		if !matchesKind(c.kind, c.value, c.operator) {
			t.Fatalf("%v is not a valid %s", c.value, c.kind)
		}
		if got := b.scalar(c.kind, c.operator, c.value); got != c.want {
			t.Errorf("scalar(%s, %v) = %v, want %v", c.kind, c.value, got, c.want)
		}
	}
}
