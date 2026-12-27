// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// writeOnlyFS opens files that cannot seek, like a streamed archive entry.
type writeOnlyFS struct{ fs.FS }

type noSeekFile struct{ fs.File }

func (f writeOnlyFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	return noSeekFile{file}, nil
}

// TestDirectoriesAndUnseekableFilesFallBack: a directory is not a file, and a
// file that cannot seek is not served; both fall back to index.html when they
// have no extension, and answer 404 when they have one.
func TestDirectoriesAndUnseekableFilesFallBack(t *testing.T) {
	t.Parallel()
	base := testFS()
	base["assets/app.js"] = &fstest.MapFile{Data: []byte("console.log(1)")}
	h := NewHandler(base)

	tests := []struct {
		name, path string
		wantBody   string
		wantCode   int
	}{
		{"directory without extension", "/assets", "<html>", http.StatusOK},
		{"missing file with extension", "/assets.d", "", http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if rec.Code != tt.wantCode {
				t.Fatalf("GET %s = %d, want %d", tt.path, rec.Code, tt.wantCode)
			}
		})
	}

	unseekable := NewHandler(writeOnlyFS{base})
	rec := httptest.NewRecorder()
	unseekable.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("unseekable asset = %d, want 404", rec.Code)
	}
	rec = httptest.NewRecorder()
	unseekable.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status/page", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("unseekable index = %d, want the not-built answer", rec.Code)
	}
}

// TestEmbeddedHandlerMatchesBuildState: the embedded handler serves index.html
// when the frontend is built, and says it is not built otherwise.
func TestEmbeddedHandlerMatchesBuildState(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	want := http.StatusServiceUnavailable
	if Built() {
		want = http.StatusOK
	}
	if rec.Code != want {
		t.Errorf("GET / = %d, want %d (built: %v)", rec.Code, want, Built())
	}
}
