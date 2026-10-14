package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"
)

func setupChartTestServer(t *testing.T) (*Server, *store.Store, func()) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}

	srv := &Server{
		cfg:   cfg,
		store: s,
	}

	cleanup := func() {
		_ = s.Close()
	}
	return srv, s, cleanup
}

func TestChartScriptRules_ManagementAndPermissions(t *testing.T) {
	srv, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	// 1. 验证内置默认脚本是否存在
	rules, err := s.ListChartScripts()
	if err != nil || len(rules) == 0 {
		t.Fatalf("内置图表脚本未正确初始化: %v", err)
	}
	foundIostat := false
	for _, r := range rules {
		if r.ID == "chart_script_iostat_default" {
			foundIostat = true
			break
		}
	}
	if !foundIostat {
		t.Fatalf("未找到默认预置的 iostat 图表脚本")
	}

	// 2. 普通用户试图添加脚本 -> 预期 403
	userToken := "test_token_normal_user"
	srv.sessions.Store(userToken, "normal_user")
	_ = s.SaveUser(&model.User{
		ID:       "user_normal",
		Username: "normal_user",
		Role:     model.RoleUser,
		Status:   "active",
	})

	newRule := model.ChartScriptRule{
		Name:          "自定义 vmstat 分析",
		FilePattern:   `(?i).*vmstat.*`,
		Interpreter:   "/usr/bin/python3",
		ScriptContent: `print('{"title":"test","x_axis":{"data":[]},"series":[]}')`,
		Enabled:       true,
	}
	reqBody, _ := json.Marshal(newRule)

	req := httptest.NewRequest(http.MethodPost, "/api/chart-scripts", bytes.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+userToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleChartScripts(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("普通用户创建脚本应被 403 拦截，实际状态码: %d", w.Code)
	}

	// 3. 管理员添加脚本 -> 预期 201 Created
	adminToken := "test_token_admin"
	srv.sessions.Store(adminToken, "admin")

	reqAdmin := httptest.NewRequest(http.MethodPost, "/api/chart-scripts", bytes.NewReader(reqBody))
	reqAdmin.Header.Set("Authorization", "Bearer "+adminToken)
	reqAdmin.Header.Set("Content-Type", "application/json")
	wAdmin := httptest.NewRecorder()
	srv.handleChartScripts(wAdmin, reqAdmin)
	if wAdmin.Code != http.StatusCreated {
		t.Fatalf("管理员创建脚本失败，状态码: %d, 输出: %s", wAdmin.Code, wAdmin.Body.String())
	}

	var created model.ChartScriptRule
	if err := json.Unmarshal(wAdmin.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("解析创建的规则失败: %v", err)
	}

	// 4. 管理员修改脚本 (包含 ClusterMappings 聚类映射更新) -> 预期 200 OK
	created.Name = "修改后的 vmstat 分析"
	created.ClusterMappings = []model.FileClusterMapping{
		{
			ServiceName: "OSD 存储守护进程",
			FilePattern: `(?i).*osd.*pump\.log.*$`,
			Clusters: []model.PointClusterGroup{
				{Name: "核心时延", Pattern: `^OSD_.*lat$`, Description: "OSD 读写时延"},
			},
		},
	}
	updateBody, _ := json.Marshal(created)
	reqUpdate := httptest.NewRequest(http.MethodPut, "/api/chart-scripts/"+created.ID, bytes.NewReader(updateBody))
	reqUpdate.Header.Set("Authorization", "Bearer "+adminToken)
	reqUpdate.Header.Set("Content-Type", "application/json")
	wUpdate := httptest.NewRecorder()
	srv.handleChartScriptItem(wUpdate, reqUpdate)
	if wUpdate.Code != http.StatusOK {
		t.Fatalf("修改脚本失败: %d, 输出: %s", wUpdate.Code, wUpdate.Body.String())
	}

	// 验证 ClusterMappings 是否真正持久化落盘
	savedRule, err := s.GetChartScript(created.ID)
	if err != nil {
		t.Fatalf("读取已更新脚本规则失败: %v", err)
	}
	if len(savedRule.ClusterMappings) != 1 || savedRule.ClusterMappings[0].ServiceName != "OSD 存储守护进程" {
		t.Fatalf("ClusterMappings 未成功持久化! 得到: %+v", savedRule.ClusterMappings)
	}
	if len(savedRule.ClusterMappings[0].Clusters) != 1 || savedRule.ClusterMappings[0].Clusters[0].Name != "核心时延" {
		t.Fatalf("ClusterMappings 内部 Clusters 未成功持久化! 得到: %+v", savedRule.ClusterMappings[0].Clusters)
	}

	// 4.1 负向测试：提交非法正则表达式的 ClusterMappings -> 预期 400 Bad Request
	created.ClusterMappings[0].FilePattern = `[a-z` // 语法错误的正则表达式
	badUpdateBody, _ := json.Marshal(created)
	reqBadUpdate := httptest.NewRequest(http.MethodPut, "/api/chart-scripts/"+created.ID, bytes.NewReader(badUpdateBody))
	reqBadUpdate.Header.Set("Authorization", "Bearer "+adminToken)
	reqBadUpdate.Header.Set("Content-Type", "application/json")
	wBadUpdate := httptest.NewRecorder()
	srv.handleChartScriptItem(wBadUpdate, reqBadUpdate)
	if wBadUpdate.Code != http.StatusBadRequest {
		t.Fatalf("提交非法正则表达式预期返回 400，实际得到: %d", wBadUpdate.Code)
	}

	// 5. 管理员删除脚本 -> 预期 204
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/chart-scripts/"+created.ID, nil)
	reqDel.Header.Set("Authorization", "Bearer "+adminToken)
	wDel := httptest.NewRecorder()
	srv.handleChartScriptItem(wDel, reqDel)
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("删除脚本失败: %d", wDel.Code)
	}

	// 确认已被删除
	_, err = s.GetChartScript(created.ID)
	if err == nil {
		t.Fatalf("脚本已被删除，但依然能被检索到")
	}

	t.Logf("✔ 图表脚本权限隔离与管理员 CRUD 全生命周期测试通过！")
}

func TestChartScript_FileMatching(t *testing.T) {
	srv, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	adminToken := "test_token_admin"
	srv.sessions.Store(adminToken, "admin")

	// 构造归档包记录
	archive := &model.LogArchive{
		ID:          "arc_test_chart",
		Username:    "admin",
		Status:      "ready",
		ExtractPath: t.TempDir(),
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(archive)

	// 测试文件是否命中 iostat 默认规则
	targetFile := "sysstat/iostat-20260913.log"
	req := httptest.NewRequest(http.MethodGet, "/api/archives/arc_test_chart/chart-match?file="+targetFile, nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("chart-match 接口调用失败: %d, %s", w.Code, w.Body.String())
	}

	var matched []*model.ChartScriptRule
	if err := json.Unmarshal(w.Body.Bytes(), &matched); err != nil {
		t.Fatalf("反序列化匹配规则失败: %v", err)
	}
	if len(matched) == 0 {
		t.Fatalf("未能成功匹配到 iostat 默认规则")
	}
	if matched[0].ID != "chart_script_iostat_default" {
		t.Fatalf("匹配规则不符合预期: %s", matched[0].ID)
	}

	// 测试不相关文件是否不会误命中
	unrelatedFile := "var/log/messages"
	req2 := httptest.NewRequest(http.MethodGet, "/api/archives/arc_test_chart/chart-match?file="+unrelatedFile, nil)
	req2.Header.Set("Authorization", "Bearer "+adminToken)
	w2 := httptest.NewRecorder()
	srv.handleArchiveItem(w2, req2)
	var matched2 []*model.ChartScriptRule
	_ = json.Unmarshal(w2.Body.Bytes(), &matched2)
	if len(matched2) != 0 {
		t.Fatalf("不相关文件错误匹配到了规则: %d", len(matched2))
	}

	t.Logf("✔ 文件名正则嗅探与匹配逻辑验证通过！")
}

func TestScheduler_PrewarmChartCaches(t *testing.T) {
	_, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	sc := NewScheduler(s)
	tmpDir := t.TempDir()

	iostatContent := `Linux 5.15.0-generic (node-1) 	09/16/2026 	_x86_64_	(32 CPU)

Time: 14:00:01
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
nvme0n1         10.00   20.00    100.00    200.00     0.00     0.00   0.00   0.00    0.10    0.20   0.05    10.00    10.00   0.05  15.00
`
	relFile := "sysstat/iostat.log"
	absFile := filepath.Join(tmpDir, relFile)
	_ = os.MkdirAll(filepath.Dir(absFile), 0755)
	if err := os.WriteFile(absFile, []byte(iostatContent), 0644); err != nil {
		t.Fatal(err)
	}

	targetFiles := []*model.LogFileItem{
		{
			RelativePath: relFile,
			IsDirectory:  false,
		},
	}

	// 1. 触发后台异步预热
	sc.prewarmChartCaches(targetFiles, tmpDir)

	// 2. 模拟前端随后发起的图表请求
	rule, err := s.GetChartScript("chart_script_iostat_default")
	if err != nil || rule == nil {
		t.Fatalf("未能获取默认 iostat 规则")
	}

	engine := worker.NewChartEngine()
	t0 := time.Now()
	resp, err := engine.ExecuteScript(context.Background(), rule, absFile, "", "", "", 1500)
	duration := time.Since(t0)

	if err != nil {
		t.Fatalf("执行失败: %v", err)
	}

	if !strings.Contains(resp.Resolution, "二级缓存") && !strings.Contains(resp.Resolution, "Go原生") {
		t.Fatalf("预期命中预热缓存或原生通道，实际: %s", resp.Resolution)
	}

	t.Logf("✔ 异步预热与即时秒开验证通过！耗时: %v, Resolution: %s", duration, resp.Resolution)
}

func TestChartScript_BuiltinProtectionAndResetAPI(t *testing.T) {
	srv, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	adminToken := "test_token_admin"
	srv.sessions.Store(adminToken, "admin")

	// 1. 尝试删除内置规则 -> 预期被拦截拒绝 (400 Bad Request)
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/chart-scripts/chart_script_pump_default", nil)
	reqDel.Header.Set("Authorization", "Bearer "+adminToken)
	wDel := httptest.NewRecorder()
	srv.handleChartScriptItem(wDel, reqDel)
	if wDel.Code != http.StatusBadRequest {
		t.Fatalf("删除内置出厂规则预期返回 400，实际得到: %d, body: %s", wDel.Code, wDel.Body.String())
	}

	// 2. 修改内置规则 -> 预期标记 is_user_customized: true
	pump, err := s.GetChartScript("chart_script_pump_default")
	if err != nil {
		t.Fatalf("获取 PUMP 规则失败: %v", err)
	}
	pump.Name = "用户修改后的 PUMP 规则"
	updateBody, _ := json.Marshal(pump)
	reqUpdate := httptest.NewRequest(http.MethodPut, "/api/chart-scripts/chart_script_pump_default", bytes.NewReader(updateBody))
	reqUpdate.Header.Set("Authorization", "Bearer "+adminToken)
	reqUpdate.Header.Set("Content-Type", "application/json")
	wUpdate := httptest.NewRecorder()
	srv.handleChartScriptItem(wUpdate, reqUpdate)
	if wUpdate.Code != http.StatusOK {
		t.Fatalf("修改内置规则预期 200，实际: %d", wUpdate.Code)
	}

	var updated model.ChartScriptRule
	_ = json.Unmarshal(wUpdate.Body.Bytes(), &updated)
	if !updated.IsUserCustomized {
		t.Fatalf("用户修改内置规则后，预期 IsUserCustomized 应为 true")
	}

	// 3. 管理员调用重置为官方出厂默认接口: POST /api/chart-scripts/:id/reset-default -> 预期 200 并恢复默认
	reqReset := httptest.NewRequest(http.MethodPost, "/api/chart-scripts/chart_script_pump_default/reset-default", nil)
	reqReset.Header.Set("Authorization", "Bearer "+adminToken)
	wReset := httptest.NewRecorder()
	srv.handleChartScriptItem(wReset, reqReset)
	if wReset.Code != http.StatusOK {
		t.Fatalf("重置出厂默认预期 200，实际得到: %d, body: %s", wReset.Code, wReset.Body.String())
	}

	var resetRule model.ChartScriptRule
	_ = json.Unmarshal(wReset.Body.Bytes(), &resetRule)
	if resetRule.Name != "PUMP 通用性能打点多维时序分析 (Go 原生)" {
		t.Fatalf("重置后规则名称未恢复官方预置: %s", resetRule.Name)
	}
	if resetRule.IsUserCustomized {
		t.Fatalf("重置后 IsUserCustomized 预期应为 false")
	}

	t.Logf("✔ 内置规则删除拦截、用户自主修改锁与一键重置官方出厂 API 测试全部通过！")
}

