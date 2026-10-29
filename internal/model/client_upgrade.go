package model

import "time"

// ClientRelease describes an immutable package; Version is embedded at build time.
type ClientRelease struct {
	Version  string `json:"version"`
	Platform string `json:"platform"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Filename string `json:"filename"`
}
type ClientUpgrade struct {
	ID              string        `json:"id"`
	Release         ClientRelease `json:"release"`
	PreviousVersion string        `json:"previous_version"`
	Status          string        `json:"status"`
	Message         string        `json:"message,omitempty"`
	RequestedAt     time.Time     `json:"requested_at"`
	UpdatedAt       time.Time     `json:"updated_at"`
}

func (u *ClientUpgrade) Active() bool {
	return u != nil && (u.Status == "queued" || u.Status == "installing" || u.Status == "verifying")
}

type ClientUpgradeReport struct {
	FromVersion string `json:"from_version,omitempty"`
	ID          string `json:"id"`
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
}
