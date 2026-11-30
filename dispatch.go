// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"strings"
)

// routeDispatch is a pre-filter index over a router's routes. It buckets
// routes by the first path segment of their static path prefix so that
// Match can skip routes whose path matcher cannot possibly match the
// request path, instead of testing every registered route in order.
//
// Routes that cannot be bucketed safely are kept in the fallback list and
// are always tested. Candidate lists preserve registration order, so the
// first-registered-first-match semantics are unchanged.
type routeDispatch struct {
	// count is len(routes) at build time. Routes are only ever appended,
	// so a mismatch means the table is stale and must be rebuilt.
	count int
	// fallback lists the indices of routes that must always be tested,
	// in registration order.
	fallback []int
	// candidates maps a first path segment to the ordered list of route
	// indices (fallback merged with the segment's bucket) that may match
	// a request path starting with that segment.
	candidates map[string][]int
}

// get returns the indices of routes that may match the given request path,
// in registration order.
func (d *routeDispatch) get(path string) []int {
	seg := firstPathSegment(path)
	if c, ok := d.candidates[seg]; ok {
		return c
	}
	return d.fallback
}

// buildRouteDispatch builds the dispatch table for the given routes.
func buildRouteDispatch(routes []*Route) *routeDispatch {
	d := &routeDispatch{count: len(routes)}
	var buckets map[string][]int
	for i, route := range routes {
		seg, ok := dispatchKey(route)
		if !ok {
			d.fallback = append(d.fallback, i)
			continue
		}
		if buckets == nil {
			buckets = make(map[string][]int)
		}
		buckets[seg] = append(buckets[seg], i)
	}
	if buckets != nil {
		d.candidates = make(map[string][]int, len(buckets))
		for seg, bucket := range buckets {
			if len(d.fallback) == 0 {
				d.candidates[seg] = bucket
			} else {
				d.candidates[seg] = mergeIndices(d.fallback, bucket)
			}
		}
	}
	return d
}

// dispatchKey returns the first path segment a route can be bucketed under,
// or false if the route must always be tested.
//
// A route is bucketable only if its path matcher is its first matcher and
// the path template has a static prefix that determines the first segment
// of any matching request path. Skipping any other route could be observed
// through RouteMatch side effects (custom matchers, subrouters, or the
// ErrNotFound/ErrMethodMismatch bookkeeping in Route.Match).
func dispatchKey(route *Route) (string, bool) {
	pr := route.regexp.path
	if pr == nil || pr.options.useEncodedPath {
		return "", false
	}
	if len(route.matchers) == 0 || route.matchers[0] != pr {
		return "", false
	}
	// Static prefix: literal template text before the first variable.
	tpl := pr.template
	end := len(tpl)
	if i := strings.IndexByte(tpl, '{'); i >= 0 {
		end = i
	}
	prefix := tpl[:end]
	seg := firstPathSegment(prefix)
	if seg == "" {
		return "", false
	}
	if !strings.HasSuffix(prefix, "/") {
		// The static prefix ends mid-segment. It still determines the
		// first segment of a match if the whole template is static and
		// the path must match it exactly (modulo a strict-slash
		// trailing slash, which does not change the first segment).
		if end != len(tpl) || pr.regexpType != regexpTypePath {
			return "", false
		}
	}
	return seg, true
}

// firstPathSegment returns the first segment of a slash-delimited path:
// the text between the leading slash and the next one.
func firstPathSegment(p string) string {
	if len(p) == 0 || p[0] != '/' {
		return ""
	}
	if i := strings.IndexByte(p[1:], '/'); i >= 0 {
		return p[1 : 1+i]
	}
	return p[1:]
}

// mergeIndices merges two sorted index lists, preserving order.
func mergeIndices(a, b []int) []int {
	merged := make([]int, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i] < b[j] {
			merged = append(merged, a[i])
			i++
		} else {
			merged = append(merged, b[j])
			j++
		}
	}
	merged = append(merged, a[i:]...)
	merged = append(merged, b[j:]...)
	return merged
}
