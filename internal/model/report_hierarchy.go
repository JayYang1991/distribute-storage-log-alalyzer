package model

// Report groups are platform-generated navigation manifests, never independent
// evidence or model-authored confirmations. Original stage reports stay intact.
type SquadReportEntry struct {
	ID           string `json:"id"`
	Group        bool   `json:"group,omitempty"`
	Status       string `json:"status"`
	Hash         string `json:"hash"`
	Summary      string `json:"summary,omitempty"`
	UnknownCount int    `json:"unknown_count,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
}
type SquadReportGroup struct {
	ID      string             `json:"id"`
	Hash    string             `json:"hash"`
	Entries []SquadReportEntry `json:"entries"`
}
type SquadReportHierarchy struct {
	Version    int                `json:"version"`
	Generation int                `json:"generation"`
	Roots      []string           `json:"roots"`
	Groups     []SquadReportGroup `json:"groups"`
}
