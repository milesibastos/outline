package repo_test

import (
	"sync/atomic"
	"testing"
)

// BenchmarkUpdateStarParallel measures audited writes per second when every
// request competes for SQLite's single write slot: each iteration is a
// transaction that reads the star, checks the owner, updates it and inserts
// its event.
func BenchmarkUpdateStarParallel(b *testing.B) {
	f := setup(b, 8, 1)
	ids := make([]string, len(f.users))
	for i := range f.users {
		s, err := f.store.CreateStar(f.as(i), f.docs[0].Id, "", "")
		if err != nil {
			b.Fatal(err)
		}
		ids[i] = s.ID
	}
	var next atomic.Int64
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		u := int(next.Add(1)-1) % len(ids)
		ctx := f.as(u)
		i := 0
		for pb.Next() {
			i++
			idx := "a" + string(rune('a'+i%26))
			if _, err := f.store.UpdateStar(ctx, ids[u], idx); err != nil {
				b.Error(err)
				return
			}
		}
	})
}
