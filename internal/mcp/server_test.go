package mcp

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/akshatsinha007/kubuto/internal/config"
)

// connect runs s over in-memory transports and returns an SDK client
// session, i.e. exactly what an MCP host would hold.
func connect(t *testing.T, s *Server) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverT, clientT := sdk.NewInMemoryTransports()
	ss, err := s.SDK().Connect(ctx, serverT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdk.NewClient(&sdk.Implementation{Name: "test-host", Version: "1.0"}, nil).Connect(ctx, clientT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *sdk.ClientSession, name string, args any) (*sdk.CallToolResult, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &sdk.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.NotEmpty(t, res.Content)
	return res, res.Content[0].(*sdk.TextContent).Text
}

func structured(t *testing.T, res *sdk.CallToolResult) map[string]any {
	t.Helper()
	data, err := json.Marshal(res.StructuredContent)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(data, &m))
	return m
}

// fakeEnv starts a fake Kubernetes API server (Helm release secrets) and
// chart repository, and returns a LoadConfig pointing at them.
func fakeEnv(t *testing.T, engineURL, apiKey string) func() (*config.Config, error) {
	t.Helper()
	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "apiVersion: v1\nentries:\n  cert-manager:\n  - {name: cert-manager, version: v1.16.2}\n  - {name: cert-manager, version: v1.17.0-rc.1}\n  - {name: cert-manager, version: v1.13.0}\n")
	}))
	t.Cleanup(repo.Close)

	rel, _ := json.Marshal(map[string]any{
		"name": "certs", "namespace": "cert-manager", "version": 1,
		"info":  map[string]any{"status": "deployed"},
		"chart": map[string]any{"metadata": map[string]any{"name": "cert-manager", "version": "v1.13.0", "sources": []string{repo.URL}}},
	})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(rel)
	_ = zw.Close()
	data := base64.StdEncoding.EncodeToString([]byte(base64.StdEncoding.EncodeToString(gz.Bytes())))

	kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			fmt.Fprint(w, `{"major":"1","minor":"33","gitVersion":"v1.33.1"}`)
		case "/api/v1/secrets":
			fmt.Fprintf(w, `{"kind":"SecretList","apiVersion":"v1","metadata":{},"items":[{"metadata":{"name":"sh.helm.release.v1.certs.v1","namespace":"cert-manager","labels":{"owner":"helm"}},"type":"helm.sh/release.v1","data":{"release":%q}}]}`, data)
		default: // ArgoCD / Flux CRDs not installed
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`)
		}
	}))
	t.Cleanup(kube.Close)

	kc := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(kc, []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: test-cluster, cluster: {server: %q}}]
contexts: [{name: c, context: {cluster: test-cluster, user: u}}]
current-context: c
users: [{name: u, user: {token: t}}]
`, kube.URL)), 0o600))

	return func() (*config.Config, error) {
		cfg := config.GetDefaultConfig()
		cfg.Cluster.Kubeconfig = kc
		cfg.Engine.URL = engineURL
		cfg.Engine.APIKey = apiKey
		cfg.Scanning.Timeout = 30 * time.Second
		return cfg, nil
	}
}

func TestMCP_InitializeAndListTools(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", ""), Version: "test"})
	require.NoError(t, err)
	cs := connect(t, s)

	init := cs.InitializeResult()
	t.Logf("negotiated protocol %s", init.ProtocolVersion)
	assert.Equal(t, sdk.SupportedProtocolVersions()[0], init.ProtocolVersion, "SDK client uses the newest revision")
	assert.Equal(t, "kubuto", init.ServerInfo.Name)
	assert.Equal(t, "test", init.ServerInfo.Version)
	assert.Contains(t, init.Instructions, "status_reason")
	require.NotNil(t, init.Capabilities.Tools)
	require.NotNil(t, init.Capabilities.Resources)

	list, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		require.NotNil(t, tool.Annotations, tool.Name)
		assert.True(t, tool.Annotations.ReadOnlyHint, tool.Name)
		assert.True(t, tool.Annotations.IdempotentHint, tool.Name)
		require.NotNil(t, tool.Annotations.DestructiveHint)
		assert.False(t, *tool.Annotations.DestructiveHint, tool.Name)
		assert.NotNil(t, tool.InputSchema, tool.Name)
		assert.NotNil(t, tool.OutputSchema, tool.Name)
	}
	// No engine configured → compat tools are not offered.
	assert.ElementsMatch(t, []string{"scan_cluster", "get_latest_chart_version"}, names)
}

// TestMCP_ProtocolVersionNegotiation speaks raw JSON-RPC over the stdio
// framing (one JSON object per line) like an older host would, sending
// the legacy initialize handshake for every revision the SDK supports
// plus an unknown one. The handshake is deprecated from 2026-07-28 on, so
// it answers at most 2025-11-25; newer clients negotiate per request
// (covered by the SDK-client tests above, which use the latest revision).
func TestMCP_ProtocolVersionNegotiation(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", "")})
	require.NoError(t, err)
	supported := sdk.SupportedProtocolVersions()
	require.NotEmpty(t, supported)

	for _, asked := range append(supported, "1999-01-01") {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { _ = s.Serve(ctx, inR, outW); _ = outW.Close(); close(done) }()

		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`+"\n", asked)
		_, err := inW.Write([]byte(req))
		require.NoError(t, err)
		sc := bufio.NewScanner(outR)
		require.True(t, sc.Scan(), asked)
		var resp struct {
			Result struct {
				ProtocolVersion string `json:"protocolVersion"`
			} `json:"result"`
			Error any `json:"error"`
		}
		require.NoError(t, json.Unmarshal(sc.Bytes(), &resp), sc.Text())
		require.Nil(t, resp.Error, asked)
		switch {
		case asked == "1999-01-01", asked >= "2026-07-28":
			assert.Equal(t, "2025-11-25", resp.Result.ProtocolVersion, "asked %s", asked)
		default:
			assert.Equal(t, asked, resp.Result.ProtocolVersion)
		}
		_ = inW.Close()
		cancel()
		<-done
	}
}

func TestMCP_CompatToolsOnlyWithEngineKey(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "http://127.0.0.1:1", "key")})
	require.NoError(t, err)
	assert.Equal(t, []string{"scan_cluster", "get_latest_chart_version", "check_compat", "compat_cluster"}, s.Tools())
}

func TestMCP_ScanCluster(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", ""), Version: "test"})
	require.NoError(t, err)
	cs := connect(t, s)

	res, text := callTool(t, cs, "scan_cluster", map[string]any{})
	require.False(t, res.IsError, text)
	assert.Contains(t, text, `cluster "test-cluster"`)
	assert.Contains(t, text, "1 has a newer version")
	// Second content block is the same result as JSON text.
	require.Len(t, res.Content, 2)
	assert.True(t, json.Valid([]byte(res.Content[1].(*sdk.TextContent).Text)))

	sc := structured(t, res)
	rows := sc["resources"].([]any)
	require.Len(t, rows, 1)
	row := rows[0].(map[string]any)
	assert.Equal(t, "cert-manager", row["chart"])
	assert.Equal(t, "certs", row["name"])
	assert.Equal(t, "v1.16.2", row["latest_version"], "exact published version")
	assert.Nil(t, sc["errors"], "missing ArgoCD/Flux CRDs are not errors")
	assert.Equal(t, []any{"helm", "argocd", "flux"}, sc["metadata"].(map[string]any)["scan_types"])
}

func TestMCP_ToolArgumentsCannotChangeCluster(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", "")})
	require.NoError(t, err)
	cs := connect(t, s)
	for _, args := range []map[string]any{
		{"kubeconfig": "/etc/kubernetes/admin.conf"},
		{"context": "prod"},
		{"gitops": "jenkins"},
		{"namespaces": "kube-system"},
	} {
		res, text := callTool(t, cs, "scan_cluster", args)
		assert.True(t, res.IsError, "args %v", args)
		assert.Contains(t, text, `"code":"INVALID_INPUT"`, "args %v", args)
	}
}

func TestMCP_ScanClusterUnreachableIsToolError(t *testing.T) {
	load := func() (*config.Config, error) {
		kc := filepath.Join(t.TempDir(), "kubeconfig")
		_ = os.WriteFile(kc, []byte("apiVersion: v1\nkind: Config\nclusters: [{name: x, cluster: {server: \"https://127.0.0.1:1\"}}]\ncontexts: [{name: x, context: {cluster: x, user: u}}]\ncurrent-context: x\nusers: [{name: u, user: {token: secret-value}}]\n"), 0o600)
		cfg := config.GetDefaultConfig()
		cfg.Cluster.Kubeconfig = kc
		cfg.Cluster.Timeout = 2 * time.Second
		return cfg, nil
	}
	s, err := NewServer(Options{LoadConfig: load})
	require.NoError(t, err)
	cs := connect(t, s)
	res, text := callTool(t, cs, "scan_cluster", map[string]any{"gitops": "none"})
	assert.True(t, res.IsError)
	var body struct {
		Error struct {
			Code      string `json:"code"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &body))
	assert.Equal(t, "CLUSTER_UNREACHABLE", body.Error.Code)
	assert.True(t, body.Error.Retryable)
	assert.NotContains(t, text, "secret-value")
}

func TestMCP_GetLatestChartVersion(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", ""), AllowLocalRepoURLs: true})
	require.NoError(t, err)
	cs := connect(t, s)

	repo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/public/index.yaml":
			fmt.Fprint(w, "apiVersion: v1\nentries:\n  app:\n  - {name: app, version: v2.0.0-beta.1}\n  - {name: app, version: v1.4.0}\n")
		case "/private/index.yaml":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer repo.Close()

	res, text := callTool(t, cs, "get_latest_chart_version", map[string]any{"repo_url": repo.URL + "/public", "chart": "app"})
	require.False(t, res.IsError, text)
	sc := structured(t, res)
	assert.Equal(t, "v1.4.0", sc["latest_version"])
	assert.Equal(t, "v2.0.0-beta.1", sc["latest_prerelease"])

	for args, code := range map[string]string{
		`{"repo_url":"` + repo.URL + `/private","chart":"app"}`: "AUTH_REQUIRED",
		`{"repo_url":"` + repo.URL + `/public","chart":"nope"}`: "INVALID_INPUT",
		`{"repo_url":"oci://ghcr.io/x","chart":"app"}`:          "INVALID_INPUT",
		`{"repo_url":"file:///etc/passwd","chart":"app"}`:       "INVALID_INPUT",
		`{"repo_url":"http://127.0.0.1:1","chart":"app"}`:       "REPO_UNREACHABLE",
		`{"chart":"app"}`: "INVALID_INPUT",
	} {
		var a map[string]any
		require.NoError(t, json.Unmarshal([]byte(args), &a))
		res, text := callTool(t, cs, "get_latest_chart_version", a)
		assert.True(t, res.IsError, args)
		assert.True(t, strings.Contains(text, `"code":"`+code+`"`), "%s → %s", args, text)
	}
}

func TestMCP_GetLatestChartVersionBlocksLocalAddresses(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", "")})
	require.NoError(t, err)
	cs := connect(t, s)

	for _, repoURL := range []string{
		"http://127.0.0.1:9/charts",
		"http://localhost:9/charts",
		"http://[::1]:9/charts",
		"http://10.0.0.1/charts",
		"http://169.254.169.254/latest/meta-data",
		"http://192.168.1.10/charts",
	} {
		res, text := callTool(t, cs, "get_latest_chart_version", map[string]any{"repo_url": repoURL, "chart": "app"})
		assert.True(t, res.IsError, repoURL)
		assert.Contains(t, text, `"code":"INVALID_INPUT"`, repoURL)
		assert.Contains(t, text, "non-public address", repoURL)
	}
}

func TestSafeHTTPClientBlocksLocalDial(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "apiVersion: v1\nentries:\n  app:\n  - version: 1.0.0\n")
	}))
	defer local.Close()
	// The dial-time guard also covers redirects and DNS rebinding, which
	// validateRepoURL's preflight check alone cannot stop.
	c := safeHTTPClient(nil)
	req, err := http.NewRequest(http.MethodGet, local.URL+"/index.yaml", nil)
	require.NoError(t, err)
	_, err = c.Do(req)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-public address")
}

func TestMCP_SchemaResource(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", "")})
	require.NoError(t, err)
	cs := connect(t, s)

	list, err := cs.ListResources(context.Background(), nil)
	require.NoError(t, err)
	require.Len(t, list.Resources, 1)
	read, err := cs.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: "kubuto://schema/scan-result"})
	require.NoError(t, err)
	assert.Equal(t, "application/schema+json", read.Contents[0].MIMEType)
	assert.Contains(t, read.Contents[0].Text, `"status_reason"`)

	_, err = cs.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: "kubuto://nope"})
	assert.Error(t, err)
}

// TestMCP_ResultsMatchOutputSchema guards the server-side output check:
// a result that doesn't match the declared schema is reported as an
// INTERNAL error instead of being sent.
func TestMCP_ResultsMatchOutputSchema(t *testing.T) {
	s, err := NewServer(Options{LoadConfig: fakeEnv(t, "", "")})
	require.NoError(t, err)
	require.NoError(t, s.addTool(Tool{
		Name:         "bad",
		InputSchema:  json.RawMessage(`{"type":"object"}`),
		OutputSchema: json.RawMessage(`{"type":"object","required":["x"],"properties":{"x":{"type":"string"}}}`),
		Handler: func(context.Context, json.RawMessage) ToolResult {
			return ToolResult{Text: "ok", Structured: map[string]any{"x": 1}}
		},
	}))
	cs := connect(t, s)
	res, text := callTool(t, cs, "bad", map[string]any{})
	assert.True(t, res.IsError)
	assert.Contains(t, text, `"code":"INTERNAL"`)
}
