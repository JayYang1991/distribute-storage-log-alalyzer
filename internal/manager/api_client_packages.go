package manager

import (
	"dist-log-analyzer/internal/clientupdate"
	"dist-log-analyzer/internal/fsutil"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type ClientPackageItem struct {
	Version      string `json:"version,omitempty"`
	AutoUpgrade  bool   `json:"auto_upgrade"`
	Target       string `json:"target"`
	PlatformName string `json:"platform_name"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Filename     string `json:"filename"`
	Size         int64  `json:"size"`
	SizeHuman    string `json:"size_human"`
	Available    bool   `json:"available"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

func (s *Server) clientPackagesStandardTargets() []ClientPackageItem {
	return []ClientPackageItem{
		{
			Target:       "windows-amd64",
			PlatformName: "Windows 64位 (x86_64)",
			OS:           "windows",
			Arch:         "amd64",
			Filename:     "agent-cli-windows-amd64.zip",
		},
		{
			Target:       "linux-amd64",
			PlatformName: "Linux 64位 (x86_64)",
			OS:           "linux",
			Arch:         "amd64",
			Filename:     "agent-cli-linux-amd64.tar.gz",
		},
		{
			Target:       "linux-arm64",
			PlatformName: "Linux ARM64 (aarch64)",
			OS:           "linux",
			Arch:         "arm64",
			Filename:     "agent-cli-linux-arm64.tar.gz",
		},
		{
			Target:       "windows-arm64",
			PlatformName: "Windows ARM64",
			OS:           "windows",
			Arch:         "arm64",
			Filename:     "agent-cli-windows-arm64.zip",
		},
	}
}

func (s *Server) getPrimaryClientPackagesDir() string {
	dataDir := "./data"
	if s.cfg != nil && s.cfg.DataDir != "" {
		dataDir = s.cfg.DataDir
	}
	dir := filepath.Join(dataDir, "packages", "agent-cli")
	_ = os.MkdirAll(dir, 0755)
	return dir
}

func (s *Server) searchClientPackageFile(filename string) (string, os.FileInfo, error) {
	filename = filepath.Base(filename)
	candidates := []string{}

	if s.cfg != nil && s.cfg.DataDir != "" {
		candidates = append(candidates, filepath.Join(s.cfg.DataDir, "packages", "agent-cli", filename))
	}
	candidates = append(candidates, filepath.Join("./data", "packages", "agent-cli", filename))

	if exe, err := os.Executable(); err == nil {
		execDir := filepath.Dir(exe)
		candidates = append(candidates, filepath.Join(execDir, "packages", "agent-cli", filename))
		candidates = append(candidates, filepath.Join(execDir, "..", "dist", "agent-cli", filename))
		candidates = append(candidates, filepath.Join(execDir, "dist", "agent-cli", filename))
	}

	candidates = append(candidates, filepath.Join("dist", "agent-cli", filename))
	candidates = append(candidates, filepath.Join("packages", "agent-cli", filename))

	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > 0 {
			return p, fi, nil
		}
	}
	return "", nil, os.ErrNotExist
}

// syncClientPackagesFromUpgrade extracts any bundled agent-cli packages from an uploaded upgrade archive
// and synchronizes them into the Manager's primary packages directory.
func (s *Server) syncClientPackagesFromUpgrade(upgradeTempDir string) int {
	if upgradeTempDir == "" {
		return 0
	}
	targetDir := s.getPrimaryClientPackagesDir()
	_ = os.MkdirAll(targetDir, 0755)

	count := 0
	_ = filepath.Walk(upgradeTempDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		name := info.Name()
		// Match agent-cli packages and checksum files
		if strings.HasPrefix(name, "agent-cli-") || name == "SHA256SUMS" || name == "agent-cli-SHA256SUMS.txt" {
			if strings.HasSuffix(name, ".zip") || strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".txt") || name == "SHA256SUMS" {
				dst := filepath.Join(targetDir, name)
				if copyErr := fsutil.CopyFile(path, dst, 0755); copyErr == nil {
					count++
				}
			}
		}
		return nil
	})
	return count
}

// syncBundledClientPackages scans nearby distribution or bundled directories and ensures
// the latest client packages are available in the primary data directory.
func (s *Server) syncBundledClientPackages() int {
	targetDir := s.getPrimaryClientPackagesDir()
	_ = os.MkdirAll(targetDir, 0755)

	candidates := []string{}
	if exe, err := os.Executable(); err == nil {
		execDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(execDir, "packages", "agent-cli"),
			filepath.Join(execDir, "..", "packages", "agent-cli"),
			filepath.Join(execDir, "..", "data", "packages", "agent-cli"),
			filepath.Join(execDir, "dist", "agent-cli"),
			filepath.Join(execDir, "..", "dist", "agent-cli"),
		)
	}
	candidates = append(candidates,
		filepath.Join("./packages", "agent-cli"),
		filepath.Join("./dist", "agent-cli"),
		filepath.Join("./data", "packages", "agent-cli"),
	)

	synced := 0
	for _, cand := range candidates {
		cand = filepath.Clean(cand)
		if cand == targetDir {
			continue
		}
		entries, err := os.ReadDir(cand)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !strings.HasPrefix(name, "agent-cli-") && name != "SHA256SUMS" && name != "agent-cli-SHA256SUMS.txt" {
				continue
			}
			srcPath := filepath.Join(cand, name)
			srcInfo, err := entry.Info()
			if err != nil || srcInfo.Size() == 0 {
				continue
			}
			dstPath := filepath.Join(targetDir, name)
			dstInfo, err := os.Stat(dstPath)
			// Copy if missing or if source file is newer or larger
			if err != nil || os.IsNotExist(err) || dstInfo.Size() == 0 || srcInfo.ModTime().After(dstInfo.ModTime()) {
				if copyErr := fsutil.CopyFile(srcPath, dstPath, 0755); copyErr == nil {
					synced++
				}
			}
		}
	}
	return synced
}

func (s *Server) handleClientPackages(w http.ResponseWriter, r *http.Request, parts []string) {
	if s.cfg != nil && s.cfg.HAMode != "" && s.cfg.HAMode != "standalone" {
		http.Error(w, "多 Agent 诊断当前仅支持 standalone Manager", http.StatusServiceUnavailable)
		return
	}

	sub := ""
	if len(parts) > 0 {
		sub = parts[0]
	}

	switch sub {
	case "config-template":
		s.handleClientConfigTemplate(w, r)
	case "", "list":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		u, err := s.authenticate(r)
		if err != nil {
			http.Error(w, "需要有效登录凭据", http.StatusUnauthorized)
			return
		}
		if u.Status != "active" || u.Role == "guest" {
			http.Error(w, "无权访问此功能", http.StatusForbidden)
			return
		}

		targets := s.clientPackagesStandardTargets()
		for i := range targets {
			_, fi, err := s.searchClientPackageFile(targets[i].Filename)
			if err == nil && fi != nil {
				targets[i].Available = true
				targets[i].Size = fi.Size()
				targets[i].SizeHuman = formatBytes(fi.Size())
				targets[i].UpdatedAt = fi.ModTime().Format(time.RFC3339)
				if release, _, e := s.latestClientRelease(targets[i].OS + "/" + targets[i].Arch); e == nil {
					targets[i].Version = release.Version
					targets[i].AutoUpgrade = true
				}
			}
		}

		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		managerURL := fmt.Sprintf("%s://%s", scheme, r.Host)

		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"packages_dir": s.getPrimaryClientPackagesDir(),
			"manager_url":  managerURL,
			"items":        targets,
		})

	case "download":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		u, err := s.authenticate(r)
		if err != nil {
			http.Error(w, "需要有效登录凭据", http.StatusUnauthorized)
			return
		}
		if u.Status != "active" || u.Role == "guest" {
			http.Error(w, "无权访问此功能", http.StatusForbidden)
			return
		}

		targetParam := strings.TrimSpace(r.URL.Query().Get("target"))
		filenameParam := strings.TrimSpace(r.URL.Query().Get("file"))
		filename := ""

		for _, item := range s.clientPackagesStandardTargets() {
			if item.Target == targetParam || item.Filename == filenameParam || item.Filename == targetParam {
				filename = item.Filename
				break
			}
		}

		if filename == "" {
			if filenameParam != "" && (strings.HasSuffix(filenameParam, ".zip") || strings.HasSuffix(filenameParam, ".tar.gz")) {
				filename = filepath.Base(filenameParam)
			} else {
				http.Error(w, "未知的客户端目标架构或文件名", http.StatusBadRequest)
				return
			}
		}

		filePath, _, err := s.searchClientPackageFile(filename)
		if err != nil {
			http.Error(w, fmt.Sprintf("Manager 节点尚未就绪该客户端安装包 (%s)。请将安装包上传或放置于 Manager 节点的 %s 目录下。", filename, s.getPrimaryClientPackagesDir()), http.StatusNotFound)
			return
		}

		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
		if strings.HasSuffix(filename, ".zip") {
			w.Header().Set("Content-Type", "application/zip")
		} else if strings.HasSuffix(filename, ".tar.gz") {
			w.Header().Set("Content-Type", "application/gzip")
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		http.ServeFile(w, r, filePath)

	case "upload":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		u, err := s.authenticate(r)
		if err != nil {
			http.Error(w, "需要有效登录凭据", http.StatusUnauthorized)
			return
		}
		if u.Role != "admin" {
			http.Error(w, "需要管理员权限", http.StatusForbidden)
			return
		}

		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, "无效的上传表单: "+err.Error(), http.StatusBadRequest)
			return
		}

		primaryDir := s.getPrimaryClientPackagesDir()
		uploaded := []string{}

		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				http.Error(w, "读取文件失败: "+err.Error(), http.StatusBadRequest)
				return
			}
			fileName := filepath.Base(part.FileName())
			if fileName == "" || (!strings.HasPrefix(fileName, "agent-cli-") || (!strings.HasSuffix(fileName, ".zip") && !strings.HasSuffix(fileName, ".tar.gz"))) {
				_ = part.Close()
				continue
			}

			destPath := filepath.Join(primaryDir, fileName)
			out, err := os.CreateTemp(primaryDir, ".client-upload-")
			if err != nil {
				_ = part.Close()
				http.Error(w, "无法写入服务器目标路径: "+err.Error(), http.StatusInternalServerError)
				return
			}
			temporary := out.Name()
			defer os.Remove(temporary)
			written, copyErr := io.Copy(out, io.LimitReader(part, clientupdate.MaxPackageSize+1))
			if written > clientupdate.MaxPackageSize {
				copyErr = fmt.Errorf("客户端安装包超过大小限制")
			}
			if copyErr == nil {
				copyErr = out.Sync()
			}
			closeErr := out.Close()
			if copyErr == nil {
				copyErr = closeErr
			}
			if copyErr == nil {
				copyErr = os.Rename(temporary, destPath)
			}
			_ = part.Close()
			if copyErr != nil {
				http.Error(w, "保存文件内容失败: "+copyErr.Error(), http.StatusInternalServerError)
				return
			}
			uploaded = append(uploaded, fileName)
		}

		if len(uploaded) == 0 {
			http.Error(w, "未检测到合法的 agent-cli 安装包文件 (支持 agent-cli-*.zip 或 agent-cli-*.tar.gz)", http.StatusBadRequest)
			return
		}

		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"ok":       true,
			"uploaded": uploaded,
			"dir":      primaryDir,
		})

	default:
		http.NotFound(w, r)
	}
}
