// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"strings"
	"sync"
	"sync/atomic"
)

// SwitchState is the on/off state of a route.
type SwitchState int

const (
	// StateOnline (the zero value) means a route keeps serving requests.
	StateOnline SwitchState = iota
	// StateOffline means a route behaves as if it was never registered:
	// matching skips it and continues with the following routes.
	StateOffline
)

// switchKey identifies a route by HTTP method and path template, for example
// "GET /users/{id}". A route without an explicit method matcher uses the
// wildcard method "*".
type switchKey struct {
	method string
	path   string
}

// switchSnapshot is an immutable, point-in-time view of the whole switch set.
// Replacing the active snapshot is a single atomic operation, so every
// request observes either the previous full set or the new full set, never a
// partially applied mixture.
type switchSnapshot struct {
	// offline holds the keys that are currently taken offline.
	offline map[switchKey]struct{}
	// raw keeps the original, parseable lines (including lines the current
	// program does not understand) keyed by their canonical switchKey. It is
	// used to round-trip an archive without dropping unknown entries.
	raw map[switchKey]string
	// bad preserves lines that could not be parsed, verbatim and in order,
	// so a later save never silently drops them.
	bad []string
}

func newSwitchSnapshot() *switchSnapshot {
	return &switchSnapshot{
		offline: make(map[switchKey]struct{}),
		raw:     make(map[switchKey]string),
		bad:     []string{},
	}
}

func (s *switchSnapshot) isOffline(key switchKey) bool {
	if s == nil {
		return false
	}
	_, ok := s.offline[key]
	return ok
}

// RouteSwitch is the in-memory on/off switch for routes. It is safe for
// concurrent use: readers (request matching) never block writers (reload).
type RouteSwitch struct {
	// current holds *switchSnapshot and is swapped atomically.
	current atomic.Pointer[switchSnapshot]
	// mu serializes writers so concurrent reloads do not interleave.
	mu sync.Mutex
}

// NewRouteSwitch creates an empty switch where every route is online.
func NewRouteSwitch() *RouteSwitch {
	sw := &RouteSwitch{}
	sw.current.Store(newSwitchSnapshot())
	return sw
}

// snapshot returns the currently active immutable snapshot.
func (sw *RouteSwitch) snapshot() *switchSnapshot {
	snap := sw.current.Load()
	if snap == nil {
		return newSwitchSnapshot()
	}
	return snap
}

// IsOffline reports whether the route identified by method and path template
// is currently offline. An empty method matches the wildcard ("*") key.
func (sw *RouteSwitch) IsOffline(method, path string) bool {
	return sw.snapshot().isOffline(canonicalSwitchKey(method, path))
}

// SetOnline marks a single route as online (serving requests).
func (sw *RouteSwitch) SetOnline(method, path string) {
	sw.setState(method, path, StateOnline)
}

// SetOffline marks a single route as offline (treated as unregistered).
func (sw *RouteSwitch) SetOffline(method, path string) {
	sw.setState(method, path, StateOffline)
}

func (sw *RouteSwitch) setState(method, path string, state SwitchState) {
	sw.mu.Lock()
	defer sw.mu.Unlock()

	sw.applyState(canonicalSwitchKey(method, path), state)
}

// applyState mutates and installs a new snapshot. Callers must not hold sw.mu.
func (sw *RouteSwitch) applyState(key switchKey, state SwitchState) {
	next := sw.cloneSnapshot()
	if state == StateOffline {
		next.offline[key] = struct{}{}
	} else {
		delete(next.offline, key)
	}
	next.raw[key] = encodeSwitchLine(key, state)
	sw.current.Store(next)
}

// Replace atomically installs the given snapshot as the active set. The swap
// itself is a single atomic store, so the next request after Replace observes
// the entire new set at once.
func (sw *RouteSwitch) Replace(snap *switchSnapshot) {
	if snap == nil {
		snap = newSwitchSnapshot()
	}
	sw.current.Store(snap)
}

// mutateSnapshot runs fn against a deep copy of the active snapshot and
// returns the copy without installing it. This lets a manager durably persist
// the candidate before deciding whether to swap it in. The lock only
// serializes writers; readers keep using the old pointer untouched.
func (sw *RouteSwitch) mutateSnapshot(fn func(next *switchSnapshot)) *switchSnapshot {
	sw.mu.Lock()
	defer sw.mu.Unlock()

	next := sw.cloneSnapshot()
	fn(next)
	return next
}

// cloneSnapshot returns a deep, mutable copy of the active snapshot. Callers
// must hold sw.mu.
func (sw *RouteSwitch) cloneSnapshot() *switchSnapshot {
	prev := sw.snapshot()
	next := &switchSnapshot{
		offline: make(map[switchKey]struct{}, len(prev.offline)),
		raw:     make(map[switchKey]string, len(prev.raw)),
		bad:     make([]string, len(prev.bad)),
	}
	for key := range prev.offline {
		next.offline[key] = struct{}{}
	}
	for key, line := range prev.raw {
		next.raw[key] = line
	}
	copy(next.bad, prev.bad)
	return next
}

// routeSwitchKey derives the switch index key for a registered route from its
// method matcher and path template. Routes without a method use the wildcard
// method "*"; routes without a path use an empty path.
func routeSwitchKey(route *Route) switchKey {
	method := "*"
	for _, m := range route.matchers {
		if methods, ok := m.(methodMatcher); ok && len(methods) > 0 {
			method = methods[0]
			break
		}
	}

	path := ""
	if route.regexp.path != nil {
		path = route.regexp.path.template
	}

	return canonicalSwitchKey(method, path)
}

// canonicalSwitchKey normalizes a method/path pair into an index key.
func canonicalSwitchKey(method, path string) switchKey {
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = "*"
	}
	return switchKey{method: method, path: path}
}
