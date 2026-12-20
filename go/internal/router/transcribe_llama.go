// SPDX-License-Identifier: Apache-2.0

package router

// transcribe_llama.go makes a llama.cpp engine in the pool answer /v1/audio/transcriptions the way callers expect. Measured against the
// dedicated speech engine (docs/installer-pool-stt-embedding-proposal.md), llama.cpp reads only WAV, MP3 and FLAC, replies only in JSON, now
// and then returns its own instruction as the transcript, and answers 200 with a cut-off transcript when its context fills. All four are put
// right here; a request for any other engine kind is forwarded exactly as sent. A caller that connects to the engine directly gets none of this.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jsaigou/the-forge/internal/specialist"
)

const (
	// maxConvertedSeconds bounds what a small compressed upload may expand to on disk. No engine context holds this much audio.
	maxConvertedSeconds = 2 * 60 * 60
	convertedBytesPerS  = 16000 * 2
	convertTimeout      = 3 * time.Minute
	// contextCheckTokens is the smallest context an engine would be given: below it a reply cannot have run out, so the engine is not asked.
	contextCheckTokens = 1024
	maxReplyBytes      = 16 << 20
	// wavHeaderRoom is what the WAV file may hold besides its samples. ffmpeg is allowed a second more than the limit, which is far larger.
	wavHeaderRoom = 4096
)

// convertSlots limits how many conversions run at once.
var convertSlots = make(chan struct{}, 2)

// instructionEcho matches a reply that is nothing but llama.cpp's transcription instruction, with or without its language note.
var instructionEcho = regexp.MustCompile(`(?i)^\s*transcribe audio to text(\s*\([^()]*\))?\s*[.。]?\s*$`)

func isLlamaEngine(kind string) bool {
	return kind == "llama-server" || kind == specialist.KindCatalogConfig
}

// shapeTranscription is the pool shaper for r, whose multipart form is already parsed.
func (s *Server) shapeTranscription(r *http.Request) poolShaper {
	return func(ctx context.Context, tg specialist.Target) (poolShape, *poolRefusal) {
		if !isLlamaEngine(tg.Kind) {
			return poolShape{}, nil
		}
		format := r.FormValue("response_format")
		if format == "" {
			format = "json"
		}
		if format != "json" && format != "text" {
			return poolShape{}, invalidAudio("response_format", "only json and text are supported by this engine")
		}
		streaming := r.FormValue("stream") == "true"
		if streaming && format == "text" { // the engine is asked for JSON, and a streamed reply is not rewritten
			return poolShape{}, invalidAudio("stream", "cannot be combined with response_format=text on this engine")
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			return poolShape{}, invalidAudio("file", "an audio file is required")
		}
		defer func() {
			if err := file.Close(); err != nil {
				log.Printf("a0: transcription: closing the uploaded file: %v", err)
			}
		}()
		audio, err := io.ReadAll(file)
		if err != nil {
			return poolShape{}, invalidAudio("file", "could not be read")
		}
		container, native := sniffAudio(audio)
		if container == "" {
			return poolShape{}, invalidAudio("file", "must be WAV, MP3, FLAC, Ogg, WebM, MP4/M4A, AAC or AMR audio")
		}
		name := "audio." + container
		if !native {
			wav, refusal := convertToWAV(ctx, audio, container)
			if refusal != nil {
				return poolShape{}, refusal
			}
			audio, name = wav, "audio.wav"
		}

		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for field, values := range r.MultipartForm.Value {
			// response_format is set below. A `prompt` would replace llama.cpp's transcription instruction rather than hint at the vocabulary.
			if field == "response_format" || field == "prompt" {
				continue
			}
			for _, v := range values {
				if err := form.WriteField(field, v); err != nil {
					return poolShape{}, rebuildFailed(err)
				}
			}
		}
		if err := form.WriteField("response_format", "json"); err != nil {
			return poolShape{}, rebuildFailed(err)
		}
		part, err := form.CreateFormFile("file", name)
		if err != nil {
			return poolShape{}, rebuildFailed(err)
		}
		if _, err := part.Write(audio); err != nil {
			return poolShape{}, rebuildFailed(err)
		}
		if err := form.Close(); err != nil {
			return poolShape{}, rebuildFailed(err)
		}
		shape := poolShape{body: body.Bytes(), contentType: form.FormDataContentType()}
		if !streaming { // a streamed reply is relayed as it comes, without the checks below
			shape.response = func(resp *http.Response) error { return s.finishTranscription(ctx, tg, format, resp) }
		}
		return shape, nil
	}
}

func invalidAudio(field, msg string) *poolRefusal {
	return &poolRefusal{http.StatusUnprocessableEntity, map[string]any{"error": "validation_failed", "fields": map[string]string{field: msg}}}
}

func rebuildFailed(err error) *poolRefusal {
	log.Printf("a0: transcription: rebuilding the request: %v", err)
	return &poolRefusal{http.StatusInternalServerError, map[string]any{"error": "could not build request"}}
}

// sniffAudio names the container from the content, never from the file name. native: llama.cpp reads it as it is. "" means unrecognised, and
// such a file is never given to ffmpeg: its playlist formats can read other files on the host.
func sniffAudio(b []byte) (container string, native bool) {
	has := func(at int, magic string) bool {
		return len(b) >= at+len(magic) && string(b[at:at+len(magic)]) == magic
	}
	switch {
	case has(0, "RIFF") && has(8, "WAVE"):
		return "wav", true
	case has(0, "fLaC"):
		return "flac", true
	case has(0, "ID3"):
		return "mp3", true
	case len(b) >= 2 && b[0] == 0xFF && b[1]&0xF6 == 0xF0: // ADTS: the MPEG sync with layer 0
		return "aac", false
	case len(b) >= 2 && b[0] == 0xFF && b[1]&0xE0 == 0xE0 && b[1]&0x06 != 0:
		return "mp3", true
	case has(0, "OggS"):
		return "ogg", false
	case has(0, "\x1a\x45\xdf\xa3"):
		return "matroska", false
	case has(4, "ftyp"):
		return "mov", false
	case has(0, "#!AMR"):
		return "amr", false
	}
	return "", false
}

// convertToWAV turns audio in the named container into 16 kHz mono WAV with ffmpeg. The container is forced and only local files may be
// opened. The input goes through a file because an MP4 index often sits at the end.
func convertToWAV(ctx context.Context, audio []byte, container string) ([]byte, *poolRefusal) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, &poolRefusal{http.StatusNotImplemented, map[string]any{"error": "audio_conversion_unavailable",
			"message": "this engine reads WAV, MP3 and FLAC; other formats need ffmpeg on the router host, and none was found"}}
	}
	failed := func(err error) *poolRefusal {
		log.Printf("a0: transcription: converting %s audio: %v", container, err)
		return &poolRefusal{http.StatusInternalServerError, map[string]any{"error": "audio conversion failed"}}
	}
	select {
	case convertSlots <- struct{}{}:
		defer func() { <-convertSlots }()
	case <-ctx.Done():
		return nil, failed(ctx.Err())
	}
	dir, err := os.MkdirTemp("", "a0-audio-*")
	if err != nil {
		return nil, failed(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("a0: transcription: removing %s: %v", dir, err)
		}
	}()
	in, out := filepath.Join(dir, "in"), filepath.Join(dir, "out.wav")
	if err := os.WriteFile(in, audio, 0o600); err != nil {
		return nil, failed(err)
	}
	cctx, cancel := context.WithTimeout(ctx, convertTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, ffmpeg, "-v", "error", "-nostdin", "-y", "-protocol_whitelist", "file", "-f", container, "-i", in, //nolint:gosec // G204: ffmpeg from PATH; container is one of sniffAudio's names and both paths are our own temporary files
		"-vn", "-sn", "-dn", "-map_metadata", "-1", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-t", strconv.Itoa(maxConvertedSeconds+1), "-f", "wav", out)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if cctx.Err() != nil {
			return nil, failed(cctx.Err())
		}
		log.Printf("a0: transcription: ffmpeg rejected %s audio: %v: %s", container, err, strings.TrimSpace(stderr.String()))
		return nil, invalidAudio("file", "could not be decoded")
	}
	// The size is checked before the file is read into memory.
	info, err := os.Stat(out)
	if err != nil {
		return nil, failed(err)
	}
	if info.Size() > maxConvertedSeconds*convertedBytesPerS+wavHeaderRoom {
		return nil, &poolRefusal{http.StatusRequestEntityTooLarge, map[string]any{"error": "audio_too_long", "message": "the recording is longer than two hours"}}
	}
	wav, err := os.ReadFile(out) //nolint:gosec // G304: the file ffmpeg wrote in our own temporary directory
	if err != nil {
		return nil, failed(err)
	}
	return wav, nil
}

// finishTranscription rewrites the engine's successful JSON reply. Anything it does not recognise is relayed as it came.
func (s *Server) finishTranscription(ctx context.Context, tg specialist.Target, format string, resp *http.Response) error {
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	if err != nil {
		return fmt.Errorf("reading the transcription: %w", err)
	}
	if len(raw) > maxReplyBytes {
		return fmt.Errorf("the engine's transcription reply is larger than %d bytes", maxReplyBytes)
	}
	if err := resp.Body.Close(); err != nil {
		log.Printf("a0: transcription: closing the engine's reply: %v", err)
	}
	set := func(status int, contentType string, body []byte) {
		resp.StatusCode, resp.Status = status, strconv.Itoa(status)+" "+http.StatusText(status)
		resp.Header.Set("Content-Type", contentType)
		resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
		resp.ContentLength, resp.Body = int64(len(body)), io.NopCloser(bytes.NewReader(body))
	}
	var reply map[string]any
	var parsed struct {
		Text  *string `json:"text"`
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if decodeBodyExact(raw, &reply) != nil || json.Unmarshal(raw, &parsed) != nil || parsed.Text == nil {
		set(resp.StatusCode, resp.Header.Get("Content-Type"), raw)
		return nil
	}
	if used := parsed.Usage.TotalTokens; used >= contextCheckTokens {
		size, err := s.engineContext(ctx, tg)
		if err != nil { // a transcript that may be cut off is not presented as a whole one
			log.Printf("a0: transcription: %s: could not check whether the reply was cut off: %v", tg.Occupant, err)
			body, err := json.Marshal(map[string]any{"error": "transcription_unverified", "model": tg.Occupant,
				"message": "the engine's context size could not be read, so the transcript may be cut off; try again"})
			if err != nil {
				return err
			}
			set(http.StatusBadGateway, "application/json", body)
			return nil
		}
		if used >= size-1 {
			body, err := json.Marshal(map[string]any{"error": "audio_too_long", "model": tg.Occupant,
				"message": fmt.Sprintf("the recording filled the engine's context of %d tokens before it ended; send a shorter file", size)})
			if err != nil {
				return err
			}
			set(http.StatusRequestEntityTooLarge, "application/json", body)
			return nil
		}
	}
	text := *parsed.Text
	if instructionEcho.MatchString(text) {
		text = ""
	}
	if format == "text" {
		set(http.StatusOK, "text/plain; charset=utf-8", []byte(text+"\n"))
		return nil
	}
	if text == *parsed.Text {
		set(http.StatusOK, resp.Header.Get("Content-Type"), raw)
		return nil
	}
	reply["text"] = text
	body, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	set(http.StatusOK, "application/json", body)
	return nil
}

// engineContext asks a llama.cpp engine how many tokens its context holds.
func (s *Server) engineContext(ctx context.Context, tg specialist.Target) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tg.BaseURL+"/props", nil)
	if err != nil {
		return 0, err
	}
	client := s.httpClient()
	defer client.CloseIdleConnections() // without an injected client each call has its own transport, which would keep the connection
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			log.Printf("a0: transcription: closing the /props reply: %v", err)
		}
	}()
	var props struct {
		Settings struct {
			NCtx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReplyBytes)).Decode(&props); err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK || props.Settings.NCtx <= 0 {
		return 0, fmt.Errorf("/props answered %d with no context size", resp.StatusCode)
	}
	return props.Settings.NCtx, nil
}
