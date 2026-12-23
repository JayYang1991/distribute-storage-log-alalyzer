package model

import "time"

// SandboxStatus reports Docker sandbox readiness and active container count on a Worker or Manager host.
type SandboxStatus struct {
	DockerAvailable  bool      `json:"docker_available"`
	Arch             string    `json:"arch,omitempty"`
	DefaultImage     string    `json:"default_image,omitempty"`
	ImageID          string    `json:"image_id,omitempty"`
	ImageSHA256      string    `json:"image_sha256,omitempty"`
	PythonVersion    string    `json:"python_version,omitempty"`
	ActiveContainers int       `json:"active_containers,omitempty"`
	Error            string    `json:"error,omitempty"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// SandboxImageNodeStatus tracks the offline import/load/verify lifecycle of an image on a single node.
type SandboxImageNodeStatus struct {
	Status        string    `json:"status"` // pending, uploading, loading, verifying, ready, failed
	ImageID       string    `json:"image_id,omitempty"`
	RepoTag       string    `json:"repo_tag,omitempty"`
	PythonVersion string    `json:"python_version,omitempty"`
	Error         string    `json:"error,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// SandboxImageRecord describes an uploaded standalone offline Docker sandbox image archive.
type SandboxImageRecord struct {
	ID            string                            `json:"id"`
	Filename      string                            `json:"filename"`
	RepoTag       string                            `json:"repo_tag"`
	Arch          string                            `json:"arch"`
	SizeBytes     int64                             `json:"size_bytes"`
	SHA256        string                            `json:"sha256"`
	PythonVersion string                            `json:"python_version,omitempty"`
	IsDefault     bool                              `json:"is_default,omitempty"`
	UploadedBy    string                            `json:"uploaded_by,omitempty"`
	UploadedAt    time.Time                         `json:"uploaded_at"`
	NodeStatuses  map[string]SandboxImageNodeStatus `json:"node_statuses,omitempty"`
}

// SandboxPushRequest uploads a small analysis script into the run's persistent /workspace directory.
type SandboxPushRequest struct {
	JobID       string               `json:"job_id"`
	RunID       string               `json:"run_id"`
	ExtractPath string               `json:"extract_path,omitempty"` // populated by Manager for Worker RPC
	ArchiveID   string               `json:"archive_id,omitempty"`
	Username    string               `json:"username,omitempty"`
	Dest        string               `json:"dest"`
	Content     []byte               `json:"content"`
	Mode        uint32               `json:"mode,omitempty"`
	FileAccess  *ComponentFileAccess `json:"file_access,omitempty"`
	Image       string               `json:"image,omitempty"`
}

// SandboxPushResponse confirms a script upload into the sandbox workspace.
type SandboxPushResponse struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// SandboxExecRequest runs a command inside the run's isolated Docker sandbox container.
type SandboxExecRequest struct {
	JobID       string               `json:"job_id"`
	RunID       string               `json:"run_id"`
	ExtractPath string               `json:"extract_path,omitempty"` // populated by Manager for Worker RPC
	ArchiveID   string               `json:"archive_id,omitempty"`
	Username    string               `json:"username,omitempty"`
	Command     string               `json:"command"`
	WorkDir     string               `json:"work_dir,omitempty"` // relative to /workspace (default "")
	TimeoutSec  int                  `json:"timeout_sec,omitempty"`
	MaxBytes    int                  `json:"max_bytes,omitempty"`
	FileAccess  *ComponentFileAccess `json:"file_access,omitempty"`
	Image       string               `json:"image,omitempty"`
}

// SandboxExecResponse contains bounded command output and execution metadata.
type SandboxExecResponse struct {
	Node      string `json:"node,omitempty"`
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Truncated bool   `json:"truncated,omitempty"`
	TotalOut  int64  `json:"total_stdout_bytes,omitempty"`
	TotalErr  int64  `json:"total_stderr_bytes,omitempty"`
	ElapsedMs int64  `json:"elapsed_ms"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	Image     string `json:"image,omitempty"`
}

// SandboxPullRequest fetches a small output artifact from /outputs inside the sandbox.
type SandboxPullRequest struct {
	JobID    string `json:"job_id"`
	RunID    string `json:"run_id"`
	Path     string `json:"path"` // relative to /outputs; /inputs is forbidden
	MaxBytes int64  `json:"max_bytes,omitempty"`
}

// SandboxPullResponse returns pulled artifact bytes with integrity hash.
type SandboxPullResponse struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
	Content   []byte `json:"content"`
}

// SandboxCleanupRequest asks a Worker (or local Manager sandbox) to tear down a run's container.
type SandboxCleanupRequest struct {
	JobID string `json:"job_id,omitempty"`
	RunID string `json:"run_id"`
}

// SandboxReadLinesRequest reads 1-based physical lines from an archive file for remote evidence verification.
type SandboxReadLinesRequest struct {
	ExtractPath string `json:"extract_path"`
	File        string `json:"file"`
	StartLine   int64  `json:"start_line"`
	EndLine     int64  `json:"end_line"`
}

// SandboxReadLinesResponse returns the verified raw text lines and line range.
type SandboxReadLinesResponse struct {
	File      string `json:"file"`
	StartLine int64  `json:"start_line"`
	EndLine   int64  `json:"end_line"`
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

// SandboxImageImportResponse is returned by Worker after loading and smoke-testing an offline image archive.
type SandboxImageImportResponse struct {
	RepoTag       string `json:"repo_tag"`
	ImageID       string `json:"image_id"`
	Arch          string `json:"arch,omitempty"`
	SHA256        string `json:"sha256"`
	PythonVersion string `json:"python_version"`
	Skipped       bool   `json:"skipped,omitempty"`
}

// RemoteEvidenceRegisterRequest registers evidence directly from an unmaterialized Worker archive file.
type RemoteEvidenceRegisterRequest struct {
	JobID     string `json:"job_id"`
	RunID     string `json:"run_id"`
	File      string `json:"file"`
	StartLine int64  `json:"start_line"`
	EndLine   int64  `json:"end_line"`
	Excerpt   string `json:"excerpt"`
	Statement string `json:"statement"`
}
