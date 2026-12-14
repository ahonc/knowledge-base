package kb

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// Service is the write-side command layer behind the MCP tools. It owns the
// conventional file mapping, body templates, duplicate-write handling, and tag
// normalization; reads and generic updates stay on Repo.
//
// The public methods intentionally mirror the MCP tool arguments positionally:
// topic/project first, then the content fields, optional provenance, and tags.
// In particular WriteHandoff keeps its four optional sections as plain strings;
// an empty or whitespace-only section is omitted from the generated body, so no
// pointer or options struct is needed. WriteWebFinding, WriteCV, and WriteDoc
// use pointer fields only where omission is semantically different from an empty value.
type Service struct {
	repo *Repo
}

func NewService(repo *Repo) *Service {
	return &Service{repo: repo}
}

// guardExactDuplicate guards the "same heading already on this document" case.
// retry is true when the write is an exact repeat of the existing chunk, which
// is the correct response to a committed write whose reply was lost. A heading
// reused by different content is refused; similar-but-reworded headings are
// only warnings (DupWarning), never blocks.
func (s *Service) guardExactDuplicate(ctx context.Context, documentID int64, file, heading, body string) (retryID int64, retry bool, err error) {
	existing, found, err := s.repo.ChunkIDByHeading(ctx, documentID, heading)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return 0, false, nil
	}

	chunk, err := s.repo.ReadChunk(ctx, existing)
	if err != nil {
		return 0, false, err
	}
	if chunk != nil && strings.TrimSpace(chunk.Body) == strings.TrimSpace(body) {
		return existing, true, nil
	}

	return 0, false, &DuplicateChunkError{Message: fmt.Sprintf(
		"a section with this heading already exists in %s as chunk #%d — use kb_update instead",
		file, existing,
	)}
}

// DupWarning formats trigram-similar existing headings in the same kind. Tools
// append this note after a successful write so reworded knowledge can be merged
// with kb_update instead of silently proliferating. It returns "" when none.
func (s *Service) DupWarning(ctx context.Context, kind, heading string) (string, error) {
	similar, err := s.repo.SimilarHeadings(ctx, kind, heading)
	if err != nil {
		return "", err
	}
	if len(similar) == 0 {
		return "", nil
	}

	var out strings.Builder
	out.WriteString("similar existing ")
	out.WriteString(kind)
	out.WriteString("(s): ")
	for i, hit := range similar {
		if i > 0 {
			out.WriteString("; ")
		}
		// Crystal interpolates the rounded Float64 percentage, so an integral
		// similarity still carries one decimal place; the trailing space inside
		// every hit is also visible before each semicolon and the final dash.
		fmt.Fprintf(&out, "#%d \"%s\" (%.1f%%) ", hit.ID, truncateRunes(hit.Heading, 60), math.Round(hit.Similarity*100))
	}
	out.WriteString("— consider kb_update instead")
	return out.String(), nil
}

// validatePathSegment rejects the path syntax that would let a topic or
// project escape the conventional KB directory once the dirty-document
// sweeper renders it. Ordinary spaces and Unicode stay legal; only traversal
// and separators are blocked.
func validatePathSegment(label, value string) error {
	if value == "." || value == ".." || strings.ContainsAny(value, "/\\\x00") {
		return fmt.Errorf("%s must be a single path segment, not a path", label)
	}
	return nil
}

// WriteFinding writes findings/<topic>.md (kind=finding).
func (s *Service) WriteFinding(ctx context.Context, topic, heading, content, summary string, tags []string) (int64, error) {
	if err := validatePathSegment("topic", topic); err != nil {
		return 0, err
	}
	if err := ValidateChunk("finding", heading, content, tags, summary); err != nil {
		return 0, err
	}
	file := "findings/" + topic + ".md"
	documentID, err := s.repo.FindOrCreateDocument(ctx, file, "findings", nil)
	if err != nil {
		return 0, err
	}
	if retryID, retry, err := s.guardExactDuplicate(ctx, documentID, file, heading, content); err != nil {
		return 0, err
	} else if retry {
		return retryID, nil
	}

	normalizedTags, err := s.NormalizeTags(ctx, tags)
	if err != nil {
		return 0, err
	}
	position, err := s.repo.NextPosition(ctx, documentID)
	if err != nil {
		return 0, err
	}
	return s.repo.InsertChunk(ctx, documentID, "finding", position, heading, 2, content,
		nil, &summary, normalizedTags, []string{topic})
}

// WriteWebFinding records something useful learned from a URL in
// findings/<project>.md without requiring the caller to format Markdown. A nil
// summary is generated from the takeaway's first sentence; a nil sourceTitle
// uses the bare URL as the source link text.
func (s *Service) WriteWebFinding(ctx context.Context, project, heading, url, takeaway string, summary, sourceTitle *string, tags []string) (int64, error) {
	sourceLine := url
	if sourceTitle != nil {
		sourceLine = "[" + *sourceTitle + "](" + url + ")"
	}
	content := "**What:** " + takeaway + "\n\n**Source:** " + sourceLine

	resolvedSummary := takeaway
	if summary != nil {
		resolvedSummary = *summary
	} else {
		// Derive a summary from the first sentence of the takeaway, clamped to
		// the validator's 180-character limit so a long, period-free takeaway passes.
		first := strings.TrimSpace(strings.Split(takeaway, ".")[0]) + "."
		if utf8.RuneCountInString(first) > 180 {
			runes := []rune(first)
			first = strings.TrimSpace(string(runes[:177])) + "..."
		}
		resolvedSummary = first
	}

	return s.WriteFinding(ctx, project, heading, content, resolvedSummary, tags)
}

// WriteLesson writes one canonical lesson chunk onto lessons/<topic>.md for
// each topic. Every placement points at the same chunk, so the lesson appears
// on every topic page yet is edited once.
func (s *Service) WriteLesson(ctx context.Context, heading, content string, topics []string, summary string, tags []string) (int64, error) {
	if len(topics) == 0 {
		return 0, errors.New("a lesson needs at least one topic")
	}
	for _, topic := range topics {
		if err := validatePathSegment("topic", topic); err != nil {
			return 0, err
		}
	}
	if err := ValidateChunk("lesson", heading, content, tags, summary); err != nil {
		return 0, err
	}

	normalizedTags, err := s.NormalizeTags(ctx, tags)
	if err != nil {
		return 0, err
	}
	var chunkID int64
	for _, topic := range uniqueStrings(topics) {
		file := "lessons/" + topic + ".md"
		documentID, err := s.repo.FindOrCreateDocument(ctx, file, "lessons", nil)
		if err != nil {
			return 0, err
		}
		if retryID, retry, err := s.guardExactDuplicate(ctx, documentID, file, heading, content); err != nil {
			return 0, err
		} else if retry {
			if chunkID == 0 {
				chunkID = retryID
			}
			continue
		}

		position, err := s.repo.NextPosition(ctx, documentID)
		if err != nil {
			return 0, err
		}
		id, err := s.repo.InsertChunk(ctx, documentID, "lesson", position, heading, 2, content,
			nil, &summary, normalizedTags, topics)
		if err != nil {
			return 0, err
		}
		if chunkID == 0 {
			chunkID = id
		}
	}
	return chunkID, nil
}

// WriteAbout writes about/<project>.md, which holds exactly one chunk. A
// rewrite updates that chunk in place. If the file somehow holds several
// chunks, refuse rather than guess which one to drop.
func (s *Service) WriteAbout(ctx context.Context, project, content, summary string, tags []string) (int64, error) {
	if err := validatePathSegment("project", project); err != nil {
		return 0, err
	}
	if err := ValidateChunk("about", project, content, tags, summary); err != nil {
		return 0, err
	}
	projectID, err := s.repo.UpsertProject(ctx, project)
	if err != nil {
		return 0, err
	}
	file := "about/" + project + ".md"
	documentID, err := s.repo.FindOrCreateDocument(ctx, file, "about", &projectID)
	if err != nil {
		return 0, err
	}
	ids, err := s.repo.ChunkIDsForDocument(ctx, documentID)
	if err != nil {
		return 0, err
	}

	normalizedTags, err := s.NormalizeTags(ctx, tags)
	if err != nil {
		return 0, err
	}
	switch len(ids) {
	case 0:
		return s.repo.InsertChunk(ctx, documentID, "about", 0, project, 1, content,
			nil, &summary, normalizedTags, nil)
	case 1:
		_, err := s.repo.UpdateChunk(ctx, ids[0], UpdateChunkInput{
			Body:    &content,
			Summary: &summary,
			Tags:    normalizedTags,
		})
		if err != nil {
			return 0, err
		}
		return ids[0], nil
	default:
		return 0, fmt.Errorf("%s has %d chunks; refusing to overwrite (expected exactly one). Resolve manually.", file, len(ids))
	}
}

// WriteHandoff writes sessions/<project>-<date>.md (kind=session), building
// the structured body used by the /gtfo workflow. Empty optional sections are
// omitted. InsertChunk's content-hash reuse makes an exact retried handoff
// idempotent without a heading guard.
func (s *Service) WriteHandoff(ctx context.Context, project, accomplished string, date time.Time, summary, inProgress, decisions, nextSteps, openQuestions string, tags []string) (int64, error) {
	if err := validatePathSegment("project", project); err != nil {
		return 0, err
	}
	dateText := date.Format("2006-01-02")
	heading := project + " session " + dateText

	var body strings.Builder
	body.WriteString("**Accomplished:**\n")
	body.WriteString(strings.TrimSpace(accomplished))
	body.WriteByte('\n')
	for _, section := range []struct {
		label string
		value string
	}{
		{"In progress / blocked", inProgress},
		{"Key decisions", decisions},
		{"Next steps", nextSteps},
		{"Open questions", openQuestions},
	} {
		value := strings.TrimSpace(section.value)
		if value == "" {
			continue
		}
		body.WriteString("\n**")
		body.WriteString(section.label)
		body.WriteString(":**\n")
		body.WriteString(value)
		body.WriteByte('\n')
	}

	bodyText := body.String()
	if err := ValidateChunk("session", heading, bodyText, tags, summary); err != nil {
		return 0, err
	}
	projectID, err := s.repo.UpsertProject(ctx, project)
	if err != nil {
		return 0, err
	}
	file := "sessions/" + project + "-" + dateText + ".md"
	documentID, err := s.repo.FindOrCreateDocument(ctx, file, "sessions", &projectID)
	if err != nil {
		return 0, err
	}
	normalizedTags, err := s.NormalizeTags(ctx, tags)
	if err != nil {
		return 0, err
	}
	position, err := s.repo.NextPosition(ctx, documentID)
	if err != nil {
		return 0, err
	}
	return s.repo.InsertChunk(ctx, documentID, "session", position, heading, 2, bodyText,
		&date, &summary, normalizedTags, nil)
}

// WriteCV writes cv/DEMO.md (cv_demo) or cv/TECHNOLOGIES.md (cv_tech). CV
// entries carry no tags. The heading is the canonical "project — title (date)".
func (s *Service) WriteCV(ctx context.Context, kind, project, title, body, summary string, date *time.Time) (int64, error) {
	if kind != "cv_demo" && kind != "cv_tech" {
		return 0, errors.New("cv kind must be cv_demo or cv_tech")
	}
	heading := project + " — " + title
	if date != nil {
		heading += " (" + date.Format("2006-01-02") + ")"
	}
	if err := ValidateChunk(kind, heading, body, nil, summary); err != nil {
		return 0, err
	}

	file := "cv/DEMO.md"
	if kind == "cv_tech" {
		file = "cv/TECHNOLOGIES.md"
	}
	projectID, err := s.repo.UpsertProject(ctx, project)
	if err != nil {
		return 0, err
	}
	documentID, err := s.repo.FindOrCreateDocument(ctx, file, "cv", &projectID)
	if err != nil {
		return 0, err
	}
	if retryID, retry, err := s.guardExactDuplicate(ctx, documentID, file, heading, body); err != nil {
		return 0, err
	} else if retry {
		return retryID, nil
	}
	position, err := s.repo.NextPosition(ctx, documentID)
	if err != nil {
		return 0, err
	}
	return s.repo.InsertChunk(ctx, documentID, kind, position, heading, 2, body,
		date, &summary, nil, nil)
}

// WritePlan appends a section to plans/<project>.md (kind=plan). Task-level
// checkbox edits belong to the items table, not to plan markdown.
func (s *Service) WritePlan(ctx context.Context, project, heading, content, summary string, tags []string) (int64, error) {
	if err := validatePathSegment("project", project); err != nil {
		return 0, err
	}
	if err := ValidateChunk("plan", heading, content, tags, summary); err != nil {
		return 0, err
	}
	projectID, err := s.repo.UpsertProject(ctx, project)
	if err != nil {
		return 0, err
	}
	file := "plans/" + project + ".md"
	documentID, err := s.repo.FindOrCreateDocument(ctx, file, "plans", &projectID)
	if err != nil {
		return 0, err
	}
	if retryID, retry, err := s.guardExactDuplicate(ctx, documentID, file, heading, content); err != nil {
		return 0, err
	} else if retry {
		return retryID, nil
	}
	normalizedTags, err := s.NormalizeTags(ctx, tags)
	if err != nil {
		return 0, err
	}
	position, err := s.repo.NextPosition(ctx, documentID)
	if err != nil {
		return 0, err
	}
	return s.repo.InsertChunk(ctx, documentID, "plan", position, heading, 2, content,
		nil, &summary, normalizedTags, nil)
}

// WriteDoc appends a section to docs/<project>/<file>.md (kind=doc). File is
// the doc slug within the project, never a path. Date is optional provenance.
func (s *Service) WriteDoc(ctx context.Context, project, file, heading, content, summary string, tags []string, date *time.Time) (int64, error) {
	if file == "" {
		return 0, errors.New("doc file must be a slug, not a path")
	}
	if err := validatePathSegment("project", project); err != nil {
		return 0, err
	}
	if err := validatePathSegment("doc file", file); err != nil {
		return 0, errors.New("doc file must be a slug, not a path")
	}
	if err := ValidateChunk("doc", heading, content, tags, summary); err != nil {
		return 0, err
	}
	projectID, err := s.repo.UpsertProject(ctx, project)
	if err != nil {
		return 0, err
	}
	path := "docs/" + project + "/" + file + ".md"
	documentID, err := s.repo.FindOrCreateDocument(ctx, path, "docs", &projectID)
	if err != nil {
		return 0, err
	}
	if retryID, retry, err := s.guardExactDuplicate(ctx, documentID, path, heading, content); err != nil {
		return 0, err
	} else if retry {
		return retryID, nil
	}
	normalizedTags, err := s.NormalizeTags(ctx, tags)
	if err != nil {
		return 0, err
	}
	position, err := s.repo.NextPosition(ctx, documentID)
	if err != nil {
		return 0, err
	}
	return s.repo.InsertChunk(ctx, documentID, "doc", position, heading, 2, content,
		date, &summary, normalizedTags, nil)
}

// NormalizeTags resolves registry aliases to canonical tags while preserving
// unknown tags verbatim. As in the Crystal service, all normalized canonical
// tags precede the unknown verbatim tags, and the result is deduplicated.
func (s *Service) NormalizeTags(ctx context.Context, tags []string) ([]string, error) {
	if len(tags) == 0 {
		return make([]string, 0), nil
	}
	rows, err := s.repo.TagRows(ctx)
	if err != nil {
		return nil, err
	}
	return normalizeTagsWithRows(tags, rows), nil
}

// normalizeTagsWithRows is the pure part of tag normalization. Rows use the
// tags table shape: a row with AliasOf is a spelling of its target, while rows
// without AliasOf are canonical. DB-backed registries lowercase both sides.
func normalizeTagsWithRows(tags []string, rows []TagRow) []string {
	canonicalTags := make(map[string]bool)
	aliases := make(map[string]string)
	for _, row := range rows {
		if row.AliasOf == nil {
			canonicalTags[strings.ToLower(row.Name)] = true
		} else {
			aliases[strings.ToLower(row.Name)] = strings.ToLower(*row.AliasOf)
		}
	}
	// An alias pointing at a missing canonical tag must not rewrite a caller's
	// tag into the void; the tag then stays verbatim, like any other unknown.
	for alias, target := range aliases {
		if !canonicalTags[target] {
			delete(aliases, alias)
		}
	}

	normalized := make([]string, 0, len(tags))
	unknown := make([]string, 0)
	seenNormalized := make(map[string]bool)
	for _, tag := range tags {
		lower := strings.ToLower(tag)
		canonical, known := lower, canonicalTags[lower]
		if !known {
			canonical, known = aliases[lower]
		}
		if known {
			if !seenNormalized[canonical] {
				seenNormalized[canonical] = true
				normalized = append(normalized, canonical)
			}
			continue
		}
		unknown = append(unknown, tag)
	}

	combined := append(normalized, unknown...)
	result := make([]string, 0, len(combined))
	seen := make(map[string]bool)
	for _, tag := range combined {
		if !seen[tag] {
			seen[tag] = true
			result = append(result, tag)
		}
	}
	return result
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func truncateRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit])
}
