// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package api

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/joinsider/pulsequorum/internal/cluster"
)

// TestStatusPageProblemMapsRefusals: a document the command constructor
// refuses is a 422 with the reason; any other error stays a server error.
func TestStatusPageProblemMapsRefusals(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"command error", &cluster.CommandError{Code: "x", Message: "bad page"}, http.StatusUnprocessableEntity},
		{"wrapped command error", fmt.Errorf("wrap: %w", &cluster.CommandError{Code: "x", Message: "bad page"}), http.StatusUnprocessableEntity},
		{"invalid command", fmt.Errorf("build: %w", cluster.ErrInvalidCommand), http.StatusUnprocessableEntity},
		{"other error", boom, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := statusPageProblem(tt.err)
			if tt.wantStatus == 0 {
				if !errors.Is(got, boom) {
					t.Fatalf("error = %v, want the original error", got)
				}
				return
			}
			var p *Problem
			if !errors.As(got, &p) || p.Status != tt.wantStatus || p.Title != problemTitleValidationFailed {
				t.Fatalf("error = %#v, want a 422 validation problem", got)
			}
			if p.Detail != tt.err.Error() {
				t.Errorf("detail = %q, want %q", p.Detail, tt.err.Error())
			}
		})
	}
}
