// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package main

// monitorSet is a group of monitors created by one scenario. The names and
// IDs are index-aligned.
type monitorSet struct {
	names []string
	ids   []string
}
