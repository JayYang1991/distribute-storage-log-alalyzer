package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/sandbox"
	"dist-log-analyzer/internal/store"
)

const maxManagerSandboxImageUploadBytes = int64(2 << 30) // 2 GiB

func (s *Server) sandboxManager() *sandbox.Manager {
	s.sandboxMu.Lock()
	defer s.sandboxMu.Unlock()
	if s.sandboxMgr == nil {
		dataDir := ""
		if s.cfg != nil {
			dataDir = s.cfg.DataDir
		}
		s.sandboxMgr = sandbox.NewManager(sandbox.Config{
			DataDir:      dataDir,
			NodeName:     "manager_primary",
			DefaultImage: os.Getenv("DLA_SANDBOX_IMAGE"),
		})
	}
	return s.sandboxMgr
}

func (s *Server) sandboxImagesDir() string {
	dataDir := "./data"
	if s.cfg != nil && s.cfg.DataDir != "" {
		dataDir = s.cfg.DataDir
	}
	return filepath.Join(dataDir, "sandbox-images")
}

func (s *Server) sandboxImageFilePath(id string) string {
	return filepath.Join(s.sandboxImagesDir(), id+".tar.gz")
}

func isRemoteWorkerArchive(arc *model.LogArchive) bool {
	return arc != nil && arc.StorageNodeIP != "" && arc.StorageNodePort > 0 && arc.StorageNodeID != "manager_primary"
}

func (s *Server) forwardWorkerSandboxJSON(ctx context.Context, arc *model.LogArchive, path string, reqBody any, out any, timeout time.Duration) error {
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("http://%s:%d%s", arc.StorageNodeIP, arc.StorageNodePort, path)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.cfg != nil && s.cfg.ClusterToken != "" {
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("worker returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// cleanupRunSandbox best-effort removes the Docker sandbox container for a terminated run.
func (s *Server) cleanupRunSandbox(ctx context.Context, archiveID, jobID, runID string) {
	if runID == "" {
		return
	}
	if archiveID != "" && s.store != nil {
		if arc, err := s.store.GetArchive(archiveID); err == nil && isRemoteWorkerArchive(arc) {
			cleanCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_ = s.forwardWorkerSandboxJSON(cleanCtx, arc, "/api/worker/storage/sandbox/cleanup", model.SandboxCleanupRequest{
				JobID: jobID,
				RunID: runID,
			}, nil, 10*time.Second)
			return
		}
	}
	if s.sandboxMgr != nil {
		_ = s.sandboxMgr.Cleanup(ctx, runID)
	}
}

func (s *Server) handleSandboxImages(w http.ResponseWriter, r *http.Request) {
	user, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if user.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可管理沙箱镜像", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodGet:
		images, err := s.store.ListSandboxImages()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		nodes, _ := s.store.ListNodes()
		// Include manager_primary local Docker status for single-node / co-located archives
		localStatus := s.sandboxManager().Status(r.Context())
		nodeViews := make([]map[string]any, 0, len(nodes)+1)
		nodeViews = append(nodeViews, map[string]any{
			"id":             "manager_primary",
			"name":           "Manager (本机)",
			"role":           "manager",
			"status":         "online",
			"sandbox_status": localStatus,
		})
		for _, n := range nodes {
			if n.Role != "worker" {
				continue
			}
			nodeViews = append(nodeViews, map[string]any{
				"id":             n.ID,
				"name":           n.Name,
				"ip":             n.IP,
				"port":           n.Port,
				"role":           n.Role,
				"status":         n.Status,
				"sandbox_status": n.SandboxStatus,
			})
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"images": images,
			"nodes":  nodeViews,
		})
	case http.MethodPost:
		s.handleSandboxImageUpload(w, r, user.Username)
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleSandboxImageUpload(w http.ResponseWriter, r *http.Request, username string) {
	imgDir := s.sandboxImagesDir()
	if err := os.MkdirAll(imgDir, 0700); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, fmt.Sprintf("解析上传流失败: %v", err), http.StatusBadRequest)
		return
	}
	var filename string
	var tmpPath string
	var size int64
	var sha string
	found := false

	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			http.Error(w, fmt.Sprintf("读取上传分片失败: %v", err), http.StatusBadRequest)
			return
		}
		if part.FormName() != "file" {
			_ = part.Close()
			continue
		}
		filename = filepath.Base(part.FileName())
		lower := strings.ToLower(filename)
		if !strings.HasSuffix(lower, ".tar") && !strings.HasSuffix(lower, ".tar.gz") && !strings.HasSuffix(lower, ".tgz") {
			_ = part.Close()
			http.Error(w, "仅支持 docker save 导出的 .tar / .tar.gz / .tgz 镜像压缩包", http.StatusBadRequest)
			return
		}
		tmpFile, err := os.CreateTemp(imgDir, ".upload-*.tmp")
		if err != nil {
			_ = part.Close()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		tmpPath = tmpFile.Name()
		h := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(part, maxManagerSandboxImageUploadBytes+1))
		_ = part.Close()
		closeErr := tmpFile.Close()
		if copyErr != nil || closeErr != nil {
			_ = os.Remove(tmpPath)
			http.Error(w, fmt.Sprintf("保存镜像压缩包失败: %v", copyErr), http.StatusInternalServerError)
			return
		}
		if n > maxManagerSandboxImageUploadBytes {
			_ = os.Remove(tmpPath)
			http.Error(w, "沙箱镜像包超出 2 GiB 上限", http.StatusRequestEntityTooLarge)
			return
		}
		size = n
		sha = hex.EncodeToString(h.Sum(nil))
		found = true
		break
	}
	if !found {
		http.Error(w, "未找到上传文件字段 file", http.StatusBadRequest)
		return
	}

	meta, err := sandbox.InspectDockerImageArchive(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		http.Error(w, fmt.Sprintf("无效的 Docker 镜像压缩包: %v", err), http.StatusBadRequest)
		return
	}

	id := diagnosis.ID("sbimg-")
	finalPath := s.sandboxImageFilePath(id)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	existing, _ := s.store.ListSandboxImages()
	repoTag := meta.RepoTag
	if repoTag == "" {
		repoTag = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(filename, ".tar.gz"), ".tgz"), ".tar")
	}
	rec := &model.SandboxImageRecord{
		ID:           id,
		Filename:     filename,
		RepoTag:      repoTag,
		Arch:         meta.Arch,
		SizeBytes:    size,
		SHA256:       sha,
		IsDefault:    len(existing) == 0,
		UploadedBy:   username,
		UploadedAt:   time.Now().UTC(),
		NodeStatuses: make(map[string]model.SandboxImageNodeStatus),
	}
	if err := s.store.SaveSandboxImage(rec); err != nil {
		_ = os.Remove(finalPath)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.RecordAuditLog(r, &model.User{Username: username, Role: model.RoleAdmin}, "sandbox", "upload_image", id, rec.RepoTag, fmt.Sprintf("上传离线沙箱镜像 %s (%s, %d bytes)", rec.RepoTag, rec.Arch, rec.SizeBytes), "success", "", 0)

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(rec)
}

func (s *Server) handleSandboxImageItem(w http.ResponseWriter, r *http.Request) {
	user, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if user.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可管理沙箱镜像", http.StatusForbidden)
		return
	}

	trimmed := strings.TrimPrefix(r.URL.Path, "/api/sandbox/images/")
	parts := strings.Split(strings.Trim(trimmed, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	id := parts[0]

	if len(parts) == 1 && r.Method == http.MethodDelete {
		rec, err := s.store.GetSandboxImage(id)
		if err != nil {
			if errors.Is(err, store.ErrSandboxImageNotFound) {
				http.Error(w, "镜像不存在", http.StatusNotFound)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if s.sandboxMgr != nil && s.sandboxMgr.IsImageInUse(rec.RepoTag, "") {
			http.Error(w, "该镜像正在被活跃沙箱容器使用，禁止删除", http.StatusConflict)
			return
		}
		if err := s.store.DeleteSandboxImage(id); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = os.Remove(s.sandboxImageFilePath(id))
		s.RecordAuditLog(r, user, "sandbox", "delete_image", id, rec.RepoTag, fmt.Sprintf("删除离线沙箱镜像 %s", rec.RepoTag), "success", "", 0)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": id})
		return
	}

	if len(parts) == 2 && parts[1] == "set-default" && r.Method == http.MethodPost {
		rec, err := s.store.SetDefaultSandboxImage(id)
		if err != nil {
			if errors.Is(err, store.ErrSandboxImageNotFound) {
				http.Error(w, "镜像不存在", http.StatusNotFound)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if rec != nil {
			s.sandboxManager().SetDefaultImage(rec.RepoTag, "", rec.SHA256, rec.PythonVersion)
			s.RecordAuditLog(r, user, "sandbox", "set_default_image", id, rec.RepoTag, fmt.Sprintf("设置默认沙箱镜像为 %s", rec.RepoTag), "success", "", 0)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(rec)
		return
	}

	if len(parts) == 2 && parts[1] == "deploy" && r.Method == http.MethodPost {
		s.handleSandboxImageDeploy(w, r, id, user.Username)
		return
	}

	http.NotFound(w, r)
}

func (s *Server) handleSandboxImageDeploy(w http.ResponseWriter, r *http.Request, imageID, username string) {
	rec, err := s.store.GetSandboxImage(imageID)
	if err != nil {
		if errors.Is(err, store.ErrSandboxImageNotFound) {
			http.Error(w, "镜像不存在", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var req struct {
		NodeIDs []string `json:"node_ids"`
		All     bool     `json:"all"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)

	nodes, _ := s.store.ListNodes()
	nodeMap := make(map[string]*model.Node, len(nodes))
	for _, n := range nodes {
		nodeMap[n.ID] = n
	}

	var targets []string
	if req.All {
		targets = append(targets, "manager_primary")
		for _, n := range nodes {
			if n.Role == "worker" && n.Status == "online" {
				targets = append(targets, n.ID)
			}
		}
	} else {
		seen := make(map[string]bool)
		for _, nid := range req.NodeIDs {
			nid = strings.TrimSpace(nid)
			if nid != "" && !seen[nid] {
				seen[nid] = true
				targets = append(targets, nid)
			}
		}
	}
	if len(targets) == 0 {
		http.Error(w, "请选择至少一个目标节点", http.StatusBadRequest)
		return
	}

	// Pre-validate architecture compatibility synchronously for immediate feedback.
	var accepted []string
	rejected := make(map[string]string)
	for _, nid := range targets {
		if nid == "manager_primary" {
			st := s.sandboxManager().Status(r.Context())
			if rec.Arch != "" && st.Arch != "" && !strings.EqualFold(rec.Arch, st.Arch) {
				msg := fmt.Sprintf("架构不匹配: 镜像=%s, 节点=%s", rec.Arch, st.Arch)
				rejected[nid] = msg
				_ = s.store.UpdateSandboxImageNodeStatus(imageID, nid, model.SandboxImageNodeStatus{Status: "failed", Error: msg})
				continue
			}
			accepted = append(accepted, nid)
			_ = s.store.UpdateSandboxImageNodeStatus(imageID, nid, model.SandboxImageNodeStatus{Status: "pending"})
			continue
		}
		n, ok := nodeMap[nid]
		if !ok {
			rejected[nid] = "节点不存在"
			continue
		}
		if n.SandboxStatus != nil && rec.Arch != "" && n.SandboxStatus.Arch != "" && !strings.EqualFold(rec.Arch, n.SandboxStatus.Arch) {
			msg := fmt.Sprintf("架构不匹配: 镜像=%s, 节点=%s", rec.Arch, n.SandboxStatus.Arch)
			rejected[nid] = msg
			_ = s.store.UpdateSandboxImageNodeStatus(imageID, nid, model.SandboxImageNodeStatus{Status: "failed", Error: msg})
			continue
		}
		accepted = append(accepted, nid)
		_ = s.store.UpdateSandboxImageNodeStatus(imageID, nid, model.SandboxImageNodeStatus{Status: "pending"})
	}

	if len(accepted) > 0 {
		recSnap := *rec
		s.RecordAuditLog(r, &model.User{Username: username, Role: model.RoleAdmin}, "sandbox", "deploy_image", imageID, rec.RepoTag, fmt.Sprintf("下发沙箱镜像 %s 到 %d 个节点", rec.RepoTag, len(accepted)), "success", "", 0)
		model.SafeGo("sandbox_image_deploy", func() {
			s.deploySandboxImageAsync(recSnap, accepted, nodeMap)
		})
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"accepted": accepted,
		"rejected": rejected,
	})
}

func (s *Server) deploySandboxImageAsync(rec model.SandboxImageRecord, nodeIDs []string, nodeMap map[string]*model.Node) {
	archivePath := s.sandboxImageFilePath(rec.ID)
	sem := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for _, nid := range nodeIDs {
		wg.Add(1)
		sem <- struct{}{}
		go func(nodeID string) {
			defer wg.Done()
			defer func() { <-sem }()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()

			if nodeID == "manager_primary" {
				_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "loading"})
				resp, err := s.sandboxManager().ImportImage(ctx, archivePath, rec.SHA256)
				if err != nil {
					_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "failed", Error: err.Error()})
					return
				}
				_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{
					Status:        "ready",
					ImageID:       resp.ImageID,
					RepoTag:       resp.RepoTag,
					PythonVersion: resp.PythonVersion,
				})
				if rec.PythonVersion == "" && resp.PythonVersion != "" {
					if cur, err := s.store.GetSandboxImage(rec.ID); err == nil {
						cur.PythonVersion = resp.PythonVersion
						_ = s.store.SaveSandboxImage(cur)
					}
				}
				return
			}

			n, ok := nodeMap[nodeID]
			if !ok {
				_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "failed", Error: "node missing"})
				return
			}
			_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "uploading"})
			f, err := os.Open(archivePath)
			if err != nil {
				_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "failed", Error: err.Error()})
				return
			}
			defer f.Close()

			targetURL := fmt.Sprintf("http://%s:%d/api/worker/storage/sandbox/image/import", n.IP, n.Port)
			httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, f)
			if err != nil {
				_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "failed", Error: err.Error()})
				return
			}
			httpReq.Header.Set("Content-Type", "application/octet-stream")
			httpReq.Header.Set("X-Image-SHA256", rec.SHA256)
			if s.cfg != nil && s.cfg.ClusterToken != "" {
				httpReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			}
			client := &http.Client{Timeout: 10 * time.Minute}
			resp, err := client.Do(httpReq)
			if err != nil {
				_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "failed", Error: err.Error()})
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
				_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "failed", Error: strings.TrimSpace(string(body))})
				return
			}
			var importResp model.SandboxImageImportResponse
			if err := json.NewDecoder(resp.Body).Decode(&importResp); err != nil {
				_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{Status: "failed", Error: err.Error()})
				return
			}
			_ = s.store.UpdateSandboxImageNodeStatus(rec.ID, nodeID, model.SandboxImageNodeStatus{
				Status:        "ready",
				ImageID:       importResp.ImageID,
				RepoTag:       importResp.RepoTag,
				PythonVersion: importResp.PythonVersion,
			})
			if rec.PythonVersion == "" && importResp.PythonVersion != "" {
				if cur, err := s.store.GetSandboxImage(rec.ID); err == nil {
					cur.PythonVersion = importResp.PythonVersion
					_ = s.store.SaveSandboxImage(cur)
				}
			}
		}(nid)
	}
	wg.Wait()
}

func (s *Server) handleDiagnosisClientSandbox(w http.ResponseWriter, r *http.Request, parts []string, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost || len(parts) != 1 {
		http.NotFound(w, r)
		return
	}
	action := parts[0]
	switch action {
	case "push":
		s.handleClientSandboxPush(w, r, rt)
	case "exec":
		s.handleClientSandboxExec(w, r, rt)
	case "pull":
		s.handleClientSandboxPull(w, r, rt)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) resolveSandboxArchive(jobID, runID string, rt model.DiagnosisRuntime) (*model.DiagnosisJob, *model.DiagnosisRun, *model.LogArchive, *model.ComponentFileAccess, error) {
	j, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if _, err := s.diagnosisOwner(j); err != nil {
		return nil, nil, nil, nil, err
	}
	targetRun, err := s.validateActiveRun(j, runID, rt)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if j.ArchiveID == "" {
		return nil, nil, nil, nil, errors.New("diagnosis job has no associated archive")
	}
	arc, err := s.store.GetArchive(j.ArchiveID)
	if err != nil || arc == nil {
		return nil, nil, nil, nil, errors.New("archive not found")
	}
	var fa *model.ComponentFileAccess
	if iss := diagnosis.Issue(j, targetRun.IssueID); iss != nil && iss.Component != "" {
		for _, b := range j.Config.Bindings {
			if b.Component == iss.Component {
				fa = b.FileAccess
				break
			}
		}
	}
	return j, targetRun, arc, fa, nil
}

func (s *Server) renewSandboxRunLease(jobID, runID, logChunk string) {
	_ = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		for idx := range job.Runs {
			if job.Runs[idx].ID == runID && job.Runs[idx].Status == "running" {
				job.Runs[idx].LeaseUntil = time.Now().UTC().Add(3 * time.Minute)
				if logChunk != "" {
					job.Runs[idx].Output = appendBoundedLog(job.Runs[idx].Output, logChunk)
				}
				break
			}
		}
		return nil
	})
}

func appendBoundedLog(existing, chunk string) string {
	combined := existing + chunk
	const maxLog = 256 << 10
	if len(combined) > maxLog {
		return combined[len(combined)-maxLog:]
	}
	return combined
}

func (s *Server) handleClientSandboxPush(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	var req model.SandboxPushRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	_, _, arc, fa, err := s.resolveSandboxArchive(req.JobID, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	req.ExtractPath = arc.ExtractPath
	req.ArchiveID = arc.ID
	req.Username = arc.Username
	req.FileAccess = fa
	if req.Image == "" {
		if def, _ := s.store.GetDefaultSandboxImage(); def != nil {
			req.Image = def.RepoTag
		}
	}
	s.renewSandboxRunLease(req.JobID, req.RunID, "")

	var resp model.SandboxPushResponse
	if isRemoteWorkerArchive(arc) {
		if err := s.forwardWorkerSandboxJSON(r.Context(), arc, "/api/worker/storage/sandbox/push", req, &resp, 60*time.Second); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	} else {
		pRes, err := s.sandboxManager().Push(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp = *pRes
	}
	diagnosisJSON(w, http.StatusOK, resp)
}

func (s *Server) handleClientSandboxExec(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	var req model.SandboxExecRequest
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	_, _, arc, fa, err := s.resolveSandboxArchive(req.JobID, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	req.ExtractPath = arc.ExtractPath
	req.ArchiveID = arc.ID
	req.Username = arc.Username
	req.FileAccess = fa
	if req.Image == "" {
		if def, _ := s.store.GetDefaultSandboxImage(); def != nil {
			req.Image = def.RepoTag
		}
	}
	timeout := req.TimeoutSec
	if timeout <= 0 {
		timeout = sandbox.DefaultExecTimeoutSec
	}
	if timeout > sandbox.HardMaxExecTimeoutSec {
		timeout = sandbox.HardMaxExecTimeoutSec
	}
	req.TimeoutSec = timeout
	s.renewSandboxRunLease(req.JobID, req.RunID, "")

	var resp model.SandboxExecResponse
	if isRemoteWorkerArchive(arc) {
		if err := s.forwardWorkerSandboxJSON(r.Context(), arc, "/api/worker/storage/sandbox/exec", req, &resp, time.Duration(timeout+30)*time.Second); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	} else {
		eRes, err := s.sandboxManager().Exec(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp = *eRes
	}

	auditLine := fmt.Sprintf("[SANDBOX] node=%s exit=%d elapsed=%dms truncated=%t cmd=%q\n",
		resp.Node, resp.ExitCode, resp.ElapsedMs, resp.Truncated, req.Command)
	log.Printf("[Sandbox] job=%s run=%s %s", req.JobID, req.RunID, strings.TrimSpace(auditLine))
	s.renewSandboxRunLease(req.JobID, req.RunID, auditLine)
	diagnosisJSON(w, http.StatusOK, resp)
}

func (s *Server) handleClientSandboxPull(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	var req model.SandboxPullRequest
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	_, _, arc, _, err := s.resolveSandboxArchive(req.JobID, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	s.renewSandboxRunLease(req.JobID, req.RunID, "")

	var resp model.SandboxPullResponse
	if isRemoteWorkerArchive(arc) {
		if err := s.forwardWorkerSandboxJSON(r.Context(), arc, "/api/worker/storage/sandbox/pull", req, &resp, 60*time.Second); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
	} else {
		pRes, err := s.sandboxManager().Pull(r.Context(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp = *pRes
	}
	diagnosisJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRegisterRemoteEvidence(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	var req model.RemoteEvidenceRegisterRequest
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	if req.JobID == "" || req.RunID == "" || strings.TrimSpace(req.File) == "" {
		http.Error(w, "job_id, run_id, and file are required", http.StatusBadRequest)
		return
	}
	j, targetRun, arc, fa, err := s.resolveSandboxArchive(req.JobID, req.RunID, rt)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	cleanFile := strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(req.File), "\\", "/"), "./")
	cleanFile = strings.TrimPrefix(cleanFile, "/inputs/")
	cleanFile = strings.TrimPrefix(cleanFile, "inputs/")
	if fa != nil && !sandbox.IsFileAllowed(fa, cleanFile) {
		http.Error(w, fmt.Sprintf("file %q is outside component file_access policy", cleanFile), http.StatusForbidden)
		return
	}
	startLine := req.StartLine
	if startLine <= 0 {
		startLine = 1
	}
	endLine := req.EndLine
	if endLine < startLine {
		endLine = startLine
	}

	var linesResp model.SandboxReadLinesResponse
	if isRemoteWorkerArchive(arc) {
		err = s.forwardWorkerSandboxJSON(r.Context(), arc, "/api/worker/storage/sandbox/read-lines", model.SandboxReadLinesRequest{
			ExtractPath: arc.ExtractPath,
			File:        cleanFile,
			StartLine:   startLine,
			EndLine:     endLine,
		}, &linesResp, 30*time.Second)
	} else {
		var localResp *model.SandboxReadLinesResponse
		localResp, err = s.sandboxManager().ReadLines(arc.ExtractPath, cleanFile, startLine, endLine)
		if err == nil && localResp != nil {
			linesResp = *localResp
		}
	}
	if err != nil {
		http.Error(w, fmt.Sprintf("failed reading remote log lines: %v", err), http.StatusBadRequest)
		return
	}
	if !matchesEvidenceExcerpt(linesResp.Content, req.Excerpt) {
		http.Error(w, "evidence excerpt does not match authoritative log content", http.StatusBadRequest)
		return
	}

	sum := sha256.Sum256([]byte(linesResp.Content))
	ev := model.DiagnosisEvidence{
		ID:        diagnosis.ID("ev-"),
		IssueID:   targetRun.IssueID,
		File:      cleanFile,
		LineStart: linesResp.StartLine,
		LineEnd:   linesResp.EndLine,
		Content:   linesResp.Content,
		SHA256:    hex.EncodeToString(sum[:]),
		Verified:  true,
		CreatedAt: time.Now().UTC(),
	}
	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		if _, e := s.validateActiveRun(job, req.RunID, rt); e != nil {
			return e
		}
		if dup := findDuplicateEvidence(job.Evidence, ev); dup != nil {
			ev = *dup
			return nil
		}
		if len(job.Evidence) >= job.Config.GetMaxEvidencePerJob() {
			return evidenceQuotaExhaustedErr(len(job.Evidence), job.Config.GetMaxEvidencePerJob())
		}
		job.Evidence = append(job.Evidence, ev)
		return nil
	})
	if err != nil {
		diagnosisError(w, err)
		return
	}
	diagnosisJSON(w, http.StatusOK, ev)
}
