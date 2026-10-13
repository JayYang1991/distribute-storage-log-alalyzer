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
	if iostatFam.CompareEnabled {
		t.Fatalf("iostat 家族预期默认关闭共图对比 (CompareEnabled 默认为 false)")
	}

	if vmstatFam == nil {
		t.Fatalf("未找到 vmstat 图表家族")
	}
	if vmstatFam.NodeCount != 2 {
		t.Fatalf("vmstat 家族预期覆盖 2 个节点，实际为: %d", vmstatFam.NodeCount)
	}
	if vmstatFam.CompareEnabled {
		t.Fatalf("vmstat 家族预期默认关闭共图对比 (CompareEnabled 默认为 false)")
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

	// 1. 负向测试：默认未开启共图对比时，预期接口直接拦截返回 400 Bad Request
	reqNeg := httptest.NewRequest(http.MethodPost, "/api/archives/arc_compare_test/chart-compare", bytes.NewReader(bodyBytes))
	reqNeg.Header.Set("Authorization", "Bearer "+adminToken)
	wNeg := httptest.NewRecorder()
	srv.handleArchiveItem(wNeg, reqNeg)
	if wNeg.Code != http.StatusBadRequest {
		t.Fatalf("未开启共图时预期拦截返回 400 Bad Request，实际状态码: %d", wNeg.Code)
	}
	if !strings.Contains(wNeg.Body.String(), "未开启跨节点共图对比功能") {
		t.Fatalf("未开启共图时的错误提示不符合预期: %s", wNeg.Body.String())
	}

	// 2. 正向测试：管理员显式配置开启该规则的共图对比
	iostatRule, err := s.GetChartScript("chart_script_iostat_default")
	if err != nil {
		t.Fatalf("获取规则失败: %v", err)
	}
	iostatRule.EnableCompare = true
	if err := s.SaveChartScript(iostatRule); err != nil {
		t.Fatalf("保存开启共图的规则失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/archives/arc_compare_test/chart-compare", bytes.NewReader(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("开启共图后 chart-compare 接口返回非 200: %d, %s", w.Code, w.Body.String())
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

func TestInferDivergentNodeNames(t *testing.T) {
	paths := []string{
		"cluster_dump/20261012/node-alpha/var/log/iostat.log",
		"cluster_dump/20261012/node-beta/var/log/iostat.log",
		"cluster_dump/20261012/node-gamma/var/log/iostat.log",
	}

	names := InferDivergentNodeNames(paths)
	if names[paths[0]] != "node-alpha" {
		t.Errorf("expected node-alpha, got %s", names[paths[0]])
	}
	if names[paths[1]] != "node-beta" {
		t.Errorf("expected node-beta, got %s", names[paths[1]])
	}
	if names[paths[2]] != "node-gamma" {
		t.Errorf("expected node-gamma, got %s", names[paths[2]])
	}

	// 路径长度不完全相同时
	diffDepthPaths := []string{
		"root/logs/nodeA/app.log",
		"root/logs/nodeB/sub/app.log",
	}
	diffDepthNames := InferDivergentNodeNames(diffDepthPaths)
	if diffDepthNames[diffDepthPaths[0]] != "nodeA" || diffDepthNames[diffDepthPaths[1]] != "nodeB" {
		t.Errorf("expected nodeA and nodeB, got %v", diffDepthNames)
	}
}

func TestArchive_AvailableCharts_DivergentDirectoryNaming(t *testing.T) {
	srv, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	tmpExtractDir := t.TempDir()
	// 创建多层嵌套目录结构，前两级目录相同 (nested_dump/incident_20261012)，第三级才出现不同的主机节点
	node1Dir := filepath.Join(tmpExtractDir, "nested_dump", "incident_20261012", "node-alpha", "var", "log")
	node2Dir := filepath.Join(tmpExtractDir, "nested_dump", "incident_20261012", "node-beta", "var", "log")
	_ = os.MkdirAll(node1Dir, 0755)
	_ = os.MkdirAll(node2Dir, 0755)

	_ = os.WriteFile(filepath.Join(node1Dir, "iostat.log"), generateMockIostatContent("node-alpha", 10, 20.0), 0644)
	_ = os.WriteFile(filepath.Join(node2Dir, "iostat.log"), generateMockIostatContent("node-beta", 10, 85.0), 0644)

	archive := &model.LogArchive{
		ID:          "arc_divergent_test",
		Filename:    "nested_cluster.tar.gz",
		ExtractPath: tmpExtractDir,
		Status:      "ready",
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(archive)

	adminToken := "test_admin_token"
	srv.sessions.Store(adminToken, "admin")

	// 1. 发起 GET /available-charts 请求
	req := httptest.NewRequest(http.MethodGet, "/api/archives/arc_divergent_test/available-charts", nil)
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

	// 2. 校验节点命名：必须是最开始不一样的那一级目录 (node-alpha, node-beta)，不能是 nested_dump 或 incident_20261012
	if len(resp.Nodes) != 2 {
		t.Fatalf("预期识别出 2 个主机节点，实际得到: %v", resp.Nodes)
	}
	foundAlpha := false
	foundBeta := false
	for _, n := range resp.Nodes {
		if n == "nested_dump" || n == "incident_20261012" {
			t.Fatalf("错误地将公共前缀目录识别为节点名: %s", n)
		}
		if n == "node-alpha" {
			foundAlpha = true
		}
		if n == "node-beta" {
			foundBeta = true
		}
	}
	if !foundAlpha || !foundBeta {
		t.Fatalf("未能正确以最开始不一样的目录级别命名节点，节点列表为: %v", resp.Nodes)
	}

	// 校验图表条目中的 HostOrNode
	for _, ch := range resp.Charts {
		if ch.HostOrNode != "node-alpha" && ch.HostOrNode != "node-beta" {
			t.Fatalf("ChartItem.HostOrNode 预期为 node-alpha 或 node-beta，实际为: %s", ch.HostOrNode)
		}
	}

	// 3. 测试 chart-compare 多节点对比时自动计算的最开始差异级别
	iostatRule, err := s.GetChartScript("chart_script_iostat_default")
	if err != nil {
		t.Fatalf("获取 iostat 规则失败: %v", err)
	}
	iostatRule.EnableCompare = true
	_ = s.SaveChartScript(iostatRule)

	compareReq := model.ChartCompareRequest{
		RuleID: "chart_script_iostat_default",
		FilePaths: []string{
			"nested_dump/incident_20261012/node-alpha/var/log/iostat.log",
			"nested_dump/incident_20261012/node-beta/var/log/iostat.log",
		},
		Metric: "%util",
	}
	bodyBytes, _ := json.Marshal(compareReq)
	reqComp := httptest.NewRequest(http.MethodPost, "/api/archives/arc_divergent_test/chart-compare", bytes.NewReader(bodyBytes))
	reqComp.Header.Set("Authorization", "Bearer "+adminToken)
	wComp := httptest.NewRecorder()
	srv.handleArchiveItem(wComp, reqComp)

	if wComp.Code != http.StatusOK {
		t.Fatalf("chart-compare 接口返回非 200: %d, %s", wComp.Code, wComp.Body.String())
	}

	var compResp model.MultiNodeChartResponse
	if err := json.NewDecoder(wComp.Body).Decode(&compResp); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}

	if len(compResp.Series) != 2 {
		t.Fatalf("预期 2 条系列，实际得到: %d", len(compResp.Series))
	}
	hasAlphaSeries := false
	hasBetaSeries := false
	for _, s := range compResp.Series {
		if strings.HasPrefix(s.Name, "[node-alpha]") {
			hasAlphaSeries = true
		}
		if strings.HasPrefix(s.Name, "[node-beta]") {
			hasBetaSeries = true
		}
	}
	if !hasAlphaSeries || !hasBetaSeries {
		t.Fatalf("对比系列名未正确采用最开始不一样的目录名: %s, %s", compResp.Series[0].Name, compResp.Series[1].Name)
	}

	// 校验 NodeSkews
	if len(compResp.NodeSkews) != 2 {
		t.Fatalf("NodeSkews 长度预期为 2")
	}
	for _, sk := range compResp.NodeSkews {
		if sk.Node != "node-alpha" && sk.Node != "node-beta" {
			t.Fatalf("NodeSkews.Node 预期为 node-alpha 或 node-beta，实际为: %s", sk.Node)
		}
	}
}

func TestArchive_ChartCompare_MultiMetricLineSelection(t *testing.T) {
	srv, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	tmpExtractDir := t.TempDir()
	node1Dir := filepath.Join(tmpExtractDir, "node-01", "var", "log")
	node2Dir := filepath.Join(tmpExtractDir, "node-02", "var", "log")
	_ = os.MkdirAll(node1Dir, 0755)
	_ = os.MkdirAll(node2Dir, 0755)

	// node-01 正常利用率 (15%)
	_ = os.WriteFile(filepath.Join(node1Dir, "iostat.log"), generateMockIostatContent("node-01", 30, 15.0), 0644)
	// node-02 峰值高利用率 (92.5%)，测试峰值保留分桶
	_ = os.WriteFile(filepath.Join(node2Dir, "iostat.log"), generateMockIostatContent("node-02", 30, 92.5), 0644)

	archive := &model.LogArchive{
		ID:          "arc_multimetric_test",
		Filename:    "multi_metric_cluster.tar.gz",
		ExtractPath: tmpExtractDir,
		Status:      "ready",
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(archive)

	adminToken := "test_admin_token"
	srv.sessions.Store(adminToken, "admin")

	// 开启共图对比权限
	if rule, err := s.GetChartScript("chart_script_iostat_default"); err == nil {
		rule.EnableCompare = true
		_ = s.SaveChartScript(rule)
	}

	// 勾选指定的多个指标: %util 和 w_await
	compareReq := model.ChartCompareRequest{
		RuleID: "chart_script_iostat_default",
		FilePaths: []string{
			"node-01/var/log/iostat.log",
			"node-02/var/log/iostat.log",
		},
		Metrics:   []string{"%util", "w_await"},
		MaxPoints: 10, // 强制分桶降采样 (30 点 -> 10 点)，检验峰值是否被保留
	}
	bodyBytes, _ := json.Marshal(compareReq)

	req := httptest.NewRequest(http.MethodPost, "/api/archives/arc_multimetric_test/chart-compare", bytes.NewReader(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("chart-compare 多指标请求返回非 200: %d, %s", w.Code, w.Body.String())
	}

	var resp model.MultiNodeChartResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}

	// 校验返回的指标组数量
	if len(resp.MetricCharts) != 2 {
		t.Fatalf("预期返回 2 个指标折线图组，实际得到: %d", len(resp.MetricCharts))
	}

	// 校验第 1 组 (%util)
	grp1 := resp.MetricCharts[0]
	if grp1.Metric != "%util" {
		t.Errorf("第 1 组指标预期为 %%util，实际为: %s", grp1.Metric)
	}
	if len(grp1.Series) != 2 {
		t.Fatalf("第 1 组预期包含 2 个节点的折线系列，实际为: %d", len(grp1.Series))
	}

	// 检验 node-02 在分桶后是否完整保留了 92.5% 的峰值（杜绝被抹平）
	hasPeak := false
	for _, s := range grp1.Series {
		if strings.Contains(s.Name, "node-02") {
			for _, v := range s.Data {
				if v >= 92.0 {
					hasPeak = true
					break
				}
			}
		}
	}
	if !hasPeak {
		t.Fatalf("分桶降采样未能保留 node-02 的峰值毛刺 (>= 92.0)")
	}

	// 校验第 2 组 (w_await)
	grp2 := resp.MetricCharts[1]
	if grp2.Metric != "w_await" {
		t.Errorf("第 2 组指标预期为 w_await，实际为: %s", grp2.Metric)
	}
	if len(grp2.Series) != 2 {
		t.Fatalf("第 2 组预期包含 2 个节点的折线系列，实际为: %d", len(grp2.Series))
	}

	// 校验复用的 Groups 分组元数据
	if len(resp.Groups) == 0 {
		t.Fatalf("预期返回各节点汇总的 Groups 指标分组元数据，实际为空")
	}
	if resp.TargetGroup == "" {
		t.Errorf("预期返回生效的 TargetGroup，实际为空")
	}
	if len(resp.GroupMetrics) == 0 {
		t.Errorf("预期返回各分组包含的指标映射 GroupMetrics，实际为空")
	}
}

func TestArchive_ChartCompare_GroupReuseAndTargetGroup(t *testing.T) {
	srv, s, cleanup := setupChartTestServer(t)
	defer cleanup()

	tmpDir := t.TempDir()
	tmpExtractDir := filepath.Join(tmpDir, "extracted_group_test")
	node1Dir := filepath.Join(tmpExtractDir, "cluster-node-01", "var", "log")
	node2Dir := filepath.Join(tmpExtractDir, "cluster-node-02", "var", "log")
	_ = os.MkdirAll(node1Dir, 0755)
	_ = os.MkdirAll(node2Dir, 0755)

	_ = os.WriteFile(filepath.Join(node1Dir, "iostat.log"), generateMockIostatContent("cluster-node-01", 20, 25.0), 0644)
	_ = os.WriteFile(filepath.Join(node2Dir, "iostat.log"), generateMockIostatContent("cluster-node-02", 20, 65.0), 0644)

	archive := &model.LogArchive{
		ID:          "arc_group_compare_test",
		Filename:    "group_cluster.tar.gz",
		ExtractPath: tmpExtractDir,
		Status:      "ready",
		UploadTime:  time.Now(),
	}
	_ = s.SaveArchive(archive)

	adminToken := "admin_token_group"
	srv.sessions.Store(adminToken, "admin")

	// 开启共图对比权限
	if rule, err := s.GetChartScript("chart_script_iostat_default"); err == nil {
		rule.EnableCompare = true
		_ = s.SaveChartScript(rule)
	}

	// 1. 测试未指定 target_group 和 metrics，验证自动对齐首个分组 (如 "磁盘利用率")
	reqDefault := model.ChartCompareRequest{
		RuleID: "chart_script_iostat_default",
		FilePaths: []string{
			"cluster-node-01/var/log/iostat.log",
			"cluster-node-02/var/log/iostat.log",
		},
	}
	bDefault, _ := json.Marshal(reqDefault)
	httpReq := httptest.NewRequest(http.MethodPost, "/api/archives/arc_group_compare_test/chart-compare", bytes.NewReader(bDefault))
	httpReq.Header.Set("Authorization", "Bearer "+adminToken)
	wDefault := httptest.NewRecorder()
	srv.handleArchiveItem(wDefault, httpReq)

	if wDefault.Code != http.StatusOK {
		t.Fatalf("默认对比请求非 200: %d (%s)", wDefault.Code, wDefault.Body.String())
	}

	var respDefault model.MultiNodeChartResponse
	if err := json.NewDecoder(wDefault.Body).Decode(&respDefault); err != nil {
		t.Fatalf("JSON decode 失败: %v", err)
	}

	if len(respDefault.Groups) == 0 {
		t.Errorf("期望返回与独立查看一致的 Groups 列表，实际为空")
	}
	if respDefault.TargetGroup == "" {
		t.Errorf("期望默认激活首个性能分组，实际为空")
	}
	if len(respDefault.MetricCharts) == 0 {
		t.Fatalf("期望默认展示首个性能分组下的指标图表，实际为空")
	}
	if len(respDefault.XAxis.Data) == 0 {
		t.Errorf("期望 XAxis.Data 包含时间戳序列")
	}

	// 2. 测试显式指定 TargetGroup 为 "写时延"
	reqLatency := model.ChartCompareRequest{
		RuleID: "chart_script_iostat_default",
		FilePaths: []string{
			"cluster-node-01/var/log/iostat.log",
			"cluster-node-02/var/log/iostat.log",
		},
		TargetGroup: "写时延",
	}
	bLatency, _ := json.Marshal(reqLatency)
	httpReq2 := httptest.NewRequest(http.MethodPost, "/api/archives/arc_group_compare_test/chart-compare", bytes.NewReader(bLatency))
	httpReq2.Header.Set("Authorization", "Bearer "+adminToken)
	wLatency := httptest.NewRecorder()
	srv.handleArchiveItem(wLatency, httpReq2)

	if wLatency.Code != http.StatusOK {
		t.Fatalf("指定 TargetGroup 请求非 200: %d (%s)", wLatency.Code, wLatency.Body.String())
	}

	var respLatency model.MultiNodeChartResponse
	if err := json.NewDecoder(wLatency.Body).Decode(&respLatency); err != nil {
		t.Fatalf("JSON decode 失败: %v", err)
	}

	if respLatency.TargetGroup != "写时延" {
		t.Errorf("期望 TargetGroup 为 '写时延'，实际为 '%s'", respLatency.TargetGroup)
	}
	if len(respLatency.MetricCharts) == 0 {
		t.Fatalf("期望包含 '写时延' 分组下的指标图表，实际为空")
	}
	// 验证包含 w_await
	matchedWAwait := false
	for _, mc := range respLatency.MetricCharts {
		if mc.Metric == "w_await" || strings.Contains(mc.Metric, "w_await") {
			matchedWAwait = true
			if len(mc.Series) != 2 {
				t.Errorf("预期包含 2 个节点的折线系列，实际: %d", len(mc.Series))
			}
			break
		}
	}
	if !matchedWAwait {
		t.Errorf("写时延分组下期望命中 w_await 指标图")
	}
}


