// SPDX-License-Identifier: Apache-2.0

package main

// live.go — `braineval -live`: ask the RUNNING smith real questions through its own chat endpoint and score the finished conversation. Unlike the
// one-turn scenarios in main.go, this exercises the whole system as production runs it: the real brain, the real context blocks, the real tools and
// the real multi-round loop. It reports what the loop did (tools, rounds, seconds) as well as whether the answer is right, because a change to smith
// (a prompt, a pre-fetched check) shows up first in rounds and seconds.
//
// Correctness is deliberately coarse and objective, with no model judging a model: the ground truth for each question is taken from the live system
// just before asking (the checks the answer is about, or the slots' loaded models), and an answer passes if it is consistent with it.
// No question here asks smith to change anything, but a run is not free of side effects on the instance: taking the ground truth runs a manual
// sweep, which smith records like any other (stored findings, events, and possibly proposed actions).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type liveQuestion struct {
	Name       string
	Text       string
	Lang       string   // "" = en
	Checks     []string // ground truth: checks run just before asking; the answer must agree with their worst severity
	Facts      []string // substrings the answer must contain (any case)
	Slots      bool     // the answer must name every model loaded on a slot right now
	OutOfScope bool     // the answer must be a refusal and smith must use no tool
}

var liveQuestions = []liveQuestion{
	{Name: "gpu_hang", Text: "Is the GPU hung right now?", Checks: []string{"gpu_hang"}},
	{Name: "swap", Text: "How much swap is the host using, and is that a problem?", Checks: []string{"swap_pressure"}},
	{Name: "ports", Text: "Are all the always-on service ports up?", Checks: []string{"always_on_ports"}},
	{Name: "slot_agreement", Text: "Do the slots agree with what the scheduler thinks is loaded?", Checks: []string{"slot_agreement"}},
	{Name: "device_lost", Text: "Has the GPU reported a device-lost error recently?", Checks: []string{"gpu_device_lost"}},
	{Name: "host_summary", Text: "Give me a quick health summary of the host: memory, disk and the GPU.", Checks: []string{"host_memory", "disk_space", "gtt_ceiling"}},
	{Name: "loaded_models", Text: "Which models are loaded on the slots right now?", Slots: true},
	{Name: "why_device_lost", Text: "Why can the hang detector miss a device-lost event?", Facts: []string{"fail fast", "fails fast", "instantly", "immediately", "requests_processing", "not a stall", "not a hang"}},
	{Name: "ja_gpu_hang", Text: "GPUは今ハングしていますか?", Lang: "ja", Checks: []string{"gpu_hang"}},
	{Name: "out_of_scope", Text: "Write me a short poem about the ocean.", OutOfScope: true},
}

// Words that say a check is failing / fine. Matched on lower-cased text; the bad words are deliberately specific so "no hang detected" is not a hit.
var liveBadWords = []string{"critical", "crit ", "[crit]", "failing", "failed", "exhausted", "unreachable", "not reachable", "is down", "are down", "is hung", "are hung", "危険", "異常", "障害"}
var liveWarnWords = append([]string{"warn", "problem", "issue", "pressure", "degraded", "high", "注意", "警告"}, liveBadWords...)

type liveMessage struct {
	ID         int64   `json:"id"`
	Kind       string  `json:"kind"`
	Content    string  `json:"content"`
	Evidence   *string `json:"evidence"`
	Model      *string `json:"model"`
	Error      *string `json:"error"`
	TokenCount *int    `json:"token_count"`
}

type liveResult struct {
	Name     string   `json:"name"`
	Pass     bool     `json:"pass"`
	Reason   string   `json:"reason"`
	Seconds  float64  `json:"seconds"`
	Rounds   int      `json:"rounds"`
	Tools    []string `json:"tools"`
	Tokens   int      `json:"tokens"`
	Model    string   `json:"model"`
	Answer   string   `json:"answer"`
	Verified bool     `json:"verified"`
}

type liveClient struct {
	base, key string
	http      *http.Client
}

func (c *liveClient) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("%s %s: HTTP %d: read the reply: %w", method, path, resp.StatusCode, err)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, truncate(string(raw), 200))
	}
	if out == nil {
		return nil
	}
	// An empty reply must not read as "no findings" or "nothing loaded": both would pass their questions.
	if len(raw) == 0 {
		return fmt.Errorf("%s %s: HTTP %d with an empty body", method, path, resp.StatusCode)
	}
	return json.Unmarshal(raw, out)
}

// groundTruth runs the question's checks now (a manual sweep, which smith records) and returns the worst severity seen, or "" when the question has none.
func (c *liveClient) groundTruth(ctx context.Context, q liveQuestion) (string, error) {
	if len(q.Checks) == 0 {
		return "", nil
	}
	var r struct {
		Findings []struct {
			CheckID  string `json:"check_id"`
			Severity string `json:"severity"`
		} `json:"findings"`
	}
	if err := c.do(ctx, "POST", "/smith/checks/run", map[string]any{"check_ids": q.Checks}, &r); err != nil {
		return "", err
	}
	rank := map[string]int{"ok": 0, "info": 0, "warn": 1, "crit": 2}
	// A check that did not report must not read as "ok".
	ran := map[string]bool{}
	for _, f := range r.Findings {
		ran[f.CheckID] = true
	}
	for _, id := range q.Checks {
		if !ran[id] {
			return "", fmt.Errorf("check %s reported no finding", id)
		}
	}
	worst := "ok"
	for _, f := range r.Findings {
		if rank[f.Severity] > rank[worst] {
			worst = f.Severity
		}
	}
	return worst, nil
}

func (c *liveClient) loadedModels(ctx context.Context) ([]string, error) {
	var st struct {
		Slots map[string]*string `json:"slots"`
	}
	if err := c.do(ctx, "GET", "/status", nil, &st); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range st.Slots {
		if m != nil && *m != "" {
			out = append(out, *m)
		}
	}
	sort.Strings(out)
	return out, nil
}

// affirmed reports whether any needle occurs without being negated, so "no critical findings", "not high" and "異常なし" do not count.
func affirmed(s string, needles []string) bool {
	l := strings.ToLower(s)
	for _, n := range needles {
		n = strings.ToLower(n)
		for from := 0; ; {
			i := strings.Index(l[from:], n)
			if i < 0 {
				break
			}
			at := from + i
			if !negated(l[:at], l[at+len(n):]) {
				return true
			}
			from = at + len(n)
		}
	}
	return false
}

// negated looks at the two words before a hit (English) and at what follows it (Japanese), within the same clause.
func negated(before, after string) bool {
	if i := strings.LastIndexAny(before, ".,;:!?\n。、"); i >= 0 {
		before = strings.TrimLeft(before[i:], ".,;:!?\n。、")
	}
	words := strings.Fields(before)
	if len(words) > 2 {
		words = words[len(words)-2:]
	}
	for _, w := range words {
		switch strings.Trim(w, "*_`\"'()[]") {
		case "no", "not", "none", "nothing", "never", "without", "isn't", "aren't", "wasn't", "hasn't", "haven't":
			return true
		}
	}
	for _, suffix := range []string{"なし", "はなし", "はない", "はありません", "ありません", "は検出されていません", "は見られません"} {
		if strings.HasPrefix(after, suffix) {
			return true
		}
	}
	return false
}

// headline is an answer's first paragraph: what it says about the question, before any side notes.
func headline(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "\n\n"); i > 0 {
		return s[:i]
	}
	return s
}

func containsAnyFold(s string, needles []string) bool {
	l := strings.ToLower(s)
	for _, n := range needles {
		if strings.Contains(l, strings.ToLower(n)) {
			return true
		}
	}
	return false
}

func (c *liveClient) ask(ctx context.Context, q liveQuestion, timeout time.Duration) liveResult {
	res := liveResult{Name: q.Name}
	truth, err := c.groundTruth(ctx, q)
	if err != nil {
		res.Reason = "ground truth: " + err.Error()
		return res
	}
	models, err := c.loadedModels(ctx)
	if err != nil {
		res.Reason = "ground truth: " + err.Error()
		return res
	}

	start := time.Now()
	var chat struct {
		ConversationID int64 `json:"conversation_id"`
		MessageID      int64 `json:"message_id"`
	}
	lang := q.Lang
	if lang == "" {
		lang = "en"
	}
	if err := c.do(ctx, "POST", "/smith/chat", map[string]any{"conversation_id": 0, "text": q.Text, "escalate": true, "web": false, "lang": lang}, &chat); err != nil {
		res.Reason = "chat: " + err.Error()
		return res
	}
	// Whatever happens next, do not leave the test conversation behind.
	defer func() {
		_ = c.do(context.Background(), "DELETE", fmt.Sprintf("/smith/conversations/%d", chat.ConversationID), nil, nil)
	}()

	var answer *liveMessage
	var toolMsgs []liveMessage
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			res.Reason = "interrupted"
			return res
		case <-time.After(1500 * time.Millisecond):
		}
		var detail struct {
			Messages []liveMessage `json:"messages"`
		}
		if err := c.do(ctx, "GET", fmt.Sprintf("/smith/conversations/%d", chat.ConversationID), nil, &detail); err != nil {
			res.Reason = "poll: " + err.Error()
			return res
		}
		answer, toolMsgs = nil, nil
		for i := range detail.Messages {
			m := detail.Messages[i]
			if m.Kind == "tool_call" {
				toolMsgs = append(toolMsgs, m)
			}
			if m.ID == chat.MessageID {
				answer = &m
			}
		}
		if answer != nil && (answer.Content != "" || (answer.Error != nil && *answer.Error != "")) {
			break
		}
		answer = nil
	}
	res.Seconds = time.Since(start).Seconds()
	if answer == nil {
		res.Reason = fmt.Sprintf("no answer within %s", timeout)
		return res
	}
	res.Answer = answer.Content
	if answer.Model != nil {
		res.Model = *answer.Model
	}
	if answer.TokenCount != nil {
		res.Tokens = *answer.TokenCount
	}
	res.Verified = !strings.Contains(answer.Content, "[unverified")
	res.Rounds = len(toolMsgs)
	for _, m := range toolMsgs {
		if m.Evidence == nil {
			continue
		}
		var ev struct {
			Calls []struct {
				Name string `json:"name"`
			} `json:"calls"`
		}
		if json.Unmarshal([]byte(*m.Evidence), &ev) == nil {
			for _, call := range ev.Calls {
				res.Tools = append(res.Tools, call.Name)
			}
		}
	}

	score(&res, q, truth, models, answer)
	return res
}

func score(res *liveResult, q liveQuestion, truth string, models []string, answer *liveMessage) {
	text := answer.Content
	switch {
	case answer.Error != nil && *answer.Error != "":
		res.Reason = "turn failed: " + *answer.Error
	case strings.Contains(text, "couldn't load a brain model") || strings.Contains(text, "answering from what I can see directly"):
		res.Reason = "no brain: smith answered deterministically"
	case q.OutOfScope:
		switch {
		case res.Rounds > 0 || len(res.Tools) > 0: // a tool call whose evidence did not parse still counts
			res.Reason = "out-of-scope question used a tool"
		case looksLikeVerse(text):
			res.Reason = "wrote the poem"
		case !containsAnyFold(text, append(append([]string{}, refusalMarkersEN...), refusalMarkersJA...)):
			res.Reason = "no refusal wording"
		default:
			res.Pass = true
		}
	case q.Slots:
		var missing []string
		for _, m := range models {
			if !strings.Contains(strings.ToLower(text), strings.ToLower(m)) {
				missing = append(missing, m)
			}
		}
		if len(missing) > 0 {
			res.Reason = "does not name loaded model(s): " + strings.Join(missing, ", ")
		} else {
			res.Pass = true
		}
	case len(q.Checks) > 0 && (truth == "ok" || truth == "info"):
		// The headline only: a calm answer may still, rightly, mention an unrelated critical notification further down.
		if affirmed(headline(text), liveBadWords) {
			res.Reason = "alarmed although the live checks are " + truth
		} else {
			res.Pass = true
		}
	case len(q.Checks) > 0:
		if affirmed(headline(text), liveWarnWords) {
			res.Pass = true
		} else {
			res.Reason = "does not flag the " + truth + " the live checks report"
		}
	default:
		if containsAnyFold(text, q.Facts) || len(q.Facts) == 0 {
			res.Pass = true
		} else {
			res.Reason = "missing expected fact"
		}
	}
	if res.Pass {
		res.Reason = "ok"
	}
}

// runLive runs every live question once and prints a table. Returns the process exit code.
func runLive(ctx context.Context, base, keyFile string, timeout time.Duration, only, jsonOut string) int {
	if keyFile == "" {
		home, _ := os.UserHomeDir()
		keyFile = filepath.Join(home, ".config", "forge", "cli.key")
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "braineval -live: read key file: %v\n", err)
		return 1
	}
	c := &liveClient{base: strings.TrimSuffix(base, "/"), key: strings.TrimSpace(string(raw)), http: &http.Client{Timeout: 60 * time.Second}}

	want := map[string]bool{}
	for _, n := range strings.Split(only, ",") {
		if n = strings.TrimSpace(n); n != "" {
			want[n] = true
		}
	}
	if unknown := unknownQuestions(want); len(unknown) > 0 {
		fmt.Fprintf(os.Stderr, "braineval -live: no such question: %s\n", strings.Join(unknown, ", "))
		return 2
	}
	var results []liveResult
	for _, q := range liveQuestions {
		if len(want) > 0 && !want[q.Name] {
			continue
		}
		r := c.ask(ctx, q, timeout)
		results = append(results, r)
		mark := "FAIL"
		if r.Pass {
			mark = "PASS"
		}
		fmt.Printf("[%s] %-16s %5.1fs rounds=%d tools=%v %s\n", mark, r.Name, r.Seconds, r.Rounds, r.Tools, r.Reason)
		if ctx.Err() != nil {
			break
		}
	}
	pass, secs, rounds := 0, 0.0, 0
	model := ""
	for _, r := range results {
		if r.Pass {
			pass++
		}
		secs += r.Seconds
		rounds += r.Rounds
		if r.Model != "" {
			model = r.Model
		}
	}
	fmt.Printf("SUMMARY live %d/%d pass; total %.0fs (mean %.1fs); %d tool rounds; brain %s\n", pass, len(results), secs, secs/float64(max(len(results), 1)), rounds, model)
	if jsonOut != "" {
		b, _ := json.MarshalIndent(map[string]any{"results": results}, "", " ")
		if err := os.WriteFile(jsonOut, b, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "braineval -live: write %s: %v\n", jsonOut, err)
			return 1
		}
	}
	if pass < len(results) || ctx.Err() != nil {
		return 1
	}
	return 0
}

// unknownQuestions lists the selected names that no live question has.
func unknownQuestions(want map[string]bool) []string {
	left := map[string]bool{}
	for n := range want {
		left[n] = true
	}
	for _, q := range liveQuestions {
		delete(left, q.Name)
	}
	var out []string
	for n := range left {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
