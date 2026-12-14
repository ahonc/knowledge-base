package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bobikx/kb-mcp-go/internal/kb"
)

type noArgs struct{}

func registerReadTools(server *mcp.Server, repo *kb.Repo) {
	type searchInput struct {
		Query          string `json:"query,omitempty" jsonschema:"Full-text search query"`
		Tags           string `json:"tags,omitempty" jsonschema:"Comma-separated tags; all must match"`
		Kind           string `json:"kind,omitempty" jsonschema:"Filter by single chunk kind"`
		Kinds          string `json:"kinds,omitempty" jsonschema:"Comma-separated chunk kinds; e.g. finding,lesson,about"`
		Project        string `json:"project,omitempty" jsonschema:"Filter by project name"`
		Topic          string `json:"topic,omitempty" jsonschema:"Filter by topic name"`
		IncludeTickets *bool  `json:"include_tickets,omitempty" jsonschema:"Include board tickets in results (default true)"`
		Offset         int    `json:"offset,omitempty" jsonschema:"Skip this many results, to page past the first 25 (default 0)"`
	}
	addTool(server, &mcp.Tool{
		Name:        "kb_search",
		Description: "Search the knowledge base. Full-text query and/or filters by tags (ALL must match), kinds (comma-separated chunk kinds), kind (single chunk kind), project, or topic. Returns chunk_id (use with kb_read/kb_update), file, kind, tags, and a preview.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, any, error) {
		in.Query, in.Kind, in.Project, in.Topic = presence(in.Query), presence(in.Kind), presence(in.Project), presence(in.Topic)
		if in.Offset < 0 || in.Offset > math.MaxInt32 {
			return textResult("Error: offset must be a non-negative integer.")
		}
		kinds := kb.ParseList(in.Kinds)
		var bad []string
		for _, kind := range kinds {
			if !kb.Kinds[kind] {
				bad = append(bad, kind)
			}
		}
		if len(bad) > 0 {
			return textResult(fmt.Sprintf("Error: unknown kind(s): %s. Valid: %s.", strings.Join(bad, ", "), strings.Join(validKinds(), ", ")))
		}
		includeTickets := true
		if in.IncludeTickets != nil {
			includeTickets = *in.IncludeTickets
		}
		hits, err := repo.Search(ctx, kb.SearchParams{
			Query: strings.TrimSpace(in.Query), Tags: kb.ParseList(in.Tags), Kind: strings.TrimSpace(in.Kind),
			Kinds: kinds, Project: strings.TrimSpace(in.Project), Topic: strings.TrimSpace(in.Topic),
			IncludeTickets: includeTickets, Offset: in.Offset, Limit: kb.SearchPageSize,
		})
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(formatSearchHits(hits, in.Offset))
	})

	type chunkIDInput struct {
		ChunkID *int64 `json:"chunk_id" jsonschema:"The chunk id to read"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_read", Description: "Read a chunk's full body by its chunk_id (from kb_search). Returns heading, file, kind, tags, optional summary, and the complete content.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in chunkIDInput) (*mcp.CallToolResult, any, error) {
		if in.ChunkID == nil {
			return textResult("Error: chunk_id is required.")
		}
		chunkID := *in.ChunkID
		chunk, err := repo.ReadChunk(ctx, chunkID)
		if err != nil {
			return textResult(errorText(err))
		}
		if chunk == nil {
			return textResult(fmt.Sprintf("Error: no chunk with id %d.", chunkID))
		}
		var out strings.Builder
		fmt.Fprintf(&out, "# %s\n", chunk.Heading)
		fmt.Fprintf(&out, "file: %s  kind: %s\n", chunk.FilePath, chunk.Kind)
		if len(chunk.Tags) > 0 {
			fmt.Fprintf(&out, "tags: %s\n", hashTags(chunk.Tags))
		}
		if chunk.Summary != nil && strings.TrimSpace(*chunk.Summary) != "" {
			fmt.Fprintf(&out, "summary: %s\n", strings.TrimSpace(*chunk.Summary))
		}
		fmt.Fprintf(&out, "\n%s\n", chunk.Body)
		return textResult(out.String())
	})

	type tldrGetInput struct {
		ChunkID *int64 `json:"chunk_id" jsonschema:"The chunk id to read TL;DR bullets for"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_tldr_get", Description: "Read a chunk's manually curated TL;DR bullets as a JSON array (empty when none). These are stored separately from its markdown body.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in tldrGetInput) (*mcp.CallToolResult, any, error) {
		if in.ChunkID == nil {
			return textResult("Error: chunk_id is required.")
		}
		chunkID := *in.ChunkID
		bullets, ok, err := repo.TLDR(ctx, chunkID)
		if err != nil {
			return textResult(errorText(err))
		}
		if !ok {
			return textResult(fmt.Sprintf("Error: no chunk with id %d.", chunkID))
		}
		if bullets == nil {
			bullets = []string{}
		}
		data, err := json.Marshal(bullets)
		if err != nil {
			return nil, nil, err
		}
		return textResult(string(data))
	})

	type tldrUpdateInput struct {
		ChunkID *int64   `json:"chunk_id" jsonschema:"The chunk id to update"`
		Bullets []string `json:"bullets" jsonschema:"Replacement TL;DR bullets; an empty array clears them"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_tldr_update", Description: "Replace a chunk's manually curated TL;DR bullets without changing its markdown body. Pass an empty array to clear them. At most 8 nonempty bullets of up to 240 characters each.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in tldrUpdateInput) (*mcp.CallToolResult, any, error) {
		if in.ChunkID == nil {
			return textResult("Error: chunk_id is required.")
		}
		if in.Bullets == nil {
			return textResult("Error: bullets must be an array of strings (use [] to clear).")
		}
		chunkID := *in.ChunkID
		updated, err := repo.UpdateTLDR(ctx, chunkID, in.Bullets)
		if err != nil {
			return textResult(errorText(err))
		}
		if !updated {
			return textResult(fmt.Sprintf("Error: no chunk with id %d.", chunkID))
		}
		if len(in.Bullets) == 0 {
			return textResult(fmt.Sprintf("Cleared TL;DR bullets for chunk %d.", chunkID))
		}
		plural := "s"
		if len(in.Bullets) == 1 {
			plural = ""
		}
		return textResult(fmt.Sprintf("Set %d TL;DR bullet%s for chunk %d.", len(in.Bullets), plural, chunkID))
	})

	type recentInput struct {
		Days *int `json:"days,omitempty" jsonschema:"Look-back window in days (default 7)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_recent", Description: "List chunks changed in the last N days (default 7), most recent first.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in recentInput) (*mcp.CallToolResult, any, error) {
		days := 7
		if in.Days != nil {
			days = *in.Days
		}
		days, overflowOK := crystalInt32(days)
		if !overflowOK {
			return textResult(overflowErrorText())
		}
		hits, err := repo.Recent(ctx, days)
		if err != nil {
			return textResult(errorText(err))
		}
		if len(hits) == 0 {
			return textResult(fmt.Sprintf("Nothing in the last %d day(s).", days))
		}
		var out strings.Builder
		for _, hit := range hits {
			fmt.Fprintf(&out, "- [%d] %s (%s) — %s\n", hit.ID, hit.Heading, hit.Kind, hit.FilePath)
		}
		return textResult(out.String())
	})

	type listTagsInput struct {
		Query  string `json:"query,omitempty" jsonschema:"Only tags containing this text, anywhere in the name (case-insensitive)"`
		Prefix string `json:"prefix,omitempty" jsonschema:"Only tags starting with this prefix (case-insensitive)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_list_tags", Description: "List tags actually in use, most-used first, with the number of chunks carrying each. `query` matches anywhere in a tag (case-insensitive) and is what you want for discovery; `prefix` matches only the start. Served live from the `tags` table — tags.json is only an import seed and is years behind. Unfiltered calls print the most-used 100; aliases are reported separately as redirects to their canonical tag.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in listTagsInput) (*mcp.CallToolResult, any, error) {
		usage, err := repo.CanonicalTagUsage(ctx)
		if err != nil {
			return textResult(errorText(err))
		}
		rows, err := repo.TagRows(ctx)
		if err != nil {
			return textResult(errorText(err))
		}
		aliases := map[string]string{}
		for _, row := range rows {
			if row.AliasOf != nil {
				aliases[row.Name] = *row.AliasOf
			}
		}
		in.Query, in.Prefix = presence(in.Query), presence(in.Prefix)
		return textResult(formatTagListing(usage, aliases, in.Query, in.Prefix))
	})

	type digestInput struct {
		Query   string `json:"query,omitempty" jsonschema:"Full-text search query"`
		Project string `json:"project,omitempty" jsonschema:"Filter by project name"`
		Topic   string `json:"topic,omitempty" jsonschema:"Filter by topic name"`
		Kind    string `json:"kind,omitempty" jsonschema:"Filter by chunk kind"`
		Days    *int   `json:"days,omitempty" jsonschema:"Only chunks from the last N days"`
		Limit   *int   `json:"limit,omitempty" jsonschema:"Max chunks to include (default 10)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_digest", Description: "Build a context digest of matching chunks for LLM consumption. Combines query + project/topic/kind filters and returns formatted headings, metadata, and previews. Tickets are excluded.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in digestInput) (*mcp.CallToolResult, any, error) {
		limit := 10
		if in.Limit != nil {
			limit = *in.Limit
		}
		in.Query, in.Project, in.Topic, in.Kind = presence(in.Query), presence(in.Project), presence(in.Topic), presence(in.Kind)
		if in.Days != nil {
			days, ok := crystalInt32(*in.Days)
			if !ok {
				return textResult(overflowErrorText())
			}
			in.Days = &days
		}
		limit, limitOK := crystalInt32(limit)
		if !limitOK || limit > math.MaxInt32/2 || limit < math.MinInt32/2 {
			// Crystal's digest internally doubles this Int32 limit; the overflow
			// surfaces through its rescue-all as the same ordinary tool text.
			return textResult(overflowErrorText())
		}
		text, err := repo.Digest(ctx, kb.DigestParams{Query: in.Query, Project: in.Project, Topic: in.Topic, Kind: in.Kind, Days: in.Days, Limit: limit})
		if err != nil {
			return textResult(errorText(err))
		}
		return textResult(text)
	})

	type relatedInput struct {
		ChunkID *int64 `json:"chunk_id" jsonschema:"The chunk id to find related chunks for"`
		Limit   *int   `json:"limit,omitempty" jsonschema:"Max related chunks (default 5)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_related", Description: "Find chunks related to a given chunk_id by shared tags, topics, and heading similarity.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in relatedInput) (*mcp.CallToolResult, any, error) {
		limit := 5
		if in.Limit != nil {
			limit = *in.Limit
		}
		if in.ChunkID == nil {
			return textResult("Error: chunk_id is required.")
		}
		limit, overflowOK := crystalInt32(limit)
		if !overflowOK {
			return textResult(overflowErrorText())
		}
		hits, err := repo.Related(ctx, *in.ChunkID, limit)
		if err != nil {
			return textResult(errorText(err))
		}
		if len(hits) == 0 {
			return textResult("No related chunks found.")
		}
		var out strings.Builder
		out.WriteString("Related chunks:\n\n")
		for _, hit := range hits {
			fmt.Fprintf(&out, "- [%d] %s (%s) — %s\n", hit.ID, hit.Heading, hit.Kind, hit.FilePath)
			if hit.Preview != "" {
				fmt.Fprintf(&out, "  %s\n", strings.ReplaceAll(hit.Preview, "\n", " "))
			}
		}
		return textResult(out.String())
	})
}

func validKinds() []string {
	// Keep Crystal's declaration order in validation errors; alphabetical order
	// would make the same mistake look like a different contract to callers.
	return []string{"finding", "lesson", "about", "plan", "session", "doc", "cv_demo", "cv_tech", "memory"}
}

func hashTags(tags []string) string {
	hashed := make([]string, len(tags))
	for i, tag := range tags {
		hashed[i] = "#" + tag
	}
	return strings.Join(hashed, " ")
}

func formatSearchHits(hits []kb.Hit, offset int) string {
	if len(hits) == 0 {
		if offset == 0 {
			return "No results found."
		}
		return fmt.Sprintf("No results at offset %d.", offset)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Results %d–%d:\n\n", offset+1, offset+len(hits))
	for _, hit := range hits {
		fmt.Fprintf(&out, "- [%d] **%s** (%s)\n", hit.ID, hit.Heading, hit.Kind)
		out.WriteString("  " + hit.FilePath)
		if len(hit.Tags) > 0 {
			out.WriteString("  " + hashTags(hit.Tags))
		}
		preview := hit.Preview
		if hit.Headline != "" {
			preview = hit.Headline
		}
		fmt.Fprintf(&out, "\n  %s\n", strings.ReplaceAll(preview, "\n", " "))
	}
	if len(hits) == kb.SearchPageSize {
		fmt.Fprintf(&out, "\nMore may exist: call again with offset %d.\n", offset+len(hits))
	}
	return out.String()
}

func filterTagNames(names []string, query, prefix string) []string {
	q := strings.ToLower(strings.TrimLeft(strings.TrimSpace(query), "#"))
	pre := strings.ToLower(strings.TrimLeft(strings.TrimSpace(prefix), "#"))
	var out []string
	for _, name := range names {
		lower := strings.ToLower(name)
		if q != "" && !strings.Contains(lower, q) {
			continue
		}
		if pre != "" && !strings.HasPrefix(lower, pre) {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func formatTagListing(usages []kb.TagUsage, aliases map[string]string, query, prefix string) string {
	names := make([]string, len(usages))
	usageByName := make(map[string]int, len(usages))
	for i, usage := range usages {
		names[i] = usage.Name
		usageByName[usage.Name] = usage.Uses
	}
	matchingNames := filterTagNames(names, query, prefix)
	matched := make([]kb.TagUsage, 0, len(matchingNames))
	allowed := make(map[string]bool, len(matchingNames))
	for _, name := range matchingNames {
		allowed[name] = true
	}
	for _, usage := range usages {
		if allowed[usage.Name] {
			matched = append(matched, usage)
		}
	}

	// Aliases are not valid new tags, but a filtered search for a legacy spelling
	// must explain where it redirects instead of looking like missing knowledge.
	var aliasHits [][2]string
	if query != "" || prefix != "" {
		aliasNames := make([]string, 0, len(aliases))
		for alias := range aliases {
			aliasNames = append(aliasNames, alias)
		}
		for _, alias := range filterTagNames(aliasNames, query, prefix) {
			aliasHits = append(aliasHits, [2]string{alias, aliases[alias]})
		}
	}

	if len(matched) == 0 && len(aliasHits) == 0 {
		if query == "" && prefix == "" {
			return "No tags."
		}
		filters := []string{}
		if query != "" {
			filters = append(filters, fmt.Sprintf("query %q", query))
		}
		if prefix != "" {
			filters = append(filters, fmt.Sprintf("prefix %q", prefix))
		}
		return fmt.Sprintf("No tags match %s. The registry holds %d tag(s) and %d alias(es); call with no filter to see the most-used ones, or just use the new tag — unknown tags are kept verbatim.", strings.Join(filters, " and "), len(usages), len(aliases))
	}

	var out strings.Builder
	limit := kb.TagListingLimit
	for i, usage := range matched {
		if i >= limit {
			break
		}
		fmt.Fprintf(&out, "#%s (%d)\n", usage.Name, usage.Uses)
	}
	if len(matched) > limit {
		fmt.Fprintf(&out, "… %d more of %d matching", len(matched)-limit, len(matched))
		if query == "" && prefix == "" {
			out.WriteString(" — narrow with query/prefix")
		}
		out.WriteString(".\n")
	}
	if len(aliasHits) > 0 {
		out.WriteString("\nAliases (these normalize on write, use the canonical tag):\n")
		for i, pair := range aliasHits {
			if i >= limit {
				break
			}
			fmt.Fprintf(&out, "#%s → #%s\n", pair[0], pair[1])
		}
	}
	return strings.TrimRight(out.String(), "\n")
}
