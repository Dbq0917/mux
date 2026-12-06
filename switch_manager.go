// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"sync"
)

// SwitchManager drives a RouteSwitch from an external, shared archive.
//
// It decouples route on/off state from the deployed binary: editing the
// archive and calling Reload takes routes online or offline without a
// restart, and every worker pointed at the same file converges on the same
// set.
type SwitchManager struct {
	sw     *RouteSwitch
	store  SwitchStore
	mu     sync.Mutex
	loaded bool
}

// NewSwitchManager binds a switch to its backing store.
func NewSwitchManager(sw *RouteSwitch, store SwitchStore) *SwitchManager {
	if sw == nil {
		sw = NewRouteSwitch()
	}
	return &SwitchManager{sw: sw, store: store}
}

// Switch returns the underlying in-memory switch used during matching.
func (m *SwitchManager) Switch() *RouteSwitch {
	return m.sw
}

// Reload re-reads the archive and atomically installs it.
//
// Failure handling intentionally keeps serving the last known-good set:
//   - Missing archive: everything is treated as online (a fresh deploy with
//     no switch file yet).
//   - Truncated/unreadable/corrupt archive: the previous snapshot stays in
//     place. On the very first load, when there is no previous snapshot, the
//     manager fails open and lets everything through.
//
// A successful parse always replaces the whole set in one step, so callers
// never observe a mix of the old and new configuration.
func (m *SwitchManager) Reload() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	snap, err := m.store.Load()
	if err != nil {
		if err == ErrNoSwitchFile {
			// Nothing archived yet: default to all online and remember that
			// we have loaded so later corruption has a baseline to keep.
			m.sw.Replace(newSwitchSnapshot())
			m.loaded = true
			return nil
		}
		// Corrupt/unreadable archive. Keep the previous snapshot if we have
		// one; otherwise fail open with an all-online snapshot.
		if !m.loaded {
			m.sw.Replace(newSwitchSnapshot())
			m.loaded = true
		}
		return err
	}

	m.sw.Replace(snap)
	m.loaded = true
	return nil
}

// SetOffline takes a route offline and persists the whole new archive
// atomically. The in-memory index swaps in a single step before the next
// request is matched.
func (m *SwitchManager) SetOffline(method, path string) error {
	return m.persist(method, path, StateOffline)
}

// SetOnline brings a route back online and persists the archive atomically.
func (m *SwitchManager) SetOnline(method, path string) error {
	return m.persist(method, path, StateOnline)
}

func (m *SwitchManager) persist(method, path string, state SwitchState) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := canonicalSwitchKey(method, path)
	next := m.sw.mutateSnapshot(func(n *switchSnapshot) {
		if state == StateOffline {
			n.offline[key] = struct{}{}
		} else {
			delete(n.offline, key)
		}
		n.raw[key] = encodeSwitchLine(key, state)
	})

	// Persist the complete new snapshot first. Only when the durable, atomic
	// write succeeds do we swap the in-memory index, so a crash while writing
	// leaves both the file and the running set on the previous version.
	if err := m.store.Save(next); err != nil {
		return err
	}
	m.sw.Replace(next)
	m.loaded = true
	return nil
}

// AttachSwitch wires a switch into the router so offline routes are skipped
// during matching as if they were never registered.
func (r *Router) AttachSwitch(sw *RouteSwitch) {
	r.switchMu.Lock()
	defer r.switchMu.Unlock()
	r.routeSwitch = sw
}

// Switch returns the router's attached switch, or nil if none is attached.
func (r *Router) Switch() *RouteSwitch {
	r.switchMu.RLock()
	defer r.switchMu.RUnlock()
	return r.routeSwitch
}

// routeIsOffline reports whether the given route is currently switched off.
func (r *Router) routeIsOffline(route *Route) bool {
	r.switchMu.RLock()
	sw := r.routeSwitch
	r.switchMu.RUnlock()
	if sw == nil {
		return false
	}
	return sw.snapshot().isOffline(routeSwitchKey(route))
}
