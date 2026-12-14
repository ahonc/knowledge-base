package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bobikx/kb-mcp-go/internal/kb"
)

func registerTaskTools(server *mcp.Server, repo *kb.Repo, service *kb.Service, personalExtensions bool) {
	type itemAddInput struct {
		Project   string `json:"project" jsonschema:"Project name (directory name)"`
		Text      string `json:"text" jsonschema:"The task, one line"`
		TicketRef string `json:"ticket_ref,omitempty" jsonschema:"Optional ticket ref to link immediately (e.g. xnet-021)"`
		LegacyRef string `json:"legacy_ref,omitempty" jsonschema:"Optional legacy marker (e.g. P13, M2)"`
		ChunkID   *int64 `json:"chunk_id,omitempty" jsonschema:"Optional source chunk this task came from (a plan, session, or finding you were reading)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_item_add", Description: "Add a task item to a project (the capture tier under tickets). Identical text is deduped per project. Promote to the board later via ticket_id, or kb_ticket_create. Pass chunk_id when the task comes from something you just read — listings then show where it came from, which is otherwise unrecoverable.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in itemAddInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Text = presence(in.Project), presence(in.Text)
		in.TicketRef, in.LegacyRef = presence(in.TicketRef), presence(in.LegacyRef)
		if in.Project == "" || in.Text == "" {
			return textResult("Error: project and text are required.")
		}
		if in.ChunkID != nil {
			chunk, err := repo.ReadChunk(ctx, *in.ChunkID)
			if err != nil {
				return textResult(errorText(err))
			}
			if chunk == nil {
				return textResult(fmt.Sprintf("Error: no chunk with id %d.", *in.ChunkID))
			}
		}
		id, err := repo.AddItem(ctx, in.Project, in.Text, in.TicketRef, in.LegacyRef, in.ChunkID)
		if err != nil {
			return textResult(errorText(err))
		}
		if id == 0 {
			return textResult(fmt.Sprintf("Duplicate: an identical live item already exists in %s.", in.Project))
		}
		if in.ChunkID != nil {
			return textResult(fmt.Sprintf("Added item #%d to %s (from chunk %d).", id, in.Project, *in.ChunkID))
		}
		return textResult(fmt.Sprintf("Added item #%d to %s.", id, in.Project))
	})

	type itemRefInput struct {
		Ref    string `json:"ref,omitempty" jsonschema:"Item ref as shown in listings, e.g. xnet-042"`
		ItemID *int64 `json:"item_id,omitempty" jsonschema:"Raw item id (alternative to ref)"`
		Done   *bool  `json:"done,omitempty" jsonschema:"true = done (default), false = reopen"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_item_check", Description: "Mark a task item done (or reopen with done=false). Identify it by its ref (xnet-042) as shown in listings, or by raw item_id.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in itemRefInput) (*mcp.CallToolResult, any, error) {
		in.Ref = presence(in.Ref)
		done := true
		if in.Done != nil {
			done = *in.Done
		}
		id, err := repo.CheckItem(ctx, in.Ref, in.ItemID, done)
		if err != nil {
			return textResult(errorText(err))
		}
		if done {
			return textResult(fmt.Sprintf("Item #%d done.", id))
		}
		return textResult(fmt.Sprintf("Item #%d reopened.", id))
	})

	type itemDropInput struct {
		Ref    string `json:"ref,omitempty" jsonschema:"Item ref as shown in listings, e.g. xnet-042"`
		ItemID *int64 `json:"item_id,omitempty" jsonschema:"Raw item id (alternative to ref)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_item_drop", Description: "Drop a task item (terminal triage action; dropped items vanish from listings). Identify it by its ref (xnet-042) or raw item_id.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in itemDropInput) (*mcp.CallToolResult, any, error) {
		in.Ref = presence(in.Ref)
		id, err := repo.DropItem(ctx, in.Ref, in.ItemID)
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(fmt.Sprintf("Item #%d dropped.", id))
	})

	type itemsInput struct {
		Project string `json:"project,omitempty" jsonschema:"Optional project filter"`
		Status  string `json:"status,omitempty" jsonschema:"Optional status filter: open or done"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_items", Description: "List task items with optional project/status filters (status: open|done; default all live).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in itemsInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Status = presence(in.Project), presence(in.Status)
		items, err := repo.ListItems(ctx, in.Project, in.Status, 200)
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(formatItems(items))
	})

	type todosInput struct {
		Project string `json:"project,omitempty" jsonschema:"Optional project filter"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_todos", Description: "List open task items (the capture tier extracted from plan checkboxes) and open tickets, optionally scoped to one project.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in todosInput) (*mcp.CallToolResult, any, error) {
		text, err := repo.Todos(ctx, presence(in.Project))
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(text)
	})

	type ticketCreateInput struct {
		Project  string `json:"project" jsonschema:"Project name, or 'idea'"`
		Title    string `json:"title" jsonschema:"Ticket title"`
		Body     string `json:"body,omitempty" jsonschema:"Markdown body (optional)"`
		Status   string `json:"status,omitempty" jsonschema:"new|backlog|in_progress|done (default new)"`
		Priority string `json:"priority,omitempty" jsonschema:"low|medium|high (default medium)"`
		Tags     string `json:"tags,omitempty" jsonschema:"Comma-separated tags"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_ticket_create", Description: "Create a board ticket/note. Gets a per-project number; ref is <project>-<NNN> (e.g. xnet-021). Use project 'idea' for ideas not tied to a project. status: new|backlog|in_progress|done (default new). priority: low|medium|high (default medium).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ticketCreateInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Title, in.Body = presence(in.Project), presence(in.Title), presence(in.Body)
		in.Status, in.Priority = presence(in.Status), presence(in.Priority)
		if in.Project == "" || in.Title == "" {
			return textResult("Error: project and title are required.")
		}
		tags, err := service.NormalizeTags(ctx, kb.ParseList(in.Tags))
		if err != nil {
			return textResult(errorText(err))
		}
		ref, _, err := repo.CreateTicket(ctx, in.Project, in.Title, in.Body, in.Status, in.Priority, tags)
		if err != nil {
			return textResult(errorText(err))
		}
		status := in.Status
		if status == "" {
			status = "new"
		}
		return textResult(fmt.Sprintf("Created %s: %s (%s)", ref, in.Title, status))
	})

	type ticketsInput struct {
		Project string `json:"project,omitempty" jsonschema:"Filter by project"`
		Status  string `json:"status,omitempty" jsonschema:"Filter by status column"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_tickets", Description: "List board tickets, optionally filtered by project and/or status (new|backlog|in_progress|done). Returns ref, title, status, and priority.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ticketsInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Status = presence(in.Project), presence(in.Status)
		tickets, err := repo.ListTickets(ctx, in.Project, in.Status)
		if err != nil {
			return textResult(errorText(err))
		}
		if len(tickets) == 0 {
			return textResult("No tickets.")
		}
		var out strings.Builder
		for _, ticket := range tickets {
			fmt.Fprintf(&out, "- %s [%s/%s] %s", ticket.Ref, ticket.Status, ticket.Priority, ticket.Title)
			if len(ticket.Tags) > 0 {
				out.WriteString("  " + hashTags(ticket.Tags))
			}
			out.WriteString("\n")
		}
		return textResult(out.String())
	})

	type ticketRefInput struct {
		Ref string `json:"ref" jsonschema:"Ticket ref, e.g. kb-mcp-304"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_ticket_read", Description: "Read a ticket's full title and Markdown body by its human ref (e.g. kb-mcp-304). Returns project, status, priority, and tags. Archived tickets are not readable.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ticketRefInput) (*mcp.CallToolResult, any, error) {
		in.Ref = presence(in.Ref)
		if in.Ref == "" {
			return textResult("Error: missing required argument: ref.")
		}
		ticket, err := repo.ReadTicket(ctx, in.Ref)
		if err != nil {
			return textResult(errorText(err))
		}
		if ticket == nil {
			return textResult(fmt.Sprintf("Error: no ticket with ref '%s'.", in.Ref))
		}
		if ticket.Archived {
			return textResult(fmt.Sprintf("Error: ticket '%s' is archived.", in.Ref))
		}
		var out strings.Builder
		fmt.Fprintf(&out, "%s: %s\n", ticket.Ref, ticket.Title)
		fmt.Fprintf(&out, "Project: %s\n", ticket.Project)
		fmt.Fprintf(&out, "Status: %s\n", ticket.Status)
		fmt.Fprintf(&out, "Priority: %s\n", ticket.Priority)
		if len(ticket.Tags) > 0 {
			fmt.Fprintf(&out, "Tags: %s\n", hashTags(ticket.Tags))
		}
		fmt.Fprintf(&out, "\n%s", ticket.Body)
		return textResult(out.String())
	})

	type ticketUpdateInput struct {
		Ref      string  `json:"ref,omitempty" jsonschema:"Ticket ref, e.g. xnet-3"`
		TicketID *int64  `json:"ticket_id,omitempty" jsonschema:"Numeric ticket id (alternative to ref)"`
		Status   string  `json:"status,omitempty" jsonschema:"new|backlog|in_progress|done"`
		Priority string  `json:"priority,omitempty" jsonschema:"low|medium|high"`
		Title    string  `json:"title,omitempty" jsonschema:"New title"`
		Body     string  `json:"body,omitempty" jsonschema:"New markdown body"`
		Tags     *string `json:"tags,omitempty" jsonschema:"Comma-separated tags to replace existing"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_ticket_update", Description: "Update a ticket by ref (e.g. xnet-3) or numeric ticket_id: move it (status), or change priority/title/body/tags. Pass only the fields to change.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ticketUpdateInput) (*mcp.CallToolResult, any, error) {
		in.Ref, in.Status, in.Priority = presence(in.Ref), presence(in.Status), presence(in.Priority)
		in.Title, in.Body = presence(in.Title), presence(in.Body)
		var targetID int64
		if in.TicketID != nil {
			targetID = *in.TicketID
		} else if in.Ref != "" {
			id, err := repo.TicketIDByRef(ctx, in.Ref)
			if err != nil {
				return textResult(errorText(err))
			}
			targetID = id
		}
		if targetID == 0 {
			return textResult("Error: a valid ref or ticket_id is required.")
		}
		update := kb.TicketUpdate{}
		if in.Status != "" {
			update.Status = &in.Status
		}
		if in.Priority != "" {
			update.Priority = &in.Priority
		}
		if in.Title != "" {
			update.Title = &in.Title
		}
		if in.Body != "" {
			update.Body = &in.Body
		}
		if in.Tags != nil {
			tags, err := service.NormalizeTags(ctx, kb.ParseList(*in.Tags))
			if err != nil {
				return textResult(errorText(err))
			}
			update.Tags = &tags
		}
		if err := repo.UpdateTicket(ctx, "", &targetID, update); err != nil {
			return textResult(errorText(err))
		}
		return textResult(fmt.Sprintf("Updated ticket %d.", targetID))
	})

	type ticketLinkInput struct {
		Ref     string `json:"ref" jsonschema:"Ticket ref, e.g. xnet-021"`
		ChunkID *int64 `json:"chunk_id" jsonschema:"The chunk to link"`
		Role    string `json:"role,omitempty" jsonschema:"spec or note (default note)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_ticket_link", Description: "Link a knowledge chunk to a ticket (role: 'spec' for the defining plan section, 'note' for related context).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ticketLinkInput) (*mcp.CallToolResult, any, error) {
		in.Ref = presence(in.Ref)
		role := presence(in.Role)
		if role == "" {
			role = "note"
		}
		ticketID, err := repo.TicketIDByRef(ctx, in.Ref)
		if err != nil {
			return textResult(errorText(err))
		}
		if presence(in.Ref) == "" || ticketID == 0 || in.ChunkID == nil {
			return textResult("Error: valid ref and chunk_id are required.")
		}
		if err := repo.LinkTicketChunk(ctx, in.Ref, *in.ChunkID, role); err != nil {
			return textResult(errorText(err))
		}
		return textResult(fmt.Sprintf("Linked chunk %d to %s.", *in.ChunkID, in.Ref))
	})

	type timelogInput struct {
		Project  string `json:"project" jsonschema:"Project name"`
		Date     string `json:"date" jsonschema:"YYYY-MM-DD"`
		TimeFrom string `json:"time_from" jsonschema:"Start HH:MM"`
		TimeTo   string `json:"time_to" jsonschema:"End HH:MM"`
		Task     string `json:"task" jsonschema:"What was done"`
		Source   string `json:"source,omitempty" jsonschema:"manual or session (default manual)"`
		Kind     string `json:"kind,omitempty" jsonschema:"work or private (default private)"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_timelog", Description: "Log a time-tracking entry. Deduped on (date, from, to, project, task, kind).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in timelogInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Date, in.TimeFrom = presence(in.Project), presence(in.Date), presence(in.TimeFrom)
		in.TimeTo, in.Task, in.Source, in.Kind = presence(in.TimeTo), presence(in.Task), presence(in.Source), presence(in.Kind)
		date := parseOptionalDate(in.Date)
		if in.Project == "" || date == nil || in.TimeFrom == "" || in.TimeTo == "" || in.Task == "" {
			return textResult("Error: project, date, time_from, time_to, and task are required.")
		}
		if !validHHMM(in.TimeFrom) || !validHHMM(in.TimeTo) {
			return textResult("Error: time_from and time_to must be HH:MM.")
		}
		source := in.Source
		if source == "" {
			source = "manual"
		}
		kind := in.Kind
		if kind == "" {
			kind = "private"
		}
		// Crystal records the project name but deliberately leaves project_id
		// NULL here; kb_timelog must not create or refresh rows in projects.
		inserted, err := repo.AddTimeLog(ctx, *date, in.TimeFrom, in.TimeTo, in.Project, in.Task, &source, kind, nil)
		if err != nil {
			return textResult(errorText(err))
		}
		if !inserted {
			return textResult("Duplicate entry — already logged.")
		}
		return textResult(fmt.Sprintf("Logged time for %s.", in.Project))
	})

	type timelogReportInput struct {
		Project string `json:"project,omitempty" jsonschema:"Optional project filter"`
		Days    *int   `json:"days,omitempty" jsonschema:"Look-back window in days (default 7)"`
		Kind    string `json:"kind,omitempty" jsonschema:"work or private (default: both)"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_timelog_report", Description: "Time-tracking rollup: per-project, per-day hours over the last N days (default 7). Overnight entries roll past midnight; days over 8h are legitimate and shown as-is.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in timelogReportInput) (*mcp.CallToolResult, any, error) {
		days := 7
		if in.Days != nil {
			days = *in.Days
		}
		in.Project, in.Kind = presence(in.Project), presence(in.Kind)
		days, overflowOK := crystalInt32(days)
		if !overflowOK {
			return textResult(overflowErrorText())
		}
		report, err := repo.TimeLogReport(ctx, in.Project, in.Kind, days)
		if err != nil {
			return textResult(errorText(err))
		}
		if len(report) == 0 {
			return textResult("No time logs in the window.")
		}
		var out strings.Builder
		var totalMinutes int32
		for _, project := range report {
			totalMinutes += project.Minutes
			fmt.Fprintf(&out, "## %s — %sh across %d day(s)\n", project.Project, kb.TenthHours(project.Minutes), project.Days)
			for _, day := range project.ByDay {
				entryWord := "entries"
				if day.Entries == 1 {
					entryWord = "entry"
				}
				fmt.Fprintf(&out, "  %s  %sh (%d %s)\n", day.Date, kb.TenthHours(day.Minutes), day.Entries, entryWord)
			}
		}
		fmt.Fprintf(&out, "\nTotal: %sh", kb.TenthHours(totalMinutes))
		return textResult(out.String())
	})

	registerChangelogTools(server, repo, personalExtensions)
}

func registerChangelogTools(server *mcp.Server, repo *kb.Repo, personalExtensions bool) {
	type changelogInput struct {
		Project string `json:"project,omitempty" jsonschema:"Project name; omit for all projects"`
		Since   string `json:"since,omitempty" jsonschema:"Only commits on/after this date (YYYY-MM-DD)"`
		Until   string `json:"until,omitempty" jsonschema:"Only commits before this date (YYYY-MM-DD)"`
		Kind    string `json:"kind,omitempty" jsonschema:"Filter by commit type: feat, fix or perf"`
		Limit   *int   `json:"limit,omitempty" jsonschema:"Max entries (default 50)"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_changelog", Description: "Per-project changelog derived from git history: what shipped, when, and the commit hash. Only conventional-commit feat/fix/perf are recorded. Filter by project, date range (since/until, YYYY-MM-DD) or kind. Without a project, returns the newest changes across every project.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in changelogInput) (*mcp.CallToolResult, any, error) {
		limit := clampOptionalInt(in.Limit, 50, 1, 1000)
		in.Project, in.Since, in.Until, in.Kind = presence(in.Project), presence(in.Since), presence(in.Until), presence(in.Kind)
		entries, err := repo.Changelog(ctx, in.Project, in.Since, in.Until, in.Kind, limit)
		if err != nil {
			return textResult(errorText(err))
		}
		if len(entries) == 0 {
			scope := ""
			if in.Project != "" {
				scope = " for " + in.Project
			}
			return textResult(fmt.Sprintf("No changelog entries%s. Run kb_changelog_scan to import them from git.", scope))
		}
		var out strings.Builder
		scope := ""
		if in.Project != "" {
			scope = " in " + in.Project
		}
		fmt.Fprintf(&out, "%d change(s)%s, newest first:\n\n", len(entries), scope)
		for _, entry := range entries {
			fmt.Fprintf(&out, "- %s `%s` **%s** %s", entry.CommittedAt.Format("2006-01-02"), entry.ShortHash(), entry.Label(), entry.Subject)
			if in.Project == "" {
				fmt.Fprintf(&out, " _(%s)_", entry.Project)
			}
			out.WriteString("\n")
		}
		return textResult(out.String())
	})

	type scanInput struct {
		Project  string `json:"project,omitempty" jsonschema:"Project to scan; omit to scan all projects"`
		RepoPath string `json:"repo_path,omitempty" jsonschema:"Explicit repo path, for repos outside the scan roots. Remembered for future scans."`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_changelog_scan", Description: "Refresh the changelog from git. Scans the project's repo for conventional feat/fix/perf commits and records the new ones (idempotent — re-scanning inserts nothing). Omit project to scan every KB project. Call at session close for the project worked on.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in scanInput) (*mcp.CallToolResult, any, error) {
		text, err := repo.ScanChangelog(ctx, in.Project, in.RepoPath)
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(text)
	})
}

func formatItems(items []kb.Item) string {
	if len(items) == 0 {
		return "No items."
	}
	var out strings.Builder
	for _, item := range items {
		fmt.Fprintf(&out, "%s (%s) %s", item.Ref(), item.Status, truncateRunes(item.Text, 140))
		if item.TicketRef != nil {
			fmt.Fprintf(&out, " (→ ticket %s)", *item.TicketRef)
		}
		out.WriteString("\n")
	}
	return out.String()
}

func validHHMM(value string) bool {
	if len(value) != 5 || value[2] != ':' {
		return false
	}
	for i, r := range value {
		if i == 2 {
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	hour := int(value[0]-'0')*10 + int(value[1]-'0')
	minute := int(value[3]-'0')*10 + int(value[4]-'0')
	return hour <= 23 && minute <= 59
}
