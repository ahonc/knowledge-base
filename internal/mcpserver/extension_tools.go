package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bobikx/kb-mcp-go/internal/kb"
)

// registerExtensionTools wires the user's personal handbook/project-maintenance
// extensions. They are deliberately grouped in one file so a downstream user
// who only wants the generic knowledge base can drop or gate this surface
// without touching core read/write/task tools.
func registerExtensionTools(server *mcp.Server, repo *kb.Repo, kbRoot string, personalExtensions bool) {
	type keywordsInput struct {
		ChunkID  *int64 `json:"chunk_id" jsonschema:"The note's chunk id (from kb_search or the dashboard)"`
		Keywords string `json:"keywords" jsonschema:"Comma-separated aliases, e.g. zakaz aut spalinowych,zabiorą nam samochody"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_keywords", Description: "Set the search aliases for a handbook note (the counterpart to kb_asset's keywords, which are for graphics). These are the words someone might actually type mid-argument — including other languages and the opponent's own phrasing — and they matter most for notes with no graphic, which otherwise can only be found by full-text search. Replaces the existing set.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in keywordsInput) (*mcp.CallToolResult, any, error) {
		if in.ChunkID == nil {
			return textResult("Error: chunk_id is required.")
		}
		chunkID := *in.ChunkID
		keywords := parseKeywordList(in.Keywords)
		if err := repo.SetChunkKeywords(ctx, chunkID, keywords); err != nil {
			return textResult(errorText(err))
		}
		if len(keywords) == 0 {
			return textResult(fmt.Sprintf("Cleared keywords for [%d].", chunkID))
		}
		return textResult(fmt.Sprintf("Set %d keywords for [%d]: %s", len(keywords), chunkID, strings.Join(keywords, ", ")))
	})

	type assetsInput struct {
		Project string `json:"project" jsonschema:"Project name, e.g. climate"`
		Query   string `json:"query,omitempty" jsonschema:"Optional search — curated keywords first, note full-text as fallback"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_assets", Description: "List or search the graphics recorded for a project (the handbook arsenal). Returns path, title, keywords, source URL, and the note each one illustrates. Without a query, lists everything — useful for spotting assets that still lack keywords or provenance.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in assetsInput) (*mcp.CallToolResult, any, error) {
		in.Project = presence(in.Project)
		if in.Project == "" {
			return textResult("Error: project is required.")
		}
		hits, tier, err := repo.SearchHandbook(ctx, in.Project, in.Query)
		if err != nil {
			return textResult(errorText(err))
		}
		if len(hits) == 0 {
			return textResult(fmt.Sprintf("No handbook items found for %s.", in.Project))
		}
		var out strings.Builder
		fmt.Fprintf(&out, "%d item(s)", len(hits))
		if tier != "all" {
			fmt.Fprintf(&out, " (matched by %s)", tier)
		}
		out.WriteString(":\n\n")
		for _, hit := range hits {
			fmt.Fprintf(&out, "- **%s**", hit.Label())
			if hit.Asset != nil {
				fmt.Fprintf(&out, " — `%s`\n", hit.Asset.Path)
				keywords := "(none yet)"
				if len(hit.Keywords) > 0 {
					keywords = strings.Join(hit.Keywords, ", ")
				}
				fmt.Fprintf(&out, "  keywords: %s\n", keywords)
				source := "(none recorded)"
				if hit.Asset.SourceURL != nil && *hit.Asset.SourceURL != "" {
					source = *hit.Asset.SourceURL
				}
				fmt.Fprintf(&out, "  source: %s\n", source)
			} else {
				out.WriteString(" — no graphic (citation-based rebuttal)\n")
			}
			if hit.ChunkID != nil && hit.Heading != nil {
				fmt.Fprintf(&out, "  note: [%d] %s\n", *hit.ChunkID, *hit.Heading)
			} else {
				out.WriteString("  note: (orphan — no chunk references this file)\n")
			}
		}
		return textResult(out.String())
	})

	type assetInput struct {
		Path      string `json:"path" jsonschema:"Path relative to the KB root, e.g. docs/climate/assets/climate_escalator.gif"`
		Title     string `json:"title,omitempty" jsonschema:"Human label shown on the card"`
		Keywords  string `json:"keywords,omitempty" jsonschema:"Comma-separated search aliases, e.g. escalator,stairs,schody,hiatus"`
		SourceURL string `json:"source_url,omitempty" jsonschema:"Where the graphic itself came from (not the paper the note cites)"`
		ChunkID   *int64 `json:"chunk_id,omitempty" jsonschema:"Optional chunk to link this asset to (a note it illustrates)"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_asset", Description: "Describe one graphic: set its title, search keywords, and source URL. Keywords are the words someone might type to find it (including other languages) — they are what makes the handbook search work, since the corpus text alone will not contain them. Replaces the existing keyword set when given.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in assetInput) (*mcp.CallToolResult, any, error) {
		in.Path = presence(in.Path)
		in.Title = presence(in.Title)
		in.SourceURL = presence(in.SourceURL)
		if in.Path == "" {
			return textResult("Error: path is required.")
		}
		var title *string
		if in.Title != "" {
			title = &in.Title
		}
		var sourceURL *string
		if in.SourceURL != "" {
			sourceURL = &in.SourceURL
		}
		keywords := parseKeywordList(in.Keywords)
		// Crystal only replaces the alias set for a nonempty list: an omitted
		// keywords argument and an empty one both mean “leave curation alone”,
		// because there was historically no way to tell the two apart.
		var keywordUpdate []string
		if len(keywords) > 0 {
			keywordUpdate = keywords
		}
		result, err := repo.DescribeAsset(ctx, kb.AssetDescriptionInput{
			KBRoot: kbRoot, Path: in.Path, Title: title, SourceURL: sourceURL,
			Keywords: keywordUpdate, ChunkID: in.ChunkID,
		})
		if err != nil {
			return textResult(errorText(err))
		}
		text := fmt.Sprintf("Updated %s", result.Asset.Path)
		if len(keywords) > 0 {
			text += fmt.Sprintf(" (%d keywords)", len(keywords))
		}
		if len(result.Duplicates) > 0 {
			paths := make([]string, len(result.Duplicates))
			for i, duplicate := range result.Duplicates {
				paths[i] = duplicate.Path
			}
			text += "\nNote: identical content already recorded at " + strings.Join(paths, ", ")
		}
		return textResult(text)
	})

	type mergeInput struct {
		Keep    string `json:"keep" jsonschema:"Surviving project name (the directory name)"`
		Drop    string `json:"drop" jsonschema:"Project to merge in and delete"`
		DryRun  *bool  `json:"dry_run,omitempty" jsonschema:"true = report counts only (DEFAULT), change nothing"`
		Confirm string `json:"confirm,omitempty" jsonschema:"Required to execute: must equal the drop project name exactly"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_project_merge", Description: "Merge project `drop` into `keep`: re-points documents, tickets (renumbered above keep's counter, old→new refs reported), items and time_logs, then deletes the dropped project. SAFE BY DEFAULT: runs as dry-run unless dry_run=false AND confirm equals the drop name exactly.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in mergeInput) (*mcp.CallToolResult, any, error) {
		in.Keep, in.Drop, in.Confirm = presence(in.Keep), presence(in.Drop), presence(in.Confirm)
		if in.Keep == "" || in.Drop == "" {
			return textResult("Error: keep and drop are required.")
		}
		dry := true
		if in.DryRun != nil {
			dry = *in.DryRun
		}
		if !dry && in.Confirm != in.Drop {
			report, err := repo.MergeProjects(ctx, in.Keep, in.Drop, true)
			if err != nil {
				return textResult(errorText(err))
			}
			return textResult(fmt.Sprintf("Refused: executing requires confirm=%q (and dry_run=false). Running dry-run instead.\n%s", in.Drop, formatMergeReport(report)))
		}
		report, err := repo.MergeProjects(ctx, in.Keep, in.Drop, dry)
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(formatMergeReport(report))
	})
}

// parseKeywordList splits curated aliases only on commas. Tags are whitespace-
// separated tokens, but keyword aliases are explicitly multi-word phrases
// ("no warming since 1998"); treating spaces as separators would destroy the
// feature the tool exists for.
func parseKeywordList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(strings.TrimLeft(part, "#"))
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func formatMergeReport(report kb.MergeReport) string {
	state := "Dry run"
	if report.Executed {
		state = "Merged"
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%s %s → %s: %d documents, %d tickets, %d items, %d time logs\n",
		state, report.Drop, report.Keep, report.Documents, report.Tickets, report.Items, report.TimeLogs)
	if len(report.Renumbered) > 0 {
		out.WriteString("Ticket renumbering: ")
		parts := make([]string, len(report.Renumbered))
		for i, renumbered := range report.Renumbered {
			parts[i] = fmt.Sprintf("%s-%03d→%s-%03d", report.Drop, renumbered.OldNumber, report.Keep, renumbered.NewNumber)
		}
		out.WriteString(strings.Join(parts, ", "))
		out.WriteString("\n")
	}
	if !report.Executed {
		fmt.Fprintf(&out, "Re-run with dry_run=false and confirm=%q to execute.", report.Drop)
	}
	return out.String()
}
