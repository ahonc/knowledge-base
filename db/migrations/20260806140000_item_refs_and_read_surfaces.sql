-- +micrate Up

-- 1. Human-readable item refs -------------------------------------------------
--
-- Items were addressable only by their global bigserial (#5218, #11613) — a
-- number that says nothing about which project it belongs to and reads as noise
-- in tool output. Give them the per-project number tickets already have, so an
-- item renders as `xnet-42`.
--
-- The number is DISPLAY ONLY: every foreign key, every tool parameter and every
-- internal link still uses item_id. Nothing resolves by ref that could not
-- already resolve by id.
--
-- It is stored rather than computed (row_number() over the project's items)
-- because items are dropped in bulk by triage — a computed ordinal would shift
-- every survivor and silently repoint any ref written down earlier.
--
-- The counter is SHARED with tickets (ticket_counters is per-project and knows
-- nothing about the tier), so promoting an item to a ticket keeps its ref
-- instead of renaming it mid-life. Gaps are expected and fine: create_item
-- dedups on normalized text, and a rejected duplicate still consumes a number.
ALTER TABLE items ADD COLUMN number int;

COMMENT ON TABLE ticket_counters IS
  'Per-project issue counter shared by items and tickets, so a ref survives promotion.';
COMMENT ON COLUMN items.number IS
  'Per-project display number (render as <project>-NNN). Never an identity — item_id is.';

-- Backfill: number every existing item per project, oldest first, starting above
-- whatever the project's ticket counter already reached so the two tiers never
-- collide inside one project.
WITH numbered AS (
  SELECT i.item_id,
         coalesce(c.last_number, 0)
           + row_number() OVER (PARTITION BY i.project_id ORDER BY i.item_id) AS n
  FROM items i
  LEFT JOIN ticket_counters c ON c.project_id = i.project_id
)
UPDATE items i SET number = numbered.n
FROM numbered WHERE numbered.item_id = i.item_id;

-- Advance each project's counter past the numbers just handed out.
INSERT INTO ticket_counters (project_id, last_number)
SELECT project_id, max(number) FROM items GROUP BY project_id
ON CONFLICT (project_id) DO UPDATE
  SET last_number = greatest(ticket_counters.last_number, EXCLUDED.last_number);

ALTER TABLE items ALTER COLUMN number SET NOT NULL;
CREATE UNIQUE INDEX items_project_number_uidx ON items (project_id, number);

-- 2. Record reads as their own surface source ---------------------------------
--
-- chunk_surfaces recorded search/digest/related only — every hit in every
-- result set. That is an IMPRESSION, not a use: one sprawcy session chunk had
-- 11,438 of them. kb_read is the only call that means "of those hits, I chose
-- this one", and it recorded nothing, so the useful signal was the missing one.
-- With both, reads/impressions is a real usefulness ratio, and high impressions
-- with zero reads is a pruning list.
ALTER TABLE chunk_surfaces DROP CONSTRAINT chunk_surfaces_source_check;
ALTER TABLE chunk_surfaces ADD CONSTRAINT chunk_surfaces_source_check
  CHECK (source IN ('search', 'digest', 'related', 'context', 'read'));

-- +micrate Down
ALTER TABLE chunk_surfaces DROP CONSTRAINT chunk_surfaces_source_check;
DELETE FROM chunk_surfaces WHERE source = 'read';
ALTER TABLE chunk_surfaces ADD CONSTRAINT chunk_surfaces_source_check
  CHECK (source IN ('search', 'digest', 'related', 'context'));

DROP INDEX items_project_number_uidx;
ALTER TABLE items DROP COLUMN number;
