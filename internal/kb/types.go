package kb

import (
	"crypto/sha1"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Kinds mirrors the CHECK constraint in the kb-mcp schema. Chunk identity is
// the surrogate chunk_id; these values describe content, never storage location.
var Kinds = map[string]bool{
	"finding": true, "lesson": true, "about": true, "plan": true,
	"session": true, "doc": true, "cv_demo": true, "cv_tech": true,
	"memory": true,
}

const (
	SearchPageSize  = 25
	TagListingLimit = 100
	TLDRMaxBullets  = 8
	TLDRMaxChars    = 240
)

// Hit is the lightweight row shape returned by search and list operations.
// For tickets ID is ticket_id, FilePath is the human ref, and Entity is "ticket".
type Hit struct {
	ID             int64
	FilePath       string
	Kind           string
	Heading        string
	Preview        string
	Tags           []string
	Date           *time.Time
	Entity         string
	Headline       string
	RelevanceScore float64
}

// FullChunk is the complete chunk returned by kb_read.
type FullChunk struct {
	ID       int64
	FilePath string
	Kind     string
	Heading  string
	Body     string
	Summary  *string
	Tags     []string
	Date     *time.Time
}

type Document struct {
	ID          int64
	FilePath    string
	Directory   string
	ProjectID   *int64
	Preamble    *string
	Frontmatter *string
}

type TagUsage struct {
	Name string
	Uses int
}

type TagRow struct {
	Name    string
	AliasOf *string
	Weight  *string
}

// ParseList accepts the two shapes callers naturally use for tags/topics:
// comma-separated values and whitespace-separated "#tag #tag" lines.
func ParseList(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || unicode.IsSpace(r)
	})
	out := make([]string, 0, len(fields))
	for _, field := range fields {
		field = strings.TrimSpace(strings.TrimLeft(field, "#"))
		if field != "" {
			out = append(out, field)
		}
	}
	return out
}

var whitespaceRE = regexp.MustCompile(`\s+`)

// ContentHash is the global content identity used by the Postgres unique
// index. It intentionally ignores casing, repeated whitespace, and blank-edge
// noise while remaining sensitive to real content edits.
func ContentHash(heading, body string) string {
	h := whitespaceRE.ReplaceAllString(strings.ToLower(strings.TrimSpace(heading)), " ")
	b := StripBlankEdges(body)
	b = regexp.MustCompile(`\n{3,}`).ReplaceAllString(b, "\n\n")
	b = strings.TrimRight(b, " \t\r\n")
	sum := sha1.Sum([]byte(h + "\n\n" + b))
	return hex.EncodeToString(sum[:])
}

// StripBlankEdges removes whole blank lines from the beginning and end of a
// body while preserving indentation on the first and last content lines. This
// distinction is part of the content-hash contract: a body beginning with an
// indented code block must hash to the same value Crystal stored for it.
func StripBlankEdges(s string) string {
	lines := strings.Split(s, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// Slugify mirrors the Crystal implementation, including its slightly lossy
// punctuation behavior: non-word punctuation is removed rather than turned
// into separators (`Bevy/Rust` -> `bevyrust`), apostrophes vanish, Unicode
// letters and underscores survive, whitespace becomes hyphens, and an empty
// heading honestly produces an empty slug.
func Slugify(s string) string {
	s = strings.ToLower(s)
	var out strings.Builder
	out.Grow(len(s))
	lastHyphen := false
	for _, r := range s {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			out.WriteRune(r)
			lastHyphen = false
		case unicode.IsSpace(r) || r == '-':
			// Collapse whitespace/hyphen runs only when a hyphen has already
			// been introduced or there is prior content; leading hyphens are
			// trimmed by construction.
			if out.Len() > 0 && !lastHyphen {
				out.WriteByte('-')
				lastHyphen = true
			}
		default:
			// Removed, not hyphenated: this is what existing heading_slugs in
			// the database contain, even when a prettier slug would differ.
		}
	}
	return strings.TrimRight(out.String(), "-")
}

func WordCount(s string) int {
	return len(strings.Fields(s))
}
