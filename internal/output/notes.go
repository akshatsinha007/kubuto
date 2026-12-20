package output

import (
	"fmt"
	"io"
	"strings"

	"github.com/akshatsinha007/kubuto/pkg/types"
)

// TransparencyNotes summarizes why rows are incomplete, built from each
// row's StatusReason so the table notes and the JSON/YAML output state
// the same facts. Two cases look like missing/broken data but are
// documented, intentional limitations and keep their long-standing
// wording:
//
//   - oci_not_supported: an OCI-sourced chart has a blank LatestVersion
//     because index.yaml doesn't exist for OCI repos.
//   - git_pinned: CurrentVersion is a git revision ("git@<sha>"), not a
//     chart version (Kustomize, a CMP plugin, or a fetch failure).
//
// Every other reason gets one summary line. Returns one note per reason
// that occurs (empty slice when none does), so a normal scan's output is
// unchanged. Rows from before StatusReason existed (no reason set) are
// still recognised by their old shape.
func TransparencyNotes(resources []types.Resource) []string {
	counts := map[types.StatusReason]int{}
	prereleaseCount := 0
	for _, r := range resources {
		if r.LatestPrerelease != "" {
			prereleaseCount++
		}
		reason := r.StatusReason
		if reason == "" {
			switch {
			case strings.HasPrefix(r.Repository, "oci://") && r.LatestVersion == "":
				reason = types.StatusReasonOCINotSupported
			case strings.HasPrefix(r.CurrentVersion, "git@"):
				reason = types.StatusReasonGitPinned
			}
		} else if reason == types.StatusReasonOCINotSupported && r.LatestVersion != "" {
			continue
		}
		if reason != "" {
			counts[reason]++
		}
	}

	var notes []string
	if n := counts[types.StatusReasonOCINotSupported]; n > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d chart(s) sourced from OCI registries — latest-version lookup isn't supported for OCI repos yet.", n))
	}
	if n := counts[types.StatusReasonGitPinned]; n > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d chart(s) pinned to a git revision, not a real chart version (non-Helm or unresolvable source).", n))
	}
	if prereleaseCount > 0 {
		notes = append(notes, fmt.Sprintf(
			"%d row(s) have a newer pre-release available.", prereleaseCount))
	}
	for _, rn := range otherReasonNotes {
		if n := counts[rn.reason]; n > 0 {
			notes = append(notes, fmt.Sprintf("%d row(s) unknown: %s (%s).", n, rn.text, rn.reason))
		}
	}
	return notes
}

var otherReasonNotes = []struct {
	reason types.StatusReason
	text   string
}{
	{types.StatusReasonRepoUnreachable, "chart repository or registry could not be reached"},
	{types.StatusReasonPrivateRepo, "repository needs credentials"},
	{types.StatusReasonChartNotInRepo, "chart not listed in its repository"},
	{types.StatusReasonRepoUnknown, "no repository could be determined"},
	{types.StatusReasonSourceNotFound, "GitOps source object not found"},
	{types.StatusReasonVersionUnparseable, "current version is not a semantic version"},
	{types.StatusReasonFloatingTag, "image uses a floating tag such as latest; pin a version to check it"},
	{types.StatusReasonVersionRange, "version is a range, not a single version"},
	{types.StatusReasonNotAChartRepo, "chart is built from a git repo or bucket, not published in a Helm repository"},
}

// PrintTransparencyNotes writes each note from TransparencyNotes to w
// (stderr in the CLI, so stdout stays pure table output), one per line.
// Intended to run once, right after table output, so a documented
// limitation isn't mistaken for missing/broken data.
func PrintTransparencyNotes(w io.Writer, resources []types.Resource) {
	for _, note := range TransparencyNotes(resources) {
		fmt.Fprintf(w, "ℹ️  %s\n", note)
	}
}
