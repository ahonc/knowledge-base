-- +micrate Up

-- Make handbook membership explicit instead of inferring it from assets.
--
-- The first cut derived the topic list from asset paths (docs/<project>/assets/),
-- which quietly required every topic to own graphics. That works for climate,
-- where denial is quantitative and a chart settles it, and fails for covid, where
-- the rebuttal is usually a paper rather than a picture. A topic whose best
-- ammunition is a citation would simply not have appeared.
--
-- One nullable column carries both facts: non-null means "this project is a
-- handbook topic", and the value is its accent. The two are deliberately fused
-- because they answer the same question — a topic without a tint has no home on
-- the page, and a tint on a non-topic has nothing to colour.
--
-- Accent is a CSS colour, stored rather than hardcoded so adding a topic stays a
-- data change. Each topic gets a hint of its own (navy for climate, red for
-- covid, yellow for ukraine) — enough to tell pages apart at a glance, not a
-- separate theme per topic.
ALTER TABLE projects ADD COLUMN handbook_accent text;

CREATE INDEX projects_handbook_idx ON projects (handbook_accent) WHERE handbook_accent IS NOT NULL;

-- +micrate Down

DROP INDEX IF EXISTS projects_handbook_idx;
ALTER TABLE projects DROP COLUMN handbook_accent;
