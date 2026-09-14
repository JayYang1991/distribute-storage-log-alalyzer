package manager

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestDispatchUpgradeToWorkers(t *testing.T) {
	tempDataDir, err := os.MkdirTemp("", "test_cluster_upgrade_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDataDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDataDir
	cfg.ClusterToken = "cluster-secret-token"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	server := &Server{
		cfg:   cfg,
		store: st,
	}

	// 1. 模拟两个正常的 Worker 节点 (Worker 1 与 Worker 2)
	mockWorker1Called := false
	mockWorkerServer1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/upgrade" {
			if r.Header.Get("X-Cluster-Token") != cfg.ClusterToken {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			mockWorker1Called = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok","message":"Worker 1 upgraded"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorkerServer1.Close()

	mockWorker2Called := false
	mockWorkerServer2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/upgrade" {
			if r.Header.Get("X-Cluster-Token") != cfg.ClusterToken {
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			mockWorker2Called = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok","message":"Worker 2 upgraded"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorkerServer2.Close()

	url1, _ := url.Parse(mockWorkerServer1.URL)
	port1, _ := strconv.Atoi(url1.Port())

	url2, _ := url.Parse(mockWorkerServer2.URL)
	port2, _ := strconv.Atoi(url2.Port())

	// 注册 3 个不同状态的 Worker 节点
	// 节点 1: 业务计算节点 1
	_ = st.SaveNode(&model.Node{
		ID:            "worker-node-1",
		Name:          "计算节点 1",
		IP:            url1.Hostname(),
		Port:          port1,
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
	})

	// 节点 2: 业务计算节点 2
	_ = st.SaveNode(&model.Node{
		ID:            "worker-node-2",
		Name:          "计算节点 2",
		IP:            url2.Hostname(),
		Port:          port2,
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
	})

	// 节点 3: 无法连接的离线/宕机 Worker 节点 (本地未监听端口，立即拒绝连接无超时等待)
	_ = st.SaveNode(&model.Node{
		ID:            "unreachable-worker-3",
		Name:          "离线 Worker 3",
		IP:            "127.0.0.1",
		Port:          59999,
		Role:          "worker",
		Status:        "offline",
		LastHeartbeat: time.Now().Add(-10 * time.Minute),
	})

	// 构造测试二进制
	mockBinPath := filepath.Join(tempDataDir, "dist-log-analyzer")
	_ = os.WriteFile(mockBinPath, []byte("#!/bin/sh\necho ok\n"), 0755)

	// 执行协同分发升级
	results := server.dispatchUpgradeToWorkers(mockBinPath)

	if len(results) != 3 {
		t.Fatalf("预期返回 3 个节点的升级结果，实际返回: %d", len(results))
	}

	resultMap := make(map[string]WorkerUpgradeItem)
	for _, res := range results {
		resultMap[res.NodeID] = res
	}

	// 校验 Worker 1
	res1, ok := resultMap["worker-node-1"]
	if !ok || res1.Status != "success" {
		t.Errorf("Worker 1 升级状态异常: %+v", res1)
	}
	if !mockWorker1Called {
		t.Errorf("Worker 1 升级接口未被实际调用")
	}

	// 校验 Worker 2
	res2, ok := resultMap["worker-node-2"]
	if !ok || res2.Status != "success" {
		t.Errorf("Worker 2 升级状态异常: %+v", res2)
	}
	if !mockWorker2Called {
		t.Errorf("Worker 2 升级接口未被实际调用")
	}

	// 校验离线异常节点容错
	unreachRes, ok := resultMap["unreachable-worker-3"]
	if !ok || unreachRes.Status != "failed" {
		t.Errorf("不可达节点预期为 failed，实际为: %+v", unreachRes)
	}

	t.Logf("✔ 集群协同平滑升级分发测试全部通过: %+v", results)
}
