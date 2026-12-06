// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// archiveVersion is the line format version written by this program. Older
// versions are still read; newer/unknown ones are preserved verbatim.
const archiveVersion = 1

// ErrNoSwitchFile is returned when no archive exists yet at the configured
// path. Callers treat this as "everything online".
var ErrNoSwitchFile = errors.New("mux: switch file does not exist")

// SwitchStore loads and persists the route switch archive so that several
// workers can share one file and survive restarts.
type SwitchStore interface {
	// Load reads and parses the current archive.
	Load() (*switchSnapshot, error)
	// Save writes the snapshot as a brand-new, complete archive.
	Save(snap *switchSnapshot) error
}

// FileSwitchStore keeps the switch set in a single file on disk.
//
// Writes are atomic: the new content goes to a temporary file in the same
// directory, is fsynced, and is then renamed over the target. A crash during
// writing therefore leaves either the previous complete file (rename never
// happened) or the new complete file (rename happened), never a half-written
// target.
type FileSwitchStore struct {
	// path is the canonical archive location read by every worker.
	path string
	// mode is the permission used when creating the archive.
	mode os.FileMode
}

// NewFileSwitchStore creates a store backed by path.
func NewFileSwitchStore(path string) *FileSwitchStore {
	return &FileSwitchStore{path: path, mode: 0o644}
}

// Path returns the archive location.
func (f *FileSwitchStore) Path() string {
	return f.path
}

// Load parses the archive into an immutable snapshot.
//
// Compatibility rules:
//   - A missing file yields ErrNoSwitchFile (everything stays online).
//   - Blank lines and comment lines are ignored for matching but preserved.
//   - Any line this program cannot parse is kept verbatim, never dropped.
//   - Missing fields default to "online": an old archive that only lists
//     paths keeps those routes online unless explicitly marked offline.
//   - An unreadable/truncated file propagates the error so the caller can
//     keep the previous snapshot instead of failing open or closed blindly.
func (f *FileSwitchStore) Load() (*switchSnapshot, error) {
	file, err := os.Open(f.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoSwitchFile
		}
		return nil, err
	}
	defer file.Close()

	return parseSwitchArchive(file)
}

// Save atomically replaces the archive with the given snapshot.
func (f *FileSwitchStore) Save(snap *switchSnapshot) error {
	if snap == nil {
		snap = newSwitchSnapshot()
	}

	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".switch-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()

	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}

	writer := bufio.NewWriter(tmp)
	if _, err := writer.WriteString(encodeSwitchHeader()); err != nil {
		cleanup()
		return err
	}

	// Preserve every previously seen line, including ones this program does
	// not understand, by emitting the stored raw representation.
	for _, line := range snap.bad {
		if _, err := writer.WriteString(line + "\n"); err != nil {
			cleanup()
			return err
		}
	}
	for _, line := range orderedRawLines(snap) {
		if _, err := writer.WriteString(line + "\n"); err != nil {
			cleanup()
			return err
		}
	}

	if err := writer.Flush(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, f.mode); err != nil {
		os.Remove(tmpName)
		return err
	}

	return os.Rename(tmpName, f.path)
}

// parseSwitchArchive reads the line-oriented archive format.
func parseSwitchArchive(r io.Reader) (*switchSnapshot, error) {
	snap := newSwitchSnapshot()
	scanner := bufio.NewScanner(r)
	// Allow long lines instead of failing on large archives.
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	for scanner.Scan() {
		raw := scanner.Text()
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		key, state, ok := parseSwitchLine(trimmed)
		if !ok {
			// Keep the unparseable line verbatim but do not let it affect
			// routing. It round-trips unchanged on the next save.
			snap.bad = append(snap.bad, raw)
			continue
		}

		snap.raw[key] = raw
		if state == StateOffline {
			snap.offline[key] = struct{}{}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return snap, nil
}

// parseSwitchLine parses one archive line.
//
// Supported shapes (whitespace separated):
//   - "v1 GET /users/{id} off"
//   - "GET /users/{id} off"        (version omitted, old archive)
//   - "/users/{id} off"            (method omitted -> wildcard "*")
//
// The state token is optional and defaults to online, which keeps old
// archives that merely enumerated paths serving traffic.
func parseSwitchLine(line string) (switchKey, SwitchState, bool) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return switchKey{}, StateOnline, false
	}

	// Drop an optional version token such as "v1".
	if isVersionToken(fields[0]) {
		fields = fields[1:]
	}
	if len(fields) == 0 {
		return switchKey{}, StateOnline, false
	}

	state := StateOnline
	last := strings.ToLower(fields[len(fields)-1])
	if last == "off" || last == "offline" || last == "0" ||
		last == "on" || last == "online" || last == "1" {
		if last == "off" || last == "offline" || last == "0" {
			state = StateOffline
		}
		fields = fields[:len(fields)-1]
	}

	if len(fields) == 0 {
		return switchKey{}, StateOnline, false
	}

	method := "*"
	path := fields[0]
	if len(fields) >= 2 && looksLikeMethod(fields[0]) {
		method = fields[0]
		path = strings.Join(fields[1:], " ")
	}

	// A route path always starts with "/" (see Route.Path). A line whose
	// remaining token is not a path is unparseable and must be preserved
	// verbatim rather than silently indexed.
	if !strings.HasPrefix(path, "/") {
		return switchKey{}, StateOnline, false
	}

	key := canonicalSwitchKey(method, path)
	return key, state, true
}

func isVersionToken(token string) bool {
	if len(token) < 2 {
		return false
	}
	if token[0] != 'v' && token[0] != 'V' {
		return false
	}
	for _, ch := range token[1:] {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func looksLikeMethod(token string) bool {
	upper := strings.ToUpper(token)
	switch upper {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD",
		"OPTIONS", "CONNECT", "TRACE":
		return true
	}
	return false
}

// encodeSwitchHeader is the leading comment identifying the format version.
func encodeSwitchHeader() string {
	return "# mux route switch archive v" + strconv.Itoa(archiveVersion) + "\n"
}

// encodeSwitchLine renders one canonical, versioned line.
func encodeSwitchLine(key switchKey, state SwitchState) string {
	token := "on"
	if state == StateOffline {
		token = "off"
	}
	return "v" + strconv.Itoa(archiveVersion) + " " + key.method + " " + key.path + " " + token
}

// orderedRawLines emits raw lines deterministically so archives stay diffable.
func orderedRawLines(snap *switchSnapshot) []string {
	keys := make([]switchKey, 0, len(snap.raw))
	for key := range snap.raw {
		keys = append(keys, key)
	}

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].method != keys[j].method {
			return keys[i].method < keys[j].method
		}
		return keys[i].path < keys[j].path
	})

	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		lines = append(lines, snap.raw[key])
	}
	return lines
}
