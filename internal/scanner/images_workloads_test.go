package scanner

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/akshatsinha007/kubuto/pkg/types"
)

func controllerRef(kind, name string) []metav1.OwnerReference {
	yes := true
	return []metav1.OwnerReference{{Kind: kind, Name: name, Controller: &yes}}
}

func podSpec(image string) corev1.PodSpec {
	return corev1.PodSpec{Containers: []corev1.Container{{Name: "main", Image: image}}}
}

func TestImageScannerCoversPodsJobsAndCronJobs(t *testing.T) {
	reg := &mockRegistryClient{tags: map[string][]string{
		"python":  {"3.12-slim", "3.12.8-slim", "3.13.1-slim", "3.13.1", "3.13.1-alpine3.21"},
		"busybox": {"1.36.0", "1.37.0"},
		"alpine":  {"3.20.0", "3.21.0"},
		"nginx":   {"1.27.0", "1.27.3"},
	}}
	kc := fake.NewSimpleClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "wl"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: podSpec("nginx:1.27.0")}}},
		// A Deployment's pod is reported through the Deployment only.
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-abc-123", Namespace: "wl", OwnerReferences: controllerRef("ReplicaSet", "web-abc")},
			Spec: podSpec("nginx:1.27.0")},
		// Standalone pods get their own rows.
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "worker-1", Namespace: "wl"}, Spec: podSpec("python:3.12-slim")},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "debug", Namespace: "wl"}, Spec: podSpec("busybox:latest")},
		// A pod owned by something kubuto doesn't scan is still covered.
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "rollout-pod", Namespace: "wl", OwnerReferences: controllerRef("Rollout", "canary")},
			Spec: podSpec("busybox:1.36.0")},
		&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "wl"},
			Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: podSpec("alpine:3.20.0")}}}}},
		// The CronJob's Job and pod are not repeated.
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "nightly-29001", Namespace: "wl", OwnerReferences: controllerRef("CronJob", "nightly")},
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: podSpec("alpine:3.20.0")}}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "nightly-29001-x", Namespace: "wl", OwnerReferences: controllerRef("Job", "nightly-29001")},
			Spec: podSpec("alpine:3.20.0")},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "migrate", Namespace: "wl"},
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: podSpec("busybox:1.36.0")}}},
	)

	s := NewImageScanner(kc, reg, logr.Discard())
	rows, err := s.Scan(context.Background(), ScanOptions{Namespaces: []string{"wl"}})
	require.NoError(t, err)

	byWorkload := map[string]types.Resource{}
	for _, r := range rows {
		byWorkload[r.Labels["workload_kind"]+"/"+r.Labels["workload"]] = r
	}
	assert.Len(t, rows, 6, "%v", byWorkload)
	for _, key := range []string{"Deployment/web", "Pod/worker-1", "Pod/debug", "Pod/rollout-pod", "CronJob/nightly", "Job/migrate"} {
		assert.Contains(t, byWorkload, key)
	}

	slim := byWorkload["Pod/worker-1"]
	assert.Equal(t, "3.13.1-slim", slim.LatestVersion, "compared with other -slim tags only")
	assert.Equal(t, "3.12.8-slim", slim.LatestPatch)
	assert.Empty(t, slim.LatestPrerelease, "a variant is not a pre-release")
	assert.Equal(t, types.UpdateStatusMinor, slim.UpdateStatus)

	assert.Equal(t, types.StatusReasonFloatingTag, byWorkload["Pod/debug"].StatusReason)
	assert.Equal(t, "3.21.0", byWorkload["CronJob/nightly"].LatestVersion)
}

func TestParseImageTag(t *testing.T) {
	cases := []struct {
		tag, core, variant string
		ok                 bool
	}{
		{"1.25.3", "1.25.3", "", true},
		{"v0.24.0", "0.24.0", "", true},
		{"3.12-slim", "3.12.0", "slim", true},
		{"1.27.0-alpine3.21", "1.27.0", "alpine", true},
		{"21-jdk", "21.0.0", "jdk", true},
		{"1.2.0-rc.1", "1.2.0-rc.1", "", true},
		{"2.0.0-beta2", "2.0.0-beta2", "", true},
		{"latest", "", "", false},
	}
	for _, tc := range cases {
		it, ok := parseImageTag(tc.tag)
		assert.Equal(t, tc.ok, ok, tc.tag)
		if ok {
			assert.Equal(t, tc.core, it.core.String(), tc.tag)
			assert.Equal(t, tc.variant, it.variant, tc.tag)
		}
	}
	assert.Equal(t, types.StatusReasonFloatingTag, unversionedTagReason("stable"))
	assert.Equal(t, types.StatusReasonFloatingTag, unversionedTagReason("lts-alpine"))
	assert.Equal(t, types.StatusReasonVersionUnparseable, unversionedTagReason("1.2.3.4.5"))
}
