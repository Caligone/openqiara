package ota

import (
	"os"
	"strings"
)

// ReleaseTag is the release a BuildInfo comes from ("v0.1.0 (abc1234, …)"),
// "" for a local build.
func ReleaseTag(buildInfo string) string {
	tag, _, _ := strings.Cut(buildInfo, " ")
	if !strings.HasPrefix(tag, "v") {
		return ""
	}
	return tag
}

// AdoptedTag is the release a hub tells its satellite cameras to run: its
// own, once past its trial. One that may still roll back would take them
// along.
func AdoptedTag(buildInfo string) string { return adoptedTag(buildInfo, TrialMarkerPath) }

func adoptedTag(buildInfo, trialPath string) string {
	if _, err := os.Stat(trialPath); err == nil {
		return ""
	}
	return ReleaseTag(buildInfo)
}

// ShouldFollow tells whether a satellite camera running current installs its
// hub's release: any other than its own, older included, but one that failed
// here (FailedMarkerPath). A local build is left alone on either side.
func ShouldFollow(current, hub string) bool {
	return shouldFollow(current, hub, readMarker(FailedMarkerPath))
}

func shouldFollow(current, hub, failed string) bool {
	own := ReleaseTag(current)
	return own != "" && hub != "" && hub != own && hub != failed && failed != unknownTag
}
