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
	for _, ns := range namespaces {
		// Get all workloads. A failed list is recorded and the other
		// workload kinds are still scanned.
		deployments, err := s.kubeClient.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			s.logger.V(1).Info("failed to list deployments", "namespace", ns, "error", err)
			listErrs = append(listErrs, &ListError{Namespace: ns, Resource: "deployments", Err: err})
			deployments = &appsv1.DeploymentList{}
		}
		daemonsets, err := s.kubeClient.AppsV1().DaemonSets(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			s.logger.V(1).Info("failed to list daemonsets", "namespace", ns, "error", err)
			listErrs = append(listErrs, &ListError{Namespace: ns, Resource: "daemonsets", Err: err})
			daemonsets = &appsv1.DaemonSetList{}
		}
		statefulsets, err := s.kubeClient.AppsV1().StatefulSets(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			s.logger.V(1).Info("failed to list statefulsets", "namespace", ns, "error", err)
			listErrs = append(listErrs, &ListError{Namespace: ns, Resource: "statefulsets", Err: err})
			statefulsets = &appsv1.StatefulSetList{}
		}

		// Process workloads
		for _, dep := range deployments.Items {
			resources = append(resources, s.processWorkload(ctx, &dep.Spec.Template.Spec, dep.Namespace, dep.Name)...)
		}
		for _, ds := range daemonsets.Items {
			resources = append(resources, s.processWorkload(ctx, &ds.Spec.Template.Spec, ds.Namespace, ds.Name)...)
		}
		for _, sts := range statefulsets.Items {
			resources = append(resources, s.processWorkload(ctx, &sts.Spec.Template.Spec, sts.Namespace, sts.Name)...)
		}
	}

	return resources, errors.Join(listErrs...)
}

func (s *ImageScanner) processWorkload(ctx context.Context, spec *corev1.PodSpec, namespace, ownerName string) []types.Resource {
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
			Labels:         map[string]string{"workload": ownerName, "container": container.Name},
		}

		isDigest := strings.Contains(imageIdentifier, "sha256:")
		s.logger.V(1).Info("Scanning image", "imageName", imageName, "identifier", imageIdentifier, "isDigest", isDigest)

		var currentVersion *semver.Version
		if !isDigest {
			v, err := version.Parse(imageIdentifier)
			if err != nil {
				s.logger.V(1).Info("Image tag is not a semantic version", "image", image, "error", err)
				res.StatusReason = types.StatusReasonVersionUnparseable
				resources = append(resources, res)
				continue
			}
			currentVersion = v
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

		availableVers := version.StringsToVersions(tags)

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
			latest, latestMinor, latestPatch = version.Resolve(currentVersion, availableVers)
			if latest != nil {
				res.UpdateStatus = version.Compare(currentVersion, latest)
			} else {
				res.UpdateStatus = types.UpdateStatusCurrent
			}
		}

		if latest != nil {
			res.LatestVersion = latest.Original()
		}
		if latestMinor != nil {
			res.LatestMinor = latestMinor.Original()
		}
		if latestPatch != nil {
			res.LatestPatch = latestPatch.Original()
		}
		floor := currentVersion
		if latest != nil {
			floor = latest
		}
		if pre := version.LatestPrerelease(floor, availableVers); pre != nil {
			res.LatestPrerelease = pre.Original()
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
