package scanner

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/akshatsinha007/kubuto/internal/client"
	"github.com/akshatsinha007/kubuto/internal/version"
	"github.com/akshatsinha007/kubuto/pkg/types"
	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ImageScanner scans for container images in a Kubernetes cluster.
type ImageScanner struct {
	kubeClient     kubernetes.Interface
	registryClient client.RegistryClient
	logger         logr.Logger
}

// NewImageScanner creates a new image scanner.
func NewImageScanner(kc kubernetes.Interface, rc client.RegistryClient, logger logr.Logger) *ImageScanner {
	return &ImageScanner{
		kubeClient:     kc,
		registryClient: rc,
		logger:         logger,
	}
}

// Name returns the name of the scanner.
func (s *ImageScanner) Name() string {
	return "Image"
}

// Scan discovers container images and checks for updates.
func (s *ImageScanner) Scan(ctx context.Context, opts ScanOptions) ([]types.Resource, error) {
	var resources []types.Resource

	namespaces := opts.Namespaces
	if len(namespaces) == 0 {
		namespaces = []string{corev1.NamespaceAll}
	}

	var listErrs []error
	listed := func(ns, resource string, err error) bool {
		if err != nil {
			s.logger.V(1).Info("failed to list workloads", "namespace", ns, "resource", resource, "error", err)
			listErrs = append(listErrs, &ListError{Namespace: ns, Resource: resource, Err: err})
			return false
		}
		return true
	}
	for _, ns := range namespaces {
		// A failed list is recorded and the other workload kinds are
		// still scanned.
		deployments, err := paginatedList(ctx, s.kubeClient.AppsV1().Deployments(ns).List, func(l *appsv1.DeploymentList) ([]appsv1.Deployment, string) { return l.Items, l.Continue })
		if listed(ns, "deployments", err) {
			for _, w := range deployments {
				resources = append(resources, s.processWorkload(ctx, &w.Spec.Template.Spec, w.Namespace, w.Name, "Deployment")...)
			}
		}
		daemonsets, err := paginatedList(ctx, s.kubeClient.AppsV1().DaemonSets(ns).List, func(l *appsv1.DaemonSetList) ([]appsv1.DaemonSet, string) { return l.Items, l.Continue })
		if listed(ns, "daemonsets", err) {
			for _, w := range daemonsets {
				resources = append(resources, s.processWorkload(ctx, &w.Spec.Template.Spec, w.Namespace, w.Name, "DaemonSet")...)
			}
		}
		statefulsets, err := paginatedList(ctx, s.kubeClient.AppsV1().StatefulSets(ns).List, func(l *appsv1.StatefulSetList) ([]appsv1.StatefulSet, string) { return l.Items, l.Continue })
		if listed(ns, "statefulsets", err) {
			for _, w := range statefulsets {
				resources = append(resources, s.processWorkload(ctx, &w.Spec.Template.Spec, w.Namespace, w.Name, "StatefulSet")...)
			}
		}
		cronjobs, err := paginatedList(ctx, s.kubeClient.BatchV1().CronJobs(ns).List, func(l *batchv1.CronJobList) ([]batchv1.CronJob, string) { return l.Items, l.Continue })
		if listed(ns, "cronjobs", err) {
			for _, w := range cronjobs {
				resources = append(resources, s.processWorkload(ctx, &w.Spec.JobTemplate.Spec.Template.Spec, w.Namespace, w.Name, "CronJob")...)
			}
		}
		jobs, err := paginatedList(ctx, s.kubeClient.BatchV1().Jobs(ns).List, func(l *batchv1.JobList) ([]batchv1.Job, string) { return l.Items, l.Continue })
		if listed(ns, "jobs", err) {
			for _, w := range jobs {
				if ownedByScannedController(w.OwnerReferences) {
					continue // its CronJob is already scanned
				}
				resources = append(resources, s.processWorkload(ctx, &w.Spec.Template.Spec, w.Namespace, w.Name, "Job")...)
			}
		}
		pods, err := paginatedList(ctx, s.kubeClient.CoreV1().Pods(ns).List, func(l *corev1.PodList) ([]corev1.Pod, string) { return l.Items, l.Continue })
		if listed(ns, "pods", err) {
			for _, w := range pods {
				if ownedByScannedController(w.OwnerReferences) {
					continue // reported through the workload that owns it
				}
				resources = append(resources, s.processWorkload(ctx, &w.Spec, w.Namespace, w.Name, "Pod")...)
			}
		}
	}

	return resources, errors.Join(listErrs...)
}

// ownedByScannedController reports whether an object's controller is one
// whose own pod template the image scan already reads: a ReplicaSet
// (normally a Deployment's), DaemonSet, StatefulSet, Job or CronJob.
// Pods and Jobs owned by anything else, or by nothing, are scanned on
// their own so their images still get a row.
func ownedByScannedController(refs []metav1.OwnerReference) bool {
	for _, ref := range refs {
		if ref.Controller == nil || !*ref.Controller {
			continue
		}
		switch ref.Kind {
		case "ReplicaSet", "DaemonSet", "StatefulSet", "Job", "CronJob":
			return true
		}
	}
	return false
}

func (s *ImageScanner) processWorkload(ctx context.Context, spec *corev1.PodSpec, namespace, ownerName, ownerKind string) []types.Resource {
	var resources []types.Resource
	for _, container := range spec.Containers {
		image := container.Image
		s.logger.V(1).Info("Processing container", "owner", ownerName, "container", container.Name, "image", image)

		imageName, imageIdentifier := parseImage(image)

		if imageName == "" {
			continue
		}

		// Every container image gets a row — including ones that are
		// already current or whose lookup failed — so "no row" never
		// has to be read as "fine". StatusReason says why a row is
		// unknown.
		res := types.Resource{
			Name:           imageName,
			Namespace:      namespace,
			Type:           types.ResourceTypeImage,
			CurrentVersion: imageIdentifier,
			UpdateStatus:   types.UpdateStatusUnknown,
			Labels:         map[string]string{"workload": ownerName, "workload_kind": ownerKind, "container": container.Name},
		}

		isDigest := strings.Contains(imageIdentifier, "sha256:")
		s.logger.V(1).Info("Scanning image", "imageName", imageName, "identifier", imageIdentifier, "isDigest", isDigest)

		var current imageTag
		if !isDigest {
			it, ok := parseImageTag(imageIdentifier)
			if !ok {
				s.logger.V(1).Info("Image tag carries no version", "image", image)
				res.StatusReason = unversionedTagReason(imageIdentifier)
				resources = append(resources, res)
				continue
			}
			current = it
		}

		// Get all available tags for the repository
		tags, err := s.registryClient.GetTags(ctx, imageName)
		if err != nil {
			s.logger.V(1).Info("Failed to get tags for image", "imageName", imageName, "error", err)
			res.StatusReason = reasonFromLookupError(err)
			resources = append(resources, res)
			continue
		}
		s.logger.V(1).Info("Found tags for image", "imageName", imageName, "count", len(tags))

		// Only tags of the same variant are candidates: a "3.12-slim"
		// image is compared with other "-slim" tags, a plain "1.25.3"
		// with plain versions. A digest is compared with plain versions.
		availableVers, published := sameVariantVersions(tags, current.variant)
		tagOf := func(v *semver.Version) string {
			if t, ok := published[v]; ok {
				return t
			}
			return v.Original()
		}

		var latest, latestMinor, latestPatch *semver.Version
		if isDigest {
			// For digests, we don't have a "current" version to compare against.
			// So, we find the absolute latest semver tag in the repository.
			latest, latestMinor, latestPatch = version.Resolve(nil, availableVers) // Pass nil for currentVersion
			if latest != nil {
				res.UpdateStatus = types.UpdateStatusDigestUpdateAvailable
			} else {
				res.UpdateStatus = types.UpdateStatusPinnedDigest
			}
		} else {
			latest, latestMinor, latestPatch = version.Resolve(current.core, availableVers)
			if latest != nil {
				res.UpdateStatus = version.Compare(current.core, latest)
			} else {
				res.UpdateStatus = types.UpdateStatusCurrent
			}
		}

		if latest != nil {
			res.LatestVersion = tagOf(latest)
		}
		if latestMinor != nil {
			res.LatestMinor = tagOf(latestMinor)
		}
		if latestPatch != nil {
			res.LatestPatch = tagOf(latestPatch)
		}
		floor := current.core
		if latest != nil {
			floor = latest
		}
		if pre := version.LatestPrerelease(floor, availableVers); pre != nil {
			res.LatestPrerelease = tagOf(pre)
		}
		s.logger.V(1).Info("Resolved versions", "imageName", imageName, "latest", res.LatestVersion)
		resources = append(resources, res)
	}
	return resources
}

// Validate checks if the scanner can run.
func (s *ImageScanner) Validate(ctx context.Context) error {
	if s.kubeClient == nil {
		return fmt.Errorf("kubernetes client is not initialized")
	}
	if s.registryClient == nil {
		return fmt.Errorf("registry client is not initialized")
	}
	return nil
}

// Cleanup performs any cleanup actions.
func (s *ImageScanner) Cleanup() error {
	return nil
}

// parseImage splits an image string into its name and tag/digest.
func parseImage(image string) (name, tagOrDigest string) {
	if strings.Contains(image, "@sha256:") {
		parts := strings.Split(image, "@")
		if len(parts) == 2 {
			return parts[0], parts[1]
		}
	}

	lastColon := strings.LastIndex(image, ":")
	lastSlash := strings.LastIndex(image, "/")

	if lastColon > lastSlash {
		// Check if the part after the colon is a digest
		if strings.HasPrefix(image[lastColon+1:], "sha256:") {
			return "", "" // Should have been caught by the first check
		}
		return image[:lastColon], image[lastColon+1:]
	}

	return image, "latest"
}
