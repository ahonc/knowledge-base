package kb

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// --- usage (which knowledge actually gets used) --------------------------------
//
// The chunk_surfaces event log itself is written by CoreStore's search/read
// paths (the unexported recordSurfaces helper in search.go) — this file only
// reads it. `impressions` count appearances in search/digest/related result
// sets; `reads` count kb_read calls — the only signal that someone chose this
// chunk out of what was offered.

// UsageRow is one chunk's read/impression counts over a window.
type UsageRow struct {
	ChunkID     int64
	Kind        string
	Heading     string
	Impressions int32
	Reads       int32
}

// Usage reports chunk usage over the last `days` days. order is "reads"
// (default — most useful first), "unread" (heavily matched but never opened,
// the pruning list) or "impressions". Ordered by reads by default, because
// impressions on their own are misleading: a single session note once
// collected 11,438 of them without necessarily being opened once.
func (r *Repo) Usage(ctx context.Context, days int, order string, limit int) ([]UsageRow, error) {
	if days <= 0 {
		days = 30
	}
	if limit <= 0 {
		limit = 20
	}
	var sort string
	switch order {
	case "unread":
		sort = "reads ASC, impressions DESC"
	case "impressions":
		sort = "impressions DESC"
	default:
		sort = "reads DESC, impressions DESC"
	}
	rows, err := r.Pool.Query(ctx,
		`SELECT s.chunk_id, c.kind, c.heading,
		   count(*) FILTER (WHERE s.source <> 'read')::int AS impressions,
		   count(*) FILTER (WHERE s.source = 'read')::int AS reads
		 FROM chunk_surfaces s JOIN chunks c ON c.chunk_id = s.chunk_id
		 WHERE s.surfaced_at >= CURRENT_DATE - $1::int
		 GROUP BY s.chunk_id, c.kind, c.heading ORDER BY `+sort+` LIMIT `+fmt.Sprint(limit),
		days)
	if err != nil {
		return nil, fmt.Errorf("usage: %w", err)
	}
	defer rows.Close()
	out := []UsageRow{}
	for rows.Next() {
		var u UsageRow
		if err := rows.Scan(&u.ChunkID, &u.Kind, &u.Heading, &u.Impressions, &u.Reads); err != nil {
			return nil, fmt.Errorf("usage: %w", err)
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// --- session-start context -------------------------------------------------------

// ProjectContext is the one-call project bundle for session start: about
// summary, latest session handoff (trimmed to 1500 bytes), open tickets,
// open items.
func (r *Repo) ProjectContext(ctx context.Context, project string) (string, error) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "## %s — context\n", project)

	var summary *string
	var aboutBody string
	err := r.Pool.QueryRow(ctx,
		`SELECT c.summary, c.body FROM chunks c JOIN chunk_placements p ON p.chunk_id = c.chunk_id
		 JOIN documents d ON d.document_id = p.document_id WHERE d.file_path = $1 LIMIT 1`,
		"about/"+project+".md").Scan(&summary, &aboutBody)
	if err != nil && !isNoRows(err) {
		return "", fmt.Errorf("context about: %w", err)
	}
	if err == nil {
		text := ""
		if summary != nil {
			text = *summary
		} else {
			lines := strings.SplitN(aboutBody, "\n", 4)
			if len(lines) > 3 {
				lines = lines[:3]
			}
			text = strings.Join(lines, " ")
		}
		fmt.Fprintf(&sb, "\n**About:** %s\n", truncate(text, 300))
	}

	pid, found, err := r.ProjectID(ctx, project)
	if err != nil {
		return "", err
	}
	if !found {
		// Unknown project: the handoff query simply matches nothing.
		pid = 0
	}
	var handoffID int64
	var handoffHeading, handoffBody string
	err = r.Pool.QueryRow(ctx,
		`SELECT c.chunk_id, c.heading, c.body FROM chunks c
		 JOIN chunk_placements p ON p.chunk_id = c.chunk_id
		 JOIN documents d ON d.document_id = p.document_id
		 WHERE d.directory = 'sessions' AND d.project_id = $1
		 ORDER BY c.chunk_date DESC NULLS LAST, c.updated_at DESC LIMIT 1`,
		pid).Scan(&handoffID, &handoffHeading, &handoffBody)
	if err != nil && !isNoRows(err) {
		return "", fmt.Errorf("context handoff: %w", err)
	}
	if err == nil {
		fmt.Fprintf(&sb, "\n**Last handoff:** %s (chunk #%d)\n", handoffHeading, handoffID)
		trimmed := truncate(handoffBody, 1500)
		sb.WriteString(trimmed)
		if trimmed != handoffBody {
			fmt.Fprintf(&sb, "\n  …(trimmed, kb_read %d for full)", handoffID)
		}
		sb.WriteString("\n")
	} else {
		sb.WriteString("\nNo session handoffs yet.\n")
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
	if len(open) > 0 {
		fmt.Fprintf(&sb, "\nOpen tickets (%d):\n", len(open))
		for i, t := range open {
			if i >= 10 {
				break
			}
			fmt.Fprintf(&sb, "  [%s] (%s/%s) %s\n", t.Ref, t.Status, t.Priority, truncate(t.Title, 100))
		}
	}

	const itemLimit = 15
	items, err := r.ListItems(ctx, project, "open", itemLimit+1)
	if err != nil {
		return "", err
	}
	if len(items) > 0 {
		count := fmt.Sprint(len(items))
		if len(items) > itemLimit {
			count = fmt.Sprintf("%d+", itemLimit)
		}
		fmt.Fprintf(&sb, "\nOpen items (%s):\n", count)
		for i, it := range items {
			if i >= itemLimit {
				break
			}
			fmt.Fprintf(&sb, "  #%d %s\n", it.ItemID, truncate(it.Text, 120))
		}
	}
	return sb.String(), nil
}

// ProjectStatus is the kb_project_status deep-dive: chunk counts by kind
// plus the project's open capture-tier items.
func (r *Repo) ProjectStatus(ctx context.Context, project string) (string, error) {
	breakdown, err := r.KindBreakdown(ctx, project)
	if err != nil {
		return "", err
	}
	items, err := r.ListItems(ctx, project, "open", 31)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "## %s\n\n", project)
	if len(breakdown) == 0 {
		sb.WriteString("No chunks for this project.\n")
	} else {
		kinds := make([]string, 0, len(breakdown))
		for k := range breakdown {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		for _, k := range kinds {
			fmt.Fprintf(&sb, "- %s: %d\n", k, breakdown[k])
		}
	}
	count := fmt.Sprint(len(items))
	if len(items) > 30 {
		count = "30+"
	}
	fmt.Fprintf(&sb, "\nOpen items (%s):\n", count)
	for i, it := range items {
		if i >= 30 {
			break
		}
		fmt.Fprintf(&sb, "  %s %s\n", it.Ref(), truncate(it.Text, 140))
	}
	return sb.String(), nil
}

// GlobalContext is the no-project session-start bundle: last-active projects,
// latest handoffs anywhere, open tickets, items from recently-active
// projects.
func (r *Repo) GlobalContext(ctx context.Context) (string, error) {
	var sb strings.Builder
	sb.WriteString("## Global context\n")

	type activeProject struct {
		name   string
		n      int64
		latest time.Time
	}
	var active []activeProject
	rows, err := r.Pool.Query(ctx,
		`SELECT p.name, count(*) AS n, max(c.updated_at) AS latest
		 FROM chunks c JOIN chunk_placements cp ON cp.chunk_id = c.chunk_id
		 JOIN documents d ON d.document_id = cp.document_id
		 JOIN projects p ON p.project_id = d.project_id
		 WHERE c.updated_at >= CURRENT_DATE - 7 GROUP BY p.name ORDER BY latest DESC LIMIT 8`)
	if err != nil {
		return "", fmt.Errorf("global context active: %w", err)
	}
	for rows.Next() {
		var a activeProject
		if err := rows.Scan(&a.name, &a.n, &a.latest); err != nil {
			rows.Close()
			return "", fmt.Errorf("global context active: %w", err)
		}
		active = append(active, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("global context active: %w", err)
	}
	if len(active) > 0 {
		sb.WriteString("\nActive projects (7d):\n")
		for _, a := range active {
			fmt.Fprintf(&sb, "  %s — %d chunk(s), latest %s\n", a.name, a.n, a.latest.Format("01-02 15:04"))
		}
	}

	rows, err = r.Pool.Query(ctx,
		`SELECT c.chunk_id, c.heading, left(c.body, 400) FROM chunks c
		 JOIN chunk_placements cp ON cp.chunk_id = c.chunk_id
		 JOIN documents d ON d.document_id = cp.document_id
		 WHERE d.directory = 'sessions'
		 ORDER BY c.chunk_date DESC NULLS LAST, c.updated_at DESC LIMIT 3`)
	if err != nil {
		return "", fmt.Errorf("global context handoffs: %w", err)
	}
	type handoff struct {
		id      int64
		heading string
		body    string
	}
	var handoffs []handoff
	for rows.Next() {
		var h handoff
		if err := rows.Scan(&h.id, &h.heading, &h.body); err != nil {
			rows.Close()
			return "", fmt.Errorf("global context handoffs: %w", err)
		}
		handoffs = append(handoffs, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("global context handoffs: %w", err)
	}
	if len(handoffs) > 0 {
		sb.WriteString("\nLatest handoffs:\n")
		for _, h := range handoffs {
			flat := strings.ReplaceAll(h.body, "\n", " ")
			fmt.Fprintf(&sb, "  **%s** (#%d): %s\n", h.heading, h.id, truncate(flat, 250))
		}
	}

	tickets, err := r.ListTickets(ctx, "", "")
	if err != nil {
		return "", err
	}
	open := tickets[:0]
	for _, t := range tickets {
		if t.Status != "done" {
			open = append(open, t)
		}
	}
	if len(open) > 0 {
		fmt.Fprintf(&sb, "\nOpen tickets (%d):\n", len(open))
		for i, t := range open {
			if i >= 8 {
				break
			}
			fmt.Fprintf(&sb, "  [%s] (%s/%s) %s\n", t.Ref, t.Status, t.Priority, truncate(t.Title, 90))
		}
	}

	if len(active) > 0 {
		names := make([]string, len(active))
		for i, a := range active {
			names[i] = a.name
		}
		rows, err = r.Pool.Query(ctx,
			`SELECT i.item_id, p.name, i.text FROM items i JOIN projects p ON p.project_id = i.project_id
			 WHERE i.status = 'open' AND p.name = ANY($1) ORDER BY i.item_id DESC LIMIT 10`,
			names)
		if err != nil {
			return "", fmt.Errorf("global context items: %w", err)
		}
		type hotItem struct {
			id      int64
			project string
			text    string
		}
		var hot []hotItem
		for rows.Next() {
			var hi hotItem
			if err := rows.Scan(&hi.id, &hi.project, &hi.text); err != nil {
				rows.Close()
				return "", fmt.Errorf("global context items: %w", err)
			}
			hot = append(hot, hi)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", fmt.Errorf("global context items: %w", err)
		}
		if len(hot) > 0 {
			sb.WriteString("\nHot items (active projects):\n")
			for _, hi := range hot {
				fmt.Fprintf(&sb, "  #%d [%s] %s\n", hi.id, hi.project, truncate(hi.text, 100))
			}
		}
	}
	return sb.String(), nil
}
