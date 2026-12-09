// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// ErrDuplicateRoute is returned when a route is registered whose set of
// matchers is identical to a route already registered on the same router.
// Two routes only conflict when every matcher (path, host, method, headers,
// queries, schemes and any custom matchers) is the same; routes that share a
// path but differ on a method, query or header remain independent and never
// conflict.
var ErrDuplicateRoute = errors.New("mux: duplicate route")

// routeSignature describes the complete set of matchers attached to a route.
// Two routes with equal signatures are functionally indistinguishable to the
// matcher: any request matched by one would also be matched by the other, so
// the first one always swallows the traffic and the second one can never be
// reached.
//
// The signature is a deterministic rendering of every matcher. Regexp-backed
// matchers use the expanded regular expression rather than the template, so
// templates that differ syntactically but compile to the same matcher still
// compare equal.
type routeSignature string

// signature builds the routeSignature of the given route. It returns ok=false
// for routes that never participate in matching (build-only routes and routes
// carrying a construction error).
func signature(route *Route) (routeSignature, bool) {
	if route == nil || route.buildOnly || route.err != nil {
		return "", false
	}

	segments := make([]string, 0, len(route.matchers))
	for _, m := range route.matchers {
		switch matcher := m.(type) {
		case *routeRegexp:
			segments = append(segments, fmt.Sprintf(
				"regexp:%d:%s",
				matcher.regexpType,
				matcher.regexp.String(),
			))
		case methodMatcher:
			values := append([]string(nil), matcher...)
			sort.Strings(values)
			segments = append(segments, "method:"+strings.Join(values, ","))
		case schemeMatcher:
			values := append([]string(nil), matcher...)
			sort.Strings(values)
			segments = append(segments, "scheme:"+strings.Join(values, ","))
		case headerMatcher:
			segments = append(segments, "header:"+sortedStringPairs(matcher))
		case headerRegexMatcher:
			patterns := make(map[string]string, len(matcher))
			for key, value := range matcher {
				patterns[key] = value.String()
			}
			segments = append(segments, "header-regexp:"+sortedStringPairs(patterns))
		case MatcherFunc:
			// A closure exposes no comparable identity; fall back to its
			// type so two custom matchers on the same router are treated as
			// overlapping rather than silently shadowed.
			segments = append(segments, "matcher-func")
		case *Router:
			// Subrouters are distinct matcher instances; use the pointer as
			// identity. The same subrouter instance attached twice is a real
			// conflict, two different subrouters are not.
			segments = append(segments, fmt.Sprintf("subrouter:%p", matcher))
		default:
			segments = append(segments, fmt.Sprintf("other:%T:%p", m, m))
		}
	}

	if len(segments) == 0 {
		return "", false
	}

	// NUL cannot appear inside any of the rendered matcher values, so joining
	// with it keeps adjacent segments unambiguous.
	return routeSignature(strings.Join(segments, "\x00")), true
}

// sortedStringPairs renders a string map as "key=value" pairs sorted by key.
func sortedStringPairs(values map[string]string) string {
	if len(values) == 0 {
		return ""
	}
	pairs := make([]string, 0, len(values))
	for key, value := range values {
		pairs = append(pairs, key+"="+value)
	}
	sort.Strings(pairs)
	return strings.Join(pairs, ",")
}

// findConflictingRoute returns the already-registered route whose matchers
// are identical to the given route, or nil when no such route exists. The
// excluded route (typically the route being checked itself) is never reported.
func (r *Router) findConflictingRoute(candidate *Route, excluded *Route) *Route {
	candidateSignature, ok := signature(candidate)
	if !ok {
		return nil
	}
	r.ensureSignatureIndex(candidate)
	for _, existing := range r.signatureIndex[candidateSignature] {
		if existing != excluded {
			return existing
		}
	}
	return nil
}

// ensureSignatureIndex brings the signature index up to date. The index
// covers every confirmed route; pendingCandidate, when non-nil, is a route
// appended by NewRoute that is still being checked and must stay invisible.
//
// The common path appends confirmed routes in order, so the index is extended
// incrementally in O(1) per new route. A full rebuild happens only when a
// covered route changed out of band (for example RemoveRoute on a legacy
// route).
func (r *Router) ensureSignatureIndex(pendingCandidate *Route) {
	if r.signatureIndex == nil {
		r.signatureIndex = make(map[routeSignature][]*Route)
	}

	// Locate the candidate first; everything before it is already confirmed.
	candidatePos := len(r.routes)
	if pendingCandidate != nil {
		for pos, route := range r.routes {
			if route == pendingCandidate {
				candidatePos = pos
				break
			}
		}
	}

	// Validate the already-indexed prefix pointer-for-pointer. Any mismatch
	// means a covered route changed out of band and requires a full rebuild.
	prefixLen := 0
	for prefixLen < len(r.indexedRoutes) && prefixLen < candidatePos {
		if r.indexedRoutes[prefixLen] != r.routes[prefixLen] {
			// Out-of-band mutation inside the covered prefix: rebuild.
			r.rebuildSignatureIndex(pendingCandidate)
			return
		}
		prefixLen++
	}

	// Incremental fast path: extend the index over trailing confirmed
	// routes, skipping the candidate still being checked.
	for routePos := prefixLen; routePos < len(r.routes); routePos++ {
		route := r.routes[routePos]
		if route == pendingCandidate {
			continue
		}
		currentSignature, ok := signature(route)
		if !ok {
			continue
		}
		r.signatureIndex[currentSignature] =
			append(r.signatureIndex[currentSignature], route)
		r.indexedRoutes = append(r.indexedRoutes, route)
	}
}

// rebuildSignatureIndex reconstructs both lookup structures from scratch,
// skipping pendingCandidate which is not a confirmed registration yet.
func (r *Router) rebuildSignatureIndex(pendingCandidate *Route) {
	index := make(map[routeSignature][]*Route, len(r.routes))
	indexed := make([]*Route, 0, len(r.routes))
	for _, route := range r.routes {
		if route == pendingCandidate {
			continue
		}
		currentSignature, ok := signature(route)
		if !ok {
			continue
		}
		index[currentSignature] = append(index[currentSignature], route)
		indexed = append(indexed, route)
	}
	r.signatureIndex = index
	r.indexedRoutes = indexed
	r.signatureVersion++
}

// addSignature indexes one route. Callers must have verified that inserting
// the route does not create a conflict.
func (r *Router) addSignature(route *Route) {
	currentSignature, ok := signature(route)
	if !ok {
		return
	}
	if r.signatureIndex == nil {
		r.signatureIndex = make(map[routeSignature][]*Route)
	}
	r.signatureIndex[currentSignature] = append(r.signatureIndex[currentSignature], route)
	r.indexedRoutes = append(r.indexedRoutes, route)
}

// removeSignature drops one route from the index.
func (r *Router) removeSignature(route *Route) {
	currentSignature, ok := signature(route)
	if !ok || r.signatureIndex == nil {
		return
	}
	entries := r.signatureIndex[currentSignature]
	for i, existing := range entries {
		if existing != route {
			continue
		}
		r.signatureIndex[currentSignature] = append(entries[:i], entries[i+1:]...)
		if len(r.signatureIndex[currentSignature]) == 0 {
			delete(r.signatureIndex, currentSignature)
		}
		r.indexedRoutes = removeRoutePointer(r.indexedRoutes, route)
		return
	}
}

// removeRoutePointer drops the first occurrence of route from the slice.
func removeRoutePointer(routes []*Route, target *Route) []*Route {
	for i, route := range routes {
		if route == target {
			return append(routes[:i], routes[i+1:]...)
		}
	}
	return routes
}

// CheckRoute reports whether the given route conflicts with another route
// already registered on the same router. The returned error wraps
// ErrDuplicateRoute when a conflict is found, and is nil otherwise.
//
// Use it after a route has been fully configured (path, method, headers and
// any other matchers), because the comparison uses the complete matcher set:
//
//	route := router.NewRoute().Path("/users").Methods("GET").Handler(handler)
//	if err := router.CheckRoute(route); err != nil {
//	    // an identical route was already registered.
//	}
func (r *Router) CheckRoute(route *Route) error {
	if conflicting := r.findConflictingRoute(route, route); conflicting != nil {
		return fmt.Errorf("%w: %s", ErrDuplicateRoute, describeRoute(conflicting))
	}
	return nil
}

// CheckConflicts walks every registered route and reports the first duplicate
// found, wrapping ErrDuplicateRoute. It returns nil when every registered
// route is unique.
func (r *Router) CheckConflicts() error {
	r.ensureSignatureIndex(nil)
	seen := make(map[routeSignature]*Route, len(r.routes))
	for _, route := range r.routes {
		currentSignature, ok := signature(route)
		if !ok {
			continue
		}
		if existing, exists := seen[currentSignature]; exists {
			return fmt.Errorf("%w: %s conflicts with %s",
				ErrDuplicateRoute, describeRoute(route), describeRoute(existing))
		}
		seen[currentSignature] = route
	}
	return nil
}

// RemoveRoute unregisters the given route. It returns true when the route was
// registered and has been removed, and false when the router did not contain
// it. Named routes and the matching order of the remaining routes are kept
// consistent.
func (r *Router) RemoveRoute(route *Route) bool {
	for i, existing := range r.routes {
		if existing != route {
			continue
		}
		r.routes = append(r.routes[:i], r.routes[i+1:]...)
		r.removeSignature(route)
		if name := route.name; name != "" {
			if current, ok := r.namedRoutes[name]; ok && current == route {
				delete(r.namedRoutes, name)
			}
		}
		return true
	}
	return false
}

// ReplaceRoute unregisters every route whose matchers are identical to the
// given route and inserts the new route in the position of the first removed
// route, so the replacement takes over immediately and the replaced route is
// neither matched nor counted any more.
//
// It returns an error wrapping ErrDuplicateRoute when no existing route
// matches; callers that want to replace-or-create can detect the sentinel
// with errors.Is and fall back to registering the route directly.
func (r *Router) ReplaceRoute(route *Route) error {
	targetSignature, ok := signature(route)
	if !ok {
		return errors.New("mux: route has no matchers and cannot replace another route")
	}
	r.ensureSignatureIndex(nil)

	index := -1
	conflicting := make(map[*Route]struct{})
	for i, existing := range r.routes {
		existingSignature, ok := signature(existing)
		if ok && existingSignature == targetSignature {
			conflicting[existing] = struct{}{}
			if index == -1 {
				index = i
			}
		}
	}
	if len(conflicting) == 0 {
		return fmt.Errorf("%w: %s", ErrDuplicateRoute, describeRoute(route))
	}

	kept := make([]*Route, 0, len(r.routes)-len(conflicting)+1)
	for _, existing := range r.routes {
		if _, drop := conflicting[existing]; drop {
			if name := existing.name; name != "" {
				if current, ok := r.namedRoutes[name]; ok && current == existing {
					delete(r.namedRoutes, name)
				}
			}
			continue
		}
		kept = append(kept, existing)
	}

	if index > len(kept) {
		index = len(kept)
	}
	r.routes = append(kept[:index], append([]*Route{route}, kept[index:]...)...)
	for existing := range conflicting {
		r.removeSignature(existing)
	}
	r.addSignature(route)
	if name := route.name; name != "" {
		r.namedRoutes[name] = route
	}
	return nil
}

// HandleChecked registers a new route with a matcher for the URL path and
// returns an error wrapping ErrDuplicateRoute when an identical route is
// already registered. The returned route is always created; on conflict it is
// left unregistered and carries the same error, retrievable via
// Route.GetError(), mirroring the error handling of the rest of the API.
func (r *Router) HandleChecked(path string, handler http.Handler) (*Route, error) {
	route := r.NewRoute().Path(path).Handler(handler)
	return r.RegisterChecked(route)
}

// RegisterChecked registers a fully configured route and returns an error
// wrapping ErrDuplicateRoute when an identical route already exists. The
// route must have been created through Router.NewRoute so it is already part
// of the router's route slice; on conflict it is unregistered again and
// carries the conflict error in Route.GetError().
//
// It is the checked counterpart of the fluent builders for routes that need
// matchers beyond a path, such as header-based canary routes:
//
//	route := router.NewRoute().Path("/checkout").
//	    Headers("X-Customer-Tier", "canary").Handler(handler)
//	if _, err := router.RegisterChecked(route); err != nil {
//	    // an identical route was already registered
//	}
func (r *Router) RegisterChecked(route *Route) (*Route, error) {
	if err := r.CheckRoute(route); err != nil {
		route.err = err
		r.RemoveRoute(route)
		return route, err
	}
	r.addSignature(route)
	return route, nil
}

// HandleFuncChecked is the HandlerFunc variant of HandleChecked.
func (r *Router) HandleFuncChecked(path string, f func(http.ResponseWriter, *http.Request)) (*Route, error) {
	return r.HandleChecked(path, http.HandlerFunc(f))
}

// RouteCount returns the number of routes that can actually match requests.
// Routes removed via RemoveRoute or ReplaceRoute are not counted.
func (r *Router) RouteCount() int {
	return len(r.routes)
}

// describeRoute renders a short, human-readable description of a route for
// inclusion in conflict errors.
func describeRoute(route *Route) string {
	if path := route.regexp.path; path != nil {
		return "route with path " + strconv.Quote(path.template)
	}
	if host := route.regexp.host; host != nil {
		return "route with host " + strconv.Quote(host.template)
	}
	return "route without a path matcher"
}
