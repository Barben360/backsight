-- Metrics index schema, migration 0010: why a store was refused (issue
-- 404). Additive: every row of the earlier tables is kept. The reason
-- column (a store event's `reason`, one of the closed set the binary
-- writes, other for a value outside it) is added to tel_store; a row
-- ingested before has NULL, as a line written before the field has no
-- reason, so an index migrated from 0009 equals a fresh build. NULL is a
-- refusal of unknown reason, or a saved or updated store. Types as 0001's
-- header.

ALTER TABLE tel_store ADD COLUMN reason TEXT;
