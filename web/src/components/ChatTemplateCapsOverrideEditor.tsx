import { useTranslation } from "react-i18next";
import { capLabel, OVERRIDE_ONLY_KEYS } from "../lib/chatTemplateCaps";
import { InfoTip } from "./InfoTip";

// ChatTemplateCapsOverrideEditor (2026-09-14) — the missing control for
// store.Config.ChatTemplateCapsOverride (T1). Before this, the override was
// fully CRUD-capable on the backend (httpapi/catalog_configs.go's
// configBody, store.Config.EffectiveChatTemplateCaps) but had no edit
// surface anywhere in the app — a comment in ConfigEditView.tsx claiming it
// "has its own edit surface elsewhere" was false; grepping the repo found
// none. Without this, router/reasoning.go's `supports_enable_thinking`
// branch is unreachable in practice: nothing can ever set that key, so
// `reasoning_effort: none` silently does nothing on any build without
// native reasoning_effort support (confirmed live 2026-09-13: mainline
// build-vulkan, laguna-rocm715, poolside).
//
// Operates on raw chat_template_caps keys, not lib/chatTemplateCaps.ts's
// dedupedCapEntries() — that helper collapses two build eras' names for the
// same fact (supports_tool_calls/supports_tools) into one display row,
// which is right for a read-only card and wrong here: an override must
// target one real key store-side. Keys offered = every key this config has
// ever probed, union OVERRIDE_ONLY_KEYS (capabilities — currently just
// supports_enable_thinking — no probe could ever populate).
export type CapsOverride = Record<string, boolean> | undefined;

type OverrideState = "auto" | "on" | "off";

function stateOf(override: CapsOverride, key: string): OverrideState {
  if (!override || !(key in override)) return "auto";
  return override[key] ? "on" : "off";
}

export function ChatTemplateCapsOverrideEditor({
  probed,
  override,
  onChange,
}: {
  probed: Record<string, boolean>;
  override: CapsOverride;
  onChange: (next: CapsOverride) => void;
}) {
  const { t } = useTranslation("settings");
  // capLabel returns a translation key path for the capabilities it knows, and plain text for one it does not.
  const label = (key: string) => t(capLabel(key), { defaultValue: capLabel(key) });
  const keys = [...new Set([...Object.keys(probed), ...OVERRIDE_ONLY_KEYS])].sort((a, b) => label(a).localeCompare(label(b)));
  // Two build eras name one fact differently (supports_tool_calls / supports_tools) and an override targets one real key,
  // so rows that would read the same also show their key.
  const rowName = (key: string) => (keys.some((k) => k !== key && label(k) === label(key)) ? `${label(key)} (${key})` : label(key));

  function setState(key: string, state: OverrideState) {
    const next = { ...(override ?? {}) };
    if (state === "auto") {
      delete next[key];
    } else {
      next[key] = state === "on";
    }
    onChange(Object.keys(next).length > 0 ? next : undefined);
  }

  return (
    <div className="form-row" style={{ gridColumn: "1 / -1" }}>
      <span style={{ display: "flex", alignItems: "center", gap: 4 }}>
        {t("catalog.caps_editor.title")}
        <InfoTip text={t("catalog.caps_editor.help")} />
      </span>
      <div style={{ display: "flex", flexDirection: "column", gap: 6, marginTop: 4 }}>
        {keys.map((key) => {
          const probedVal = probed[key];
          return (
            <div key={key} style={{ display: "flex", alignItems: "center", gap: 8, fontSize: 11.5 }}>
              <span style={{ flex: 1 }}>{rowName(key)}</span>
              <span className="chip" style={{ fontSize: 10, opacity: probedVal === undefined ? 0.55 : 1 }}>
                {t("catalog.caps_editor.probe")}: {probedVal === undefined ? "—" : probedVal ? "✓" : "✗"}
              </span>
              <select value={stateOf(override, key)} onChange={(e) => setState(key, e.target.value as OverrideState)}>
                <option value="auto">{t("catalog.caps_editor.auto")}</option>
                <option value="on">{t("catalog.caps_editor.force_on")}</option>
                <option value="off">{t("catalog.caps_editor.force_off")}</option>
              </select>
            </div>
          );
        })}
      </div>
    </div>
  );
}
