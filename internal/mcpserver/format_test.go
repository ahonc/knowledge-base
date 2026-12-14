package mcpserver

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/bobikx/kb-mcp-go/internal/kb"
)

func TestFormatSearchHitsPagingAndText(t *testing.T) {
	hits := make([]kb.Hit, kb.SearchPageSize)
	for i := range hits {
		hits[i] = kb.Hit{ID: int64(i + 1), Heading: "heading", Kind: "finding", FilePath: "findings/go.md", Preview: "preview\nline"}
	}
	text := formatSearchHits(hits, 25)
	if !strings.Contains(text, "Results 26–50:") {
		t.Fatalf("missing result window: %q", text)
	}
	if !strings.Contains(text, "preview line") {
		t.Fatalf("preview newlines must flatten: %q", text)
	}
	if !strings.Contains(text, "offset 50") {
		t.Fatalf("full page must explain pagination: %q", text)
	}
}

func TestFilterTagNamesSubstringPrefixAndHash(t *testing.T) {
	names := []string{"search-ranking", "atomic-writes", "ranking"}
	got := filterTagNames(names, "#rank", "")
	if strings.Join(got, ",") != "ranking,search-ranking" {
		t.Fatalf("substring filter mismatch: %v", got)
	}
	got = filterTagNames(names, "", "atomic")
	if strings.Join(got, ",") != "atomic-writes" {
		t.Fatalf("prefix filter mismatch: %v", got)
	}
}

func TestMissingStringsCrystalWording(t *testing.T) {
	if got := missingStrings("project", " ", "title", "x"); got != "Error: missing required argument: project." {
		t.Fatalf("singular missing error = %q", got)
	}
	if got := missingStrings("project", "", "title", " \t "); got != "Error: missing required arguments: project, title." {
		t.Fatalf("plural missing error = %q", got)
	}
	if got := missingStrings("project", "x"); got != "" {
		t.Fatalf("present argument reported missing: %q", got)
	}
}

func TestPostgresErrorTextMatchesCrystalShape(t *testing.T) {
	err := &pgconn.PgError{Message: "LIMIT must not be negative"}
	if got := errorText(err); got != "Error (PQ::PQError): LIMIT must not be negative" {
		t.Fatalf("postgres error text = %q", got)
	}
	result, _, _ := textResult(errorText(err))
	if result.IsError {
		t.Fatal("Crystal rescue-all Postgres errors must stay ordinary content")
	}
}

func TestParseKeywordListPreservesMultiWordAliases(t *testing.T) {
	got := parseKeywordList(" no warming since 1998, zabiorą nam samochody ,,hiatus ")
	want := []string{"no warming since 1998", "zabiorą nam samochody", "hiatus"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("parseKeywordList() = %v, want %v", got, want)
	}
}

func TestValidHHMM(t *testing.T) {
	for _, valid := range []string{"00:00", "09:30", "23:59"} {
		if !validHHMM(valid) {
			t.Fatalf("%s should be valid", valid)
		}
	}
	for _, invalid := range []string{"", "9:30", "aa:bb", "24x00", "24:00", "23:60"} {
		if validHHMM(invalid) {
			t.Fatalf("%s should be invalid", invalid)
		}
	}
}
