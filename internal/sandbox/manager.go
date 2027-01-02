package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

const (
	DefaultMaxContainers    = 4
	DefaultIdleTTL          = 45 * time.Minute
	DefaultMaxWorkspaceSize = int64(1 << 30) // 1 GiB
	DefaultMaxPushBytes     = int64(2 << 20) // 2 MiB
	DefaultMaxPullBytes     = int64(1 << 20) // 1 MiB
	HardMaxPullBytes        = int64(4 << 20) // 4 MiB
	DefaultExecTimeoutSec   = 120
	HardMaxExecTimeoutSec   = 600
	DefaultMaxOutputBytes   = 64 << 10 // 64 KiB
	HardMaxOutputBytes      = 256 << 10
	HardMaxReadLines        = 100
	HardMaxReadLineBytes    = 64 << 10
)

var safeContainerIDRe = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

// CommandRunner abstracts docker CLI execution so unit tests run deterministically without a daemon.
type CommandRunner interface {
	Run(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) error
}

type osCommandRunner struct{}

func (osCommandRunner) Run(ctx context.Context, name string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

// Config configures the host-level Docker sandbox manager.
type Config struct {
	StateDir          string
	DataDir           string
	NodeName          string
	DefaultImage      string
	DockerBin         string
	MaxContainers     int
	IdleTTL           time.Duration
	MaxWorkspaceBytes int64
	MaxPushBytes      int64
	MaxPullBytes      int64
	MaxExecTimeoutSec int
	MaxOutputBytes    int
	Runner            CommandRunner
}

type runState struct {
	RunID         string
	JobID         string
	ContainerName string
	Image         string
	RunDir        string
	WorkspaceDir  string
	OutputsDir    string
	ViewDir       string
	InputsSource  string
	Created       bool
	LastUsed      time.Time
}

type persistedDefaultImage struct {
	RepoTag       string    `json:"repo_tag"`
	ImageID       string    `json:"image_id"`
	SHA256        string    `json:"sha256"`
	Arch          string    `json:"arch"`
	PythonVersion string    `json:"python_version"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Manager manages ephemeral, network-isolated Docker containers for log analysis.
type Manager struct {
	cfg    Config
	runner CommandRunner

	mu       sync.Mutex
	runs     map[string]*runState
	defImage persistedDefaultImage
}

func NewManager(cfg Config) *Manager {
	if cfg.DockerBin == "" {
		cfg.DockerBin = "docker"
	}
	if cfg.StateDir == "" {
		base := cfg.DataDir
		if base == "" {
			base = "./data"
		}
		cfg.StateDir = filepath.Join(base, "sandbox-runtime")
	}
	if cfg.MaxContainers <= 0 {
		cfg.MaxContainers = DefaultMaxContainers
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = DefaultIdleTTL
	}
	if cfg.MaxWorkspaceBytes <= 0 {
		cfg.MaxWorkspaceBytes = DefaultMaxWorkspaceSize
	}
	if cfg.MaxPushBytes <= 0 {
		cfg.MaxPushBytes = DefaultMaxPushBytes
	}
	if cfg.MaxPullBytes <= 0 {
		cfg.MaxPullBytes = DefaultMaxPullBytes
	}
	if cfg.MaxExecTimeoutSec <= 0 {
		cfg.MaxExecTimeoutSec = DefaultExecTimeoutSec
	}
	if cfg.MaxOutputBytes <= 0 {
		cfg.MaxOutputBytes = DefaultMaxOutputBytes
	}
	runner := cfg.Runner
	if runner == nil {
		runner = osCommandRunner{}
	}
	m := &Manager{
		cfg:    cfg,
		runner: runner,
		runs:   make(map[string]*runState),
	}
	m.loadPersistedDefaultImage()
	return m
}

func (m *Manager) defaultImageMetaPath() string {
	return filepath.Join(m.cfg.StateDir, "default-image.json")
}

func (m *Manager) loadPersistedDefaultImage() {
	data, err := os.ReadFile(m.defaultImageMetaPath())
	if err != nil {
		return
	}
	var p persistedDefaultImage
	if json.Unmarshal(data, &p) == nil {
		m.defImage = p
	}
}

func (m *Manager) savePersistedDefaultImageLocked() {
	_ = os.MkdirAll(m.cfg.StateDir, 0700)
	raw, err := json.MarshalIndent(m.defImage, "", "  ")
	if err != nil {
		return
	}
	tmp := m.defaultImageMetaPath() + ".tmp"
	if os.WriteFile(tmp, raw, 0600) == nil {
		_ = os.Rename(tmp, m.defaultImageMetaPath())
	}
}

func hashKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func containerNameForRun(jobID, runID string) string {
	j := safeContainerIDRe.ReplaceAllString(hashKey(jobID), "")
	r := safeContainerIDRe.ReplaceAllString(hashKey(runID), "")
	return fmt.Sprintf("dla-sb-%s-%s", j[:8], r[:10])
}

// BuildDockerRunArgs constructs hardened, network-isolated Docker arguments.
func BuildDockerRunArgs(name, jobID, runID, inputsDir, workspaceDir, outputsDir, image string) []string {
	return []string{
		"run", "-d",
		"--name", name,
		"--label", "dla.managed=true",
		"--label", "dla.job_id=" + jobID,
		"--label", "dla.run_id=" + runID,
		"--network=none",
		"--read-only",
		"--user", "65534:65534",
		"--cap-drop=ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", "128",
		"--memory", "1g",
		"--memory-swap", "1g",
		"--cpus", "2.0",
		"--blkio-weight", "100",
		"--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=512m",
		"-e", "HOME=/workspace",
		"-e", "PYTHONDONTWRITEBYTECODE=1",
		"-e", "PYTHONUNBUFFERED=1",
		"-w", "/workspace",
		"--mount", fmt.Sprintf("type=bind,source=%s,target=/inputs,readonly", inputsDir),
		"--mount", fmt.Sprintf("type=bind,source=%s,target=/workspace", workspaceDir),
		"--mount", fmt.Sprintf("type=bind,source=%s,target=/outputs", outputsDir),
		image,
		"sleep", "infinity",
	}
}

// Status probes Docker availability, host architecture, and configured/loaded default image.
func (m *Manager) Status(ctx context.Context) model.SandboxStatus {
	st := model.SandboxStatus{
		Arch:      NormalizeArch(runtime.GOARCH),
		UpdatedAt: time.Now().UTC(),
	}

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out, errBuf bytes.Buffer
	if err := m.runner.Run(probeCtx, m.cfg.DockerBin, []string{"info", "--format", "{{.Architecture}}"}, nil, &out, &errBuf); err != nil {
		st.DockerAvailable = false
		msg := strings.TrimSpace(errBuf.String())
		if msg == "" {
			msg = err.Error()
		}
		st.Error = truncateString(msg, 300)
		return st
	}
	st.DockerAvailable = true
	if arch := NormalizeArch(out.String()); arch != "" {
		st.Arch = arch
	}

	m.mu.Lock()
	active := 0
	for _, rs := range m.runs {
		if rs.Created {
			active++
		}
	}
	st.ActiveContainers = active
	def := m.defImage
	img := def.RepoTag
	if img == "" {
		img = m.cfg.DefaultImage
	}
	m.mu.Unlock()

	st.DefaultImage = img
	st.ImageID = def.ImageID
	st.ImageSHA256 = def.SHA256
	st.PythonVersion = def.PythonVersion
	return st
}

// SetDefaultImage overrides the active default image tag used for new runs.
func (m *Manager) SetDefaultImage(repoTag, imageID, sha256Hex, pythonVersion string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.defImage = persistedDefaultImage{
		RepoTag:       strings.TrimSpace(repoTag),
		ImageID:       strings.TrimSpace(imageID),
		SHA256:        strings.TrimSpace(sha256Hex),
		Arch:          NormalizeArch(runtime.GOARCH),
		PythonVersion: strings.TrimSpace(pythonVersion),
		UpdatedAt:     time.Now().UTC(),
	}
	m.savePersistedDefaultImageLocked()
}

// IsImageInUse reports whether any tracked active container uses the given repo tag or image ID.
func (m *Manager) IsImageInUse(repoTag, imageID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rs := range m.runs {
		if !rs.Created {
			continue
		}
		if repoTag != "" && rs.Image == repoTag {
			return true
		}
		if imageID != "" && rs.Image == imageID {
			return true
		}
	}
	return false
}

// ImportImage validates a docker save archive, loads it into Docker, and smoke-tests python3 under sandbox flags.
func (m *Manager) ImportImage(ctx context.Context, archivePath, expectedSHA256 string) (*model.SandboxImageImportResponse, error) {
	meta, err := InspectDockerImageArchive(archivePath)
	if err != nil {
		return nil, err
	}
	actualSHA, err := fileSHA256(archivePath)
	if err != nil {
		return nil, err
	}
	if expectedSHA256 != "" && !strings.EqualFold(actualSHA, expectedSHA256) {
		return nil, fmt.Errorf("sha256 mismatch: expected %s, got %s", expectedSHA256, actualSHA)
	}

	m.mu.Lock()
	alreadyLoaded := m.defImage.SHA256 != "" && strings.EqualFold(m.defImage.SHA256, actualSHA) && m.defImage.ImageID != ""
	cached := m.defImage
	m.mu.Unlock()

	if alreadyLoaded {
		// Verify image still exists in docker and python3 runs cleanly.
		if pyVer, verifyErr := m.smokeTestImage(ctx, cached.RepoTag); verifyErr == nil {
			return &model.SandboxImageImportResponse{
				RepoTag:       cached.RepoTag,
				ImageID:       cached.ImageID,
				Arch:          cached.Arch,
				SHA256:        actualSHA,
				PythonVersion: pyVer,
				Skipped:       true,
			}, nil
		}
	}

	var loadOut, loadErr bytes.Buffer
	if err := m.runner.Run(ctx, m.cfg.DockerBin, []string{"load", "-i", archivePath}, nil, &loadOut, &loadErr); err != nil {
		detail := strings.TrimSpace(loadErr.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("docker load failed: %s", truncateString(detail, 500))
	}

	repoTag := meta.RepoTag
	if repoTag == "" {
		repoTag = parseLoadedImageRef(loadOut.String())
	}
	if repoTag == "" {
		return nil, errors.New("docker load succeeded but could not determine loaded image tag or ID")
	}

	imageID := repoTag
	var inspOut, inspErr bytes.Buffer
	if err := m.runner.Run(ctx, m.cfg.DockerBin, []string{"image", "inspect", "--format", "{{.Id}}", repoTag}, nil, &inspOut, &inspErr); err == nil {
		if id := strings.TrimSpace(inspOut.String()); id != "" {
			imageID = id
		}
	}

	pyVer, err := m.smokeTestImage(ctx, repoTag)
	if err != nil {
		return nil, fmt.Errorf("sandbox image smoke test failed (python3 required under --network=none --read-only --user 65534:65534): %w", err)
	}

	arch := meta.Arch
	if arch == "" {
		arch = NormalizeArch(runtime.GOARCH)
	}

	m.mu.Lock()
	m.defImage = persistedDefaultImage{
		RepoTag:       repoTag,
		ImageID:       imageID,
		SHA256:        actualSHA,
		Arch:          arch,
		PythonVersion: pyVer,
		UpdatedAt:     time.Now().UTC(),
	}
	m.savePersistedDefaultImageLocked()
	m.mu.Unlock()

	return &model.SandboxImageImportResponse{
		RepoTag:       repoTag,
		ImageID:       imageID,
		Arch:          arch,
		SHA256:        actualSHA,
		PythonVersion: pyVer,
	}, nil
}

func (m *Manager) smokeTestImage(ctx context.Context, image string) (string, error) {
	smokeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var out, errBuf bytes.Buffer
	args := []string{
		"run", "--rm",
		"--network=none",
		"--read-only",
		"--user", "65534:65534",
		"--cap-drop=ALL",
		"--security-opt", "no-new-privileges",
		image,
		"python3", "-c", "import sys; print(sys.version.split()[0])",
	}
	if err := m.runner.Run(smokeCtx, m.cfg.DockerBin, args, nil, &out, &errBuf); err != nil {
		detail := strings.TrimSpace(errBuf.String())
		if detail == "" {
			detail = err.Error()
		}
		return "", errors.New(truncateString(detail, 300))
	}
	ver := strings.TrimSpace(out.String())
	if ver == "" {
		return "", errors.New("python3 returned empty version")
	}
	return ver, nil
}

func parseLoadedImageRef(output string) string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"Loaded image:", "Loaded image ID:"} {
			if strings.HasPrefix(line, prefix) {
				if ref := strings.TrimSpace(strings.TrimPrefix(line, prefix)); ref != "" {
					return ref
				}
			}
		}
	}
	return ""
}

func (m *Manager) resolveImage(requested string) (string, error) {
	if s := strings.TrimSpace(requested); s != "" {
		return s, nil
	}
	m.mu.Lock()
	img := m.defImage.RepoTag
	if img == "" {
		img = m.cfg.DefaultImage
	}
	m.mu.Unlock()
	if img == "" {
		return "", errors.New("no sandbox Docker image configured or imported on this node")
	}
	return img, nil
}

func (m *Manager) validateExtractDir(extractPath string) (string, error) {
	if strings.TrimSpace(extractPath) == "" {
		return "", errors.New("extract_path is required")
	}
	dataDir := m.cfg.DataDir
	if dataDir == "" {
		dataDir = "./data"
	}
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		absData = filepath.Clean(dataDir)
	}
	if realData, err := filepath.EvalSymlinks(absData); err == nil {
		absData = realData
	}
	absExtract, err := filepath.Abs(extractPath)
	if err != nil {
		absExtract = filepath.Clean(extractPath)
	}
	realExtract, err := filepath.EvalSymlinks(absExtract)
	if err != nil {
		return "", fmt.Errorf("extract_path does not exist: %w", err)
	}
	if !model.IsSafeSubpath(absData, realExtract) {
		return "", fmt.Errorf("extract_path (%s) must reside within data dir (%s)", extractPath, dataDir)
	}
	info, err := os.Stat(realExtract)
	if err != nil || !info.IsDir() {
		return "", errors.New("extract_path is not a directory")
	}
	return realExtract, nil
}

func (m *Manager) ensureRunStateLocked(jobID, runID string) (*runState, error) {
	if strings.TrimSpace(runID) == "" {
		return nil, errors.New("run_id is required")
	}
	if rs, ok := m.runs[runID]; ok {
		rs.LastUsed = time.Now().UTC()
		return rs, nil
	}
	if len(m.runs) >= m.cfg.MaxContainers {
		return nil, fmt.Errorf("sandbox concurrency limit reached (%d/%d)", len(m.runs), m.cfg.MaxContainers)
	}
	runDir := filepath.Join(m.cfg.StateDir, "runs", hashKey(runID))
	wsDir := filepath.Join(runDir, "workspace")
	outDir := filepath.Join(runDir, "outputs")
	for _, d := range []string{wsDir, outDir} {
		if err := os.MkdirAll(d, 0777); err != nil {
			return nil, err
		}
		_ = os.Chmod(d, 0777) // allow non-root 65534:65534 inside container to write scripts/outputs
	}
	rs := &runState{
		RunID:         runID,
		JobID:         jobID,
		ContainerName: containerNameForRun(jobID, runID),
		RunDir:        runDir,
		WorkspaceDir:  wsDir,
		OutputsDir:    outDir,
		LastUsed:      time.Now().UTC(),
	}
	m.runs[runID] = rs
	return rs, nil
}

func sanitizeRelativePath(rel string) (string, error) {
	raw := strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	if raw == "" {
		return "", errors.New("relative path is required")
	}
	if strings.HasPrefix(raw, "/") {
		return "", errors.New("absolute paths are not allowed")
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", errors.New("path traversal (..) is not allowed")
		}
		if seg == ".git" {
			return "", errors.New("syncing .git directory is forbidden")
		}
	}
	clean := filepath.Clean(filepath.FromSlash(raw))
	if clean == "." || strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
		return "", errors.New("invalid relative path")
	}
	return clean, nil
}

// Push writes a small analysis script into the run's persistent /workspace directory.
func (m *Manager) Push(ctx context.Context, req model.SandboxPushRequest) (*model.SandboxPushResponse, error) {
	if int64(len(req.Content)) > m.cfg.MaxPushBytes {
		return nil, fmt.Errorf("pushed file exceeds limit (%d > %d bytes)", len(req.Content), m.cfg.MaxPushBytes)
	}
	cleanDest, err := sanitizeRelativePath(req.Dest)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	rs, err := m.ensureRunStateLocked(req.JobID, req.RunID)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}

	if used := dirSize(rs.WorkspaceDir) + dirSize(rs.OutputsDir); used+int64(len(req.Content)) > m.cfg.MaxWorkspaceBytes {
		return nil, fmt.Errorf("sandbox workspace quota exceeded (%d bytes limit)", m.cfg.MaxWorkspaceBytes)
	}

	target := filepath.Join(rs.WorkspaceDir, cleanDest)
	if !model.IsSafeSubpath(rs.WorkspaceDir, target) {
		return nil, errors.New("destination escapes workspace")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0777); err != nil {
		return nil, err
	}
	mode := fs.FileMode(0644)
	if req.Mode != 0 {
		mode = fs.FileMode(req.Mode) & 0755
		if mode == 0 {
			mode = 0644
		}
	}
	if err := os.WriteFile(target, req.Content, mode); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(req.Content)
	return &model.SandboxPushResponse{
		Path:      filepath.ToSlash(cleanDest),
		SizeBytes: int64(len(req.Content)),
		SHA256:    hex.EncodeToString(sum[:]),
	}, nil
}

func ensureWorldReadableTree(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		perm := info.Mode().Perm()
		if d.IsDir() {
			if perm&0555 != 0555 {
				_ = os.Chmod(p, perm|0555)
			}
		} else if info.Mode().IsRegular() {
			if perm&0444 != 0444 {
				_ = os.Chmod(p, perm|0444)
			}
		}
		return nil
	})
}

func ensureDirTraversable(dir string) {
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		if perm := info.Mode().Perm(); perm&0555 != 0555 {
			_ = os.Chmod(dir, perm|0555)
		}
	}
}

func ensureFileWorldReadable(path string) {
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		if perm := info.Mode().Perm(); perm&0444 != 0444 {
			_ = os.Chmod(path, perm|0444)
		}
	}
}

// prepareInputsMount returns the directory path to bind-mount read-only as /inputs.
// When FileAccess is empty/nil, it mounts the full extractDir directly (zero overhead).
// When FileAccess rules are configured, it builds a hard-linked read-only view containing only allowed files.
func prepareInputsMount(extractDir, runDir string, fa *model.ComponentFileAccess) (mountDir, viewDir string, err error) {
	if fa == nil || (len(fa.Include) == 0 && len(fa.Exclude) == 0) {
		ensureWorldReadableTree(extractDir)
		return extractDir, "", nil
	}
	viewDir = filepath.Join(runDir, "inputs-view")
	_ = os.RemoveAll(viewDir)
	if err := os.MkdirAll(viewDir, 0755); err != nil {
		return "", "", err
	}
	ensureDirTraversable(viewDir)
	err = filepath.WalkDir(extractDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, e := filepath.Rel(extractDir, p)
		if e != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if model.IsInternalIndexFile(relSlash) {
			return nil
		}
		if !model.IsChatContextPath(relSlash) && !isFileAllowedByAccess(fa, relSlash) {
			return nil
		}
		dst := filepath.Join(viewDir, rel)
		parent := filepath.Dir(dst)
		if err := os.MkdirAll(parent, 0755); err != nil {
			return err
		}
		for cur := parent; strings.HasPrefix(cur, viewDir); cur = filepath.Dir(cur) {
			ensureDirTraversable(cur)
			if cur == viewDir {
				break
			}
		}
		if linkErr := os.Link(p, dst); linkErr != nil {
			// Fallback copy only when cross-device linking is not possible.
			if err := copyFile(p, dst); err != nil {
				return err
			}
		}
		ensureFileWorldReadable(dst)
		return nil
	})
	if err != nil {
		_ = os.RemoveAll(viewDir)
		return "", "", err
	}
	return viewDir, viewDir, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0444)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	clErr := out.Close()
	if cpErr != nil {
		return cpErr
	}
	return clErr
}

// Exec lazily creates the run's isolated Docker container and executes req.Command inside it.
func (m *Manager) Exec(ctx context.Context, req model.SandboxExecRequest) (*model.SandboxExecResponse, error) {
	if strings.TrimSpace(req.Command) == "" {
		return nil, errors.New("command is required")
	}
	extractDir, err := m.validateExtractDir(req.ExtractPath)
	if err != nil {
		return nil, err
	}
	image, err := m.resolveImage(req.Image)
	if err != nil {
		return nil, err
	}

	timeoutSec := req.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = m.cfg.MaxExecTimeoutSec
	}
	if timeoutSec > HardMaxExecTimeoutSec {
		timeoutSec = HardMaxExecTimeoutSec
	}
	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = m.cfg.MaxOutputBytes
	}
	if maxBytes > HardMaxOutputBytes {
		maxBytes = HardMaxOutputBytes
	}

	m.mu.Lock()
	rs, err := m.ensureRunStateLocked(req.JobID, req.RunID)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if used := dirSize(rs.WorkspaceDir) + dirSize(rs.OutputsDir); used > m.cfg.MaxWorkspaceBytes {
		m.mu.Unlock()
		return nil, fmt.Errorf("sandbox workspace quota exceeded (%d bytes limit); clean /outputs before running more commands", m.cfg.MaxWorkspaceBytes)
	}
	needCreate := !rs.Created
	cname := rs.ContainerName
	wsDir := rs.WorkspaceDir
	outDir := rs.OutputsDir
	runDir := rs.RunDir
	m.mu.Unlock()

	if needCreate {
		inputsMount, viewDir, err := prepareInputsMount(extractDir, runDir, req.FileAccess)
		if err != nil {
			return nil, fmt.Errorf("prepare inputs mount failed: %w", err)
		}
		var createOut, createErr bytes.Buffer
		runArgs := BuildDockerRunArgs(cname, req.JobID, req.RunID, inputsMount, wsDir, outDir, image)
		createCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = m.runner.Run(createCtx, m.cfg.DockerBin, runArgs, nil, &createOut, &createErr)
		cancel()
		if err != nil {
			if viewDir != "" {
				_ = os.RemoveAll(viewDir)
			}
			detail := strings.TrimSpace(createErr.String())
			if detail == "" {
				detail = err.Error()
			}
			return nil, fmt.Errorf("failed starting sandbox container: %s", truncateString(detail, 500))
		}
		m.mu.Lock()
		rs.Created = true
		rs.Image = image
		rs.ViewDir = viewDir
		rs.InputsSource = extractDir
		rs.LastUsed = time.Now().UTC()
		m.mu.Unlock()
	}

	workDir := "/workspace"
	if strings.TrimSpace(req.WorkDir) != "" {
		cleanWD, err := sanitizeRelativePath(req.WorkDir)
		if err != nil {
			return nil, fmt.Errorf("invalid work_dir: %w", err)
		}
		workDir = "/workspace/" + filepath.ToSlash(cleanWD)
	}

	execCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec+10)*time.Second)
	defer cancel()

	stdoutBuf := &cappedBuffer{limit: maxBytes}
	stderrBuf := &cappedBuffer{limit: maxBytes}
	execArgs := []string{
		"exec", "-w", workDir, cname,
		"timeout", "--kill-after=5s", fmt.Sprintf("%ds", timeoutSec),
		"sh", "-c", req.Command,
	}

	started := time.Now()
	runErr := m.runner.Run(execCtx, m.cfg.DockerBin, execArgs, nil, stdoutBuf, stderrBuf)
	elapsed := time.Since(started)

	m.mu.Lock()
	rs.LastUsed = time.Now().UTC()
	imgUsed := rs.Image
	m.mu.Unlock()

	resp := &model.SandboxExecResponse{
		Node:      m.cfg.NodeName,
		Stdout:    stdoutBuf.buf.String(),
		Stderr:    stderrBuf.buf.String(),
		Truncated: stdoutBuf.truncated || stderrBuf.truncated,
		TotalOut:  stdoutBuf.total,
		TotalErr:  stderrBuf.total,
		ElapsedMs: elapsed.Milliseconds(),
		Image:     imgUsed,
	}
	if runErr != nil {
		if errors.Is(execCtx.Err(), context.DeadlineExceeded) {
			resp.TimedOut = true
			resp.ExitCode = 124
		} else {
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) {
				resp.ExitCode = exitErr.ExitCode()
				if resp.ExitCode == 124 || resp.ExitCode == 137 {
					resp.TimedOut = true
				}
			} else {
				return nil, runErr
			}
		}
	}
	return resp, nil
}

// Pull returns a bounded artifact file strictly from /outputs inside the run's sandbox.
// Accessing /inputs or traversing outside /outputs is strictly forbidden.
func (m *Manager) Pull(_ context.Context, req model.SandboxPullRequest) (*model.SandboxPullResponse, error) {
	rawPath := strings.TrimSpace(strings.ReplaceAll(req.Path, "\\", "/"))
	if strings.HasPrefix(rawPath, "/inputs") || strings.HasPrefix(rawPath, "inputs/") || rawPath == "inputs" {
		return nil, errors.New("pulling raw logs from /inputs is forbidden")
	}
	rawPath = strings.TrimPrefix(rawPath, "/outputs/")
	rawPath = strings.TrimPrefix(rawPath, "outputs/")
	cleanRel, err := sanitizeRelativePath(rawPath)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	rs, ok := m.runs[req.RunID]
	var outDir string
	if ok {
		outDir = rs.OutputsDir
		rs.LastUsed = time.Now().UTC()
	}
	m.mu.Unlock()
	if !ok {
		return nil, errors.New("sandbox run not found")
	}

	target := filepath.Join(outDir, cleanRel)
	realOut, err := filepath.EvalSymlinks(outDir)
	if err != nil {
		return nil, err
	}
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return nil, fmt.Errorf("artifact not found: %s", cleanRel)
	}
	if !model.IsSafeSubpath(realOut, realTarget) {
		return nil, errors.New("artifact path escapes /outputs")
	}
	info, err := os.Stat(realTarget)
	if err != nil || info.IsDir() {
		return nil, errors.New("artifact must be a regular file")
	}
	limit := req.MaxBytes
	if limit <= 0 || limit > m.cfg.MaxPullBytes {
		limit = m.cfg.MaxPullBytes
	}
	if limit > HardMaxPullBytes {
		limit = HardMaxPullBytes
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("artifact exceeds pull limit (%d > %d bytes)", info.Size(), limit)
	}
	content, err := os.ReadFile(realTarget)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(content)
	return &model.SandboxPullResponse{
		Path:      filepath.ToSlash(cleanRel),
		SizeBytes: int64(len(content)),
		SHA256:    hex.EncodeToString(sum[:]),
		Content:   content,
	}, nil
}

// Cleanup stops/removes the run's container and deletes workspace, outputs, and view directories.
func (m *Manager) Cleanup(ctx context.Context, runID string) error {
	m.mu.Lock()
	rs, ok := m.runs[runID]
	if ok {
		delete(m.runs, runID)
	}
	m.mu.Unlock()

	if !ok {
		return nil
	}
	if rs.Created && rs.ContainerName != "" {
		rmCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_ = m.runner.Run(rmCtx, m.cfg.DockerBin, []string{"rm", "-f", rs.ContainerName}, nil, io.Discard, io.Discard)
		cancel()
	}
	if rs.ViewDir != "" {
		_ = os.RemoveAll(rs.ViewDir)
	}
	if rs.RunDir != "" {
		_ = os.RemoveAll(rs.RunDir)
	}
	return nil
}

// ReapIdle cleans up containers that have been idle longer than IdleTTL.
func (m *Manager) ReapIdle(ctx context.Context) int {
	now := time.Now().UTC()
	var expired []string
	m.mu.Lock()
	for id, rs := range m.runs {
		if now.Sub(rs.LastUsed) > m.cfg.IdleTTL {
			expired = append(expired, id)
		}
	}
	m.mu.Unlock()

	reaped := 0
	for _, id := range expired {
		if err := m.Cleanup(ctx, id); err == nil {
			reaped++
		}
	}
	return reaped
}

// ReadLines reads 1-based physical lines from a file inside extractPath for remote evidence verification.
func (m *Manager) ReadLines(extractPath, relFile string, startLine, endLine int64) (*model.SandboxReadLinesResponse, error) {
	extractDir, err := m.validateExtractDir(extractPath)
	if err != nil {
		return nil, err
	}
	cleanRel, err := sanitizeRelativePath(relFile)
	if err != nil {
		return nil, err
	}
	target := filepath.Join(extractDir, cleanRel)
	realTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return nil, fmt.Errorf("file not found: %s", relFile)
	}
	if !model.IsSafeSubpath(extractDir, realTarget) {
		return nil, errors.New("file path escapes archive directory")
	}
	if startLine <= 0 {
		startLine = 1
	}
	if endLine < startLine {
		endLine = startLine
	}
	if endLine-startLine+1 > HardMaxReadLines {
		endLine = startLine + HardMaxReadLines - 1
	}

	f, err := os.Open(realTarget)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var lineNo int64
	var b strings.Builder
	truncated := false
	actualEnd := startLine - 1
	for scanner.Scan() {
		lineNo++
		if lineNo < startLine {
			continue
		}
		if lineNo > endLine {
			break
		}
		line := scanner.Text()
		if b.Len()+len(line)+1 > HardMaxReadLineBytes {
			truncated = true
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
		actualEnd = lineNo
	}
	if actualEnd < startLine {
		actualEnd = startLine
	}
	return &model.SandboxReadLinesResponse{
		File:      filepath.ToSlash(cleanRel),
		StartLine: startLine,
		EndLine:   actualEnd,
		Content:   b.String(),
		Truncated: truncated,
	}, nil
}

type cappedBuffer struct {
	buf       bytes.Buffer
	limit     int
	total     int64
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.total += int64(len(p))
	rem := c.limit - c.buf.Len()
	if rem <= 0 {
		c.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = c.buf.Write(p[:rem])
		c.truncated = true
		return len(p), nil
	}
	_, _ = c.buf.Write(p)
	return len(p), nil
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func truncateString(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "..."
}
