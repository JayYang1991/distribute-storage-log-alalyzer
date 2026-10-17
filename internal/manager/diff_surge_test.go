package manager

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestDiffSurgingTemplates(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diff_surge_test_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	srv := &Server{
		cfg:   cfg,
		store: s,
	}

	// 构造基准包 A
	extractA := filepath.Join(tmpDir, "extracted_a")
	_ = os.MkdirAll(extractA, 0755)
	// 包 A 包含 2 条 connection timeout
	var linesA []string
	for i := 1; i <= 2; i++ {
		linesA = append(linesA, fmt.Sprintf("2026-09-27 10:00:%02d [ERROR] connection timeout to storage-osd-01:6800", i))
	}
	linesA = append(linesA, "2026-09-27 10:00:10 [INFO] cluster heartbeat ok")
	_ = os.WriteFile(filepath.Join(extractA, "service.log"), []byte(strings.Join(linesA, "\n")), 0644)

	arcA := &model.LogArchive{
		ID:          "arc_surge_a",
		Filename:    "cluster-baseline.tar.gz",
		ExtractPath: extractA,
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(arcA)

	// 构造待测包 B
	extractB := filepath.Join(tmpDir, "extracted_b")
	_ = os.MkdirAll(extractB, 0755)
	// 包 B 包含 80 条相同的 connection timeout (暴增 40 倍)
	var linesB []string
	for i := 1; i <= 80; i++ {
		linesB = append(linesB, fmt.Sprintf("2026-09-27 11:00:%02d [ERROR] connection timeout to storage-osd-01:6800", i%60))
	}
	// 并且包 B 包含全新的独有异常 (Zero-Shot)
	for i := 1; i <= 5; i++ {
		linesB = append(linesB, fmt.Sprintf("2026-09-27 11:05:%02d [FATAL] disk /dev/nvme0n1 I/O failure hardware ecc error", i))
	}
	_ = os.WriteFile(filepath.Join(extractB, "service.log"), []byte(strings.Join(linesB, "\n")), 0644)

	arcB := &model.LogArchive{
		ID:          "arc_surge_b",
		Filename:    "cluster-degraded.tar.gz",
		ExtractPath: extractB,
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(arcB)

	// 执行差分对比
	diffRep, err := srv.CompareArchives("arc_surge_a", "arc_surge_b")
	if err != nil {
		t.Fatalf("CompareArchives failed: %v", err)
	}

	// 验证 1：频次暴增模式 (SurgingTemplates) 正确识别
	if len(diffRep.SurgingTemplates) == 0 {
		t.Fatalf("Expected surging templates in report, got 0")
	}

	topSurge := diffRep.SurgingTemplates[0]
	t.Logf("✔ 检出频次暴增模式: Pattern=%q, CountA=%d, CountB=%d, Ratio=%.1f, Badge=%s",
		topSurge.Pattern, topSurge.CountA, topSurge.CountB, topSurge.SurgeRatio, topSurge.SurgeBadge)

	if topSurge.CountA != 2 {
		t.Errorf("Expected CountA = 2, got %d", topSurge.CountA)
	}
	if topSurge.CountB != 80 {
		t.Errorf("Expected CountB = 80, got %d", topSurge.CountB)
	}
	if topSurge.SurgeRatio < 30.0 {
		t.Errorf("Expected SurgeRatio >= 30.0, got %.2f", topSurge.SurgeRatio)
	}
	if topSurge.DiffType != "SURGE" {
		t.Errorf("Expected DiffType == SURGE, got %s", topSurge.DiffType)
	}
	if !strings.Contains(topSurge.SurgeBadge, "暴增") {
		t.Errorf("Expected SurgeBadge containing 暴增, got %s", topSurge.SurgeBadge)
	}

	// 验证 2：全新独有模式 (NewTemplates) 同样正确识别 (硬件 ECC 错误)
	if len(diffRep.NewTemplates) == 0 {
		t.Fatalf("Expected new templates in report, got 0")
	}
	topNew := diffRep.NewTemplates[0]
	t.Logf("✔ 检出全新独有模式: Pattern=%q, Level=%s, Count=%d", topNew.Pattern, topNew.Level, topNew.Count)
	if !strings.Contains(topNew.Pattern, "nvme") && !strings.Contains(topNew.Pattern, "I/O failure") {
		t.Errorf("Expected top new template to be nvme failure, got %s", topNew.Pattern)
	}

	// 验证 3：诊断结论文本自动包含暴增和新增两类提示
	if !strings.Contains(diffRep.SummaryText, "频次暴增") {
		t.Errorf("Expected SummaryText to contain '频次暴增', got: %s", diffRep.SummaryText)
	}
	if !strings.Contains(diffRep.SummaryText, "突增模式") {
		t.Errorf("Expected SummaryText to contain '突增模式', got: %s", diffRep.SummaryText)
	}
	t.Logf("✔ 综合摘要验证通过:\n%s", diffRep.SummaryText)
}

// TestDiff_InFlightCancellation 验证在差分比对计算过程中动态取消 Context 能立即终止并安全返回
func TestDiff_InFlightCancellation(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diff_cancel_test_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	srv := &Server{
		cfg:     cfg,
		store:   s,
		diffSem: make(chan struct{}, 3),
	}

	extractA := filepath.Join(tmpDir, "extracted_a")
	extractB := filepath.Join(tmpDir, "extracted_b")
	_ = os.MkdirAll(extractA, 0755)
	_ = os.MkdirAll(extractB, 0755)

	// 填充较多日志行以确保计算耗时跨过取消窗口
	var lines []string
	for i := 0; i < 2000; i++ {
		lines = append(lines, fmt.Sprintf("2026-09-27 10:00:%02d [ERROR] disk timeout in osd-%d", i%60, i%10))
	}
	logContent := []byte(strings.Join(lines, "\n"))
	_ = os.WriteFile(filepath.Join(extractA, "osd.log"), logContent, 0644)
	_ = os.WriteFile(filepath.Join(extractB, "osd.log"), logContent, 0644)

	arcA := &model.LogArchive{
		ID:          "arc_cancel_a",
		Filename:    "baseline.tar.gz",
		ExtractPath: extractA,
		UploadTime:  time.Now(),
	}
	arcB := &model.LogArchive{
		ID:          "arc_cancel_b",
		Filename:    "target.tar.gz",
		ExtractPath: extractB,
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(arcA)
	_ = s.SaveArchive(arcB)

	// 1. 测试运行过程中取消 (In-Flight Cancellation)
	ctx, cancel := context.WithCancel(context.Background())
	// 50 微秒后在后台协程中主动取消
	time.AfterFunc(50*time.Microsecond, cancel)

	_, err = srv.CompareArchiveScopesWithOptionsContext(ctx, arcA.ID, "", arcB.ID, "", nil)
	if err == nil {
		t.Fatalf("期望由于 Context 取消返回错误，但实际返回 nil 错误")
	}
	if err != context.Canceled && !strings.Contains(err.Error(), "canceled") {
		t.Errorf("期望错误包含 context.Canceled，实际得到: %v", err)
	}
	t.Logf("✔ 差分中途取消校验成功，及时拦截并返回: %v", err)

	// 2. 验证 adapter 经由信号量限流在 ctx 取消时同样能快速退出
	canceledCtx, immediateCancel := context.WithCancel(context.Background())
	immediateCancel()
	adapter := &serverDiffAdapter{srv: srv}
	_, aErr := adapter.CompareArchiveScopes(canceledCtx, arcA.ID, arcB.ID)
	if aErr == nil {
		t.Fatalf("adapter 在已取消 context 下期望返回错误，实际为 nil")
	}
	t.Logf("✔ 差分适配器信号量在已取消 context 下成功拦截: %v", aErr)
}

func TestGetArchiveFilesContext_InFlightCancellation(t *testing.T) {
	// 创建一个模拟挂起/响应极慢的远程 Worker 存储节点
	reqReceived := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reqReceived)
		// 模拟极慢响应，等待客户端取消或 5 秒超时
		select {
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("[]"))
		}
	}))
	defer ts.Close()

	u, err := url.Parse(ts.URL)
	if err != nil {
		t.Fatalf("url.Parse failed: %v", err)
	}
	port, _ := strconv.Atoi(u.Port())

	cfg := config.DefaultConfig()
	srv := &Server{
		cfg:           cfg,
		controlClient: ts.Client(),
	}

	remoteArc := &model.LogArchive{
		ID:              "remote_arc_slow",
		StorageNodeID:   "worker_node_slow",
		StorageNodeIP:   u.Hostname(),
		StorageNodePort: port,
		ExtractPath:     "/tmp/fake/extract",
	}

	ctx, cancel := context.WithCancel(context.Background())

	// 在检测到请求已到达服务器后立即执行 cancel
	go func() {
		<-reqReceived
		cancel()
	}()

	start := time.Now()
	files := srv.getArchiveFilesContext(ctx, remoteArc)
	cost := time.Since(start)

	if files != nil {
		t.Fatalf("取消后期望返回 nil 文件列表，实际得到: %v", files)
	}

	// 验证请求随 Context 取消立即返回，而不是等待 15 秒 client 超时或 5 秒服务器超时
	if cost > 2*time.Second {
		t.Fatalf("远程请求未随 context 及时取消，耗时过长: %v (预期 < 1s)", cost)
	}
	t.Logf("✔ 远程文件列表在请求进行中随 context 及时取消成功，耗时: %v", cost)
}
