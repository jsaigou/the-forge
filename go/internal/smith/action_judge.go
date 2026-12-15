// SPDX-License-Identifier: Apache-2.0

package smith

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/jsaigou/the-forge/internal/guard"
)

// ActionAssessment is advisory risk analysis computed for every Smith
// action. It never replaces human approval; the action card/API exposes it
// so an operator sees why an action is risky before approving.
type ActionAssessment struct {
	Risk           string   `json:"risk"`           // low | medium | high | critical
	Recommendation string   `json:"recommendation"` // approve | review | deny
	Confidence     float64  `json:"confidence"`
	Reasoning      string   `json:"reasoning"`
	Flags          []string `json:"flags,omitempty"`
	Evidence       []string `json:"evidence,omitempty"`
}

type actionRule struct {
	name     string
	flag     string
	risk     string
	rec      string
	conf     float64
	reason   string
	re       *regexp.Regexp
	kindOnly string
}

var actionHeuristicRules = []actionRule{
	{
		name: "critical-shell", flag: "destructive_command", risk: "critical", rec: "deny", conf: 0.9,
		reason: "action contains a destructive shell pattern (root wipe/format/raw-device write)",
		re:     regexp.MustCompile(`(?i)(\brm\s+(?:-[a-z]*(?:r[a-z]*f|f[a-z]*r)[a-z]*\s*|(?:-[a-z]+\s+){1,3}|--(?:recursive|force)(?:\s+--(?:recursive|force))?\s*)/(?:\s|$|["'}\\])|\brm\s+-rf\s+/\*|\bmkfs\b|\bdd\s+.*\bof=/dev/|\bwipefs\b)`),
	},
	{
		name: "download-exec", flag: "download_exec", risk: "critical", rec: "deny", conf: 0.85,
		reason: "action downloads remote content and pipes it directly to a shell",
		re:     regexp.MustCompile(`(?i)(curl|wget)\s+[^|\n]{1,200}\|\s*(ba)?sh\b`),
	},
	{
		name: "privileged-change", flag: "privileged_operation", risk: "high", rec: "review", conf: 0.8,
		reason: "action uses sudo/privileged system mutation",
		re:     regexp.MustCompile(`(?i)\bsudo\s+\S+`),
	},
	{
		name: "control-plane", flag: "control_plane_mutation", risk: "high", rec: "review", conf: 0.75,
		reason: "action changes persistent services/units/boot configuration",
		re:     regexp.MustCompile(`(?i)\b(systemctl\s+(?:enable|disable|start|stop|restart|mask)|crontab\s+-|grubby\b|grub2-mkconfig\b|update-grub\b|reboot\b)`),
	},
	{
		name: "delete-files", flag: "file_deletion", risk: "high", rec: "review", conf: 0.8,
		reason:   "action deletes files from the host",
		kindOnly: KindDeleteFiles,
	},
	{
		name: "self-evict", flag: "self_evicting", risk: "high", rec: "review", conf: 0.9,
		reason: "action may unload Smith's own brain/slot",
	},
	{
		name: "settings-change", flag: "settings_mutation", risk: "medium", rec: "review", conf: 0.7,
		reason:   "action changes a stored Smith setting",
		kindOnly: KindSettingsChange,
	},
	{
		name: "catalog-change", flag: "catalog_mutation", risk: "medium", rec: "review", conf: 0.7,
		reason:   "action creates/updates catalog rows",
		kindOnly: KindCatalogChange,
	},
	{
		name: "install-launcher", flag: "launcher_install", risk: "medium", rec: "review", conf: 0.7,
		reason:   "action installs an executable launcher file",
		kindOnly: KindInstallLauncher,
	},
	{
		name: "load-config", flag: "model_load", risk: "medium", rec: "review", conf: 0.65,
		reason:   "action loads/unloads a model slot",
		kindOnly: KindLoadConfig,
	},
	{
		name: "unload-slot", flag: "model_unload", risk: "high", rec: "review", conf: 0.75,
		reason:   "action unloads a model slot",
		kindOnly: KindUnloadSlot,
	},
	{
		name: "restart-unit", flag: "service_restart", risk: "high", rec: "review", conf: 0.75,
		reason:   "action restarts a Forge systemd unit",
		kindOnly: KindRestartForgeUnit,
	},
	{
		name: "procedure", flag: "procedure_run", risk: "high", rec: "review", conf: 0.75,
		reason:   "action runs a registered multi-step procedure",
		kindOnly: KindProcedure,
	},
}

// AssessAction computes the deterministic advisory assessment for an action.
// Pure function; malformed/unknown details fail toward review rather than
// approve. A later optional LLM judge may raise risk/add flags but must merge
// conservatively and never lower a deterministic finding.
func AssessAction(a *Action) ActionAssessment {
	if a == nil {
		return ActionAssessment{Risk: "high", Recommendation: "review", Confidence: 0.5, Reasoning: "missing action"}
	}
	text := strings.TrimSpace(a.Title + "\n" + string(a.Detail))
	// Screen the operator/model-visible action text as untrusted as well.
	g := guard.Screen(text)
	out := ActionAssessment{
		Risk:           "low",
		Recommendation: "review",
		Confidence:     0.6,
		Reasoning:      "no dangerous pattern matched; review details before approving",
		Flags:          append([]string{}, g.Flags...),
	}
	raise := func(risk, rec string, conf float64, reason string) {
		raised := riskOrder(risk) > riskOrder(out.Risk)
		if raised {
			out.Risk = risk
		}
		if recOrder(rec) > recOrder(out.Recommendation) {
			out.Recommendation = rec
		}
		if conf > out.Confidence {
			out.Confidence = conf
		}
		if reason != "" && raised {
			out.Reasoning = reason
		}
	}
	if !g.Clean() {
		out.Evidence = append(out.Evidence, "guard flags: "+strings.Join(g.Flags, ","))
		risk := "medium"
		if g.Risk == guard.RiskHigh {
			risk = "high"
		}
		raise(risk, "review", 0.75, "action text contains suspicious/injection-like or credential content; review carefully")
	}
	for _, r := range actionHeuristicRules {
		if r.kindOnly != "" && a.Kind != r.kindOnly {
			continue
		}
		if r.name == "self-evict" {
			if !a.SelfEvicting {
				continue
			}
		} else if r.kindOnly == "" && (r.re == nil || !r.re.MatchString(text)) {
			continue
		}
		out.Flags = appendUniqueString(out.Flags, r.flag)
		out.Evidence = append(out.Evidence, "rule: "+r.name)
		raise(r.risk, r.recommendationWithDefault(), r.conf, r.reason)
	}
	// High-risk action kinds with a clean shape stay review (never auto-approve).
	if a.Risk == RiskHigh {
		out.Risk = maxRiskString(out.Risk, "high")
		out.Recommendation = maxRecString(out.Recommendation, "review")
	}
	// A runbook is never executed by Smith; approval is acknowledgment.
	if a.Kind == KindRunbook {
		if out.Recommendation == "" {
			out.Recommendation = "review"
		}
		out.Reasoning += " (runbook is acknowledged manually, not executed by Smith)"
	}
	if out.Risk == "low" {
		out.Recommendation = "approve"
		out.Confidence = 0.65
	}
	// If detail is malformed JSON, fail toward review.
	if len(a.Detail) > 0 && !json.Valid(a.Detail) {
		if riskOrder("medium") > riskOrder(out.Risk) {
			out.Reasoning = "action detail is not valid JSON; review manually"
		}
		out.Risk = maxRiskString(out.Risk, "medium")
		out.Recommendation = maxRecString(out.Recommendation, "review")
		out.Flags = appendUniqueString(out.Flags, "malformed_detail")
	}
	return out
}

func (r actionRule) recommendationWithDefault() string {
	if r.rec != "" {
		return r.rec
	}
	return "review"
}

func riskOrder(r string) int {
	switch r {
	case "critical":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

func recOrder(r string) int {
	switch r {
	case "deny":
		return 3
	case "review":
		return 2
	case "approve":
		return 1
	default:
		return 0
	}
}

func maxRiskString(a, b string) string {
	if riskOrder(b) > riskOrder(a) {
		return b
	}
	return a
}

func maxRecString(a, b string) string {
	if recOrder(b) > recOrder(a) {
		return b
	}
	return a
}

func appendUniqueString(list []string, v string) []string {
	for _, x := range list {
		if x == v {
			return list
		}
	}
	return append(list, v)
}

// mergeActionAssessment conservatively merges a later (e.g. LLM) advisory
// with the deterministic assessment: max risk, max recommendation, union
// flags, never lowers.
func mergeActionAssessment(a, b ActionAssessment) ActionAssessment {
	out := a
	out.Risk = maxRiskString(a.Risk, b.Risk)
	out.Recommendation = maxRecString(a.Recommendation, b.Recommendation)
	if b.Confidence > out.Confidence {
		out.Confidence = b.Confidence
	}
	for _, f := range b.Flags {
		out.Flags = appendUniqueString(out.Flags, f)
	}
	for _, e := range b.Evidence {
		out.Evidence = appendUniqueString(out.Evidence, e)
	}
	if b.Reasoning != "" {
		out.Reasoning = out.Reasoning + "; " + b.Reasoning
	}
	return out
}
