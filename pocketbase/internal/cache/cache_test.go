package cache_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/milesibastos/outline/pocketbase/internal/cache"
)

func TestGetOrSet(t *testing.T) {
	c := cache.New()
	var calls atomic.Int32
	fill := func() (string, bool, error) {
		calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		return "v", true, nil
	}

	// Concurrent misses fill once.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, ok, err := cache.GetOrSet(c, "k", time.Hour, fill); v != "v" || !ok || err != nil {
				t.Errorf("GetOrSet: %q %v %v", v, ok, err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("fill ran %d times", calls.Load())
	}

	// Errors and "no value" are not cached.
	boom := errors.New("boom")
	if _, _, err := cache.GetOrSet(c, "e", time.Hour, func() (int, bool, error) { return 0, false, boom }); !errors.Is(err, boom) {
		t.Fatalf("error: %v", err)
	}
	if _, ok, _ := cache.GetOrSet(c, "none", time.Hour, func() (int, bool, error) { return 0, false, nil }); ok {
		t.Fatal("ok without a value")
	}
	if _, ok := c.Get("none"); ok {
		t.Fatal("cached a missing value")
	}
}

func TestExpiryRemoveAndClear(t *testing.T) {
	c := cache.New()
	c.Set("short", 1, time.Millisecond)
	c.Set("unfurl:a", 1, 0)
	c.Set("unfurl:b", 2, 0)
	c.Set("other", 3, 0)
	time.Sleep(5 * time.Millisecond)
	if _, ok := c.Get("short"); ok {
		t.Fatal("expired entry found")
	}
	c.Clear("unfurl:")
	if _, ok := c.Get("unfurl:a"); ok {
		t.Fatal("Clear left a key with the prefix")
	}
	if v, ok := c.Get("other"); !ok || v != 3 {
		t.Fatal("Clear removed another key")
	}
	c.Remove("other")
	if _, ok := c.Get("other"); ok {
		t.Fatal("Remove left the key")
	}
}

func TestGetOrSetTTL(t *testing.T) {
	c := cache.New()
	set := func(key string, ttl time.Duration) {
		t.Helper()
		v, ok, err := cache.GetOrSetTTL(c, key, func() (string, time.Duration, bool, error) {
			return "v", ttl, true, nil
		})
		if v != "v" || !ok || err != nil {
			t.Fatalf("GetOrSetTTL: %q %v %v", v, ok, err)
		}
	}
	set("long", time.Hour)
	set("short", time.Nanosecond)

	// Each value is kept for the ttl its fill chose.
	time.Sleep(5 * time.Millisecond)
	if _, ok := c.Get("long"); !ok {
		t.Error("the value was not stored")
	}
	if _, ok := c.Get("short"); ok {
		t.Error("the value outlived its ttl")
	}
}
