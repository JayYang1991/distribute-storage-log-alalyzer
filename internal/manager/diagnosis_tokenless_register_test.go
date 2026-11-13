package manager

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/agentcli"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

// TestTokenlessExecutorRegistrationWorkflow 测试执行器直连注册、Manager界面批准并自动签发Token写入配置文件的全流程
func TestTokenlessExecutorRegistrationWorkflow(t *testing.T) {
	srv, _ := diagnosisServer(t)

	// 启动 HTTP 服务
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/diagnosis/") {
			srv.handleDiagnosis(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()

	// 1. 初始化客户端配置文件，不包含 runtime_token
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "config.json")
	initialCfg := agentcli.Config{
		ManagerURL: ts.URL,
		Executors: []diagnosisclient.Executor{
			{ID: "codex", Name: "Codex Executor", Kind: "codex", Command: "codex"},
		},
	}
	if err := agentcli.SaveConfig(configPath, initialCfg); err != nil {
		t.Fatalf("failed to save initial config: %v", err)
	}

	// 加载配置并生成客户端（此时无 Token）
	cfg, err := agentcli.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("failed to load config: %v", err)
	}
	if cfg.Token != "" {
		t.Fatalf("expected empty initial token, got %q", cfg.Token)
	}

	client := cfg.Client(configPath, "v1.0.0")
	if client.Token != "" {
		t.Fatalf("expected empty client token, got %q", client.Token)
	}

	// 2. 客户端不需要携带 Token，直接向 Manager 发起首次注册申请
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rt, err := client.Register(ctx)
	if err != nil {
		t.Fatalf("tokenless register failed: %v", err)
	}
	if rt.ID == "" {
		t.Fatal("expected non-empty runtime ID from registration")
	}
	if rt.Approved {
		t.Fatal("expected newly registered runtime to be unapproved (Approved=false)")
	}
	if client.Token != "" {
		t.Fatal("expected client token to remain empty before approval")
	}

	// 3. Manager 查看执行环境列表，此时该执行器已存在且状态为未批准
	runtimes, err := srv.store.ListDiagnosisRuntimes()
	if err != nil {
		t.Fatalf("failed to list runtimes: %v", err)
	}
	var found *model.DiagnosisRuntime
	for i := range runtimes {
		if runtimes[i].ID == rt.ID {
			found = &runtimes[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("runtime %s not found in store after tokenless registration", rt.ID)
	}
	if found.Approved {
		t.Fatal("expected runtime in store to be unapproved")
	}
	if len(found.Agents) != 1 || found.Agents[0].ID != "codex" {
		t.Fatalf("expected discovered executors to be reported, got: %+v", found.Agents)
	}

	// 4. 管理员在 Web 界面点击【批准】
	approveReq := map[string]interface{}{"approved": true}
	w := diagnosisRequest(srv, "PUT", "runtimes/"+rt.ID, "admin-token", approveReq)
	if w.Code != http.StatusOK {
		t.Fatalf("approve runtime failed: code=%d body=%s", w.Code, w.Body.String())
	}

	// 5. 客户端再次同步/轮询注册（此时仍为 tokenless 请求）
	approvedRt, err := client.Register(ctx)
	if err != nil {
		t.Fatalf("client register poll after approval failed: %v", err)
	}
	if !approvedRt.Approved {
		t.Fatal("expected approved runtime")
	}

	// 6. 验证客户端已自动接收到生成的 Token，并自动写入了配置文件
	if client.Token == "" || !strings.HasPrefix(client.Token, "rt-key-") {
		t.Fatalf("expected client to receive generated token starting with rt-key-, got %q", client.Token)
	}

	// 检查配置文件内容
	savedCfg, err := agentcli.LoadConfig(configPath)
	if err != nil {
		t.Fatalf("failed to reload config from disk: %v", err)
	}
	if savedCfg.Token != client.Token {
		t.Fatalf("expected config file to have saved token %q, got %q", client.Token, savedCfg.Token)
	}
	if len(savedCfg.Executors) != 1 || savedCfg.Executors[0].ID != "codex" {
		t.Fatalf("expected original config properties preserved, got: %+v", savedCfg.Executors)
	}

	// 7. 客户端随后使用已写入的 Token 正常进行鉴权访问（例如注册更新或心跳）
	reloadedClient := savedCfg.Client(configPath, "v1.0.0")
	if reloadedClient.Token != client.Token {
		t.Fatalf("reloaded client should have token %q, got %q", client.Token, reloadedClient.Token)
	}
	finalRt, err := reloadedClient.Register(ctx)
	if err != nil {
		t.Fatalf("authenticated register with saved token failed: %v", err)
	}
	if !finalRt.Approved {
		t.Fatal("expected final runtime to remain approved")
	}
}

func TestTokenlessRegisterWithoutRegistrationKeyReturnsActionableError(t *testing.T) {
	srv, _ := diagnosisServer(t)
	w := diagnosisRequest(srv, "POST", "client/register", "", map[string]interface{}{
		"platform":       "windows/amd64",
		"client_version": "v1.0.0-old",
		"agents":         []model.DiagnosisCapability{},
	})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected HTTP 400 when both token and registration_key are missing, got %d: %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, "registration_key") || !strings.Contains(body, "runtime_token") {
		t.Fatalf("expected actionable error mentioning registration_key and runtime_token, got: %s", body)
	}
}
