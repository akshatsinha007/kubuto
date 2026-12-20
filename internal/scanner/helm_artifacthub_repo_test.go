package scanner

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"

	"github.com/akshatsinha007/kubuto/internal/client"
)

func TestArtifactHubRowsReportTheRealRepository(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/packages/helm/jetstack/cert-manager":
			fmt.Fprint(w, `{"available_versions": [{"version": "v1.16.2"}], "repository": {"url": "https://charts.jetstack.io"}}`)
		case "/packages/helm/no-url/thing":
			fmt.Fprint(w, `{"available_versions": [{"version": "1.1.0"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ah := client.NewArtifactHubClient()
	ah.BaseURL = srv.URL
	s := NewHelmScanner(nil, ah, client.NewHelmClient(), logr.Discard())

	rel := newMockRelease("cert-manager", "v1.13.0", map[string]string{artifactHubRepoAnnotation: "jetstack"}, nil)
	res := s.processRelease(context.Background(), rel, ScanOptions{})
	assert.Equal(t, "https://charts.jetstack.io", res.Repository)
	assert.Equal(t, "v1.16.2", res.LatestVersion)

	rel = newMockRelease("thing", "1.0.0", map[string]string{artifactHubRepoAnnotation: "no-url"}, nil)
	res = s.processRelease(context.Background(), rel, ScanOptions{})
	assert.Equal(t, "artifacthub://no-url", res.Repository, "falls back when Artifact Hub gives no URL")
}

func TestArtifactHubRepoDisplay(t *testing.T) {
	assert.Equal(t, "oci://ghcr.io/org/charts", artifactHubRepoDisplay("org", "oci://ghcr.io/org/charts"))
	assert.Equal(t, "artifacthub://org", artifactHubRepoDisplay("org", "javascript:alert(1)"))
}
