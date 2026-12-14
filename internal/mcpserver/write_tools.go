package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bobikx/kb-mcp-go/internal/kb"
)

func registerWriteTools(server *mcp.Server, repo *kb.Repo, service *kb.Service, personalExtensions bool) {
	type findingInput struct {
		Topic   string `json:"topic" jsonschema:"Topic / domain / language (the findings file)"`
		Heading string `json:"heading" jsonschema:"Section heading"`
		Content string `json:"content" jsonschema:"Markdown body; include a nonempty **Source:** citation (docs, paper, or observation)"`
		Summary string `json:"summary" jsonschema:"One-line summary for search previews (required, max 180 chars)"`
		Tags    string `json:"tags,omitempty" jsonschema:"Comma-separated tags"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_finding", Description: "Record a reference finding (how something works). Goes to findings/<topic>.md. Use kb_lesson instead for experiential 'what to do/avoid' notes. Content requires a nonempty **Source:** citation; summary is required (max 180 characters).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in findingInput) (*mcp.CallToolResult, any, error) {
		in.Topic, in.Heading, in.Content, in.Summary = presence(in.Topic), presence(in.Heading), presence(in.Content), presence(in.Summary)
		if missing := missingStrings("topic", in.Topic, "heading", in.Heading, "content", in.Content, "summary", in.Summary); missing != "" {
			return textResult(missing)
		}
		warning := dupWarning(ctx, service, "finding", in.Heading)
		id, err := service.WriteFinding(ctx, in.Topic, in.Heading, in.Content, in.Summary, kb.ParseList(in.Tags))
		if err != nil {
			return textResult(writeErrorText(err))
		}
		text := fmt.Sprintf("Wrote finding [%d] to findings/%s.md", id, in.Topic)
		text = appendDupWarning(text, warning)
		return textResult(text)
	})

	type webFindingInput struct {
		Project     string `json:"project" jsonschema:"Project name / topic (the findings file)"`
		Heading     string `json:"heading" jsonschema:"Section heading describing the takeaway"`
		URL         string `json:"url" jsonschema:"Source URL"`
		Takeaway    string `json:"takeaway" jsonschema:"What you learned from the page, in plain language"`
		SourceTitle string `json:"source_title,omitempty" jsonschema:"Human-readable title of the page (optional)"`
		Summary     string `json:"summary,omitempty" jsonschema:"One-line summary for search previews (optional, max 180 characters; auto-generated from takeaway)"`
		Tags        string `json:"tags,omitempty" jsonschema:"Comma-separated tags"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_web_finding", Description: "Save a web page/article as a finding. Use after fetching a useful URL. Goes to findings/<project>.md with a source link. Optional summary has max 180 characters; generated from takeaway if omitted.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in webFindingInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Heading, in.URL, in.Takeaway = presence(in.Project), presence(in.Heading), presence(in.URL), presence(in.Takeaway)
		if missing := missingStrings("project", in.Project, "heading", in.Heading, "url", in.URL, "takeaway", in.Takeaway); missing != "" {
			return textResult(missing)
		}
		summaryText := presence(in.Summary)
		var summary *string
		if summaryText != "" {
			summary = &summaryText
		}
		titleText := presence(in.SourceTitle)
		var title *string
		if titleText != "" {
			title = &titleText
		}
		warning := dupWarning(ctx, service, "finding", in.Heading)
		id, err := service.WriteWebFinding(ctx, in.Project, in.Heading, in.URL, in.Takeaway, summary, title, kb.ParseList(in.Tags))
		if err != nil {
			return textResult(writeErrorText(err))
		}
		text := fmt.Sprintf("Wrote web finding [%d] to findings/%s.md", id, in.Project)
		text = appendDupWarning(text, warning)
		return textResult(text)
	})

	type lessonInput struct {
		Heading string `json:"heading" jsonschema:"Lesson heading"`
		Content string `json:"content" jsonschema:"Markdown body (include **Why:** / **How to apply:**)"`
		Topics  string `json:"topics" jsonschema:"Comma-separated topics (first = home file); may include a project name"`
		Summary string `json:"summary" jsonschema:"One-line summary for search previews (required, max 180 chars)"`
		Tags    string `json:"tags,omitempty" jsonschema:"Comma-separated tags"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_lesson", Description: "Record an experiential lesson (a correction/practice, ideally with Why + How-to-apply). Goes to lessons/<first-topic>.md and carries all topics (replaces the old dual-filing). Summary is required (max 180 characters).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in lessonInput) (*mcp.CallToolResult, any, error) {
		in.Heading, in.Content, in.Summary = presence(in.Heading), presence(in.Content), presence(in.Summary)
		topics := kb.ParseList(in.Topics)
		topicValue := ""
		if len(topics) != 0 {
			topicValue = topics[0]
		}
		if missing := missingStrings("heading", in.Heading, "content", in.Content, "topics", topicValue, "summary", in.Summary); missing != "" {
			return textResult(missing)
		}
		warning := dupWarning(ctx, service, "lesson", in.Heading)
		id, err := service.WriteLesson(ctx, in.Heading, in.Content, topics, in.Summary, kb.ParseList(in.Tags))
		if err != nil {
			return textResult(writeErrorText(err))
		}
		text := fmt.Sprintf("Wrote lesson [%d] to lessons/%s.md", id, topics[0])
		text = appendDupWarning(text, warning)
		return textResult(text)
	})

	type aboutInput struct {
		Project string `json:"project" jsonschema:"Project name"`
		Content string `json:"content" jsonschema:"Markdown body"`
		Summary string `json:"summary" jsonschema:"One-line summary for search previews (required, max 180 chars)"`
		Tags    string `json:"tags,omitempty" jsonschema:"Comma-separated tags"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_about", Description: "Set a project's about description (about/<project>.md, one chunk per file). Updates in place if it exists; refuses if the file unexpectedly holds multiple chunks. Summary is required (max 180 characters).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in aboutInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Content, in.Summary = presence(in.Project), presence(in.Content), presence(in.Summary)
		if missing := missingStrings("project", in.Project, "content", in.Content, "summary", in.Summary); missing != "" {
			return textResult(missing)
		}
		id, err := service.WriteAbout(ctx, in.Project, in.Content, in.Summary, kb.ParseList(in.Tags))
		if err != nil {
			return textResult(writeErrorText(err))
		}
		return textResult(fmt.Sprintf("Wrote about [%d] to about/%s.md", id, in.Project))
	})

	type handoffInput struct {
		Project       string `json:"project" jsonschema:"Project name"`
		Accomplished  string `json:"accomplished" jsonschema:"What was accomplished"`
		Date          string `json:"date,omitempty" jsonschema:"YYYY-MM-DD (default today)"`
		InProgress    string `json:"in_progress,omitempty" jsonschema:"In progress / blocked"`
		Decisions     string `json:"decisions,omitempty" jsonschema:"Key decisions and why"`
		NextSteps     string `json:"next_steps,omitempty" jsonschema:"Next steps"`
		OpenQuestions string `json:"open_questions,omitempty" jsonschema:"Open questions for Olek"`
		Summary       string `json:"summary" jsonschema:"One-line summary for search previews (required, max 180 chars)"`
		Tags          string `json:"tags,omitempty" jsonschema:"Comma-separated tags"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_handoff", Description: "Write a session handoff to sessions/<project>-<date>.md. Pass only the non-empty fields. Summary is required (max 180 characters).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in handoffInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Accomplished, in.Summary = presence(in.Project), presence(in.Accomplished), presence(in.Summary)
		if missing := missingStrings("project", in.Project, "accomplished", in.Accomplished, "summary", in.Summary); missing != "" {
			return textResult(missing)
		}
		date := time.Now().UTC().Truncate(24 * time.Hour)
		if parsed := parseOptionalDate(presence(in.Date)); parsed != nil {
			date = *parsed
		}
		id, err := service.WriteHandoff(ctx, in.Project, in.Accomplished, date, in.Summary, in.InProgress, in.Decisions, in.NextSteps, in.OpenQuestions, kb.ParseList(in.Tags))
		if err != nil {
			return textResult(writeErrorText(err))
		}
		return textResult(fmt.Sprintf("Wrote session [%d] to sessions/%s-%s.md", id, in.Project, date.Format("2006-01-02")))
	})

	type cvInput struct {
		Kind    string `json:"kind" jsonschema:"cv_demo or cv_tech"`
		Project string `json:"project" jsonschema:"Project name"`
		Title   string `json:"title" jsonschema:"Short title"`
		Body    string `json:"body" jsonschema:"Markdown body"`
		Summary string `json:"summary" jsonschema:"One-line summary for search previews (required, max 180 chars)"`
		Date    string `json:"date,omitempty" jsonschema:"YYYY-MM-DD (optional)"`
	}
	addOptionalTool(personalExtensions, server, &mcp.Tool{
		Name: "kb_cv", Description: "Add a CV entry. kind=cv_demo -> cv/DEMO.md (problems solved); kind=cv_tech -> cv/TECHNOLOGIES.md (tech used with depth). CV entries carry no tags. Summary is required (max 180 characters).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in cvInput) (*mcp.CallToolResult, any, error) {
		in.Kind, in.Project, in.Title, in.Body, in.Summary = presence(in.Kind), presence(in.Project), presence(in.Title), presence(in.Body), presence(in.Summary)
		if missing := missingStrings("kind", in.Kind, "project", in.Project, "title", in.Title, "body", in.Body, "summary", in.Summary); missing != "" {
			return textResult(missing)
		}
		date := parseOptionalDate(presence(in.Date))
		id, err := service.WriteCV(ctx, in.Kind, in.Project, in.Title, in.Body, in.Summary, date)
		if err != nil {
			return textResult(writeErrorText(err))
		}
		return textResult(fmt.Sprintf("Wrote cv entry [%d]", id))
	})

	type planInput struct {
		Project string `json:"project" jsonschema:"Project name"`
		Heading string `json:"heading" jsonschema:"Section heading"`
		Content string `json:"content" jsonschema:"Markdown body"`
		Summary string `json:"summary" jsonschema:"One-line summary for search previews (required, max 180 chars)"`
		Tags    string `json:"tags,omitempty" jsonschema:"Comma-separated tags"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_plan", Description: "Append a section to a project's plan (plans/<project>.md) — narrative only: decisions, context, session logs. Tasks do NOT go here: capture them with kb_item_add, promote curated work with kb_ticket_create. Checkbox lines are rejected by the validator. Summary is required (max 180 characters).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in planInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.Heading, in.Content, in.Summary = presence(in.Project), presence(in.Heading), presence(in.Content), presence(in.Summary)
		if missing := missingStrings("project", in.Project, "heading", in.Heading, "content", in.Content, "summary", in.Summary); missing != "" {
			return textResult(missing)
		}
		warning := dupWarning(ctx, service, "plan", in.Heading)
		id, err := service.WritePlan(ctx, in.Project, in.Heading, in.Content, in.Summary, kb.ParseList(in.Tags))
		if err != nil {
			return textResult(writeErrorText(err))
		}
		text := fmt.Sprintf("Wrote plan section [%d] to plans/%s.md", id, in.Project)
		text = appendDupWarning(text, warning)
		return textResult(text)
	})

	type docInput struct {
		Project string `json:"project" jsonschema:"Project name"`
		File    string `json:"file" jsonschema:"Doc slug within the project (e.g. calibration-ranges)"`
		Heading string `json:"heading" jsonschema:"Section heading"`
		Content string `json:"content" jsonschema:"Markdown body"`
		Summary string `json:"summary" jsonschema:"One-line summary for search previews (required, max 180 chars)"`
		Tags    string `json:"tags,omitempty" jsonschema:"Comma-separated tags"`
		Date    string `json:"date,omitempty" jsonschema:"YYYY-MM-DD (optional) — sets chunk_date for provenance, e.g. original save date of migrated content"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_doc", Description: "Append a section to a project reference doc (docs/<project>/<file>.md) — calibration tables, design rationale, research notes. `file` is the doc slug within the project (no slashes). Summary is required (max 180 characters).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in docInput) (*mcp.CallToolResult, any, error) {
		in.Project, in.File, in.Heading, in.Content, in.Summary = presence(in.Project), presence(in.File), presence(in.Heading), presence(in.Content), presence(in.Summary)
		if missing := missingStrings("project", in.Project, "file", in.File, "heading", in.Heading, "content", in.Content, "summary", in.Summary); missing != "" {
			return textResult(missing)
		}
		date := parseOptionalDate(presence(in.Date))
		warning := dupWarning(ctx, service, "doc", in.Heading)
		id, err := service.WriteDoc(ctx, in.Project, in.File, in.Heading, in.Content, in.Summary, kb.ParseList(in.Tags), date)
		if err != nil {
			return textResult(writeErrorText(err))
		}
		text := fmt.Sprintf("Wrote doc section [%d] to docs/%s/%s.md", id, in.Project, in.File)
		text = appendDupWarning(text, warning)
		return textResult(text)
	})

	// Edits ------------------------------------------------------------------

	type updateInput struct {
		ChunkID *int64  `json:"chunk_id" jsonschema:"The chunk id (from kb_search)"`
		Heading string  `json:"heading,omitempty" jsonschema:"New heading (optional) — renames in place, keeping the id"`
		Content string  `json:"content,omitempty" jsonschema:"New body (optional)"`
		Summary string  `json:"summary,omitempty" jsonschema:"New one-line summary (optional, max 180 characters)"`
		Tags    *string `json:"tags,omitempty" jsonschema:"Comma-separated tags to replace existing (optional)"`
		Topics  *string `json:"topics,omitempty" jsonschema:"Comma-separated topics to replace existing (optional)"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_update", Description: "Update a chunk by chunk_id: replace its heading, body, summary, and/or tags/topics. Keyed by id, so it cannot collide with another chunk, and a rename keeps the id and its placements. Summary max 180 characters.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in updateInput) (*mcp.CallToolResult, any, error) {
		if in.ChunkID == nil {
			return textResult("Error: missing required argument: chunk_id.")
		}
		chunkID := *in.ChunkID
		current, err := repo.ReadChunk(ctx, chunkID)
		if err != nil {
			return textResult(errorText(err))
		}
		if current == nil {
			return textResult(fmt.Sprintf("Error: no chunk with id %d.", chunkID))
		}
		update := kb.UpdateChunkInput{}
		effectiveHeading := current.Heading
		effectiveBody := current.Body
		effectiveSummary := ""
		if current.Summary != nil {
			effectiveSummary = *current.Summary
		}
		heading := presence(in.Heading)
		if heading != "" {
			update.Heading = &heading
			effectiveHeading = heading
		}
		content := presence(in.Content)
		if content != "" {
			update.Body = &content
			effectiveBody = content
		}
		summary := presence(in.Summary)
		if summary != "" {
			update.Summary = &summary
			effectiveSummary = summary
		}
		if in.Tags != nil {
			// Crystal chunk updates intentionally do not resolve tag aliases;
			// unlike ticket updates and initial writes, this path stores the
			// parsed replacement set verbatim.
			update.Tags = kb.ParseList(*in.Tags)
		}
		if in.Topics != nil {
			update.Topics = kb.ParseList(*in.Topics)
		}
		if update.Heading != nil || update.Body != nil || update.Summary != nil {
			validationTags := update.Tags
			if validationTags == nil {
				validationTags = current.Tags
			}
			if err := kb.ValidateChunk(current.Kind, effectiveHeading, effectiveBody, validationTags, effectiveSummary); err != nil {
				return textResult(writeErrorText(err))
			}
		}
		updated, err := repo.UpdateChunk(ctx, chunkID, update)
		if err != nil {
			return textResult(writeErrorText(err))
		}
		if !updated {
			return textResult(fmt.Sprintf("Error: no chunk with id %d.", chunkID))
		}
		return textResult(fmt.Sprintf("Updated chunk %d.", chunkID))
	})

	type deleteInput struct {
		ChunkID *int64 `json:"chunk_id" jsonschema:"The chunk id to delete"`
	}
	addTool(server, &mcp.Tool{
		Name: "kb_delete", Description: "Delete a single chunk by chunk_id. Explicit, one chunk at a time.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in deleteInput) (*mcp.CallToolResult, any, error) {
		if in.ChunkID == nil {
			return textResult("Error: chunk_id is required.")
		}
		chunkID := *in.ChunkID
		deleted, err := repo.DeleteChunk(ctx, chunkID)
		if err != nil {
			return textResult(errorText(err))
		}
		if !deleted {
			return textResult(fmt.Sprintf("Error: no chunk with id %d.", chunkID))
		}
		return textResult(fmt.Sprintf("Deleted chunk %d.", chunkID))
	})
}

func dupWarning(ctx context.Context, service *kb.Service, kind, heading string) string {
	warning, err := service.DupWarning(ctx, kind, heading)
	if err != nil {
		return ""
	}
	return warning
}

func appendDupWarning(text, warning string) string {
	if warning == "" {
		return text
	}
	return text + "\nNote: " + warning
}

func writeErrorText(err error) string {
	if err == nil {
		return ""
	}
	var validation *kb.ValidationError
	if errors.As(err, &validation) {
		return "Validation error: " + validation.Error()
	}
	var duplicate *kb.DuplicateChunkError
	if errors.As(err, &duplicate) {
		return "Error: " + duplicate.Error() + ". Use kb_search or kb_related to find the existing chunk and update it instead."
	}
	return errorText(err)
}
