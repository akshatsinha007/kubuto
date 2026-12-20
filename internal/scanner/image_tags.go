package scanner

import (
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/akshatsinha007/kubuto/pkg/types"
)

// imageTag is a container image tag split into the version it carries and
// its variant: "3.12-slim" is version 3.12 of the "slim" variant,
// "1.27.0-alpine3.21" is 1.27.0 of the "alpine" variant, "1.25.3" has no
// variant. Semver would read the variant as a pre-release ("3.12.0-slim"),
// which would make every variant tag look unstable and let a "slim" image
// be told to move to an "alpine" one.
type imageTag struct {
	tag     string          // the tag exactly as published
	core    *semver.Version // the version used for comparison
	variant string          // variant family; "" for a plain version
}

// parseImageTag reads a tag. ok is false when the tag carries no version
// at all (`latest`, `stable`) or can't be read as one.
func parseImageTag(tag string) (imageTag, bool) {
	v, err := semver.NewVersion(tag)
	if err != nil {
		return imageTag{}, false
	}
	pre := v.Prerelease()
	if pre == "" || isPrereleaseMarker(pre) {
		return imageTag{tag: tag, core: v}, true
	}
	core := semver.New(v.Major(), v.Minor(), v.Patch(), "", "")
	return imageTag{tag: tag, core: core, variant: variantFamily(pre)}, true
}

// isPrereleaseMarker reports whether a semver pre-release part is a real
// pre-release (1.2.0-rc.1, 2.0.0-beta2) rather than an image variant.
func isPrereleaseMarker(pre string) bool {
	first := strings.ToLower(pre)
	if i := strings.IndexAny(first, ".-"); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimRight(first, "0123456789")
	switch first {
	case "alpha", "a", "beta", "b", "rc", "cr", "pre", "preview", "dev", "snapshot", "nightly", "canary", "next", "m", "":
		return true
	}
	return false
}

// variantFamily drops a trailing version from a variant so that a newer
// base image counts as the same variant: alpine3.20 and alpine3.21 are
// both "alpine", jdk17 is "jdk".
func variantFamily(pre string) string {
	return strings.TrimRight(strings.ToLower(pre), "0123456789.")
}

// unversionedTagReason says why a tag that parseImageTag rejected has no
// latest version: a floating tag (`latest`, `stable`, `lts-alpine`) names
// whatever is newest and has nothing to compare; anything else that starts
// with a number is a version kubuto couldn't read.
func unversionedTagReason(tag string) types.StatusReason {
	t := strings.TrimPrefix(strings.ToLower(tag), "v")
	if t == "" || t[0] < '0' || t[0] > '9' {
		return types.StatusReasonFloatingTag
	}
	return types.StatusReasonVersionUnparseable
}

// sameVariantVersions keeps the tags of the given variant, returning
// their comparison versions and a lookup back to the published tag.
func sameVariantVersions(tags []string, variant string) ([]*semver.Version, map[*semver.Version]string) {
	versions := make([]*semver.Version, 0, len(tags))
	published := make(map[*semver.Version]string, len(tags))
	for _, t := range tags {
		it, ok := parseImageTag(t)
		if !ok || it.variant != variant {
			continue
		}
		versions = append(versions, it.core)
		published[it.core] = it.tag
	}
	return versions, published
}
