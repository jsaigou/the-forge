// SPDX-License-Identifier: Apache-2.0

package comfyui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A trailing slash on smith.comfyui.url used to build "//queue"; the client must send "/queue" either way.
func TestNewHTTPClientIgnoresATrailingSlash(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		_, _ = w.Write([]byte(`{"queue_running":[],"queue_pending":[]}`))
	}))
	defer srv.Close()
	for _, base := range []string{srv.URL, srv.URL + "/", srv.URL + "//"} {
		got = ""
		if _, err := NewHTTPClient(base).Queue(context.Background()); err != nil {
			t.Fatalf("base %q: %v", base, err)
		}
		if got != "/queue" {
			t.Fatalf("base %q requested path %q, want /queue", base, got)
		}
	}
}
