package kb

import (
	"errors"
	"strings"
	"testing"
)

const validFindingBody = "This finding has enough words to pass validation.\n\n**Source:** https://example.com/article"

func validateError(t *testing.T, err error) *ValidationError {
	t.Helper()
	if err == nil {
		t.Fatal("expected validation error, got nil")
	}
	var validationErr *ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("expected ValidationError, got %T: %v", err, err)
	}
	return validationErr
}

func requireProblem(t *testing.T, err error, want string) {
	t.Helper()
	validationErr := validateError(t, err)
	for _, problem := range validationErr.Problems {
		if strings.Contains(problem, want) {
			return
		}
	}
	t.Fatalf("expected problem containing %q, got %q", want, validationErr.Error())
}

func TestValidateChunkAcceptsValidFinding(t *testing.T) {
	if err := ValidateChunk("finding", "Postgres keeps canonical state", validFindingBody, []string{"postgres"}, "A valid finding summary."); err != nil {
		t.Fatalf("valid finding rejected: %v", err)
	}
}

func TestValidateChunkRequiredFieldsAndLimits(t *testing.T) {
	tests := []struct {
		name    string
		kind    string
		heading string
		body    string
		tags    []string
		summary string
		want    string
	}{
		{name: "empty heading", kind: "finding", heading: " ", body: validFindingBody, summary: "summary", want: "heading is empty"},
		{name: "markdown heading", kind: "finding", heading: "## Leaked marker", body: validFindingBody, summary: "summary", want: "heading starts with '#'"},
		{name: "empty summary", kind: "finding", heading: "Heading", body: validFindingBody, want: "summary is required"},
		{name: "long summary", kind: "finding", heading: "Heading", body: validFindingBody, summary: strings.Repeat("x", 181), want: "summary is 181 characters (max 180)"},
		{name: "empty body", kind: "finding", heading: "Heading", body: " \n", summary: "summary", want: "body is empty"},
		{name: "body heading leak", kind: "finding", heading: "Heading", body: "## leaked heading\n\n" + validFindingBody, summary: "summary", want: "body starts with a heading line"},
		{name: "minimum words", kind: "finding", heading: "Heading", body: "too short **Source:** https://example.com", summary: "summary", want: "body is only 4 words (minimum 10)"},
		{name: "hash tag", kind: "finding", heading: "Heading", body: validFindingBody, tags: []string{"#postgres"}, summary: "summary", want: "contains '#'"},
		{name: "space in tag", kind: "finding", heading: "Heading", body: validFindingBody, tags: []string{"two words"}, summary: "summary", want: "contains whitespace"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireProblem(t, ValidateChunk(tt.kind, tt.heading, tt.body, tt.tags, tt.summary), tt.want)
		})
	}
}

func TestValidateChunkSummaryLimitCountsRunes(t *testing.T) {
	if err := ValidateChunk("finding", "Heading", validFindingBody, nil, strings.Repeat("ż", 180)); err != nil {
		t.Fatalf("180-rune summary rejected: %v", err)
	}
	requireProblem(t, ValidateChunk("finding", "Heading", validFindingBody, nil, strings.Repeat("ż", 181)), "summary is 181 characters")
}

func TestValidateChunkRejectsEmbeddedH1AndH2OutsideFences(t *testing.T) {
	body := "This finding has enough words to pass validation.\n\n## Details\n\n**Source:** https://example.com/article"
	requireProblem(t, ValidateChunk("finding", "Heading", body, nil, "summary"), "body contains an H1/H2 heading ('## Details')")

	fenced := "This finding has enough words to pass validation.\n\n```sh\n# comment, not markdown\n## also a comment\n```\n\n**Source:** https://example.com/article"
	if err := ValidateChunk("finding", "Heading", fenced, nil, "summary"); err != nil {
		t.Fatalf("fenced comment rejected as markdown heading: %v", err)
	}

	aboutBody := "This about body folds the whole file.\n\n# Whole file"
	if err := ValidateChunk("about", "project", aboutBody, nil, "summary"); err != nil {
		t.Fatalf("about chunks may fold H1/H2 structure: %v", err)
	}
}

func TestValidateChunkToolCallMarkupOnlyRejectedOutsideCode(t *testing.T) {
	bare := validFindingBody + "\n\n</content>"
	requireProblem(t, ValidateChunk("finding", "Heading", bare, nil, "summary"), "body contains tool-call markup ('</content>')")

	inlineQuoted := validFindingBody + "\n\nThe broken payload looked like `</content>` in the transcript."
	if err := ValidateChunk("finding", "Heading", inlineQuoted, nil, "summary"); err != nil {
		t.Fatalf("inline-quoted tool markup rejected: %v", err)
	}

	multiBacktickQuoted := validFindingBody + "\n\nThe quoting form `` `</content>` `` keeps markup inside code."
	if err := ValidateChunk("finding", "Heading", multiBacktickQuoted, nil, "summary"); err != nil {
		t.Fatalf("multi-backtick-quoted tool markup rejected: %v", err)
	}

	fenced := validFindingBody + "\n\n```xml\n</content>\n```"
	if err := ValidateChunk("finding", "Heading", fenced, nil, "summary"); err != nil {
		t.Fatalf("fenced tool markup rejected: %v", err)
	}

	gluedClosingFence := validFindingBody + "\n\n```xml\nexample\n```</content>"
	requireProblem(t, ValidateChunk("finding", "Heading", gluedClosingFence, nil, "summary"), "body contains tool-call markup ('</content>')")
}

func TestValidateChunkKindRules(t *testing.T) {
	plan := "This plan section has enough words.\n\n- [ ] capture as markdown state"
	requireProblem(t, ValidateChunk("plan", "Plan", plan, nil, "summary"), "must not contain checkbox items")

	lessonPrefix := "This lesson body deliberately carries enough words for validation without any extra sections at all."
	missingHow := lessonPrefix + " **Why:** because practice matters."
	requireProblem(t, ValidateChunk("lesson", "Lesson", missingHow, nil, "summary"), "lesson missing **How to apply:** section")
	missingWhy := lessonPrefix + " **How to apply:** use the practice deliberately."
	requireProblem(t, ValidateChunk("lesson", "Lesson", missingWhy, nil, "summary"), "lesson missing **Why:** section")
	if err := ValidateChunk("lesson", "Lesson", lessonPrefix+" **Why:** because practice matters. **How to apply:** use it deliberately.", nil, "summary"); err != nil {
		t.Fatalf("complete lesson rejected: %v", err)
	}

	findingWithoutSource := "This finding has enough words to pass validation but omits its citation."
	requireProblem(t, ValidateChunk("finding", "Finding", findingWithoutSource, nil, "summary"), "requires a nonempty **Source:** citation")

	nextLineSource := "This finding has enough words to pass validation.\n\n**Source:**\n  https://example.com/article"
	if err := ValidateChunk("finding", "Finding", nextLineSource, nil, "summary"); err != nil {
		t.Fatalf("source citation on the next line rejected: %v", err)
	}
}
