import { useTranslation } from "react-i18next";
import type { SmithToolActivityEvent, SmithToolCallEvidence, SmithToolCallGuard } from "../../lib/types";

function guardRiskColor(risk: SmithToolCallGuard["risk"]): string {
  switch (risk) {
    case "high":
      return "var(--crit)";
    case "medium":
      return "var(--warn)";
    case "low":
      return "var(--cool)";
    default:
      return "var(--text-mute)";
  }
}

// GuardChips renders metadata-only screening/redaction findings for one tool
// call: merged risk, redaction marker, and flags. The title carries the
// framework's annotations (never raw content).
function GuardChips({ guard }: { guard: SmithToolCallGuard }) {
  const { t } = useTranslation("common");
  const riskColor = guardRiskColor(guard.risk);
  const title = [
    ...(guard.annotations ?? []),
    guard.latency_ms ? t("guard_chip.latency", { ms: guard.latency_ms }) : "",
  ].filter(Boolean).join(" · ");
  return (
    <span className="smith-guard-chips" title={title || undefined}>
      <span
        className="chip"
        style={{
          fontSize: 9,
          color: riskColor,
          borderColor: `color-mix(in srgb, ${riskColor} 40%, var(--border))`,
        }}
      >
        {t("guard_chip.risk", { risk: t(`guard_chip.risk_${guard.risk}`, { defaultValue: guard.risk }) })}
      </span>
      {guard.redacted && (
        <span
          className="chip"
          style={{
            fontSize: 9,
            color: "var(--warn)",
            borderColor: "color-mix(in srgb, var(--warn) 40%, var(--border))",
          }}
        >
          {t("guard_chip.redacted")}
        </span>
      )}
      {(guard.flags ?? []).map((flag) => (
        <span key={flag} className="chip smith-guard-flag">
          {t(`guard_chip.flag_${flag}`, { defaultValue: flag.replace(/_/g, " ") })}
        </span>
      ))}
    </span>
  );
}

// ToolCallCard — P7 (docs/v5-smith.md §9). Renders one persisted tool_call
// message's round of activity: a chip per call (name/ok-or-error/duration),
// expandable to the args + result summary. No fetches, no images — same
// CSP-clean posture as SourcesList.tsx, which this deliberately mirrors.
export function ToolCallCard({ evidence }: { evidence: SmithToolCallEvidence }) {
  const { t } = useTranslation("common");
  if (evidence.calls.length === 0) return null;
  return (
    <details className="smith-sources smith-toolcall">
      <summary>
        {t("tool_call_card.round_summary", { round: evidence.round, names: evidence.calls.map((c) => c.name).join(", ") })}
      </summary>
      <div className="smith-sources-list">
        {evidence.calls.map((c, i) => (
          <div className="smith-source-row" key={`${c.name}-${i}`}>
            <span
              className="chip"
              style={{
                fontSize: 9,
                color: c.ok ? "var(--ok)" : "var(--crit)",
                borderColor: `color-mix(in srgb, ${c.ok ? "var(--ok)" : "var(--crit)"} 40%, var(--border))`,
              }}
            >
              {c.ok ? t("tool_call_card.ok") : t("tool_call_card.error")}
            </span>
            <code style={{ fontSize: 11 }}>{c.name}</code>
            <span style={{ color: "var(--text-mute)", fontSize: 10.5 }}>{c.duration_ms}ms</span>
            {c.guard && <GuardChips guard={c.guard} />}
            <span style={{ color: "var(--text-mute)", fontSize: 10.5, flex: 1 }}>{c.error ?? c.summary}</span>
          </div>
        ))}
      </div>
    </details>
  );
}

// ToolActivityList — the LIVE equivalent while a turn is still streaming
// (useSmithToolActivity), rendered above the pending assistant bubble. A
// tool round is otherwise completely silent (the round gate withholds its
// content from smith:token until it commits to prose), so this is what
// keeps a 60s run_check from reading as a hang.
export function ToolActivityList({ events }: { events: SmithToolActivityEvent[] }) {
  if (events.length === 0) return null;
  // Collapse to the latest status per (round, name) — "started" then
  // "done"/"error" for the same call both arrive, only the latest matters.
  const latest = new Map<string, SmithToolActivityEvent>();
  for (const e of events) latest.set(`${e.round}:${e.name}`, e);
  return (
    <div className="smith-tool-activity">
      {[...latest.values()].map((e) => (
        <span key={`${e.round}:${e.name}`} className="chip" style={{ fontSize: 10 }}>
          {e.status === "started" ? "⋯" : e.status === "error" ? "✕" : "✓"} {e.name}
        </span>
      ))}
    </div>
  );
}
