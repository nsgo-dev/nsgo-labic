// Package buildhost runs disposable machines for hosted builds on a computer
// that asks the control plane for work.
package buildhost

// SyncPath takes a SyncRequest with the host token as a bearer token.
const SyncPath = "/api/v1/build-hosts/sync"

type SyncRequest struct {
	Version string `json:"version"`
	Slots   int    `json:"slots"`
	// Running lists the machines that exist now. A machine leaves the list only
	// after it was destroyed.
	Running []string `json:"running"`
	// Ended lists the machines destroyed since the last answered request.
	Ended []string `json:"ended"`
}

type SyncResponse struct {
	Launch []Machine `json:"launch"`
	Stop   []string  `json:"stop"`
}

// Machine is one disposable machine. The token starts one build, once.
type Machine struct {
	ID          string `json:"id"`
	URL         string `json:"url"`
	LaunchToken string `json:"launch_token"`
	MaxMinutes  int64  `json:"max_minutes"`
}
