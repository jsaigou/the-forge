// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// llamaMember is a fake llama.cpp speech engine: it records the file and fields that reach it and answers with reply.
type llamaMember struct {
	sync.Mutex
	calls  int
	file   []byte
	fields map[string]string
	reply  string
	nctx   int
}

func newLlamaMember(t *testing.T, reply string) (*httptest.Server, *llamaMember) {
	t.Helper()
	m := &llamaMember{reply: reply, nctx: 32768}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.Lock()
		defer m.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/props" {
			_ = json.NewEncoder(w).Encode(map[string]any{"default_generation_settings": map[string]any{"n_ctx": m.nctx}})
			return
		}
		m.calls++
		m.fields = map[string]string{}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("the engine got a body it cannot read: %v", err)
			return
		}
		for k, v := range r.MultipartForm.Value {
			m.fields[k] = v[0]
		}
		if f, _, err := r.FormFile("file"); err == nil {
			m.file, _ = io.ReadAll(f)
			f.Close()
		}
		_, _ = w.Write([]byte(m.reply))
	}))
	t.Cleanup(srv.Close)
	return srv, m
}

func sttReply(text string, total int) string {
	b, _ := json.Marshal(map[string]any{"type": "transcript.text.done", "text": text, "usage": map[string]any{"total_tokens": total}})
	return string(b)
}

func transcribe(t *testing.T, kind string, member *httptest.Server, audio []byte, fields map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	e, _ := newAudioEnv(t)
	e.srv.deps.Specialists = &fakePool{target: member.URL, kind: kind}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("model", "pooled-asr")
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("file", "clip.bin")
	_, _ = fw.Write(audio)
	mw.Close()
	req := httptest.NewRequest("POST", "/v1/audio/transcriptions", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.RemoteAddr = "100.64.0.1:1234"
	rr := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rr, req)
	return rr
}

// A short silent WAV, and the same sound in the containers phones and browsers record.
var testWAV = append([]byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\x3e\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00"), make([]byte, 3200)...)

func encoded(t *testing.T, args ...string) []byte {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	out := t.TempDir() + "/a." + args[len(args)-1]
	cmd := append([]string{"-v", "error", "-y", "-f", "lavfi", "-i", "sine=f=440:r=48000:d=1"}, args[:len(args)-1]...)
	if b, err := exec.Command(ffmpeg, append(cmd, out)...).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot write %s here: %s", args[len(args)-1], b)
	}
	return readFile(t, out)
}

func TestLlamaSTT_OtherContainersAreConvertedToWAV(t *testing.T) {
	for name, args := range map[string][]string{"m4a": {"-c:a", "aac", "m4a"}, "ogg": {"-c:a", "libopus", "ogg"}, "webm": {"-c:a", "libopus", "webm"}, "aac": {"-c:a", "aac", "aac"}} {
		t.Run(name, func(t *testing.T) {
			audio := encoded(t, args...)
			member, got := newLlamaMember(t, sttReply("hello", 20))
			rr := transcribe(t, "llama-server", member, audio, map[string]string{"language": "ja"})
			if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"text":"hello"`) {
				t.Fatalf("got %d %s", rr.Code, rr.Body)
			}
			if !bytes.HasPrefix(got.file, []byte("RIFF")) || len(got.file) < 20000 || len(got.file) > 40000 { // 1 s of 16 kHz mono 16-bit
				t.Errorf("the engine got %d bytes starting %q, want one second of 16 kHz WAV", len(got.file), got.file[:min(8, len(got.file))])
			}
			if got.fields["language"] != "ja" || got.fields["model"] != "pooled-asr" || got.fields["response_format"] != "json" {
				t.Errorf("fields = %v", got.fields)
			}
		})
	}
}

func TestLlamaSTT_NativeFormatsArriveUntouched(t *testing.T) {
	for name, audio := range map[string][]byte{"wav": testWAV, "flac": append([]byte("fLaC"), 1, 2, 3), "mp3 with a tag": append([]byte("ID3"), 4, 0, 0),
		"mp3 frame": {0xFF, 0xFB, 0x90, 0x64, 0, 0}} {
		member, got := newLlamaMember(t, sttReply("hi", 20))
		if rr := transcribe(t, "catalog-config", member, audio, nil); rr.Code != 200 {
			t.Fatalf("%s: %d %s", name, rr.Code, rr.Body)
		}
		if !bytes.Equal(got.file, audio) {
			t.Errorf("%s: the file changed on the way", name)
		}
	}
}

// Anything unrecognised is refused before ffmpeg sees it: a playlist would otherwise let a caller read files on the host.
func TestLlamaSTT_UnknownContentIsRefused(t *testing.T) {
	refused := map[string][]byte{"playlist": []byte("#EXTM3U\n#EXTINF:1,\nfile:///etc/passwd\n"), "concat": []byte("ffconcat version 1.0\nfile /etc/passwd\n"),
		"text": []byte("hello"), "empty": {}}
	// A recognised container that is broken is ffmpeg's to reject; without ffmpeg the answer is the 501 tested below.
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		refused["broken ogg"] = []byte("OggSnot really")
	}
	for name, audio := range refused {
		member, got := newLlamaMember(t, sttReply("x", 20))
		rr := transcribe(t, "llama-server", member, audio, nil)
		if rr.Code != 422 || got.calls != 0 {
			t.Errorf("%s: got %d with %d engine calls: %s", name, rr.Code, got.calls, rr.Body)
		}
	}
}

func TestLlamaSTT_WithoutFFmpegTheCallerIsTold(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	member, got := newLlamaMember(t, sttReply("x", 20))
	rr := transcribe(t, "llama-server", member, []byte("OggS\x00\x02rest"), nil)
	if rr.Code != 501 || !strings.Contains(rr.Body.String(), "ffmpeg") || got.calls != 0 {
		t.Errorf("got %d %s", rr.Code, rr.Body)
	}
}

func TestLlamaSTT_ReplyFormats(t *testing.T) {
	member, got := newLlamaMember(t, sttReply("hello there", 20))
	rr := transcribe(t, "llama-server", member, testWAV, map[string]string{"response_format": "text"})
	if rr.Code != 200 || rr.Body.String() != "hello there\n" || !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("text: %d %q %s", rr.Code, rr.Body, rr.Header().Get("Content-Type"))
	}
	if got.fields["response_format"] != "json" {
		t.Errorf("the engine was asked for %q", got.fields["response_format"])
	}
	for _, format := range []string{"verbose_json", "srt", "vtt"} {
		member, got := newLlamaMember(t, sttReply("x", 20))
		rr := transcribe(t, "llama-server", member, testWAV, map[string]string{"response_format": format})
		if rr.Code != 422 || got.calls != 0 || !strings.Contains(rr.Body.String(), "response_format") {
			t.Errorf("%s: got %d %s", format, rr.Code, rr.Body)
		}
	}
}

func TestLlamaSTT_TheInstructionIsNeverATranscript(t *testing.T) {
	for _, echo := range []string{"Transcribe audio to text.", "Transcribe audio to text (language: ja)", "Transcribe audio to text (language: en).",
		" transcribe audio to text ", "Transcribe audio to text。"} {
		member, _ := newLlamaMember(t, sttReply(echo, 20))
		rr := transcribe(t, "llama-server", member, testWAV, nil)
		if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"text":""`) {
			t.Errorf("%q: %d %s", echo, rr.Code, rr.Body)
		}
	}
	for _, speech := range []string{"Please transcribe audio to text.", "Transcribe audio to text, then send it.", "No."} {
		member, _ := newLlamaMember(t, sttReply(speech, 20))
		if rr := transcribe(t, "llama-server", member, testWAV, nil); !strings.Contains(rr.Body.String(), speech) {
			t.Errorf("real words were removed: %q -> %s", speech, rr.Body)
		}
	}
}

// llama.cpp answers 200 with a cut-off transcript when its context fills.
func TestLlamaSTT_ACutOffTranscriptIsAnError(t *testing.T) {
	member, got := newLlamaMember(t, sttReply("the first half", 8192))
	got.nctx = 8192
	rr := transcribe(t, "llama-server", member, testWAV, nil)
	if rr.Code != 413 || !strings.Contains(rr.Body.String(), "audio_too_long") || strings.Contains(rr.Body.String(), "first half") {
		t.Errorf("got %d %s", rr.Code, rr.Body)
	}
	member, got = newLlamaMember(t, sttReply("all of it", 8100))
	got.nctx = 8192
	if rr := transcribe(t, "llama-server", member, testWAV, nil); rr.Code != 200 {
		t.Errorf("a reply that fitted was refused: %d %s", rr.Code, rr.Body)
	}
}

func TestLlamaSTT_EngineErrorsPassThrough(t *testing.T) {
	member := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"message":"exceeds the available context size"}}`))
	}))
	defer member.Close()
	if rr := transcribe(t, "llama-server", member, testWAV, nil); rr.Code != 400 || !strings.Contains(rr.Body.String(), "context size") {
		t.Errorf("got %d %s", rr.Code, rr.Body)
	}
}

// The dedicated engine takes every format itself: its requests and replies are left exactly as they are.
func TestLlamaSTT_OtherEngineKindsAreUntouched(t *testing.T) {
	member, got := newLlamaMember(t, `{"text":"Transcribe audio to text."}`)
	rr := transcribe(t, "qwen3-asr-server", member, []byte("OggSwhatever"), map[string]string{"response_format": "verbose_json"})
	if rr.Code != 200 || rr.Body.String() != `{"text":"Transcribe audio to text."}` || got.fields["response_format"] != "verbose_json" || string(got.file) != "OggSwhatever" {
		t.Errorf("got %d %s fields=%v file=%q", rr.Code, rr.Body, got.fields, got.file)
	}
}

// OpenAI clients send `prompt` as a hint about the vocabulary. llama.cpp would put it in place of its instruction, and the dedicated engine
// this one replaces ignores it.
func TestLlamaSTT_TheCallersPromptIsNotForwarded(t *testing.T) {
	member, got := newLlamaMember(t, sttReply("hi", 20))
	rr := transcribe(t, "llama-server", member, testWAV, map[string]string{"prompt": "Tanaka-san", "temperature": "0"})
	if _, sent := got.fields["prompt"]; rr.Code != 200 || sent || got.fields["temperature"] != "0" {
		t.Errorf("got %d fields=%v", rr.Code, got.fields)
	}
}

func TestLlamaSTT_AnUnverifiableOrUnrewritableReplyIsRefused(t *testing.T) {
	member, got := newLlamaMember(t, sttReply("maybe half", 8000))
	got.nctx = 0 // /props states no context size, so a cut-off cannot be ruled out
	rr := transcribe(t, "llama-server", member, testWAV, nil)
	if rr.Code != 502 || !strings.Contains(rr.Body.String(), "transcription_unverified") || strings.Contains(rr.Body.String(), "maybe half") {
		t.Errorf("unverified: %d %s", rr.Code, rr.Body)
	}
	member, got = newLlamaMember(t, sttReply("x", 20))
	rr = transcribe(t, "llama-server", member, testWAV, map[string]string{"response_format": "text", "stream": "true"})
	if rr.Code != 422 || got.calls != 0 || !strings.Contains(rr.Body.String(), "stream") {
		t.Errorf("stream+text: %d %s", rr.Code, rr.Body)
	}
}
