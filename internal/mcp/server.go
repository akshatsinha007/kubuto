// Package mcp is a small Model Context Protocol server over stdio
// (newline-delimited JSON-RPC 2.0), enough for kubuto's read-only tools
// and resources: initialize, ping, tools/list, tools/call,
// resources/list, resources/read and request cancellation.
//
// It is hand-written rather than built on the official Go SDK because the
// SDK pulls newer golang.org/x modules and Go toolchain requirements into
// a project that pins Go 1.24; the protocol surface used here is small
// and covered by tests. Swapping to the SDK later only touches this
// package.
//
// Stdout carries the protocol. Nothing else may write to it while the
// server runs; logs go to stderr.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// SupportedProtocolVersions are the MCP revisions this server speaks,
// newest first. A client asking for another revision gets the newest.
var SupportedProtocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// JSON-RPC error codes.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
)

// ToolAnnotations are hints clients use to decide how much to trust a
// tool call (e.g. whether to ask the user first).
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

// ToolResult is what a tool handler returns. Text is shown to the model;
// Structured (if set) must match the tool's OutputSchema unless IsError.
type ToolResult struct {
	Text       string
	Structured any
	IsError    bool
}

// Tool is one callable tool.
type Tool struct {
	Name         string
	Title        string
	Description  string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Annotations  *ToolAnnotations
	Handler      func(ctx context.Context, args json.RawMessage) ToolResult
}

// Resource is one readable resource.
type Resource struct {
	URI         string
	Name        string
	Description string
	MimeType    string
	Content     []byte
}

// Server holds the registered tools and resources.
type Server struct {
	Name         string
	Version      string
	Instructions string

	tools     []Tool
	resources []Resource

	writeMu  sync.Mutex
	out      io.Writer
	cancelMu sync.Mutex
	inflight map[string]context.CancelFunc
	wg       sync.WaitGroup
}

// AddTool registers a tool.
func (s *Server) AddTool(t Tool) { s.tools = append(s.tools, t) }

// AddResource registers a resource.
func (s *Server) AddResource(r Resource) { s.resources = append(s.resources, r) }

// Tools returns the registered tool names, in order.
func (s *Server) Tools() []string {
	names := make([]string, 0, len(s.tools))
	for _, t := range s.tools {
		names = append(names, t.Name)
	}
	return names
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve reads requests from in and writes responses to out until in is
// closed or ctx is cancelled. Requests are handled concurrently so a long
// tool call doesn't block pings or cancellations.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.out = out
	s.inflight = map[string]context.CancelFunc{}

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(trimSpace(line)) == 0 {
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			s.write(response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{codeParseError, "parse error: " + err.Error()}})
			continue
		}
		if req.Method == "" {
			if len(req.ID) > 0 {
				s.write(response{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{codeInvalidRequest, "missing method"}})
			}
			continue // a response from the client; we never send requests
		}
		if len(req.ID) == 0 {
			s.handleNotification(req)
			continue
		}

		reqCtx, cancel := context.WithCancel(ctx)
		key := string(req.ID)
		s.cancelMu.Lock()
		s.inflight[key] = cancel
		s.cancelMu.Unlock()

		s.wg.Add(1)
		go func(req request) {
			defer s.wg.Done()
			defer func() {
				s.cancelMu.Lock()
				delete(s.inflight, key)
				s.cancelMu.Unlock()
				cancel()
			}()
			result, rerr := s.dispatch(reqCtx, req)
			if reqCtx.Err() != nil && ctx.Err() == nil && rerr == nil && result == nil {
				return // cancelled by the client: no response expected
			}
			s.write(response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rerr})
		}(req)
	}
	s.wg.Wait()
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading MCP input: %w", err)
	}
	return nil
}

func (s *Server) handleNotification(req request) {
	if req.Method != "notifications/cancelled" {
		return // notifications/initialized and others need no action
	}
	var p struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(req.Params, &p) != nil {
		return
	}
	s.cancelMu.Lock()
	cancel := s.inflight[string(p.RequestID)]
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Server) write(r response) {
	if r.Result == nil && r.Error == nil {
		r.Result = struct{}{}
	}
	data, err := json.Marshal(r)
	if err != nil {
		data, _ = json.Marshal(response{JSONRPC: "2.0", ID: r.ID, Error: &rpcError{codeInternalError, "cannot encode response: " + err.Error()}})
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, _ = s.out.Write(append(data, '\n'))
}

func (s *Server) dispatch(ctx context.Context, req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return s.initialize(req.Params)
	case "ping":
		return struct{}{}, nil
	case "tools/list":
		return s.listTools(), nil
	case "tools/call":
		return s.callTool(ctx, req.Params)
	case "resources/list":
		return s.listResources(), nil
	case "resources/templates/list":
		return map[string]any{"resourceTemplates": []any{}}, nil
	case "resources/read":
		return s.readResource(req.Params)
	case "prompts/list":
		return map[string]any{"prompts": []any{}}, nil
	}
	return nil, &rpcError{codeMethodNotFound, "method not found: " + req.Method}
}

func (s *Server) initialize(params json.RawMessage) (any, *rpcError) {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	version := SupportedProtocolVersions[0]
	for _, v := range SupportedProtocolVersions {
		if v == p.ProtocolVersion {
			version = v
		}
	}
	result := map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools":     map[string]any{"listChanged": false},
			"resources": map[string]any{"listChanged": false, "subscribe": false},
		},
		"serverInfo": map[string]any{"name": s.Name, "title": "Kubuto", "version": s.Version},
	}
	if s.Instructions != "" {
		result["instructions"] = s.Instructions
	}
	return result, nil
}

func (s *Server) listTools() any {
	list := make([]map[string]any, 0, len(s.tools))
	for _, t := range s.tools {
		m := map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
		}
		if t.Title != "" {
			m["title"] = t.Title
		}
		if len(t.OutputSchema) > 0 {
			m["outputSchema"] = t.OutputSchema
		}
		if t.Annotations != nil {
			m["annotations"] = t.Annotations
		}
		list = append(list, m)
	}
	return map[string]any{"tools": list}
}

func (s *Server) callTool(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{codeInvalidParams, "invalid tools/call params: " + err.Error()}
	}
	for _, t := range s.tools {
		if t.Name != p.Name {
			continue
		}
		args := p.Arguments
		if len(args) == 0 || string(args) == "null" {
			args = json.RawMessage("{}")
		}
		res := t.Handler(ctx, args)
		if ctx.Err() == context.Canceled {
			return nil, nil
		}
		out := map[string]any{
			"content": []map[string]any{{"type": "text", "text": res.Text}},
			"isError": res.IsError,
		}
		if res.Structured != nil {
			out["structuredContent"] = res.Structured
		}
		return out, nil
	}
	return nil, &rpcError{codeInvalidParams, "unknown tool: " + p.Name}
}

func (s *Server) listResources() any {
	list := make([]map[string]any, 0, len(s.resources))
	for _, r := range s.resources {
		list = append(list, map[string]any{
			"uri": r.URI, "name": r.Name, "description": r.Description, "mimeType": r.MimeType,
		})
	}
	return map[string]any{"resources": list}
}

func (s *Server) readResource(params json.RawMessage) (any, *rpcError) {
	var p struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, &rpcError{codeInvalidParams, "invalid resources/read params: " + err.Error()}
	}
	for _, r := range s.resources {
		if r.URI == p.URI {
			return map[string]any{"contents": []map[string]any{{
				"uri": r.URI, "mimeType": r.MimeType, "text": string(r.Content),
			}}}, nil
		}
	}
	// -32002 is MCP's "resource not found".
	return nil, &rpcError{-32002, "resource not found: " + p.URI}
}

func trimSpace(b []byte) []byte {
	i, j := 0, len(b)
	for i < j && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	for j > i && (b[j-1] == ' ' || b[j-1] == '\t' || b[j-1] == '\r' || b[j-1] == '\n') {
		j--
	}
	return b[i:j]
}
