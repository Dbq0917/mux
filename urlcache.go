// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"strconv"
	"sync"
)

// defaultURLCacheSize bounds the number of cached build results per route so
// the cache can't grow without limit when a wide range of variable values is
// used.
const defaultURLCacheSize = 128

// urlBuildKind identifies which of the Route URL builders a cached result was
// produced by.
type urlBuildKind byte

const (
	urlBuildFull urlBuildKind = iota
	urlBuildHost
	urlBuildPath
)

// urlCacheEntry stores a successfully built URL. Errors are never cached.
type urlCacheEntry struct {
	scheme string
	host   string
	path   string
	query  string
}

// urlResultCache is a size-bounded LRU cache of built URL parts. The oldest
// entry is evicted once the capacity is reached, so memory use stays bounded.
type urlResultCache struct {
	mu    sync.Mutex
	items map[string]*listNode
	head  *listNode
	tail  *listNode
}

type listNode struct {
	key   string
	entry urlCacheEntry
	prev  *listNode
	next  *listNode
}

// keyBufPool reuses the scratch buffers used to build deterministic cache
// keys, keeping allocations off the hot URL-building path.
var keyBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 0, 128)
		return &buf
	},
}

func newURLResultCache() *urlResultCache {
	return &urlResultCache{items: make(map[string]*listNode, defaultURLCacheSize)}
}

func (c *urlResultCache) get(key string) (urlCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	node, ok := c.items[key]
	if !ok {
		return urlCacheEntry{}, false
	}
	c.moveToFront(node)
	return node.entry, true
}

func (c *urlResultCache) add(key string, entry urlCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if node, ok := c.items[key]; ok {
		node.entry = entry
		c.moveToFront(node)
		return
	}
	node := &listNode{key: key, entry: entry}
	c.items[key] = node
	c.pushFront(node)
	if len(c.items) > defaultURLCacheSize {
		oldest := c.tail
		c.remove(oldest)
		delete(c.items, oldest.key)
	}
}

func (c *urlResultCache) pushFront(node *listNode) {
	node.prev = nil
	node.next = c.head
	if c.head != nil {
		c.head.prev = node
	}
	c.head = node
	if c.tail == nil {
		c.tail = node
	}
}

func (c *urlResultCache) remove(node *listNode) {
	if node.prev != nil {
		node.prev.next = node.next
	} else {
		c.head = node.next
	}
	if node.next != nil {
		node.next.prev = node.prev
	} else {
		c.tail = node.prev
	}
}

func (c *urlResultCache) moveToFront(node *listNode) {
	if c.head == node {
		return
	}
	c.remove(node)
	c.pushFront(node)
}

// invalidateURLCache drops every cached build result for the route. It must be
// called whenever a route's host, path, queries or scheme change so a route
// update can never produce a stale link.
func (r *Route) invalidateURLCache() {
	r.urlCacheMu.Lock()
	r.urlCache = nil
	r.urlCacheMu.Unlock()
}

// getURLCache returns the per-route result cache, lazily creating it. The cache
// is keyed on the variables that actually participate in the route, in their
// fixed template order, so it is deterministic regardless of the order of the
// input pairs.
func (r *Route) getURLCache() *urlResultCache {
	r.urlCacheMu.Lock()
	cache := r.urlCache
	if cache == nil {
		cache = newURLResultCache()
		r.urlCache = cache
	}
	r.urlCacheMu.Unlock()
	return cache
}

func (r *Route) urlCacheKey(kind urlBuildKind, values map[string]string) string {
	bufPtr := keyBufPool.Get().(*[]byte)
	key := (*bufPtr)[:0]
	key = strconv.AppendInt(key, int64(kind), 10)
	appendVar := func(name string) {
		value := values[name]
		key = strconv.AppendInt(key, int64(len(name)), 10)
		key = append(key, ':')
		key = append(key, name...)
		key = append(key, '|')
		key = strconv.AppendInt(key, int64(len(value)), 10)
		key = append(key, ':')
		key = append(key, value...)
		key = append(key, '|')
	}
	if r.regexp.host != nil {
		for _, name := range r.regexp.host.varsN {
			appendVar(name)
		}
	}
	if r.regexp.path != nil {
		for _, name := range r.regexp.path.varsN {
			appendVar(name)
		}
	}
	for _, query := range r.regexp.queries {
		for _, name := range query.varsN {
			appendVar(name)
		}
	}
	result := string(key)
	*bufPtr = key
	keyBufPool.Put(bufPtr)
	return result
}
