package api

import (
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
)

func TestLikeContainsParams(t *testing.T) {
	params := dbx.Params{}
	dbx.Or(LikeContains("name", "a_b"), LikeContains("email", "50%")).Build(nil, params)
	got := map[any]bool{}
	for _, v := range params {
		got[v] = true
	}
	if len(params) != 2 || !got[`%a\_b%`] || !got[`%50\%%`] {
		t.Fatalf("expected each pattern bound once and escaped, got %v", params)
	}
}
