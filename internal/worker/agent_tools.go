package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// handleWorkerToolSync 接收管理节点推送分发的集群工具程序
func (a *Agent) handleWorkerToolSync(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	// 限制单个工具文件上传最大 300MB
	r.Body = http.MaxBytesReader(w, r.Body, 300<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		http.Error(w, "解析上传数据失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	fileName := strings.TrimSpace(r.FormValue("filename"))
	expectedHash := strings.TrimSpace(r.FormValue("file_hash"))
	if expectedHash == "" {
		expectedHash = strings.TrimSpace(r.FormValue("sha256"))
	}
	file, header, err := r.FormFile("tool_file")
	if err != nil {
		file, header, err = r.FormFile("file")
	}
	if err != nil {
		http.Error(w, "未获取到工具二进制文件: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	if fileName == "" && header != nil {
		fileName = header.Filename
	}
	fileName = strings.TrimSpace(fileName)

	// 安全校验文件名
	if !model.IsValidToolFileName(fileName) {
		http.Error(w, fmt.Sprintf("非法或系统保留工具文件名: %s", fileName), http.StatusBadRequest)
		return
	}

	toolsDir := model.GetToolsBinDir(a.cfg.DataDir)
	if err := os.MkdirAll(toolsDir, 0755); err != nil {
		http.Error(w, "创建工具目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	targetPath := filepath.Join(toolsDir, fileName)
	if !model.IsSafeSubpath(toolsDir, targetPath) {
		http.Error(w, "非法目标存储路径", http.StatusBadRequest)
		return
	}

	tmpPath := targetPath + fmt.Sprintf(".sync_tmp_%d", time.Now().UnixNano())
	outFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		http.Error(w, "创建临时写入文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	hasher := sha256.New()
	writer := io.MultiWriter(outFile, hasher)
	written, err := io.Copy(writer, file)
	_ = outFile.Close()

	if err != nil {
		_ = os.Remove(tmpPath)
		http.Error(w, "写入文件内容失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if expectedHash != "" && !strings.EqualFold(expectedHash, actualHash) {
		_ = os.Remove(tmpPath)
		http.Error(w, fmt.Sprintf("SHA256 哈希校验不匹配 (预期: %s, 实际: %s)", expectedHash, actualHash), http.StatusBadRequest)
		return
	}

	_ = os.Chmod(tmpPath, 0755)
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Remove(tmpPath)
		http.Error(w, "原子更新工具程序失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	log.Printf("[Worker Tool] 成功同步工具程序: %s (大小: %d 字节, SHA256: %s, 路径: %s)", fileName, written, actualHash, targetPath)

	// 异步级联同步至同机兄弟磁盘实例的 tools/bin (如 /data/dist-log-storage/disk-*/data/tools/bin)
	model.SafeGo("worker_tool_sibling_sync", func() {
		syncToolToSiblingDisks(a.cfg.DataDir, fileName, targetPath)
	})

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":    "ok",
		"filename":  fileName,
		"file_size": written,
		"file_hash": actualHash,
		"path":      targetPath,
	})
}

// syncToolToSiblingDisks 在多磁盘实例物理机部署场景下，将工具程序自动复制/硬链接至同机其他兄弟磁盘实例的 tools/bin
func syncToolToSiblingDisks(currentDataDir, fileName, srcPath string) {
	if currentDataDir == "" || fileName == "" || srcPath == "" {
		return
	}
	curr := currentDataDir
	for i := 0; i < 4; i++ {
		parent := filepath.Dir(curr)
		if parent == curr || parent == "/" || parent == "." {
			break
		}
		if entries, err := os.ReadDir(parent); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				name := entry.Name()
				for _, sub := range []string{
					filepath.Join(parent, name, "data", "tools", "bin"),
					filepath.Join(parent, name, "tools", "bin"),
				} {
					if sub == filepath.Dir(srcPath) {
						continue
					}
					if strings.HasPrefix(name, "disk-") || strings.HasPrefix(name, "worker-") {
						_ = os.MkdirAll(sub, 0755)
						destPath := filepath.Join(sub, fileName)
						if lErr := os.Link(srcPath, destPath); lErr != nil {
							if data, rErr := os.ReadFile(srcPath); rErr == nil {
								_ = os.WriteFile(destPath, data, 0755)
							}
						}
					}
				}
			}
		}
		curr = parent
	}
}

// cleanToolFromSiblingDisks 从同机兄弟磁盘中级联移除工具文件
func cleanToolFromSiblingDisks(currentDataDir, fileName string) {
	if currentDataDir == "" || fileName == "" {
		return
	}
	curr := currentDataDir
	for i := 0; i < 4; i++ {
		parent := filepath.Dir(curr)
		if parent == curr || parent == "/" || parent == "." {
			break
		}
		if entries, err := os.ReadDir(parent); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() {
					continue
				}
				name := entry.Name()
				if strings.HasPrefix(name, "disk-") || strings.HasPrefix(name, "worker-") {
					_ = os.Remove(filepath.Join(parent, name, "data", "tools", "bin", fileName))
					_ = os.Remove(filepath.Join(parent, name, "tools", "bin", fileName))
				}
			}
		}
		curr = parent
	}
}

// handleWorkerToolItem 处理单个工具程序的操作 (DELETE/GET)
func (a *Agent) handleWorkerToolItem(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	fileName := strings.TrimPrefix(r.URL.Path, "/api/worker/tools/")
	fileName = strings.TrimSpace(fileName)
	if !model.IsValidToolFileName(fileName) {
		http.Error(w, "非法工具文件名", http.StatusBadRequest)
		return
	}

	toolsDir := model.GetToolsBinDir(a.cfg.DataDir)
	targetPath := filepath.Join(toolsDir, fileName)
	if !model.IsSafeSubpath(toolsDir, targetPath) {
		http.Error(w, "非法路径", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodDelete:
		_ = os.Remove(targetPath)
		cleanToolFromSiblingDisks(a.cfg.DataDir, fileName)
		log.Printf("[Worker Tool] 成功移除工具程序: %s", fileName)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "message": "deleted"})
	case http.MethodGet:
		fi, err := os.Stat(targetPath)
		if err != nil {
			http.Error(w, "工具程序未找到", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"filename":  fileName,
			"file_size": fi.Size(),
			"mod_time":  fi.ModTime(),
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleWorkerTools 列出 Worker 节点本地已有工具清单
func (a *Agent) handleWorkerTools(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	toolsDir := model.GetToolsBinDir(a.cfg.DataDir)
	var list []map[string]interface{}
	entries, err := os.ReadDir(toolsDir)
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			list = append(list, map[string]interface{}{
				"filename":  e.Name(),
				"file_size": info.Size(),
				"mod_time":  info.ModTime(),
			})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}
