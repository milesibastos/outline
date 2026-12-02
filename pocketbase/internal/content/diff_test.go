package content

import (
	"context"
	"testing"
	"time"
)

func TestEqual(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{`{"a":1,"b":[1,2]}`, `{"a":1,"b":[1,2]}`, true},
		{`{"a":1,"b":[1,2]}`, `{"b":[1,2], "a":1}`, true},
		{`{"a":1}`, `{"a":2}`, false},
		{`{"a":1}`, ``, false},
		{``, ``, true},
	} {
		var a, b Data
		if tc.a != "" {
			a = Data(tc.a)
		}
		if tc.b != "" {
			b = Data(tc.b)
		}
		if got := Equal(a, b); got != tc.want {
			t.Errorf("Equal(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

func TestMarkdownDiff(t *testing.T) {
	ctx, stub := context.Background(), &Stub{}
	parse := func(markdown string) Data {
		data, err := stub.MarkdownToProsemirror(ctx, markdown)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before, after := parse("One\n\nTwo"), parse("One\n\nThree")
	for _, tc := range []struct {
		before, after Data
		want          string
	}{
		{before, after, "@@ -1,3 +1,3 @@\n One\n \n-Two\n+Three"},
		{nil, before, "@@ -0,0 +1,3 @@\n+One\n+\n+Two"},
		{before, before, ""},
		{nil, nil, ""},
	} {
		diff, ok, err := MarkdownDiff(ctx, stub, tc.before, tc.after, 2, time.Second)
		if err != nil || !ok || diff != tc.want {
			t.Errorf("got %q, %v, %v; want %q", diff, ok, err, tc.want)
		}
	}
}
