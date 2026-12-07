package manager

import (
	"bytes"
	"context"
	"dist-log-analyzer/internal/console"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		nodes, err := s.store.ListNodes()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		// 检查心跳超时（15秒）
		now := time.Now()
		for _, n := range nodes {
			if n.Role == "worker" && n.Status == "online" && now.Sub(n.LastHeartbeat) > 15*time.Second {
				n.Status = "offline"
				_ = s.store.SaveNode(n)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(nodes)

	case http.MethodPost:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "只有管理员可添加业务组件节点", http.StatusForbidden)
			return
		}

		var req struct {
			Name       string `json:"name"`
			IP         string `json:"ip"`
			Port       int    `json:"port"`
			MountPoint string `json:"mount_point"`
			DiskDevice string `json:"disk_device"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		req.IP = strings.TrimSpace(req.IP)
		if req.IP == "" || req.Port <= 0 {
			http.Error(w, "业务组件节点 IP 地址与端口不能为空且端口必须大于0", http.StatusBadRequest)
			return
		}

		// 防呆校验：禁止添加 Manager 自身的监听地址与端口作为 Worker 节点
		if s.isManagerSelfAddr(req.IP, req.Port) {
			http.Error(w, fmt.Sprintf("添加节点失败：[%s:%d] 为当前管理节点 Manager 自身监听服务，禁止将其作为业务 Worker 节点添加！", req.IP, req.Port), http.StatusBadRequest)
			return
		}

		// 核心唯一性防呆校验：以 IP 和端口作为唯一标识，禁止重复添加！
		if existing, err := s.store.GetNodeByAddr(req.IP, req.Port); err == nil && existing != nil {
			if existing.Status != "failed" {
				http.Error(w, fmt.Sprintf("分布式业务组件节点添加失败：节点 [%s:%d] 已存在于集群中 (名称: %s, 状态: %s)，禁止重复添加！", req.IP, req.Port, existing.Name, existing.Status), http.StatusBadRequest)
				return
			}
		}

		if req.Name == "" {
			req.Name = fmt.Sprintf("worker-%s-%d", strings.ReplaceAll(req.IP, ".", "-"), req.Port)
		}
		nodeID := fmt.Sprintf("worker_%s_%d", strings.ReplaceAll(req.IP, ".", "_"), req.Port)
		_ = s.store.ClearDecommissionedByAddr(req.IP, req.Port)
		_ = s.store.ClearDecommissionedNode(nodeID)
		_ = s.store.DeleteNodeByAddr(req.IP, req.Port)

		newNode := &model.Node{
			ID:            nodeID,
			Name:          req.Name,
			IP:            req.IP,
			Port:          req.Port,
			Role:          "worker",
			Status:        "online",
			MountPoint:    req.MountPoint,
			DiskDevice:    req.DiskDevice,
			JoinedAt:      time.Now(),
			LastHeartbeat: time.Now(),
		}
		if err := s.store.SaveNode(newNode); err != nil {
			http.Error(w, fmt.Sprintf("保存业务组件节点失败: %v", err), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "node", "add", newNode.ID, newNode.Name,
			fmt.Sprintf("地址: %s:%d, 挂载点: %s, 磁盘: %s", newNode.IP, newNode.Port, newNode.MountPoint, newNode.DiskDevice),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(newNode)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

type RemoveNodeRequest struct {
	Action       string `json:"action"`         // "migrate" | "retain" | "delete"
	TargetNodeID string `json:"target_node_id"` // 当 action == "migrate" 时的目标节点 ID
}

func (s *Server) handleNodeItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/nodes/")
	parts := strings.Split(path, "/")
	id := parts[0]

	// 支持 POST /api/nodes/{id}/remove
	if len(parts) >= 2 && parts[1] == "remove" && r.Method == http.MethodPost {
		var req RemoveNodeRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		s.handleRemoveNode(w, r, id, req)
		return
	}

	// 支持 GET /api/nodes/{id}/logs
	if len(parts) >= 2 && parts[1] == "logs" && r.Method == http.MethodGet {
		s.handleGetNodeLogs(w, r, id)
		return
	}

	if r.Method == http.MethodDelete {
		originNode, _ := s.store.GetNode(id)
		nodeName := id
		if originNode != nil && originNode.Name != "" {
			nodeName = originNode.Name
		}
		_ = s.store.DecommissionNode(id)
		_, _ = s.store.ResolveAlarm(id, model.AlarmTypeNodeOffline)
		s.RecordAuditLog(r, currentUser, "node", "delete", id, nodeName, "下线并注销节点", "success", "", 0)
		if originNode != nil && originNode.IP != "" && originNode.Port > 0 {
			go func(ip string, port int, token string) {
				decomURL := fmt.Sprintf("http://%s:%d/api/worker/decommission", ip, port)
				req, err := http.NewRequest(http.MethodPost, decomURL, nil)
				if err == nil {
					req.Header.Set("X-Cluster-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					_, _ = client.Do(req)
				}
			}(originNode.IP, originNode.Port, s.cfg.ClusterToken)
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) handleRemoveNode(w http.ResponseWriter, r *http.Request, nodeID string, req RemoveNodeRequest) {
	originNode, err := s.store.GetNode(nodeID)
	if err != nil {
		http.Error(w, "目标节点不存在", http.StatusNotFound)
		return
	}

	archives, _ := s.store.ListArchivesByNode(nodeID)
	action := req.Action
	if action == "" {
		action = "retain" // 默认保留数据
	}

	migratedCount := 0

	switch action {
	case "migrate":
		targetNodeID := req.TargetNodeID
		if targetNodeID == "" || targetNodeID == nodeID {
			http.Error(w, "迁移数据必须指定有效的接收目标节点", http.StatusBadRequest)
			return
		}

		if targetNodeID == "manager_primary" || targetNodeID == "local" {
			http.Error(w, "禁止将数据迁移至管理节点系统盘，日志只能保存在业务存储节点上以避免系统盘被占满", http.StatusBadRequest)
			return
		}

		targetWorker, err := s.store.GetNode(targetNodeID)
		if err != nil || targetWorker == nil || targetWorker.Role != "worker" || targetWorker.Status != "online" {
			http.Error(w, "指定的目标接收业务节点不存在或已下线", http.StatusBadRequest)
			return
		}

		rulesList, _ := s.store.ListRules()

		for _, arc := range archives {
			// 1. 获取原节点上的压缩包文件流
			var reader io.ReadCloser
			if originNode.Role == "manager" || originNode.IP == "" {
				localPath := filepath.Join(s.store.GetUserArchiveDir(arc.Username), arc.Filename)
				f, err := os.Open(localPath)
				if err != nil {
					continue
				}
				reader = f
			} else {
				dlURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-archive?username=%s&filename=%s",
					originNode.IP, originNode.Port, url.QueryEscape(arc.Username), url.QueryEscape(arc.Filename))
				req, err := http.NewRequest(http.MethodGet, dlURL, nil)
				if err != nil {
					continue
				}
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				resp, err := s.httpClient.Do(req)
				if err != nil || resp.StatusCode != http.StatusOK {
					if resp != nil {
						resp.Body.Close()
					}
					continue
				}
				reader = resp.Body
			}

			noiseRules, _ := s.store.GetAINoiseRules()
			upRes, err := s.forwardUploadToWorker(targetWorker, reader, arc.Filename, arc.ID, arc.Username, arc.UserID, rulesList, noiseRules, arc.CustomMergePrefixes, hasManualSoftwareVersion(arc))
			reader.Close()
			if err == nil && upRes != nil {
				arc.StorageNodeID = targetWorker.ID
				arc.StorageNodeName = targetWorker.Name
				arc.StorageNodeIP = targetWorker.IP
				arc.StorageNodePort = targetWorker.Port
				arc.ExtractPath = upRes.ExtractPath
				if len(upRes.Files) > 0 {
					arc.FileCount = len(upRes.Files)
				}
				if upRes.TotalLines > 0 {
					arc.TotalLines = upRes.TotalLines
				}
				_ = s.store.SaveArchive(arc)
				migratedCount++

				// 通知原 Worker 释放该日志包磁盘空间
				if originNode.IP != "" && originNode.Port > 0 {
					cleanURL := fmt.Sprintf("http://%s:%d/api/worker/storage/clean-archive?username=%s&archive_id=%s&filename=%s",
						originNode.IP, originNode.Port, url.QueryEscape(arc.Username), url.QueryEscape(arc.ID), url.QueryEscape(arc.Filename))
					cleanReq, err := http.NewRequest(http.MethodPost, cleanURL, nil)
					if err == nil {
						cleanReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
						client := &http.Client{Timeout: 5 * time.Second}
						_, _ = client.Do(cleanReq)
					}
				}
			}
		}

		_ = s.store.DecommissionNode(nodeID)
		_, _ = s.store.ResolveAlarm(nodeID, model.AlarmTypeNodeOffline)
		if originNode.IP != "" && originNode.Port > 0 {
			go func(ip string, port int, token string) {
				decomURL := fmt.Sprintf("http://%s:%d/api/worker/decommission", ip, port)
				req, err := http.NewRequest(http.MethodPost, decomURL, nil)
				if err == nil {
					req.Header.Set("X-Cluster-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					_, _ = client.Do(req)
				}
			}(originNode.IP, originNode.Port, s.cfg.ClusterToken)
		}

		currentUser, _ := s.authenticate(r)
		s.RecordAuditLog(r, currentUser, "node", "remove_migrate", nodeID, originNode.Name,
			fmt.Sprintf("迁移 %d 个日志包至节点 %s", migratedCount, req.TargetNodeID), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":         "ok",
			"message":        fmt.Sprintf("业务节点已成功移除，已将 %d 个日志归档包迁移至目标节点", migratedCount),
			"migrated_count": migratedCount,
		})
		return

	case "delete":
		for _, arc := range archives {
			if originNode.IP != "" && originNode.Port > 0 {
				cleanURL := fmt.Sprintf("http://%s:%d/api/worker/storage/clean-archive?username=%s&archive_id=%s&filename=%s",
					originNode.IP, originNode.Port, url.QueryEscape(arc.Username), url.QueryEscape(arc.ID), url.QueryEscape(arc.Filename))
				cleanReq, err := http.NewRequest(http.MethodPost, cleanURL, nil)
				if err == nil {
					cleanReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
					client := &http.Client{Timeout: 5 * time.Second}
					_, _ = client.Do(cleanReq)
				}
			}
			_ = s.store.DeleteArchive(arc.ID, arc.Username, true)
		}
		_ = s.store.DecommissionNode(nodeID)
		_, _ = s.store.ResolveAlarm(nodeID, model.AlarmTypeNodeOffline)
		if originNode.IP != "" && originNode.Port > 0 {
			go func(ip string, port int, token string) {
				decomURL := fmt.Sprintf("http://%s:%d/api/worker/decommission", ip, port)
				req, err := http.NewRequest(http.MethodPost, decomURL, nil)
				if err == nil {
					req.Header.Set("X-Cluster-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					_, _ = client.Do(req)
				}
			}(originNode.IP, originNode.Port, s.cfg.ClusterToken)
		}

		currentUser, _ := s.authenticate(r)
		s.RecordAuditLog(r, currentUser, "node", "remove_delete", nodeID, originNode.Name,
			fmt.Sprintf("彻底注销节点并删除关联 %d 个日志包", len(archives)), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": fmt.Sprintf("业务节点已成功移除，其关联的 %d 个日志归档包数据已彻底清理", len(archives)),
		})
		return

	case "retain":
		fallthrough
	default:
		_ = s.store.DecommissionNode(nodeID)
		_, _ = s.store.ResolveAlarm(nodeID, model.AlarmTypeNodeOffline)
		if originNode.IP != "" && originNode.Port > 0 {
			go func(ip string, port int, token string) {
				decomURL := fmt.Sprintf("http://%s:%d/api/worker/decommission", ip, port)
				req, err := http.NewRequest(http.MethodPost, decomURL, nil)
				if err == nil {
					req.Header.Set("X-Cluster-Token", token)
					client := &http.Client{Timeout: 3 * time.Second}
					_, _ = client.Do(req)
				}
			}(originNode.IP, originNode.Port, s.cfg.ClusterToken)
		}

		currentUser, _ := s.authenticate(r)
		s.RecordAuditLog(r, currentUser, "node", "remove_retain", nodeID, originNode.Name,
			fmt.Sprintf("从集群注销节点并保留物理存储 %d 个日志包", len(archives)), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"message": fmt.Sprintf("业务节点已成功从集群注销，其物理存储的 %d 个日志归档包数据已完整保留", len(archives)),
		})
		return
	}
}

// handleDetectDisks 远程探测目标主机的物理磁盘
func (s *Server) handleDetectDisks(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "只有管理员可探测远程磁盘", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var opts SSHDeployOptions
	if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if opts.Host == "" || opts.Username == "" {
		http.Error(w, "目标主机 IP 与 SSH 用户名不能为空", http.StatusBadRequest)
		return
	}

	disks, err := DetectRemoteDisks(opts)
	if err != nil {
		http.Error(w, fmt.Sprintf("探测远程磁盘失败: %v", err), http.StatusBadRequest)
		return
	}
	if disks == nil {
		disks = []model.DiskInfo{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(disks)
}

// CheckPortsReq 端口检测请求结构
type CheckPortsReq struct {
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	PrivateKey string `json:"private_key"`
	CheckPorts []int  `json:"check_ports"`
}

// handleCheckPorts 探测目标主机指定端口列表的物理监听占用以及 Manager 集群冲突，并推荐空闲端口
func (s *Server) handleCheckPorts(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "只有管理员可检测远程端口", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req CheckPortsReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	req.Host = strings.TrimSpace(req.Host)
	if req.Host == "" || len(req.CheckPorts) == 0 {
		http.Error(w, "目标主机 IP 与待检测端口列表不能为空", http.StatusBadRequest)
		return
	}
	if req.Port <= 0 {
		req.Port = 22
	}

	opts := SSHDeployOptions{
		Host:       req.Host,
		Port:       req.Port,
		Username:   req.Username,
		Password:   req.Password,
		PrivateKey: req.PrivateKey,
	}

	// 1. 底层系统物理监听探测
	res := CheckRemotePortsInHost(opts, req.CheckPorts)

	// 2. 结合 Manager 数据库现有集群节点进行比对防重
	for _, p := range req.CheckPorts {
		if existing, err := s.store.GetNodeByAddr(req.Host, p); err == nil && existing != nil && existing.Status != "failed" {
			conflictExists := false
			for i := range res.Conflicts {
				if res.Conflicts[i].Port == p {
					res.Conflicts[i].Reason = fmt.Sprintf("已存在于本集群节点列表 (名称: %s, 状态: %s)", existing.Name, existing.Status)
					conflictExists = true
					break
				}
			}
			if !conflictExists {
				res.AllAvailable = false
				res.Conflicts = append(res.Conflicts, PortConflictDetail{
					Port:   p,
					Reason: fmt.Sprintf("已存在于本集群节点列表 (名称: %s, 状态: %s)", existing.Name, existing.Status),
				})
			}
		}
	}

	// 3. 若发生冲突，修正 RecommendedPort 确保在集群库中也不存在
	if !res.AllAvailable {
		cand := res.RecommendedPort
		if cand <= 0 {
			cand = req.CheckPorts[0] + 1
		}
		span := len(req.CheckPorts)
		for tryCount := 0; tryCount < 200; tryCount++ {
			hasClusterConflict := false
			for i := 0; i < span; i++ {
				cp := cand + i
				if existing, err := s.store.GetNodeByAddr(req.Host, cp); err == nil && existing != nil && existing.Status != "failed" {
					hasClusterConflict = true
					break
				}
			}
			if !hasClusterConflict {
				res.RecommendedPort = cand
				break
			}
			cand++
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// handleDeployWorker Web 界面上一键 SSH 远程部署安装业务组件
func (s *Server) handleDeployWorker(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "只有管理员可执行远程部署", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var opts SSHDeployOptions
	if err := json.NewDecoder(r.Body).Decode(&opts); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if opts.Host == "" || opts.Username == "" {
		http.Error(w, "目标主机 IP 与 SSH 用户名不能为空", http.StatusBadRequest)
		return
	}

	opts.Host = strings.TrimSpace(opts.Host)
	if opts.WorkerPort <= 0 {
		opts.WorkerPort = 8081
	}

	disks := opts.GetDiskList()
	if len(disks) == 0 {
		http.Error(w, "安全策略限制：严禁使用系统盘存放日志！请至少选择一块独立的物理存储盘", http.StatusBadRequest)
		return
	}

	// 核心唯一性防呆校验：以 IP 和端口作为唯一标识，检查所有待部署实例的端口是否重复，禁止重复添加！
	var portsToCheck []int
	for idx := range disks {
		targetPort := opts.WorkerPort + idx
		portsToCheck = append(portsToCheck, targetPort)
		if existing, err := s.store.GetNodeByAddr(opts.Host, targetPort); err == nil && existing != nil {
			if existing.Status != "failed" {
				http.Error(w, fmt.Sprintf("分布式业务组件节点添加失败：节点 [%s:%d] 已存在于集群中 (名称: %s, 状态: %s)，禁止重复添加！", opts.Host, targetPort, existing.Name, existing.Status), http.StatusBadRequest)
				return
			}
		}
	}

	// 核心防呆拦截：调用远程底层探测，若目标主机物理端口已被占用，严禁部署！
	portCheckRes := CheckRemotePortsInHost(opts, portsToCheck)
	if !portCheckRes.AllAvailable && len(portCheckRes.Conflicts) > 0 {
		var conflictMsgs []string
		for _, c := range portCheckRes.Conflicts {
			conflictMsgs = append(conflictMsgs, fmt.Sprintf("端口 %d (%s)", c.Port, c.Reason))
		}
		recMsg := ""
		if portCheckRes.RecommendedPort > 0 {
			recMsg = fmt.Sprintf("，推荐使用起始空闲端口: %d", portCheckRes.RecommendedPort)
		}
		http.Error(w, fmt.Sprintf("【端口占用拦截】目标主机 %s 的以下端口已被占用不可选择: %s%s", opts.Host, strings.Join(conflictMsgs, "; "), recMsg), http.StatusBadRequest)
		return
	}

	// 自动补充 Manager 接入地址与集群凭据
	if opts.ManagerURL == "" {
		opts.ManagerURL = fmt.Sprintf("http://%s:%d", s.cfg.AdvertiseIP, s.cfg.Port)
	}
	opts.ClusterToken = s.cfg.ClusterToken

	if opts.NodeName == "" {
		opts.NodeName = fmt.Sprintf("worker-%s", strings.ReplaceAll(opts.Host, ".", "-"))
	}

	var targetPorts []int
	for idx := range disks {
		targetPorts = append(targetPorts, opts.WorkerPort+idx)
	}

	// 创建临时节点记录
	nodeID := fmt.Sprintf("node_%s", strings.ReplaceAll(opts.Host, ".", "_"))

	// 部署前彻底清理该主机及各盘对应端口的历史注销/下线黑名单，允许节点重新加入集群
	_ = s.store.ClearDecommissionedByAddr(opts.Host, targetPorts...)
	_ = s.store.ClearDecommissionedNode(nodeID)
	for idx, d := range disks {
		diskName := filepath.Base(d)
		subNodeID := fmt.Sprintf("worker_%s-%s_%d", opts.NodeName, diskName, opts.WorkerPort+idx)
		_ = s.store.ClearDecommissionedNode(subNodeID)
	}

	// 清理该地址可能残留的历史失败记录，避免冲突
	for _, p := range targetPorts {
		_ = s.store.DeleteNodeByAddr(opts.Host, p)
	}

	node := &model.Node{
		ID:            nodeID,
		Name:          opts.NodeName,
		IP:            opts.Host,
		Port:          opts.WorkerPort,
		Role:          "worker",
		Status:        "installing",
		DiskDevice:    strings.Join(disks, ", "),
		MountPoint:    opts.MountPoint,
		FSType:        opts.FSType,
		JoinedAt:      time.Now(),
		LastHeartbeat: time.Now(),
	}
	_ = s.store.SaveNode(node)

	// 支持客户端流式监听安装进度 (例如浏览器界面实时控制台)
	flusher, isStream := w.(http.Flusher)
	if isStream {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Transfer-Encoding", "chunked")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		flushWriter := &flushSyncWriter{w: w, f: flusher}
		var logBuf bytes.Buffer
		mw := io.MultiWriter(os.Stdout, &logBuf, flushWriter)

		deployErr := DeployWorkerViaSSH(opts, mw)
		node.InstallLog = logBuf.String()
		if deployErr != nil {
			node.Status = "failed"
			log.Printf("[Manager] 节点 %s 远程一键部署失败: %v", opts.Host, deployErr)
			_ = s.store.SaveNode(node)
			fmt.Fprintf(console.NewWriter(flushWriter), "\n❌ [部署异常终止] 安装失败: %v\n", deployErr)
		} else {
			_ = s.store.DeleteNode(nodeID)
			log.Printf("[Manager] 节点 %s 远程一键部署成功，各磁盘独立 Worker 实例已接管服务", opts.Host)
			fmt.Fprintf(console.NewWriter(flushWriter), "\n✔ [部署顺利完成] 全部磁盘 Worker 实例已拉起，正在接入集群并上报状态！\n")
		}
		flusher.Flush()
		return
	}

	// 降级模式：异步执行远程 SSH 部署
	go func() {
		var logBuf bytes.Buffer
		mw := io.MultiWriter(os.Stdout, &logBuf)
		deployErr := DeployWorkerViaSSH(opts, mw)

		node.InstallLog = logBuf.String()
		if deployErr != nil {
			node.Status = "failed"
			log.Printf("[Manager] 节点 %s 远程一键部署失败: %v", opts.Host, deployErr)
			_ = s.store.SaveNode(node)
		} else {
			// 如果部署成功且创建了具体的磁盘子 Worker，清理临时的部署占位节点记录
			_ = s.store.DeleteNode(nodeID)
			log.Printf("[Manager] 节点 %s 远程一键部署成功，各磁盘独立 Worker 实例已接管服务", opts.Host)
		}
	}()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"message": "远程安装任务已下发，正在进行 SSH 自动化推包与部署",
		"node_id": nodeID,
	})
}

type flushSyncWriter struct {
	w io.Writer
	f http.Flusher
}

func (fw *flushSyncWriter) Write(p []byte) (n int, err error) {
	n, err = fw.w.Write(p)
	if fw.f != nil {
		fw.f.Flush()
	}
	return
}

// handleGetNodeLogs 提供单个业务节点的日志查看（支持查看服务实时日志或安装部署日志）
func (s *Server) handleGetNodeLogs(w http.ResponseWriter, r *http.Request, nodeID string) {
	targetNode, err := s.store.GetNode(nodeID)
	if err != nil || targetNode == nil {
		http.Error(w, "未找到指定节点", http.StatusNotFound)
		return
	}

	logType := r.URL.Query().Get("type")
	if logType == "" {
		logType = "service"
	}
	lines := r.URL.Query().Get("lines")
	if lines == "" {
		lines = "200"
	}

	// 1. 若请求安装部署日志
	if logType == "install" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if targetNode.InstallLog != "" {
			_, _ = w.Write([]byte(targetNode.InstallLog))
		} else {
			_, _ = w.Write([]byte(fmt.Sprintf("暂无节点 [%s] 的一键部署安装过程日志（可能通过离线脚本方式接入或历史日志已归档）\n", targetNode.Name)))
		}
		return
	}

	// 2. 若请求服务实时运行日志
	if targetNode.Role == "manager" {
		// Manager 自身：尝试从本地 journalctl 读取
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		out, err := exec.Command("journalctl", "-u", "dist-log-manager.service", "-n", lines, "--no-pager").Output()
		if err == nil && len(bytes.TrimSpace(out)) > 0 {
			_, _ = w.Write(out)
		} else {
			_, _ = w.Write([]byte(fmt.Sprintf("管理节点 (Manager) 运行在进程内或未配置专用 systemd 服务: %v\n", err)))
		}
		return
	}

	// Worker 节点：Manager 代理请求 Worker 的 /api/worker/logs
	workerURL := fmt.Sprintf("http://%s:%d/api/worker/logs?lines=%s", targetNode.IP, targetNode.Port, url.QueryEscape(lines))
	req, err := http.NewRequest(http.MethodGet, workerURL, nil)
	if err != nil {
		http.Error(w, fmt.Sprintf("创建代理请求失败: %v", err), http.StatusInternalServerError)
		return
	}
	req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)

	client := &http.Client{Timeout: 6 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		errStr := err.Error()
		var diagAdvice string
		if strings.Contains(errStr, "no route to host") {
			diagAdvice = fmt.Sprintf("\n================ 💡 网络与防火墙根因诊断 (connect: no route to host) ================\n"+
				"• 故障根因：目标主机 %s 的操作系统防火墙（如 firewalld/iptables/ufw）拦截了端口 %d，\n"+
				"  或目标机器所在的云平台安全组未放通入方向流量，导致主机内核拒绝连接并回送 ICMP host-prohibited 包。\n\n"+
				"• 快速排查与一键自愈方法（请 SSH 登录目标主机 %s 执行）：\n"+
				"  ▶ firewalld 防火墙环境 (CentOS / RHEL / Rocky / EulerOS / AlmaLinux):\n"+
				"     sudo firewall-cmd --add-port=%d/tcp --permanent && sudo firewall-cmd --reload\n\n"+
				"  ▶ ufw 防火墙环境 (Ubuntu / Debian):\n"+
				"     sudo ufw allow %d/tcp\n\n"+
				"  ▶ 云服务商安全组 (阿里云 / 腾讯云 / 华为云 / AWS / 机房路由 ACL):\n"+
				"     请前往云控制台【安全组】配置页面，在入方向规则中添加放行 TCP 端口 %d。\n"+
				"========================================================================================\n",
				targetNode.IP, targetNode.Port, targetNode.IP, targetNode.Port, targetNode.Port, targetNode.Port)
		} else if strings.Contains(errStr, "connection refused") {
			diagAdvice = fmt.Sprintf("\n================ 💡 服务运行状态诊断 (connect: connection refused) ================\n"+
				"• 故障根因：目标主机 %s 网络可达，但端口 %d 暂无进程监听，Worker 服务可能正在启动中、已崩溃或被手动停止。\n\n"+
				"• 解决建议：\n"+
				"  1. 切换至上方【部署安装日志】检查部署过程或服务启动是否报错；\n"+
				"  2. 登录目标机器 %s 运行：sudo systemctl status dist-log-worker* 或 sudo journalctl -u dist-log-worker* -n 50 查看进程状态。\n"+
				"========================================================================================\n",
				targetNode.IP, targetNode.Port, targetNode.IP)
		} else if strings.Contains(errStr, "timeout") || strings.Contains(errStr, "deadline exceeded") {
			diagAdvice = fmt.Sprintf("\n================ 💡 网络连通性超时诊断 (连接超时) ================\n"+
				"• 故障根因：管理节点向 %s:%d 发送请求超过 6 秒未收到响应，通常为跨网段路由受阻或云安全组静默丢包 (DROP)。\n\n"+
				"• 解决建议：检查 Manager 与 %s 之间的网络互通性，并在云安全组入方向放通端口 %d。\n"+
				"========================================================================================\n",
				targetNode.IP, targetNode.Port, targetNode.IP, targetNode.Port)
		}

		errMsg := fmt.Sprintf("无法连接业务节点 %s:%d 采集实时日志: %v\n%s\n[提示] 若该节点处于离线或正在启动中，请尝试切换至上方【部署安装日志】查看安装诊断记录。\n",
			targetNode.IP, targetNode.Port, err, diagAdvice)
		if targetNode.InstallLog != "" {
			errMsg += "\n================ 历史安装日志摘要 ================\n" + targetNode.InstallLog
		}
		_, _ = w.Write([]byte(errMsg))
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// handleClusterHeartbeat Worker 心跳接收
func (s *Server) handleClusterHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "集群通信 Token 验证失败", http.StatusUnauthorized)
		return
	}

	var node model.Node
	if err := json.NewDecoder(r.Body).Decode(&node); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	node.IP = strings.TrimSpace(node.IP)

	// 核心唯一性保障：以 IP 和端口作为唯一标识，统一管理节点记录
	existing, err := s.store.GetNodeByAddr(node.IP, node.Port)
	if err == nil && existing != nil {
		if existing.Status == "installing" {
			// 该节点处于一键部署/安装阶段，Worker 进程已成功拉起并主动发送首跳心跳
			// 彻底放行该节点，清除所有历史注销黑名单
			_ = s.store.ClearDecommissionedNode(existing.ID)
			_ = s.store.ClearDecommissionedNode(node.ID)
			_ = s.store.ClearDecommissionedByAddr(node.IP, node.Port)

			// 若部署占位节点 ID 与 Worker 实际上报 ID 不一致，清理临时的占位节点
			if existing.ID != node.ID {
				_ = s.store.DeleteNode(existing.ID)
			}
			if node.ID == "" {
				node.ID = fmt.Sprintf("worker_%s_%d", strings.ReplaceAll(node.IP, ".", "_"), node.Port)
			}
			if node.JoinedAt.IsZero() {
				node.JoinedAt = time.Now()
			}
			node.Status = "online"
		} else {
			if s.store.IsNodeDecommissioned(existing.ID) || s.store.IsNodeDecommissioned(node.ID) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusGone) // 410 Gone
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "decommissioned",
					"action":  "shutdown",
					"message": "该节点已从集群移除注销，拒绝心跳",
				})
				return
			}
			// 继承并统一节点 ID 与元数据，杜绝同一 IP:Port 在集群中出现重复节点
			node.ID = existing.ID
			if node.Name == "" {
				node.Name = existing.Name
			}
			if node.DiskDevice == "" {
				node.DiskDevice = existing.DiskDevice
			}
			if node.JoinedAt.IsZero() {
				node.JoinedAt = existing.JoinedAt
			}
			if node.Version == "" {
				node.Version = existing.Version
			}
			if existing.Status == "maintenance" {
				node.Status = "maintenance"
			} else if node.Status != "disk_waiting" {
				node.Status = "online"
			}
		}
	} else {
		if s.store.IsNodeDecommissioned(node.ID) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusGone) // 410 Gone
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "decommissioned",
				"action":  "shutdown",
				"message": "该节点已从集群移除注销，拒绝心跳",
			})
			return
		}
		if node.ID == "" {
			node.ID = fmt.Sprintf("worker_%s_%d", strings.ReplaceAll(node.IP, ".", "_"), node.Port)
		}
		node.JoinedAt = time.Now()
		if node.Status != "disk_waiting" {
			node.Status = "online"
		}
	}

	node.LastHeartbeat = time.Now()
	_ = s.store.SaveNode(&node)

	// 自动消警：节点重新上报心跳，自动解除此前的离线失联告警
	_, _ = s.store.ResolveAlarm(node.ID, model.AlarmTypeNodeOffline)

	w.WriteHeader(http.StatusOK)
}

// handleDownloadBinary 供 Worker 节点远程下载的二进制 (要求合法 ClusterToken 或管理员会话)
func (s *Server) handleDownloadBinary(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Cluster-Token")
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if !s.VerifyClusterToken(token) {
		user, err := s.authenticate(r)
		if err != nil || (user.Role != model.RoleAdmin && user.Role != "admin") {
			http.Error(w, "未授权访问：请携带有效的集群通信凭证或管理员登录会话", http.StatusUnauthorized)
			return
		}
	}
	execPath, err := os.Executable()
	if err != nil {
		http.Error(w, "Binary not found", http.StatusNotFound)
		return
	}
	http.ServeFile(w, r, execPath)
}

// handleAgentInstallScript 返回一键安装业务组件的 Shell 脚本 (要求管理员会话或集群凭证)
func (s *Server) handleAgentInstallScript(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Cluster-Token")
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if !s.VerifyClusterToken(token) {
		user, err := s.authenticate(r)
		if err != nil || (user.Role != model.RoleAdmin && user.Role != "admin") {
			http.Error(w, "未授权访问：获取业务组件接入脚本需要管理员身份或集群凭证", http.StatusUnauthorized)
			return
		}
	}

	mgrURL := fmt.Sprintf("http://%s:%d", s.cfg.AdvertiseIP, s.cfg.Port)
	clusterToken := s.cfg.ClusterToken
	script := fmt.Sprintf(`#!/usr/bin/env bash
set -e

INSTALL_LOG="/tmp/dist-log-worker-install.log"
mkdir -p "$(dirname "$INSTALL_LOG")" 2>/dev/null || true
{
    echo "=========================================="
    echo "  业务组件一键接入安装日志"
    echo "  启动时间: $(date '+%%Y-%%m-%%d %%H:%%M:%%S')"
    echo "  主机名称: $(hostname 2>/dev/null || echo 'unknown')"
    echo "  执行用户: $(whoami) (UID: $(id -u))"
    echo "=========================================="
} >> "$INSTALL_LOG"

exec > >(tee -a "$INSTALL_LOG") 2>&1

on_agent_install_error() {
    local exit_code=$?
    local line_no=$1
    local cmd_str=$2
    echo ""
    echo "❌ [安装异常终止] 脚本在第 $line_no 行执行失败: $cmd_str (退出码: $exit_code)"
    echo "  ▶ 诊断日志已保存至: $INSTALL_LOG"
    if [ -d "/opt/dist-log-worker/logs" ]; then
        cp -f "$INSTALL_LOG" "/opt/dist-log-worker/logs/install.log" 2>/dev/null || true
    fi
    exit "$exit_code"
}
trap 'on_agent_install_error ${LINENO} "$BASH_COMMAND"' ERR

echo "=========================================="
echo "  分布式系统日志分析系统 - 业务组件一键接入"
echo "=========================================="
INSTALL_DIR="/opt/dist-log-worker"
mkdir -p "$INSTALL_DIR/bin" "$INSTALL_DIR/data" "$INSTALL_DIR/logs"

echo "[1/3] 正在下载业务组件可执行程序..."
curl -sSL -H "X-Cluster-Token: %s" -o "$INSTALL_DIR/bin/dist-log-analyzer" "%s/api/cluster/binary" || wget --header="X-Cluster-Token: %s" -qO "$INSTALL_DIR/bin/dist-log-analyzer" "%s/api/cluster/binary"
chmod +x "$INSTALL_DIR/bin/dist-log-analyzer"

echo "[2/3] 配置后台常驻服务并启动..."
pkill -f "$INSTALL_DIR/bin/dist-log-analyzer worker" || true

nohup "$INSTALL_DIR/bin/dist-log-analyzer" worker \
  --port=8081 \
  --manager-url="%s" \
  --cluster-token="%s" \
  --advertise-ip="$(hostname -I | awk '{print $1}')" \
  --data-dir="$INSTALL_DIR/data" > "$INSTALL_DIR/logs/worker.log" 2>&1 &

sleep 2
echo "[3/3] 验证启动状态..."
if pgrep -f "$INSTALL_DIR/bin/dist-log-analyzer worker" > /dev/null; then
    echo ">>> 业务组件安装成功！已顺利向管理节点注册上线！"
    cp -f "$INSTALL_LOG" "$INSTALL_DIR/logs/install.log" 2>/dev/null || true
    echo ">>> 完整安装日志已归档至: $INSTALL_DIR/logs/install.log"
else
    echo ">>> 启动可能出现异常，请查看日志: $INSTALL_DIR/logs/worker.log 或 $INSTALL_LOG"
    exit 1
fi
`, clusterToken, mgrURL, clusterToken, mgrURL, mgrURL, clusterToken)

	w.Header().Set("Content-Type", "text/x-shellscript")
	_, _ = w.Write([]byte(script))
}

// ================= 日志归档与文件管理 =================

func (s *Server) startNodeHealthAndAlarmMonitor(ctx context.Context) {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 仅 Active 管理节点执行集群节点心跳超期告警检测
			if !s.ha.IsActive() {
				continue
			}
			nodes, err := s.store.ListNodes()
			if err != nil {
				continue
			}
			now := time.Now()
			for _, node := range nodes {
				if node.Role == "worker" {
					if node.Status == "online" && now.Sub(node.LastHeartbeat) > 12*time.Second {
						node.Status = "offline"
						_ = s.store.SaveNode(node)

						// 触发/聚合严重告警
						_, _ = s.store.CreateOrAggregateAlarm(&model.Alarm{
							NodeID:    node.ID,
							NodeName:  node.Name,
							NodeIP:    node.IP,
							Component: "worker",
							AlarmType: model.AlarmTypeNodeOffline,
							Severity:  model.SeverityCritical,
							Title:     fmt.Sprintf("业务计算节点 [%s] 离线失联", node.Name),
							Message:   fmt.Sprintf("计算节点 %s (%s:%d) 超过 12 秒未发送心跳，可能已遭遇网络中断、服务器宕机或服务崩溃", node.Name, node.IP, node.Port),
						})
						log.Printf("[告警监控] 检测到计算节点 [%s] 离线失联，已自动生成 CRITICAL 严重告警！", node.Name)
					}
				}
			}
		}
	}
}

// handleAlarmReport 接收业务组件主动上报的异常告警
func (s *Server) handleAlarmReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "集群通信凭证无效", http.StatusUnauthorized)
		return
	}

	var req model.AlarmReportReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}

	nodeName := req.NodeID
	nodeIP := r.RemoteAddr
	if n, err := s.store.GetNode(req.NodeID); err == nil && n != nil {
		nodeName = n.Name
		nodeIP = n.IP
	}

	// 自愈消警分支：当 Worker 检查对应故障恢复时，自动将 active 状态的告警流转为 resolved
	if req.Action == "resolve" {
		resolved, err := s.store.ResolveAlarm(req.NodeID, req.AlarmType)
		if err != nil {
			http.Error(w, "自动消警失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		if resolved != nil {
			log.Printf("[告警中心] 收到业务组件 [%s] 故障自愈通知: 自动解除告警 [%s] (%s)",
				nodeName, resolved.AlarmType, resolved.Title)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "ok",
			"action":   "resolve",
			"resolved": resolved != nil,
		})
		return
	}

	alarm := &model.Alarm{
		NodeID:    req.NodeID,
		NodeName:  nodeName,
		NodeIP:    nodeIP,
		Component: "worker",
		AlarmType: req.AlarmType,
		Severity:  req.Severity,
		Title:     req.Title,
		Message:   req.Message,
	}

	created, err := s.store.CreateOrAggregateAlarm(alarm)
	if err != nil {
		http.Error(w, "保存告警失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	log.Printf("[告警中心] 收到业务组件 [%s] 异常告警: %s (级别: %s, 频次: %d)",
		nodeName, req.Title, req.Severity, created.Count)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "ok",
		"alarm":  created,
	})
}

// handleAlarms 获取告警列表
func (s *Server) handleAlarms(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "请先登录", http.StatusUnauthorized)
		return
	}

	statusFilter := r.URL.Query().Get("status")
	list, err := s.store.ListAlarms(statusFilter)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if list == nil {
		list = []*model.Alarm{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}

// handleAlarmSummary 获取告警全局指标统计 (未恢复数及各级别统计)
func (s *Server) handleAlarmSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil {
		http.Error(w, "请先登录", http.StatusUnauthorized)
		return
	}
	sum := s.store.GetAlarmSummary()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(sum)
}

// handleClearResolvedAlarms 一键清空已恢复告警
func (s *Server) handleClearResolvedAlarms(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil || !user.HasPermission(model.PermAlarmManage) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
		return
	}
	count, err := s.store.ClearResolvedAlarms()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.RecordAuditLog(r, user, "alarm", "clear_resolved", "all_resolved", "已恢复告警",
		fmt.Sprintf("清理历史已恢复告警 %d 条", count), "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"message": fmt.Sprintf("已成功清理 %d 条已恢复的历史告警", count),
		"count":   count,
	})
}

// handleAlarmItem 单条告警的操作 (确认、标记解决、删除)
func (s *Server) handleAlarmItem(w http.ResponseWriter, r *http.Request) {
	user, err := s.authenticate(r)
	if err != nil || user == nil || !user.HasPermission(model.PermAlarmManage) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
		return
	}

	path := strings.TrimPrefix(r.URL.Path, "/api/alarms/")
	parts := strings.Split(path, "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "缺少告警 ID", http.StatusBadRequest)
		return
	}
	alarmID := parts[0]

	if len(parts) == 2 {
		action := parts[1]
		if action == "ack" && r.Method == http.MethodPost {
			if err := s.store.AcknowledgeAlarm(alarmID); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			s.RecordAuditLog(r, user, "alarm", "ack", alarmID, "", "确认系统告警", "success", "", 0)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "告警已标记为已确认"})
			return
		} else if action == "resolve" && r.Method == http.MethodPost {
			if err := s.store.ManualResolveAlarm(alarmID); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			s.RecordAuditLog(r, user, "alarm", "resolve", alarmID, "", "手动解除系统告警", "success", "", 0)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "告警已标记为已解除"})
			return
		}
	}

	if r.Method == http.MethodDelete {
		if err := s.store.DeleteAlarm(alarmID); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, user, "alarm", "delete", alarmID, "", "删除系统告警", "success", "", 0)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "告警已删除"})
		return
	}

	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

// handleArchivePin 切换日志包锁定保护状态 (锁定后禁止自动生命周期清理和防误删)

func (s *Server) handleNodeMaintenance(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可调整节点维护状态", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		NodeID      string `json:"node_id"`
		Maintenance bool   `json:"maintenance"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	node, err := s.store.GetNode(req.NodeID)
	if err != nil || node == nil {
		http.Error(w, "目标节点不存在", http.StatusNotFound)
		return
	}

	mDesc := "设置节点维护模式(暂停新任务调度)"
	if req.Maintenance {
		node.Status = "maintenance"
		log.Printf("[Maintenance] 管理员 %s 将节点 %s (%s:%d) 置为维护模式 (Drain: 暂停新日志调度分配)",
			currentUser.Username, node.Name, node.IP, node.Port)
	} else {
		node.Status = "online"
		mDesc = "恢复节点上线(恢复新任务调度)"
		log.Printf("[Maintenance] 管理员 %s 将节点 %s (%s:%d) 恢复上线 (恢复新日志调度分配)",
			currentUser.Username, node.Name, node.IP, node.Port)
	}

	if err := s.store.SaveNode(node); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, currentUser, "node", "maintenance", node.ID, node.Name, mDesc, "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(node)
}

// handleAnalysisDiff 触发基准差分对比 (支持跨包对比、同包内多子包对比、同一文件不同时间段对比)
