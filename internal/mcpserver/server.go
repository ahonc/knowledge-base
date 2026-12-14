package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bobikx/kb-mcp-go/internal/kb"
)

const Version = "0.1.0"

// New builds the MCP server. The implementation deliberately returns text
// content rather than structured output: the Crystal kb-mcp contract is plain
// markdown-ish text, and several LLM workflows pattern-match it.
func New(repo *kb.Repo, service *kb.Service, kbRoot string, personalExtensions bool) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "kb-mcp", Version: Version}, nil)
	registerReadTools(server, repo)
	registerWriteTools(server, repo, service, personalExtensions)
	registerTaskTools(server, repo, service, personalExtensions)
	registerPersonalTools(server, repo, kbRoot, personalExtensions)
	registerExtensionTools(server, repo, kbRoot, personalExtensions)
	return server
}

// addOptionalTool registers a tool only when its optional compatibility
// surface is enabled. Registration-time filtering keeps disabled tools out of
// tools/list instead of exposing them and failing at call time.
func addOptionalTool[In, Out any](enabled bool, server *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) {
	if enabled {
		addTool(server, tool, handler)
	}
}

// addTool registers a typed tool with the same schema shape Crystal published.
// The inference library otherwise advertises every optional Go pointer/slice
// as type ["null", …]; null was never part of the kb-mcp input contract, only
// omission was. Stripping it keeps strict clients and validators honest while
// the handlers still treat a zero/nil value as an omitted optional argument.
func addTool[In, Out any](server *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) {
	if tool.InputSchema == nil {
		schema, err := jsonschema.For[In](nil)
		if err != nil {
			panic(err)
		}
		stripNullTypes(schema)
		tool.InputSchema = schema
	}
	// Crystal's schemas allowed undeclared keys at the JSON-schema layer and
	// then rejected them inside the tool wrapper with a message naming every
	// accepted argument. The Go SDK otherwise answers first with a generic
	// validation error, so keep the schema open and reproduce the domain error.
	inputSchema, ok := tool.InputSchema.(*jsonschema.Schema)
	if !ok {
		panic("kb-mcp tool schema must be inferred jsonschema")
	}
	inputSchema.AdditionalProperties = nil
	accepted := make([]string, 0, len(inputSchema.Properties))
	for name := range inputSchema.Properties {
		accepted = append(accepted, name)
	}
	sort.Strings(accepted)
	wrapped := func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		if message := unknownArgumentError(tool.Name, accepted, req.Params.Arguments); message != "" {
			result, _, _ := textResult(message)
			var zero Out
			return result, zero, nil
		}
		return handler(ctx, req, in)
	}
	// Use the raw registration API. mcp.AddTool would validate the published
	// schema before the handler and answer with generic JSON-schema errors;
	// Crystal instead coerces integer strings, treats other wrong types as
	// absent, and lets each tool emit its domain error. Lenient decoding below
	// is therefore part of the wire contract, not convenience.
	server.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if message := unknownArgumentError(tool.Name, accepted, req.Params.Arguments); message != "" {
			result, _, _ := textResult(message)
			return result, nil
		}
		var in In
		if err := decodeCrystalInput(req.Params.Arguments, &in); err != nil {
			var errRes mcp.CallToolResult
			errRes.SetError(err)
			return &errRes, nil
		}
		res, _, err := wrapped(ctx, req, in)
		if err != nil {
			var errRes mcp.CallToolResult
			errRes.SetError(err)
			return &errRes, nil
		}
		return res, nil
	})
}

// decodeCrystalInput decodes tool arguments with Crystal JSON::Any semantics:
// strings are never coerced from numbers, booleans are never coerced at all,
// integer fields accept JSON integers or integer-looking strings, and a wrong
// type is the same as omitting that field. The last rule is essential because
// kb-mcp's handlers distinguish absent optional values from present empty
// values themselves.
func decodeCrystalInput[In any](raw json.RawMessage, target *In) error {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var arguments map[string]json.RawMessage
	if err := json.Unmarshal(raw, &arguments); err != nil {
		return err
	}
	if arguments == nil {
		return nil
	}

	value := reflect.ValueOf(target).Elem()
	typ := value.Type()
	if typ.Kind() != reflect.Struct {
		return json.Unmarshal(raw, target)
	}
	for i := 0; i < typ.NumField(); i++ {
		fieldType := typ.Field(i)
		if fieldType.PkgPath != "" {
			continue
		}
		name := strings.Split(fieldType.Tag.Get("json"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		rawValue, ok := arguments[name]
		if !ok {
			continue
		}
		assignCrystalValue(value.Field(i), rawValue)
	}
	return nil
}

func assignCrystalValue(dst reflect.Value, raw json.RawMessage) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return
	}
	typ := dst.Type()
	pointer := typ.Kind() == reflect.Pointer
	if pointer {
		typ = typ.Elem()
	}
	decoded, ok := crystalValue(raw, typ)
	if !ok {
		return
	}
	if pointer {
		ptr := reflect.New(typ)
		ptr.Elem().Set(decoded)
		dst.Set(ptr)
		return
	}
	dst.Set(decoded)
}

func crystalValue(raw json.RawMessage, typ reflect.Type) (reflect.Value, bool) {
	zero := reflect.Zero(typ)
	switch typ.Kind() {
	case reflect.String:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return zero, false
		}
		return reflect.ValueOf(value).Convert(typ), true
	case reflect.Bool:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return zero, false
		}
		return reflect.ValueOf(value).Convert(typ), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		value, ok := crystalInt(raw, typ.Bits())
		if !ok {
			return zero, false
		}
		out := reflect.New(typ).Elem()
		out.SetInt(value)
		return out, true
	case reflect.Slice:
		if typ.Elem().Kind() != reflect.String {
			return zero, false
		}
		var rawItems []json.RawMessage
		if err := json.Unmarshal(raw, &rawItems); err != nil {
			return zero, false
		}
		out := reflect.MakeSlice(typ, 0, len(rawItems))
		for _, rawItem := range rawItems {
			var item string
			if err := json.Unmarshal(rawItem, &item); err != nil {
				return zero, false
			}
			out = reflect.Append(out, reflect.ValueOf(item).Convert(typ.Elem()))
		}
		return out, true
	}
	return zero, false
}

func crystalInt(raw json.RawMessage, bits int) (int64, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return 0, false
	}
	var text string
	switch typed := value.(type) {
	case json.Number:
		text = typed.String()
		if strings.ContainsAny(text, ".eE") {
			return 0, false
		}
	case string:
		// Crystal String#to_i64? accepts surrounding whitespace and a sign,
		// but rejects decimal notation. TrimSpace reproduces the useful part.
		text = strings.TrimSpace(typed)
	default:
		return 0, false
	}
	parsed, err := strconv.ParseInt(text, 10, bits)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

func unknownArgumentError(name string, accepted []string, raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var arguments map[string]json.RawMessage
	if err := json.Unmarshal(raw, &arguments); err != nil || arguments == nil {
		return ""
	}
	unknown := make([]string, 0)
	for key := range arguments {
		if !slices.Contains(accepted, key) {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) == 0 {
		return ""
	}
	sort.Strings(unknown)
	if len(accepted) == 0 {
		return fmt.Sprintf("Error: %s does not take %s. It takes no parameters.", name, strings.Join(unknown, ", "))
	}
	return fmt.Sprintf("Error: %s does not take %s. It takes: %s.", name, strings.Join(unknown, ", "), strings.Join(accepted, ", "))
}

func stripNullTypes(schema *jsonschema.Schema) {
	if schema == nil {
		return
	}
	if len(schema.Types) != 0 {
		kept := make([]string, 0, len(schema.Types))
		for _, typ := range schema.Types {
			if typ != "null" {
				kept = append(kept, typ)
			}
		}
		if len(kept) == 1 {
			schema.Type = kept[0]
			schema.Types = nil
		} else {
			schema.Types = kept
		}
	}
	for _, property := range schema.Properties {
		stripNullTypes(property)
	}
	stripNullTypes(schema.Items)
	stripNullTypes(schema.AdditionalProperties)
}

func textResult(text string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		// Crystal compatibility quirk: only "Error:" sets isError. Validation
		// failures are deliberately ordinary content because tool_result's
		// case-sensitive prefix check never matched "Validation error:".
		IsError: strings.HasPrefix(text, "Error:"),
	}, nil, nil
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	// Crystal's rescue-all renders PostgreSQL failures as ordinary content in
	// the shape `Error (PQ::PQError): message` — notably not `Error:`, so the
	// result is not marked isError. pgx's Error() adds severity and SQLSTATE,
	// which were never part of the Crystal contract.
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return "Error (PQ::PQError): " + pgErr.Message
	}
	return "Error: " + err.Error()
}
