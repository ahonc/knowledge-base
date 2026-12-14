-- +micrate Up

-- Repair `ticket_counters` rows that had fallen behind the numbers their
-- project's tables actually hold.
--
-- `ticket_counters.last_number` is the shared item/ticket number series. It is
-- a cache of "highest number handed out", and merge_projects used to move items
-- between projects with a bare UPDATE — keeping drop's numbers and never
-- advancing keep's counter. long-talks absorbed youtube-to-kb's items that way
-- and ended up holding item 454 with a counter of 0, so every subsequent
-- kb_item_add allocated 1, 2, 3 … straight into rows that already existed and
-- failed on items_project_number_uidx. The tool was bricked for that project
-- and the error was a raw Postgres constraint violation.
--
-- merge_projects now renumbers items exactly as it renumbers tickets, and the
-- allocator (Repo::Tasks::NEXT_NUMBER_SQL) takes GREATEST of the counter and
-- both live maxima, so the drift cannot recur or bite even if it does. This
-- migration fixes the projects already damaged; without it they would each
-- self-heal on their next write, but the stored counter would keep lying about
-- the series in the meantime, and anything reading it directly would be wrong.
--
-- Idempotent: GREATEST never lowers a counter, so re-running changes nothing.

UPDATE ticket_counters tc
SET last_number = GREATEST(
  tc.last_number,
  coalesce((SELECT max(number) FROM items   WHERE project_id = tc.project_id), 0),
  coalesce((SELECT max(number) FROM tickets WHERE project_id = tc.project_id), 0));

-- A project that holds numbered rows but no counter row at all has the same
-- problem one step earlier: the first allocation would start from 1.
INSERT INTO ticket_counters (project_id, last_number)
SELECT p.project_id, GREATEST(
  coalesce((SELECT max(number) FROM items   WHERE project_id = p.project_id), 0),
  coalesce((SELECT max(number) FROM tickets WHERE project_id = p.project_id), 0))
FROM projects p
WHERE NOT EXISTS (SELECT 1 FROM ticket_counters tc WHERE tc.project_id = p.project_id)
  AND (EXISTS (SELECT 1 FROM items   WHERE project_id = p.project_id)
    OR EXISTS (SELECT 1 FROM tickets WHERE project_id = p.project_id));

-- +micrate Down

-- Deliberately empty. The Up is a data repair, not a schema change: there is no
-- "unrepaired" state worth restoring, and lowering the counters again would
-- re-break every project it fixed.
SELECT 1;
