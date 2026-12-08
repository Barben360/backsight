-- Metrics index schema, migration 0009: the kind of a shown or retired
-- memory (decision 0096 §2). Additive: every row of the earlier tables is
-- kept. The kinds column (a journal item's or retirement's `kinds`: the
-- memory's kind words, sorted, joined by "+", such as decision+state) is
-- added to shows, recalls and retirements; a row ingested before has NULL,
-- as a line written before the field has no kinds, so an index migrated
-- from 0008 equals a fresh build. NULL is a memory of unknown kind, never
-- a kind. Types as 0001's header.

ALTER TABLE shows ADD COLUMN kinds TEXT;
ALTER TABLE recalls ADD COLUMN kinds TEXT;
ALTER TABLE retirements ADD COLUMN kinds TEXT;
