// CatalogPanel.tsx — Sprint MODEL CATALOG Phase 5 (docs/v5-modes-config-editable.md §Phase 5).
// Settings → Catalog tab: CRUD UI for Configs, Offerings, Benchmarks, Notes,
// Services, Models, Variants, and Artifacts. Replaces the read-only Modes view.
//
// All mutating routes are requireRole(admin) + requireAssurance(page.settings)
// on the backend; non-admin viewers see a read-only render and the forms are
// hidden. The InvalidateConfig hook fires after every mutation so the
// merged-config seam picks up changes immediately.

import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import type { CapsOverride } from "./ChatTemplateCapsOverrideEditor";
import { ChatTemplateCapsOverrideEditor } from "./ChatTemplateCapsOverrideEditor";
import { countryFlag, formatCurrencyPrecise, formatGB } from "../lib/format";
import { toConfigWritePayload, type ConfigWritePayload } from "../lib/configPayload";
import { familyInheritedIcon, modelInheritedIcon } from "../lib/iconInheritance";
import { preferredOfferingIds } from "../lib/offeringPreference";
import { providerIconSlug } from "../lib/providerPresets";
import { kindRequiresMmproj } from "../lib/runtime";
import { useErrorState } from "../lib/useErrorState";
import { subjectLabel } from "./catalog/BenchmarkForm";
import { BuildsFilesSection } from "./catalog/BuildsFilesSection";
import { OfferingForm, useCatalogProviders } from "./catalog/OfferingForm";
import { RemovalDialog } from "./RemovalDialog";
import { ConfirmButton } from "./ConfirmButton";
import { Icon } from "./Icon";
import { IconPicker } from "./IconPicker";
import { SaveButton } from "./SaveButton";
import {
  useCatalogArtifacts,
  useCatalogBuilds,
  useCatalogConfigs,
  useCatalogEngines,
  useCatalogFamilies,
  useCatalogFormats,
  useCatalogGenealogies,
  useCatalogModels,
  useCatalogNotes,
  useCatalogOfferings,
  useCatalogCapabilityTiers,
  useCatalogQuantizations,
  useCatalogServices,
  useCatalogVariants,
  useCreateCatalogConfig,
  useCreateCatalogFamily,
  useCreateCatalogGenealogy,
  useCreateCatalogModel,
  useCreateCatalogNote,
  useCreateCatalogOffering,
  useCreateCatalogService,
  useCreateCatalogVariant,
  useDeleteCatalogFamily,
  useDeleteCatalogGenealogy,
  useDeleteCatalogNote,
  useDeleteCatalogOffering,
  useDeleteCatalogService,
  useDeleteCatalogVariant,
  useModelFiles,
  useUpdateCatalogConfig,
  useUpdateCatalogFamily,
  useUpdateCatalogGenealogy,
  useUpdateCatalogModel,
  useUpdateCatalogOffering,
  useUpdateCatalogService,
  useUploadConfigIcon,
  useUploadFamilyIcon,
  useUploadGenealogyIcon,
  useUploadModelIcon,
} from "../lib/queries";
import type {
  CatalogArtifact,
  CatalogBuild,
  CatalogConfig,
  CatalogEngine,
  CatalogFamily,
  CatalogGenealogy,
  CatalogModel,
  CatalogModelFile,
  CatalogOffering,
  CatalogCapabilityTier,
  CatalogService,
  CatalogVariant,
} from "../lib/types";

export type SubTab = "configs" | "offerings" | "models" | "taxonomy" | "notes" | "services" | "builds";

// Labels come from the "settings" translation namespace (catalog.tabs.<key>),
// built inside CatalogPanel where useTranslation is available.
const SUB_TAB_KEYS: SubTab[] = ["configs", "offerings", "models", "taxonomy", "notes", "services", "builds"];
// Sprint I: genealogy/family editing — the backend has had full CRUD for
// both since 2026-07-29, this is the frontend that was never built.
// Sprint 12 (was H) Phase 5: Benchmarks and Profiling promoted to their
// own top-level Settings sections — both were buried two levels deep
// here before. Phase 8 (pre-release feedback sprint) then merged the two
// into one section (settings/panels/Benchmarks.tsx): BenchmarksSection
// and BenchmarkForm both moved out of this file entirely (the latter to
// components/catalog/BenchmarkForm.tsx), and the standalone
// components/ProfilingPanel.tsx was deleted — see Benchmarks.tsx's
// header comment for why.

// tab/onTabChange make this a controlled/uncontrolled hybrid (Sprint 12
// Phase 5): Settings.tsx passes an initial tab when redirecting a stale
// deep link (the two retired sub-tabs above) or deep-linking into a
// specific catalog area, and is notified of in-panel tab switches so the
// URL's anchor half can track them. Internal-click behavior is unchanged
// when neither prop is passed (every other consumer, and this component's
// own history before this phase).
export function CatalogPanel({ canAdmin, tab: propTab, onTabChange }: { canAdmin: boolean; tab?: SubTab; onTabChange?: (tab: SubTab) => void }) {
  const { t } = useTranslation("settings");
  const [internalTab, setInternalTab] = useState<SubTab>(propTab ?? "configs");
  const tab = propTab ?? internalTab;

  useEffect(() => {
    if (propTab && propTab !== internalTab) setInternalTab(propTab);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [propTab]);

  function selectTab(t: SubTab) {
    setInternalTab(t);
    onTabChange?.(t);
  }

  return (
    <>
      <div className="eyebrow">{t("catalog.title")}</div>
      <div className="card">
        <div style={{ fontSize: 12, color: "var(--text-dim)", marginBottom: 12, lineHeight: 1.55 }}>
          {t("catalog.intro")}
        </div>
        <div className="tabs" style={{ marginBottom: 14, display: "inline-flex" }}>
          {SUB_TAB_KEYS.map((key) => (
            <button
              key={key}
              className={`tab ${tab === key ? "active" : ""}`}
              onClick={() => selectTab(key)}
            >
              {t(`catalog.tabs.${key}`)}
            </button>
          ))}
        </div>

        {tab === "configs" && <ConfigsSection canAdmin={canAdmin} />}
        {tab === "offerings" && <OfferingsSection canAdmin={canAdmin} />}
        {tab === "models" && <ModelsSection canAdmin={canAdmin} />}
        {tab === "taxonomy" && <TaxonomySection canAdmin={canAdmin} />}
        {tab === "notes" && <NotesSection canAdmin={canAdmin} />}
        {tab === "services" && <ServicesSection canAdmin={canAdmin} />}
        {tab === "builds" && <BuildsFilesSection canAdmin={canAdmin} />}
      </div>
    </>
  );
}

// ── Helpers ──────────────────────────────────────────────────────────────────

// useErrorState moved to lib/useErrorState.ts (Sprint 12 Phase 0) so other
// settings sections can share it.

function extraArgsToText(args: string[]): string {
  return args.join("\n");
}

function extraArgsFromText(text: string): string[] {
  return text
    .split("\n")
    .map((s) => s.trim())
    .filter((s) => s.length > 0);
}

// ── Configs ──────────────────────────────────────────────────────────────────

function ConfigsSection({ canAdmin }: { canAdmin: boolean }) {
  const { t } = useTranslation("settings");
  const configs = useCatalogConfigs();
  const variants = useCatalogVariants();
  const artifacts = useCatalogArtifacts();
  const engines = useCatalogEngines();
  const builds = useCatalogBuilds();
  const models = useCatalogModels();
  const families = useCatalogFamilies();
  const genealogies = useCatalogGenealogies();
  const capabilityTiers = useCatalogCapabilityTiers();
  const modelFiles = useModelFiles();
  const create = useCreateCatalogConfig();
  const update = useUpdateCatalogConfig();
  const uploadIcon = useUploadConfigIcon();

  const [removing, setRemoving] = useState<number | null>(null);
  const [editing, setEditing] = useState<number | "new" | null>(null);
  const [showFiles, setShowFiles] = useState(false);
  const { error, showError, clearError } = useErrorState();

  const list = configs.data ?? [];
  const variantList = variants.data ?? [];
  const artifactList = artifacts.data ?? [];
  const engineList = engines.data ?? [];
  const buildList = builds.data ?? [];
  const modelList = models.data ?? [];
  const familyList = families.data ?? [];
  const genealogyList = genealogies.data ?? [];
  const capabilityTierList = capabilityTiers.data ?? [];

  const editingConfig = editing === "new" ? null : list.find((c) => c.id === editing);

  function handleSubmit(draft: ConfigWritePayload, id?: number) {
    clearError();
    // Sprint K: delayed close so SaveButton's flash has time to paint.
    if (id) {
      update.mutate({ id, c: draft }, {
        onSuccess: () => setTimeout(() => setEditing(null), 700),
        onError: showError,
      });
    } else {
      create.mutate(draft, {
        onSuccess: () => setTimeout(() => setEditing(null), 700),
        onError: showError,
      });
    }
  }

  function handleIconUpload(id: number, file: File, dark = false) {
    uploadIcon.mutate({ id, file, dark }, { onError: showError });
  }
  // Same full-replace shape as ModelsSection's handleIconSelect/Clear —
  // UpdateConfig requires every field, so round-trip the existing config
  // (the same pattern ConfigEditView's submit() already follows for
  // parallel/fingerprint) with only logo/logo_dark changed.
  // id/chat_template_caps/chat_template_caps_probed_at are stripped before
  // the body — configBody's decode rejects unknown fields
  // (DisallowUnknownFields), so a body carrying any of the three 400s as
  // "unknown field" (found live 2026-09-14; see lib/configPayload.ts's doc
  // comment for why the type alone can't catch this at a spread site; same
  // id fix as Routing.tsx's submitPatch).
  function handleIconSelect(id: number, c: CatalogConfig, slug: string, dark = false) {
    update.mutate({ id, c: toConfigWritePayload(c, dark ? { logo_dark: slug } : { logo: slug }) }, { onError: showError });
  }
  function handleIconClear(id: number, c: CatalogConfig, dark = false) {
    update.mutate({ id, c: toConfigWritePayload(c, dark ? { logo_dark: "" } : { logo: "" }) }, { onError: showError });
  }

  if (configs.isError) {
    return <div className="empty-note">{t("catalog.catalog_unavailable")}</div>;
  }

  return (
    <>
      {error && <div className="error-note cat-mb3">{error}</div>}

      {editing !== null ? (
        <ConfigForm
          key={editingConfig?.id ?? "new"}
          existing={editingConfig ?? undefined}
          variants={variantList}
          artifacts={artifactList}
          engines={engineList}
          builds={buildList}
          models={modelList}
          families={familyList}
          genealogies={genealogyList}
          capabilityTiers={capabilityTierList}
          modelFiles={modelFiles.data ?? []}
          showFiles={showFiles}
          onToggleFiles={() => setShowFiles(!showFiles)}
          onSubmit={handleSubmit}
          onCancel={() => { setEditing(null); clearError(); }}
          pending={create.isPending || update.isPending}
          isError={!!error}
          onIconUpload={handleIconUpload}
          onIconSelect={handleIconSelect}
          onIconClear={handleIconClear}
        />
      ) : (
        <>
          <div style={{ color: "var(--text-mute)", fontSize: 10.5, textTransform: "uppercase", letterSpacing: ".06em", padding: "8px 0 4px" }}>
            {t("catalog.configs.count", { count: list.length })}
          </div>
          {list.length === 0 && <div className="empty-note">{t("catalog.configs.empty")}</div>}
          {list.map((c) => {
            const v = variantList.find((v) => v.id === c.variant_id);
            const m = v ? modelList.find((m) => m.id === v.model_id) : undefined;
            return (
              <div className="qrow" key={c.id} style={{ flexDirection: "column", alignItems: "stretch", gap: 4 }}>
                <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
                  <span style={{ fontFamily: "var(--mono)", fontSize: 12.5 }}>
                    {m?.logo && <Icon slug={m.logo} name={m.name} />}
                    {c.name}
                  </span>
                  {c.is_default && <span className="chip">default</span>}
                  <span className="chip" style={{ color: c.status === "verified" ? "var(--ok)" : "var(--text-mute)" }}>
                    {c.status}
                  </span>
                  <span className="chip">{c.visibility}</span>
                  {canAdmin && (
                    <div className="actions cat-ml-auto-row">
                      <button className="btn cat-chip-btn" onClick={() => { setEditing(c.id); clearError(); }}>{t("catalog.configs.edit")}</button>
                      <button className="btn cat-chip-btn" onClick={() => { setRemoving(c.id); clearError(); }}>{t("common:removal.open_config")}</button>
                    </div>
                  )}
                </div>
                <div style={{ fontSize: 11, color: "var(--text-dim)", fontFamily: "var(--mono)" }}>
                  {m ? `${m.name} / ` : ""}{v?.name ?? `#${c.variant_id}`}
                  {" · "}n_ctx {c.n_ctx.toLocaleString()}
                  {c.extra_args.length > 0 && <span className="cat-mute">{" · "}{c.extra_args.join(" ")}</span>}
                </div>
              </div>
            );
          })}
          {canAdmin && (
            <button className="btn cat-mt3" onClick={() => { setEditing("new"); clearError(); setShowFiles(false); }}>
              {t("catalog.configs.new_button")}
            </button>
          )}
        </>
      )}
      {removing !== null && <RemovalDialog kind="config" id={removing} onClose={() => setRemoving(null)} />}
    </>
  );
}

// Exported (Console usability pass #3, 2026-07-30): the config gallery's
// Edit button reuses this verbatim rather than duplicating a second form
// for the same fields — see ConfigEditModal.tsx.
export function ConfigForm({
  existing,
  variants,
  artifacts,
  engines,
  builds,
  models,
  families,
  genealogies,
  capabilityTiers,
  modelFiles,
  showFiles,
  onToggleFiles,
  onSubmit,
  onCancel,
  pending,
  isError = false,
  onIconUpload,
  onIconSelect,
  onIconClear,
}: {
  existing?: CatalogConfig;
  variants: CatalogVariant[];
  artifacts: CatalogArtifact[];
  engines: CatalogEngine[];
  builds: CatalogBuild[];
  models: CatalogModel[];
  families: CatalogFamily[];
  genealogies: CatalogGenealogy[];
  // Capability-tier substitution (Sprint P1, 2026-09-13) — see
  // CatalogCapabilityTier's doc comment.
  capabilityTiers: CatalogCapabilityTier[];
  modelFiles: CatalogModelFile[];
  showFiles: boolean;
  onToggleFiles: () => void;
  onSubmit: (draft: ConfigWritePayload, id?: number) => void;
  onCancel: () => void;
  pending: boolean;
  isError?: boolean;
  // Icon controls are optional — the config gallery's other ConfigForm
  // caller (if any) may not wire icon mutations; Sprint I's own caller
  // (ConfigsSection) always does.
  onIconUpload?: (id: number, file: File, dark?: boolean) => void;
  onIconSelect?: (id: number, c: CatalogConfig, slug: string, dark?: boolean) => void;
  onIconClear?: (id: number, c: CatalogConfig, dark?: boolean) => void;
}) {
  const { t } = useTranslation("settings");
  const [name, setName] = useState(existing?.name ?? "");
  const [variantId, setVariantId] = useState(existing?.variant_id ?? 0);
  const [weightArtifactId, setWeightArtifactId] = useState(existing?.weight_artifact_id ?? 0);
  const [engineId, setEngineId] = useState(existing?.engine_id ?? 0);
  const [buildId, setBuildId] = useState(existing?.build_id ?? 0);
  const [mmprojArtifactId, setMmprojArtifactId] = useState(existing?.mmproj_artifact_id ?? 0);
  const [nCtx, setNCtx] = useState(existing?.n_ctx ?? 0);
  const [extraArgsText, setExtraArgsText] = useState(existing ? extraArgsToText(existing.extra_args) : "");
  const [status, setStatus] = useState(existing?.status ?? "unverified");
  const [visibility, setVisibility] = useState(existing?.visibility ?? "visible");
  const [isDefault, setIsDefault] = useState(existing?.is_default ?? false);
  // Sprint J1: existing.modalities is undefined when the config has no
  // override (server omits the field via `omitzero` — see
  // configJSON.Modalities's doc comment) and an array (even []) when it
  // does. Default to inherit unless an override already exists.
  const [modalitiesMode, setModalitiesMode] = useState<"inherit" | "override">(
    existing?.modalities !== undefined ? "override" : "inherit",
  );
  const [overrideVision, setOverrideVision] = useState(existing?.modalities?.includes("vision") ?? false);
  const [overrideAudio, setOverrideAudio] = useState(existing?.modalities?.includes("audio") ?? false);
  const [overrideVideo, setOverrideVideo] = useState(existing?.modalities?.includes("video") ?? false);
  // ADR-0021: the OUTPUT override mirrors the input one — undefined from the
  // server = derive; an array = override. Unlike input, "text" is a real toggle
  // here (a decision model produces no text).
  const [outputsMode, setOutputsMode] = useState<"inherit" | "override">(
    existing?.output_modalities !== undefined ? "override" : "inherit",
  );
  const [overrideOutText, setOverrideOutText] = useState(existing?.output_modalities?.includes("text") ?? true);
  const [overrideOutSpeech, setOverrideOutSpeech] = useState(existing?.output_modalities?.includes("audio") ?? false);
  const [overrideOutDecisions, setOverrideOutDecisions] = useState(existing?.output_modalities?.includes("decisions") ?? false);
  const [capabilityTierId, setCapabilityTierId] = useState(existing?.capability_tier_id ?? 0);
  const [capabilityRank, setCapabilityRank] = useState(existing?.capability_rank ?? 0);
  const [reasoningEffortDefault, setReasoningEffortDefault] = useState(existing?.reasoning_effort_default ?? "");
  const [capsOverride, setCapsOverride] = useState<CapsOverride>(existing?.chat_template_caps_override);

  const variant = variants.find((v) => v.id === variantId);
  const weightArtifacts = artifacts.filter((a) => a.variant_id === variantId && a.artifact_type === "weight");
  const mmprojArtifacts = artifacts.filter((a) => a.artifact_type === "mmproj");
  const engineBuilds = builds.filter((b) => b.engine_id === engineId);
  // Client-side mirror of registry.resolveModalities' derive branch (server
  // is still the source of truth on save) — lets the inherit-mode hint show
  // what this config would actually get without waiting on a round-trip.
  // enginekind.Spec.RequiresMMProj is the server rule (mirrored in
  // lib/runtime.ts): Radiance and vLLM carry their encoders inside the model,
  // so a missing mmproj must not narrow the hint to text.
  const model = variant ? models.find((m) => m.id === variant.model_id) : undefined;
  const engineKind = engines.find((e) => e.id === engineId)?.kind;
  const requiresMmproj = kindRequiresMmproj(engineKind);
  const noProjector = requiresMmproj && mmprojArtifactId === 0;
  // store.ResolveModalitiesForEngine always leads with "text" and drops a
  // duplicate; models with [] (API-created rows without the column default)
  // still resolve as ["text"] on the server.
  const modelModalities = model?.modalities ?? [];
  const derivedModalities = noProjector
    ? ["text"]
    : // "video" is not inherited by a projector engine.
      ["text", ...modelModalities.filter((m) => m !== "text" && !(requiresMmproj && m === "video"))];
  // Client-side mirror of store.ResolveOutputModalities' derive branch: the
  // model's outputs, minus "audio" when the engine needs a projector and none
  // is linked (never empty).
  const derivedOutputs = (() => {
    const outs = (model?.output_modalities?.length ? model.output_modalities : ["text"]).filter(
      (m) => !(m === "audio" && noProjector),
    );
    return outs.length ? outs : ["text"];
  })();
  const outputsGapNoMmproj = noProjector && !!model && model.output_modalities?.includes("audio");

  function submit() {
    const payload: ConfigWritePayload = {
      name,
      variant_id: variantId,
      weight_artifact_id: weightArtifactId,
      engine_id: engineId,
      build_id: buildId,
      mmproj_artifact_id: mmprojArtifactId,
      n_ctx: nCtx,
      extra_args: extraArgsFromText(extraArgsText),
      status,
      visibility,
      is_default: isDefault,
      // Carried through unchanged — same reasoning as ModelForm's submit()
      // above (Sprint I; UpdateConfig is full-replace).
      fingerprint: existing?.fingerprint ?? "",
      logo: existing?.logo ?? "",
      logo_dark: existing?.logo_dark ?? "",
      modalities:
        modalitiesMode === "override"
          ? ["text", ...(overrideVision ? ["vision"] : []), ...(overrideAudio ? ["audio"] : []), ...(overrideVideo ? ["video"] : [])]
          : undefined,
      // Derive mode OMITS the key (undefined drops out of JSON), which on this
      // full-replace PUT puts the config back in derive mode — never a stale override.
      output_modalities:
        outputsMode === "override"
          ? [...(overrideOutText ? ["text"] : []), ...(overrideOutSpeech ? ["audio"] : []), ...(overrideOutDecisions ? ["decisions"] : [])]
          : undefined,
      capability_tier_id: capabilityTierId,
      capability_rank: capabilityRank,
      chat_template_caps_override: capsOverride,
      reasoning_effort_default: reasoningEffortDefault,
    };
    onSubmit(payload, existing?.id);
  }

  return (
    <div className="form-grid cat-mt1">
      <label className="form-row">{t("catalog.config_form.name_label")}
        <input value={name} placeholder="qwen36" onChange={(e) => setName(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.config_form.variant_label")}
        <select value={variantId} onChange={(e) => { const v = Number(e.target.value); setVariantId(v); setWeightArtifactId(0); }}>
          <option value={0}>{t("catalog.config_form.select_ellipsis")}</option>
          {variants.map((v) => {
            const m = models.find((m) => m.id === v.model_id);
            return (
              <option key={v.id} value={v.id}>
                {m ? `${m.name} / ` : ""}{v.name}
              </option>
            );
          })}
        </select>
      </label>
      <label className="form-row">{t("catalog.config_form.weight_artifact_label")}
        <div style={{ display: "flex", gap: 6 }}>
          <select value={weightArtifactId} onChange={(e) => setWeightArtifactId(Number(e.target.value))} style={{ flex: 1 }}>
            <option value={0}>{t("catalog.config_form.select_ellipsis")}</option>
            {weightArtifacts.map((a) => (
              <option key={a.id} value={a.id}>
                {a.file_path}{a.shard_set_id ? t("catalog.config_form.shard_set_suffix") : ""}
              </option>
            ))}
            {weightArtifacts.length === 0 && variant && (
              <option value={0} disabled>{t("catalog.config_form.no_weight_artifacts")}</option>
            )}
          </select>
          <button className="btn" style={{ fontSize: 11, padding: "4px 8px", whiteSpace: "nowrap" }} onClick={onToggleFiles}>
            {showFiles ? t("catalog.config_form.hide_files") : t("catalog.config_form.browse_files")}
          </button>
        </div>
      </label>
      <label className="form-row">{t("catalog.config_form.engine_label")}
        <select value={engineId} onChange={(e) => { const v = Number(e.target.value); setEngineId(v); setBuildId(0); }}>
          <option value={0}>{t("catalog.config_form.select_ellipsis")}</option>
          {engines.map((e) => <option key={e.id} value={e.id}>{e.name}</option>)}
        </select>
      </label>
      <label className="form-row">{t("catalog.config_form.build_label")}
        <select value={buildId} onChange={(e) => setBuildId(Number(e.target.value))}>
          <option value={0}>{t("catalog.config_form.none_option")}</option>
          {engineBuilds.map((b) => <option key={b.id} value={b.id}>{b.name}</option>)}
        </select>
      </label>
      <label className="form-row">{t("catalog.config_form.mmproj_label")}
        <select value={mmprojArtifactId} onChange={(e) => setMmprojArtifactId(Number(e.target.value))}>
          <option value={0}>{t("catalog.config_form.none_option")}</option>
          {mmprojArtifacts.map((a) => (
            <option key={a.id} value={a.id}>{a.file_path}</option>
          ))}
        </select>
      </label>
      <div className="form-row cat-span">
        {t("catalog.config_form.modalities_label")}
        <div className="cat-wrap-row">
          <select value={modalitiesMode} onChange={(e) => setModalitiesMode(e.target.value as "inherit" | "override")}>
            <option value="inherit">{t("catalog.config_form.inherit_from_model")}</option>
            <option value="override">{t("catalog.config_form.override")}</option>
          </select>
          {modalitiesMode === "inherit" ? (
            <span className="chip cat-dim70">
              {t("catalog.config_form.inherited_prefix", { modalities: derivedModalities.join(", ") })}
              {noProjector && model && model.modalities.some((m) => m !== "text") ? t("catalog.config_form.no_mmproj_suffix") : ""}
            </span>
          ) : (
            <>
              <span className="chip cat-dim60">{t("catalog.config_form.text_always")}</span>
              <label className="cat-inline-row">
                <input type="checkbox" checked={overrideVision} onChange={(e) => { setOverrideVision(e.target.checked); if (!e.target.checked) setOverrideVideo(false); }} />
                {t("catalog.config_form.vision")}
              </label>
              <label className="cat-inline-row">
                <input type="checkbox" checked={overrideAudio} onChange={(e) => setOverrideAudio(e.target.checked)} />
                {t("catalog.config_form.audio")}
              </label>
              <label className="cat-inline-row">
                <input type="checkbox" checked={overrideVideo} onChange={(e) => { setOverrideVideo(e.target.checked); if (e.target.checked) setOverrideVision(true); }} />
                {t("catalog.config_form.video")}
              </label>
            </>
          )}
        </div>
      </div>
      <div className="form-row cat-span">
        {t("catalog.config_form.outputs_label")}
        <div className="cat-wrap-row">
          <select value={outputsMode} onChange={(e) => setOutputsMode(e.target.value as "inherit" | "override")}>
            <option value="inherit">{t("catalog.config_form.inherit_from_model")}</option>
            <option value="override">{t("catalog.config_form.override")}</option>
          </select>
          {outputsMode === "inherit" ? (
            <span className="chip cat-dim70">
              {t("catalog.config_form.inherited_prefix", { modalities: derivedOutputs.join(", ") })}
              {outputsGapNoMmproj ? t("catalog.config_form.no_mmproj_suffix") : ""}
            </span>
          ) : (
            <>
              <label className="cat-inline-row">
                <input type="checkbox" checked={overrideOutText} disabled={overrideOutText && !overrideOutSpeech && !overrideOutDecisions} onChange={(e) => setOverrideOutText(e.target.checked)} />
                {t("catalog.config_form.output_text")}
              </label>
              <label className="cat-inline-row">
                <input type="checkbox" checked={overrideOutSpeech} disabled={overrideOutSpeech && !overrideOutText && !overrideOutDecisions} onChange={(e) => setOverrideOutSpeech(e.target.checked)} />
                {t("catalog.config_form.output_speech")}
              </label>
              <label className="cat-inline-row">
                <input type="checkbox" checked={overrideOutDecisions} disabled={overrideOutDecisions && !overrideOutText && !overrideOutSpeech} onChange={(e) => setOverrideOutDecisions(e.target.checked)} />
                {t("catalog.config_form.output_decisions")}
              </label>
            </>
          )}
        </div>
      </div>
      <label className="form-row">{t("catalog.config_form.capability_tier_label")}
        <select value={capabilityTierId} onChange={(e) => setCapabilityTierId(Number(e.target.value))}>
          <option value={0}>{t("catalog.config_form.none_never_substitutes")}</option>
          {capabilityTiers.map((p) => (
            <option key={p.id} value={p.id}>{p.name}</option>
          ))}
        </select>
      </label>
      {capabilityTierId !== 0 && (
        <label className="form-row">{t("catalog.config_form.rank_label")}
          <input type="number" value={capabilityRank} onChange={(e) => setCapabilityRank(Number(e.target.value))} />
          <span className="cat-xs-mute">{t("catalog.config_form.rank_hint")}</span>
        </label>
      )}
      <label className="form-row">{t("catalog.config_form.reasoning_effort_label")}
        <select value={reasoningEffortDefault} onChange={(e) => setReasoningEffortDefault(e.target.value as typeof reasoningEffortDefault)}>
          <option value="">{t("catalog.config_form.reasoning_effort_none_build_default")}</option>
          <option value="none">none</option>
          <option value="low">low</option>
          <option value="medium">medium</option>
          <option value="high">high</option>
        </select>
        <span className="cat-xs-mute">
          {t("catalog.config_form.reasoning_effort_hint")}
        </span>
      </label>
      <ChatTemplateCapsOverrideEditor
        probed={existing?.chat_template_caps ?? {}}
        override={capsOverride}
        onChange={setCapsOverride}
      />
      <label className="form-row">{t("catalog.config_form.context_label")}
        <input type="number" min={0} value={nCtx} placeholder="131072" onChange={(e) => setNCtx(Number(e.target.value))} />
      </label>
      <label className="form-row">{t("catalog.config_form.status_label")}
        <select value={status} onChange={(e) => setStatus(e.target.value)}>
          <option value="unverified">unverified</option>
          <option value="verified">verified</option>
        </select>
      </label>
      <label className="form-row">{t("catalog.config_form.visibility_label")}
        <select value={visibility} onChange={(e) => setVisibility(e.target.value)}>
          <option value="visible">visible</option>
          <option value="hidden">hidden</option>
        </select>
      </label>
      <label className="form-row cat-span">{t("catalog.config_form.extra_args_label")}
        <textarea
          value={extraArgsText}
          placeholder="--ctx-checkpoints&#10;16&#10;--swa-full"
          rows={3}
          className="cat-textarea-mono"
          onChange={(e) => setExtraArgsText(e.target.value)}
        />
        {/* BUG-2 (Sprint B, docs/v5-prerelease-readiness.md): the launcher
            (/usr/local/lib/forge/start-a1.sh) reads this file with
            `mapfile -t` — one argv element per line, no shell word-splitting.
            "--ctx-checkpoints 16" on ONE line becomes a single malformed
            token llama-server rejects at startup, not two flags. A flag and
            its value must each be their own line. */}
        <div style={{ fontSize: 11, color: "var(--text-mute)", marginTop: 4 }}>
          {t("catalog.config_form.extra_args_hint")}
        </div>
      </label>
      <label className="form-row cat-hrow">
        <input type="checkbox" checked={isDefault} onChange={(e) => setIsDefault(e.target.checked)} />
        {t("catalog.config_form.default_checkbox")}
      </label>

      {existing && onIconSelect && onIconClear && onIconUpload && (
        <div className="form-row cat-span">
          {t("catalog.config_form.icon_label")}
          <IconPicker
            value={existing.logo}
            valueDark={existing.logo_dark}
            inherited={variant ? modelInheritedIcon(variant.model_id, models, families, genealogies) : null}
            onSelect={(slug, dark) => onIconSelect(existing.id, existing, slug, dark)}
            onClear={(dark) => onIconClear(existing.id, existing, dark)}
            onUpload={(file, dark) => onIconUpload(existing.id, file, dark)}
          />
        </div>
      )}

      {showFiles && (
        <div style={{ gridColumn: "1 / -1", maxHeight: 280, overflow: "auto", border: "1px solid var(--border)", borderRadius: 8, padding: 8 }}>
          <div style={{ fontSize: 10.5, color: "var(--text-mute)", marginBottom: 6, textTransform: "uppercase", letterSpacing: ".06em" }}>
            {t("catalog.config_form.model_files_heading", { count: modelFiles.length })}
          </div>
          {modelFiles.length === 0 && <div className="empty-note">{t("catalog.config_form.no_gguf_files")}</div>}
          {modelFiles.map((f) => (
            <div key={f.path} style={{ display: "flex", gap: 8, fontSize: 11, padding: "4px 0", borderBottom: "1px solid var(--border)", fontFamily: "var(--mono)" }}>
              <span className="cat-flex-dim">{f.path}</span>
              <span className="cat-mute">{formatGB(f.size_bytes, 1)} GB</span>
              {f.arch && <span style={{ color: "var(--cool)" }}>{f.arch}</span>}
              {f.trained_ctx > 0 && <span className="cat-mute">ctx:{f.trained_ctx.toLocaleString()}</span>}
              {f.is_shard_set && <span className="chip">{t("catalog.config_form.shard_set_chip")}</span>}
            </div>
          ))}
          {variant && (
            <div style={{ fontSize: 11, color: "var(--text-mute)", marginTop: 8 }}>
              {t("catalog.config_form.create_artifacts_hint", { id: variant.id })}
            </div>
          )}
        </div>
      )}

      <div className="form-actions cat-span">
        <button className="btn" onClick={onCancel}>{t("catalog.config_form.cancel")}</button>
        <SaveButton
          pending={pending}
          isError={isError}
          disabled={pending || !name || !variantId || !weightArtifactId || !engineId}
          onClick={submit}
          label={existing ? undefined : t("common:save_button.create")}
        />
      </div>
    </div>
  );
}

// ── Offerings ────────────────────────────────────────────────────────────────

function OfferingsSection({ canAdmin }: { canAdmin: boolean }) {
  const { t } = useTranslation("settings");
  const offerings = useCatalogOfferings();
  const models = useCatalogModels();
  const variants = useCatalogVariants();
  const providers = useCatalogProviders();
  const create = useCreateCatalogOffering();
  const update = useUpdateCatalogOffering();
  const remove = useDeleteCatalogOffering();

  const [editing, setEditing] = useState<number | "new" | null>(null);
  const { error, showError, clearError } = useErrorState();

  const list = offerings.data ?? [];
  const modelList = models.data ?? [];
  const variantList = variants.data ?? [];
  const providerList = providers;

  const editingOffering = editing === "new" ? null : list.find((o) => o.id === editing);

  // Which offering a0 presents for each model (the router's PRIMARY) —
  // shared with Settings → Routing's model→provider map so the badge can
  // never drift between the two UIs (see lib/offeringPreference.ts).
  const preferredIds = preferredOfferingIds(list, (name) => providerList.find((p) => p.name === name)?.enabled ?? true);

  function handleSubmit(draft: Partial<CatalogOffering>, id?: number) {
    clearError();
    // Sprint K: delayed close so SaveButton's flash has time to paint.
    if (id) {
      update.mutate({ id, o: draft }, {
        onSuccess: () => setTimeout(() => setEditing(null), 700),
        onError: showError,
      });
    } else {
      create.mutate(draft, {
        onSuccess: () => setTimeout(() => setEditing(null), 700),
        onError: showError,
      });
    }
  }

  function handleDelete(id: number) {
    remove.mutate(id, { onError: showError });
  }

  if (offerings.isError) {
    return <div className="empty-note">{t("catalog.catalog_unavailable")}</div>;
  }

  return (
    <>
      {error && <div className="error-note cat-mb3">{error}</div>}

      {editing !== null ? (
        <OfferingForm
          key={editingOffering?.id ?? "new"}
          existing={editingOffering ?? undefined}
          models={modelList}
          variants={variantList}
          providers={providerList}
          onSubmit={handleSubmit}
          onCancel={() => { setEditing(null); clearError(); }}
          pending={create.isPending || update.isPending}
          isError={!!error}
        />
      ) : (
        <div className="cat-table">
          <div className="qrow cat-mini-eyebrow">
            <span className="cat-w140">{t("catalog.offerings.col_provider")}</span>
            <span className="cat-w180">{t("catalog.offerings.col_wire_model")}</span>
            <span className="cat-w140">{t("catalog.offerings.col_model")}</span>
            <span className="cat-w100">{t("catalog.offerings.col_price")}</span>
            <span className="cat-w64">{t("catalog.offerings.col_priority")}</span>
            <span className="cat-w64">{t("catalog.offerings.col_currency")}</span>
            <span style={{ width: 72 }}>{t("catalog.offerings.col_context")}</span>
            <span>{t("catalog.offerings.col_enabled")}</span>
          </div>
          {list.length === 0 && <div className="empty-note">{t("catalog.offerings.empty")}</div>}
          {list.map((o) => {
            const m = modelList.find((m) => m.id === o.model_id);
            const prov = providerList.find((p) => p.name === o.provider);
            const providerDisabled = prov !== undefined && !prov.enabled;
            return (
              <div className="qrow offer" key={o.id} style={{ alignItems: "flex-start", opacity: providerDisabled ? 0.55 : undefined }}>
                <span style={{ width: 140, fontSize: 12, fontWeight: 600 }}>
                  <Icon slug={providerIconSlug(o.provider)} name={o.provider} />
                  {o.provider}
                  {prov?.country && <span style={{ marginLeft: 6, fontSize: 14 }}>{countryFlag(prov.country)}</span>}
                  {providerDisabled && <span className="chip cat-warn-note">{t("catalog.offerings.provider_off_chip")}</span>}
                </span>
                <span style={{ width: 180, fontFamily: "var(--mono)", fontSize: 11, color: "var(--text-dim)" }}>
                  {o.wire_model}
                  {preferredIds.has(o.id) && (
                    <span className="chip" style={{ marginLeft: 6, color: "var(--ok)" }} title={t("catalog.offerings.preferred_title")}>
                      {t("catalog.offerings.preferred_chip")}
                    </span>
                  )}
                </span>
                <span style={{ width: 140, fontSize: 11, color: "var(--text-dim)" }}>
                  {m?.logo && <Icon slug={m.logo} name={m.name} />}
                  {m?.name ?? `#${o.model_id}`}
                </span>
                <span style={{ width: 100, fontFamily: "var(--mono)", fontSize: 11 }}>
                  {formatCurrencyPrecise(o.price_in_per_1m, o.currency)}/{formatCurrencyPrecise(o.price_out_per_1m, o.currency)}
                  {o.price_cached_in_per_1m != null && (
                    <span className="cat-dim">{t("catalog.offerings.cached_suffix", { price: formatCurrencyPrecise(o.price_cached_in_per_1m, o.currency) })}</span>
                  )}
                  {(o.price_in_per_1m_peak != null || o.price_out_per_1m_peak != null) && (
                    <span className="cat-dim">
                      {t("catalog.offerings.peak_suffix", { in: formatCurrencyPrecise(o.price_in_per_1m_peak ?? o.price_in_per_1m, o.currency), out: formatCurrencyPrecise(o.price_out_per_1m_peak ?? o.price_out_per_1m, o.currency) })}
                    </span>
                  )}
                  {prov?.peakActiveNow && (
                    <span className="chip cat-warn-note" title={t("catalog.offerings.peak_now_title")}>
                      {t("catalog.offerings.peak_now_chip")}
                    </span>
                  )}
                </span>
                <span style={{ width: 64, fontFamily: "var(--mono)", fontSize: 11 }} title={t("catalog.offerings.priority_title")}>{o.priority}</span>
                <span style={{ width: 64, fontSize: 11 }}>{o.currency}</span>
                <span style={{ width: 72, fontFamily: "var(--mono)", fontSize: 11 }}>{o.context_length.toLocaleString()}</span>
                <span style={{ fontSize: 11 }}>
                  <span className={`chip ${o.enabled ? "" : ""}`} style={{ color: o.enabled ? "var(--ok)" : "var(--text-mute)" }}>
                    {o.enabled ? t("catalog.offerings.enabled_chip") : t("catalog.offerings.disabled_chip")}
                  </span>
                </span>
                {canAdmin && (
                  <div className="actions cat-ml-auto-row">
                    <button className="btn cat-chip-btn" onClick={() => { setEditing(o.id); clearError(); }}>{t("catalog.offerings.edit")}</button>
                    <ConfirmButton
                      className="btn cat-chip-btn"
                      pending={remove.isPending}
                      onConfirm={() => handleDelete(o.id)}
                      warning={t("catalog.offerings.delete_confirm", { name: o.wire_model })}
                    />
                  </div>
                )}
              </div>
            );
          })}
          {canAdmin && (
            <button className="btn cat-mt3" onClick={() => { setEditing("new"); clearError(); }}>
              + New offering
            </button>
          )}
        </div>
      )}
    </>
  );
}

// ── Models ───────────────────────────────────────────────────────────────────

// ── Taxonomy (Sprint I — genealogy/family editing + icon hierarchy) ────────
// The backend has had full genealogy/family CRUD since the product/QA
// sprint (2026-07-29) — this was the missing frontend. Genealogies render
// above families since a family optionally belongs to one genealogy
// (nullable FK); the icon on each level is what the config/model/family
// chain inherits from when its own logo is unset (registry.resolveLogo).

// 2026-09-14: Capability tiers and Model aliases moved out to the Model
// Behavior group under Settings → Routing & Compressor
// (settings/panels/Behavior.tsx, rendered from Routing.tsx) — neither is
// really a taxonomy concept (this section is genuinely just lineage/icon
// inheritance), and both had grown into their own operator-facing feature
// alongside that same day's reasoning_effort/chat_template_caps_override
// work, which had no home here at all. See Behavior.tsx's header comment.
function TaxonomySection({ canAdmin }: { canAdmin: boolean }) {
  const { t } = useTranslation("settings");
  return (
    <>
      <div className="eyebrow" style={{ marginTop: 0 }}>{t("catalog.taxonomy.genealogies_title")}</div>
      <div className="cat-hint">
        {t("catalog.taxonomy.genealogies_intro")}
      </div>
      <GenealogiesSection canAdmin={canAdmin} />

      <div className="eyebrow" style={{ marginTop: 22 }}>{t("catalog.taxonomy.families_title")}</div>
      <div className="cat-hint">
        {t("catalog.taxonomy.families_intro")}
      </div>
      <FamiliesSection canAdmin={canAdmin} />
    </>
  );
}

function GenealogiesSection({ canAdmin }: { canAdmin: boolean }) {
  const { t } = useTranslation("settings");
  const genealogies = useCatalogGenealogies();
  const families = useCatalogFamilies();
  const create = useCreateCatalogGenealogy();
  const update = useUpdateCatalogGenealogy();
  const remove = useDeleteCatalogGenealogy();
  const uploadIcon = useUploadGenealogyIcon();

  const [editing, setEditing] = useState<number | "new" | null>(null);
  const { error, showError, clearError } = useErrorState();

  const list = genealogies.data ?? [];
  const familyList = families.data ?? [];
  const editingGenealogy = editing === "new" ? null : list.find((g) => g.id === editing);

  function handleSubmit(draft: Partial<CatalogGenealogy>, id?: number) {
    clearError();
    if (!id && list.some((g) => g.name.trim().toLowerCase() === (draft.name ?? "").trim().toLowerCase())) {
      // CreateGenealogy is INSERT OR IGNORE — a name collision silently
      // returns the *existing* row instead of erroring, which would make
      // "New genealogy" quietly discard this icon/name onto someone else's
      // row. Block it client-side instead.
      showError(t("catalog.genealogies.duplicate_name", { name: draft.name }));
      return;
    }
    // Sprint K: delayed close so SaveButton's flash has time to paint.
    if (id) {
      update.mutate({ id, g: draft }, { onSuccess: () => setTimeout(() => setEditing(null), 700), onError: showError });
    } else {
      create.mutate(draft, { onSuccess: () => setTimeout(() => setEditing(null), 700), onError: showError });
    }
  }

  function handleIconSelect(id: number, g: CatalogGenealogy, slug: string, dark = false) {
    update.mutate({ id, g: dark ? { name: g.name, logo: g.logo, logo_dark: slug } : { name: g.name, logo: slug, logo_dark: g.logo_dark } }, { onError: showError });
  }
  function handleIconClear(id: number, g: CatalogGenealogy, dark = false) {
    update.mutate({ id, g: dark ? { name: g.name, logo: g.logo, logo_dark: "" } : { name: g.name, logo: "", logo_dark: g.logo_dark } }, { onError: showError });
  }
  function handleIconUpload(id: number, file: File, dark = false) {
    uploadIcon.mutate({ id, file, dark }, { onError: showError });
  }

  // Sprint K: confirm() gate moved into ConfirmButton — deleteWarning still
  // computes the same dependent-count text, now passed as ConfirmButton's
  // `warning` prop instead of a dialog message.
  function deleteWarning(id: number, name: string) {
    const dependents = familyList.filter((f) => f.genealogy_id === id).length;
    return dependents > 0
      ? t("catalog.genealogies.delete_confirm_dependents", { name, count: dependents })
      : t("catalog.genealogies.delete_confirm_simple", { name });
  }
  function handleDelete(id: number) {
    remove.mutate(id, { onError: showError });
  }

  if (genealogies.isError) {
    return <div className="empty-note">{t("catalog.catalog_unavailable")}</div>;
  }

  return (
    <>
      {error && <div className="error-note cat-mb3">{error}</div>}
      {editing !== null ? (
        <GenealogyForm
          key={editing === "new" ? "new" : editing}
          existing={editingGenealogy ?? undefined}
          onSubmit={handleSubmit}
          onCancel={() => { setEditing(null); clearError(); }}
          pending={create.isPending || update.isPending}
          isError={!!error}
          onIconSelect={handleIconSelect}
          onIconClear={handleIconClear}
          onIconUpload={handleIconUpload}
        />
      ) : (
        <>
          {list.length === 0 && <div className="empty-note">{t("catalog.genealogies.empty")}</div>}
          {list.map((g) => (
            <div className="qrow" key={g.id}>
              {g.logo && <Icon slug={g.logo} name={g.name} sm />}
              <span className="cat-flex-heading">{g.name}</span>
              <span className="cat-xs-mute">
                {t("catalog.genealogies.family_count", { count: familyList.filter((f) => f.genealogy_id === g.id).length })}
              </span>
              {canAdmin && (
                <div className="actions cat-ml-row">
                  <button className="btn cat-chip-btn" onClick={() => { setEditing(g.id); clearError(); }}>{t("catalog.genealogies.edit")}</button>
                  <ConfirmButton
                    className="btn cat-chip-btn"
                    pending={remove.isPending}
                    onConfirm={() => handleDelete(g.id)}
                    warning={deleteWarning(g.id, g.name)}
                  />
                </div>
              )}
            </div>
          ))}
          {canAdmin && (
            <button className="btn cat-mt3" onClick={() => { setEditing("new"); clearError(); }}>
              {t("catalog.genealogies.new_button")}
            </button>
          )}
        </>
      )}
    </>
  );
}

function GenealogyForm({
  existing,
  onSubmit,
  onCancel,
  pending,
  isError = false,
  onIconSelect,
  onIconClear,
  onIconUpload,
}: {
  existing?: CatalogGenealogy;
  onSubmit: (draft: Partial<CatalogGenealogy>, id?: number) => void;
  onCancel: () => void;
  pending: boolean;
  isError?: boolean;
  onIconSelect: (id: number, g: CatalogGenealogy, slug: string, dark?: boolean) => void;
  onIconClear: (id: number, g: CatalogGenealogy, dark?: boolean) => void;
  onIconUpload: (id: number, file: File, dark?: boolean) => void;
}) {
  const { t } = useTranslation("settings");
  const [name, setName] = useState(existing?.name ?? "");

  return (
    <div className="form-grid cat-mt1">
      <label className="form-row">{t("catalog.genealogies.name_label")}
        <input value={name} placeholder={t("catalog.genealogies.name_placeholder")} onChange={(e) => setName(e.target.value)} />
      </label>
      {existing && (
        <div className="form-row cat-span">
          {t("catalog.genealogies.icon_label")}
          <IconPicker
            value={existing.logo}
            valueDark={existing.logo_dark}
            onSelect={(slug, dark) => onIconSelect(existing.id, existing, slug, dark)}
            onClear={(dark) => onIconClear(existing.id, existing, dark)}
            onUpload={(file, dark) => onIconUpload(existing.id, file, dark)}
          />
        </div>
      )}
      <div className="form-actions cat-span">
        <button className="btn" onClick={onCancel}>{t("catalog.genealogies.cancel")}</button>
        <SaveButton
          className="go"
          pending={pending}
          isError={isError}
          disabled={pending || !name}
          onClick={() => onSubmit({ name, logo: existing?.logo ?? "", logo_dark: existing?.logo_dark ?? "" }, existing?.id)}
        />
      </div>
    </div>
  );
}

function FamiliesSection({ canAdmin }: { canAdmin: boolean }) {
  const { t } = useTranslation("settings");
  const families = useCatalogFamilies();
  const genealogies = useCatalogGenealogies();
  const models = useCatalogModels();
  const create = useCreateCatalogFamily();
  const update = useUpdateCatalogFamily();
  const remove = useDeleteCatalogFamily();
  const uploadIcon = useUploadFamilyIcon();

  const [editing, setEditing] = useState<number | "new" | null>(null);
  const { error, showError, clearError } = useErrorState();

  const list = families.data ?? [];
  const genealogyList = genealogies.data ?? [];
  const modelList = models.data ?? [];
  const editingFamily = editing === "new" ? null : list.find((f) => f.id === editing);

  function handleSubmit(draft: Partial<CatalogFamily>, id?: number) {
    clearError();
    if (!id && list.some((f) => f.name.trim().toLowerCase() === (draft.name ?? "").trim().toLowerCase())) {
      // Same INSERT-OR-IGNORE collision as genealogies — see that comment.
      showError(t("catalog.families.duplicate_name", { name: draft.name }));
      return;
    }
    // Sprint K: delayed close so SaveButton's flash has time to paint.
    if (id) {
      update.mutate({ id, f: draft }, { onSuccess: () => setTimeout(() => setEditing(null), 700), onError: showError });
    } else {
      create.mutate(draft, { onSuccess: () => setTimeout(() => setEditing(null), 700), onError: showError });
    }
  }

  function handleIconSelect(id: number, f: CatalogFamily, slug: string, dark = false) {
    update.mutate({ id, f: dark ? { name: f.name, genealogy_id: f.genealogy_id, logo: f.logo, logo_dark: slug } : { name: f.name, genealogy_id: f.genealogy_id, logo: slug, logo_dark: f.logo_dark } }, { onError: showError });
  }
  function handleIconClear(id: number, f: CatalogFamily, dark = false) {
    update.mutate({ id, f: dark ? { name: f.name, genealogy_id: f.genealogy_id, logo: f.logo, logo_dark: "" } : { name: f.name, genealogy_id: f.genealogy_id, logo: "", logo_dark: f.logo_dark } }, { onError: showError });
  }
  function handleIconUpload(id: number, file: File, dark = false) {
    uploadIcon.mutate({ id, file, dark }, { onError: showError });
  }

  // Sprint K: confirm() gate moved into ConfirmButton.
  function deleteWarning(id: number, name: string) {
    const dependents = modelList.filter((m) => m.family_id === id).length;
    return dependents > 0
      ? t("catalog.families.delete_confirm_dependents", { name, count: dependents })
      : t("catalog.families.delete_confirm_simple", { name });
  }
  function handleDelete(id: number) {
    remove.mutate(id, { onError: showError });
  }

  if (families.isError) {
    return <div className="empty-note">{t("catalog.catalog_unavailable")}</div>;
  }

  return (
    <>
      {error && <div className="error-note cat-mb3">{error}</div>}
      {editing !== null ? (
        <FamilyForm
          key={editing === "new" ? "new" : editing}
          existing={editingFamily ?? undefined}
          genealogies={genealogyList}
          onSubmit={handleSubmit}
          onCancel={() => { setEditing(null); clearError(); }}
          pending={create.isPending || update.isPending}
          isError={!!error}
          onIconSelect={handleIconSelect}
          onIconClear={handleIconClear}
          onIconUpload={handleIconUpload}
        />
      ) : (
        <>
          {list.length === 0 && <div className="empty-note">{t("catalog.families.empty")}</div>}
          {list.map((f) => {
            const genealogy = genealogyList.find((g) => g.id === f.genealogy_id);
            return (
              <div className="qrow" key={f.id}>
                {f.logo && <Icon slug={f.logo} name={f.name} sm />}
                <span className="cat-flex-heading">{f.name}</span>
                <span style={{ fontSize: 11, color: "var(--text-dim)", width: 140 }}>{genealogy?.name ?? t("catalog.families.no_genealogy")}</span>
                <span className="cat-xs-mute">
                  {t("catalog.families.model_count", { count: modelList.filter((m) => m.family_id === f.id).length })}
                </span>
                {canAdmin && (
                  <div className="actions cat-ml-row">
                    <button className="btn cat-chip-btn" onClick={() => { setEditing(f.id); clearError(); }}>{t("catalog.families.edit")}</button>
                    <ConfirmButton
                      className="btn cat-chip-btn"
                      pending={remove.isPending}
                      onConfirm={() => handleDelete(f.id)}
                      warning={deleteWarning(f.id, f.name)}
                    />
                  </div>
                )}
              </div>
            );
          })}
          {canAdmin && (
            <button className="btn cat-mt3" onClick={() => { setEditing("new"); clearError(); }}>
              {t("catalog.families.new_button")}
            </button>
          )}
        </>
      )}
    </>
  );
}

function FamilyForm({
  existing,
  genealogies,
  onSubmit,
  onCancel,
  pending,
  isError = false,
  onIconSelect,
  onIconClear,
  onIconUpload,
}: {
  existing?: CatalogFamily;
  genealogies: CatalogGenealogy[];
  onSubmit: (draft: Partial<CatalogFamily>, id?: number) => void;
  onCancel: () => void;
  pending: boolean;
  isError?: boolean;
  onIconSelect: (id: number, f: CatalogFamily, slug: string, dark?: boolean) => void;
  onIconClear: (id: number, f: CatalogFamily, dark?: boolean) => void;
  onIconUpload: (id: number, file: File, dark?: boolean) => void;
}) {
  const { t } = useTranslation("settings");
  const [name, setName] = useState(existing?.name ?? "");
  const [genealogyId, setGenealogyId] = useState(existing?.genealogy_id ?? 0);

  const genForInherit = genealogies.find((g) => g.id === genealogyId);
  const inherited = genealogyId && genForInherit
    ? { logo: genForInherit.logo, logoDark: genForInherit.logo_dark || genForInherit.logo, label: genForInherit.name }
    : null;

  return (
    <div className="form-grid cat-mt1">
      <label className="form-row">{t("catalog.families.name_label")}
        <input value={name} placeholder={t("catalog.families.name_placeholder")} onChange={(e) => setName(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.families.genealogy_label")}
        <select value={genealogyId} onChange={(e) => setGenealogyId(Number(e.target.value))}>
          <option value={0}>{t("catalog.families.none_option")}</option>
          {genealogies.map((g) => <option key={g.id} value={g.id}>{g.name}</option>)}
        </select>
      </label>
      {existing && (
        <div className="form-row cat-span">
          {t("catalog.families.icon_label")}
          <IconPicker
            value={existing.logo}
            valueDark={existing.logo_dark}
            inherited={inherited}
            onSelect={(slug, dark) => onIconSelect(existing.id, existing, slug, dark)}
            onClear={(dark) => onIconClear(existing.id, existing, dark)}
            onUpload={(file, dark) => onIconUpload(existing.id, file, dark)}
          />
        </div>
      )}
      <div className="form-actions cat-span">
        <button className="btn" onClick={onCancel}>{t("catalog.families.cancel")}</button>
        <SaveButton
          className="go"
          pending={pending}
          isError={isError}
          disabled={pending || !name}
          onClick={() => onSubmit({ name, genealogy_id: genealogyId, logo: existing?.logo ?? "", logo_dark: existing?.logo_dark ?? "" }, existing?.id)}
        />
      </div>
    </div>
  );
}

function ModelsSection({ canAdmin }: { canAdmin: boolean }) {
  const { t } = useTranslation("settings");
  const models = useCatalogModels();
  const families = useCatalogFamilies();
  const genealogies = useCatalogGenealogies();
  const variants = useCatalogVariants();
  const artifacts = useCatalogArtifacts();
  const quantizations = useCatalogQuantizations();
  const formats = useCatalogFormats();
  const offerings = useCatalogOfferings();
  const configs = useCatalogConfigs();
  const create = useCreateCatalogModel();
  const update = useUpdateCatalogModel();
  const uploadIcon = useUploadModelIcon();

  const [removing, setRemoving] = useState<number | null>(null);
  const [editing, setEditing] = useState<number | "new" | null>(null);
  const [variantFor, setVariantFor] = useState<number | null>(null);
  const { error, showError, clearError } = useErrorState();

  const modelList = models.data ?? [];
  const familyList = families.data ?? [];
  const genealogyList = genealogies.data ?? [];
  const variantList = variants.data ?? [];
  const artifactList = artifacts.data ?? [];

  function handleSubmit(draft: Partial<CatalogModel>, id?: number) {
    clearError();
    // Sprint K: delayed close so SaveButton's flash has time to paint.
    if (id) {
      update.mutate({ id, m: draft }, {
        onSuccess: () => setTimeout(() => setEditing(null), 700),
        onError: showError,
      });
    } else {
      create.mutate(draft, {
        onSuccess: () => setTimeout(() => setEditing(null), 700),
        onError: showError,
      });
    }
  }

  function handleIconUpload(id: number, file: File, dark = false) {
    uploadIcon.mutate({ id, file, dark }, { onError: showError });
  }

  // handleIconSelect/Clear set the model's own logo directly via UpdateModel
  // (full-replace, so every other field must round-trip unchanged) — for
  // picking a vendored slug (no file to upload) or resetting to inherit from
  // the family. Mirrors uploadIcon's mutation but through the plain body path.
  function handleIconSelect(id: number, m: CatalogModel, slug: string, dark = false) {
    update.mutate({ id, m: dark ? { ...m, logo_dark: slug } : { ...m, logo: slug } }, { onError: showError });
  }
  function handleIconClear(id: number, m: CatalogModel, dark = false) {
    update.mutate({ id, m: dark ? { ...m, logo_dark: "" } : { ...m, logo: "" } }, { onError: showError });
  }

  if (models.isError) {
    return <div className="empty-note">{t("catalog.catalog_unavailable")}</div>;
  }

  return (
    <>
      {error && <div className="error-note cat-mb3">{error}</div>}

      {editing !== null ? (
        <ModelForm
          key={editing === "new" ? "new" : editing}
          existing={editing === "new" ? undefined : modelList.find((m) => m.id === editing)}
          families={familyList}
          genealogies={genealogyList}
          onSubmit={handleSubmit}
          onCancel={() => { setEditing(null); clearError(); }}
          pending={create.isPending || update.isPending}
          isError={!!error}
          onIconUpload={handleIconUpload}
          onIconSelect={handleIconSelect}
          onIconClear={handleIconClear}
        />
      ) : (
        <div className="cat-table">
          <div className="qrow cat-mini-eyebrow">
            <span className="cat-w180">{t("catalog.models.col_model")}</span>
            <span className="cat-w120">{t("catalog.models.col_family")}</span>
            <span className="cat-w100">{t("catalog.models.col_architecture")}</span>
            <span style={{ width: 80 }}>{t("catalog.models.col_params")}</span>
            <span className="cat-w60">{t("catalog.models.col_variants")}</span>
            <span>{t("catalog.models.col_description")}</span>
          </div>
          {modelList.length === 0 && <div className="empty-note">{t("catalog.models.empty")}</div>}
          {modelList.map((m) => {
            const f = familyList.find((f) => f.id === m.family_id);
            const modelVariants = variantList.filter((v) => v.model_id === m.id);
            const offered = (offerings.data ?? []).filter((o) => o.model_id === m.id);
            const local = (configs.data ?? []).some((c) => modelVariants.some((v) => v.id === c.variant_id));
            // Only claim "remote only" once the configs are known.
            const remoteOnly = offered.length > 0 && configs.data !== undefined && !local;
            return (
              <div key={m.id}>
                <div className={`qrow cat-align-start${remoteOnly ? " offer" : ""}`}>
                  <span style={{ width: 180, fontWeight: 600, fontSize: 12.5 }}>
                    {m.logo && <Icon slug={m.logo} name={m.name} />}
                    {m.name}
                    {m.visibility === "hidden" && <span className="chip" style={{ marginLeft: 6, opacity: 0.7 }}>{t("catalog.models.hidden_chip")}</span>}
                    {offered.length > 0 && (
                      <span className="chip offer" style={{ marginLeft: 6 }} title={t("common:offer.providers", { names: [...new Set(offered.map((o) => o.provider))].join(", ") })}>
                        {t(remoteOnly ? "common:offer.remote_only" : "common:offer.also")}
                      </span>
                    )}
                  </span>
                  <span style={{ width: 120, fontSize: 11, color: "var(--text-dim)" }}>{f?.name ?? "—"}</span>
                  <span style={{ width: 100, fontSize: 11, fontFamily: "var(--mono)", color: "var(--cool)" }}>{m.architecture || "—"}</span>
                  <span style={{ width: 80, fontSize: 11, fontFamily: "var(--mono)" }}>{m.parameter_count || "—"}</span>
                  <span style={{ width: 60, fontSize: 11 }}>
                    <button className="chip" style={{ cursor: "pointer", background: "transparent" }} onClick={() => setVariantFor(variantFor === m.id ? null : m.id)}>
                      {t("catalog.models.variant_count", { count: modelVariants.length })}
                    </button>
                  </span>
                  <span className="cat-xs-dim-flex">{m.description || "—"}</span>
                  {canAdmin && (
                    <div className="actions cat-ml-auto-row">
                      <button className="btn cat-chip-btn" onClick={() => { setEditing(m.id); clearError(); }}>{t("catalog.models.edit")}</button>
                      <button className="btn cat-chip-btn" onClick={() => { setRemoving(m.id); clearError(); }}>{t("common:removal.open_model")}</button>
                    </div>
                  )}
                </div>
                {variantFor === m.id && (
                  <VariantsSubList
                    modelId={m.id}
                    variants={modelVariants}
                    artifacts={artifactList}
                    quantizations={quantizations.data ?? []}
                    formats={formats.data ?? []}
                    canAdmin={canAdmin}
                  />
                )}
              </div>
            );
          })}
          {canAdmin && (
            <button className="btn cat-mt3" onClick={() => { setEditing("new"); clearError(); }}>
              {t("catalog.models.new_button")}
            </button>
          )}
        </div>
      )}
      {removing !== null && <RemovalDialog kind="model" id={removing} onClose={() => setRemoving(null)} />}
    </>
  );
}

function ModelForm({
  existing,
  families,
  genealogies,
  onSubmit,
  onCancel,
  pending,
  isError = false,
  onIconUpload,
  onIconSelect,
  onIconClear,
}: {
  existing?: CatalogModel;
  families: CatalogFamily[];
  genealogies: CatalogGenealogy[];
  onSubmit: (draft: Partial<CatalogModel>, id?: number) => void;
  onCancel: () => void;
  pending: boolean;
  isError?: boolean;
  onIconUpload: (id: number, file: File, dark?: boolean) => void;
  onIconSelect: (id: number, m: CatalogModel, slug: string, dark?: boolean) => void;
  onIconClear: (id: number, m: CatalogModel, dark?: boolean) => void;
}) {
  const { t } = useTranslation("settings");
  const [familyId, setFamilyId] = useState(existing?.family_id ?? 0);
  const [name, setName] = useState(existing?.name ?? "");
  const [architecture, setArchitecture] = useState(existing?.architecture ?? "");
  const [parameterCount, setParameterCount] = useState(existing?.parameter_count ?? "");
  const [description, setDescription] = useState(existing?.description ?? "");
  const [creator, setCreator] = useState(existing?.creator ?? "");
  const [licenseName, setLicenseName] = useState(existing?.license_name ?? "");
  const [licenseUrl, setLicenseUrl] = useState(existing?.license_url ?? "");
  const [hfRepo, setHfRepo] = useState(existing?.hf_repo ?? "");
  const [keyFeaturesText, setKeyFeaturesText] = useState(existing ? existing.key_features.join("\n") : "");
  // Sprint J1: "text" is always implicit (every config can do plain text) —
  // only vision/audio/video are operator-toggled. See registry.resolveModalities
  // for how a config's own modalities narrow this default.
	const [hasVision, setHasVision] = useState(existing?.modalities.includes("vision") ?? false);
	const [hasAudio, setHasAudio] = useState(existing?.modalities.includes("audio") ?? false);
	const [hasVideo, setHasVideo] = useState(existing?.modalities.includes("video") ?? false);
	// ADR-0021: outputs. "text" is a real toggle (decision-only models produce no text);
	// "audio" means the model speaks. Empty is not allowed — the server treats it as ["text"].
	const [outText, setOutText] = useState(existing ? existing.output_modalities.includes("text") : true);
	const [outSpeech, setOutSpeech] = useState(existing?.output_modalities.includes("audio") ?? false);
	const [outDecisions, setOutDecisions] = useState(existing?.output_modalities.includes("decisions") ?? false);
	const outCount = [outText, outSpeech, outDecisions].filter(Boolean).length;
	const [visibility, setVisibility] = useState(existing?.visibility ?? "visible");

  function submit() {
    onSubmit(
      {
        family_id: familyId,
        name,
        architecture,
        parameter_count: parameterCount,
        description,
        creator,
        license_name: licenseName,
        license_url: licenseUrl,
        hf_repo: hfRepo,
        key_features: keyFeaturesText.split("\n").map((s) => s.trim()).filter((s) => s.length > 0),
			modalities: ["text", ...(hasVision ? ["vision"] : []), ...(hasAudio ? ["audio"] : []), ...(hasVideo ? ["video"] : [])],
			output_modalities: [...(outText ? ["text"] : []), ...(outSpeech ? ["audio"] : []), ...(outDecisions ? ["decisions"] : [])],
			visibility,
        // Carried through unchanged — UpdateModel is full-replace, and icon
        // changes go through the immediate onIconSelect/Upload/Clear
        // mutations below, not this form's own Save (Sprint I; the same gap
        // existed pre-Sprint-I — editing any other field here silently
        // wiped the model's icon since this draft never included it).
        logo: existing?.logo ?? "",
        logo_dark: existing?.logo_dark ?? "",
      },
      existing?.id,
    );
  }

  return (
    <div className="form-grid cat-mt1">
      <label className="form-row">{t("catalog.model_form.name_label")}
        <input value={name} placeholder="Qwen3-Coder-Next" onChange={(e) => setName(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.model_form.family_label")}
        <select value={familyId} onChange={(e) => setFamilyId(Number(e.target.value))}>
          <option value={0}>{t("catalog.model_form.none_option")}</option>
          {families.map((f) => <option key={f.id} value={f.id}>{f.name}</option>)}
        </select>
      </label>
      <label className="form-row">{t("catalog.model_form.architecture_label")}
        <input value={architecture} placeholder="llama" onChange={(e) => setArchitecture(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.model_form.param_count_label")}
        <input value={parameterCount} placeholder="31B" onChange={(e) => setParameterCount(e.target.value)} />
      </label>
      <label className="form-row cat-span">{t("catalog.model_form.description_label")}
        <textarea value={description} rows={2} onChange={(e) => setDescription(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.model_form.creator_label")}
        <input value={creator} placeholder="Qwen" onChange={(e) => setCreator(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.model_form.hf_repo_label")}
        <input value={hfRepo} placeholder="Qwen/Qwen3-Coder-Next" onChange={(e) => setHfRepo(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.model_form.license_name_label")}
        <input value={licenseName} placeholder="Apache-2.0" onChange={(e) => setLicenseName(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.model_form.license_url_label")}
        <input value={licenseUrl} placeholder="https://…" onChange={(e) => setLicenseUrl(e.target.value)} />
      </label>
      <label className="form-row cat-span">{t("catalog.model_form.key_features_label")}
        <textarea value={keyFeaturesText} rows={2} onChange={(e) => setKeyFeaturesText(e.target.value)} />
      </label>
	<div className="form-row cat-span">
		{t("catalog.model_form.modalities_label")}
		<div style={{ display: "flex", gap: 14, alignItems: "center" }}>
			<span className="chip cat-dim60">{t("catalog.model_form.text_always")}</span>
			<label className="cat-inline-row">
				<input type="checkbox" checked={hasVision} onChange={(e) => { setHasVision(e.target.checked); if (!e.target.checked) setHasVideo(false); }} />
				{t("catalog.model_form.vision")}
			</label>
			<label className="cat-inline-row">
				<input type="checkbox" checked={hasAudio} onChange={(e) => setHasAudio(e.target.checked)} />
				{t("catalog.model_form.audio")}
			</label>
			<label className="cat-inline-row">
				<input type="checkbox" checked={hasVideo} onChange={(e) => { setHasVideo(e.target.checked); if (e.target.checked) setHasVision(true); }} />
				{t("catalog.model_form.video")}
			</label>
		</div>
	</div>
	<div className="form-row cat-span">
		{t("catalog.model_form.outputs_label")}
		<div className="cat-wrap-row">
			<label className="cat-inline-row">
				<input type="checkbox" checked={outText} disabled={outText && outCount === 1} onChange={(e) => setOutText(e.target.checked)} />
				{t("catalog.model_form.output_text")}
			</label>
			<label className="cat-inline-row">
				<input type="checkbox" checked={outSpeech} disabled={outSpeech && outCount === 1} onChange={(e) => setOutSpeech(e.target.checked)} />
				{t("catalog.model_form.output_speech")}
			</label>
			<label className="cat-inline-row">
				<input type="checkbox" checked={outDecisions} disabled={outDecisions && outCount === 1} onChange={(e) => setOutDecisions(e.target.checked)} />
				{t("catalog.model_form.output_decisions")}
			</label>
		</div>
	</div>
	<label className="form-row">{t("catalog.model_form.visibility_label")}
		<select value={visibility} onChange={(e) => setVisibility(e.target.value)}>
			<option value="visible">visible</option>
			<option value="hidden">hidden</option>
		</select>
	</label>
	{existing && (
        <div className="form-row cat-span">
          {t("catalog.model_form.icon_label")}
          <IconPicker
            value={existing.logo}
            valueDark={existing.logo_dark}
            inherited={familyInheritedIcon(familyId, families, genealogies)}
            onSelect={(slug, dark) => onIconSelect(existing.id, existing, slug, dark)}
            onClear={(dark) => onIconClear(existing.id, existing, dark)}
            onUpload={(file, dark) => onIconUpload(existing.id, file, dark)}
          />
        </div>
      )}
      <div className="form-actions cat-span">
        <button className="btn" onClick={onCancel}>{t("catalog.model_form.cancel")}</button>
        <SaveButton pending={pending} isError={isError} disabled={pending || !name} onClick={submit} label={existing ? undefined : t("common:save_button.create")} />
      </div>
    </div>
  );
}

// ── Variants sub-list (inline under Models) ─────────────────────────────────

function VariantsSubList({
  modelId,
  variants,
  artifacts,
  quantizations,
  formats,
  canAdmin,
}: {
  modelId: number;
  variants: CatalogVariant[];
  artifacts: CatalogArtifact[];
  quantizations: { id: number; name: string }[];
  formats: { id: number; name: string }[];
  canAdmin: boolean;
}) {
  const { t } = useTranslation("settings");
  const createVar = useCreateCatalogVariant();
  const deleteVar = useDeleteCatalogVariant();
  const [creating, setCreating] = useState(false);
  const { error, showError, clearError } = useErrorState();

  const [varName, setVarName] = useState("");
  const [derivationType, setDerivationType] = useState("base");
  const [sourceVariantId, setSourceVariantId] = useState(0);
  const [trainedCtx, setTrainedCtx] = useState(0);
  const [isAbliterated, setIsAbliterated] = useState(false);
  const [abliterationQuality, setAbliterationQuality] = useState("");

  function submitVariant() {
    clearError();
    createVar.mutate(
      {
        model_id: modelId,
        name: varName,
        derivation_type: derivationType,
        source_variant_id: sourceVariantId,
        trained_ctx: trainedCtx,
        is_abliterated: isAbliterated,
        abliteration_quality: abliterationQuality,
      },
      {
        onSuccess: () => { setCreating(false); setVarName(""); setDerivationType("base"); setSourceVariantId(0); setTrainedCtx(0); setIsAbliterated(false); setAbliterationQuality(""); },
        onError: showError,
      },
    );
  }

  function deleteVariant(id: number) {
    deleteVar.mutate(id, { onError: showError });
  }

  return (
    <div style={{ marginLeft: 24, marginBottom: 10, padding: "8px 12px", borderLeft: "2px solid var(--border)", fontSize: 12 }}>
      {error && <div className="error-note" style={{ marginBottom: 8 }}>{error}</div>}
      {variants.length === 0 && !creating && <div className="empty-note" style={{ padding: "6px" }}>{t("catalog.variants.empty")}</div>}
      {variants.map((v) => {
        const vArtifacts = artifacts.filter((a) => a.variant_id === v.id);
        return (
          <div key={v.id} style={{ padding: "6px 0", borderBottom: "1px solid var(--border)" }}>
            <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
              <span style={{ fontWeight: 600 }}>{v.name}</span>
              {v.derivation_type && v.derivation_type !== "base" && <span className="chip">{v.derivation_type}</span>}
              {v.is_abliterated && <span className="chip" style={{ color: "var(--warn)" }}>{t("catalog.variants.abliterated_chip")}</span>}
              {v.trained_ctx > 0 && <span style={{ fontFamily: "var(--mono)", fontSize: 10.5, color: "var(--text-mute)" }}>ctx:{v.trained_ctx.toLocaleString()}</span>}
              {canAdmin && (
                <ConfirmButton
                  className="btn"
                  style={{ fontSize: 10.5, padding: "2px 6px", marginLeft: "auto" }}
                  pending={deleteVar.isPending}
                  onConfirm={() => deleteVariant(v.id)}
                  warning={t("catalog.variants.delete_confirm", { name: v.name })}
                />
              )}
            </div>
            {vArtifacts.length > 0 && (
              <div style={{ marginLeft: 12, marginTop: 4, fontSize: 11, color: "var(--text-dim)" }}>
                {vArtifacts.map((a) => {
                  const q = quantizations.find((q) => q.id === a.quantization_id);
                  const f = formats.find((f) => f.id === a.format_id);
                  return (
                    <div key={a.id} style={{ display: "flex", gap: 6, fontFamily: "var(--mono)", fontSize: 10.5, padding: "2px 0" }}>
                      <span className="cat-mute">{a.artifact_type}:</span>
                      <span className="cat-flex-dim">{a.file_path}</span>
                      {q && <span className="chip cat-note-2xs">{q.name}</span>}
                      {f && <span className="chip cat-note-2xs">{f.name}</span>}
                      {a.missing && <span style={{ color: "var(--crit)" }}>{t("catalog.variants.missing_label")}</span>}
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        );
      })}
      {creating && (
        <div className="form-grid" style={{ marginTop: 8, gridTemplateColumns: "1fr 1fr 1fr" }}>
          <label className="form-row">{t("catalog.variants.name_label")}
            <input value={varName} placeholder={t("catalog.variants.name_placeholder")} onChange={(e) => setVarName(e.target.value)} />
          </label>
          <label className="form-row">{t("catalog.variants.derivation_label")}
            <select value={derivationType} onChange={(e) => setDerivationType(e.target.value)}>
              {["base", "abliteration", "finetune", "merge", "mtp-head-add", "uncensor"].map((d) => <option key={d} value={d}>{d}</option>)}
            </select>
          </label>
          <label className="form-row">{t("catalog.variants.source_variant_label")}
            <select value={sourceVariantId} onChange={(e) => setSourceVariantId(Number(e.target.value))}>
              <option value={0}>{t("catalog.model_form.none_option")}</option>
              {variants.map((v) => <option key={v.id} value={v.id}>{v.name}</option>)}
            </select>
          </label>
          <label className="form-row">{t("catalog.variants.trained_ctx_label")}
            <input type="number" min={0} value={trainedCtx} placeholder="131072" onChange={(e) => setTrainedCtx(Number(e.target.value))} />
          </label>
          <label className="form-row cat-hrow">
            <input type="checkbox" checked={isAbliterated} onChange={(e) => setIsAbliterated(e.target.checked)} />
            {t("catalog.variants.abliterated_checkbox")}
          </label>
          <label className="form-row">{t("catalog.variants.abliteration_quality_label")}
            <input value={abliterationQuality} placeholder={t("catalog.variants.abliteration_quality_placeholder")} onChange={(e) => setAbliterationQuality(e.target.value)} />
          </label>
          <div className="form-actions cat-span">
            <button className="btn" onClick={() => { setCreating(false); clearError(); }}>{t("catalog.variants.cancel")}</button>
            <button className="btn primary" disabled={createVar.isPending || !varName} onClick={submitVariant}>{t("catalog.variants.create")}</button>
          </div>
        </div>
      )}
      {canAdmin && !creating && (
        <button className="btn" style={{ fontSize: 11, padding: "4px 8px", marginTop: 6 }} onClick={() => { setCreating(true); clearError(); }}>{t("catalog.variants.add_button")}</button>
      )}
    </div>
  );
}

// ── Notes ────────────────────────────────────────────────────────────────────

function NotesSection({ canAdmin }: { canAdmin: boolean }) {
  const { t } = useTranslation("settings");
  const notes = useCatalogNotes();
  const models = useCatalogModels();
  const configs = useCatalogConfigs();
  const offerings = useCatalogOfferings();
  const create = useCreateCatalogNote();
  const remove = useDeleteCatalogNote();

  const [creating, setCreating] = useState(false);
  const { error, showError, clearError } = useErrorState();

  const [subjectType, setSubjectType] = useState("model");
  const [subjectId, setSubjectId] = useState(0);
  const [author, setAuthor] = useState("");
  const [body, setBody] = useState("");

  const list = notes.data ?? [];

  function submit() {
    clearError();
    create.mutate(
      { subject_type: subjectType, subject_id: subjectId, author, body },
      {
        onSuccess: () => { setCreating(false); setSubjectType("model"); setSubjectId(0); setAuthor(""); setBody(""); },
        onError: showError,
      },
    );
  }

  function handleDelete(id: number) {
    remove.mutate(id, { onError: showError });
  }

  if (notes.isError) {
    return <div className="empty-note">{t("catalog.catalog_unavailable")}</div>;
  }

  const subjectOptions: { id: number; name: string }[] = (() => {
    switch (subjectType) {
      case "model": return (models.data ?? []).map((m: CatalogModel) => ({ id: m.id, name: m.name }));
      case "config": return (configs.data ?? []).map((c: CatalogConfig) => ({ id: c.id, name: c.name }));
      case "offering": return (offerings.data ?? []).map((o: CatalogOffering) => ({ id: o.id, name: o.wire_model }));
      default: return [];
    }
  })();

  return (
    <>
      {error && <div className="error-note cat-mb3">{error}</div>}

      {creating && (
        <div className="form-grid cat-mt1">
          <label className="form-row">{t("catalog.notes.subject_type_label")}
            <select value={subjectType} onChange={(e) => { setSubjectType(e.target.value); setSubjectId(0); }}>
              <option value="model">model</option>
              <option value="config">config</option>
              <option value="offering">offering</option>
            </select>
          </label>
          <label className="form-row">{t("catalog.notes.subject_label")}
            <select value={subjectId} onChange={(e) => setSubjectId(Number(e.target.value))}>
              <option value={0}>{t("catalog.config_form.select_ellipsis")}</option>
              {subjectOptions.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
            </select>
          </label>
          <label className="form-row">{t("catalog.notes.author_label")}
            <input value={author} placeholder={t("catalog.notes.author_placeholder")} onChange={(e) => setAuthor(e.target.value)} />
          </label>
          <label className="form-row cat-span">{t("catalog.notes.body_label")}
            <textarea value={body} rows={3} onChange={(e) => setBody(e.target.value)} />
          </label>
          <div className="form-actions cat-span">
            <button className="btn" onClick={() => { setCreating(false); clearError(); }}>{t("catalog.notes.cancel")}</button>
            <button className="btn primary" disabled={create.isPending || !subjectId || !author || !body} onClick={submit}>{t("catalog.notes.create")}</button>
          </div>
        </div>
      )}

      {!creating && (
        <div className="cat-table">
          <div className="qrow cat-mini-eyebrow">
            <span className="cat-w100">{t("catalog.notes.col_subject")}</span>
            <span className="cat-w100">{t("catalog.notes.col_author")}</span>
            <span>{t("catalog.notes.col_body")}</span>
          </div>
          {list.length === 0 && <div className="empty-note">{t("catalog.notes.empty")}</div>}
          {list.map((n) => {
            const subj = subjectLabel(n.subject_type, n.subject_id, models.data ?? [], [], configs.data ?? [], offerings.data ?? []);
            return (
              <div className="qrow" key={n.id} style={{ alignItems: "flex-start", flexDirection: "column", gap: 4 }}>
                <div style={{ display: "flex", gap: 10, width: "100%" }}>
                  <span style={{ width: 100, fontSize: 11, color: "var(--text-dim)" }}>{t("catalog.notes.subject_prefix", { type: n.subject_type, subject: subj })}</span>
                  <span style={{ width: 100, fontSize: 11, color: "var(--cool)" }}>{n.author}</span>
                  <span style={{ flex: 1, fontSize: 11, color: "var(--text-dim)" }}>{n.body}</span>
                  {canAdmin && (
                    <ConfirmButton
                      className="btn"
                      style={{ fontSize: 10.5, padding: "2px 6px" }}
                      pending={remove.isPending}
                      onConfirm={() => handleDelete(n.id)}
                      warning={t("catalog.notes.delete_confirm")}
                    />
                  )}
                </div>
              </div>
            );
          })}
          {canAdmin && (
            <button className="btn cat-mt3" onClick={() => { setCreating(true); clearError(); }}>{t("catalog.notes.add_button")}</button>
          )}
        </div>
      )}
    </>
  );
}

// ── Services ─────────────────────────────────────────────────────────────────

function ServicesSection({ canAdmin }: { canAdmin: boolean }) {
  const { t } = useTranslation("settings");
  const services = useCatalogServices();
  const create = useCreateCatalogService();
  const update = useUpdateCatalogService();
  const remove = useDeleteCatalogService();

  const [editing, setEditing] = useState<number | "new" | null>(null);
  const { error, showError, clearError } = useErrorState();

  const list = services.data ?? [];
  const editingService = editing === "new" ? null : list.find((s) => s.id === editing);

  function handleSubmit(draft: Partial<CatalogService>, id?: number) {
    clearError();
    // Sprint K: delayed close so SaveButton's flash has time to paint.
    if (id) {
      update.mutate({ id, s: draft }, {
        onSuccess: () => setTimeout(() => setEditing(null), 700),
        onError: showError,
      });
    } else {
      create.mutate(draft, {
        onSuccess: () => setTimeout(() => setEditing(null), 700),
        onError: showError,
      });
    }
  }

  function handleDelete(id: number) {
    remove.mutate(id, { onError: showError });
  }

  if (services.isError) {
    return <div className="empty-note">{t("catalog.catalog_unavailable")}</div>;
  }

  return (
    <>
      {error && <div className="error-note cat-mb3">{error}</div>}

      {editing !== null ? (
        <ServiceForm
          key={editingService?.id ?? "new"}
          existing={editingService ?? undefined}
          onSubmit={handleSubmit}
          onCancel={() => { setEditing(null); clearError(); }}
          pending={create.isPending || update.isPending}
          isError={!!error}
        />
      ) : (
        <div className="cat-table">
          <div className="qrow cat-mini-eyebrow">
            <span className="cat-w120">{t("catalog.services.col_name")}</span>
            <span className="cat-w120">{t("catalog.services.col_label")}</span>
            <span className="cat-w60">{t("catalog.services.col_unit")}</span>
            <span>{t("catalog.services.col_description")}</span>
          </div>
          {list.length === 0 && <div className="empty-note">{t("catalog.services.empty")}</div>}
          {list.map((s) => (
            <div className="qrow cat-align-start" key={s.id}>
              <span style={{ width: 120, fontFamily: "var(--mono)", fontSize: 12 }}>
                {s.icon && <span style={{ marginRight: 4 }}>{s.icon}</span>}
                {s.name}
              </span>
              <span style={{ width: 120, fontSize: 12, fontWeight: 600 }}>{s.label}</span>
              <span style={{ width: 60, fontSize: 11, color: "var(--text-dim)" }}>{s.unit || "—"}</span>
              <span className="cat-xs-dim-flex">{s.description || "—"}</span>
              {canAdmin && (
                <div className="actions cat-ml-auto-row">
                  <button className="btn cat-chip-btn" onClick={() => { setEditing(s.id); clearError(); }}>{t("catalog.services.edit")}</button>
                  <ConfirmButton
                    className="btn cat-chip-btn"
                    pending={remove.isPending}
                    onConfirm={() => handleDelete(s.id)}
                    warning={t("catalog.services.delete_confirm", { name: s.name })}
                  />
                </div>
              )}
            </div>
          ))}
          {canAdmin && (
            <button className="btn cat-mt3" onClick={() => { setEditing("new"); clearError(); }}>
              {t("catalog.services.new_button")}
            </button>
          )}
        </div>
      )}
    </>
  );
}

function ServiceForm({
  existing,
  onSubmit,
  onCancel,
  pending,
  isError = false,
}: {
  existing?: CatalogService;
  onSubmit: (draft: Partial<CatalogService>, id?: number) => void;
  onCancel: () => void;
  pending: boolean;
  isError?: boolean;
}) {
  const { t } = useTranslation("settings");
  const [name, setName] = useState(existing?.name ?? "");
  const [label, setLabel] = useState(existing?.label ?? "");
  const [description, setDescription] = useState(existing?.description ?? "");
  const [icon, setIcon] = useState(existing?.icon ?? "");
  const [color, setColor] = useState(existing?.color ?? "");
  const [unit, setUnit] = useState(existing?.unit ?? "");
  const [healthCheck, setHealthCheck] = useState(existing?.health_check ?? "{}");

  function submit() {
    onSubmit(
      { name, label, description, icon, color, unit, health_check: healthCheck },
      existing?.id,
    );
  }

  return (
    <div className="form-grid cat-mt1">
      <label className="form-row">{t("catalog.services.name_label")}
        <input value={name} placeholder="comfyui" onChange={(e) => setName(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.services.label_label")}
        <input value={label} placeholder="ComfyUI" onChange={(e) => setLabel(e.target.value)} />
      </label>
      <label className="form-row cat-span">{t("catalog.services.description_label")}
        <input value={description} placeholder={t("catalog.services.description_placeholder")} onChange={(e) => setDescription(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.services.icon_label")}
        <input value={icon} placeholder="🎨" onChange={(e) => setIcon(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.services.color_label")}
        <input value={color} placeholder="#76b900" onChange={(e) => setColor(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.services.unit_label")}
        <input value={unit} placeholder={t("catalog.services.unit_placeholder")} onChange={(e) => setUnit(e.target.value)} />
      </label>
      <label className="form-row">{t("catalog.services.health_check_label")}
        <input value={healthCheck} placeholder="{}" onChange={(e) => setHealthCheck(e.target.value)} />
      </label>
      <div className="form-actions cat-span">
        <button className="btn" onClick={onCancel}>{t("catalog.services.cancel")}</button>
        <SaveButton pending={pending} isError={isError} disabled={pending || !name || !label} onClick={submit} label={existing ? undefined : t("common:save_button.create")} />
      </div>
    </div>
  );
}
