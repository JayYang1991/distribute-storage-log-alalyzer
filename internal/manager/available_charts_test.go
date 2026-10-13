package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// generateMockIostatContent 生成模拟的 iostat 日志内容
func generateMockIostatContent(node string, points int, peakVal float64) []byte {
	var buf []byte
	buf = append(buf, []byte(fmt.Sprintf("Linux 5.15.0-generic (%s) \t10/12/2026 \t_x86_64_\t(32 CPU)\n\n", node))...)
	baseTime := time.Date(2026, 10, 12, 14, 0, 0, 0, time.UTC)

	for s := 0; s < points; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		utilVal := 15.0
		if s == points/2 && peakVal > 0 {
			utilVal = peakVal
		}
		line := fmt.Sprintf("%-12s   %7.2f %7.2f  %8.2f  %8.2f   %6.2f   %6.2f  %5.2f  %5.2f %7.2f %7.2f %6.2f %8.2f %8.2f %6.2f %6.2f\n\n",
			"sda", 100.0, 200.0, 512.0, 1024.0, 0.0, 0.0, 0.0, 0.0, 1.2, 2.5, 0.3, 16.0, 32.0, 0.5, utilVal,
		)
		buf = append(buf, []byte(line)...)
	}
	return buf
}

func TestArchive_AvailableCharts_DetectionAndClustering(t *testing.T) {
	srv, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	tmpExtractDir := t.TempDir()
	// 创建多节点目录结构
	node1Dir := filepath.Join(tmpExtractDir, "storage-node-01", "var", "log")
	node2Dir := filepath.Join(tmpExtractDir, "storage-node-02", "var", "log")
	node3Dir := filepath.Join(tmpExtractDir, "storage-node-03", "var", "log")
	_ = os.MkdirAll(node1Dir, 0755)
	_ = os.MkdirAll(node2Dir, 0755)
	_ = os.MkdirAll(node3Dir, 0755)

	// 写入 node1, node2, node3 的 iostat.log
	_ = os.WriteFile(filepath.Join(node1Dir, "iostat.log"), generateMockIostatContent("node-01", 10, 20.0), 0644)
	_ = os.WriteFile(filepath.Join(node2Dir, "iostat.log"), generateMockIostatContent("node-02", 10, 85.0), 0644)
	_ = os.WriteFile(filepath.Join(node3Dir, "iostat.log"), generateMockIostatContent("node-03", 10, 18.0), 0644)

	// 写入 node1, node2 的 vmstat.log
	vmstatContent := []byte("procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu-----\n r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st\n 1  0      0 123456  12345 678901    0    0     1     5  100  200  5  2 93  0  0\n")
	_ = os.WriteFile(filepath.Join(node1Dir, "vmstat.log"), vmstatContent, 0644)
	_ = os.WriteFile(filepath.Join(node2Dir, "vmstat.log"), vmstatContent, 0644)

	// 空文件 (应该被过滤，不被当作有效图表)
	_ = os.WriteFile(filepath.Join(tmpExtractDir, "empty_iostat.log"), []byte(""), 0644)

	archive := &model.LogArchive{
		ID:          "arc_multinode_test",
		Filename:    "cluster_incident_dump.tar.gz",
		ExtractPath: tmpExtractDir,
		Status:      "ready",
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(archive)

	adminToken := "test_admin_token"
	srv.sessions.Store(adminToken, "admin")

	// 1. 发起 GET /available-charts 请求
	req := httptest.NewRequest(http.MethodGet, "/api/archives/arc_multinode_test/available-charts", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("available-charts 接口返回非 200: %d, %s", w.Code, w.Body.String())
	}

	var resp model.AvailableChartsResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}

	// 2. 校验结果
	if resp.TotalCharts != 5 {
		t.Fatalf("预期匹配 5 个有效图表文件 (3 iostat + 2 vmstat)，实际得到: %d", resp.TotalCharts)
	}

	if len(resp.Nodes) != 3 {
		t.Fatalf("预期识别出 3 个主机节点，实际得到: %v", resp.Nodes)
	}

	// 校验图表家族聚类
	if len(resp.Families) != 2 {
		t.Fatalf("预期识别出 2 个图表家族 (iostat 家族与 vmstat 家族)，实际得到: %d", len(resp.Families))
	}

	// 查找 iostat 家族
	var iostatFam *model.ChartFamily
	var vmstatFam *model.ChartFamily
	for i := range resp.Families {
		if resp.Families[i].RuleID == "chart_script_iostat_default" {
			iostatFam = &resp.Families[i]
		}
		if resp.Families[i].RuleID == "chart_script_vmstat_default" {
			vmstatFam = &resp.Families[i]
		}
	}

	if iostatFam == nil {
		t.Fatalf("未找到 iostat 图表家族")
	}
	if iostatFam.NodeCount != 3 {
		t.Fatalf("iostat 家族预期覆盖 3 个节点，实际为: %d", iostatFam.NodeCount)
	}
	if len(iostatFam.NodeItems) != 3 {
		t.Fatalf("iostat 家族预期包含 3 个节点条目，实际为: %d", len(iostatFam.NodeItems))
	}
	if len(iostatFam.MetricOptions) == 0 {
		t.Fatalf("iostat 家族预期提供候选对比指标维度")
	}

	if vmstatFam == nil {
		t.Fatalf("未找到 vmstat 图表家族")
	}
	if vmstatFam.NodeCount != 2 {
		t.Fatalf("vmstat 家族预期覆盖 2 个节点，实际为: %d", vmstatFam.NodeCount)
	}
}

func TestArchive_ChartCompare_MultiNodeExecution(t *testing.T) {
	srv, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	tmpExtractDir := t.TempDir()
	node1Dir := filepath.Join(tmpExtractDir, "node-01", "var", "log")
	node2Dir := filepath.Join(tmpExtractDir, "node-02", "var", "log")
	_ = os.MkdirAll(node1Dir, 0755)
	_ = os.MkdirAll(node2Dir, 0755)

	// node-01 为基准节点 (利用率正常 15%)
	_ = os.WriteFile(filepath.Join(node1Dir, "iostat.log"), generateMockIostatContent("node-01", 20, 15.0), 0644)
	// node-02 为突发慢盘节点 (利用率峰值达 95%)
	_ = os.WriteFile(filepath.Join(node2Dir, "iostat.log"), generateMockIostatContent("node-02", 20, 95.0), 0644)

	archive := &model.LogArchive{
		ID:          "arc_compare_test",
		Filename:    "cluster_test.tar.gz",
		ExtractPath: tmpExtractDir,
		Status:      "ready",
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(archive)

	// 发起 POST /chart-compare 请求
	compareReq := model.ChartCompareRequest{
		RuleID: "chart_script_iostat_default",
		FilePaths: []string{
			"node-01/var/log/iostat.log",
			"node-02/var/log/iostat.log",
		},
		Metric:      "%util",
		CompareMode: "overlay",
	}
	bodyBytes, _ := json.Marshal(compareReq)

	adminToken := "test_admin_token"
	srv.sessions.Store(adminToken, "admin")

	req := httptest.NewRequest(http.MethodPost, "/api/archives/arc_compare_test/chart-compare", bytes.NewReader(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("chart-compare 接口返回非 200: %d, %s", w.Code, w.Body.String())
	}

	var resp model.MultiNodeChartResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}

	// 校验横轴时间点
	if len(resp.XAxis.Data) == 0 {
		t.Fatalf("统一对齐时间轴不应为空")
	}

	// 校验返回系列
	if len(resp.Series) != 2 {
		t.Fatalf("预期返回 2 个节点的时序曲线，实际得到: %d", len(resp.Series))
	}
	if !strings.Contains(resp.Series[0].Name, "node-01") && !strings.Contains(resp.Series[1].Name, "node-01") {
		t.Fatalf("未在系列中找到包含 node-01 标识的系列")
	}

	// 校验基线中位数
	if resp.BaselineSeries == nil || len(resp.BaselineSeries.Data) == 0 {
		t.Fatalf("基线中位数曲线不应为空")
	}

	// 校验偏差系列
	if len(resp.DeltaSeries) != 2 {
		t.Fatalf("Delta 偏差系列不应为空且数量应为 2")
	}

	// 校验偏斜度与异常统计
	if len(resp.NodeSkews) != 2 {
		t.Fatalf("节点偏斜度统计数量应为 2")
	}
}
