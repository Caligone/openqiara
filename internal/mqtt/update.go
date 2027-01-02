package mqtt

import (
	"context"
	"encoding/json"
)

// UpdateState is the MQTT state payload of the camera's update entity, in
// the form Home Assistant's MQTT update reads without a template.
type UpdateState struct {
	InstalledVersion string `json:"installed_version"`
	// LatestVersion is left out while unknown: Home Assistant then keeps the
	// one it has until it restarts, with no way to make it forget, or shows
	// the entity as unknown. Equal to InstalledVersion: up to date.
	LatestVersion string `json:"latest_version,omitempty"`
	ReleaseURL    string `json:"release_url,omitempty"` // its notes
}

func updateTopic(prefix string) string { return prefix + "/update/state" }

// updateDiscovery is the entity that tells of a new release. It has no
// command topic, on purpose: whoever can write on the broker must not be
// able to install anything on the camera.
func updateDiscovery(prefix string) (topic string, p discoveryPayload) {
	id := cameraDeviceID() + "_update"
	return "homeassistant/update/" + id + "/config", discoveryPayload{
		Name:           "Mise à jour",
		UniqueID:       id,
		DeviceClass:    "firmware",
		EntityCategory: "diagnostic",
		StateTopic:     updateTopic(prefix),
		Availability:   cameraAvailability(prefix),
		Device:         cameraDevice(),
	}
}

// PublishUpdateState tells which version runs, and which one is out.
func (p *HAPublisher) PublishUpdateState(ctx context.Context, state UpdateState) error {
	payload, _ := json.Marshal(state)
	return p.publish(ctx, updateTopic(p.prefix), payload)
}
