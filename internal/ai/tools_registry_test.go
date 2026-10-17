package ai

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestToolRegistry_ToolResolutionAndAliases(t *testing.T) {
	reg := NewDefaultToolRegistry()

	// 1. 测试标准名称获取
	t1 := reg.Get("search_archive_logs")
	if t1 == nil {
		t.Fatalf("未找到工具: search_archive_logs")
	}

	// 2. 测试别名获取
	t2 := reg.Get("QueryPeerLog")
	if t2 == nil || t2.Name != "query_peer_log" {
		t.Fatalf("别名 QueryPeerLog 解析失败: %v", t2)
	}

	t3 := reg.Get("ListArchiveNodes")
	if t3 == nil || t3.Name != "list_archive_nodes" {
		t.Fatalf("别名 ListArchiveNodes 解析失败: %v", t3)
	}

	t4 := reg.Get("non_existing_tool")
	if t4 != nil {
		t.Fatalf("预期不存在的工具返回 nil，实际得到: %v", t4)
	}
}

func TestToolRegistry_PermissionCheck(t *testing.T) {
	reg := NewDefaultToolRegistry()
	ctx := context.Background()

	// 创建无差分权限用户 (普通用户默认仅有 archive:view，无 diff:view)
	unauthEnv := &ToolEnvironment{
		CurrentUser: &model.User{
			Role:        "user",
			Permissions: []string{model.PermArchiveView}, // 仅有查看，无 diff 权限
		},
	}

	res := reg.Execute(ctx, unauthEnv, "execute_archive_diff", `{"baseline_archive_id":"arc_base"}`)
	if res.Status != "failed" || res.ErrorCode != "permission_denied" {
		t.Fatalf("预期差分权限被拒绝，实际状态: %s, 错误码: %s", res.Status, res.ErrorCode)
	}

	// 管理员用户即便权限列表为空也允许执行
	adminEnv := &ToolEnvironment{
		CurrentUser: &model.User{
			Role:        "admin",
			Permissions: []string{},
		},
	}
	resAdmin := reg.Execute(ctx, adminEnv, "search_archive_logs", `{"keyword":"test"}`)
	if resAdmin.ErrorCode == "permission_denied" {
		t.Fatalf("管理员用户不应被报权限不足")
	}
}

func TestToolRegistry_ExtractReActAction(t *testing.T) {
	text1 := "我需要查看一下日志上下文。\nAction: read_log_window\nAction Input: {\"file_path\": \"ceph-osd.0.log\", \"start_line\": 10, \"end_line\": 20}\n"
	a1, in1 := extractReActAction(text1)
	if a1 != "read_log_window" {
		t.Fatalf("Action 提取错误: %s", a1)
	}
	if in1 != `{"file_path": "ceph-osd.0.log", "start_line": 10, "end_line": 20}` {
		t.Fatalf("Action Input 提取错误: %s", in1)
	}

	text2 := "排查发现确实存在心跳超时。\nFinal Answer: 集群因为 OSD.1 崩溃导致心跳无响应。"
	a2, _ := extractReActAction(text2)
	if a2 != "" {
		t.Fatalf("Final Answer 不应被解析为 Action: %s", a2)
	}
}

func TestToolRegistry_ExecutionStandardFormat(t *testing.T) {
	reg := NewDefaultToolRegistry()
	ctx := context.Background()
	tempDir, err := os.MkdirTemp("", "tool_reg_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tempDir)

	dummyFile := filepath.Join(tempDir, "service.log")
	_ = os.WriteFile(dummyLog_create(dummyFile), []byte("line 1\nline 2 error timeout\nline 3\n"), 0644)

	env := &ToolEnvironment{
		ExtractDir: tempDir,
		CurrentUser: &model.User{
			Role: "admin",
		},
	}

	res := reg.Execute(ctx, env, "read_log_window", `{"file_path": "service.log", "start_line": 1, "end_line": 3}`)
	if res.Status != "success" {
		t.Fatalf("执行 read_log_window 预期 success，实际得到: %s, raw: %s", res.Status, res.RawText)
	}
	if res.Meta.ScannedLines != 3 {
		t.Fatalf("预期扫描 3 行，实际: %d", res.Meta.ScannedLines)
	}
	if len(res.Evidence) == 0 {
		t.Fatalf("预期 read_log_window 返回结构化 Evidence，实际为空")
	}
}

// TestToolRegistry_PromptCatalog 验证系统提示词目录包含工具与 ReAct 规范
func TestToolRegistry_PromptCatalog(t *testing.T) {
	reg := NewDefaultToolRegistry()
	catalog := reg.GeneratePromptCatalog()

	if !strings.Contains(catalog, "search_archive_logs") {
		t.Fatalf("工具目录缺少 search_archive_logs")
	}
	if !strings.Contains(catalog, "execute_archive_diff") {
		t.Fatalf("工具目录缺少 execute_archive_diff")
	}
	if !strings.Contains(catalog, "Action:") || !strings.Contains(catalog, "Final Answer:") {
		t.Fatalf("工具目录缺少严格的 ReAct 调用协议说明")
	}
}

// TestToolRegistry_UnauthorizedWhenNoUser 验证缺少用户上下文时严禁放行特权工具
func TestToolRegistry_UnauthorizedWhenNoUser(t *testing.T) {
	reg := NewDefaultToolRegistry()
	ctx := context.Background()

	// env 为空 或 CurrentUser 为 nil
	emptyEnv := &ToolEnvironment{}
	res := reg.Execute(ctx, emptyEnv, "search_archive_logs", `{"keyword":"test"}`)
	if res.Status != "failed" || res.ErrorCode != "unauthorized" {
		t.Fatalf("预期缺少用户上下文返回 failed/unauthorized，实际: status=%s, errCode=%s", res.Status, res.ErrorCode)
	}
}

// TestToolRegistry_DiffFailsOnMissingService 验证差分服务未挂载时严禁虚构成功
func TestToolRegistry_DiffFailsOnMissingService(t *testing.T) {
	reg := NewDefaultToolRegistry()
	ctx := context.Background()

	env := &ToolEnvironment{
		ArchiveID: "arc_current",
		CurrentUser: &model.User{
			Role: "admin",
		},
		DiffService: nil, // 未就绪差分服务
	}

	res := reg.Execute(ctx, env, "execute_archive_diff", `{"baseline_archive_id":"arc_baseline_missing"}`)
	if res.Status != "failed" || res.ErrorCode != "diff_not_available" {
		t.Fatalf("预期未就绪差分服务返回 failed/diff_not_available，实际得到: status=%s, errCode=%s", res.Status, res.ErrorCode)
	}
}

// TestToolRegistry_SearchStructuredEvidences 验证搜索工具结构化产出证据卡片
func TestToolRegistry_SearchStructuredEvidences(t *testing.T) {
	reg := NewDefaultToolRegistry()
	ctx := context.Background()
	tempDir, err := os.MkdirTemp("", "search_ev_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tempDir)

	dummyFile := filepath.Join(tempDir, "osd.2.log")
	_ = os.WriteFile(dummyFile, []byte("2026-10-16 10:30:00.123456 7f001 [ERR] heartbeat timeout connecting to osd.3\n"), 0644)

	env := &ToolEnvironment{
		ArchiveID:  "arc_test_01",
		ExtractDir: tempDir,
		CurrentUser: &model.User{
			Role: "admin",
		},
	}

	res := reg.Execute(ctx, env, "search_archive_logs", `{"keyword":"heartbeat", "level":"ERROR"}`)
	if res.Status != "success" {
		t.Fatalf("预期搜索成功，实际得到: %s, raw=%s", res.Status, res.RawText)
	}
	if len(res.Evidence) != 1 {
		t.Fatalf("预期命中 1 条结构化证据，实际得到: %d 条", len(res.Evidence))
	}
	ev := res.Evidence[0]
	if ev.FilePath != "osd.2.log" || ev.LineStart != 1 || ev.Confidence != "verified_fact" {
		t.Fatalf("证据条目字段不匹配: %+v", ev)
	}

	// 验证 case_sensitive 参数通过工具接口正常生效
	resCase := reg.Execute(ctx, env, "search_archive_logs", `{"keyword":"HEARTBEAT", "case_sensitive":true}`)
	if resCase.Status != "success" {
		t.Fatalf("预期搜索成功，实际得到: %s", resCase.Status)
	}
	if len(resCase.Evidence) != 0 {
		t.Fatalf("大小写敏感搜索 HEARTBEAT 预期 0 命中，实际命中: %d 条", len(resCase.Evidence))
	}
}

func dummyLog_create(p string) string {
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	return p
}

type mockDiffService struct {
	calledA string
	calledB string
}

func (m *mockDiffService) CompareArchiveScopes(ctx context.Context, archiveIDA, archiveIDB string) (*model.DiffReport, error) {
	m.calledA = archiveIDA
	m.calledB = archiveIDB
	return &model.DiffReport{
		AddedFiles:   []string{"new_err.log"},
		RemovedFiles: []string{},
		NewTemplates: []model.LogTemplate{},
	}, nil
}

// TestToolRegistry_DiffDirectionAndCrossTenantAuth 验证基准在前待测在后，以及跨租户鉴权拒绝
func TestToolRegistry_DiffDirectionAndCrossTenantAuth(t *testing.T) {
	reg := NewDefaultToolRegistry()
	ctx := context.Background()

	mockDiff := &mockDiffService{}
	baselineID := "arc_healthy_baseline"
	currentFaultID := "arc_fault_target"

	// 1. 验证差分传参方向正确：A 为 Baseline，B 为 Target
	env := &ToolEnvironment{
		ArchiveID: currentFaultID,
		CurrentUser: &model.User{
			Role:        "user",
			Permissions: []string{model.PermDiffView, model.PermArchiveView},
		},
		DiffService: mockDiff,
		CanAccessArchive: func(user *model.User, arcID string) bool {
			return true // 允许访问
		},
	}

	res := reg.Execute(ctx, env, "execute_archive_diff", `{"baseline_archive_id":"arc_healthy_baseline"}`)
	if res.Status != "success" {
		t.Fatalf("预期差分执行成功，实际: status=%s, err=%s", res.Status, res.RawText)
	}
	if mockDiff.calledA != baselineID || mockDiff.calledB != currentFaultID {
		t.Fatalf("差分参数方向错误! 预期 A=%s, B=%s，实际 A=%s, B=%s", baselineID, currentFaultID, mockDiff.calledA, mockDiff.calledB)
	}

	// 2. 验证跨租户未授权时拒绝访问
	deniedEnv := &ToolEnvironment{
		ArchiveID: currentFaultID,
		CurrentUser: &model.User{
			Username:    "alice",
			Role:        "user",
			Permissions: []string{model.PermDiffView, model.PermArchiveView},
		},
		DiffService: mockDiff,
		CanAccessArchive: func(user *model.User, arcID string) bool {
			if arcID == baselineID {
				return false // alice 无权访问他人的私有基准包
			}
			return true
		},
	}

	resDenied := reg.Execute(ctx, deniedEnv, "execute_archive_diff", `{"baseline_archive_id":"arc_healthy_baseline"}`)
	if resDenied.Status != "failed" || resDenied.ErrorCode != "permission_denied" {
		t.Fatalf("预期跨租户无权访问基准包返回 failed/permission_denied，实际得到: status=%s, errCode=%s", resDenied.Status, resDenied.ErrorCode)
	}
}

// TestToolRegistry_ReadLogWindowWithDetails_LineNumbersAndEmptyLines 验证窗口探查真实物理行号与空行保护
func TestToolRegistry_ReadLogWindowWithDetails_LineNumbersAndEmptyLines(t *testing.T) {
	reg := NewDefaultToolRegistry()
	ctx := context.Background()
	tempDir, err := os.MkdirTemp("", "win_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// 创建带空行的日志文件 (总共 5 行)
	logFile := filepath.Join(tempDir, "app.log")
	content := "line 1\n\nline 3\nline 4\nline 5\n"
	_ = os.WriteFile(logFile, []byte(content), 0644)

	env := &ToolEnvironment{
		ExtractDir: tempDir,
		CurrentUser: &model.User{
			Role: "admin",
		},
	}

	// 请求 0 到 1000 行，真实物理扫描行号应为 1 到 5
	res := reg.Execute(ctx, env, "read_log_window", `{"file_path": "app.log", "start_line": 0, "end_line": 1000}`)
	if res.Status != "success" {
		t.Fatalf("预期 read_log_window 成功，实际: %s", res.RawText)
	}
	if len(res.Evidence) != 1 {
		t.Fatalf("预期生成 1 条证据，实际: %d", len(res.Evidence))
	}
	ev := res.Evidence[0]
	if ev.LineStart != 1 || ev.LineEnd != 5 {
		t.Fatalf("预期实际扫描行号为 1-5，避免虚标 0-1000，实际: %d-%d", ev.LineStart, ev.LineEnd)
	}
	// 验证 RawText 是纯净日志行，而不是包含标题外壳
	if strings.Contains(strings.Join(ev.RawText, "\n"), "=== 日志窗口上下文") {
		t.Fatalf("证据条目 RawText 混入了标题外壳")
	}

	// 测试空文件，不产生虚假证据卡片
	emptyFile := filepath.Join(tempDir, "empty.log")
	_ = os.WriteFile(emptyFile, []byte(""), 0644)
	resEmpty := reg.Execute(ctx, env, "read_log_window", `{"file_path": "empty.log", "start_line": 1, "end_line": 10}`)
	if resEmpty.Status != "success" {
		t.Fatalf("空文件读取预期 success，实际: %s", resEmpty.RawText)
	}
	if len(resEmpty.Evidence) != 0 {
		t.Fatalf("空文件不应返回虚假的 verified_fact 证据卡片，实际返回了: %d 条", len(resEmpty.Evidence))
	}
}

// TestToolRegistry_AnalyzeBusinessWorkflow_RealAndUnknown 验证业务流程分析注入真实流程且未匹配时报 UNKNOWN
func TestToolRegistry_AnalyzeBusinessWorkflow_RealAndUnknown(t *testing.T) {
	reg := NewDefaultToolRegistry()
	ctx := context.Background()

	// 1. 无事件或未匹配事件，返回 UNKNOWN，不伪造 Generic_Storage_IO
	envUnmatched := &ToolEnvironment{
		Report: &model.DiagnosisReport{
			Events: []model.DiagnosisEvent{
				{
					RuleName:       "random_noise",
					MatchedContent: "hello world completely unrelated",
				},
			},
		},
		CurrentUser: &model.User{
			Role: "admin",
		},
	}

	res := reg.Execute(ctx, envUnmatched, "analyze_business_workflow", `{}`)
	if res.Status != "success" {
		t.Fatalf("预期成功，实际: %s", res.RawText)
	}
	if res.Data["workflow"] != "UNKNOWN" || res.Data["broken_stage"] != "UNKNOWN" {
		t.Fatalf("未匹配到阶段时严禁伪造 Generic 流程，预期 UNKNOWN，实际: %+v", res.Data)
	}
}
