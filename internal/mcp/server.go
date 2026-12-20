// Package mcp is kubuto's Model Context Protocol server, built on the
// official Go SDK (github.com/modelcontextprotocol/go-sdk), which handles
// the protocol itself: version negotiation, initialize/capabilities,
// list/call/read, cancellation and stdio framing.
//
// This package adds kubuto's tools and resources on top. Tool arguments
// and results are validated against the published JSON Schemas here, so
// errors carry kubuto's error codes (see internal/errs) in the same
// {"error": {...}} shape the CLI prints with -o json.
//
// Stdout carries the protocol. Nothing else may write to it while the
// server runs; logs go to stderr.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/akshatsinha007/kubuto/internal/errs"
)

// ToolResult is what a kubuto tool handler returns. Text is a short
// human/model-readable summary; Structured (if set) must match the tool's
// output schema unless IsError.
type ToolResult struct {
	Text       string
	Structured any
	IsError    bool
}

// Tool is one kubuto tool before it is registered with the SDK.
type Tool struct {
	Name         string
	Title        string
	Description  string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Handler      func(ctx context.Context, args json.RawMessage) ToolResult
}

// Resource is one static, readable resource.
type Resource struct {
	URI         string
	Name        string
	Description string
	MIMEType    string
	Content     []byte
}

// Server is the kubuto MCP server.
type Server struct {
	sdk   *sdk.Server
	tools []string
}

// Tools returns the registered tool names, in order.
func (s *Server) Tools() []string { return append([]string(nil), s.tools...) }

// SDK returns the underlying SDK server (for in-memory tests).
func (s *Server) SDK() *sdk.Server { return s.sdk }

// Serve runs the server on the given streams (stdin/stdout in `kubuto
// mcp`) until the client disconnects or ctx is cancelled.
func (s *Server) Serve(ctx context.Context, in io.ReadCloser, out io.Writer) error {
	return s.sdk.Run(ctx, &sdk.IOTransport{Reader: in, Writer: nopCloser{out}})
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// readOnly marks every kubuto tool: it reads the cluster and chart repos
// and changes nothing, so repeating a call is safe. Open world because
// results depend on external systems (cluster, repositories, engine).
func readOnlyAnnotations(title string) *sdk.ToolAnnotations {
	f, t := false, true
	return &sdk.ToolAnnotations{Title: title, ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: &f, OpenWorldHint: &t}
}

func (s *Server) addTool(t Tool) error {
	in, err := resolveSchema(t.InputSchema)
	if err != nil {
		return fmt.Errorf("tool %s input schema: %w", t.Name, err)
	}
	var out *jsonschema.Resolved
	if len(t.OutputSchema) > 0 {
		if out, err = resolveSchema(t.OutputSchema); err != nil {
			return fmt.Errorf("tool %s output schema: %w", t.Name, err)
		}
	}
	tool := &sdk.Tool{
		Name:        t.Name,
		Title:       t.Title,
		Description: t.Description,
		InputSchema: t.InputSchema,
		Annotations: readOnlyAnnotations(t.Title),
	}
	if len(t.OutputSchema) > 0 {
		tool.OutputSchema = t.OutputSchema
	}
	handler := t.Handler
	s.sdk.AddTool(tool, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		raw := req.Params.Arguments
		if len(raw) == 0 || string(raw) == "null" {
			raw = json.RawMessage("{}")
		}
		var args any
		if err := json.Unmarshal(raw, &args); err != nil {
			return toCallResult(errorResult(errs.InvalidInput("arguments are not valid JSON: %v", err))), nil
		}
		if err := in.Validate(args); err != nil {
			return toCallResult(errorResult(errs.InvalidInput("invalid arguments: %v", err))), nil
		}
		res := handler(ctx, raw)
		if res.IsError || res.Structured == nil || out == nil {
			return toCallResult(res), nil
		}
		// Results must match the published output schema; a mismatch is
		// a kubuto bug, reported as such rather than sent on.
		data, err := json.Marshal(res.Structured)
		if err != nil {
			return toCallResult(errorResult(errs.New(errs.CodeInternal, "cannot encode result: "+err.Error(), err))), nil
		}
		var generic any
		_ = json.Unmarshal(data, &generic)
		if err := out.Validate(generic); err != nil {
			return toCallResult(errorResult(errs.New(errs.CodeInternal, "result does not match the output schema: "+err.Error(), err))), nil
		}
		return &sdk.CallToolResult{
			// The summary first, then the same structured result as JSON
			// text, as the spec recommends for clients that don't read
			// structuredContent.
			Content: []sdk.Content{
				&sdk.TextContent{Text: res.Text},
				&sdk.TextContent{Text: string(data)},
			},
			StructuredContent: json.RawMessage(data),
		}, nil
	})
	s.tools = append(s.tools, t.Name)
	return nil
}

func toCallResult(r ToolResult) *sdk.CallToolResult {
	res := &sdk.CallToolResult{IsError: r.IsError, Content: []sdk.Content{&sdk.TextContent{Text: r.Text}}}
	if !r.IsError && r.Structured != nil {
		res.StructuredContent = r.Structured
	}
	return res
}

func (s *Server) addResource(r Resource) {
	content := r.Content
	s.sdk.AddResource(&sdk.Resource{URI: r.URI, Name: r.Name, Description: r.Description, MIMEType: r.MIMEType},
		func(_ context.Context, req *sdk.ReadResourceRequest) (*sdk.ReadResourceResult, error) {
			return &sdk.ReadResourceResult{Contents: []*sdk.ResourceContents{{URI: r.URI, MIMEType: r.MIMEType, Text: string(content)}}}, nil
		})
}

func resolveSchema(raw json.RawMessage) (*jsonschema.Resolved, error) {
	var sch jsonschema.Schema
	if err := json.Unmarshal(raw, &sch); err != nil {
		return nil, err
	}
	return sch.Resolve(nil)
}
