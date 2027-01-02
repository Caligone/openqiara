package mqtt

import (
	"context"
	"slices"
	"testing"
)

func TestDiscoverySnapshot_Update(t *testing.T) {
	topic, payload := updateDiscovery("openqiara")
	snapshotTest(t, "discovery_update", map[string]any{"topic": topic, "payload": payload})
}

// Not left to the snapshot, which -update rewrites: with a command topic,
// anyone on the broker could install.
func TestUpdateEntityCannotInstall(t *testing.T) {
	if _, p := updateDiscovery("openqiara"); p.CommandTopic != "" {
		t.Errorf("update entity takes orders on %s", p.CommandTopic)
	}
}

func TestPublishUpdateState(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state UpdateState
		want  string
	}{
		{"newer", UpdateState{"v0.1.0", "v0.2.0", "https://example.org/v0.2.0"},
			`{"installed_version":"v0.1.0","latest_version":"v0.2.0","release_url":"https://example.org/v0.2.0"}`},
		// An empty URL would fail Home Assistant's schema, and the whole
		// state with it.
		{"unknown", UpdateState{InstalledVersion: "v0.1.0"}, `{"installed_version":"v0.1.0"}`},
	} {
		p, c := newRecordingPublisher()
		p.prefix = "openqiara"
		if err := p.PublishUpdateState(context.Background(), tc.state); err != nil {
			t.Fatal(err)
		}
		if got, want := c.sent(), []string{"openqiara/update/state=" + tc.want}; !slices.Equal(got, want) {
			t.Errorf("%s: published %q, want %q", tc.name, got, want)
		}
	}
}
