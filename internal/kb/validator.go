package kb

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ValidationError reports every validation problem found in one chunk.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string { return strings.Join(e.Problems, "; ") }

// MarkdownValidator validates knowledge chunks before they are persisted.
// The rules mirror the Crystal kb-mcp validator: conservative structural and
// template checks, with quoting in code as the deliberate escape hatch.
type MarkdownValidator struct {
	Kind    string
	Heading string
	Body    string
	Tags    []string
	Summary string
}

// ValidateChunk validates one chunk and returns all problems as one error.
func ValidateChunk(kind, heading, body string, tags []string, summary string) error {
	return MarkdownValidator{
		Kind:    kind,
		Heading: heading,
		Body:    body,
		Tags:    tags,
		Summary: summary,
	}.Validate()
}

// Validate returns a ValidationError containing every problem, or nil.
func (v MarkdownValidator) Validate() error {
	problems := v.Problems()
	if len(problems) == 0 {
		return nil
	}
	return &ValidationError{Problems: problems}
}

// Problems returns all validation problems without wrapping them in an error.
func (v MarkdownValidator) Problems() []string {
	problems := make([]string, 0)
	problems = append(problems, v.headingProblems()...)
	problems = append(problems, v.summaryProblems()...)
	problems = append(problems, v.bodyProblems()...)
	problems = append(problems, v.tagProblems()...)
	return problems
}

// Literals that mean a tool call's arguments were serialised into the body
// instead of arriving as separate fields.
var toolCallMarkers = []string{
	"<parameter name=",
	"</parameter>",
	"<invoke name=",
	"</invoke>",
	"<function_calls>",
	"</function_calls>",
	"<parameter",
	"<invoke",
}

// Closing tags named after write-tool arguments. A body carrying one of these
// is a collapsed field boundary, not prose.
var fieldClosingTags = []string{
	"</accomplished>",
	"</in_progress>",
	"</decisions>",
	"</next_steps>",
	"</open_questions>",
	"</content>",
	"</body>",
	"</summary>",
}

// Bare kb-specific argument tags, the third serialisation shape produced by
// some clients. Generic HTML-ish names such as <body> are intentionally not
// opening markers; their closing forms above still catch collapsed writes.
var fieldOpeningTags = []string{
	"<accomplished>",
	"<in_progress>",
	"<decisions>",
	"<next_steps>",
	"<open_questions>",
	"<tags>",
}

// Minimum body length in words for a non-CV chunk. CV entries may be shorter
// because they are often terse problem statements.
var minBodyWords = map[string]int{
	"finding": 10,
	"lesson":  15,
	"about":   5,
	"plan":    5,
	"session": 10,
	"doc":     10,
	"cv_demo": 5,
	"cv_tech": 5,
	"memory":  1,
}

func (v MarkdownValidator) headingProblems() []string {
	var problems []string
	heading := strings.TrimSpace(v.Heading)
	if heading == "" {
		problems = append(problems, "heading is empty")
	}
	if strings.HasPrefix(heading, "#") {
		problems = append(problems, "heading starts with '#' — do not include markdown markers")
	}
	return problems
}

func (v MarkdownValidator) summaryProblems() []string {
	var problems []string
	summary := strings.TrimSpace(v.Summary)
	if summary == "" {
		problems = append(problems, "summary is required for new chunks")
	} else if size := utf8.RuneCountInString(summary); size > 180 {
		problems = append(problems, fmt.Sprintf("summary is %d characters (max 180)", size))
	}
	return problems
}

func (v MarkdownValidator) bodyProblems() []string {
	var problems []string
	body := strings.TrimSpace(v.Body)
	if body == "" {
		return []string{"body is empty"}
	}

	// A leading heading marker means the heading leaked into the body or the
	// parser split incorrectly.
	if strings.HasPrefix(body, "# ") || strings.HasPrefix(body, "##") {
		problems = append(problems, "body starts with a heading line '#'")
	}

	if marker := firstToolCallMarker(body); marker != "" {
		problems = append(problems, fmt.Sprintf("body contains tool-call markup ('%s') outside code — the arguments after the first collapsed into it instead of arriving as separate fields, so the later ones are missing. Resend the write with each field as its own argument, and read the chunk back. To quote this markup deliberately, wrap it in backticks or a fenced code block", marker))
	}

	// Chunks are H2-granular (H3+ folds into the parent), so an embedded H1/H2
	// becomes structural on export and the re-parse splits the chunk. about and
	// memory are exempt because their chunks legitimately fold whole files.
	if v.Kind != "about" && v.Kind != "memory" {
		if hit := firstH1OrH2HeadingOutsideCode(body); hit != "" {
			problems = append(problems, fmt.Sprintf("body contains an H1/H2 heading ('%s') — chunks are H2-granular and must not embed top-level headings; split into separate writes, use **bold**, or demote to ###", hit))
		}
	}

	// Checkbox items live in the items table, not in chunk bodies: markdown
	// checkboxes are unsyncable state and were the main source of plan append-rot.
	if v.Kind == "plan" && checkboxRE.MatchString(body) {
		problems = append(problems, "plan bodies must not contain checkbox items ('- [ ] …') — use kb_item_add to capture tasks in the items table instead")
	}

	words := len(strings.Fields(body))
	minimum := minBodyWords[v.Kind]
	if minimum == 0 {
		minimum = 5
	}
	if words < minimum {
		problems = append(problems, fmt.Sprintf("body is only %d words (minimum %d)", words, minimum))
	}

	switch v.Kind {
	case "lesson":
		if !strings.Contains(body, "**Why:**") {
			problems = append(problems, "lesson missing **Why:** section")
		}
		if !strings.Contains(body, "**How to apply:**") {
			problems = append(problems, "lesson missing **How to apply:** section")
		}
	case "finding":
		if !sourceCitationRE.MatchString(textOutsideCode(body)) {
			problems = append(problems, "content requires a nonempty **Source:** citation (e.g. **Source:** https://example.org/article)")
		}
	}

	return problems
}

func (v MarkdownValidator) tagProblems() []string {
	var problems []string
	for _, tag := range v.Tags {
		if strings.Contains(tag, "#") {
			problems = append(problems, fmt.Sprintf("tag '%s' contains '#' — store tags without the hash marker", tag))
		}
		if strings.Contains(tag, " ") {
			problems = append(problems, fmt.Sprintf("tag '%s' contains whitespace", tag))
		}
	}
	// Unknown tags are intentionally valid: they are kept verbatim so new tags
	// can emerge from real content without forcing a registry edit first.
	return problems
}

var (
	atxHeadingRE     = regexp.MustCompile(`^[ \t]*#{1,6}[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$`)
	checkboxRE       = regexp.MustCompile(`(?m)^\s*[-*]\s+\[[ xX]\]`)
	sourceCitationRE = regexp.MustCompile(`\*\*Source:\*\*[ \t]*(?:\S|\n[ \t]*\S)`)
)

// firstH1OrH2HeadingOutsideCode returns the first H1/H2 ATX heading line
// outside fenced code blocks. H3+ is intentionally allowed because it folds
// into the parent chunk. Fenced `#` lines are often shell/C comments, not
// markdown structure, and must not trip this rule.
func firstH1OrH2HeadingOutsideCode(body string) string {
	inFence := false
	fence := ""
	for _, line := range splitLines(body) {
		stripped := strings.TrimSpace(line)
		if strings.HasPrefix(stripped, "```") || strings.HasPrefix(stripped, "~~~") {
			marker := stripped[:3]
			if inFence && marker == fence {
				inFence = false
			} else if !inFence {
				inFence = true
				fence = marker
			}
			continue
		}
		if inFence || !atxHeadingRE.MatchString(line) {
			continue
		}
		level := 0
		for _, r := range strings.TrimLeft(line, " \t") {
			if r != '#' {
				break
			}
			level++
		}
		if level <= 2 {
			return stripped
		}
	}
	return ""
}

// firstToolCallMarker returns the first tool-call marker outside fenced or
// inline code. Quoting is deliberate: chunks documenting this failure mode
// must be able to contain the markup they describe.
func firstToolCallMarker(body string) string {
	text := textOutsideCode(body)
	for _, markers := range [][]string{toolCallMarkers, fieldClosingTags, fieldOpeningTags} {
		for _, marker := range markers {
			if strings.Contains(text, marker) {
				return marker
			}
		}
	}
	return ""
}

// textOutsideCode removes fenced blocks and inline code spans while retaining
// newlines. Fence lines themselves are scanned after their fence characters are
// removed, so glued-on junk such as "```</content>" cannot hide a closing tag.
func textOutsideCode(body string) string {
	var out strings.Builder
	out.Grow(len(body))

	inFence := false
	fence := ""
	for _, line := range splitLines(body) {
		stripped := strings.TrimSpace(line)
		if strings.HasPrefix(stripped, "```") || strings.HasPrefix(stripped, "~~~") {
			marker := stripped[:3]
			if inFence && marker == fence {
				inFence = false
			} else if !inFence {
				inFence = true
				fence = marker
			}
			rest := strings.TrimLeft(stripped, "`")
			rest = strings.TrimLeft(rest, "~")
			out.WriteString(rest)
			out.WriteByte('\n')
			continue
		}
		if inFence {
			continue
		}
		out.WriteString(stripInlineCode(line))
		out.WriteByte('\n')
	}
	return out.String()
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	// Crystal's each_line does not yield an extra empty line for a single
	// trailing newline, though it does yield empty lines before that newline.
	if strings.HasSuffix(s, "\n") {
		lines = lines[:len(lines)-1]
	}
	trailingNewline := strings.HasSuffix(s, "\n")
	for i := range lines {
		// each_line chomps the carriage return only when it belongs to a CRLF
		// terminator; a lone trailing \r remains part of the final line.
		if i < len(lines)-1 || trailingNewline {
			lines[i] = strings.TrimSuffix(lines[i], "\r")
		}
	}
	return lines
}

// stripInlineCode replaces each backtick-delimited span with one space. The
// closing delimiter must use the same number of backticks as the opening
// delimiter, including the multi-backtick form used to quote a backtick.
func stripInlineCode(line string) string {
	var out strings.Builder
	out.Grow(len(line))

	for i := 0; i < len(line); {
		if line[i] != '`' {
			out.WriteByte(line[i])
			i++
			continue
		}

		maxRun := backtickRunLength(line, i)
		matched := false
		// Backtracking in the original regex can choose a shorter opening run
		// when the longest run has no matching closer, so try long to short.
		for size := maxRun; size >= 1; size-- {
			if closeStart, ok := indexBacktickRun(line, i+size, size); ok {
				out.WriteByte(' ')
				i = closeStart + size
				matched = true
				break
			}
		}
		if !matched {
			out.WriteByte(line[i])
			i++
		}
	}
	return out.String()
}

func backtickRunLength(s string, start int) int {
	end := start
	for end < len(s) && s[end] == '`' {
		end++
	}
	return end - start
}

// indexBacktickRun finds the earliest run of at least size backticks. The
// original regex does not require a boundary after the closing delimiter, so a
// longer run satisfies a shorter backreference at its first backticks.
func indexBacktickRun(s string, start, size int) (int, bool) {
	for i := start; i < len(s); i++ {
		if s[i] == '`' && backtickRunLength(s, i) >= size {
			return i, true
		}
	}
	return 0, false
}
