// SPDX-License-Identifier: Apache-2.0

package httpapi

import (
	"encoding/json"
	"net/http"
	"unicode/utf8"

	"github.com/jsaigou/the-forge/internal/guard"
)

// handleSmithGuard — POST /api/v1/smith/guard (operator). Deterministic
// screening/redaction endpoint shared with our LibreChat webfetch MCP. It
// returns only the redacted text plus metadata/advisory; never logs raw text.
func (s *Server) handleSmithGuard(w http.ResponseWriter, r *http.Request) {
	if !s.smithOK(w) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var body struct {
		Text     string `json:"text"`
		Source   string `json:"source"`
		MaxChars int    `json:"max_chars"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeValidationError(w, map[string]string{"body": err.Error()})
		return
	}
	if body.Text == "" {
		writeValidationErrorCodes(w, map[string]string{"text": "must not be empty"}, map[string]string{"text": "must_not_be_empty"})
		return
	}
	if body.MaxChars < 0 || body.MaxChars > 500_000 {
		writeValidationErrorCodes(w, map[string]string{"max_chars": "must be between 0 and 500000"}, map[string]string{"max_chars": "invalid_value"})
		return
	}
	a := guard.Screen(body.Text)
	text := a.RedactedText
	if body.MaxChars > 0 && len(text) > body.MaxChars {
		text = text[:body.MaxChars]
		for len(text) > 0 {
			r, size := utf8.DecodeLastRuneInString(text)
			if r != utf8.RuneError || size != 1 {
				break
			}
			text = text[:len(text)-1]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"risk":           a.Risk,
		"flags":          a.Flags,
		"annotations":    a.Annotations,
		"redacted":       a.Redacted,
		"redaction_tags": a.RedactionTags,
		"text":           text,
		"advisory":       guard.AdvisoryFor(a, "this web page content"),
		"latency_ms":     a.LatencyMS,
		"source":         body.Source,
	})
}
