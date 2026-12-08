import { useTranslation } from "react-i18next";
import { apiErrorMessage } from "../../lib/api";
import { useSmithMessageRate } from "../../lib/queries";
import type { SmithMessage } from "../../lib/types";

// RatingButtons — the operator's verdict on one of smith's answers. The only record of which answers were any good, so a test set can be built from
// real questions (docs/smith-eval-from-real-use.md). Clicking the active verdict clears it. Nothing reads the rating to change smith's behaviour.
export function RatingButtons({ msg }: { msg: SmithMessage }) {
  const { t } = useTranslation("common");
  const rate = useSmithMessageRate(msg.conversation_id);
  const current = msg.rating ?? 0;

  function pick(next: 1 | -1) {
    rate.mutate({ id: msg.id, rating: current === next ? 0 : next });
  }

  return (
    <div className="smith-rating" role="group" aria-label={t("smith_rating.group")}>
      <button
        type="button"
        className={`smith-rating-btn${current === 1 ? " active-good" : ""}`}
        aria-pressed={current === 1}
        disabled={rate.isPending}
        onClick={() => pick(1)}
      >
        {t("smith_rating.good")}
      </button>
      <button
        type="button"
        className={`smith-rating-btn${current === -1 ? " active-bad" : ""}`}
        aria-pressed={current === -1}
        disabled={rate.isPending}
        onClick={() => pick(-1)}
      >
        {t("smith_rating.bad")}
      </button>
      {rate.isError && <span className="error-note">{apiErrorMessage(rate.error)}</span>}
    </div>
  );
}
