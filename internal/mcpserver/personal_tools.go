package mcpserver

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bobikx/kb-mcp-go/internal/kb"
)

// registerPersonalTools registers project/activity helpers that are useful in
// the user's ecosystem but are not part of the minimal chunk compatibility
// core. Keeping them in one file makes the extension layer explicit.
func registerPersonalTools(server *mcp.Server, repo *kb.Repo, _ string, personalExtensions bool) {
	addTool(server, &mcp.Tool{
		Name: "kb_projects", Description: "List projects with chunk counts, session counts, and last activity date, most recently active first.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, any, error) {
		stats, err := repo.ProjectsWithStats(ctx)
		if err != nil {
			return textResult(errorText(err))
		}
		if len(stats) == 0 {
			return textResult("No projects.")
		}
		var out strings.Builder
		for _, project := range stats {
			last := "—"
			if project.LastActivity != nil {
				last = project.LastActivity.Format("2006-01-02")
			}
			fmt.Fprintf(&out, "- %s (%s): %d chunks, %d sessions, last %s\n", project.Name, project.Kind, project.ChunkCount, project.SessionCount, last)
		}
		return textResult(out.String())
	})

	type projectInput struct {
		Project string `json:"project" jsonschema:"Project name"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_project_status", Description: "Deep-dive a single project: chunk counts by kind plus its open plan TODOs.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in projectInput) (*mcp.CallToolResult, any, error) {
		in.Project = presence(in.Project)
		if in.Project == "" {
			return textResult("Error: project is required.")
		}
		breakdown, err := repo.KindBreakdown(ctx, in.Project)
		if err != nil {
			return textResult(errorText(err))
		}
		items, err := repo.ListItems(ctx, in.Project, "open", 31)
		if err != nil {
			return textResult(errorText(err))
		}
		var out strings.Builder
		fmt.Fprintf(&out, "## %s\n\n", in.Project)
		if len(breakdown) == 0 {
			out.WriteString("No chunks for this project.\n")
		} else {
			kinds := make([]string, 0, len(breakdown))
			for kind := range breakdown {
				kinds = append(kinds, kind)
			}
			sort.Strings(kinds)
			for _, kind := range kinds {
				fmt.Fprintf(&out, "- %s: %d\n", kind, breakdown[kind])
			}
		}
		suffix := ""
		if len(items) > 30 {
			suffix = "+"
		}
		fmt.Fprintf(&out, "\nOpen items (%d%s):\n", len(items), suffix)
		for i, item := range items {
			if i >= 30 {
				break
			}
			fmt.Fprintf(&out, "  %s %s\n", item.Ref(), truncateRunes(item.Text, 140))
		}
		return textResult(out.String())
	})

	type usageInput struct {
		Days  *int   `json:"days,omitempty" jsonschema:"Look-back window in days (default 30)"`
		Order string `json:"order,omitempty" jsonschema:"reads | unread | impressions"`
		Limit *int   `json:"limit,omitempty" jsonschema:"Max rows (default 20)"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_usage", Description: "Which knowledge actually gets used. Separates impressions (appearances in search/digest/related result sets) from reads (kb_read calls — the chunk was chosen out of what was offered). order: reads (default, most useful first), unread (heavily matched but never opened — the pruning list), impressions.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in usageInput) (*mcp.CallToolResult, any, error) {
		days := clampOptionalInt(in.Days, 30, 1, 3650)
		limit := clampOptionalInt(in.Limit, 20, 1, 200)
		order := presence(in.Order)
		if order == "" {
			order = "reads"
		}
		rows, err := repo.Usage(ctx, days, order, limit)
		if err != nil {
			return textResult(errorText(err))
		}
		if len(rows) == 0 {
			return textResult(fmt.Sprintf("No usage recorded in the last %d day(s).", days))
		}
		var out strings.Builder
		fmt.Fprintf(&out, "Knowledge usage, last %d day(s), by %s:\n\n", days, order)
		for _, row := range rows {
			fmt.Fprintf(&out, "- [%d] %d read(s) / %d impression(s) (%s) %s\n", row.ChunkID, row.Reads, row.Impressions, row.Kind, truncateRunes(row.Heading, 80))
		}
		out.WriteString("\nImpressions are result-set appearances, not usage — a chunk with many impressions and no reads is matching queries without earning them.\n")
		return textResult(out.String())
	})

	type weeklyInput struct {
		Project string `json:"project,omitempty" jsonschema:"Optional project filter"`
		Days    *int   `json:"days,omitempty" jsonschema:"Look-back window in days (default 7)"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_weekly", Description: "Weekly digest: chunks created by kind, items completed, timelog hours per project, and lessons/findings learned — the Friday-review enabler.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in weeklyInput) (*mcp.CallToolResult, any, error) {
		days := 7
		if in.Days != nil {
			days = *in.Days
		}
		in.Project = presence(in.Project)
		days, overflowOK := crystalInt32(days)
		if !overflowOK {
			return textResult(overflowErrorText())
		}
		text, err := repo.Weekly(ctx, in.Project, days)
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(text)
	})

	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_triage", Description: "Review stale capture-tier items (suggest-only, nothing is dropped): GROUP A = project inactive 90+ days, GROUP B = item 180+ days old in an active project. Drop with kb_item_drop.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, any, error) {
		text, err := repo.Triage(ctx)
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(text)
	})

	type contextInput struct {
		Project string `json:"project,omitempty" jsonschema:"Project name (omit for global context)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_context", Description: "Session-start bundle: with a project — about summary, latest handoff, open tickets, open items; WITHOUT a project — global view (active projects, latest handoffs, tickets, hot items).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in contextInput) (*mcp.CallToolResult, any, error) {
		var text string
		var err error
		in.Project = presence(in.Project)
		if in.Project == "" {
			text, err = repo.GlobalContext(ctx)
		} else {
			text, err = repo.ProjectContext(ctx, in.Project)
		}
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(text)
	})
}

func clampOptionalInt(value *int, fallback, min, max int) int {
	resolved := fallback
	if value != nil {
		resolved = *value
	}
	if resolved < min {
		return min
	}
	if resolved > max {
		return max
	}
	return resolved
}
