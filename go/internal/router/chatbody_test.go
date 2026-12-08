// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jsaigou/the-forge/internal/store"
)

// readN reads an n-byte body that opens like a video part (what readChatBody looks for before it takes a large one).
func readN(t *testing.T, ctx context.Context, n int, limit int64) ([]byte, func(), error) {
	t.Helper()
	body := `"video_url"` + strings.Repeat("a", max(0, n-11))
	return readString(t, ctx, body[:n], limit)
}

func readString(t *testing.T, ctx context.Context, body string, limit int64) ([]byte, func(), error) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	return readChatBody(httptest.NewRecorder(), r, limit)
}

func TestReadChatBody(t *testing.T) {
	const limit = 40 << 20
	for _, n := range []int{10, chatBodyBytes, chatBodyBytes + 1, limit} {
		body, release, err := readN(t, context.Background(), n, limit)
		if err != nil || len(body) != n {
			t.Fatalf("%d bytes: got %d, err %v", n, len(body), err)
		}
		release()
	}
	_, release, err := readN(t, context.Background(), limit+1, limit)
	release()
	var tooBig *http.MaxBytesError
	if !errors.As(err, &tooBig) {
		t.Fatalf("over the limit: err = %v, want MaxBytesError", err)
	}
	if len(largeBodySlots) != 0 {
		t.Fatalf("%d large-body slot(s) leaked", len(largeBodySlots))
	}
}

func TestReadChatBodyHoldsOnlyAFewLargeBodies(t *testing.T) {
	var held []func()
	for range largeChatBodies {
		_, release, err := readN(t, context.Background(), chatBodyBytes+1, 40<<20)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, release)
	}
	defer func() {
		for _, release := range held {
			release()
		}
	}()
	// A small request is not held up, and a further large one waits until its caller gives up.
	if _, release, err := readN(t, context.Background(), 10, 40<<20); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, release, err := readN(t, ctx, chatBodyBytes+1, 40<<20)
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("third large body: err = %v, want it to wait", err)
	}
}

func TestOnlyAVideoRequestMayExceedTheOrdinaryLimit(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cat := db.Catalog()
	seedCatalogConfig(t, cat, "textonly", 8192, "visible")
	srv := NewWithDeps(Deps{Cfg: testCfg(nil, nil), StoreCatalog: cat, Auth: &stubAuth{validToken: "x"}})
	big := strings.Repeat("A", chatBodyBytes+1)

	rec := chatTo(t, srv, `{"model":"textonly","messages":[{"role":"user","content":"`+big+`"}]}`)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "only a request carrying video") {
		t.Errorf("large text: %d %s, want 413", rec.Code, rec.Body.String())
	}
	// A large video passes the size check; this config cannot see, so the modality gate is what answers.
	rec = chatTo(t, srv, `{"model":"textonly","messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"`+big+`"}}]}]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"modality":"video"`) {
		t.Errorf("large video: %d %.200s, want 400 unsupported_modality (video)", rec.Code, rec.Body.String())
	}
	if len(largeBodySlots) != 0 {
		t.Errorf("%d large-body slot(s) leaked", len(largeBodySlots))
	}
}

func TestVideoGate(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cat := db.Catalog()
	// A projector engine with vision is not told what it takes: video goes through. Without a projector it is refused.
	seedCatalogConfig(t, cat, "withvision", 8192, "visible", seedConfigOpts{modelModalities: []string{"text", "vision", "video"}, withMMProj: true})
	seedCatalogConfig(t, cat, "noproj", 8192, "visible", seedConfigOpts{modelModalities: []string{"text", "vision", "video"}})
	srv := NewWithDeps(Deps{Cfg: testCfg(nil, nil), StoreCatalog: cat, Auth: &stubAuth{validToken: "x"}})
	body := func(m string) string {
		return `{"model":"` + m + `","messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA"}}]}]}`
	}
	if rec := chatTo(t, srv, body("withvision")); strings.Contains(rec.Body.String(), "unsupported_modality") {
		t.Errorf("projector vision config refused a video: %s", rec.Body.String())
	}
	if rec := chatTo(t, srv, body("noproj")); !strings.Contains(rec.Body.String(), `"modality":"video"`) {
		t.Errorf("config without a projector: %s, want unsupported_modality (video)", rec.Body.String())
	}
}

func TestALargeBodyWithoutVideoTakesNoPlace(t *testing.T) {
	var held []func()
	for range largeChatBodies {
		_, release, err := readN(t, context.Background(), chatBodyBytes+1, 40<<20)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, release)
	}
	defer func() {
		for _, release := range held {
			release()
		}
	}()
	// Every place is taken, yet this is refused at once instead of queueing. Escaped quotes in text are not a video part.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, release, err := readString(t, ctx, `say \"video_url\" `+strings.Repeat("a", chatBodyBytes), 40<<20)
	release()
	if !errors.Is(err, errLargeWithoutVideo) {
		t.Fatalf("err = %v, want errLargeWithoutVideo", err)
	}
}

func TestARefusedLargeBodyIsReadToTheEnd(t *testing.T) {
	src := strings.NewReader(strings.Repeat("a", chatBodyBytes+5<<20))
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", src)
	_, release, err := readChatBody(httptest.NewRecorder(), r, 64<<20)
	release()
	if !errors.Is(err, errLargeWithoutVideo) || src.Len() != 0 {
		t.Fatalf("err = %v with %d bytes left unread", err, src.Len())
	}
}

type fixedSetting struct {
	store.Settings
	raw []byte
	err error
}

func (f fixedSetting) Get(context.Context, string) ([]byte, error) { return f.raw, f.err }

func TestVideoBodyLimit(t *testing.T) {
	for _, c := range []struct {
		name string
		raw  string
		err  error
		mib  int64
	}{
		{"unset", "", store.ErrNotFound, 256},
		{"store failure", "", errors.New("closed"), 256},
		{"chosen", "64", nil, 64},
		{"too small", "8", nil, 256},
		{"too large", "4096", nil, 256},
		{"absurd", "17592186044416", nil, 256},
		{"not a number", `"64"`, nil, 256},
	} {
		srv := NewWithDeps(Deps{Cfg: testCfg(nil, nil), Settings: fixedSetting{raw: []byte(c.raw), err: c.err}})
		if got := srv.videoBodyLimit(context.Background()); got != c.mib<<20 {
			t.Errorf("%s: %d MiB, want %d", c.name, got>>20, c.mib)
		}
	}
}
