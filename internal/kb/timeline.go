package kb

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// --- time logs ----------------------------------------------------------------

// AddTimeLog inserts a time-tracking entry. The UNIQUE constraint dedups
// silently — returns true if a new row was inserted, false if it was a
// duplicate. entryDate is a calendar date; its time-of-day is ignored.
// kind is "work" or "private" (the schema default is "private"); source is
// "manual" or "session". projectID is optional — the project NAME is what
// the unique key dedups on; the id is a soft link only.
func (r *Repo) AddTimeLog(ctx context.Context, entryDate time.Time, timeFrom, timeTo, project, task string, source *string, kind string, projectID *int64) (bool, error) {
	var id int64
	err := r.Pool.QueryRow(ctx,
		`INSERT INTO time_logs (entry_date, time_from, time_to, project, project_id, task, source, kind)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		 ON CONFLICT (entry_date, time_from, time_to, project, task, kind) DO NOTHING
		 RETURNING time_log_id`,
		entryDate, timeFrom, timeTo, project, projectID, task, source, kind).Scan(&id)
	if isNoRows(err) {
		return false, nil // duplicate entry
	}
	if err != nil {
		return false, fmt.Errorf("insert time log: %w", err)
	}
	return true, nil
}

// TimeLogDay is one day of logged work inside a project rollup.
type TimeLogDay struct {
	Date    string
	Minutes int32
	Entries int32
}

// TimeLogProjectTotal is one project's rollup over the report window.
type TimeLogProjectTotal struct {
	Project string
	Minutes int32
	Days    int
	ByDay   []TimeLogDay
}

// TimeLogReport aggregates time logs over the last `days` days (including
// today), grouped by project then day, biggest project first. Durations are
// computed from HH:MM strings; entries spanning midnight (to <= from) roll
// into the next day. Days over 8h are legitimate (parallel work is logged)
// and reported as-is. project/kind empty = no filter.
func (r *Repo) TimeLogReport(ctx context.Context, project, kind string, days int) ([]TimeLogProjectTotal, error) {
	conds := []string{"entry_date >= (CURRENT_DATE - $1::int)"}
	args := []any{days}
	if project != "" {
		args = append(args, project)
		conds = append(conds, fmt.Sprintf("project = $%d", len(args)))
	}
	if kind != "" {
		args = append(args, kind)
		conds = append(conds, fmt.Sprintf("kind = $%d", len(args)))
	}
	rows, err := r.Pool.Query(ctx,
		`SELECT entry_date, time_from, time_to, project FROM time_logs
		 WHERE `+strings.Join(conds, " AND ")+` ORDER BY project, entry_date, time_from`,
		args...)
	if err != nil {
		return nil, fmt.Errorf("time log report: %w", err)
	}
	defer rows.Close()

	type dayAcc struct{ minutes, entries int32 }
	grouped := map[string]map[string]*dayAcc{}
	for rows.Next() {
		var date time.Time
		var from, to, proj string
		if err := rows.Scan(&date, &from, &to, &proj); err != nil {
			return nil, fmt.Errorf("time log report: %w", err)
		}
		minutes := durationMinutes(from, to)
		day := date.Format("2006-01-02")
		if grouped[proj] == nil {
			grouped[proj] = map[string]*dayAcc{}
		}
		acc := grouped[proj][day]
		if acc == nil {
			acc = &dayAcc{}
			grouped[proj][day] = acc
		}
		acc.minutes += int32(minutes)
		acc.entries++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("time log report: %w", err)
	}

	out := make([]TimeLogProjectTotal, 0, len(grouped))
	for proj, daysMap := range grouped {
		byDay := make([]TimeLogDay, 0, len(daysMap))
		var total int32
		for d, acc := range daysMap {
			byDay = append(byDay, TimeLogDay{Date: d, Minutes: acc.minutes, Entries: acc.entries})
			total += acc.minutes
		}
		sort.Slice(byDay, func(i, j int) bool { return byDay[i].Date < byDay[j].Date })
		out = append(out, TimeLogProjectTotal{Project: proj, Minutes: total, Days: len(byDay), ByDay: byDay})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Minutes > out[j].Minutes })
	return out, nil
}

// TenthHours renders minutes/60 rounded to one decimal exactly as Crystal's
// Float#round(1) did for this data. Converting through binary floating point
// makes 387/60 print as 6.5 in Go, while Crystal's half-even decimal rounding
// prints 6.4. Since one tenth of an hour is exactly six minutes, integer
// arithmetic reproduces the contract without approximation.
func TenthHours(minutes int32) string {
	// Work on the absolute value because Go's truncating division and signed
	// remainder otherwise render negative durations as nonsense like "-66.-6".
	sign := int32(1)
	abs := minutes
	if abs < 0 {
		sign = -1
		abs = -abs
	}
	tenths := abs / 6
	remainder := abs % 6
	if remainder > 3 || (remainder == 3 && tenths%2 == 1) {
		tenths++
	}
	tenths *= sign
	prefix := ""
	if tenths < 0 {
		prefix = "-"
		tenths = -tenths
	}
	return fmt.Sprintf("%s%d.%d", prefix, tenths/10, tenths%10)
}

// durationMinutes computes an HH:MM duration in minutes; rolls over midnight
// when to <= from.
func durationMinutes(from, to string) int {
	f := strings.Split(from, ":")
	t := strings.Split(to, ":")
	if len(f) != 2 || len(t) != 2 {
		return 0
	}
	var fh, fm, th, tm int
	fmt.Sscanf(f[0], "%d", &fh)
	fmt.Sscanf(f[1], "%d", &fm)
	fmt.Sscanf(t[0], "%d", &th)
	fmt.Sscanf(t[1], "%d", &tm)
	mins := (th*60 + tm) - (fh*60 + fm)
	if mins <= 0 {
		mins += 24 * 60
	}
	return mins
}

// --- weekly digest --------------------------------------------------------------

// Weekly builds the formatted weekly digest for the kb_weekly tool: what was
// learned, done, and logged over the last `days` days, optionally scoped to a
// project (empty = all projects).
//
// Port note: the Crystal original compared `d.project_id = $2` against the
// project NAME in two of these queries, which can only ever have worked by
// accident — project scoping here resolves the name through the projects
// table instead, matching what the items query already did.
func (r *Repo) Weekly(ctx context.Context, project string, days int) (string, error) {
	projectFilter := ""
	notableFilter := ""
	args := []any{days}
	notableArgs := []any{days}
	if project != "" {
		projectFilter = ` AND d.project_id = (SELECT project_id FROM projects WHERE name = $2)`
		notableFilter = projectFilter
		args = append(args, project)
		notableArgs = append(notableArgs, project)
	}

	createdQuery := `SELECT c.kind, count(*)::int FROM chunks c `
	if project != "" {
		createdQuery += `JOIN chunk_placements cp ON cp.chunk_id = c.chunk_id
		 JOIN documents d ON d.document_id = cp.document_id `
	}
	createdQuery += `WHERE c.created_at >= CURRENT_DATE - $1::int` + projectFilter + ` GROUP BY 1`
	rows, err := r.Pool.Query(ctx, createdQuery, args...)
	if err != nil {
		return "", fmt.Errorf("weekly created: %w", err)
	}
	type kindCount struct {
		kind string
		n    int32
	}
	var created []kindCount
	for rows.Next() {
		var kc kindCount
		if err := rows.Scan(&kc.kind, &kc.n); err != nil {
			rows.Close()
			return "", fmt.Errorf("weekly created: %w", err)
		}
		created = append(created, kc)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("weekly created: %w", err)
	}

	notableQuery := `SELECT c.chunk_id, c.kind, c.heading FROM chunks c `
	if project != "" {
		notableQuery += `JOIN chunk_placements cp ON cp.chunk_id = c.chunk_id
		 JOIN documents d ON d.document_id = cp.document_id `
	}
	notableQuery += `WHERE c.created_at >= CURRENT_DATE - $1::int AND c.kind IN ('lesson','finding')` +
		notableFilter + ` ORDER BY c.created_at DESC LIMIT 10`
	rows, err = r.Pool.Query(ctx, notableQuery, notableArgs...)
	if err != nil {
		return "", fmt.Errorf("weekly notable: %w", err)
	}
	type notableRow struct {
		id      int64
		kind    string
		heading string
	}
	var notable []notableRow
	for rows.Next() {
		var nr notableRow
		if err := rows.Scan(&nr.id, &nr.kind, &nr.heading); err != nil {
			rows.Close()
			return "", fmt.Errorf("weekly notable: %w", err)
		}
		notable = append(notable, nr)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("weekly notable: %w", err)
	}

	var doneItems int32
	doneQuery := `SELECT count(*)::int FROM items `
	doneArgs := []any{days}
	if project != "" {
		doneQuery = `SELECT count(*)::int FROM items i JOIN projects p ON p.project_id = i.project_id
		 WHERE i.status = 'done' AND i.done_at >= CURRENT_DATE - $1::int AND p.name = $2`
		doneArgs = append(doneArgs, project)
	} else {
		doneQuery += `WHERE status = 'done' AND done_at >= CURRENT_DATE - $1::int`
	}
	if err := r.Pool.QueryRow(ctx, doneQuery, doneArgs...).Scan(&doneItems); err != nil {
		return "", fmt.Errorf("weekly items: %w", err)
	}

	hours, err := r.TimeLogReport(ctx, project, "", days)
	if err != nil {
		return "", err
	}

	var sb strings.Builder
	scope := ""
	if project != "" {
		scope = fmt.Sprintf(" (%s)", project)
	}
	fmt.Fprintf(&sb, "## Weekly digest — last %d days%s\n", days, scope)
	if len(created) > 0 {
		sb.WriteString("\nCreated:\n")
		sort.Slice(created, func(i, j int) bool { return created[i].n > created[j].n })
		for _, kc := range created {
			fmt.Fprintf(&sb, "  %s: %d\n", kc.kind, kc.n)
		}
	}
	fmt.Fprintf(&sb, "\nItems completed: %d\n", doneItems)
	if len(hours) > 0 {
		sb.WriteString("\nTime:\n")
		for _, t := range hours {
			fmt.Fprintf(&sb, "  %s: %sh across %d day(s)\n", t.Project, TenthHours(t.Minutes), t.Days)
		}
	}
	if len(notable) > 0 {
		sb.WriteString("\nLearned (lessons + findings):\n")
		for _, nr := range notable {
			fmt.Fprintf(&sb, "  [%d] (%s) %s\n", nr.id, nr.kind, nr.heading)
		}
	}
	return sb.String(), nil
}
