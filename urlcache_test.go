// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"fmt"
	"sync"
	"testing"
)

// Repeated parameters must hit the bounded result cache and keep producing
// identical URLs.
func TestURLCacheRepeatedParamsHit(t *testing.T) {
	router := NewRouter()
	route := router.HandleFunc("/articles/{category}/{id:[0-9]+}", nil).Name("article")

	first, err := route.URL("category", "technology", "id", "42")
	if err != nil {
		t.Fatalf("first URL build failed: %v", err)
	}

	cache := route.urlCache
	if cache == nil {
		t.Fatal("expected URL cache to be lazily created")
	}
	if got := len(cache.items); got != 1 {
		t.Fatalf("expected 1 cached entry, got %d", got)
	}

	second, err := route.URL("id", "42", "category", "technology")
	if err != nil {
		t.Fatalf("second URL build failed: %v", err)
	}
	if second.String() != first.String() {
		t.Errorf("cached URL mismatch: got %q, want %q", second.String(), first.String())
	}
	if got := len(cache.items); got != 1 {
		t.Errorf("repeated params should reuse one cache entry, got %d", got)
	}

	other, err := route.URL("category", "science", "id", "7")
	if err != nil {
		t.Fatalf("other URL build failed: %v", err)
	}
	if other.String() == first.String() {
		t.Errorf("different params must not resolve to the cached URL")
	}
	if got := len(cache.items); got != 2 {
		t.Errorf("expected 2 cached entries, got %d", got)
	}
}

// A route change must invalidate the cache so stale links are never returned.
func TestURLCacheInvalidatedOnRouteChange(t *testing.T) {
	router := NewRouter()
	route := router.HandleFunc("/articles/{category}/{id:[0-9]+}", nil).Name("article")

	before, err := route.URL("category", "technology", "id", "42")
	if err != nil {
		t.Fatalf("URL build failed: %v", err)
	}
	if got := before.String(); got != "/articles/technology/42" {
		t.Fatalf("unexpected initial URL %q", got)
	}
	if route.urlCache == nil || len(route.urlCache.items) != 1 {
		t.Fatal("expected a populated URL cache before route change")
	}

	route.Queries("page", "{page:[0-9]+}")
	if route.urlCache != nil {
		t.Fatal("expected URL cache to be dropped when the route changes")
	}

	if _, err := route.URL("category", "technology", "id", "42"); err == nil {
		t.Fatal("expected missing new variable error after route change")
	}

	after, err := route.URL("category", "technology", "id", "42", "page", "3")
	if err != nil {
		t.Fatalf("rebuild after route change failed: %v", err)
	}
	if got := after.String(); got != "/articles/technology/42?page=3" {
		t.Errorf("expected rebuilt URL to reflect the new query matcher, got %q", got)
	}
}

// A custom BuildVarsFunc must still run on every call; its output must never
// be swallowed by a cached entry.
func TestURLCacheBuildVarsFuncNotSwallowed(t *testing.T) {
	router := NewRouter()
	var calls int
	route := router.HandleFunc("/orders/{id:[0-9]+}", nil).BuildVarsFunc(
		func(vars map[string]string) map[string]string {
			calls++
			vars["id"] = fmt.Sprintf("%d", calls)
			return vars
		},
	)

	first, err := route.URL("id", "ignored")
	if err != nil {
		t.Fatalf("first URL build failed: %v", err)
	}
	second, err := route.URL("id", "ignored")
	if err != nil {
		t.Fatalf("second URL build failed: %v", err)
	}

	if calls != 2 {
		t.Errorf("BuildVarsFunc should run on every build, got %d calls", calls)
	}
	if first.String() == second.String() {
		t.Errorf("dynamic BuildVarsFunc output was cached: both URLs are %q", first.String())
	}
	if got := first.String(); got != "/orders/1" {
		t.Errorf("unexpected first URL %q", got)
	}
	if got := second.String(); got != "/orders/2" {
		t.Errorf("unexpected second URL %q", got)
	}
}

// The cache is bounded: once the capacity is exceeded the least recently used
// entry is evicted instead of growing forever.
func TestURLCacheBoundedLRUEviction(t *testing.T) {
	cache := newURLResultCache()
	for i := 0; i < defaultURLCacheSize; i++ {
		cache.add(fmt.Sprintf("k%d", i), urlCacheEntry{path: fmt.Sprintf("p%d", i)})
	}
	if got := len(cache.items); got != defaultURLCacheSize {
		t.Fatalf("expected %d entries, got %d", defaultURLCacheSize, got)
	}

	// Touch k0 so it becomes the most recently used entry.
	if _, ok := cache.get("k0"); !ok {
		t.Fatal("expected k0 to be cached")
	}

	cache.add("overflow", urlCacheEntry{path: "p-overflow"})
	if got := len(cache.items); got != defaultURLCacheSize {
		t.Fatalf("cache must stay bounded at %d entries, got %d", defaultURLCacheSize, got)
	}
	if _, ok := cache.get("k1"); ok {
		t.Error("expected least recently used k1 to be evicted")
	}
	if _, ok := cache.get("k0"); !ok {
		t.Error("expected recently used k0 to be retained")
	}
	if _, ok := cache.get("overflow"); !ok {
		t.Error("expected newly added overflow entry to be cached")
	}
}

// Named route registration and lookup may run concurrently without racing.
func TestNamedRoutesConcurrentAccess(t *testing.T) {
	router := NewRouter()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			router.NewRoute().Name(fmt.Sprintf("route-%d", i))
		}(i)
	}
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = router.Get(fmt.Sprintf("route-%d", i))
			_ = router.GetRoute(fmt.Sprintf("route-%d", i))
		}(i)
	}
	wg.Wait()

	if got := len(router.namedRoutes); got != 20 {
		t.Errorf("expected 20 named routes, got %d", got)
	}
}

// Concurrent URL building must not race while lazily creating and sharing the
// per-route cache.
func TestURLBuildingConcurrent(t *testing.T) {
	router := NewRouter()
	route := router.HandleFunc("/articles/{category}/{id:[0-9]+}", nil)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := route.URL("category", "technology", "id", fmt.Sprintf("%d", i%8))
			if err != nil {
				t.Errorf("concurrent URL build failed: %v", err)
			}
		}(i)
	}
	wg.Wait()

	if got := len(route.urlCache.items); got != 8 {
		t.Errorf("expected 8 distinct cached URLs, got %d", got)
	}
}

func BenchmarkRouteURL(b *testing.B) {
	router := NewRouter()
	route := router.HandleFunc("/articles/{category}/{id:[0-9]+}", nil)

	b.Run("miss", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := route.URL("category", fmt.Sprintf("cat-%d", i), "id", "42"); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("hit", func(b *testing.B) {
		if _, err := route.URL("category", "technology", "id", "42"); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := route.URL("category", "technology", "id", "42"); err != nil {
				b.Fatal(err)
			}
		}
	})
}
