// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jsaigou/the-forge/internal/smith/web"
)

func TestReadWebPage_FencedNoToolsAndQuoteGrounding(t *testing.T) {
	answer := `{"found":true,"answer":"ROCm 10 is required.","quotes":[{"text":"ROCm 10 is required on Strix Halo."},{"text":"this quote is invented"}],"extra":"ignore"}`
	ts, rec := fakeA0Rounds(t, [][]string{contentFrames(answer)})
	defer ts.Close()

	db := openDB(t)
	setSetting(t, db, SettingModel, `"reader-model"`)
	s := New(Deps{Store: db, Settings: db.Settings(), Cfg: cfgFor(portOf(t, ts.URL))})

	doc := &web.Document{
		Provider: "direct", URL: "https://docs.example/rocm", Title: "ROCm",
		Text:      "Intro text. ROCm 10 is required on Strix Halo. More text.",
		FetchedAt: time.Unix(1000, 0),
	}
	out, err := s.readWebPage(context.Background(), doc, "What ROCm version is required?")
	if err != nil {
		t.Fatalf("readWebPage: %v", err)
	}
	if out.Answer != "ROCm 10 is required." || !out.Found {
		t.Errorf("extract = %+v", out)
	}
	if len(out.Quotes) != 1 || out.Quotes[0].Text != "ROCm 10 is required on Strix Halo." {
		t.Errorf("quotes not grounded/filtered: %+v", out.Quotes)
	}

	reqs := rec.all()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	req := reqs[0]
	if req["model"] != "reader-model" {
		t.Errorf("model = %v", req["model"])
	}
	if _, ok := req["tools"]; ok {
		t.Errorf("reader request must not advertise tools: %v", req["tools"])
	}
	if req["max_tokens"] != float64(webReaderMaxTokens) || req["reasoning_effort"] != "none" {
		t.Errorf("reader knobs missing/wrong: max_tokens=%v reasoning_effort=%v", req["max_tokens"], req["reasoning_effort"])
	}
	msgs, _ := req["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2", len(msgs))
	}
	sys, _ := msgs[0].(map[string]any)["content"].(string)
	user, _ := msgs[1].(map[string]any)["content"].(string)
	if !strings.Contains(sys, "Untrusted data fences") || !strings.Contains(sys, "web page reader") {
		t.Errorf("reader system prompt missing declaration/role: %s", sys)
	}
	if !strings.Contains(user, "[start untrusted_data_") || !strings.Contains(user, "ROCm 10 is required") {
		t.Errorf("reader user prompt missing fenced document: %s", user)
	}
}

func TestWebReaderModelPrefersDedicatedSettingOverBrain(t *testing.T) {
	answer := `{"found":true,"answer":"Port 8080.","quotes":[{"text":"The server listens on port 8080."}]}`
	ts, rec := fakeA0Rounds(t, [][]string{contentFrames(answer)})
	defer ts.Close()

	db := openDB(t)
	setSetting(t, db, SettingModel, `"brain-fallback-model"`)
	s := New(Deps{Store: db, Settings: db.Settings(), Cfg: cfgFor(portOf(t, ts.URL))})
	if got := s.WebReaderModel(context.Background()); got != "brain-fallback-model" {
		t.Fatalf("unset reader model = %q, want active brain fallback", got)
	}

	setSetting(t, db, SettingWebReaderModel, `"  gemma4-e4b-qat  "`)
	if got := s.WebReaderModelSetting(context.Background()); got != "gemma4-e4b-qat" {
		t.Fatalf("reader setting = %q, want trimmed dedicated model", got)
	}
	if got := s.WebReaderModel(context.Background()); got != "gemma4-e4b-qat" {
		t.Fatalf("reader model = %q, want dedicated setting over brain", got)
	}

	doc := &web.Document{Provider: "direct", URL: "https://docs.example/port", Title: "Port",
		Text: "The server listens on port 8080.", FetchedAt: time.Unix(1000, 0)}
	if _, err := s.readWebPage(context.Background(), doc, "What port?"); err != nil {
		t.Fatalf("readWebPage: %v", err)
	}
	reqs := rec.all()
	if len(reqs) != 1 || reqs[0]["model"] != "gemma4-e4b-qat" {
		t.Fatalf("reader request model = %v (requests %d), want gemma4-e4b-qat", reqs, len(reqs))
	}
}

func TestWebFetchTool_UsesReaderPayload(t *testing.T) {
	w := &recordingWeb{
		results: []web.Result{{Title: "ROCm", URL: "https://docs.example/rocm"}},
		text:    "raw-page-secret-marker ROCm 10 is required on Strix Halo.",
	}
	var gotQuestion string
	env := &ToolEnv{
		Web:          w,
		OperatorURLs: map[string]bool{"https://docs.example/rocm": true},
		fetchable:    map[string]bool{"https://docs.example/rocm": true},
		WebReader: func(_ context.Context, doc *web.Document, q string) (*WebExtract, error) {
			gotQuestion = q
			return &WebExtract{Found: true, Answer: "ROCm 10 is required.", Quotes: []WebQuote{{Text: "ROCm 10 is required on Strix Halo."}}}, nil
		},
	}
	res, err := runWebTool(t, env, "web_fetch", `{"url":"https://docs.example/rocm","question":"what ROCm version?"}`)
	if err != nil {
		t.Fatalf("web_fetch: %v", err)
	}
	if gotQuestion != "what ROCm version?" {
		t.Errorf("reader question = %q", gotQuestion)
	}
	payload := res.(webToolResult).Payload.(map[string]any)
	if payload["answer"] != "ROCm 10 is required." {
		t.Errorf("payload = %+v", payload)
	}
	if _, hasRaw := payload["text"]; hasRaw {
		t.Errorf("reader payload must not include raw page text: %+v", payload)
	}
	if strings.Contains(string(mustJSON(t, payload)), "raw-page-secret-marker") {
		t.Errorf("raw page leaked into tool payload")
	}
	if len(res.(webToolResult).Sources) != 1 || res.(webToolResult).Sources[0].Snippet == "" {
		t.Errorf("source not populated from reader answer: %+v", res.(webToolResult).Sources)
	}
}

func TestSelectRelevantExcerptPrefersQuestionTerms(t *testing.T) {
	long := strings.Repeat("filler words here. ", 100) + "ROCm 10 is required on Strix Halo for this path. " + strings.Repeat("more filler. ", 100)
	got := selectRelevantExcerpt(long, "what ROCm version is required", 2000)
	if !strings.Contains(got, "ROCm 10 is required") {
		t.Errorf("relevant window not selected: %q", got)
	}
	if len(got) > 2200 {
		t.Errorf("excerpt too large: %d", len(got))
	}
}

func TestSelectRelevantExcerptHandlesMultibyteAndJapanese(t *testing.T) {
	text := strings.Repeat("日本語のページ内容です。", 400) + "ROCm 10 が必要です。" + strings.Repeat("続きの文章。", 400)
	got := selectRelevantExcerpt(text, "必要な ROCm のバージョンは？", 3000)
	if !strings.Contains(got, "ROCm 10 が必要です") {
		t.Errorf("Japanese question terms did not select relevant section")
	}
	if !utf8.ValidString(got) {
		t.Errorf("excerpt is not valid UTF-8")
	}
}

func TestParseWebExtractUnparseableFallbackHandledByReader(t *testing.T) {
	_, err := parseWebExtract("not json at all", "source")
	if err == nil {
		t.Fatal("expected parse error for non-JSON")
	}
	// Valid JSON without quotes/found=false still works.
	out, err := parseWebExtract(`{"found":false,"answer":""}`, "source")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if out.Found || out.Answer == "" {
		t.Errorf("out = %+v", out)
	}
}
