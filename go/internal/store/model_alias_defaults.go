// SPDX-License-Identifier: Apache-2.0

package store

import (
	"fmt"
	"math"
	"unicode/utf8"
)

// modelAliasRequestDefaults is the closed allowlist of request fields a
// ModelAlias may force onto routed requests. Content-bearing fields
// (messages, input, system, prompt, instructions, tools, tool_choice,
// response_format, chat_template_kwargs, ...) are deliberately excluded:
// alias defaults are sampling/routing knobs only, not a prompt-injection
// surface. Unexported so other packages cannot mutate the policy at runtime.
var modelAliasRequestDefaults = map[string]bool{
	"reasoning_effort":      true,
	"temperature":           true,
	"top_p":                 true,
	"top_k":                 true,
	"min_p":                 true,
	"max_tokens":            true,
	"max_completion_tokens": true,
	"presence_penalty":      true,
	"frequency_penalty":     true,
	"repetition_penalty":    true,
	"stop":                  true,
	"seed":                  true,
	"parallel_tool_calls":   true,
	"enable_thinking":       true,
}

func asNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	default:
		return 0, false
	}
}

func asInt(v any) (int64, bool) {
	if f, ok := asNumber(v); ok {
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
			return 0, false
		}
		if f < math.MinInt64 || f >= 9223372036854775808 {
			return 0, false
		}
		return int64(f), true
	}
	return 0, false
}

// validateModelAliasDefaultValue checks the type/range of one allowlisted
// request default. Returns "" when valid, otherwise a field message.
func validateModelAliasDefaultValue(k string, v any) string {
	number := func(min, max float64) bool {
		f, ok := asNumber(v)
		return ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= min && f <= max
	}
	integer := func(min, max int64) bool {
		n, ok := asInt(v)
		return ok && n >= min && n <= max
	}
	switch k {
	case "reasoning_effort":
		s, ok := v.(string)
		if !ok || (s != "none" && s != "low" && s != "medium" && s != "high") {
			return `must be one of "none", "low", "medium", "high"`
		}
	case "temperature":
		if !number(0, 2) {
			return "must be a number between 0 and 2"
		}
	case "top_p", "min_p":
		if !number(0, 1) {
			return "must be a number between 0 and 1"
		}
	case "top_k":
		if !integer(0, 1_000_000) {
			return "must be an integer between 0 and 1000000"
		}
	case "max_tokens", "max_completion_tokens":
		if !integer(1, 10_000_000) {
			return "must be an integer between 1 and 10000000"
		}
	case "presence_penalty", "frequency_penalty":
		if !number(-2, 2) {
			return "must be a number between -2 and 2"
		}
	case "repetition_penalty":
		if !number(0, 4) {
			return "must be a number between 0 and 4"
		}
	case "seed":
		if !integer(-9_007_199_254_740_991, 9_007_199_254_740_991) {
			return "must be an integer within the safe JSON integer range"
		}
	case "parallel_tool_calls", "enable_thinking":
		if _, ok := v.(bool); !ok {
			return "must be true or false"
		}
	case "stop":
		switch s := v.(type) {
		case string:
			if utf8.RuneCountInString(s) > 256 {
				return "must be at most 256 characters"
			}
		case []string:
			if len(s) > 32 {
				return "must contain at most 32 strings"
			}
			for _, str := range s {
				if utf8.RuneCountInString(str) > 256 {
					return "must be a string or an array of strings (at most 256 chars each)"
				}
			}
		case []any:
			if len(s) > 32 {
				return "must contain at most 32 strings"
			}
			for _, item := range s {
				str, ok := item.(string)
				if !ok || utf8.RuneCountInString(str) > 256 {
					return "must be a string or an array of strings (at most 256 chars each)"
				}
			}
		default:
			return "must be a string or an array of strings"
		}
	default:
		return "is not a supported request default"
	}
	return ""
}

// ValidateModelAliasRequestDefaults returns one validation message/code per
// disallowed or malformed key, keyed by "request_defaults.<key>" for the
// HTTP validation response. An empty map means valid.
func ValidateModelAliasRequestDefaults(defaults map[string]any) (fields, codes map[string]string) {
	fields, codes = map[string]string{}, map[string]string{}
	for k, v := range defaults {
		key := "request_defaults." + k
		if !modelAliasRequestDefaults[k] {
			fields[key] = fmt.Sprintf("%q is not an allowed request default; allowed fields are sampling/routing knobs only", k)
			codes[key] = "not_allowed"
			continue
		}
		if msg := validateModelAliasDefaultValue(k, v); msg != "" {
			fields[key] = fmt.Sprintf("%q %s", k, msg)
			codes[key] = "invalid_value"
		}
	}
	return fields, codes
}

// FilterModelAliasRequestDefaults strips any key outside the allowlist and
// any malformed value. Used at request time as defence in depth for legacy
// rows saved before validation existed; it never mutates the caller's map.
func FilterModelAliasRequestDefaults(defaults map[string]any) map[string]any {
	if len(defaults) == 0 {
		return defaults
	}
	out := make(map[string]any, len(defaults))
	for k, v := range defaults {
		if modelAliasRequestDefaults[k] && validateModelAliasDefaultValue(k, v) == "" {
			out[k] = v
		}
	}
	return out
}
