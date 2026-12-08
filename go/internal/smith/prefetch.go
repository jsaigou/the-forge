// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// prefetch.go — run the check a question is plainly about BEFORE the model sees it, and put the result in its context.
//
// Why (2026-12-09): on a question like "is the GPU hung?" the brain's first move is always a run_check round; that is one extra model call (about two
// seconds on Qwen4) to fetch what smith could have fetched itself, and the brains that investigate by habit then keep investigating. The checks are
// idempotent in-process reads (checks.go), so running one early costs nothing and changes no state.
//
// Which checks: only those the question NAMES: a health entity mentioned in the text (the classifier's own entity table, so "gpu", "a0", "a2",
// "comfyui" and so on) or a check's id or display name. No cue words are needed here because this does not answer anything; it only supplies
// evidence. Only fast (quick-sweep) checks, at most prefetchMaxChecks.

const prefetchMaxChecks = 3

// prefetchCheckIDs returns the ids of the quick checks userText names, in a stable order, at most prefetchMaxChecks.
func (s *Smith) prefetchCheckIDs(ctx context.Context, userText string) []string {
	norm := normalizeClassifyText(userText)
	if norm == "" {
		return nil
	}
	fast := map[string]bool{}
	for _, c := range registry {
		if c.Fast && !c.ManualOnly {
			fast[c.ID] = true
		}
	}
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && fast[id] && !seen[id] && len(ids) < prefetchMaxChecks {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, ea := range s.knownEntities(ctx).health {
		if mentionsAlias(norm, ea.aliases) {
			add(entityCheck(ea.entity))
		}
	}
	for _, c := range registry {
		if mentionsAlias(norm, checkIDAliases(c.ID, c.Name)) {
			add(c.ID)
		}
	}
	return ids
}

// prefetchBlock runs the checks userText names and renders their results as a context block ("" when the question names none).
func (s *Smith) prefetchBlock(ctx context.Context, userText string) string {
	ids := s.prefetchCheckIDs(ctx, userText)
	if len(ids) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n== Fresh check results (run just now for this question) ==\n")
	for _, id := range ids {
		f := s.runOneCheck(ctx, id)
		ev, _ := json.Marshal(redactValue(f.Evidence))
		fmt.Fprintf(&b, "- [%s] %s: %s (evidence: %s)\n", f.Severity, f.CheckID, scrubSecretPatterns(f.Summary), string(ev))
	}
	b.WriteString("These are live results, as if you had called run_check yourself: cite them as check results. Call run_check only for a check not listed here.\n")
	return b.String()
}
