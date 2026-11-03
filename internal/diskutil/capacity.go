package diskutil

// DiskCapacity represents the disk capacity and usage of a filesystem mount or path.
type DiskCapacity struct {
	Path        string  `json:"path"`
	TotalBytes  int64   `json:"total_bytes"`
	UsedBytes   int64   `json:"used_bytes"`
	FreeBytes   int64   `json:"free_bytes"`
	UsedPercent float64 `json:"used_percent"`
}
