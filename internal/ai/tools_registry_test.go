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
}

func dummyLog_create(p string) string {
	_ = os.MkdirAll(filepath.Dir(p), 0755)
	return p
}
