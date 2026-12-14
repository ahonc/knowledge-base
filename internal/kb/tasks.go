package kb

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Board columns and priorities, mirroring the CHECK constraints in the
// kb-mcp tickets migration. Validation happens here so a bad value fails
// with a domain error instead of a Postgres constraint violation.
var (
	TicketStatuses   = map[string]bool{"new": true, "backlog": true, "in_progress": true, "done": true}
	TicketPriorities = map[string]bool{"low": true, "medium": true, "high": true}
	ItemStatuses     = map[string]bool{"open": true, "done": true, "dropped": true}
)

// InvalidInputError is a domain-friendly bad-input error (the Crystal port's
// ArgumentError — distinct from WriteSide's markdown ValidationError). The
// MCP layer renders it as a clean "Error: ..." result.
type InvalidInputError struct{ Message string }

func (e *InvalidInputError) Error() string { return e.Message }

func invalid(format string, args ...any) error {
	return &InvalidInputError{Message: fmt.Sprintf(format, args...)}
}

// NotFoundError means the ref or id named nothing live in the database. It is
// distinct from InvalidInputError so the MCP layer can phrase "no such X"
// separately from "bad input".
type NotFoundError struct{ Message string }

func (e *NotFoundError) Error() string { return e.Message }

func notFound(format string, args ...any) error {
	return &NotFoundError{Message: fmt.Sprintf(format, args...)}
}

// Ticket is a board ticket. Listings (ListTickets) populate every field
// except Body; only ReadTicket loads the body. The Archived flag lets a
// caller distinguish a soft-deleted ticket from an unknown ref.
type Ticket struct {
	TicketID int64
	Ref      string // "<project>-NNN", computed on read, never stored
	Project  string
	Number   int32
	Title    string
	Body     string
	Status   string
	Priority string
	Position int32
	Tags     []string
	Archived bool
}

// IssueRef renders a per-project issue number the way both tiers (items and
// tickets) display it: `<project>-NNN`, zero-padded to three digits.
func IssueRef(project string, number int32) string {
	return fmt.Sprintf("%s-%03d", project, number)
}

// ParseRef parses `<project>-NNN` back into its parts. Project names contain
// dashes (`ski-resort-tycoon-042`), so split on the LAST dash and require the
// tail to be all digits — anything else is not a ref.
func ParseRef(ref string) (project string, number int32, ok bool, parseErr error) {
	idx := strings.LastIndex(ref, "-")
	if idx <= 0 {
		return "", 0, false, nil
	}
	tail := ref[idx+1:]
	if tail == "" {
		return "", 0, false, nil
	}
	var n int64
	for _, c := range tail {
		if c < '0' || c > '9' {
			return "", 0, false, nil
		}
		n = n*10 + int64(c-'0')
		if n > math.MaxInt32 {
			// Crystal's String#to_i raises ArgumentError here; propagate the
			// same message instead of wrapping onto an unrelated low number or
			// silently treating the ref as unknown.
			return "", 0, false, invalid("Invalid Int32: %q", tail)
		}
	}
	return ref[:idx], int32(n), true, nil
}

// nextNumberSQL allocates the project's next human number. Items and tickets
// SHARE this counter, which is what keeps both tiers in one ref series.
//
// `GREATEST` rather than a bare `last_number + 1`, because the counter is
// only a cache of "highest number handed out", and anything that relocates
// rows between projects can leave it behind what the tables actually hold
// (the Crystal merge_projects once did exactly that and bricked kb_item_add
// on duplicate key). Reading the real maxima costs two index lookups on
// tables written a handful of times a day and makes the failure impossible
// however the drift arises.
const nextNumberSQL = `
INSERT INTO ticket_counters (project_id, last_number)
VALUES ($1, GREATEST(
  1,
  coalesce((SELECT max(number) FROM items   WHERE project_id = $1), 0) + 1,
  coalesce((SELECT max(number) FROM tickets WHERE project_id = $1), 0) + 1))
ON CONFLICT (project_id) DO UPDATE SET last_number = GREATEST(
  ticket_counters.last_number + 1,
  coalesce((SELECT max(number) FROM items   WHERE project_id = $1), 0) + 1,
  coalesce((SELECT max(number) FROM tickets WHERE project_id = $1), 0) + 1)
RETURNING last_number`

// CreateTicket creates a ticket and returns its human ref and id: resolves
// (or creates) the project, atomically bumps that project's monotonic counter
// for the human number, appends the card to the end of its status column,
// and wires tags. Empty status/priority default to "new"/"medium".
func (r *Repo) CreateTicket(ctx context.Context, project, title, body, status, priority string, tags []string) (ref string, id int64, err error) {
	if status == "" {
		status = "new"
	}
	if priority == "" {
		priority = "medium"
	}
	if !TicketStatuses[status] {
		return "", 0, invalid("invalid status: %s", status)
	}
	if !TicketPriorities[priority] {
		return "", 0, invalid("invalid priority: %s", priority)
	}

	// Don't clobber an existing project's kind; "idea" is filed as a document.
	pid, found, err := r.ProjectID(ctx, project)
	if err != nil {
		return "", 0, err
	}
	if !found {
		kind := "coding"
		if project == "idea" {
			kind = "document"
		}
		if pid, err = r.UpsertProjectWithKind(ctx, project, kind, ""); err != nil {
			return "", 0, err
		}
	}
	tagsText := strings.Join(tags, " ")

	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("create ticket tx: %w", err)
	}
	defer tx.Rollback(ctx)

	var number, pos int32
	if err := tx.QueryRow(ctx, nextNumberSQL, pid).Scan(&number); err != nil {
		return "", 0, fmt.Errorf("allocate ticket number: %w", err)
	}
	if err := tx.QueryRow(ctx,
		`SELECT coalesce(max(position) + 1, 0) FROM tickets WHERE status = $1 AND archived_at IS NULL`,
		status).Scan(&pos); err != nil {
		return "", 0, fmt.Errorf("ticket column position: %w", err)
	}
	var tid int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO tickets (project_id, number, title, body, status, priority, position, search_tsv)
		 VALUES ($1, $2, $3, $4, $5, $6, $7,
		   setweight(to_tsvector('english', unaccent($3)), 'A') ||
		   setweight(to_tsvector('english', unaccent($8)), 'B') ||
		   setweight(to_tsvector('english', unaccent($4)), 'D'))
		 RETURNING ticket_id`,
		pid, number, title, body, status, priority, pos, tagsText).Scan(&tid); err != nil {
		return "", 0, fmt.Errorf("insert ticket: %w", err)
	}
	if err := insertTicketTags(ctx, tx, tid, tags); err != nil {
		return "", 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", 0, fmt.Errorf("commit ticket: %w", err)
	}
	return IssueRef(project, number), tid, nil
}

// insertTicketTags wires a replacement tag set for one ticket inside tx:
// deduped, skipping empties, inserting into the shared tag registry first.
func insertTicketTags(ctx context.Context, tx pgx.Tx, ticketID int64, tags []string) error {
	seen := map[string]bool{}
	for _, tag := range tags {
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		if _, err := tx.Exec(ctx, `INSERT INTO tags (name) VALUES ($1) ON CONFLICT (name) DO NOTHING`, tag); err != nil {
			return fmt.Errorf("insert tag %q: %w", tag, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO ticket_tags (ticket_id, tag_name) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
			ticketID, tag); err != nil {
			return fmt.Errorf("link tag %q: %w", tag, err)
		}
	}
	return nil
}

const ticketCols = `t.ticket_id, p.name, t.number, t.title, t.status, t.priority, t.position`

// ListTickets returns live tickets for MCP listing, optionally scoped to a
// project and/or status (empty string = no filter), ordered by column then
// in-column position. Body is not loaded.
func (r *Repo) ListTickets(ctx context.Context, project, status string) ([]Ticket, error) {
	limit := 100
	conds := []string{"t.archived_at IS NULL"}
	var args []any
	if project != "" {
		args = append(args, project)
		conds = append(conds, fmt.Sprintf("p.name = $%d", len(args)))
	}
	if status != "" {
		args = append(args, status)
		conds = append(conds, fmt.Sprintf("t.status = $%d", len(args)))
	}
	query := `SELECT ` + ticketCols + ` FROM tickets t JOIN projects p ON p.project_id = t.project_id ` +
		`WHERE ` + strings.Join(conds, " AND ") +
		fmt.Sprintf(` ORDER BY t.status, t.position, t.ticket_id LIMIT %d`, limit)
	rows, err := r.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list tickets: %w", err)
	}
	type row struct {
		id       int64
		project  string
		number   int32
		title    string
		status   string
		priority string
		position int32
	}
	var raw []row
	for rows.Next() {
		var rw row
		if err := rows.Scan(&rw.id, &rw.project, &rw.number, &rw.title, &rw.status, &rw.priority, &rw.position); err != nil {
			rows.Close()
			return nil, fmt.Errorf("list tickets: %w", err)
		}
		raw = append(raw, rw)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tickets: %w", err)
	}
	// Tags are fetched per ticket only after the rows are materialized:
	// a nested query inside an open result set would need a second connection.
	out := make([]Ticket, 0, len(raw))
	for _, rw := range raw {
		tags, err := r.TicketTags(ctx, rw.id)
		if err != nil {
			return nil, err
		}
		out = append(out, Ticket{
			TicketID: rw.id, Ref: IssueRef(rw.project, rw.number), Project: rw.project,
			Number: rw.number, Title: rw.title, Status: rw.status, Priority: rw.priority,
			Position: rw.position, Tags: tags,
		})
	}
	return out, nil
}

// TicketTags lists a ticket's tags in name order.
func (r *Repo) TicketTags(ctx context.Context, ticketID int64) ([]string, error) {
	rows, err := r.Pool.Query(ctx,
		`SELECT tag_name FROM ticket_tags WHERE ticket_id = $1 ORDER BY tag_name`, ticketID)
	if err != nil {
		return nil, fmt.Errorf("ticket tags: %w", err)
	}
	defer rows.Close()
	tags := []string{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, fmt.Errorf("ticket tags: %w", err)
		}
		tags = append(tags, t)
	}
	return tags, rows.Err()
}

// TicketIDByRef resolves a human ref ("<project>-<number>") to a ticket_id,
// splitting on the LAST hyphen so project names containing hyphens still
// resolve. Returns 0 when the ref is malformed or unknown.
func (r *Repo) TicketIDByRef(ctx context.Context, ref string) (int64, error) {
	// Ticket refs are deliberately more lenient than item refs because Crystal
	// uses String#to_i? here: even an overflowing numeric tail is just an
	// invalid/unknown ticket ref. Item refs use the strict shared ParseRef and
	// raise the equivalent of Crystal's String#to_i overflow error.
	project, number, ok, _ := ParseRef(ref)
	if !ok {
		return 0, nil
	}
	var id int64
	err := r.Pool.QueryRow(ctx,
		`SELECT t.ticket_id FROM tickets t JOIN projects p ON p.project_id = t.project_id
		 WHERE p.name = $1 AND t.number = $2`, project, number).Scan(&id)
	if isNoRows(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("ticket ref %q: %w", ref, err)
	}
	return id, nil
}

// ReadTicket loads a full ticket, body included, by its human ref (e.g.
// "kb-mcp-304"). Archived tickets are returned with Archived set — the
// caller decides how to treat a soft-deleted ticket. Returns (nil, nil) when
// the ref is malformed or names no ticket.
func (r *Repo) ReadTicket(ctx context.Context, ref string) (*Ticket, error) {
	id, err := r.TicketIDByRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	if id == 0 {
		return nil, nil
	}
	return r.readTicketID(ctx, id)
}

// readTicketID loads a full ticket by surrogate id. Returns (nil, nil) when
// no such ticket exists.
func (r *Repo) readTicketID(ctx context.Context, ticketID int64) (*Ticket, error) {
	var t Ticket
	err := r.Pool.QueryRow(ctx,
		`SELECT t.ticket_id, p.name, t.number, t.title, t.body, t.status, t.priority, (t.archived_at IS NOT NULL)
		 FROM tickets t JOIN projects p ON p.project_id = t.project_id WHERE t.ticket_id = $1`,
		ticketID).Scan(&t.TicketID, &t.Project, &t.Number, &t.Title, &t.Body, &t.Status, &t.Priority, &t.Archived)
	if isNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ticket %d: %w", ticketID, err)
	}
	t.Ref = IssueRef(t.Project, t.Number)
	if t.Tags, err = r.TicketTags(ctx, ticketID); err != nil {
		return nil, err
	}
	return &t, nil
}

// TicketUpdate carries the optional fields of UpdateTicket. Nil means
// unchanged; a non-nil Tags pointer REPLACES the tag set (empty slice clears).
type TicketUpdate struct {
	Title    *string   // new title
	Body     *string   // new markdown body
	Status   *string   // new|backlog|in_progress|done
	Priority *string   // low|medium|high
	Tags     *[]string // replacement tag set; empty slice clears all tags
}

// UpdateTicket edits a ticket identified by ref (e.g. "xnet-3") or, when ref
// is empty, by raw ticketID. Only the given fields change; the search vector
// is rebuilt when title/body/tags move. Unknown ticket: *NotFoundError.
func (r *Repo) UpdateTicket(ctx context.Context, ref string, ticketID *int64, in TicketUpdate) error {
	id, err := resolveTarget(ctx, ref, ticketID, r.TicketIDByRef)
	if err != nil {
		return err
	}
	if id == 0 {
		return notFound("no ticket with ref %q", ref)
	}
	if in.Status != nil && !TicketStatuses[*in.Status] {
		return invalid("invalid status: %s", *in.Status)
	}
	if in.Priority != nil && !TicketPriorities[*in.Priority] {
		return invalid("invalid priority: %s", *in.Priority)
	}
	var exists bool
	if err := r.Pool.QueryRow(ctx,
		`SELECT exists(SELECT 1 FROM tickets WHERE ticket_id = $1)`, id).Scan(&exists); err != nil {
		return fmt.Errorf("check ticket %d: %w", id, err)
	}
	if !exists {
		return notFound("no ticket with id %d.", id)
	}

	if in.Title != nil || in.Body != nil || in.Tags != nil {
		var curTitle, curBody string
		if err := r.Pool.QueryRow(ctx,
			`SELECT title, body FROM tickets WHERE ticket_id = $1`, id).Scan(&curTitle, &curBody); err != nil {
			return fmt.Errorf("current ticket %d: %w", id, err)
		}
		newTitle, newBody := curTitle, curBody
		if in.Title != nil {
			newTitle = *in.Title
		}
		if in.Body != nil {
			newBody = *in.Body
		}
		var tags []string
		if in.Tags != nil {
			tags = *in.Tags
		} else {
			var err error
			if tags, err = r.TicketTags(ctx, id); err != nil {
				return err
			}
		}
		if _, err := r.Pool.Exec(ctx,
			`UPDATE tickets SET title = $1, body = $2, search_tsv =
			   setweight(to_tsvector('english', unaccent($1)), 'A') ||
			   setweight(to_tsvector('english', unaccent($3)), 'B') ||
			   setweight(to_tsvector('english', unaccent($2)), 'D')
			 WHERE ticket_id = $4`,
			newTitle, newBody, strings.Join(tags, " "), id); err != nil {
			return fmt.Errorf("update ticket %d: %w", id, err)
		}
	}
	if in.Status != nil {
		if _, err := r.Pool.Exec(ctx, `UPDATE tickets SET status = $1 WHERE ticket_id = $2`, *in.Status, id); err != nil {
			return fmt.Errorf("update ticket %d status: %w", id, err)
		}
	}
	if in.Priority != nil {
		if _, err := r.Pool.Exec(ctx, `UPDATE tickets SET priority = $1 WHERE ticket_id = $2`, *in.Priority, id); err != nil {
			return fmt.Errorf("update ticket %d priority: %w", id, err)
		}
	}
	if in.Tags != nil {
		tx, err := r.Pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("update ticket %d tags tx: %w", id, err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `DELETE FROM ticket_tags WHERE ticket_id = $1`, id); err != nil {
			return fmt.Errorf("clear ticket %d tags: %w", id, err)
		}
		if err := insertTicketTags(ctx, tx, id, *in.Tags); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit ticket %d tags: %w", id, err)
		}
	}
	return nil
}

// LinkTicketChunk links a chunk to the ticket named by ref (role: "spec" for
// the defining plan section, "note" for related context — empty means
// "note"). Idempotent per pair; a re-link updates the role. Unknown ref:
// *NotFoundError.
func (r *Repo) LinkTicketChunk(ctx context.Context, ref string, chunkID int64, role string) error {
	if role == "" {
		role = "note"
	}
	if role != "spec" && role != "note" {
		return invalid("invalid link role: %s", role)
	}
	ticketID, err := r.TicketIDByRef(ctx, ref)
	if err != nil {
		return err
	}
	if ticketID == 0 {
		return notFound("no ticket with ref %q", ref)
	}
	if _, err := r.Pool.Exec(ctx,
		`INSERT INTO ticket_chunks (ticket_id, chunk_id, role) VALUES ($1, $2, $3)
		 ON CONFLICT (ticket_id, chunk_id) DO UPDATE SET role = EXCLUDED.role`,
		ticketID, chunkID, role); err != nil {
		return fmt.Errorf("link ticket %d chunk %d: %w", ticketID, chunkID, err)
	}
	return nil
}

// resolveTarget implements the ref-or-id targeting shared by the item and
// ticket tools: the ref is what listings print, so it is the common path;
// the raw id stays accepted for callers that already hold one. Returns 0
// when neither resolves to anything.
func resolveTarget(ctx context.Context, ref string, id *int64, byRef func(context.Context, string) (int64, error)) (int64, error) {
	if ref != "" {
		return byRef(ctx, ref)
	}
	if id != nil {
		return *id, nil
	}
	return 0, nil
}

// --- items (the capture tier) --------------------------------------------------

// Item is one row per distinct checkbox line per project. The capture tier
// under tickets — high volume, no board presence unless promoted via
// TicketRef. Source is the capture provenance — "plans/xnet.md § Heading" —
// resolved from the chunk link, nil when the item was added without one.
type Item struct {
	ItemID    int64
	Project   string
	Text      string
	Status    string
	Position  int32
	TicketRef *string
	LegacyRef *string
	Number    int32
	CreatedAt time.Time
	DoneAt    *time.Time
	Source    *string
}

// Ref is how the item is shown to a human: `xnet-042`. Display only — ItemID
// remains the identity, and every link still travels by id.
func (it Item) Ref() string { return IssueRef(it.Project, it.Number) }

// ItemIDByRef resolves an item ref (`xnet-042`) to its id. Returns 0 when the
// ref is malformed or names no item.
func (r *Repo) ItemIDByRef(ctx context.Context, ref string) (int64, error) {
	project, number, ok, parseErr := ParseRef(ref)
	if parseErr != nil {
		return 0, parseErr
	}
	if !ok {
		return 0, nil
	}
	var id int64
	err := r.Pool.QueryRow(ctx,
		`SELECT i.item_id FROM items i JOIN projects p ON p.project_id = i.project_id
		 WHERE p.name = $1 AND i.number = $2`, project, number).Scan(&id)
	if isNoRows(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("item ref %q: %w", ref, err)
	}
	return id, nil
}

// AddItem creates a capture-tier item in a project and returns its id.
// ticketRef (e.g. "xnet-021", empty for none) links the item to a ticket
// immediately — an unknown ticket ref is a *ValidationError, because a
// silently dropped link reads as success. legacyRef carries "P13"/"M2"-style
// references when derivable from context. chunkID records capture provenance;
// listings then show where the item came from.
//
// Dedup: one live row per (project, normalized text) — returns 0 when an
// identical live item already exists. The number comes from ticket_counters,
// which items SHARE with tickets, so promoting an item keeps its ref. A
// deduped insert still consumes a number; gaps are expected and harmless.
func (r *Repo) AddItem(ctx context.Context, project, text, ticketRef, legacyRef string, chunkID *int64) (int64, error) {
	var ticketID *int64
	if ticketRef != "" {
		tid, err := r.TicketIDByRef(ctx, ticketRef)
		if err != nil {
			return 0, err
		}
		if tid == 0 {
			return 0, invalid("unknown ticket ref '%s'.", ticketRef)
		}
		ticketID = &tid
	}
	var legacy *string
	if legacyRef != "" {
		legacy = &legacyRef
	}

	// Crystal refreshes the project row on every item capture, even when it
	// already exists. Keep that side effect: downstream project lists observe
	// capture activity, and the upsert's kind behavior is part of the inherited
	// contract however accidental it may have been.
	pid, err := r.UpsertProject(ctx, project)
	if err != nil {
		return 0, err
	}
	var id int64
	err = r.Pool.QueryRow(ctx,
		`WITH n AS (`+nextNumberSQL+`)
		 INSERT INTO items (project_id, chunk_id, text, status, position, ticket_id, legacy_ref, done_at, number)
		 SELECT $1, $2, $3, $4, $5, $6, $7, CASE WHEN $4 = 'done' THEN now() ELSE NULL END, n.last_number FROM n
		 ON CONFLICT (project_id, md5(lower(btrim(text)))) WHERE status <> 'dropped' DO NOTHING
		 RETURNING item_id`,
		pid, chunkID, text, "open", 0, ticketID, legacy).Scan(&id)
	if isNoRows(err) {
		return 0, nil // duplicate of a live item
	}
	if err != nil {
		return 0, fmt.Errorf("create item in %q: %w", project, err)
	}
	return id, nil
}

// resolveItem finds the item a call targets, by ref (`xnet-042`, the common
// path) or raw itemID. Returns 0 when neither resolves.
func (r *Repo) resolveItem(ctx context.Context, ref string, itemID *int64) (int64, error) {
	return resolveTarget(ctx, ref, itemID, r.ItemIDByRef)
}

// CheckItem marks an item done (or reopens with done=false) and returns the
// item's id for the confirmation message. No matching item: *NotFoundError.
func (r *Repo) CheckItem(ctx context.Context, ref string, itemID *int64, done bool) (int64, error) {
	id, err := r.resolveItem(ctx, ref, itemID)
	if err != nil {
		return 0, err
	}
	if id == 0 {
		return 0, notFound("pass ref (e.g. xnet-042) or item_id; no matching item found.")
	}
	status := "open"
	if done {
		status = "done"
	}
	var updated int64
	err = r.Pool.QueryRow(ctx,
		`UPDATE items SET status = $2, done_at = CASE WHEN $2 = 'done' THEN now() ELSE NULL END
		 WHERE item_id = $1 RETURNING item_id`,
		id, status).Scan(&updated)
	if isNoRows(err) {
		return 0, notFound("no item #%d.", id)
	}
	if err != nil {
		return 0, fmt.Errorf("check item %d: %w", id, err)
	}
	return id, nil
}

// DropItem drops an item (terminal triage action; dropped items vanish from
// listings) and returns its id. No matching item: *NotFoundError.
func (r *Repo) DropItem(ctx context.Context, ref string, itemID *int64) (int64, error) {
	id, err := r.resolveItem(ctx, ref, itemID)
	if err != nil {
		return 0, err
	}
	if id == 0 {
		return 0, notFound("pass ref (e.g. xnet-042) or item_id; no matching item found.")
	}
	var updated int64
	err = r.Pool.QueryRow(ctx,
		`UPDATE items SET status = 'dropped' WHERE item_id = $1 RETURNING item_id`, id).Scan(&updated)
	if isNoRows(err) {
		return 0, notFound("no item #%d.", id)
	}
	if err != nil {
		return 0, fmt.Errorf("drop item %d: %w", id, err)
	}
	return id, nil
}

// ListItems lists items, open first, then by project and position. project
// and status empty = no filter; dropped items are never listed. limit <= 0
// means the default of 200.
func (r *Repo) ListItems(ctx context.Context, project, status string, limit int) ([]Item, error) {
	if limit <= 0 {
		limit = 200
	}
	conds := []string{"i.status <> 'dropped'"}
	var args []any
	if project != "" {
		args = append(args, project)
		conds = append(conds, fmt.Sprintf("p.name = $%d", len(args)))
	}
	if status != "" {
		args = append(args, status)
		conds = append(conds, fmt.Sprintf("i.status = $%d", len(args)))
	}
	query := `SELECT i.item_id, p.name, i.text, i.status, i.position,
	  CASE WHEN t.ticket_id IS NULL THEN NULL ELSE tp.name || '-' || lpad(t.number::text, 3, '0') END,
	  i.legacy_ref, i.number, i.created_at, i.done_at, src.source
	FROM items i JOIN projects p ON p.project_id = i.project_id
	LEFT JOIN tickets t ON t.ticket_id = i.ticket_id
	LEFT JOIN projects tp ON tp.project_id = t.project_id
	LEFT JOIN LATERAL (
	  SELECT d.file_path || ' § ' || c.heading AS source
	  FROM chunks c
	  JOIN chunk_placements cp ON cp.chunk_id = c.chunk_id
	  JOIN documents d ON d.document_id = cp.document_id
	  WHERE c.chunk_id = i.chunk_id
	  ORDER BY d.file_path LIMIT 1) src ON TRUE
	WHERE ` + strings.Join(conds, " AND ") + `
	ORDER BY CASE i.status WHEN 'open' THEN 0 ELSE 1 END, p.name, i.position, i.item_id
	LIMIT ` + fmt.Sprint(limit)
	rows, err := r.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list items: %w", err)
	}
	defer rows.Close()
	items := []Item{}
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ItemID, &it.Project, &it.Text, &it.Status, &it.Position,
			&it.TicketRef, &it.LegacyRef, &it.Number, &it.CreatedAt, &it.DoneAt, &it.Source); err != nil {
			return nil, fmt.Errorf("list items: %w", err)
		}
		items = append(items, it)
	}
	return items, rows.Err()
}

// --- item triage ------------------------------------------------------------------

// TriageItem is a stale item plus the last activity date of its project.
type TriageItem struct {
	ItemID              int64
	Project             string
	Text                string
	AgeDays             int32
	ProjectLastActivity *time.Time
	Number              int32
}

func (ti TriageItem) Ref() string { return IssueRef(ti.Project, ti.Number) }

// TriageItems applies the staleness rules (2026-07-27 brainstorm, decided
// with Olek):
//
//	GROUP A — the item's PROJECT had no chunk activity in projectInactiveDays
//	GROUP B — the ITEM is itemAgeDays old but its project IS active
//
// Suggest-only: nothing is dropped here; callers review and drop manually.
func (r *Repo) TriageItems(ctx context.Context, projectInactiveDays, itemAgeDays int) (groupA, groupB []TriageItem, err error) {
	activity := map[string]*time.Time{}
	rows, err := r.Pool.Query(ctx,
		`SELECT p.name, max(c.updated_at) FROM projects p
		 JOIN documents d ON d.project_id = p.project_id
		 JOIN chunk_placements cp ON cp.document_id = d.document_id
		 JOIN chunks c ON c.chunk_id = cp.chunk_id GROUP BY p.name`)
	if err != nil {
		return nil, nil, fmt.Errorf("triage activity: %w", err)
	}
	for rows.Next() {
		var name string
		var latest *time.Time
		if err := rows.Scan(&name, &latest); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("triage activity: %w", err)
		}
		activity[name] = latest
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("triage activity: %w", err)
	}

	cutoff := time.Now().AddDate(0, 0, -projectInactiveDays)
	rows, err = r.Pool.Query(ctx,
		`SELECT i.item_id, p.name, i.text, (CURRENT_DATE - i.created_at::date)::int, i.number
		 FROM items i JOIN projects p ON p.project_id = i.project_id WHERE i.status = 'open'`)
	if err != nil {
		return nil, nil, fmt.Errorf("triage items: %w", err)
	}
	defer rows.Close()
	groupA = []TriageItem{}
	groupB = []TriageItem{}
	for rows.Next() {
		var ti TriageItem
		if err := rows.Scan(&ti.ItemID, &ti.Project, &ti.Text, &ti.AgeDays, &ti.Number); err != nil {
			return nil, nil, fmt.Errorf("triage items: %w", err)
		}
		latest := activity[ti.Project]
		ti.ProjectLastActivity = latest
		if latest == nil || latest.Before(cutoff) {
			groupA = append(groupA, ti)
		} else if ti.AgeDays >= int32(itemAgeDays) {
			groupB = append(groupB, ti)
		}
	}
	return groupA, groupB, rows.Err()
}

// Triage formats the kb_triage report: both staleness groups, 30 rows each.
// Nothing is dropped here — the tool is suggest-only by design.
func (r *Repo) Triage(ctx context.Context) (string, error) {
	groupA, groupB, err := r.TriageItems(ctx, 90, 180)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "GROUP A — project inactive 90+ days (%d):\n", len(groupA))
	for i, ti := range groupA {
		if i >= 30 {
			fmt.Fprintf(&sb, "  … +%d more\n", len(groupA)-30)
			break
		}
		last := "never"
		if ti.ProjectLastActivity != nil {
			last = "last active " + ti.ProjectLastActivity.Format("2006-01-02")
		}
		fmt.Fprintf(&sb, "  %s %s (%s)\n", ti.Ref(), truncate(ti.Text, 100), last)
	}
	fmt.Fprintf(&sb, "\nGROUP B — item 180+ days old in an active project (%d):\n", len(groupB))
	for i, ti := range groupB {
		if i >= 30 {
			fmt.Fprintf(&sb, "  … +%d more\n", len(groupB)-30)
			break
		}
		fmt.Fprintf(&sb, "  %s %s (%dd)\n", ti.Ref(), truncate(ti.Text, 100), ti.AgeDays)
	}
	return sb.String(), nil
}

// truncate clips s to n CHARACTERS — Crystal's `text[0, n]` indexes a
// UTF-8-aware string, so a byte slice here would split multi-byte runes.
func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// Todos is the kb_todos report: open (non-done) tickets and open items,
// optionally scoped to one project (empty = all projects).
func (r *Repo) Todos(ctx context.Context, project string) (string, error) {
	items, err := r.ListItems(ctx, project, "open", 300)
	if err != nil {
		return "", err
	}
	tickets, err := r.ListTickets(ctx, project, "")
	if err != nil {
		return "", err
	}
	open := tickets[:0]
	for _, t := range tickets {
		if t.Status != "done" {
			open = append(open, t)
		}
	}
	if len(items) == 0 && len(open) == 0 {
		return "No open items or tickets.", nil
	}
	var sb strings.Builder
	if len(open) > 0 {
		fmt.Fprintf(&sb, "Tickets (%d):\n", len(open))
		for _, t := range open {
			fmt.Fprintf(&sb, "  [%s] (%s/%s) %s\n", t.Ref, t.Status, t.Priority, t.Title)
		}
	}
	if len(items) > 0 {
		if len(open) > 0 {
			fmt.Fprintf(&sb, "\nItems (%d):\n", len(items))
		}
		for _, it := range items {
			fmt.Fprintf(&sb, "  %s %s", it.Ref(), truncate(it.Text, 140))
			if it.TicketRef != nil {
				fmt.Fprintf(&sb, "  (→ ticket %s)", *it.TicketRef)
			}
			if it.LegacyRef != nil {
				fmt.Fprintf(&sb, "  (%s)", *it.LegacyRef)
			}
			sb.WriteString("\n")
		}
	}
	return sb.String(), nil
}
