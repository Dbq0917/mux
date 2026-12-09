// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func noopHandler(w http.ResponseWriter, r *http.Request) {}

func newTestRequest(method, target string) *http.Request {
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		panic(err)
	}
	return req
}

func serve(router *Router, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, newTestRequest(http.MethodGet, target))
	return recorder
}

func TestHandleCheckedRejectsDuplicatePath(t *testing.T) {
	router := NewRouter()

	first, err := router.HandleFuncChecked("/users", noopHandler)
	if err != nil {
		t.Fatalf("first registration should succeed, got %v", err)
	}
	if first.GetError() != nil {
		t.Fatalf("first route should carry no error, got %v", first.GetError())
	}

	second, err := router.HandleFuncChecked("/users", noopHandler)
	if !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("second registration should fail with ErrDuplicateRoute, got %v", err)
	}
	if !errors.Is(second.GetError(), ErrDuplicateRoute) {
		t.Fatalf("second route should carry the conflict error, got %v", second.GetError())
	}
	if router.RouteCount() != 1 {
		t.Fatalf("rejected route must not be counted, got %d", router.RouteCount())
	}
	if router.routes[0] != first {
		t.Fatal("the original route must remain registered")
	}
}

func TestSamePathWithDifferentMethodsDoesNotConflict(t *testing.T) {
	router := NewRouter()
	router.HandleFunc("/api", noopHandler).Methods(http.MethodPost)

	getRoute := router.NewRoute().Path("/api").Methods(http.MethodGet).HandlerFunc(noopHandler)
	if err := router.CheckRoute(getRoute); err != nil {
		t.Fatalf("same path with a different method must not conflict, got %v", err)
	}

	duplicateGet := router.NewRoute().Path("/api").Methods(http.MethodGet).HandlerFunc(noopHandler)
	if err := router.CheckRoute(duplicateGet); !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("identical method+path must conflict, got %v", err)
	}
}

func TestSamePathWithDifferentQueriesDoesNotConflict(t *testing.T) {
	router := NewRouter()
	router.HandleFunc("/api", noopHandler).
		Queries("foo", "{foo:[0-9]+}").Methods(http.MethodGet)

	otherQuery := router.NewRoute().Path("/api").
		Queries("bar", "{bar:[0-9]+}").Methods(http.MethodGet).HandlerFunc(noopHandler)
	if err := router.CheckRoute(otherQuery); err != nil {
		t.Fatalf("different query matchers must not conflict, got %v", err)
	}

	sameQuery := router.NewRoute().Path("/api").
		Queries("foo", "{foo:[0-9]+}").Methods(http.MethodGet).HandlerFunc(noopHandler)
	if err := router.CheckRoute(sameQuery); !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("identical query matcher must conflict, got %v", err)
	}
}

func TestSamePathWithDifferentHeadersDoesNotConflict(t *testing.T) {
	router := NewRouter()
	router.HandleFunc("/canary", noopHandler).
		Headers("X-Canary", "old").Methods(http.MethodGet)

	newCanary := router.NewRoute().Path("/canary").
		Headers("X-Canary", "new").Methods(http.MethodGet).HandlerFunc(noopHandler)
	if err := router.CheckRoute(newCanary); err != nil {
		t.Fatalf("different header matchers must not conflict, got %v", err)
	}

	sameCanary := router.NewRoute().Path("/canary").
		Headers("X-Canary", "old").Methods(http.MethodGet).HandlerFunc(noopHandler)
	if err := router.CheckRoute(sameCanary); !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("identical header matcher must conflict, got %v", err)
	}
}

func TestCheckConflictsReportsDuplicates(t *testing.T) {
	router := NewRouter()
	router.HandleFunc("/a", noopHandler)
	router.HandleFunc("/b", noopHandler)
	if err := router.CheckConflicts(); err != nil {
		t.Fatalf("distinct routes must not conflict, got %v", err)
	}

	router.HandleFunc("/b", noopHandler)
	if err := router.CheckConflicts(); !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("duplicate route must be detected, got %v", err)
	}
}

func TestEquivalentTemplatesShareSignature(t *testing.T) {
	first := (&Route{}).Path("/items/{id}")
	second := (&Route{}).Path(`/items/{id:[^/]+}`)

	firstSignature, ok := signature(first)
	if !ok {
		t.Fatal("first route should produce a signature")
	}
	secondSignature, ok := signature(second)
	if !ok {
		t.Fatal("second route should produce a signature")
	}
	if firstSignature != secondSignature {
		t.Fatalf("templates compiling to the same regexp must share a signature:\n%q\n%q",
			firstSignature, secondSignature)
	}
}

func TestRemoveRoute(t *testing.T) {
	router := NewRouter()
	keep := router.NewRoute().Path("/keep").HandlerFunc(noopHandler)
	drop := router.NewRoute().Path("/drop").HandlerFunc(noopHandler).Name("drop")

	if !router.RemoveRoute(drop) {
		t.Fatal("RemoveRoute should return true for a registered route")
	}
	if router.RemoveRoute(drop) {
		t.Fatal("RemoveRoute should return false the second time")
	}
	if router.RouteCount() != 1 || router.routes[0] != keep {
		t.Fatal("only the removed route should disappear")
	}
	if router.Get("drop") != nil {
		t.Fatal("the named route mapping should be removed")
	}
}

func TestReplaceRouteSwapsHandlerAndKeepsCount(t *testing.T) {
	router := NewRouter()

	oldCalled := false
	oldRoute := router.NewRoute().Path("/canary").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		oldCalled = true
	})

	newCalled := false
	newRoute := router.NewRoute().Path("/canary").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		newCalled = true
	})

	if err := router.ReplaceRoute(newRoute); err != nil {
		t.Fatalf("ReplaceRoute should succeed, got %v", err)
	}
	if router.RouteCount() != 1 {
		t.Fatalf("replacement must not increase the route count, got %d", router.RouteCount())
	}
	if router.routes[0] != newRoute {
		t.Fatal("the new route must take the old route's position")
	}

	serve(router, "/canary")
	if oldCalled {
		t.Fatal("the replaced handler must never run again")
	}
	if !newCalled {
		t.Fatal("the new handler must handle the request")
	}

	_ = oldRoute
}

func TestReplaceRouteWithoutMatchReturnsDuplicateError(t *testing.T) {
	router := NewRouter()
	router.HandleFunc("/existing", noopHandler)

	orphan := router.NewRoute().Path("/new").HandlerFunc(noopHandler)
	router.RemoveRoute(orphan)

	err := router.ReplaceRoute(orphan)
	if !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("replacing nothing should report ErrDuplicateRoute, got %v", err)
	}
	if router.RouteCount() != 1 {
		t.Fatalf("failed replacement must not change the route count, got %d", router.RouteCount())
	}
}

func TestReplaceRoutePreservesPositionOfNeighbours(t *testing.T) {
	router := NewRouter()
	first := router.NewRoute().Path("/first").HandlerFunc(noopHandler)
	router.NewRoute().Path("/middle").HandlerFunc(noopHandler)
	last := router.NewRoute().Path("/last").HandlerFunc(noopHandler)

	replacement := router.NewRoute().Path("/middle").HandlerFunc(noopHandler)
	if err := router.ReplaceRoute(replacement); err != nil {
		t.Fatalf("ReplaceRoute should succeed, got %v", err)
	}

	got := []*Route{router.routes[0], router.routes[1], router.routes[2]}
	want := []*Route{first, replacement, last}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("position %d changed: got %p want %p", i, got[i], want[i])
		}
	}
}

func TestReplaceRouteUpdatesNamedRoute(t *testing.T) {
	router := NewRouter()
	router.NewRoute().Path("/named").HandlerFunc(noopHandler).Name("canary")

	replacement := router.NewRoute().Path("/named").HandlerFunc(noopHandler).Name("canary")
	if err := router.ReplaceRoute(replacement); err != nil {
		t.Fatalf("ReplaceRoute should succeed, got %v", err)
	}
	if router.Get("canary") != replacement {
		t.Fatal("the named route lookup must point at the replacement")
	}
}

func TestReplaceRouteAcceptsExternalRoute(t *testing.T) {
	router := NewRouter()
	router.HandleFuncChecked("/swap", noopHandler)

	hit := false
	external := &Route{
		routeConf:   copyRouteConf(router.routeConf),
		namedRoutes: router.namedRoutes,
	}
	external.Path("/swap").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
	})

	if err := router.ReplaceRoute(external); err != nil {
		t.Fatalf("external route should be accepted, got %v", err)
	}
	if router.RouteCount() != 1 || router.routes[0] != external {
		t.Fatalf("the external route must take over, count=%d", router.RouteCount())
	}
	serve(router, "/swap")
	if !hit {
		t.Fatal("the external replacement handler must run")
	}
	if _, err := router.HandleFuncChecked("/swap", noopHandler); !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("the external route must be indexed, got %v", err)
	}
}

func TestIndependentRoutesKeepTheirBehavior(t *testing.T) {
	router := NewRouter()
	oldHit := false
	newHit := false
	router.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		oldHit = true
	})
	router.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
		newHit = true
	})

	if err := router.CheckConflicts(); err != nil {
		t.Fatalf("independent routes must not conflict, got %v", err)
	}

	serve(router, "/old")
	serve(router, "/new")
	if !oldHit || !newHit {
		t.Fatalf("both independent handlers must run (old=%v new=%v)", oldHit, newHit)
	}
}

func TestLegacyHandleStillAllowsDuplicates(t *testing.T) {
	router := NewRouter()
	first := router.HandleFunc("/legacy", noopHandler)
	second := router.HandleFunc("/legacy", noopHandler)

	if first == nil || second == nil {
		t.Fatal("legacy HandleFunc must remain backwards compatible")
	}
	if router.RouteCount() != 2 {
		t.Fatalf("legacy registration behavior must be unchanged, got %d routes", router.RouteCount())
	}

	firstHit := false
	secondHit := false
	first.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstHit = true
	})
	second.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondHit = true
	})

	serve(router, "/legacy")
	if !firstHit || secondHit {
		t.Fatalf("first-registered-first-match semantics must be unchanged (first=%v second=%v)",
			firstHit, secondHit)
	}
}

func TestBuildOnlyAndBrokenRoutesAreIgnored(t *testing.T) {
	router := NewRouter()
	router.NewRoute().BuildOnly().Name("url-only")

	broken := router.NewRoute().Path("/broken")
	broken.err = errors.New("boom")

	healthy := router.NewRoute().Path("/healthy").HandlerFunc(noopHandler)
	if err := router.CheckRoute(healthy); err != nil {
		t.Fatalf("build-only and broken routes must not participate in conflict checks, got %v", err)
	}
}

func TestGrayscaleCanaryWorkflow(t *testing.T) {
	router := NewRouter()

	// The legacy handler serves every customer first.
	legacyHits := 0
	legacy, err := router.HandleFuncChecked("/checkout",
		func(w http.ResponseWriter, r *http.Request) { legacyHits++ })
	if err != nil {
		t.Fatalf("legacy registration failed: %v", err)
	}

	// A canary route keyed on a customer-tier header is a distinct route,
	// not a duplicate of the legacy one.
	canaryHits := 0
	canary := router.NewRoute().Path("/checkout").
		Headers("X-Customer-Tier", "canary").
		HandlerFunc(func(w http.ResponseWriter, r *http.Request) { canaryHits++ })
	if _, err := router.RegisterChecked(canary); err != nil {
		t.Fatalf("header-based canary must register as an independent route: %v", err)
	}
	if router.RouteCount() != 2 {
		t.Fatalf("the independent canary route must be counted, got %d", router.RouteCount())
	}

	// Registering the exact same legacy route twice is rejected on the spot.
	if _, err := router.HandleFuncChecked("/checkout", noopHandler); !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("duplicate legacy registration must fail immediately, got %v", err)
	}

	// Promote the canary: it must fully replace the legacy route.
	promoted := router.NewRoute().Path("/checkout").
		HandlerFunc(func(w http.ResponseWriter, r *http.Request) { canaryHits++ })
	if err := router.ReplaceRoute(promoted); err != nil {
		t.Fatalf("canary promotion failed: %v", err)
	}
	if router.RouteCount() != 2 {
		t.Fatalf("only the legacy route must be swapped, count should stay 2, got %d",
			router.RouteCount())
	}

	recorder := httptest.NewRecorder()
	canaryRequest := newTestRequest(http.MethodGet, "/checkout")
	router.ServeHTTP(recorder, canaryRequest)
	if canaryHits != 1 || legacyHits != 0 {
		t.Fatalf("only the canary handler should run (canary=%d legacy=%d)",
			canaryHits, legacyHits)
	}

	_ = legacy
}

func TestPerformanceRequirements(t *testing.T) {
	// The race detector instruments every memory access and inflates the
	// matching loop by more than an order of magnitude, so the wall-clock
	// guarantees are only meaningful without it. Functional race coverage
	// still runs in the rest of the suite under -race.
	if raceEnabled {
		t.Skip("wall-clock performance assertions are not meaningful under -race")
	}

	t.Run("500 checked registrations under 50ms", func(t *testing.T) {
		router := NewRouter()
		handler := http.HandlerFunc(noopHandler)

		start := time.Now()
		for i := 0; i < 500; i++ {
			if _, err := router.HandleChecked(
				"/tenant/"+strconv.Itoa(i)+"/resource/{id}",
				handler,
			); err != nil {
				t.Fatalf("unexpected conflict: %v", err)
			}
		}
		if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
			t.Fatalf("registering 500 routes took %v, want under 50ms", elapsed)
		}
	})

	t.Run("10000 matches under 1s without conflict errors", func(t *testing.T) {
		router := NewRouter()
		handler := http.HandlerFunc(noopHandler)
		for i := 0; i < 500; i++ {
			router.HandleFunc(
				"/tenant/"+strconv.Itoa(i)+"/resource/{id}",
				handler,
			)
		}

		requests := make([]*http.Request, 10000)
		for i := range requests {
			requests[i] = newTestRequest(http.MethodGet,
				"/tenant/"+strconv.Itoa(i%500)+"/resource/42")
		}

		start := time.Now()
		var match RouteMatch
		for i := 0; i < 10000; i++ {
			match = RouteMatch{}
			if !router.Match(requests[i], &match) {
				t.Fatalf("request %d did not match any route", i)
			}
			if match.MatchErr != nil {
				t.Fatalf("request %d produced a match error: %v", i, match.MatchErr)
			}
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("10000 matches took %v, want under 1s", elapsed)
		}
	})
}

func TestSignatureIndexSurvivesAlternatingMutations(t *testing.T) {
	router := NewRouter()

	// Interleave checked registrations, removals and legacy registrations.
	first, err := router.HandleFuncChecked("/a", noopHandler)
	if err != nil {
		t.Fatal(err)
	}
	router.HandleFunc("/b", noopHandler) // legacy: index must rebuild lazily
	second, err := router.HandleFuncChecked("/c", noopHandler)
	if err != nil {
		t.Fatal(err)
	}
	router.RemoveRoute(first)
	router.HandleFunc("/d", noopHandler) // legacy again
	router.RemoveRoute(second)

	// Re-registering a removed path must be allowed: its signature was
	// dropped from the index.
	if _, err := router.HandleFuncChecked("/a", noopHandler); err != nil {
		t.Fatalf("removed route signature must be forgotten, got %v", err)
	}
	if _, err := router.HandleFuncChecked("/b", noopHandler); !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("legacy route must still be indexed lazily, got %v", err)
	}
	if err := router.CheckConflicts(); err != nil {
		t.Fatalf("router should be conflict free, got %v", err)
	}
}

func TestCheckedRegistrationStaysIncremental(t *testing.T) {
	router := NewRouter()

	first, err := router.HandleFuncChecked("/p/0", noopHandler)
	if err != nil {
		t.Fatal(err)
	}
	rebuildsAfterFirst := router.signatureVersion
	if rebuildsAfterFirst != 0 {
		t.Fatalf("the first registration is incremental, got %d rebuilds", rebuildsAfterFirst)
	}

	for i := 1; i < 200; i++ {
		if _, err := router.HandleFuncChecked(
			"/p/"+strconv.Itoa(i), noopHandler,
		); err != nil {
			t.Fatal(err)
		}
	}
	if router.signatureVersion != rebuildsAfterFirst {
		t.Fatalf("appended routes must not trigger rebuilds, got %d extra",
			router.signatureVersion-rebuildsAfterFirst)
	}
	if len(router.indexedRoutes) != 200 {
		t.Fatalf("all confirmed routes must be indexed, got %d", len(router.indexedRoutes))
	}

	// Removing a confirmed route is maintained incrementally as well.
	router.RemoveRoute(first)
	if router.signatureVersion != rebuildsAfterFirst {
		t.Fatal("incremental removal must not trigger a rebuild")
	}
	if len(router.indexedRoutes) != 199 {
		t.Fatalf("removed route must leave the index, got %d", len(router.indexedRoutes))
	}
}

func TestSignatureCoversEveryMatcherKind(t *testing.T) {
	base := NewRouter()

	host := base.NewRoute().Host("example.com")
	if _, ok := signature(host); !ok {
		t.Fatal("host matcher should produce a signature")
	}

	schemes := base.NewRoute().Path("/s").Schemes("https", "http")
	if _, ok := signature(schemes); !ok {
		t.Fatal("scheme matcher should produce a signature")
	}

	headerRegexp := base.NewRoute().Path("/hr").
		HeadersRegexp("X-Version", `v\d+`)
	if _, ok := signature(headerRegexp); !ok {
		t.Fatal("regexp header matcher should produce a signature")
	}

	custom := base.NewRoute().Path("/custom").
		MatcherFunc(func(*http.Request, *RouteMatch) bool { return true })
	if _, ok := signature(custom); !ok {
		t.Fatal("custom matcher func should produce a signature")
	}

	subrouter := base.NewRoute().PathPrefix("/sub/").Subrouter()
	subrouter.HandleFunc("/x", noopHandler)
	parent := base.routes[len(base.routes)-1]
	if _, ok := signature(parent); !ok {
		t.Fatal("subrouter matcher should produce a signature")
	}

	// Scheme values are normalized (https,http -> http,https), while the
	// matcher attachment order remains part of the signature.
	sameOrder := base.NewRoute().
		Path("/s").Schemes("http", "https")
	sameOrderSignature, _ := signature(sameOrder)
	schemesSignature, _ := signature(schemes)
	if schemesSignature != sameOrderSignature {
		t.Fatal("normalized scheme values should produce equal signatures")
	}

	reordered := base.NewRoute().Schemes("https", "http").Path("/s")
	reorderedSignature, _ := signature(reordered)
	if schemesSignature == reorderedSignature {
		t.Fatal("a different matcher ordering must remain distinguishable")
	}
}

func TestLegacyMutationTriggersIndexRebuild(t *testing.T) {
	router := NewRouter()
	if _, err := router.HandleFuncChecked("/a", noopHandler); err != nil {
		t.Fatal(err)
	}

	// A legacy registration mutates routes without touching the index. The
	// next checked operation absorbs it incrementally.
	router.HandleFunc("/b", noopHandler)
	duplicate, err := router.HandleFuncChecked("/b", noopHandler)
	if !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("legacy route must be discovered after rebuild, got %v", err)
	}
	_ = duplicate

	// Mutating a covered route out of band breaks the indexed prefix and
	// forces a real rebuild on the next operation.
	router.routes[0] = router.NewRoute().Path("/replaced").HandlerFunc(noopHandler)
	rebuildsBefore := router.signatureVersion
	fresh, err := router.HandleFuncChecked("/c", noopHandler)
	if err != nil {
		t.Fatalf("rebuilt index should accept a new distinct route, got %v", err)
	}
	_ = fresh
	if router.signatureVersion <= rebuildsBefore {
		t.Fatal("a broken indexed prefix should force a rebuild")
	}

	// And the replacement route is picked up by the rebuilt index.
	if _, err := router.HandleFuncChecked("/replaced", noopHandler); !errors.Is(err, ErrDuplicateRoute) {
		t.Fatalf("rebuilt index must track the replacement, got %v", err)
	}
}

func TestDescribeRouteVariants(t *testing.T) {
	hostOnly := (&Route{}).Host("example.com")
	if got := describeRoute(hostOnly); got == "" {
		t.Fatal("host route should be described")
	}

	neither := &Route{}
	if got := describeRoute(neither); got == "" {
		t.Fatal("a route without path or host should still be described")
	}
}
