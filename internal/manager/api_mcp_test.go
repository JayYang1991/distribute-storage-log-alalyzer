package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestMCPServerProtocolToolsAndAuth(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "pass123"
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminTok := "mcp-admin-tok"
	srv.sessions.Store(adminTok, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})
	guestTok := "mcp-guest-tok"
	srv.sessions.Store(guestTok, "guest")
	_ = st.SaveUser(&model.User{Username: "guest", Role: "guest", Status: "active"})

	_ = st.SaveDiagnosisConfig(model.DiagnosisConfig{
		SREAgentID: "lead",
		Agents: []model.DiagnosisAgent{
			{ID: "lead", Name: "Lead", Instructions: "lead", Executor: "builtin"},
			{ID: "worker", Name: "Worker", Instructions: "work", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq-1", Name: "Storage Squad", LeaderAgentID: "lead", MemberIDs: []string{"lead", "worker"}},
		},
	})

	callMCP := func(token string, payload interface{}) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(raw))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	// 1. Auth guard: unauthenticated 401, guest 403.
	if w := callMCP("", map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "ping"}); w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauth, got %d", w.Code)
	}
	if w := callMCP(guestTok, map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "ping"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 guest, got %d", w.Code)
	}

	// 2. GET metadata discovery.
	getReq := httptest.NewRequest(http.MethodGet, "/api/mcp", nil)
	getReq.Header.Set("Authorization", "Bearer "+adminTok)
	getW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getW, getReq)
	if getW.Code != http.StatusOK || !strings.Contains(getW.Body.String(), "streamable-http") {
		t.Fatalf("GET /api/mcp failed: %d %s", getW.Code, getW.Body.String())
	}

	// 3. initialize, notification (202), ping.
	initW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if initW.Code != http.StatusOK || !strings.Contains(initW.Body.String(), "2025-03-26") {
		t.Fatalf("initialize failed: %d %s", initW.Code, initW.Body.String())
	}
	notifW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if notifW.Code != http.StatusAccepted {
		t.Fatalf("notifications/initialized expected 202, got %d", notifW.Code)
	}
	if w := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 2, "method": "ping"}); w.Code != http.StatusOK {
		t.Fatalf("ping failed: %d", w.Code)
	}

	// 4. tools/list contains 14 tools.
	listW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	var listResp struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listResp); err != nil || len(listResp.Result.Tools) != 14 {
		t.Fatalf("expected 14 MCP tools, got %d (%s)", len(listResp.Result.Tools), listW.Body.String())
	}

	// 5. Create squad task and search it back via MCP tools/call.
	createW := callMCP(adminTok, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]interface{}{
			"name": "create_squad_task",
			"arguments": map[string]interface{}{
				"title":    "MCP Created OSD Check",
				"squad_id": "sq-1",
			},
		},
	})
	if !strings.Contains(createW.Body.String(), `"isError":false`) || !strings.Contains(createW.Body.String(), "MCP Created OSD Check") {
		t.Fatalf("create_squad_task failed: %s", createW.Body.String())
	}

	searchW := callMCP(adminTok, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      5,
		"method":  "tools/call",
		"params": map[string]interface{}{
			"name": "search_tasks",
			"arguments": map[string]interface{}{
				"q":       "MCP Created",
				"compact": true,
			},
		},
	})
	if !strings.Contains(searchW.Body.String(), "MCP Created OSD Check") {
		t.Fatalf("search_tasks failed: %s", searchW.Body.String())
	}

	// 6. resources/list and resources/read.
	resListW := callMCP(adminTok, map[string]interface{}{"jsonrpc": "2.0", "id": 6, "method": "resources/list"})
	if !strings.Contains(resListW.Body.String(), "analyzer://agents") {
		t.Fatalf("resources/list failed: %s", resListW.Body.String())
	}
	resReadW := callMCP(adminTok, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      7,
		"method":  "resources/read",
		"params":  map[string]interface{}{"uri": "analyzer://squads"},
	})
	if !strings.Contains(resReadW.Body.String(), "Storage Squad") {
		t.Fatalf("resources/read failed: %s", resReadW.Body.String())
	}
}
