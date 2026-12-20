package helmrelease

import (
	"encoding/json"
	"testing"
)

// A release record as Helm 3 writes it (trimmed), including fields kubuto
// ignores. Decoding must pick up the ones it uses.
const helmRecord = `{"name":"cert-manager","info":{"first_deployed":"2024-01-02T03:04:05Z","status":"deployed","notes":"x"},
"chart":{"metadata":{"name":"cert-manager","home":"https://cert-manager.io","sources":["https://github.com/cert-manager/cert-manager"],
"version":"v1.13.0","appVersion":"v1.13.0","apiVersion":"v2","annotations":{"artifacthub.io/repository-name":"cert-manager"}},
"lock":null,"templates":[],"values":{}},"config":{},"manifest":"---","version":3,"namespace":"cert-manager"}`

func TestDecodeHelmRecord(t *testing.T) {
	var r Release
	if err := json.Unmarshal([]byte(helmRecord), &r); err != nil {
		t.Fatal(err)
	}
	if r.Name != "cert-manager" || r.Namespace != "cert-manager" || r.Version != 3 {
		t.Errorf("release = %+v", r)
	}
	if r.Info.Status != StatusDeployed {
		t.Errorf("status = %q", r.Info.Status)
	}
	if r.Chart.Name() != "cert-manager" || r.Chart.Metadata.Version != "v1.13.0" {
		t.Errorf("chart = %+v", r.Chart.Metadata)
	}
	if r.Chart.Metadata.Annotations["artifacthub.io/repository-name"] != "cert-manager" || len(r.Chart.Metadata.Sources) != 1 {
		t.Errorf("metadata = %+v", r.Chart.Metadata)
	}
	var nilChart *Chart
	if nilChart.Name() != "" {
		t.Error("nil chart name")
	}
}
