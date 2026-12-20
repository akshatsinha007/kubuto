package scanner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/pkg/types"
)

// withHistory sets status.history the way helm-controller writes it:
// newest snapshot first.
func withHistory(rel unstructured.Unstructured, entries ...map[string]interface{}) unstructured.Unstructured {
	history := make([]interface{}, 0, len(entries))
	for _, e := range entries {
		history = append(history, e)
	}
	rel.Object["status"] = map[string]interface{}{"history": history}
	return rel
}

func snapshot(name, ns, chart, version, status string) map[string]interface{} {
	return map[string]interface{}{
		"name": name, "namespace": ns, "chartName": chart, "chartVersion": version, "status": status,
	}
}

func TestFluxDeployedSnapshot(t *testing.T) {
	rel := buildHelmRelease("redis", "flux-system", "", nil)
	_, ok := fluxDeployedSnapshot(rel)
	assert.False(t, ok, "no status at all")

	rel = withHistory(rel,
		snapshot("redis", "flux-system", "redis", "19.0.0", "failed"),
		snapshot("redis", "flux-system", "redis", "18.0.0", "deployed"),
	)
	snap, ok := fluxDeployedSnapshot(rel)
	assert.True(t, ok)
	assert.Equal(t, "18.0.0", snap.ChartVersion, "a failed upgrade in front is skipped")

	old := buildHelmRelease("old", "flux-system", "", nil)
	old.Object["status"] = map[string]interface{}{"lastAppliedRevision": "4.2.0"}
	snap, ok = fluxDeployedSnapshot(old)
	assert.True(t, ok)
	assert.Equal(t, "4.2.0", snap.ChartVersion, "v2beta1 status")
}

func TestFluxRangeUsesDeployedVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  test-chart:\n  - version: 20.1.0\n  - version: 18.0.0\n"))
	}))
	defer srv.Close()

	rel := buildHelmRelease("redis", "flux-system", "", nil)
	rel.Object["spec"].(map[string]interface{})["chart"].(map[string]interface{})["spec"].(map[string]interface{})["version"] = "18.x"

	s := NewFluxScanner(nil, newFluxDynamicClient(), client.NewHelmClient(), logr.Discard())
	res := s.processHelmRelease(context.Background(), rel, ScanOptions{}, srv.URL)
	assert.Equal(t, types.StatusReasonVersionRange, res.StatusReason, "nothing deployed yet")

	rel = withHistory(rel, snapshot("redis", "flux-system", "test-chart", "18.0.0", "deployed"))
	res = s.processHelmRelease(context.Background(), rel, ScanOptions{}, srv.URL)
	assert.Equal(t, "18.0.0", res.CurrentVersion)
	assert.Equal(t, "20.1.0", res.LatestVersion)
	assert.Empty(t, res.StatusReason)
}

func TestFluxChartRefOCIRepositoryChartName(t *testing.T) {
	ns := "flux-system"
	dc := newFluxDynamicClient(buildOCIRepository("podinfo-chart", ns, "oci://ghcr.io/stefanprodan/charts/podinfo", "6.5.0", ""))
	s := NewFluxScanner(nil, dc, nil, logr.Discard())

	rel := buildHelmReleaseWithChartRef("podinfo", ns, "OCIRepository", "podinfo-chart")
	res := s.processHelmRelease(context.Background(), rel, ScanOptions{}, "")
	assert.Equal(t, "podinfo", res.Chart, "chart is the last element of the OCI URL, not the object name")

	rel = withHistory(rel, snapshot("podinfo", ns, "podinfo-app", "6.5.0", "deployed"))
	res = s.processHelmRelease(context.Background(), rel, ScanOptions{}, "")
	assert.Equal(t, "podinfo-app", res.Chart, "the deployed record wins")
}

func TestFluxGitChartIsNotAChartRepo(t *testing.T) {
	rel := buildHelmRelease("platform", "flux-system", "", nil)
	rel.Object["spec"].(map[string]interface{})["chart"] = map[string]interface{}{"spec": map[string]interface{}{
		"chart":     "./charts/umbrella",
		"sourceRef": map[string]interface{}{"kind": "GitRepository", "name": "platform"},
	}}
	rel = withHistory(rel, snapshot("platform", "flux-system", "umbrella", "1.2.0", "deployed"))

	s := NewFluxScanner(nil, newFluxDynamicClient(), client.NewHelmClient(), logr.Discard())
	res := s.processHelmRelease(context.Background(), rel, ScanOptions{}, "https://git.example.com/org/platform")
	assert.Equal(t, "umbrella", res.Chart)
	assert.Equal(t, "1.2.0", res.CurrentVersion)
	assert.Equal(t, types.StatusReasonNotAChartRepo, res.StatusReason)
	assert.Empty(t, res.LatestVersion)
}
