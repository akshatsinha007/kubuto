package scanner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

func TestHelmRepoAuth(t *testing.T) {
	repo := repoSecret{Name: "repo", URL: "https://charts.example.com/private", Type: "helm", Username: "repo", Password: "p1"}
	creds := repoSecret{Name: "creds", URL: "https://charts.example.com", Type: "helm", IsCreds: true, Username: "creds", Password: "p2"}
	deeper := repoSecret{Name: "deeper", URL: "https://charts.example.com/team", Type: "helm", IsCreds: true, Username: "deeper", Password: "p3"}
	git := repoSecret{Name: "git", URL: "https://charts.example.com/private", Type: "git", Username: "git", Password: "p4"}

	cases := []struct {
		name    string
		repoURL string
		secrets []repoSecret
		want    string
	}{
		{"exact repository secret", "https://charts.example.com/private/", []repoSecret{creds, repo}, "repo"},
		{"repository secret needs the exact path", "https://charts.example.com/private/sub", []repoSecret{repo}, ""},
		{"longest repo-creds prefix wins", "https://charts.example.com/team/x", []repoSecret{creds, deeper}, "deeper"},
		{"repo-creds at host root", "https://charts.example.com/other", []repoSecret{creds, deeper}, "creds"},
		{"prefix stops at a path boundary", "https://charts.example.com/teamwork", []repoSecret{deeper}, ""},
		{"git secrets are ignored", "https://charts.example.com/private", []repoSecret{git}, ""},
		{"scheme must match", "http://charts.example.com/private", []repoSecret{repo}, ""},
		{"host must match", "https://charts.example.com.evil.io/private", []repoSecret{repo, creds}, ""},
		{"a child secret never covers its parent", "https://charts.example.com", []repoSecret{deeper}, ""},
		{"non-http repo gets nothing", "oci://charts.example.com/private", []repoSecret{repo}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := helmRepoAuth(tc.repoURL, tc.secrets)
			assert.Equal(t, tc.want, got.Username)
		})
	}
}

func TestArgoPrivateHelmRepoUsesRepositorySecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "ci-bot" || p != "s3cret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  internal-api:\n  - version: 2.3.0\n  - version: 2.1.0\n"))
	}))
	defer srv.Close()

	s := NewArgoCDScanner(nil, nil, client.NewHelmClient(), "api", logr.Discard())
	app := buildApp("internal-api", "argocd", nil)
	app.Object["spec"].(map[string]interface{})["source"] = map[string]interface{}{
		"repoURL": srv.URL, "chart": "internal-api", "targetRevision": "2.1.0",
	}

	// Without the secret the row says why it could not be checked.
	rows, err := s.processApplication(context.Background(), app, ScanOptions{}, nil)
	assert.NoError(t, err)
	assert.Equal(t, types.StatusReasonPrivateRepo, rows[0].StatusReason)

	secrets := []repoSecret{parseRepoSecret("repo-private", map[string][]byte{
		"url": []byte(srv.URL), "type": []byte("helm"),
		"username": []byte("ci-bot"), "password": []byte("s3cret"),
	}, false)}
	rows, err = s.processApplication(context.Background(), app, ScanOptions{}, secrets)
	assert.NoError(t, err)
	assert.Equal(t, "2.3.0", rows[0].LatestVersion)
	assert.Empty(t, rows[0].StatusReason)
}
