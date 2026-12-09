// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !race

package mux

// raceEnabled reports whether the current test binary was built with the
// race detector. See race_on.go for the -race variant.
const raceEnabled = false
