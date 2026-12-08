-- SPDX-License-Identifier: Apache-2.0
-- The operator's verdict on one of smith's answers: 1 = good, -1 = bad, NULL = not rated. It is the only record of which answers were any good,
-- and so the seed of a test set made from real questions (docs/smith-eval-from-real-use.md). Nothing reads it to change smith's behaviour.
ALTER TABLE smith_messages ADD COLUMN rating INTEGER CHECK (rating IS NULL OR rating IN (-1, 1));
ALTER TABLE smith_messages ADD COLUMN rated_at INTEGER;
