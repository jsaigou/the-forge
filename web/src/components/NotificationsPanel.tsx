import { useState } from "react";
import { useTranslation } from "react-i18next";
import { BellIcon } from "./icons/BellIcon";
import { Modal } from "./Modal";
import { AskSmithButton } from "./smith/AskSmithButton";
import { apiErrorMessage } from "../lib/api";
import { appLocale, formatRelativeTime } from "../lib/format";
import {
  useAcknowledgeAllNotifications,
  useAcknowledgeNotification,
  useDismissNotification,
  useNotifications,
} from "../lib/queries";
import { useSession } from "../lib/session";
import type { NotificationItem } from "../lib/types";

// NotificationsPanel — the daemon's persisted, deduplicated alerts (collector
// hang/GTT/unit alerts, DUPLEX_LOAD_BLOCKED, ...) in one place. The data layer
// already existed (GET /api/v1/notifications, ack/dismiss/ack-all, the
// notification:new SSE event that refetches the list) but nothing rendered it,
// so an operator could only see a notification through the API or Smith.
//
// A bell in the header carries the count of notifications not yet acknowledged
// (the dismissed ones are not listed by default). Clicking opens the shared
// Modal shell (ADR-0023 contract b: focus trap, Escape, focus restore).
//
// What is translated: the title, by the daemon's stable `code`, and the
// severity label. What is not: `message` is the daemon's sentence with this
// occurrence's details (which slot, what blocked it); it is shown as detail in
// the daemon's language rather than guessed at. An unlisted code shows the raw
// code, so a future alert still renders. Acknowledge/dismiss need the operator
// role, like the endpoints themselves.

type Severity = NotificationItem["severity"];

const SEV_COLOR: Record<Severity, string> = {
  info: "var(--cool)",
  warn: "var(--warn)",
  crit: "var(--crit)",
};

function isUnread(n: NotificationItem): boolean {
  return n.acknowledged_at == null && n.dismissed_at == null;
}

// The state a row is in, as the key of its label. Dismissed wins over acknowledged: a dismissed notification is hidden whatever else happened to it.
function stateKey(n: NotificationItem): "dismissed" | "acknowledged" | "new" {
  if (n.dismissed_at != null) return "dismissed";
  if (n.acknowledged_at != null) return "acknowledged";
  return "new";
}

// The worst severity among the given notifications, for the bell's badge colour. A severity this list does not know (a future one) is ignored, so
// the badge falls back to info rather than guessing a colour for it.
const SEV_RANK: Record<Severity, number> = { info: 0, warn: 1, crit: 2 };
function worstSeverity(items: NotificationItem[]): Severity {
  return items.reduce<Severity>((worst, n) => (SEV_RANK[n.severity] > SEV_RANK[worst] ? n.severity : worst), "info");
}

// onActed runs when this row's acknowledge or dismiss succeeds, so a stale "could not acknowledge all" above the list does not contradict what just worked.
function NotificationRow({ n, canOperate, onActed }: { n: NotificationItem; canOperate: boolean; onActed: () => void }) {
  const { t } = useTranslation("notifications");
  const ack = useAcknowledgeNotification();
  const dismiss = useDismissNotification();
  const c = SEV_COLOR[n.severity] ?? "var(--text-mute)";
  const busy = ack.isPending || dismiss.isPending;
  const unread = isUnread(n);
  const title = t(`codes.${n.code}.title`, { defaultValue: n.code });
  return (
    <div className="card diag-row-card" data-testid="notification-row" data-code={n.code}>
      <div className="diag-row">
        <span
          className="chip"
          style={{ color: c, borderColor: `color-mix(in srgb, ${c} 40%, var(--border))` }}
        >
          {t(`severity.${n.severity}`, { defaultValue: n.severity })}
        </span>
        {n.occurrences > 1 && <span className="chip">{t("occurrences", { count: n.occurrences })}</span>}
        <span className="diag-title" style={unread ? undefined : { opacity: 0.7 }}>{title}</span>
        {n.subject && <span className="chip">{n.subject}</span>}
        <span className="diag-stamp" title={new Date(n.last_seen * 1000).toLocaleString(appLocale())}>
          {formatRelativeTime(n.last_seen)}
        </span>
        {n.severity !== "info" && (
          <AskSmithButton
            context={[{ code: n.code, message: n.message, source: n.code, at: n.last_seen }]}
            title={t("ask_smith_title", { code: n.code })}
          />
        )}
      </div>
      <div className="diag-summary">{n.message}</div>
      <div className="diag-row">
        <span className="diag-stamp">
          {t(`state.${stateKey(n)}`)}
          {" · "}
          {t("first_seen", { when: formatRelativeTime(n.first_seen) })}
        </span>
        {canOperate && unread && (
          <button className="btn-mini" disabled={busy} onClick={() => { dismiss.reset(); ack.mutate(n.id, { onSuccess: onActed }); }}>
            {t("acknowledge")}
          </button>
        )}
        {canOperate && n.dismissed_at == null && (
          <button className="btn-mini" disabled={busy} onClick={() => { ack.reset(); dismiss.mutate(n.id, { onSuccess: onActed }); }}>
            {t("dismiss")}
          </button>
        )}
      </div>
      {/* A failed acknowledge or dismiss (403 after a role change, a 5xx, a dropped network) must say so: otherwise the button just re-enables and the click looks like it did nothing. */}
      {/* Only while the action still applies: if acknowledge-all (or another tab) acknowledged the row since, an old "could not acknowledge" would be wrong. */}
      {ack.isError && unread && (
        <div className="error-note" role="alert">{t("acknowledge_failed", { reason: apiErrorMessage(ack.error) })}</div>
      )}
      {dismiss.isError && n.dismissed_at == null && (
        <div className="error-note" role="alert">{t("dismiss_failed", { reason: apiErrorMessage(dismiss.error) })}</div>
      )}
    </div>
  );
}

function PanelBody({ onClose }: { onClose: () => void }) {
  const { t } = useTranslation("notifications");
  const { canOperate } = useSession();
  const [showDismissed, setShowDismissed] = useState(false);
  const q = useNotifications(showDismissed);
  const ackAll = useAcknowledgeAllNotifications();
  const list = (q.data?.notifications ?? []).slice().sort((a, b) => b.last_seen - a.last_seen);
  const unread = list.filter(isUnread).length;
  return (
    <Modal onClose={onClose} title={t("title")} wide>
      <div className="diag-row" style={{ marginBottom: 10 }}>
        <label style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
          <input type="checkbox" checked={showDismissed} onChange={(e) => setShowDismissed(e.target.checked)} />
          {t("show_dismissed")}
        </label>
        {canOperate && unread > 0 && (
          <button className="btn sm" disabled={ackAll.isPending} onClick={() => ackAll.mutate()}>
            {t("acknowledge_all", { count: unread })}
          </button>
        )}
      </div>
      {ackAll.isError && (
        <div className="error-note" role="alert" style={{ marginBottom: 10 }}>
          {t("acknowledge_all_failed", { reason: apiErrorMessage(ackAll.error) })}
        </div>
      )}
      {q.isError && <div className="empty-note">{t("load_failed")}</div>}
      {!q.isError && q.isLoading && <div className="empty-note">{t("loading")}</div>}
      {!q.isError && !q.isLoading && list.length === 0 && <div className="empty-note">{t("empty")}</div>}
      {list.map((n) => (
        <NotificationRow key={n.id} n={n} canOperate={canOperate} onActed={ackAll.reset} />
      ))}
      <div className="modal-actions" style={{ marginTop: 12 }}>
        <button className="btn" onClick={onClose}>{t("close")}</button>
      </div>
    </Modal>
  );
}

export function NotificationsBell() {
  const { t } = useTranslation("notifications");
  const [open, setOpen] = useState(false);
  const q = useNotifications(false);
  const unread = (q.data?.notifications ?? []).filter(isUnread);
  const worst = worstSeverity(unread);
  const label = unread.length > 0 ? t("bell_unread", { count: unread.length }) : t("bell");
  return (
    <>
      <button
        className="icon-btn"
        title={label}
        aria-label={label}
        aria-haspopup="dialog"
        onClick={() => setOpen(true)}
        style={{ position: "relative", display: "flex", alignItems: "center", justifyContent: "center", padding: 0 }}
      >
        <BellIcon />
        {unread.length > 0 && (
          <span
            data-testid="notification-count"
            style={{
              position: "absolute", top: -4, right: -4, minWidth: 16, height: 16, padding: "0 4px",
              borderRadius: 8, fontSize: 10, lineHeight: "16px", fontWeight: 700, textAlign: "center",
              color: "var(--bg, #000)", background: SEV_COLOR[worst],
            }}
          >
            {unread.length > 99 ? "99+" : unread.length}
          </span>
        )}
      </button>
      {open && <PanelBody onClose={() => setOpen(false)} />}
    </>
  );
}
