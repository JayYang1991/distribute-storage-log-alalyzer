package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupTestNodeUniqueServer(t *testing.T) (*Server, *store.Store, string, func()) {
	tmpDir, err := os.MkdirTemp("", "dist-log-node-unique-*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token"
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("初始化存储失败: %v", err)
	}

	srv := NewServer(cfg, st, nil)

	// 登录获取管理员 Token
	loginBody, _ := json.Marshal(map[string]string{
		"username": "admin",
		"password": "admin123",
	})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	loginRec := httptest.NewRecorder()
	srv.handleLogin(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		st.Close()
		os.RemoveAll(tmpDir)
		t.Fatalf("登录获取管理员 token 失败: %s", loginRec.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)

	cleanup := func() {
		st.Close()
		os.RemoveAll(tmpDir)
	}

	return srv, st, loginResp.Token, cleanup
}

// 1. 验证通过一键部署添加业务节点时，若 IP 和端口冲突则严格禁止重复添加
func TestNodeUniqueByIPAndPort_DeployRejectDuplicate(t *testing.T) {
	srv, st, token, cleanup := setupTestNodeUniqueServer(t)
	defer cleanup()

	// 预先存入一个正常在线的业务节点
	existingNode := &model.Node{
		ID:            "worker_existing_8081",
		Name:          "worker-node-1",
		IP:            "192.168.122.100",
		Port:          8081,
		Role:          "worker",
		Status:        "online",
		DiskDevice:    "/dev/vdb",
		MountPoint:    "/data/dist-log-storage/disk-vdb",
		JoinedAt:      time.Now(),
		LastHeartbeat: time.Now(),
	}
	if err := st.SaveNode(existingNode); err != nil {
		t.Fatalf("预设节点失败: %v", err)
	}

	// 模拟管理员发起一键部署，指定相同的 IP 和相同的服务端口 8081
	deployPayload := SSHDeployOptions{
		Host:        "192.168.122.100",
		Port:        22,
		WorkerPort:  8081,
		Username:    "jason",
		DiskDevices: []string{"/dev/vdc"},
	}
	body, _ := json.Marshal(deployPayload)
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleDeployWorker(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("重复添加相同 IP:Port 的节点期望返回 400 Bad Request, 实际返回: %d (响应: %s)", w.Code, w.Body.String())
	}

	if !strings.Contains(w.Body.String(), "禁止重复添加") || !strings.Contains(w.Body.String(), "192.168.122.100:8081") {
		t.Fatalf("错误提示未包含禁止重复添加或冲突地址: %s", w.Body.String())
	}
	t.Logf("✔ 重复部署拦截成功: %s", w.Body.String())
}

// 2. 验证多盘部署时，后续递增端口若与已有节点冲突，同样严格拦截
func TestNodeUniqueByIPAndPort_DeployMultiDiskRejectDuplicatePort(t *testing.T) {
	srv, st, token, cleanup := setupTestNodeUniqueServer(t)
	defer cleanup()

	// 预先存入 8082 端口的业务节点
	existingNode := &model.Node{
		ID:            "worker_existing_8082",
		Name:          "worker-node-2",
		IP:            "192.168.122.100",
		Port:          8082,
		Role:          "worker",
		Status:        "online",
		DiskDevice:    "/dev/vdc",
		MountPoint:    "/data/dist-log-storage/disk-vdc",
		JoinedAt:      time.Now(),
		LastHeartbeat: time.Now(),
	}
	if err := st.SaveNode(existingNode); err != nil {
		t.Fatalf("预设节点失败: %v", err)
	}

	// 尝试向该主机多盘部署 2 块盘，起始端口 8081，第二块盘将占用 8082 (与已有节点冲突)
	deployPayload := SSHDeployOptions{
		Host:        "192.168.122.100",
		Port:        22,
		WorkerPort:  8081,
		Username:    "jason",
		DiskDevices: []string{"/dev/vdb", "/dev/vdc"},
	}
	body, _ := json.Marshal(deployPayload)
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()

	srv.handleDeployWorker(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("多盘部署端口重叠期望返回 400, 实际返回: %d (响应: %s)", w.Code, w.Body.String())
	}

	if !strings.Contains(w.Body.String(), "192.168.122.100:8082") || !strings.Contains(w.Body.String(), "禁止重复添加") {
		t.Fatalf("错误响应未正确定位冲突端口 8082: %s", w.Body.String())
	}
	t.Logf("✔ 多盘部署端口冲突拦截成功: %s", w.Body.String())
}

// 3. 验证通过 POST /api/nodes 手动添加节点时以 IP 和端口为唯一标识
func TestNodeUniqueByIPAndPort_ManualAddWorker(t *testing.T) {
	srv, _, token, cleanup := setupTestNodeUniqueServer(t)
	defer cleanup()

	// 第一次添加 192.168.10.50:8081
	req1Body := `{"name":"test-worker-1","ip":"192.168.10.50","port":8081,"mount_point":"/data"}`
	req1 := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(req1Body))
	req1.Header.Set("Authorization", "Bearer "+token)
	w1 := httptest.NewRecorder()
	srv.handleNodes(w1, req1)

	if w1.Code != http.StatusOK {
		t.Fatalf("初次添加节点期望 200, 实际: %d, body: %s", w1.Code, w1.Body.String())
	}

	// 再次添加相同 IP 和相同端口 192.168.10.50:8081 (即使名称不同)
	req2Body := `{"name":"different-name","ip":"192.168.10.50","port":8081,"mount_point":"/data2"}`
	req2 := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(req2Body))
	req2.Header.Set("Authorization", "Bearer "+token)
	w2 := httptest.NewRecorder()
	srv.handleNodes(w2, req2)

	if w2.Code != http.StatusBadRequest {
		t.Fatalf("重复添加相同 IP:Port 期望 400, 实际: %d, body: %s", w2.Code, w2.Body.String())
	}
	if !strings.Contains(w2.Body.String(), "禁止重复添加") || !strings.Contains(w2.Body.String(), "192.168.10.50:8081") {
		t.Fatalf("错误提示不正确: %s", w2.Body.String())
	}
	t.Logf("✔ 手动添加重复 IP:Port 拦截成功: %s", w2.Body.String())

	// 添加不同端口 192.168.10.50:8082 期望成功
	req3Body := `{"name":"test-worker-2","ip":"192.168.10.50","port":8082,"mount_point":"/data3"}`
	req3 := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(req3Body))
	req3.Header.Set("Authorization", "Bearer "+token)
	w3 := httptest.NewRecorder()
	srv.handleNodes(w3, req3)

	if w3.Code != http.StatusOK {
		t.Fatalf("不同端口添加期望 200, 实际: %d, body: %s", w3.Code, w3.Body.String())
	}

	// 添加不同 IP 192.168.10.51:8081 期望成功
	req4Body := `{"name":"test-worker-3","ip":"192.168.10.51","port":8081,"mount_point":"/data4"}`
	req4 := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(req4Body))
	req4.Header.Set("Authorization", "Bearer "+token)
	w4 := httptest.NewRecorder()
	srv.handleNodes(w4, req4)

	if w4.Code != http.StatusOK {
		t.Fatalf("不同 IP 添加期望 200, 实际: %d, body: %s", w4.Code, w4.Body.String())
	}
	t.Logf("✔ 不同 IP 或端口正常添加通过！")
}

// 4. 验证心跳上报时以 IP 和端口为唯一标识维护节点，杜绝生成多余同地址节点
func TestNodeUniqueByIPAndPort_HeartbeatUnification(t *testing.T) {
	srv, st, _, cleanup := setupTestNodeUniqueServer(t)
	defer cleanup()

	// 预先注册一个节点，其 ID 为 worker_initial_id
	initNode := &model.Node{
		ID:         "worker_initial_id",
		Name:       "node-alpha",
		IP:         "10.0.0.88",
		Port:       9001,
		Role:       "worker",
		Status:     "online",
		DiskDevice: "/dev/sdb",
		JoinedAt:   time.Now(),
	}
	_ = st.SaveNode(initNode)

	// 模拟 Worker 上报心跳，上报中包含不同的临时 Node ID，但 IP 和 Port 保持 10.0.0.88:9001
	hbNode := model.Node{
		ID:       "worker_random_reported_id_12345",
		IP:       "10.0.0.88",
		Port:     9001,
		Role:     "worker",
		Resource: model.SystemResource{CPUPercent: 12.5},
	}
	hbBody, _ := json.Marshal(hbNode)
	hbReq := httptest.NewRequest(http.MethodPost, "/api/cluster/heartbeat", bytes.NewReader(hbBody))
	hbReq.Header.Set("X-Cluster-Token", "test-cluster-token")
	wHb := httptest.NewRecorder()

	srv.handleClusterHeartbeat(wHb, hbReq)

	if wHb.Code != http.StatusOK {
		t.Fatalf("心跳期望 200, 实际: %d", wHb.Code)
	}

	// 检查存储中的所有节点，验证总节点数仍然只有 1 个，未发生重复创建
	nodes, err := st.ListNodes()
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	var workerCount int
	for _, n := range nodes {
		if n.Role == "worker" {
			workerCount++
			if n.IP != "10.0.0.88" || n.Port != 9001 {
				t.Fatalf("意外节点地址: %s:%d", n.IP, n.Port)
			}
		}
	}
	if workerCount != 1 {
		t.Fatalf("心跳应以 IP+Port 唯一复用节点，期望 1 个 worker, 实际: %d", workerCount)
	}
	t.Logf("✔ 心跳统一以 IP+Port 标识节点测试通过！")
}

// 5. 验证节点注销后重新部署，心跳不会返回 410 Gone 且能成功从 installing 过渡为 online
func TestNodeDecommissionAndRedeploy_HeartbeatSuccess(t *testing.T) {
	srv, st, token, cleanup := setupTestNodeUniqueServer(t)
	defer cleanup()

	// 步骤 1: 创建并注销一个旧节点
	oldNodeID := "worker_oldname_8081"
	oldNode := &model.Node{
		ID:         oldNodeID,
		Name:       "old-worker",
		IP:         "192.168.1.120",
		Port:       8081,
		Role:       "worker",
		Status:     "online",
		DiskDevice: "/dev/sdb",
		JoinedAt:   time.Now(),
	}
	_ = st.SaveNode(oldNode)

	// 执行注销
	if err := st.DecommissionNode(oldNodeID); err != nil {
		t.Fatalf("注销旧节点失败: %v", err)
	}
	if !st.IsNodeDecommissioned(oldNodeID) {
		t.Fatalf("期望节点被标记为注销")
	}

	// 验证未重新部署前，旧节点心跳会被 410 Gone 拒绝
	hbBody, _ := json.Marshal(model.Node{
		ID:   oldNodeID,
		IP:   "192.168.1.120",
		Port: 8081,
		Role: "worker",
	})
	hbReq := httptest.NewRequest(http.MethodPost, "/api/cluster/heartbeat", bytes.NewReader(hbBody))
	hbReq.Header.Set("X-Cluster-Token", "test-cluster-token")
	wHb := httptest.NewRecorder()
	srv.handleClusterHeartbeat(wHb, hbReq)
	if wHb.Code != http.StatusGone {
		t.Fatalf("注销后旧心跳期望 410 Gone, 实际: %d", wHb.Code)
	}

	// 步骤 2: 模拟界面一键部署 (创建 installing 占位节点，并清除注销黑名单)
	deployHost := "192.168.1.120"
	deployPort := 8081
	_ = st.ClearDecommissionedByAddr(deployHost, deployPort)
	placeholderID := "node_192_168_1_120"
	_ = st.ClearDecommissionedNode(placeholderID)
	placeholderNode := &model.Node{
		ID:            placeholderID,
		Name:          "worker-192-168-1-120",
		IP:            deployHost,
		Port:          deployPort,
		Role:          "worker",
		Status:        "installing",
		JoinedAt:      time.Now(),
		LastHeartbeat: time.Now(),
	}
	_ = st.SaveNode(placeholderNode)

	// 步骤 3: 模拟 Worker 真实启动上报心跳（真实 Worker ID 形如 worker_worker-192-168-1-120-sdb_8081）
	realWorkerID := "worker_worker-192-168-1-120-sdb_8081"
	realHbBody, _ := json.Marshal(model.Node{
		ID:   realWorkerID,
		Name: "worker-192-168-1-120-sdb",
		IP:   deployHost,
		Port: deployPort,
		Role: "worker",
	})
	realHbReq := httptest.NewRequest(http.MethodPost, "/api/cluster/heartbeat", bytes.NewReader(realHbBody))
	realHbReq.Header.Set("X-Cluster-Token", "test-cluster-token")
	wRealHb := httptest.NewRecorder()
	srv.handleClusterHeartbeat(wRealHb, realHbReq)

	if wRealHb.Code != http.StatusOK {
		t.Fatalf("重新部署节点心跳期望 200 OK (不可被注销逻辑拦截导致 410), 实际: %d, body: %s", wRealHb.Code, wRealHb.Body.String())
	}

	// 步骤 4: 验证临时占位节点已被清理，真实 Worker 节点状态变为 online 且正常存入
	_, errPlaceholder := st.GetNode(placeholderID)
	if errPlaceholder == nil {
		t.Fatalf("占位节点 %s 期望已被删除清理", placeholderID)
	}

	actualNode, errActual := st.GetNodeByAddr(deployHost, deployPort)
	if errActual != nil || actualNode == nil {
		t.Fatalf("按地址查询真实节点失败: %v", errActual)
	}
	if actualNode.ID != realWorkerID {
		t.Fatalf("期望节点 ID 为 %s, 实际: %s", realWorkerID, actualNode.ID)
	}
	if actualNode.Status != "online" {
		t.Fatalf("期望节点状态自动过渡为 online, 实际: %s", actualNode.Status)
	}

	// 步骤 5: 验证通过 handleNodes 重新添加已注销节点同样成功解禁
	_ = st.DecommissionNode(realWorkerID)
	addReqBody := `{"name":"worker-readded","ip":"192.168.1.120","port":8081,"mount_point":"/data"}`
	addReq := httptest.NewRequest(http.MethodPost, "/api/nodes", strings.NewReader(addReqBody))
	addReq.Header.Set("Authorization", "Bearer "+token)
	wAdd := httptest.NewRecorder()
	srv.handleNodes(wAdd, addReq)
	if wAdd.Code != http.StatusOK {
		t.Fatalf("重新添加节点期望 200 OK, 实际: %d, body: %s", wAdd.Code, wAdd.Body.String())
	}

	// 重新发送心跳期望 200 OK
	reHbReq := httptest.NewRequest(http.MethodPost, "/api/cluster/heartbeat", bytes.NewReader(realHbBody))
	reHbReq.Header.Set("X-Cluster-Token", "test-cluster-token")
	wReHb := httptest.NewRecorder()
	srv.handleClusterHeartbeat(wReHb, reHbReq)
	if wReHb.Code != http.StatusOK {
		t.Fatalf("重新添加后心跳期望 200 OK, 实际: %d", wReHb.Code)
	}

	t.Logf("✔ 节点注销后重新部署/添加并成功上报心跳测试全部通过！")
}

func TestNodeLogs_ProxyAndInstallLog(t *testing.T) {
	srv, st, token, cleanup := setupTestNodeUniqueServer(t)
	defer cleanup()

	// 1. 模拟一个带有安装日志的 Worker 节点
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/logs" {
			token := r.Header.Get("X-Cluster-Token")
			if token != "test-cluster-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("2026-10-08 19:10:00 [Worker Proxy Test] Running ok"))
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorker.Close()

	// 从 mockWorker URL 中提取 IP 和端口
	parts := strings.Split(strings.TrimPrefix(mockWorker.URL, "http://"), ":")
	workerIP := parts[0]
	workerPort := 0
	if len(parts) > 1 {
		_, _ = strings.NewReader(parts[1]).Read(nil)
		var p int
		for _, c := range parts[1] {
			p = p*10 + int(c-'0')
		}
		workerPort = p
	}

	node := &model.Node{
		ID:         "worker-test-logs",
		Name:       "Worker-With-Logs",
		IP:         workerIP,
		Port:       workerPort,
		Role:       "worker",
		Status:     "online",
		InstallLog: "[Install Trace] Format completed, worker service active",
	}
	_ = st.SaveNode(node)

	// 2. 测试获取安装日志: GET /api/nodes/{id}/logs?type=install
	reqInstall := httptest.NewRequest(http.MethodGet, "/api/nodes/worker-test-logs/logs?type=install", nil)
	reqInstall.Header.Set("Authorization", "Bearer "+token)
	recInstall := httptest.NewRecorder()
	srv.handleNodeItem(recInstall, reqInstall)
	if recInstall.Code != http.StatusOK {
		t.Fatalf("expected 200 for install logs, got %d", recInstall.Code)
	}
	if !strings.Contains(recInstall.Body.String(), "[Install Trace]") {
		t.Fatalf("expected install log content, got: %s", recInstall.Body.String())
	}

	// 3. 测试获取运行日志（代理到 Worker）: GET /api/nodes/{id}/logs?type=service
	reqService := httptest.NewRequest(http.MethodGet, "/api/nodes/worker-test-logs/logs?type=service", nil)
	reqService.Header.Set("Authorization", "Bearer "+token)
	recService := httptest.NewRecorder()
	srv.handleNodeItem(recService, reqService)
	if recService.Code != http.StatusOK {
		t.Fatalf("expected 200 for proxy service logs, got %d", recService.Code)
	}
	if !strings.Contains(recService.Body.String(), "[Worker Proxy Test]") {
		t.Fatalf("expected proxy worker log output, got: %s", recService.Body.String())
	}
}

func TestCheckPorts_OccupiedAndRecommendation(t *testing.T) {
	srv, st, token, cleanup := setupTestNodeUniqueServer(t)
	defer cleanup()

	// 1. 本地启动一个模拟已监听端口的 TCP Server (模拟目标主机端口被物理占用)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("创建本地监听失败: %v", err)
	}
	defer ln.Close()

	occupiedPort := ln.Addr().(*net.TCPAddr).Port

	// 2. 存入一个集群内已占用节点
	clusterPort := occupiedPort + 1
	_ = st.SaveNode(&model.Node{
		ID:     "cluster-node-occ",
		Name:   "Occupied-In-Cluster",
		IP:     "127.0.0.1",
		Port:   clusterPort,
		Role:   "worker",
		Status: "online",
	})

	// 3. 测试端口检测接口: POST /api/nodes/check-ports
	checkBody, _ := json.Marshal(map[string]any{
		"host":        "127.0.0.1",
		"port":        22,
		"check_ports": []int{occupiedPort, clusterPort},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/check-ports", bytes.NewReader(checkBody))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.handleCheckPorts(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from handleCheckPorts, got %d, body: %s", rec.Code, rec.Body.String())
	}

	var res CheckRemotePortsResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}

	if res.AllAvailable {
		t.Fatalf("expected AllAvailable=false when ports are occupied, got true")
	}
	if len(res.Conflicts) < 2 {
		t.Fatalf("expected at least 2 conflicts (TCP listen & cluster db), got %d", len(res.Conflicts))
	}
	if res.RecommendedPort <= 0 || res.RecommendedPort == occupiedPort || res.RecommendedPort == clusterPort {
		t.Fatalf("expected valid non-conflicting recommended port, got %d", res.RecommendedPort)
	}

	// 4. 测试 handleDeployWorker 被占用时直接拦截 (返回 400 Bad Request)
	deployBody, _ := json.Marshal(map[string]any{
		"host":         "127.0.0.1",
		"port":         22,
		"worker_port":  occupiedPort,
		"username":     "test",
		"disk_devices": []string{"/dev/sdb"},
	})
	depReq := httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", bytes.NewReader(deployBody))
	depReq.Header.Set("Authorization", "Bearer "+token)
	depRec := httptest.NewRecorder()
	srv.handleDeployWorker(depRec, depReq)

	if depRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request when deploying on occupied port, got %d, body: %s", depRec.Code, depRec.Body.String())
	}
	if !strings.Contains(depRec.Body.String(), "端口占用拦截") {
		t.Fatalf("expected error message to contain '端口占用拦截', got: %s", depRec.Body.String())
	}
}

// 7. 测试并发安全日志写入器与多 Worker 并发初始化执行器
func TestParallelWorkerDeploy_LogWriterAndSafety(t *testing.T) {
	var buf bytes.Buffer
	sw := newSafeLogWriter(&buf)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sw.Printf("[SSH Deploy] [disk-sd%c:%d] 正在处理物理磁盘...\n", 'a'+idx, 8080+idx)
		}(i)
	}
	wg.Wait()

	out := buf.String()
	for i := 0; i < 20; i++ {
		expectedTag := fmt.Sprintf("[disk-sd%c:%d]", 'a'+i, 8080+i)
		if !strings.Contains(out, expectedTag) {
			t.Errorf("缺少并发日志输出标签: %s", expectedTag)
		}
	}
}



