// Copyright 2012 The Gorilla Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package mux

import (
	"fmt"
	"net/http"
	"testing"
)

// BenchmarkCheckedRegistration measures the cost of registering routes with
// on-the-fly duplicate detection.
func BenchmarkHandleCheckedRegistration(b *testing.B) {
	handler := http.HandlerFunc(noopHandler)

	b.ReportAllocs()
	for n := 0; n < b.N; n++ {
		b.StopTimer()
		router := NewRouter()
		b.StartTimer()

		for i := 0; i < 500; i++ {
			if _, err := router.HandleChecked(
				fmt.Sprintf("/tenant/%d/resource/{id}", i),
				handler,
			); err != nil {
				b.Fatalf("unexpected conflict: %v", err)
			}
		}
	}
}

// BenchmarkCheckedDuplicateRegistration measures the cost of the duplicate
// detection when the very last registration conflicts with an existing route.
func BenchmarkHandleCheckedDuplicate(b *testing.B) {
	handler := http.HandlerFunc(noopHandler)

	b.ReportAllocs()
	for n := 0; n < b.N; n++ {
		b.StopTimer()
		router := NewRouter()
		for i := 0; i < 499; i++ {
			router.HandleChecked(fmt.Sprintf("/tenant/%d/resource/{id}", i), handler)
		}
		b.StartTimer()

		if _, err := router.HandleChecked("/tenant/0/resource/{id}", handler); err == nil {
			b.Fatal("expected a duplicate route error")
		}
	}
}

// BenchmarkMatchAfterCheckedRegistration verifies the hot matching path is
// unaffected by the registration-time conflict checks.
func BenchmarkMatchAfterCheckedRegistration(b *testing.B) {
	router := NewRouter()
	handler := http.HandlerFunc(noopHandler)
	for i := 0; i < 500; i++ {
		router.HandleChecked(fmt.Sprintf("/tenant/%d/resource/{id}", i), handler)
	}

	request, _ := http.NewRequest(http.MethodGet, "/tenant/499/resource/1", nil)
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		var match RouteMatch
		if !router.Match(request, &match) {
			b.Fatal("request should match the last registered route")
		}
	}
}
