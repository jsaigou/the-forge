// SPDX-License-Identifier: Apache-2.0

package router

// Chat request size. Everything is held to chatBodyBytes except a request that carries video, which travels base64
// encoded inside the JSON and so needs far more. a0 buffers the whole body (and keeps it while the model answers), so
// only largeChatBodies of the oversized ones are held at once. A further one waits its turn, holding the
// chatBodyBytes it has already sent. A body gets that far only if a video part shows in its first chatBodyBytes, so
// an oversized request without one never takes a place from a video.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"

	"github.com/jsaigou/the-forge/internal/store"
)

const (
	chatBodyBytes = 32 << 20
	// VideoBodyLimitKey is the operator's ceiling for a request that carries video, in MiB.
	VideoBodyLimitKey   = "router.max_video_body_mib"
	defaultVideoBodyMiB = 256
	maxVideoBodyMiB     = 512
	largeChatBodies     = 2
)

var errLargeWithoutVideo = errors.New("request body exceeds 32 MiB limit (only a request carrying video may be larger)")

// videoMarkers are the content-part names requestModalities counts as video, as they appear in raw JSON. A quote inside
// message text is escaped, so these match only real JSON strings.
var videoMarkers = [][]byte{[]byte(`"video_url"`), []byte(`"input_video"`), []byte(`"video"`)}

var largeBodySlots = make(chan struct{}, largeChatBodies)

// videoBodyLimit is the ceiling for a video request, in bytes. A setting that cannot be read or is out of range is
// logged and the default used.
func (s *Server) videoBodyLimit(ctx context.Context) int64 {
	st := s.deps.Settings
	if st == nil {
		return defaultVideoBodyMiB << 20
	}
	raw, err := st.Get(ctx, VideoBodyLimitKey)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Printf("router: read %s: %v; using %d", VideoBodyLimitKey, err, defaultVideoBodyMiB)
		}
		return defaultVideoBodyMiB << 20
	}
	var mib int64
	if err := json.Unmarshal(raw, &mib); err != nil || mib < chatBodyBytes>>20 || mib > maxVideoBodyMiB {
		log.Printf("router: %s is not a number of MiB from %d to %d; using %d", VideoBodyLimitKey, chatBodyBytes>>20, maxVideoBodyMiB, defaultVideoBodyMiB)
		return defaultVideoBodyMiB << 20
	}
	return mib << 20
}

// readChatBody buffers a chat request up to limit. release must be called when the request is finished; it is never nil.
func readChatBody(w http.ResponseWriter, r *http.Request, limit int64) (body []byte, release func(), err error) {
	release = func() {}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	head, err := io.ReadAll(io.LimitReader(r.Body, chatBodyBytes+1))
	if err != nil || len(head) <= chatBodyBytes {
		return head, release, err
	}
	if !slices.ContainsFunc(videoMarkers, func(m []byte) bool { return bytes.Contains(head, m) }) {
		// Take the rest of the upload and keep none of it: many clients read the answer only after they have sent
		// everything, and would otherwise see a broken pipe instead of the reason. A failure here changes nothing.
		_, _ = io.Copy(io.Discard, r.Body)
		return nil, release, errLargeWithoutVideo
	}
	select {
	case largeBodySlots <- struct{}{}:
		release = func() { <-largeBodySlots }
	case <-r.Context().Done():
		return nil, release, r.Context().Err()
	}
	var buf bytes.Buffer
	if n := r.ContentLength; n > int64(len(head)) && n <= limit {
		buf.Grow(int(n) + bytes.MinRead)
	}
	buf.Write(head)
	_, err = buf.ReadFrom(r.Body)
	return buf.Bytes(), release, err
}
