// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newSwitchRouter() *Router {
	r := NewRouter()
	r.HandleFunc("/users", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("users"))
	}).Methods(http.MethodGet)
	r.HandleFunc("/users", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("create-users"))
	}).Methods(http.MethodPost)
	// Same path, different method, plus a fallback sharing the GET path to
	// prove offline routes let later routes keep matching.
	r.HandleFunc("/users", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("fallback"))
	})
	return r
}

func serveStatus(r *Router, method, target string) int {
	req := httptest.NewRequest(method, target, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code
}

// Offline route behaves as unregistered and later same-path routes still match.
func TestSwitchOfflineSkipsAndContinues(t *testing.T) {
	r := newSwitchRouter()
	sw := NewRouteSwitch()
	r.AttachSwitch(sw)

	if got := serveStatus(r, http.MethodGet, "/users"); got != http.StatusOK {
		t.Fatalf("before offline: expected 200, got %d", got)
	}

	sw.SetOffline("GET", "/users")

	// GET route is offline, so the no-method fallback route on the same path
	// serves the request instead of returning 404/405.
	if got := serveStatus(r, http.MethodGet, "/users"); got != http.StatusTeapot {
		t.Fatalf("after offline: expected fallback 418, got %d", got)
	}

	// POST on the same path is a different index key and stays online.
	if got := serveStatus(r, http.MethodPost, "/users"); got != http.StatusOK {
		t.Fatalf("POST should stay online: expected 200, got %d", got)
	}

	sw.SetOnline("GET", "/users")
	if got := serveStatus(r, http.MethodGet, "/users"); got != http.StatusOK {
		t.Fatalf("after online: expected 200, got %d", got)
	}
}

// When every matching route is offline, the request is genuinely not found.
func TestSwitchAllOfflineNotFound(t *testing.T) {
	r := NewRouter()
	r.HandleFunc("/only", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)
	sw := NewRouteSwitch()
	r.AttachSwitch(sw)

	sw.SetOffline("GET", "/only")
	if got := serveStatus(r, http.MethodGet, "/only"); got != http.StatusNotFound {
		t.Fatalf("expected 404 when sole route offline, got %d", got)
	}
}

// Replacing the whole snapshot is a single atomic step: the next request sees
// the entire new set, never a mixture.
func TestSwitchAtomicReplace(t *testing.T) {
	r := NewRouter()
	r.HandleFunc("/a", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)
	r.HandleFunc("/b", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)
	sw := NewRouteSwitch()
	r.AttachSwitch(sw)

	sw.SetOffline("GET", "/a")
	if got := serveStatus(r, http.MethodGet, "/a"); got != http.StatusNotFound {
		t.Fatalf("expected /a offline, got %d", got)
	}
	if got := serveStatus(r, http.MethodGet, "/b"); got != http.StatusOK {
		t.Fatalf("expected /b online, got %d", got)
	}

	// Build a brand-new snapshot where /a is online and /b is offline.
	next := newSwitchSnapshot()
	bKey := canonicalSwitchKey("GET", "/b")
	next.offline[bKey] = struct{}{}
	next.raw[bKey] = encodeSwitchLine(bKey, StateOffline)
	sw.Replace(next)

	if got := serveStatus(r, http.MethodGet, "/a"); got != http.StatusOK {
		t.Fatalf("after replace /a should be online, got %d", got)
	}
	if got := serveStatus(r, http.MethodGet, "/b"); got != http.StatusNotFound {
		t.Fatalf("after replace /b should be offline, got %d", got)
	}
}

// Concurrent readers and writers must not race (run with -race).
func TestSwitchConcurrentSafe(t *testing.T) {
	r := NewRouter()
	r.HandleFunc("/race", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)
	sw := NewRouteSwitch()
	r.AttachSwitch(sw)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				serveStatus(r, http.MethodGet, "/race")
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if j%2 == 0 {
					sw.SetOffline("GET", "/race")
				} else {
					sw.SetOnline("GET", "/race")
				}
			}
		}()
	}
	wg.Wait()
}

// Two managers reading the same file converge on the same switch set, and a
// reload after editing the file takes effect without redeploy.
func TestSwitchFileSharedAcrossWorkers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "switch.db")

	worker1 := NewSwitchManager(NewRouteSwitch(), NewFileSwitchStore(path))
	worker2 := NewSwitchManager(NewRouteSwitch(), NewFileSwitchStore(path))

	if err := worker1.Reload(); err != nil {
		t.Fatalf("initial reload on missing file: %v", err)
	}
	if err := worker2.Reload(); err != nil {
		t.Fatalf("worker2 initial reload: %v", err)
	}

	if err := worker1.SetOffline("POST", "/users"); err != nil {
		t.Fatalf("set offline: %v", err)
	}

	// Worker 2 picks up the shared file on reload.
	if err := worker2.Reload(); err != nil {
		t.Fatalf("worker2 reload after edit: %v", err)
	}
	if !worker2.Switch().IsOffline("POST", "/users") {
		t.Fatal("worker 2 should observe POST /users offline from shared file")
	}
	if worker1.Switch().IsOffline("GET", "/users") {
		t.Fatal("unrelated route must remain online")
	}
}

// A crash that leaves a half-written temp file (never renamed) means the
// previous good archive still loads.
func TestSwitchCrashKeepsPreviousArchive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "switch.db")
	store := NewFileSwitchStore(path)
	mgr := NewSwitchManager(NewRouteSwitch(), store)

	if err := mgr.SetOffline("GET", "/v1"); err != nil {
		t.Fatalf("seed archive: %v", err)
	}

	// Simulate a crashed writer: temp file left behind, target untouched.
	tmp, err := os.CreateTemp(dir, ".switch-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tmp.WriteString("v1 GET /v2 off\npartial line with no newline")
	_ = tmp.Close()

	snap, err := store.Load()
	if err != nil {
		t.Fatalf("previous archive must still load: %v", err)
	}
	if !snap.isOffline(canonicalSwitchKey("GET", "/v1")) {
		t.Fatal("previous offline entry must survive the crashed temp write")
	}
}

// Corrupt/truncated real archive: Reload keeps the last known-good snapshot;
// on first load with no baseline it fails open (all online).
func TestSwitchCorruptArchiveFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "switch.db")
	store := NewFileSwitchStore(path)

	// First-ever load against a file that exists but cannot be scanned fully.
	if err := os.WriteFile(path, []byte("v1 GET /x off\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewSwitchManager(NewRouteSwitch(), store)
	if err := mgr.Reload(); err != nil {
		t.Fatalf("valid seed should load: %v", err)
	}
	if !mgr.Switch().IsOffline("GET", "/x") {
		t.Fatal("seed entry should be offline")
	}

	// Now truncate/corrupt the archive into a single line longer than the
	// scanner can buffer, producing a real read/scan error. Reload must error
	// but keep the previous snapshot in place.
	hugeLine := strings.Repeat("x", 2*1024*1024)
	if err := os.WriteFile(path, []byte(hugeLine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err == nil {
		t.Fatal("corrupt archive should surface a load error")
	}
	if !mgr.Switch().IsOffline("GET", "/x") {
		t.Fatal("previous good snapshot must remain active after corrupt reload")
	}

	// Fresh manager with no baseline facing corruption fails open.
	fresh := NewSwitchManager(NewRouteSwitch(), store)
	_ = fresh.Reload() // error expected, ignored on purpose
	if fresh.Switch().IsOffline("GET", "/x") {
		t.Fatal("first load with corrupt file should fail open (all online)")
	}
}

// Old archives without versions, without methods, and without explicit state
// still load. Missing state defaults to online; unparseable lines are kept.
func TestSwitchBackwardCompatible(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "switch.db")
	content := strings.Join([]string{
		"# legacy notes",
		"GET /old off",          // no version token
		"/wild off",             // no method -> wildcard
		"POST /default",         // no state -> online
		"v2 FUTURE /thing off",  // newer version, still parseable fields
		"!!!garbage-line!!!",    // unparseable, must be retained
		"@@@another-bad-one@@@", // a second unparseable line
		"",
	}, "\n")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewFileSwitchStore(path)
	snap, err := store.Load()
	if err != nil {
		t.Fatalf("legacy archive should load: %v", err)
	}

	if !snap.isOffline(canonicalSwitchKey("GET", "/old")) {
		t.Error("legacy GET /old should be offline")
	}
	if !snap.isOffline(canonicalSwitchKey("*", "/wild")) {
		t.Error("method-less entry should map to wildcard and be offline")
	}
	if snap.isOffline(canonicalSwitchKey("POST", "/default")) {
		t.Error("entry without state must default to online")
	}

	// All unparseable lines must be retained verbatim, in order.
	joinedBad := strings.Join(snap.bad, "|")
	if !strings.Contains(joinedBad, "!!!garbage-line!!!") ||
		!strings.Contains(joinedBad, "@@@another-bad-one@@@") {
		t.Errorf("unparseable lines must be preserved, got %v", snap.bad)
	}

	// Round-trip through save keeps every bad line.
	if err := store.Save(snap); err != nil {
		t.Fatalf("resave: %v", err)
	}
	bytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	saved := string(bytes)
	if !strings.Contains(saved, "!!!garbage-line!!!") ||
		!strings.Contains(saved, "@@@another-bad-one@@@") {
		t.Error("saved archive must retain the previously unparseable lines")
	}
}

// Persisted state reloads identically after a process restart.
func TestSwitchPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "switch.db")
	store := NewFileSwitchStore(path)
	mgr := NewSwitchManager(NewRouteSwitch(), store)

	if err := mgr.SetOffline("DELETE", "/item/{id}"); err != nil {
		t.Fatal(err)
	}

	reborn := NewSwitchManager(NewRouteSwitch(), NewFileSwitchStore(path))
	if err := reborn.Reload(); err != nil {
		t.Fatalf("reload after restart: %v", err)
	}
	if !reborn.Switch().IsOffline("DELETE", "/item/{id}") {
		t.Fatal("offline state must survive restart")
	}
	if reborn.Switch().IsOffline("GET", "/item/{id}") {
		t.Fatal("different method on same path must stay online")
	}
}

// Wildcard method key applies to a route registered without Methods().
func TestSwitchWildcardMethodRoute(t *testing.T) {
	r := NewRouter()
	r.HandleFunc("/any", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	sw := NewRouteSwitch()
	r.AttachSwitch(sw)

	sw.SetOffline("", "/any")
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut} {
		if got := serveStatus(r, method, "/any"); got != http.StatusNotFound {
			t.Fatalf("wildcard offline should block %s, got %d", method, got)
		}
	}
}

// End-to-end: one broken line in the archive must not take unrelated routes
// down, and editing the shared file + Reload flips state without a restart.
func TestSwitchEndToEndOverHTTP(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "switch.db")

	r := NewRouter()
	r.HandleFunc("/healthy", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}).Methods(http.MethodGet)
	r.HandleFunc("/toggle", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("on"))
	}).Methods(http.MethodGet)

	mgr := NewSwitchManager(NewRouteSwitch(), NewFileSwitchStore(path))
	if err := mgr.Reload(); err != nil {
		t.Fatalf("initial reload: %v", err)
	}
	r.AttachSwitch(mgr.Switch())

	server := httptest.NewServer(r)
	defer server.Close()

	get := func() (int, string) {
		resp, err := http.Get(server.URL + "/toggle")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	if code, _ := get(); code != http.StatusOK {
		t.Fatalf("expected online 200, got %d", code)
	}

	// Write an archive containing one valid offline entry plus a broken line.
	archive := "v1 GET /toggle off\nthis line is broken\n"
	if err := os.WriteFile(path, []byte(archive), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Reload(); err != nil {
		t.Fatalf("reload with mixed archive: %v", err)
	}

	if code, _ := get(); code != http.StatusNotFound {
		t.Fatalf("expected offline 404, got %d", code)
	}

	// The unrelated healthy route keeps serving despite the broken line.
	resp, err := http.Get(server.URL + "/healthy")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unrelated route must stay 200, got %d", resp.StatusCode)
	}

	// Bring it back online through the manager (atomic persist).
	if err := mgr.SetOnline("GET", "/toggle"); err != nil {
		t.Fatalf("set online: %v", err)
	}
	if code, body := get(); code != http.StatusOK || body != "on" {
		t.Fatalf("expected back online 200/on, got %d/%q", code, body)
	}
}
