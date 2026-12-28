package agentcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosisclient"
)

func TestResolveRelayEndpoint(t *testing.T) {
	tests := []struct {
		input       string
		defaultPort int
		expected    string
		expectErr   bool
	}{
		{"192.168.1.100", 8090, "http://192.168.1.100:8090", false},
		{"192.168.1.100:9000", 8090, "http://192.168.1.100:9000", false},
		{"http://10.0.0.1:8088", 8090, "http://10.0.0.1:8088", false},
		{"https://relay.company.internal:8443", 8090, "https://relay.company.internal:8443", false},
		{"https://relay.company.internal", 8090, "https://relay.company.internal:8090", false},
		{"", 8090, "", true},
		{"   ", 8090, "", true},
		{"http://", 8090, "", true},
	}

	for _, tc := range tests {
		got, err := diagnosisclient.ResolveRelayEndpoint(tc.input, tc.defaultPort)
		if tc.expectErr {
			if err == nil {
				t.Errorf("ResolveRelayEndpoint(%q) expected error, got nil", tc.input)
			}
		} else {
			if err != nil {
				t.Errorf("ResolveRelayEndpoint(%q) unexpected error: %v", tc.input, err)
			}
			if got != tc.expected {
				t.Errorf("ResolveRelayEndpoint(%q) = %q, expected %q", tc.input, got, tc.expected)
			}
		}
	}
}

func TestForwardingRouterUnit(t *testing.T) {
	router := NewForwardingRouter()

	// 1. Identification via JSON body registration
	regBody := []byte(`{"client_id":"client-alpha","name":"Alpha Node","platform":"linux/amd64","client_version":"v1.0.0"}`)
	reqReg := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/register", bytes.NewReader(regBody))
	reqReg.RemoteAddr = "192.168.1.10:45678"

	id, _ := router.IdentifyClient(reqReg, regBody)
	if id != "client-alpha" {
		t.Fatalf("expected client-alpha, got %s", id)
	}

	router.RecordRequest(id, reqReg.RemoteAddr, "/api/diagnosis/client/register", int64(len(regBody)))

	// Simulate manager response for registration with token
	token := "rt-token-alpha-secret-12345678"
	tokenHash := sha256.Sum256([]byte(token))
	regResp := fmt.Sprintf(`{"id":"client-alpha","name":"Alpha Node","approved":true,"token":"%s","runtime":{"id":"client-alpha","name":"Alpha Node","platform":"linux/amd64","client_version":"v1.0.0"}}`, token)
	router.RecordResponse(id, "/api/diagnosis/client/register", 200, int64(len(regResp)), []byte(regResp), regBody)

	routes := router.GetRoutes()
	if len(routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(routes))
	}
	if routes[0].ClientID != "client-alpha" || routes[0].Name != "Alpha Node" {
		t.Errorf("route metadata mismatch: %+v", routes[0])
	}
	if routes[0].TokenHash != hex.EncodeToString(tokenHash[:]) {
		t.Errorf("expected token hash %s, got %s", hex.EncodeToString(tokenHash[:]), routes[0].TokenHash)
	}

	// 2. Identification via Authorization Bearer
	claimReq := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/claim", bytes.NewReader([]byte("{}")))
	claimReq.Header.Set("Authorization", "Bearer "+token)
	claimReq.RemoteAddr = "192.168.1.10:45678"

	id2, hash2 := router.IdentifyClient(claimReq, []byte("{}"))
	if id2 != "client-alpha" {
		t.Fatalf("expected client-alpha identified via token, got %s", id2)
	}
	if hash2 != hex.EncodeToString(tokenHash[:]) {
		t.Fatalf("expected token hash %s, got %s", hex.EncodeToString(tokenHash[:]), hash2)
	}

	router.RecordRequest(id2, claimReq.RemoteAddr, "/api/diagnosis/client/claim", 2)
	// Simulate manager assigning task run-999
	claimResp := `{"job_id":"job-1","run":{"id":"run-999"}}`
	router.RecordResponse(id2, "/api/diagnosis/client/claim", 200, int64(len(claimResp)), []byte(claimResp), []byte("{}"))

	routes = router.GetRoutes()
	if len(routes[0].ActiveTasks) != 1 || routes[0].ActiveTasks[0] != "run-999" {
		t.Fatalf("expected active task run-999, got %+v", routes[0].ActiveTasks)
	}

	// 3. Complete task
	compReq := []byte(`{"job_id":"job-1","run_id":"run-999","result":{"summary":"fixed"}}`)
	reqComp := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/complete", bytes.NewReader(compReq))
	reqComp.Header.Set("Authorization", "Bearer "+token)
	router.RecordRequest(id2, reqComp.RemoteAddr, "/api/diagnosis/client/complete", int64(len(compReq)))
	router.RecordResponse(id2, "/api/diagnosis/client/complete", 200, 2, []byte("{}"), compReq)

	routes = router.GetRoutes()
	if len(routes[0].ActiveTasks) != 0 {
		t.Fatalf("expected active tasks to be empty, got %+v", routes[0].ActiveTasks)
	}
	if routes[0].RequestCount != 3 {
		t.Fatalf("expected request count 3, got %d", routes[0].RequestCount)
	}
}

func TestForwardingRouterConcurrency(t *testing.T) {
	router := NewForwardingRouter()
	const clientCount = 10
	const opsPerClient = 20

	var wg sync.WaitGroup
	wg.Add(clientCount)

	for c := 0; c < clientCount; c++ {
		go func(clientIdx int) {
			defer wg.Done()
			cID := fmt.Sprintf("client-%02d", clientIdx)
			addr := fmt.Sprintf("192.168.1.%d:5000", clientIdx+1)
			token := fmt.Sprintf("token-for-%s", cID)

			// Register
			regReq := []byte(fmt.Sprintf(`{"client_id":%q}`, cID))
			router.RecordRequest(cID, addr, "/api/diagnosis/client/register", int64(len(regReq)))
			regResp := []byte(fmt.Sprintf(`{"id":%q,"token":%q}`, cID, token))
			router.RecordResponse(cID, "/api/diagnosis/client/register", 200, int64(len(regResp)), regResp, regReq)

			for op := 0; op < opsPerClient; op++ {
				runID := fmt.Sprintf("run-%02d-%d", clientIdx, op)
				// Claim
				router.RecordRequest(cID, addr, "/api/diagnosis/client/claim", 2)
				claimResp := []byte(fmt.Sprintf(`{"job_id":"j","run":{"id":%q}}`, runID))
				router.RecordResponse(cID, "/api/diagnosis/client/claim", 200, int64(len(claimResp)), claimResp, []byte("{}"))

				// Heartbeat
				router.RecordRequest(cID, addr, "/api/diagnosis/client/heartbeat", 100)
				router.RecordResponse(cID, "/api/diagnosis/client/heartbeat", 200, 2, []byte("{}"), nil)

				// Complete
				compReq := []byte(fmt.Sprintf(`{"run_id":%q}`, runID))
				router.RecordRequest(cID, addr, "/api/diagnosis/client/complete", int64(len(compReq)))
				router.RecordResponse(cID, "/api/diagnosis/client/complete", 200, 2, []byte("{}"), compReq)
			}
		}(c)
	}

	wg.Wait()

	if router.RouteCount() != clientCount {
		t.Fatalf("expected %d routes, got %d", clientCount, router.RouteCount())
	}
	routes := router.GetRoutes()
	for _, r := range routes {
		if len(r.ActiveTasks) != 0 {
			t.Errorf("client %s should have 0 active tasks, got %d", r.ClientID, len(r.ActiveTasks))
		}
		expectedReqs := int64(1 + opsPerClient*3)
		if r.RequestCount != expectedReqs {
			t.Errorf("client %s expected %d requests, got %d", r.ClientID, expectedReqs, r.RequestCount)
		}
	}
}

func TestRelayServerEndToEndMultiClient(t *testing.T) {
	// 1. Set up a Mock Manager Server
	var managerMu sync.Mutex
	registeredClients := make(map[string]bool)
	forwardedHeaders := make(map[string]string)
	clientTasks := make(map[string]string)
	materializationHit := false

	mockManager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		managerMu.Lock()
		defer managerMu.Unlock()

		forwardedFor := r.Header.Get("X-Forwarded-For")
		clientID := r.Header.Get("X-Client-ID")
		if clientID != "" {
			forwardedHeaders[clientID] = forwardedFor
		}

		path := r.URL.Path
		switch {
		case strings.HasSuffix(path, "/register"):
			var body struct {
				ClientID string `json:"client_id"`
				Name     string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			registeredClients[body.ClientID] = true
			token := "token-for-" + body.ClientID
			resp := map[string]interface{}{
				"id":       body.ClientID,
				"name":     body.Name,
				"approved": true,
				"token":    token,
				"runtime": map[string]interface{}{
					"id":             body.ClientID,
					"name":           body.Name,
					"platform":       "linux/amd64",
					"client_version": "v1.2.3",
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)

		case strings.HasSuffix(path, "/claim"):
			auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer token-for-")
			if auth != "" {
				runID := "run-" + auth
				clientTasks[auth] = runID
				task := map[string]interface{}{
					"job_id": "job-" + auth,
					"run": map[string]interface{}{
						"id": runID,
					},
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(task)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("null"))

		case strings.HasSuffix(path, "/heartbeat"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))

		case strings.HasSuffix(path, "/tool"):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"output":"command succeeded"}`))

		case strings.HasSuffix(path, "/complete"):
			var comp struct {
				RunID string `json:"run_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&comp)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"acknowledged":true}`))

		case strings.Contains(path, "/materializations/mat-test-123/content"):
			materializationHit = true
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("sample-materialized-log-data-content"))

		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer mockManager.Close()

	// 2. Set up the RelayServer (listening on random available port :0)
	relay := NewRelayServer(mockManager.URL, "127.0.0.1:0", nil)
	if err := relay.Start(); err != nil {
		t.Fatalf("failed to start relay server: %v", err)
	}
	defer func() { _ = relay.Shutdown(context.Background()) }()

	relayAddr := relay.Addr()

	// 3. Create 3 concurrent downstream clients that configure relay_ip
	const clientCount = 3
	var wg sync.WaitGroup
	wg.Add(clientCount)

	for i := 1; i <= clientCount; i++ {
		go func(idx int) {
			defer wg.Done()
			clientID := fmt.Sprintf("downstream-node-%02d", idx)
			tempDir := t.TempDir()

			// Configure client with relay_ip pointing to relay server
			cfg := Config{
				RelayIP:         relayAddr,
				StateDir:        tempDir,
				DefaultExecutor: "codex",
				Executors: []diagnosisclient.Executor{
					{ID: "codex", Kind: "codex", Command: "codex"},
				},
			}

			client := cfg.Client(tempDir+"/config.json", "v1.2.3")
			if err := client.Validate(); err != nil {
				t.Errorf("[%s] client validation failed: %v", clientID, err)
				return
			}

			// Pre-seed registration identity to get predictable ClientID
			idData, _ := json.Marshal(map[string]string{
				"client_id":        clientID,
				"registration_key": "reg-key-" + clientID,
			})
			_ = osWriteFile(tempDir+"/registration_identity.json", idData)

			// Step 1: Register via Relay
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			rt, err := client.Register(ctx)
			if err != nil {
				t.Errorf("[%s] registration through relay failed: %v", clientID, err)
				return
			}
			if rt.ID != clientID {
				t.Errorf("[%s] expected ID %s, got %s", clientID, clientID, rt.ID)
			}
			if client.Token != "token-for-"+clientID {
				t.Errorf("[%s] expected token token-for-%s, got %s", clientID, clientID, client.Token)
			}

			// Step 2: Claim Task via Relay
			var task *diagnosisclient.ActiveTask
			// We can invoke an HTTP call using client's internal call method via reflection or direct HTTP test
			// Or test tool call & materialization download directly through relay
			reqTool, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://%s/api/diagnosis/client/tool", relayAddr), strings.NewReader(`{"name":"read_log"}`))
			if err != nil {
				t.Errorf("[%s] tool request creation failed: %v", clientID, err)
				return
			}
			reqTool.Header.Set("Authorization", "Bearer "+client.Token)
			reqTool.Header.Set("Content-Type", "application/json")
			reqTool.Header.Set("X-Client-ID", clientID)

			respTool, err := http.DefaultClient.Do(reqTool)
			if err != nil || respTool.StatusCode != 200 {
				t.Errorf("[%s] tool execution through relay failed: status %v, err: %v", clientID, respTool.StatusCode, err)
				return
			}
			respTool.Body.Close()

			_ = task
		}(i)
	}

	wg.Wait()

	// 4. Test streaming materialization download through relay
	reqMat, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://%s/api/diagnosis/client/materializations/mat-test-123/content", relayAddr), nil)
	if err != nil {
		t.Fatalf("failed to create materialization request: %v", err)
	}
	reqMat.Header.Set("Authorization", "Bearer token-for-downstream-node-01")
	reqMat.Header.Set("X-Client-ID", "downstream-node-01")

	respMat, err := http.DefaultClient.Do(reqMat)
	if err != nil || respMat.StatusCode != 200 {
		t.Fatalf("materialization download failed: status %v, err %v", respMat.StatusCode, err)
	}
	matContent, _ := io.ReadAll(respMat.Body)
	respMat.Body.Close()

	if string(matContent) != "sample-materialized-log-data-content" {
		t.Fatalf("materialization content mismatch: got %q", string(matContent))
	}
	if !materializationHit {
		t.Fatalf("materialization was not hit on mock manager")
	}

	// 5. Verify ForwardingRouter contains recorded routes
	routes := relay.Router.GetRoutes()
	if len(routes) != 3 {
		t.Fatalf("expected 3 routes recorded in relay, got %d", len(routes))
	}

	managerMu.Lock()
	defer managerMu.Unlock()
	if len(registeredClients) != 3 {
		t.Fatalf("expected 3 registered clients on manager, got %d", len(registeredClients))
	}
	for i := 1; i <= 3; i++ {
		cID := fmt.Sprintf("downstream-node-%02d", i)
		if !registeredClients[cID] {
			t.Errorf("client %s was not registered on manager", cID)
		}
		if forwardedHeaders[cID] == "" {
			t.Errorf("X-Forwarded-For was not preserved for client %s", cID)
		}
	}
}

func osWriteFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func TestRelayConfigPersistence(t *testing.T) {
	tempFile := t.TempDir() + "/config.json"
	cfg := Config{
		ManagerURL:       "https://manager.company.internal",
		RelayIP:          "192.168.1.80:8090",
		EnableForwarding: true,
		ForwardPort:      9090,
		ForwardListen:    "0.0.0.0",
		DefaultExecutor:  "codex",
		Executors: []diagnosisclient.Executor{{
			ID:      "codex",
			Kind:    "codex",
			Command: "codex",
		}},
	}

	if err := SaveConfig(tempFile, cfg); err != nil {
		t.Fatalf("failed to save config: %v", err)
	}

	loaded, err := LoadConfig(tempFile)
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}

	if !loaded.EnableForwarding {
		t.Errorf("expected EnableForwarding to be true")
	}
	if loaded.RelayIP != "192.168.1.80:8090" {
		t.Errorf("expected RelayIP %s, got %s", cfg.RelayIP, loaded.RelayIP)
	}
	if loaded.ForwardPort != 9090 {
		t.Errorf("expected ForwardPort 9090, got %d", loaded.ForwardPort)
	}
	if loaded.GetForwardPort() != 9090 {
		t.Errorf("expected GetForwardPort() 9090, got %d", loaded.GetForwardPort())
	}
	if loaded.GetForwardListen() != "0.0.0.0" {
		t.Errorf("expected GetForwardListen() 0.0.0.0, got %s", loaded.GetForwardListen())
	}

	// Test default ports
	var emptyCfg Config
	if emptyCfg.GetForwardPort() != 8090 {
		t.Errorf("expected default forward port 8090, got %d", emptyCfg.GetForwardPort())
	}
	if emptyCfg.GetForwardListen() != "0.0.0.0" {
		t.Errorf("expected default forward listen 0.0.0.0, got %s", emptyCfg.GetForwardListen())
	}
}

func TestProtocolDiscoveryDoesNotCreateRelayClientRoute(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"context_protocol_version":2}`) }))
	defer upstream.Close()
	relay := NewRelayServer(upstream.URL, "127.0.0.1:0", nil)
	request := httptest.NewRequest(http.MethodGet, "/api/diagnosis/client/capabilities", nil)
	response := httptest.NewRecorder()
	relay.handleForward(response, request)
	if response.Code != 200 {
		t.Fatal(response.Code, response.Body)
	}
	if len(relay.Router.GetRoutes()) != 0 {
		t.Fatal("capability metadata created phantom client route")
	}
}

func TestForwardingRouter_PruneStale(t *testing.T) {
	router := NewForwardingRouter()
	now := time.Now().UTC()

	// 添加一个过期路由 (25小时前)
	router.RecordRequest("stale-client", "192.168.1.20:5000", "/api/diagnosis/client/heartbeat", 100)
	router.mu.Lock()
	router.routes["stale-client"].LastSeen = now.Add(-25 * time.Hour)
	router.routes["stale-client"].ActiveTasks = []string{"run-stale-1"}
	router.runToClient["run-stale-1"] = "stale-client"
	router.mu.Unlock()

	// 添加一个活跃路由 (10分钟前)
	router.RecordRequest("active-client", "192.168.1.21:5000", "/api/diagnosis/client/heartbeat", 100)
	router.mu.Lock()
	router.routes["active-client"].LastSeen = now.Add(-10 * time.Minute)
	router.mu.Unlock()

	pruned := router.PruneStale(now)
	if pruned != 1 {
		t.Fatalf("expected 1 pruned route, got %d", pruned)
	}

	routes := router.GetRoutes()
	if len(routes) != 1 || routes[0].ClientID != "active-client" {
		t.Fatalf("expected only active-client to remain, got %+v", routes)
	}
	router.mu.RLock()
	if _, exists := router.runToClient["run-stale-1"]; exists {
		router.mu.RUnlock()
		t.Fatalf("expected run-stale-1 mapping to be cleaned")
	}
	router.mu.RUnlock()
}

func TestForwardingRouter_XClientID_NATIsolation(t *testing.T) {
	router := NewForwardingRouter()

	// 模拟同一个 NAT 网关出口 IP: 192.168.10.2
	req1, _ := http.NewRequest(http.MethodPost, "http://relay/api/diagnosis/client/heartbeat", nil)
	req1.RemoteAddr = "192.168.10.2:40001"
	req1.Header.Set("X-Client-ID", "worker-node-A")

	req2, _ := http.NewRequest(http.MethodPost, "http://relay/api/diagnosis/client/heartbeat", nil)
	req2.RemoteAddr = "192.168.10.2:40002"
	req2.Header.Set("X-Client-ID", "worker-node-B")

	cid1, _ := router.IdentifyClient(req1, nil)
	cid2, _ := router.IdentifyClient(req2, nil)

	if cid1 != "worker-node-A" {
		t.Fatalf("expected worker-node-A, got %s", cid1)
	}
	if cid2 != "worker-node-B" {
		t.Fatalf("expected worker-node-B, got %s", cid2)
	}

	router.RecordRequest(cid1, req1.RemoteAddr, "/heartbeat", 50)
	router.RecordRequest(cid2, req2.RemoteAddr, "/heartbeat", 60)

	routes := router.GetRoutes()
	if len(routes) != 2 {
		t.Fatalf("expected 2 isolated routes under same NAT IP, got %d", len(routes))
	}
}

func TestResolveRelayEndpoints_MultiAndFailover(t *testing.T) {
	// 1. 测试多地址解析
	raw := "192.168.1.10:8090, 192.168.1.11:8090, http://192.168.1.12:9000 "
	endpoints, err := diagnosisclient.ResolveRelayEndpoints(raw, 8090)
	if err != nil {
		t.Fatalf("unexpected error resolving endpoints: %v", err)
	}
	if len(endpoints) != 3 {
		t.Fatalf("expected 3 endpoints, got %d", len(endpoints))
	}
	if endpoints[0] != "http://192.168.1.10:8090" || endpoints[1] != "http://192.168.1.11:8090" || endpoints[2] != "http://192.168.1.12:9000" {
		t.Fatalf("unexpected endpoints: %+v", endpoints)
	}

	// 2. 测试 Client 自动 Failover 轮转
	// 创建一个挂掉的 Relay 1 (返回 502 Bad Gateway)
	badRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway upstream down", http.StatusBadGateway)
	}))
	defer badRelay.Close()

	// 创建一个正常的 Relay 2 (返回 200 OK)
	goodRelay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"runtime-good","approved":true}`)
	}))
	defer goodRelay.Close()

	// 客户端配置包含 badRelay 与 goodRelay
	multiRelayConfig := fmt.Sprintf("%s, %s", strings.TrimPrefix(badRelay.URL, "http://"), strings.TrimPrefix(goodRelay.URL, "http://"))
	client := &diagnosisclient.Client{
		RelayIP:    multiRelayConfig,
		ManagerURL: "http://manager.placeholder.internal",
		Token:      "test-token",
		WorkDir:    t.TempDir(),
		Executors: []diagnosisclient.Executor{
			{ID: "mock", Kind: "command", Command: "echo"},
		},
	}
	if err := client.Validate(); err != nil {
		t.Fatalf("client validate failed: %v", err)
	}

	// 发起调用，期望首选中转节点失败后自动切到备选中转节点并成功返回！
	rt, err := client.Register(context.Background())
	if err != nil {
		t.Fatalf("client call with multi-relay failover expected success, got: %v", err)
	}
	if rt.ID != "runtime-good" || !rt.Approved {
		t.Fatalf("unexpected response from failover relay: %+v", rt)
	}
}

func TestRelayServerModelStreamRealTimeForwarding(t *testing.T) {
	firstChunkAtManager := make(chan string, 1)
	mockManager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/diagnosis/client/model-stream" {
			http.NotFound(w, r)
			return
		}
		buf := make([]byte, 256)
		n, err := r.Body.Read(buf)
		if n > 0 {
			firstChunkAtManager <- string(buf[:n])
		}
		if err != nil && err != io.EOF {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer mockManager.Close()

	relay := NewRelayServer(mockManager.URL, "127.0.0.1:0", nil)
	if err := relay.Start(); err != nil {
		t.Fatalf("relay start failed: %v", err)
	}
	defer relay.Shutdown(context.Background())

	pr, pw := io.Pipe()
	reqDone := make(chan error, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, "http://"+relay.Addr()+"/api/diagnosis/client/model-stream", pr)
		if err != nil {
			reqDone <- err
			return
		}
		req.Header.Set("Content-Type", "application/x-ndjson")
		req.Header.Set("X-Client-ID", "stream-client")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			reqDone <- err
			return
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			reqDone <- fmt.Errorf("unexpected status %d", resp.StatusCode)
			return
		}
		reqDone <- nil
	}()

	// Write the first delta and do NOT close pw yet; Manager must receive it immediately.
	if _, err := pw.Write([]byte("{\"request_id\":\"r1\",\"delta\":\"hi\"}\n")); err != nil {
		t.Fatalf("pipe write failed: %v", err)
	}
	select {
	case got := <-firstChunkAtManager:
		if !strings.Contains(got, `"delta":"hi"`) {
			t.Fatalf("unexpected first chunk: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relay buffered model-stream request body instead of streaming immediately")
	}

	_ = pw.Close()
	if err := <-reqDone; err != nil {
		t.Fatalf("model-stream request failed: %v", err)
	}
}

func TestRelayServerControlStreamSSERealTimeForwarding(t *testing.T) {
	release := make(chan struct{})
	mockManager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/diagnosis/client/control-stream" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: task.available\ndata: {\"type\":\"task.available\"}\n\n"))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer mockManager.Close()
	defer close(release)

	relay := NewRelayServer(mockManager.URL, "127.0.0.1:0", nil)
	if err := relay.Start(); err != nil {
		t.Fatalf("relay start failed: %v", err)
	}
	defer relay.Shutdown(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+relay.Addr()+"/api/diagnosis/client/control-stream", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Client-ID", "sse-client")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("control-stream request failed: %v", err)
	}
	defer resp.Body.Close()

	lineCh := make(chan string, 1)
	go func() {
		buf := make([]byte, 256)
		n, _ := resp.Body.Read(buf)
		lineCh <- string(buf[:n])
	}()
	select {
	case got := <-lineCh:
		if !strings.Contains(got, "task.available") {
			t.Fatalf("unexpected SSE chunk: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("relay blocked control-stream SSE response instead of flushing immediately")
	}
}

func TestRelayServerStripsHopByHopHeaders(t *testing.T) {
	mockManager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Custom-Hop") != "" || r.Header.Get("Keep-Alive") != "" || r.Header.Get("Upgrade") != "" {
			http.Error(w, "hop-by-hop request header leaked", http.StatusBadRequest)
			return
		}
		w.Header().Set("Connection", "X-Resp-Hop")
		w.Header().Set("X-Resp-Hop", "secret")
		w.Header().Set("X-Normal", "ok")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer mockManager.Close()

	relay := NewRelayServer(mockManager.URL, "127.0.0.1:0", nil)
	if err := relay.Start(); err != nil {
		t.Fatalf("relay start failed: %v", err)
	}
	defer relay.Shutdown(context.Background())

	req, _ := http.NewRequest(http.MethodPost, "http://"+relay.Addr()+"/api/diagnosis/client/heartbeat", strings.NewReader(`{}`))
	req.Header.Set("X-Client-ID", "hdr-client")
	req.Header.Set("Connection", "X-Custom-Hop, Keep-Alive")
	req.Header.Set("X-Custom-Hop", "should-drop")
	req.Header.Set("Keep-Alive", "timeout=5")
	req.Header.Set("Upgrade", "websocket")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200 OK, got %d: %s", resp.StatusCode, string(b))
	}
	if resp.Header.Get("X-Resp-Hop") != "" {
		t.Fatalf("expected X-Resp-Hop to be stripped, got %q", resp.Header.Get("X-Resp-Hop"))
	}
	if resp.Header.Get("X-Normal") != "ok" {
		t.Fatalf("expected X-Normal=ok preserved, got %q", resp.Header.Get("X-Normal"))
	}
}

func TestForwardingRouterIdentifySkipsBodyWhenHeaderPresent(t *testing.T) {
	router := NewForwardingRouter()
	req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/tool", nil)
	req.Header.Set("X-Client-ID", "header-node")
	// Even with a conflicting client_id inside invalid/large JSON, header wins without body unmarshal.
	id, _ := router.IdentifyClient(req, []byte(`{"client_id":"body-node"`))
	if id != "header-node" {
		t.Fatalf("expected header-node, got %q", id)
	}
}
