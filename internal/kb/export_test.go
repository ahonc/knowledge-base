package kb

import (
	"strings"
	"testing"
	"time"
)

func TestRenderExportChunksCanonicalLayout(t *testing.T) {
	chunks := []exportChunk{
		{Heading: "Title", HeadingLevel: 1, Tags: []string{"go", "testing"}, Body: "Intro paragraph."},
		{Heading: "Section", HeadingLevel: 2, Body: "Body here."},
	}
	got := renderExportChunks(chunks, nil)
	want := "# Title\ntags: #go #testing\n\nIntro paragraph.\n\n## Section\n\nBody here.\n"
	if got != want {
		t.Fatalf("renderExportChunks() = %q, want %q", got, want)
	}
}

func TestRenderExportChunksPreambleAndIndentedBody(t *testing.T) {
	preamble := "  <!-- generated -->  "
	chunks := []exportChunk{{Heading: "H", HeadingLevel: 1, Body: "\n    indented code\n\n"}}
	got := renderExportChunks(chunks, &preamble)
	want := "<!-- generated -->\n\n# H\n\n    indented code\n"
	if got != want {
		t.Fatalf("renderExportChunks() = %q, want %q", got, want)
	}
}

func TestRenderChangelogCrystalLayout(t *testing.T) {
	scope := "search"
	entries := []ChangelogEntry{
		{CommitHash: "abcdef123456", CommittedAt: time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC), Kind: "feat", Scope: &scope, Subject: "rank aliases"},
		{CommitHash: "1234567aaaa", CommittedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Kind: "fix", Breaking: true, Subject: "keep chunks"},
	}
	got := renderChangelog("kb-mcp", entries)
	for _, fragment := range []string{
		"# kb-mcp — changelog\n",
		"2 change(s): 1 feat, 1 fix, 0 perf.\n",
		"\n## 2026-02\n\n- **feat(search)** 2026-02-03 `abcdef1` — rank aliases\n",
		"\n## 2026-01\n\n- **fix!** 2026-01-02 `1234567` — keep chunks\n",
	} {
		if !strings.Contains(got, fragment) {
			t.Errorf("changelog render missing %q in:\n%s", fragment, got)
		}
	}
}

func TestExportDestinationRejectsTraversal(t *testing.T) {
	for _, path := range []string{"../outside.md", "findings/../../outside.md", "/tmp/outside.md"} {
		if _, err := exportDestination("/kb", path); err == nil {
			t.Errorf("exportDestination accepted traversal %q", path)
		}
	}
	got, err := exportDestination("/kb", "findings/postgres.md")
	if err != nil || got != "/kb/findings/postgres.md" {
		t.Errorf("ordinary path rejected: %q, %v", got, err)
	}
}

func TestValidatePathSegmentRejectsTraversal(t *testing.T) {
	for _, value := range []string{"..", ".", "../x", "x/y", `x\y`} {
		if err := validatePathSegment("topic", value); err == nil {
			t.Errorf("validatePathSegment accepted %q", value)
		}
	}
	for _, value := range []string{"postgres", "multiword topic", "..x"} {
		if err := validatePathSegment("topic", value); err != nil {
			t.Errorf("validatePathSegment rejected ordinary segment %q: %v", value, err)
		}
	}
}

func TestExportReadOnlyMemoryDirectory(t *testing.T) {
	if !exportReadOnly("memory/project.md") {
		t.Fatal("memory directory must be read-only")
	}
	if exportReadOnly("lessons/memory.md") {
		t.Fatal("a memory filename outside memory/ must remain writable")
	}
}
