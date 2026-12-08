// SPDX-License-Identifier: Apache-2.0

package hfdownload

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// A .part file that already holds every byte (the transfer finished, then
// verification failed and the job stopped) is asked for "bytes=<size>-".
// The server answers 416. When the file's full length (from
// "Content-Range: bytes */<size>", or from a HEAD when the 416 carries no
// Content-Range, as Hugging Face's CDN does) equals the bytes on disk, the
// file is complete, not failed: before this, such a job could never finish
// without fetching the whole file again (Inkling-2-Mini-NVFP4.gguf, 17.6 GB,
// 2026-12-02).
func TestDownloadAttemptTreats416AtFullSizeAsComplete(t *testing.T) {
	const size = 1000
	cases := []struct {
		name         string
		contentRange string
		headLength   int // what HEAD reports; 0 = HEAD fails
		wantErr      bool
	}{
		{"Content-Range total matches what is on disk", fmt.Sprintf("bytes */%d", size), 0, false},
		{"Content-Range says a different file", fmt.Sprintf("bytes */%d", size+5), size, true},
		{"no Content-Range, HEAD length matches (Hugging Face CDN)", "", size, false},
		{"no Content-Range, HEAD length differs", "", size + 5, true},
		{"no Content-Range, HEAD fails", "", 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					if c.headLength == 0 {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					w.Header().Set("Content-Length", fmt.Sprint(c.headLength))
					return
				}
				if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", size) {
					t.Errorf("Range = %q, want bytes=%d-", r.Header.Get("Range"), size)
				}
				if c.contentRange != "" {
					w.Header().Set("Content-Range", c.contentRange)
				}
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			}))
			defer srv.Close()
			part := filepath.Join(t.TempDir(), "m.gguf.part")
			if err := os.WriteFile(part, make([]byte, size), 0o600); err != nil {
				t.Fatal(err)
			}
			n, err := downloadFileAttempt(context.Background(), srv.Client(), srv.URL+"/x", part, func(int64) {})
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, c.wantErr)
			}
			if !c.wantErr && n != size {
				t.Errorf("n = %d, want %d", n, size)
			}
			if st, _ := os.Stat(part); st == nil || st.Size() != size {
				t.Errorf("the .part file changed; it must be left as it is")
			}
		})
	}
}
