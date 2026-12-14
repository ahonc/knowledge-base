package mcpserver

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func listToolNames(t *testing.T, personalExtensions bool) map[string]bool {
	t.Helper()
	ctx := context.Background()
	server := New(nil, nil, "", personalExtensions)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()

	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer serverSession.Close()
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer clientSession.Close()

	result, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	names := make(map[string]bool, len(result.Tools))
	for _, tool := range result.Tools {
		names[tool.Name] = true
	}
	return names
}

func TestDecodeCrystalInputScalarCoercion(t *testing.T) {
	type input struct {
		Text    string   `json:"text"`
		Number  int64    `json:"number"`
		Maybe   *int     `json:"maybe"`
		Enabled *bool    `json:"enabled"`
		Items   []string `json:"items"`
	}
	var in input
	err := decodeCrystalInput([]byte(`{"text":4,"number":" 123 ","maybe":7,"enabled":"false","items":[]}`), &in)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if in.Text != "" {
		t.Errorf("number must not coerce to string, got %q", in.Text)
	}
	if in.Number != 123 {
		t.Errorf("integer string must coerce like Crystal, got %d", in.Number)
	}
	if in.Maybe == nil || *in.Maybe != 7 {
		t.Errorf("integer pointer not decoded: %v", in.Maybe)
	}
	if in.Enabled != nil {
		t.Errorf("string must not coerce to bool, got %v", *in.Enabled)
	}
	if in.Items == nil || len(in.Items) != 0 {
		t.Errorf("explicit empty array must stay present and empty: %#v", in.Items)
	}

	in = input{}
	err = decodeCrystalInput([]byte(`{"number":1.0,"maybe":"1.0","items":["ok",4]}`), &in)
	if err != nil {
		t.Fatalf("decode edge: %v", err)
	}
	if in.Number != 0 || in.Maybe != nil {
		t.Errorf("floats must not coerce to integers: number=%d maybe=%v", in.Number, in.Maybe)
	}
	if in.Items != nil {
		t.Errorf("mixed array must be treated as absent: %#v", in.Items)
	}
}

func TestPersonalExtensionsCanBeDisabled(t *testing.T) {
	all := listToolNames(t, true)
	core := listToolNames(t, false)

	if len(all) != 42 {
		t.Fatalf("full tool count = %d, want 42", len(all))
	}
	if len(core) != 30 {
		t.Fatalf("core tool count = %d, want 30", len(core))
	}
	for _, name := range []string{
		"kb_keywords", "kb_assets", "kb_asset", "kb_project_merge",
		"kb_cv", "kb_timelog", "kb_timelog_report",
		"kb_changelog", "kb_changelog_scan",
		"kb_usage", "kb_weekly", "kb_triage",
	} {
		if !all[name] {
			t.Errorf("%s missing from full surface", name)
		}
		if core[name] {
			t.Errorf("%s present after disabling personal extensions", name)
		}
	}
	for _, name := range []string{"kb_search", "kb_read", "kb_finding", "kb_ticket_create", "kb_context"} {
		if !core[name] {
			t.Errorf("core tool %s missing after disabling personal extensions", name)
		}
	}
}
