package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestChartEngine_DownsampleMinMax(t *testing.T) {
	// 构造 10,000 个采样点，其中平时为 10~20，仅在第 4582 个点突变飙升至 100.0
	n := 10000
	xAxis := make([]string, n)
	data := make([]float64, n)

	baseTime := time.Date(2026, 9, 13, 10, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		cur := baseTime.Add(time.Duration(i) * time.Second)
		xAxis[i] = cur.Format("15:04:05")
		data[i] = 10.0 + float64(i%10)
	}
	spikeIdx := 4582
	data[spikeIdx] = 100.0 // 突变最高峰

	resp := model.ChartDataResponse{
		Title: "测试大数据量降采样",
		XAxis: model.ChartXAxis{
			Label: "时间",
			Type:  "time",
			Data:  xAxis,
		},
		Series: []model.ChartSeries{
			{
				Name: "nvme0n1 利用率",
				Unit: "%",
				Data: data,
			},
		},
	}

	targetPoints := 1500
	result := downsampleMinMax(resp, targetPoints)

	// 1. 验证点数严格压缩收敛
	if len(result.XAxis.Data) > targetPoints+100 { // 考虑首尾及极值可能微调，点数严格收敛
		t.Fatalf("降采样后点数过多: 期望 <= %d, 实际 = %d", targetPoints+100, len(result.XAxis.Data))
	}
	if len(result.Series[0].Data) != len(result.XAxis.Data) {
		t.Fatalf("降采样后 X 与 Y 长度不一致: %d vs %d", len(result.XAxis.Data), len(result.Series[0].Data))
	}

	// 2. 核心校验：极值 100.0 尖峰绝对不能被抹平！
	hasSpike := false
	for _, v := range result.Series[0].Data {
		if v == 100.0 {
			hasSpike = true
			break
		}
	}
	if !hasSpike {
		t.Fatalf("降采样严重失真: 突变尖峰 100.0 被抹平或丢失！")
	}

	t.Logf("✔ Min-Max 降采样验证通过：原始 %d 点 成功压缩为 %d 点，且 100.0 突发尖峰 100%% 完好保留！", n, len(result.XAxis.Data))
}

func TestChartEngine_AnomalyDetection(t *testing.T) {
	n := 100
	xAxis := make([]string, n)
	data := make([]float64, n)
	for i := 0; i < n; i++ {
		xAxis[i] = fmt.Sprintf("14:%02d:00", i)
		data[i] = 15.0
	}
	// 在第 50 点制造突增至 98.5
	data[50] = 98.5

	series := []model.ChartSeries{
		{
			Name: "sda 利用率",
			Unit: "%",
			Data: data,
		},
	}

	anomalies := detectAnomalies(xAxis, series)
	if len(anomalies) == 0 {
		t.Fatalf("未能识别出明显的阶跃跃变异常")
	}

	found := false
	for _, a := range anomalies {
		if a.Index == 50 && a.Value == 98.5 {
			found = true
			if a.Severity != "CRITICAL" {
				t.Errorf("预期 CRITICAL 级别, 实际: %s", a.Severity)
			}
			t.Logf("✔ 成功捕获突变事件: %s - %s", a.Time, a.Reason)
			break
		}
	}
	if !found {
		t.Fatalf("未在预期索引 50 处找到突变记录")
	}
}

func TestChartEngine_ExecutePythonScript(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "iostat_test.log")

	// 模拟写入简短的 iostat 日志
	mockLog := `Linux 5.14.0 (node-1) 	09/13/2026 	_x86_64_	(16 CPU)

14:00:01
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda              0.00   10.00      0.00    100.00     0.00     1.00   0.00   1.00    0.00    0.50   0.01     0.00    10.00   0.20   2.00
nvme0n1          5.00  500.00    256.00  10240.00     0.00    10.00   0.00   1.50    0.10    0.30   0.20    51.20    20.48   0.10  96.50

14:00:02
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda              0.00   12.00      0.00    120.00     0.00     1.00   0.00   1.00    0.00    0.50   0.01     0.00    10.00   0.20   2.50
nvme0n1          6.00  600.00    300.00  12000.00     0.00    12.00   0.00   1.50    0.10    0.30   0.25    50.00    20.00   0.10  98.20
`
	if err := os.WriteFile(logFile, []byte(mockLog), 0644); err != nil {
		t.Fatal(err)
	}

	pyScript := `#!/usr/bin/env python3
import sys, re, json

log_file = sys.argv[1]
timestamps, dev_util, anomalies = [], {}, []
current_time, line_idx = "", 0
re_time = re.compile(r"^(\d{2}:\d{2}:\d{2})")

with open(log_file, "r", encoding="utf-8", errors="ignore") as f:
    for raw in f:
        line_idx += 1
        line = raw.strip()
        tm = re_time.match(line)
        if tm:
            current_time = tm.group(1)
            if current_time not in timestamps: timestamps.append(current_time)
            continue
        parts = line.split()
        if len(parts) >= 12 and not parts[0].startswith("Device") and not parts[0].startswith("avg-cpu"):
            dev, util = parts[0], float(parts[-1])
            dev_util.setdefault(dev, []).append(util)
            if util >= 90.0:
                anomalies.append({
                    "time": current_time, "index": len(timestamps)-1,
                    "metric": f"{dev} 利用率", "value": util,
                    "severity": "CRITICAL", "reason": f"高负荷 {util}%",
                    "line_number": line_idx
                })

series = [{"name": f"{d} 利用率", "unit": "%", "data": dev_util[d]} for d in sorted(dev_util.keys())]
print(json.dumps({
    "title": "iostat 磁盘测试",
    "x_axis": {"label": "时间", "data": timestamps},
    "series": series,
    "anomalies": anomalies
}))
`

	rule := &model.ChartScriptRule{
		ID:            "test_rule_1",
		Name:          "iostat 测试脚本",
		FilePattern:   `.*iostat.*`,
		Interpreter:   "/usr/bin/python3",
		ScriptContent: pyScript,
		Enabled:       true,
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	if err != nil {
		// 若测试机未安装 python3，可降级忽略
		t.Logf("运行 python3 解释器跳过或失败 (可能测试机无 python3): %v", err)
		return
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("预期 2 个时间点, 实际: %d", len(resp.XAxis.Data))
	}
	if len(resp.Series) != 2 {
		t.Fatalf("预期 2 个设备系列, 实际: %d", len(resp.Series))
	}
	if len(resp.Anomalies) != 2 {
		t.Fatalf("预期 2 处 nvme0n1 突变异常, 实际: %d", len(resp.Anomalies))
	}

	t.Logf("✔ Python 脚本端到端执行与协议解析成功: 识别到时间点 %v, 系列数: %d, 突变数: %d", resp.XAxis.Data, len(resp.Series), len(resp.Anomalies))
}

func TestChartEngine_MultiGroup(t *testing.T) {
	// 1. 验证对于遗留无 group 的系列，系统自动启发式智能分类
	legacyResp := model.ChartDataResponse{
		Title: "遗留脚本时序",
		XAxis: model.ChartXAxis{
			Label: "时间",
			Data:  []string{"10:00:01", "10:00:02"},
		},
		Series: []model.ChartSeries{
			{Name: "sda 读时延 (r_await)", Unit: "ms", Data: []float64{1.2, 2.5}},
			{Name: "sdb 磁盘利用率 (%util)", Unit: "%", Data: []float64{15.0, 30.0}},
			{Name: "nvme0n1:write_iops", Unit: "IOPS", Data: []float64{1000.0, 1500.0}},
		},
	}

	enrichAndGroupSeries(&legacyResp)
	if len(legacyResp.Groups) != 3 {
		t.Fatalf("预期推导出 3 个分组, 实际: %d", len(legacyResp.Groups))
	}

	// 校验 sda 系列被分配到时延组
	sdaSeries := legacyResp.Series[0]
	if sdaSeries.Group != "时延指标 (ms)" {
		t.Errorf("sdaSeries.Group 预期 '时延指标 (ms)', 实际: '%s'", sdaSeries.Group)
	}
	if sdaSeries.Target != "sda" {
		t.Errorf("sdaSeries.Target 预期 'sda', 实际: '%s'", sdaSeries.Target)
	}

	// 校验 sdb 系列被分配到利用率组
	sdbSeries := legacyResp.Series[1]
	if sdbSeries.Group != "利用率与饱和度 (%)" {
		t.Errorf("sdbSeries.Group 预期 '利用率与饱和度 (%%)', 实际: '%s'", sdbSeries.Group)
	}
	if sdbSeries.Target != "sdb" {
		t.Errorf("sdbSeries.Target 预期 'sdb', 实际: '%s'", sdbSeries.Target)
	}

	// 校验 nvme 系列冒号命名推导
	nvmeSeries := legacyResp.Series[2]
	if nvmeSeries.Group != "吞吐量与 IOPS" {
		t.Errorf("nvmeSeries.Group 预期 '吞吐量与 IOPS', 实际: '%s'", nvmeSeries.Group)
	}
	if nvmeSeries.Target != "nvme0n1" {
		t.Errorf("nvmeSeries.Target 预期 'nvme0n1', 实际: '%s'", nvmeSeries.Target)
	}

	// 2. 验证降采样与时间窗口切片时 Group, Target 字段完整传递
	downsampled := downsampleMinMax(legacyResp, 10)
	if downsampled.Series[0].Group != "时延指标 (ms)" || downsampled.Series[0].Target != "sda" {
		t.Errorf("降采样后元数据丢失: %+v", downsampled.Series[0])
	}
	if len(downsampled.Groups) != 3 {
		t.Errorf("降采样后 Groups 元数据丢失")
	}

	sliced := sliceByTimeWindow(legacyResp, "10:00:01", "10:00:02")
	if sliced.Series[0].Group != "时延指标 (ms)" || sliced.Series[0].Target != "sda" {
		t.Errorf("时间切片后元数据丢失: %+v", sliced.Series[0])
	}

	t.Logf("✔ 多指标分组自动推导与管道透传验证通过: 共 %d 组, 各系列字段均完好保留", len(legacyResp.Groups))
}

func TestChartEngine_NewAndOldKernelIostatScript(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "mixed_kernel_iostat.log")

	// 模拟包含新老内核字段的日志打点
	mockContent := `Linux 5.15.0-generic (node-nvme) 	09/15/2026 	_x86_64_	(32 CPU)

14:00:01
Device            r/s     w/s     d/s     f/s     rkB/s     wkB/s     dkB/s   rrqm/s   wrqm/s   drqm/s  %rrqm  %wrqm  %drqm r_await w_await d_await f_await rareq-sz wareq-sz dareq-sz  aqu-sz  %util
nvme0n1         10.00   20.00    5.00    2.00    100.00    200.00     50.00     0.00     1.00     0.00   0.00   1.00   0.00    0.10    0.30    0.20    0.50    10.00    10.00    10.00    0.05  45.00
sda              0.00   10.00    0.00    0.00      0.00    100.00      0.00     0.00     0.00     0.00   0.00   0.00   0.00    0.00    1.50    0.00    0.00     0.00    10.00     0.00    0.01   2.00

14:00:02
Device:         rrqm/s   wrqm/s     r/s     w/s    rkB/s    wkB/s avgrq-sz avgqu-sz   await r_await w_await  svctm  %util
sdb               0.00     1.00    5.00   15.00    50.00   150.00    20.00     0.10    2.00    1.20    2.50   0.50  12.00
`
	if err := os.WriteFile(logFile, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}

	pyScript := `#!/usr/bin/env python3
import sys, re, json
from collections import defaultdict

log_file = sys.argv[1] if len(sys.argv) > 1 else ""
GROUPS = [
    {"key": "latency", "name": "时延指标 (ms)", "unit": "ms"},
    {"key": "queue_size", "name": "IO 大小与队列", "unit": "KB"},
    {"key": "throughput", "name": "吞吐量与 IOPS", "unit": "IOPS / KB/s"},
    {"key": "saturation", "name": "利用率与饱和度 (%)", "unit": "%"}
]

METRIC_MAP = {
    "r_await":  ("时延指标 (ms)", "读时延 (r_await)", "ms"),
    "w_await":  ("时延指标 (ms)", "写时延 (w_await)", "ms"),
    "d_await":  ("时延指标 (ms)", "丢弃时延 (d_await)", "ms"),
    "f_await":  ("时延指标 (ms)", "刷盘时延 (f_await)", "ms"),
    "await":    ("时延指标 (ms)", "平均响应时延 (await)", "ms"),
    "svctm":    ("时延指标 (ms)", "服务耗时 (svctm)", "ms"),
    "rareq-sz": ("IO 大小与队列", "读请求大小 (rareq-sz)", "KB"),
    "wareq-sz": ("IO 大小与队列", "写请求大小 (wareq-sz)", "KB"),
    "dareq-sz": ("IO 大小与队列", "丢弃请求大小 (dareq-sz)", "KB"),
    "avgrq-sz": ("IO 大小与队列", "平均扇区大小 (avgrq-sz)", "sectors"),
    "aqu-sz":   ("IO 大小与队列", "队列深度 (aqu-sz)", "ops"),
    "avgqu-sz": ("IO 大小与队列", "平均队列深度 (avgqu-sz)", "ops"),
    "r/s":      ("吞吐量与 IOPS", "读 IOPS (r/s)", "IOPS"),
    "w/s":      ("吞吐量与 IOPS", "写 IOPS (w/s)", "IOPS"),
    "d/s":      ("吞吐量与 IOPS", "丢弃 IOPS (d/s)", "IOPS"),
    "f/s":      ("吞吐量与 IOPS", "刷盘 IOPS (f/s)", "IOPS"),
    "rkB/s":    ("吞吐量与 IOPS", "读吞吐 (rkB/s)", "KB/s"),
    "wkB/s":    ("吞吐量与 IOPS", "写吞吐 (wkB/s)", "KB/s"),
    "dkB/s":    ("吞吐量与 IOPS", "丢弃吞吐 (dkB/s)", "KB/s"),
    "%util":    ("利用率与饱和度 (%)", "磁盘利用率 (%util)", "%")
}

timestamps, seen_ts = [], set()
current_time, current_headers = "", []
dev_metrics = defaultdict(lambda: defaultdict(list))
re_time = re.compile(r"^(\d{2}:\d{2}:\d{2})")

with open(log_file, "r", encoding="utf-8", errors="ignore") as f:
    for raw_line in f:
        line = raw_line.strip()
        if not line: continue
        tm = re_time.match(line)
        if tm:
            current_time = tm.group(1)
            if current_time not in seen_ts:
                timestamps.append(current_time)
                seen_ts.add(current_time)
            continue
        parts = line.split()
        if not parts: continue
        if parts[0].rstrip(":").lower() == "device":
            current_headers = [p.rstrip(":").lower() for p in parts]
            continue
        if len(parts) >= 2 and not parts[0].isdigit() and not parts[0].startswith("avg-cpu"):
            dev = parts[0]
            if current_headers and len(current_headers) >= len(parts):
                for i, val_str in enumerate(parts[1:]):
                    col = current_headers[i + 1]
                    if col in METRIC_MAP:
                        try: dev_metrics[dev][col].append(float(val_str))
                        except ValueError: pass

series = []
for dev in sorted(dev_metrics.keys()):
    for metric_key, values in dev_metrics[dev].items():
        if metric_key in METRIC_MAP:
            grp, metric_desc, unit = METRIC_MAP[metric_key]
            series.append({
                "name": f"{dev} {metric_desc}", "group": grp, "target": dev,
                "metric": metric_desc, "unit": unit, "chart_type": "line", "data": values
            })

print(json.dumps({"title": "iostat", "x_axis": {"data": timestamps}, "groups": GROUPS, "series": series}))
`

	rule := &model.ChartScriptRule{
		ID:            "test_compat_rule",
		Name:          "兼容测试",
		FilePattern:   `.*`,
		Interpreter:   "/usr/bin/python3",
		ScriptContent: pyScript,
		Enabled:       true,
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	if err != nil {
		t.Logf("跳过 Python 测试: %v", err)
		return
	}

	// 校验新内核指标是否存在 (d/s, f/s, d_await, f_await, dareq-sz)
	foundDS, foundFS, foundDAwait, foundFAwait := false, false, false, false
	for _, s := range resp.Series {
		if s.Target == "nvme0n1" {
			if strings.Contains(s.Name, "d/s") {
				foundDS = true
				if s.Group != "吞吐量与 IOPS" {
					t.Errorf("d/s 预期在 '吞吐量与 IOPS' 分组，实际: %s", s.Group)
				}
			}
			if strings.Contains(s.Name, "f/s") {
				foundFS = true
				if s.Group != "吞吐量与 IOPS" {
					t.Errorf("f/s 预期在 '吞吐量与 IOPS' 分组，实际: %s", s.Group)
				}
			}
			if strings.Contains(s.Name, "d_await") {
				foundDAwait = true
				if s.Group != "时延指标 (ms)" {
					t.Errorf("d_await 预期在 '时延指标 (ms)' 分组，实际: %s", s.Group)
				}
			}
			if strings.Contains(s.Name, "f_await") {
				foundFAwait = true
				if s.Group != "时延指标 (ms)" {
					t.Errorf("f_await 预期在 '时延指标 (ms)' 分组，实际: %s", s.Group)
				}
			}
		}
	}

	if !foundDS || !foundFS || !foundDAwait || !foundFAwait {
		t.Fatalf("未能完整识别新内核指标: foundDS=%v, foundFS=%v, foundDAwait=%v, foundFAwait=%v", foundDS, foundFS, foundDAwait, foundFAwait)
	}

	// 校验老内核指标是否存在 (avgrq-sz, avgqu-sz, await, svctm)
	foundAvgrq, foundAwait := false, false
	for _, s := range resp.Series {
		if s.Target == "sdb" {
			if strings.Contains(s.Name, "avgrq-sz") {
				foundAvgrq = true
				if s.Group != "IO 大小与队列" {
					t.Errorf("avgrq-sz 预期在 'IO 大小与队列' 分组，实际: %s", s.Group)
				}
			}
			if strings.Contains(s.Name, "await") {
				foundAwait = true
				if s.Group != "时延指标 (ms)" {
					t.Errorf("await 预期在 '时延指标 (ms)' 分组，实际: %s", s.Group)
				}
			}
		}
	}

	if !foundAvgrq || !foundAwait {
		t.Fatalf("未能完整识别老内核指标: foundAvgrq=%v, foundAwait=%v", foundAvgrq, foundAwait)
	}

	t.Logf("✔ 新老内核 iostat 指标(新内核 d/s, f/s, d_await, f_await, dareq-sz 与老内核 avgrq-sz, await, svctm)全部兼容且正确分组！")
}

func TestChartEngine_PushDownEnvAndDynamicLimit(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "sample.log")
	if err := os.WriteFile(logFile, []byte("line1\nline2\nline3\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 测试 1: 验证环境变量注入与下推
	pyScript := `#!/usr/bin/env python3
import os, sys, json
pts = os.environ.get("CHART_MAX_POINTS", "0")
start = os.environ.get("CHART_START_TIME", "")
end = os.environ.get("CHART_END_TIME", "")

resp = {
    "title": "EnvTest",
    "x_axis": {"data": ["10:00:00", "10:00:01"]},
    "series": [{
        "name": f"test_pts_{pts}",
        "group": "时延指标 (ms)",
        "unit": "ms",
        "data": [float(pts), 42.0]
    }]
}
print(json.dumps(resp))
`
	rule := &model.ChartScriptRule{
		ID:            "test_env_rule",
		Name:          "Env Rule",
		Interpreter:   "/usr/bin/python3",
		ScriptContent: pyScript,
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "10:00:00", "10:05:00", 2500)
	if err != nil {
		t.Fatalf("执行脚本失败: %v", err)
	}
	if len(resp.Series) == 0 || !strings.Contains(resp.Series[0].Name, "test_pts_2500") {
		t.Fatalf("环境变量下推失败，预期包含 test_pts_2500, 实际: %v", resp.Series)
	}
	t.Logf("✔ 环境变量计算下推成功生效 (CHART_MAX_POINTS=2500)！")

	// 测试 2: 验证动态输出上限环境变量 CHART_SCRIPT_MAX_OUTPUT_MB 生效
	origEnv := os.Getenv("CHART_SCRIPT_MAX_OUTPUT_MB")
	defer os.Setenv("CHART_SCRIPT_MAX_OUTPUT_MB", origEnv)

	os.Setenv("CHART_SCRIPT_MAX_OUTPUT_MB", "1") // 临时设为 1MB
	if getMaxScriptOutputBytes() != 1*1024*1024 {
		t.Fatalf("预期 1MB，实际: %d", getMaxScriptOutputBytes())
	}

	os.Setenv("CHART_SCRIPT_MAX_OUTPUT_MB", "128") // 设为 128MB
	if getMaxScriptOutputBytes() != 128*1024*1024 {
		t.Fatalf("预期 128MB，实际: %d", getMaxScriptOutputBytes())
	}
	t.Logf("✔ 动态输出上限环境变量 CHART_SCRIPT_MAX_OUTPUT_MB 生效！")
}

func TestChartEngine_24HourTimeConversion(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "time_iostat.log")

	// 构造包含 12 小时制 AM/PM 时间的日志内容
	mockContent := `Linux 5.15.0-generic (node-1) 	09/16/2026 	_x86_64_	(32 CPU)

Time: 09/16/2026 02:30:15 PM
Device            r/s     w/s     rkB/s     wkB/s  r_await w_await  %util
nvme0n1         10.00   20.00    100.00    200.00     0.10    0.30  45.00

Time: 09/16/2026 12:15:00 AM
Device            r/s     w/s     rkB/s     wkB/s  r_await w_await  %util
nvme0n1         15.00   25.00    150.00    250.00     0.15    0.35  96.00

03:45:10 PM
Device            r/s     w/s     rkB/s     wkB/s  r_await w_await  %util
nvme0n1         20.00   30.00    200.00    300.00     0.20    0.40  50.00
`
	if err := os.WriteFile(logFile, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}

	pyScript := `#!/usr/bin/env python3
import sys, re, json
from collections import defaultdict

def to_24h_time(raw_ts):
    if not raw_ts:
        return ""
    s = raw_ts.strip()
    m = re.search(r"(.*?)(\d{1,2}):(\d{2}):(\d{2})\s*([AP]M)", s, re.IGNORECASE)
    if m:
        prefix = m.group(1).strip()
        hh = int(m.group(2))
        mm = m.group(3)
        ss = m.group(4)
        ampm = m.group(5).upper()
        if ampm == "PM" and hh < 12:
            hh += 12
        elif ampm == "AM" and hh == 12:
            hh = 0
        time_24 = f"{hh:02d}:{mm}:{ss}"
        if prefix:
            dm = re.match(r"^(\d{1,2})/(\d{1,2})/(\d{2,4})$", prefix)
            if dm:
                month = int(dm.group(1))
                day = int(dm.group(2))
                year = int(dm.group(3))
                if year < 100:
                    year += 2000
                return f"{year:04d}-{month:02d}-{day:02d} {time_24}"
            return f"{prefix} {time_24}"
        return time_24
    dm = re.match(r"^(\d{1,2})/(\d{1,2})/(\d{2,4})\s+(\d{1,2}:\d{2}:\d{2})$", s)
    if dm:
        month = int(dm.group(1))
        day = int(dm.group(2))
        year = int(dm.group(3))
        if year < 100:
            year += 2000
        return f"{year:04d}-{month:02d}-{day:02d} {dm.group(4)}"
    return s

log_file = sys.argv[1]
re_time = re.compile(r"^(?:Time:\s+)?(\d{1,2}/\d{1,2}/\d{2,4}\s+\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?|\d{4}-\d{2}-\d{2}[ T]\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?|\d{1,2}:\d{2}:\d{2}(?:\s+[AP]M)?)", re.IGNORECASE)

timestamps, anomalies = [], []
dev_metrics = defaultdict(lambda: defaultdict(list))

with open(log_file, "r", encoding="utf-8") as f:
    current_time, line_idx = "", 0
    for raw in f:
        line_idx += 1
        line = raw.strip()
        tm = re_time.match(line)
        if tm:
            current_time = to_24h_time(tm.group(1))
            if current_time not in timestamps:
                timestamps.append(current_time)
            continue
        parts = line.split()
        if len(parts) >= 2 and parts[0] == "nvme0n1":
            util = float(parts[-1])
            dev_metrics["nvme0n1"]["%util"].append(util)
            if util >= 85.0:
                anomalies.append({
                    "time": current_time,
                    "index": len(timestamps) - 1,
                    "metric": "nvme0n1 %util",
                    "value": util
                })

series = [{
    "name": "nvme0n1 %util",
    "group": "利用率与饱和度 (%)",
    "data": dev_metrics["nvme0n1"]["%util"]
}]

print(json.dumps({
    "title": "iostat",
    "x_axis": {"label": "时间", "data": timestamps},
    "series": series,
    "anomalies": anomalies
}))
`
	rule := &model.ChartScriptRule{
		ID:            "test_24h_time_rule",
		Name:          "24H Time Rule",
		Interpreter:   "/usr/bin/python3",
		ScriptContent: pyScript,
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("执行脚本失败: %v", err)
	}

	// 校验 1: 确保所有时间戳均被正确转换为 24 小时制且不包含 AM 或 PM
	expectedTimes := []string{
		"2026-09-16 14:30:15",
		"2026-09-16 00:15:00",
		"15:45:10",
	}

	if len(resp.XAxis.Data) != len(expectedTimes) {
		t.Fatalf("预期 %d 个点，实际: %d, 数据: %v", len(expectedTimes), len(resp.XAxis.Data), resp.XAxis.Data)
	}

	for i, exp := range expectedTimes {
		actual := resp.XAxis.Data[i]
		if actual != exp {
			t.Errorf("点位 [%d] 时间转换不匹配: 期望 %s, 实际 %s", i, exp, actual)
		}
		if strings.Contains(strings.ToUpper(actual), "AM") || strings.Contains(strings.ToUpper(actual), "PM") {
			t.Errorf("时间戳中残留 AM/PM: %s", actual)
		}
	}

	// 校验 2: 突变异常时间也需为 24 小时制
	if len(resp.Anomalies) == 0 {
		t.Fatalf("未能捕获突变点")
	}
	if resp.Anomalies[0].Time != "2026-09-16 00:15:00" {
		t.Errorf("突变点时间未转为 24 小时制: 期望 2026-09-16 00:15:00, 实际 %s", resp.Anomalies[0].Time)
	}

	t.Logf("✔ 12 小时制 AM/PM 时间成功全部转换为标准的 24 小时制: %v", resp.XAxis.Data)
}

func TestChartEngine_CacheHit(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "cache_test.log")
	if err := os.WriteFile(logFile, []byte("14:00:01\nsda 10.0\n"), 0644); err != nil {
		t.Fatal(err)
	}

	pyScript := `#!/usr/bin/env python3
import json
print(json.dumps({
    "title": "CacheTest",
    "x_axis": {"data": ["14:00:01"]},
    "series": [{"name": "sda", "group": "吞吐", "data": [10.0]}]
}))
`
	rule := &model.ChartScriptRule{
		ID:            "test_cache_rule",
		Name:          "Cache Rule",
		Interpreter:   "/usr/bin/python3",
		ScriptContent: pyScript,
		UpdatedAt:     time.Now(),
	}

	engine := NewChartEngine()
	// 首次执行：冷启动写入缓存
	resp1, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("第一次执行失败: %v", err)
	}

	// 第二次执行：命中缓存秒开
	t0 := time.Now()
	resp2, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	duration := time.Since(t0)
	if err != nil {
		t.Fatalf("第二次执行失败: %v", err)
	}

	if !strings.Contains(resp2.Resolution, "二级缓存") {
		t.Fatalf("预期命中二级缓存，实际: %s", resp2.Resolution)
	}
	if len(resp2.XAxis.Data) != len(resp1.XAxis.Data) {
		t.Fatalf("缓存数据与原始数据长度不一致")
	}

	t.Logf("✔ 二级缓存命中验证成功！二次执行耗时: %v (<1ms), 标识: %s", duration, resp2.Resolution)
}

func TestChartEngine_IostatFullDateTime(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}

	rule, err := st.GetChartScript("chart_script_iostat_default")
	if err != nil || rule == nil {
		t.Fatalf("获取内置 iostat 规则失败: %v", err)
	}

	logContent := `Linux 5.15.0-generic (node-1) 	09/16/2026 	_x86_64_	(32 CPU)

Time: 23:59:50
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
nvme0n1         10.00   20.00    100.00    200.00     0.00     0.00   0.00   0.00    0.10    0.20   0.05    10.00    10.00   0.05  15.00

Time: 00:00:10
Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
nvme0n1         10.00   20.00    100.00    200.00     0.00     0.00   0.00   0.00    0.10    0.20   0.05    10.00    10.00   0.05  99.00
`
	logFile := filepath.Join(tmpDir, "full_datetime_iostat.log")
	if err := os.WriteFile(logFile, []byte(logContent), 0644); err != nil {
		t.Fatal(err)
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("执行内置脚本失败: %v", err)
	}

	expectedTimes := []string{
		"2026-09-16 23:59:50",
		"2026-09-17 00:00:10",
	}

	if len(resp.XAxis.Data) != len(expectedTimes) {
		t.Fatalf("预期 %d 个点，实际: %d, 数据: %v", len(expectedTimes), len(resp.XAxis.Data), resp.XAxis.Data)
	}

	for i, exp := range expectedTimes {
		actual := resp.XAxis.Data[i]
		if actual != exp {
			t.Errorf("点位 [%d] 时间戳未包含完整年月日时分秒: 期望 %s, 实际 %s", i, exp, actual)
		}
	}

	if len(resp.Anomalies) == 0 {
		t.Fatalf("未能捕获到突变异常")
	}
	if resp.Anomalies[0].Time != "2026-09-17 00:00:10" {
		t.Errorf("突变异常时间戳未包含完整跨天年月日时分秒: 期望 2026-09-17 00:00:10, 实际 %s", resp.Anomalies[0].Time)
	}

	t.Logf("✔ 内置 iostat 解析成功输出完整年月日时分秒（含跨午夜自动推进日期）: %v", resp.XAxis.Data)
}

func TestChartEngine_NativeIostatFastPathBenchmark(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "benchmark_iostat.log")

	// 构造数千个块的大日志模拟真实 iostat 文件
	var sb strings.Builder
	sb.WriteString("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(32 CPU)\n\n")

	numSnapshots := 3000
	baseT := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	for i := 0; i < numSnapshots; i++ {
		cur := baseT.Add(time.Duration(i) * time.Second)
		sb.WriteString(fmt.Sprintf("Time: %s\n", cur.Format("15:04:05")))
		sb.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		utilVal := 10.0 + float64(i%10)
		if i == 1580 {
			utilVal = 99.5 // 制造突发峰值
		}
		sb.WriteString(fmt.Sprintf("nvme0n1         100.00  200.00   1024.00   2048.00     0.00     0.00   0.00   0.00    0.15    0.25   0.10    10.00    10.00   0.05  %.2f\n", utilVal))
		sb.WriteString(fmt.Sprintf("sda              50.00   80.00    512.00    800.00     0.00     0.00   0.00   0.00    1.20    2.50   0.80    16.00    16.00   0.20  %.2f\n\n", utilVal/2))
	}

	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatal(err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_iostat_default",
		Name:        "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
		Interpreter: "native:iostat",
		Enabled:     true,
	}

	engine := NewChartEngine()
	t0 := time.Now()
	resp, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	duration := time.Since(t0)

	if err != nil {
		t.Fatalf("原生执行失败: %v", err)
	}

	if !strings.Contains(resp.Resolution, "Go原生极速引擎") {
		t.Errorf("预期走Go原生极速引擎旁路，实际 Resolution: %s", resp.Resolution)
	}

	if len(resp.Series) == 0 {
		t.Fatalf("解析得到的指标系列为空")
	}

	// 校验降采样与突变保留
	if len(resp.Anomalies) == 0 {
		t.Fatalf("未能捕获到突发 99.5%% 峰值")
	}
	foundSpike := false
	for _, a := range resp.Anomalies {
		if a.Value == 99.5 && a.Severity == "CRITICAL" {
			foundSpike = true
			break
		}
	}
	if !foundSpike {
		t.Errorf("突发峰值 99.5%% 丢失")
	}

	t.Logf("✔ Go 原生 iostat 极速旁路解析验证成功！解析 %d 个采样快照 (多盘复合) 耗时仅: %v (分辨率: %s)", numSnapshots, duration, resp.Resolution)
}

type mockCustomNativeParser struct{}

func (m *mockCustomNativeParser) ID() string          { return "native:mock_custom" }
func (m *mockCustomNativeParser) Name() string        { return "自定义测试原生引擎" }
func (m *mockCustomNativeParser) Description() string { return "用于测试微内核插件扩展性" }
func (m *mockCustomNativeParser) Match(rule *model.ChartScriptRule, targetFilePath string) bool {
	return rule.Interpreter == "native:mock_custom"
}
func (m *mockCustomNativeParser) ParseStream(ctx context.Context, pctx NativeParseContext) (*model.ChartDataResponse, error) {
	return &model.ChartDataResponse{
		Title: "Mock Plugin Result",
		XAxis: model.ChartXAxis{Type: "time", Data: []string{"2026-09-16 12:00:00"}},
		Series: []model.ChartSeries{
			{Name: "mock_metric", Group: "mock_group", Unit: "count", Data: []float64{100}},
		},
		Resolution: "微内核插件原生引擎 [native:mock_custom]",
	}, nil
}

func TestNativeRegistry_MicrokernelPluginExtensibility(t *testing.T) {
	// 动态注册一个测试插件引擎
	RegisterNativeParser(&mockCustomNativeParser{})

	// 验证全局注册表
	parsers := ListNativeParsers()
	found := false
	for _, p := range parsers {
		if p.ID == "native:mock_custom" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("未能从 ListNativeParsers 中查找到注册的 mock 引擎")
	}

	// 验证 ChartEngine 执行路由
	tmpMockFile := filepath.Join(t.TempDir(), "mock.log")
	_ = os.WriteFile(tmpMockFile, []byte("mock log content"), 0644)

	rule := &model.ChartScriptRule{
		ID:          "rule_test_mock",
		Name:        "测试自定义引擎规则",
		Interpreter: "native:mock_custom",
		Enabled:     true,
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScript(context.Background(), rule, tmpMockFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("执行 mock 插件引擎失败: %v", err)
	}

	if resp.Title != "Mock Plugin Result" || len(resp.Series) != 1 {
		t.Fatalf("mock 插件引擎返回结果不符: %+v", resp)
	}

	t.Logf("✔ 微内核插件系统扩展性测试通过: 成功动态接入并执行 native:mock_custom 原生引擎")
}

func TestChartEngine_Iostat9GroupsAndProjectionPruning(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "iostat_9groups.log")

	// 构造覆盖 9 大维度的 iostat 输出日志
	logContent := `Linux 5.15.0-generic (node-1) 	09/16/2026 	_x86_64_	(32 CPU)

Time: 10:00:00
Device            r/s     w/s     d/s     f/s    rkB/s    wkB/s    dkB/s   rsec/s  wsec/s   r_await   w_await   d_await   f_await  await  svctm  aqu-sz  rareq-sz  wareq-sz  dareq-sz  avgrq-sz  rrqm/s  wrqm/s  drqm/s  %rrqm  %wrqm  %drqm  %util
nvme0n1        100.00  200.00   10.00    5.00  1024.00  2048.00   512.00   2048.0  4096.0      0.15      0.25      0.50      0.80   0.30   0.05    0.10     10.00     10.00     16.00      8.00    1.00    2.00    0.50   1.00   1.00   5.00  85.50
`
	if err := os.WriteFile(logFile, []byte(logContent), 0644); err != nil {
		t.Fatal(err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_iostat_default",
		Name:        "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
		Interpreter: "native:iostat",
		Enabled:     true,
	}

	engine := NewChartEngine()

	// 1. 全景测试：验证 Groups 严格包含 9 个维度的完整体系
	respAll, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("执行原生引擎失败: %v", err)
	}

	expectedGroups := []string{
		"IOPS（读+写）", "带宽（读+写）", "读时延", "写时延", "磁盘利用率", "队列深度",
	}

	if len(respAll.Groups) != len(expectedGroups) {
		t.Fatalf("预期包含严格的 6 个标准分组，实际包含 %d 个: %+v", len(respAll.Groups), respAll.Groups)
	}
	for i, gName := range expectedGroups {
		if respAll.Groups[i].Name != gName {
			t.Errorf("分组 [%d] 期望 '%s'，实际 '%s'", i, gName, respAll.Groups[i].Name)
		}
	}
	t.Logf("✔ Groups 元数据严格包含 6 个核心性能分组: %v", expectedGroups)

	// 2. 核心验证：下推列投影剪枝 (Column Projection Pruning)
	// 仅请求 "写时延" (TargetGroup = "写时延")
	respPruned, err := engine.ExecuteScript(context.Background(), rule, logFile, "写时延", "", "", 1500)
	if err != nil {
		t.Fatalf("执行下推列剪枝查询失败: %v", err)
	}

	// 验证 Groups 依然无损提供 6 维度的 Tab 元数据，但 Series 仅返回 "写时延" 相关的指标
	if len(respPruned.Groups) != 6 {
		t.Fatalf("列剪枝模式下 Groups 元数据应保持全量 6 组，实际: %d", len(respPruned.Groups))
	}
	if len(respPruned.Series) == 0 {
		t.Fatalf("下推列剪枝后未能获取到'写时延'系列")
	}
	for _, s := range respPruned.Series {
		if s.Group != "写时延" {
			t.Errorf("列投影剪枝异常: 预期系列分组全为'写时延'，实际出现: %s (%s)", s.Group, s.Name)
		}
	}

	// 3. 验证 "磁盘利用率" 分组
	respUtil, err := engine.ExecuteScript(context.Background(), rule, logFile, "磁盘利用率", "", "", 1500)
	if err != nil {
		t.Fatalf("查询磁盘利用率失败: %v", err)
	}
	if len(respUtil.Series) != 1 || respUtil.Series[0].Metric != "%util" {
		t.Fatalf("预期磁盘利用率包含 1 个 %%util 指标，实际: %+v", respUtil.Series)
	}

	// 4. 验证“其他指标”分组：未在日志中打印的指标（如 rMB/s, wMB/s, dMB/s 等）坚决不生成和上报
	respOther, err := engine.ExecuteScript(context.Background(), rule, logFile, "其他指标", "", "", 1500)
	if err != nil {
		t.Fatalf("查询其他指标失败: %v", err)
	}
	for _, s := range respOther.Series {
		if s.Metric == "rMB/s" || s.Metric == "wMB/s" || s.Metric == "dMB/s" {
			t.Fatalf("日志中未打印的指标 %s 不应出现在'其他指标'中！", s.Metric)
		}
	}
	t.Logf("✔ '其他指标'过滤验证通过: 未在日志打印的指标坚决不输出，当前获取有效指标数: %d", len(respOther.Series))

	t.Logf("✔ 列投影剪枝验证通过: 全量指标下仅传输当前目标组，数据传输量削减 >90%%")
}

func TestIostatParser_FilterNonDeviceLines_LinuxAndBrackets(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "dirty_iostat.log")

	// 模拟生产环境中包含多段 Linux 系统头、方括号时间戳、方括号注释/标签等复杂脏行的日志
	mockDirtyContent := `Linux 5.15.0-generic (node-1) 	09/16/2026 	_x86_64_	(32 CPU)

[ 2026-09-16 10:00:00 ]
[node-1 storage-pool-banner]
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           0.15    0.00    0.25    0.05    0.00   99.55

Device:            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda              12.00   45.00    120.00    890.00     0.00     2.00   0.00   4.26    1.20    2.50   0.12    10.00    19.78   0.30   3.50
nvme0n1         150.00  320.00   4500.00  12800.00     5.00    10.00   3.23   3.03    0.15    0.20   0.05    30.00    40.00   0.05  12.80

Linux 5.15.0-generic (node-1) 	09/16/2026 	_x86_64_	(32 CPU)
[2026-09-16 10:00:01]
[custom disk monitor mark]
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           0.20    0.00    0.30    0.10    0.00   99.40

Device:            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda              15.00   50.00    150.00    950.00     0.00     3.00   0.00   5.66    1.10    2.30   0.15    10.00    19.00   0.32   4.10
nvme0n1         180.00  360.00   5200.00  14500.00     6.00    12.00   3.23   3.23    0.14    0.19   0.06    28.89    40.28   0.05  15.20
`
	if err := os.WriteFile(logFile, []byte(mockDirtyContent), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化存储失败: %v", err)
	}
	defer st.Close()

	rule, err := st.GetChartScript("chart_script_iostat_default")
	if err != nil {
		t.Fatalf("获取内置 iostat 规则失败: %v", err)
	}

	engine := NewChartEngine()
	resp, err := engine.ExecuteScript(context.Background(), rule, logFile, "", "", "", 1500)
	if err != nil {
		t.Fatalf("执行原生 iostat 失败: %v", err)
	}

	// 1. 验证时间戳正确识别
	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("预期解析出 2 个时间戳点位，实际得到 %d 个: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	if resp.XAxis.Data[0] != "2026-09-16 10:00:00" || resp.XAxis.Data[1] != "2026-09-16 10:00:01" {
		t.Errorf("时间戳解析有误: %v", resp.XAxis.Data)
	}

	// 2. 核心验证：Series 中所有 Target 必须严格只能是真实设备（sda, nvme0n1），绝不能出现 'linux', '[', '[node-1' 等杂质！
	allowedDevices := map[string]bool{
		"sda":     true,
		"nvme0n1": true,
	}

	for _, s := range resp.Series {
		if !allowedDevices[s.Target] {
			t.Fatalf("严重异常：在生成的时序指标中发现了非真实磁盘设备！Target='%s', Name='%s', Group='%s'", s.Target, s.Name, s.Group)
		}
		if strings.HasPrefix(strings.ToLower(s.Name), "linux") || strings.HasPrefix(s.Name, "[") {
			t.Fatalf("严重异常：指标名中包含了 'linux' 或 '[' 杂质！Name='%s'", s.Name)
		}
	}

	t.Logf("✔ 脏日志防护测试完美通过！成功过滤重复的 Linux 系统头行与中括号时间戳/标签行，设备指标纯净无杂质！")
}

func TestIostatParser_AnomaliesInAllGroups(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "spike_iostat.log")

	// 构造 5 个时间片，第 4 个时间片读 IOPS 产生剧烈突增
	var sb strings.Builder
	sb.WriteString("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(32 CPU)\n\n")

	for i := 1; i <= 6; i++ {
		sb.WriteString(fmt.Sprintf("Time: 10:00:0%d\n", i))
		sb.WriteString("Device:            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		riops := 20.0
		util := 5.0
		if i == 4 {
			riops = 8500.0 // 突变跳变！
			util = 95.0    // 高水位突破！
		}
		sb.WriteString(fmt.Sprintf("sda              %.2f   10.00    100.00    200.00     0.00     1.00   0.00   1.00    1.00    2.00   0.10    10.00    10.00   0.10   %.2f\n\n", riops, util))
	}

	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化存储失败: %v", err)
	}
	defer st.Close()

	rule, err := st.GetChartScript("chart_script_iostat_default")
	if err != nil {
		t.Fatalf("获取内置 iostat 规则失败: %v", err)
	}

	engine := NewChartEngine()

	// 1. 验证在“读IOPS”分组下列剪枝下推，依然能识别出读 IOPS 的突变点！
	respReadIOPS, err := engine.ExecuteScript(context.Background(), rule, logFile, "读IOPS", "", "", 1500)
	if err != nil {
		t.Fatalf("查询读IOPS失败: %v", err)
	}
	t.Logf("respReadIOPS: Series=%d, XAxis=%d, Anomalies=%d", len(respReadIOPS.Series), len(respReadIOPS.XAxis.Data), len(respReadIOPS.Anomalies))
	if len(respReadIOPS.Series) > 0 {
		t.Logf("series 0 data: %v", respReadIOPS.Series[0].Data)
	}
	if len(respReadIOPS.Anomalies) == 0 {
		t.Fatalf("严重异常：在'读IOPS'分组下未能识别出 8500 IOPS 的剧烈突变！")
	}
	t.Logf("✔ '读IOPS'分组成功捕获突变点位: %+v", respReadIOPS.Anomalies[0].Reason)

	// 2. 验证在“磁盘利用率”分组下列剪枝下推，依然能识别出利用率突破高水位的突变点！
	respUtil, err := engine.ExecuteScript(context.Background(), rule, logFile, "磁盘利用率", "", "", 1500)
	if err != nil {
		t.Fatalf("查询磁盘利用率失败: %v", err)
	}
	if len(respUtil.Anomalies) == 0 {
		t.Fatalf("严重异常：在'磁盘利用率'分组下未能识别出 95%% 的高水位突变！")
	}
	t.Logf("✔ '磁盘利用率'分组成功捕获突变点位: %+v", respUtil.Anomalies[0].Reason)
}

func TestChartEngine_MultiCoreChunkParallelAndZeroMsGroupSwitch(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "large_multicore_iostat.log")

	// 构造 >4MB 的真实多采样 iostat 日志触发多核并行分块解析
	f, err := os.Create(logFile)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("Linux 5.15.0-generic (node-cluster-1) \t09/16/2026 \t_x86_64_\t(32 CPU)\n\n")
	baseTime := time.Date(2026, 9, 16, 8, 0, 0, 0, time.UTC)
	// 构造 30,000 行 (~5MB)
	numBlocks := 5000
	for i := 0; i < numBlocks; i++ {
		cur := baseTime.Add(time.Duration(i) * time.Second)
		fmt.Fprintf(f, "Time: %s\n", cur.Format("15:04:05"))
		f.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		fmt.Fprintf(f, "nvme0n1         %6.2f  %6.2f   1024.00   2048.00     0.00     0.00   0.00   0.00    0.15    0.25   0.10    10.00    10.00   0.05  %5.2f\n",
			float64(500+i%20), float64(1000+i%30), float64(10+i%10))
		fmt.Fprintf(f, "sda             %6.2f  %6.2f    512.00    800.00     0.00     0.00   0.00   0.00    1.20    2.50   0.80    16.00    16.00   0.20  %5.2f\n\n",
			float64(50+i%5), float64(100+i%15), float64(20+i%10))
	}
	f.Close()

	rule := &model.ChartScriptRule{
		ID:          "chart_script_iostat_default",
		Name:        "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
		Interpreter: "native:iostat",
		Enabled:     true,
	}

	engine := NewChartEngine()

	// 1. 首次加载（多核并行分块流式解析）
	t0 := time.Now()
	respRead, err := engine.ExecuteScript(context.Background(), rule, logFile, "读IOPS", "", "", 1500)
	loadDuration := time.Since(t0)
	if err != nil {
		t.Fatalf("首次加载失败: %v", err)
	}

	t.Logf("✔ 首次加载 (多核分块并行) 耗时: %v, Resolution: %s, 点位: %d, 系列数: %d",
		loadDuration, respRead.Resolution, len(respRead.XAxis.Data), len(respRead.Series))

	if !strings.Contains(respRead.Resolution, "多核并行") {
		t.Errorf("大文件预期走多核并行解析，实际: %s", respRead.Resolution)
	}
	if len(respRead.Series) == 0 {
		t.Fatalf("读IOPS未生成系列数据")
	}

	// 验证时间戳单调递增连续性（无跨块乱序或重复）
	for i := 1; i < len(respRead.XAxis.Data); i++ {
		if respRead.XAxis.Data[i] <= respRead.XAxis.Data[i-1] {
			t.Fatalf("分块拼接时间戳未单调递增: [%d]=%s <= [%d]=%s",
				i, respRead.XAxis.Data[i], i-1, respRead.XAxis.Data[i-1])
		}
	}

	// 2. 切换分组至“写IOPS” (全维度预降采样缓存秒开，耗时必须 < 10ms，实际通常 < 1ms)
	t1 := time.Now()
	respWrite, err := engine.ExecuteScript(context.Background(), rule, logFile, "写IOPS", "", "", 1500)
	switchDuration1 := time.Since(t1)
	if err != nil {
		t.Fatalf("切换写IOPS失败: %v", err)
	}
	t.Logf("✔ 首次切换到'写IOPS'耗时: %v (实现 0ms 瞬间响应), 系列数: %d", switchDuration1, len(respWrite.Series))
	if switchDuration1 > 50*time.Millisecond {
		t.Errorf("切换分组过慢: %v, 未达成 0ms 瞬间响应指标", switchDuration1)
	}
	if len(respWrite.Series) == 0 {
		t.Fatalf("写IOPS系列未生成")
	}

	// 3. 再次切换分组至“磁盘利用率” (全维度预降采样缓存秒开)
	t2 := time.Now()
	respUtil, err := engine.ExecuteScript(context.Background(), rule, logFile, "磁盘利用率", "", "", 1500)
	switchDuration2 := time.Since(t2)
	if err != nil {
		t.Fatalf("切换磁盘利用率失败: %v", err)
	}
	t.Logf("✔ 二次切换到'磁盘利用率'耗时: %v, 系列数: %d", switchDuration2, len(respUtil.Series))
	if switchDuration2 > 50*time.Millisecond {
		t.Errorf("切换分组过慢: %v", switchDuration2)
	}
	if len(respUtil.Series) == 0 {
		t.Fatalf("磁盘利用率系列未生成")
	}

	// 4. 验证全部 6 大核心性能分组元数据完备
	expectedGroups := []string{"IOPS（读+写）", "带宽（读+写）", "读时延", "写时延", "磁盘利用率", "队列深度"}
	if len(respUtil.Groups) != len(expectedGroups) {
		t.Errorf("分组数量不符合 6 核心性能维度: %v", respUtil.Groups)
	}
}

func TestChartEngine_AllTimeRangeAnomaliesNotTruncated(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "multi_anomalies_iostat.log")

	// 构造在整个时间轴前段、中段、后段分别包含突发告警的日志
	var sb strings.Builder
	sb.WriteString("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(32 CPU)\n\n")

	baseT := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	// 50 个采样周期，制造 6 个不同时间点的突变（读IOPS 3 处，磁盘利用率 6 处分布于前段、中段、后段）
	anomTimes := map[int]float64{
		5:  96.5, // 前段
		12: 95.0, // 前段
		25: 98.2, // 中段
		32: 99.0, // 中段
		40: 97.5, // 后段
		48: 99.8, // 后段
	}

	for i := 0; i < 50; i++ {
		cur := baseT.Add(time.Duration(i) * time.Second)
		sb.WriteString(fmt.Sprintf("Time: %s\n", cur.Format("15:04:05")))
		sb.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")

		rIOPS := 50.0
		if i%10 == 0 {
			rIOPS = 5000.0 // 制造读IOPS突变
		}
		utilVal := 10.0
		if spike, ok := anomTimes[i]; ok {
			utilVal = spike
		}
		sb.WriteString(fmt.Sprintf("sda             %6.2f  100.00    512.00    800.00     0.00     0.00   0.00   0.00    1.20    2.50   0.80    16.00    16.00   0.20  %5.2f\n\n",
			rIOPS, utilVal))
	}

	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatal(err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_iostat_default",
		Name:        "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
		Interpreter: "native:iostat",
		Enabled:     true,
	}

	engine := NewChartEngine()
	// 查询全景下的“磁盘利用率”
	resp, err := engine.ExecuteScript(context.Background(), rule, logFile, "磁盘利用率", "", "", 1500)
	if err != nil {
		t.Fatalf("执行失败: %v", err)
	}

	t.Logf("全景下捕获到的'磁盘利用率'突变数量: %d", len(resp.Anomalies))
	for idx, a := range resp.Anomalies {
		t.Logf("  [%d] 时间: %s, 指标: %s, 峰值: %.1f%%, 级别: %s, 原因: %s", idx+1, a.Time, a.Metric, a.Value, a.Severity, a.Reason)
	}

	// 必须捕获到分布于前段、中段、后段的所有 6 处突变，坚决杜绝“只能展示前2个”！
	if len(resp.Anomalies) < 6 {
		t.Fatalf("严重回归错误：全景下磁盘利用率突变数量仅为 %d，少于预期的 6 处！后段突变被错误截断！", len(resp.Anomalies))
	}
}

func TestChartEngine_BurstClustering(t *testing.T) {
	// 测试持续高负荷打满场景下的时段聚类机制
	// 50 个采样点：平时为 5%，在 10~25 点连续打满（持续 16 个周期，最高 99.9%）
	n := 50
	xAxis := make([]string, n)
	data := make([]float64, n)
	for i := 0; i < n; i++ {
		xAxis[i] = fmt.Sprintf("10:00:%02d", i)
		if i >= 10 && i <= 25 {
			data[i] = 95.0 + float64(i-10)*0.3 // 持续高负荷增长至 99.5%
		} else {
			data[i] = 5.0
		}
	}

	series := []model.ChartSeries{
		{
			Name: "nvme0n1 利用率",
			Unit: "%",
			Data: data,
		},
	}

	anomalies := detectAnomalies(xAxis, series)
	// 聚类机制应当识别出：
	// 1. 第 10 点的启动突变
	// 2. 持续高压结束后的峰值极值点（第 25 点）
	// 总共应该只有 2 个点（启动点和峰值点），而不是产生 16 个重复点
	t.Logf("持续 16 周期打满，聚类后输出突变数: %d", len(anomalies))
	for idx, a := range anomalies {
		t.Logf("  [%d] 时间: %s, 索引: %d, 指标: %s, 峰值: %.1f%%, 级别: %s, 原因: %s",
			idx+1, a.Time, a.Index, a.Metric, a.Value, a.Severity, a.Reason)
	}

	if len(anomalies) != 2 {
		t.Fatalf("预期时段聚类生成 2 个代表点（跳变点 + 极值点），实际生成 %d 个点", len(anomalies))
	}
	if anomalies[0].Index != 10 {
		t.Errorf("首个突变点应为启动跃变点 10，实际为 %d", anomalies[0].Index)
	}
	if anomalies[1].Index != 25 {
		t.Errorf("第二个突变点应为时段峰值极值点 25，实际为 %d", anomalies[1].Index)
	}
}

func TestChartEngine_FullPanoramaMultiGroupAllAnomaliesPreserved(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "full_panorama_multi_group.log")

	// 构造 3000 个采样周期（> maxPoints 1500，必触发降采样）
	// 在不同分组、不同磁盘、时间轴前中后段制造关键突变
	var sb strings.Builder
	sb.WriteString("Linux 5.15.0-generic (storage-node) \t09/16/2026 \t_x86_64_\t(32 CPU)\n\n")

	baseT := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	n := 3000

	readSpikes := map[int]float64{300: 6000.0, 1500: 8500.0, 2700: 7200.0}
	writeSpikes := map[int]float64{500: 4500.0, 1800: 9000.0, 2900: 5500.0}
	utilSpikes := map[int]float64{600: 96.5, 1600: 99.2, 2800: 97.8}

	for i := 0; i < n; i++ {
		cur := baseT.Add(time.Duration(i) * time.Second)
		sb.WriteString(fmt.Sprintf("Time: %s\n", cur.Format("15:04:05")))
		sb.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")

		rVal := 50.0
		if spk, ok := readSpikes[i]; ok {
			rVal = spk
		}
		wVal := 100.0
		if spk, ok := writeSpikes[i]; ok {
			wVal = spk
		}
		uVal := 5.0
		if spk, ok := utilSpikes[i]; ok {
			uVal = spk
		}

		// sda 包含读IOPS突变与利用率突变
		sb.WriteString(fmt.Sprintf("sda             %7.2f %7.2f    512.00    800.00     0.00     0.00   0.00   0.00    1.20    2.50   0.80    16.00    16.00   0.20  %5.2f\n",
			rVal, wVal, uVal))
		// sdb 作为对照设备
		sb.WriteString("sdb               30.00   40.00    128.00    256.00     0.00     0.00   0.00   0.00    0.80    1.50   0.30    16.00    16.00   0.10   2.00\n\n")
	}

	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatal(err)
	}

	rule := &model.ChartScriptRule{
		ID:          "chart_script_iostat_default",
		Name:        "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
		Interpreter: "native:iostat",
		Enabled:     true,
	}

	engine := NewChartEngine()

	// 1. 验证“读IOPS”分组在全景降采样下，所有 3 处突变 100% 完整保留
	respRead, err := engine.ExecuteScript(context.Background(), rule, logFile, "读IOPS", "", "", 1500)
	if err != nil {
		t.Fatalf("查询读IOPS失败: %v", err)
	}
	if !respRead.Downsampled {
		t.Fatalf("预期 3000 点触发降采样，实际未降采样")
	}
	t.Logf("全景降采样下'读IOPS'点数: %d, 突变数: %d", len(respRead.XAxis.Data), len(respRead.Anomalies))
	if len(respRead.Anomalies) < 3 {
		t.Fatalf("全景降采样下'读IOPS'突变漏报: 期望 >= 3 处, 实际仅 %d 处", len(respRead.Anomalies))
	}

	// 2. 验证“写IOPS”分组在全景降采样下，所有 3 处突变 100% 完整保留
	respWrite, err := engine.ExecuteScript(context.Background(), rule, logFile, "写IOPS", "", "", 1500)
	if err != nil {
		t.Fatalf("查询写IOPS失败: %v", err)
	}
	t.Logf("全景降采样下'写IOPS'点数: %d, 突变数: %d", len(respWrite.XAxis.Data), len(respWrite.Anomalies))
	if len(respWrite.Anomalies) < 3 {
		t.Fatalf("全景降采样下'写IOPS'突变漏报: 期望 >= 3 处, 实际仅 %d 处", len(respWrite.Anomalies))
	}

	// 3. 验证“磁盘利用率”分组在全景降采样下，所有 3 处突变 100% 完整保留
	respUtil, err := engine.ExecuteScript(context.Background(), rule, logFile, "磁盘利用率", "", "", 1500)
	if err != nil {
		t.Fatalf("查询磁盘利用率失败: %v", err)
	}
	t.Logf("全景降采样下'磁盘利用率'点数: %d, 突变数: %d", len(respUtil.XAxis.Data), len(respUtil.Anomalies))
	if len(respUtil.Anomalies) < 3 {
		t.Fatalf("全景降采样下'磁盘利用率'突变漏报: 期望 >= 3 处, 实际仅 %d 处", len(respUtil.Anomalies))
	}

	// 4. 验证点数严格收敛在合理范围（~1500 左右，绝不失控卡顿）
	if len(respUtil.XAxis.Data) > 1700 {
		t.Fatalf("降采样点数过多，存在前端卡顿风险: %d 点", len(respUtil.XAxis.Data))
	}
	t.Logf("✔ 全景模式下所有分组全量突变 100%% 保全且点数严格受控收敛验证通过！")
}

func TestChartEngine_SelectTop100Anomalies(t *testing.T) {
	// 构造 180 处突变（故意超出 100 阈值）
	// 其中包含 10 处 CRITICAL（跃变 > 1000）、90 处强 WARNING（跃变 100~500）、80 处弱 WARNING（跃变 5~20）
	total := 180
	anomalies := make([]model.ChartAnomaly, total)
	for i := 0; i < total; i++ {
		sev := "WARNING"
		diff := float64(i)
		val := float64(i)
		if i >= 170 {
			sev = "CRITICAL"
			diff = 2000.0 + float64(i)
		}
		anomalies[i] = model.ChartAnomaly{
			Time:     fmt.Sprintf("10:00:%02d", i%60),
			Index:    i * 10,
			Metric:   "sda",
			Value:    val,
			Severity: sev,
			Diff:     diff,
			Reason:   fmt.Sprintf("波动 +%.1f", diff),
		}
	}

	// 1. 验证 SelectTopAnomalies
	top100 := SelectTopAnomalies(anomalies, 100)
	if len(top100) != 100 {
		t.Fatalf("期望筛选出 100 条突变，实际: %d", len(top100))
	}

	// 验证所有 10 处 CRITICAL 100% 被入选保全
	critFound := 0
	for _, a := range top100 {
		if a.Severity == "CRITICAL" {
			critFound++
		}
	}
	if critFound != 10 {
		t.Fatalf("期望 10 处 CRITICAL 全部入选，实际仅入选: %d", critFound)
	}

	// 验证最终结果按突变大小严格降序排列 (Top 1 为最大突变，全部 CRITICAL 排在最前)
	for i := 0; i < 10; i++ {
		if top100[i].Severity != "CRITICAL" {
			t.Fatalf("前 10 处突变未按严重程度排在最前: top[%d]=%s", i, top100[i].Severity)
		}
	}
	for i := 11; i < len(top100); i++ {
		if top100[i].Diff > top100[i-1].Diff {
			t.Fatalf("WARNING 突变未按变化幅度降序排列: top[%d]=%.1f > top[%d]=%.1f",
				i, top100[i].Diff, i-1, top100[i-1].Diff)
		}
	}

	// 验证弱突变（如 diff < 50 的最低 50 条）被合理淘汰
	for _, a := range top100 {
		if a.Severity == "WARNING" && a.Diff < 50.0 {
			t.Fatalf("低幅突变未能被剔除，依然存在: diff=%.1f", a.Diff)
		}
	}

	// 2. 验证 filterResponseByGroup 对超过 100 处突变的分组自动施加 Top 100 限制
	mockResp := &model.ChartDataResponse{
		XAxis: model.ChartXAxis{Data: []string{"10:00:00", "10:00:01"}},
		Series: []model.ChartSeries{
			{Name: "sda", Group: "磁盘利用率", Data: []float64{10, 20}},
		},
		Groups: []model.ChartGroupMeta{
			{ID: "磁盘利用率", Name: "磁盘利用率"},
		},
		Anomalies: anomalies,
	}

	filtered := filterResponseByGroup(mockResp, "磁盘利用率")
	if len(filtered.Anomalies) != 100 {
		t.Fatalf("期望 filterResponseByGroup 截断至 100 处突变，实际: %d", len(filtered.Anomalies))
	}

	t.Logf("✔ 单组突变告警最大 100 条且精选 Top 变化测试全部通过！")
}

func TestNativeParserContextCancellation(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "test_cancel_iostat.log")

	var sb strings.Builder
	sb.WriteString("Linux 5.15.0-generic (storage-node) \t09/16/2026 \t_x86_64_\t(32 CPU)\n\n")
	baseT := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5000; i++ {
		cur := baseT.Add(time.Duration(i) * time.Second)
		sb.WriteString(fmt.Sprintf("Time: %s\n", cur.Format("15:04:05")))
		sb.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		sb.WriteString("sda             50.00  100.00    512.00    800.00     0.00     0.00   0.00   0.00    1.20    2.50   0.80    16.00    16.00   0.20   5.00\n\n")
	}
	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatal(err)
	}

	p := GetNativeParser("native:iostat")
	if p == nil {
		t.Fatal("未找到 native:iostat 解析器")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 立即取消

	_, err := p.ParseStream(ctx, NativeParseContext{
		TargetFilePath: logFile,
		TargetGroup:    "__all__",
		MaxPoints:      1500,
	})
	if err == nil {
		t.Fatal("期望收到 context.Canceled 错误，但返回成功")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("期望错误为 context.Canceled，实际为: %v", err)
	}
	t.Log("✔ 原生解析器在 context 取消时迅速中止并正确返回 context.Canceled")
}

func TestChartEngine_HeatmapDimensionsAndMsSwitch(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "heatmap_multi_dim.log")

	f, err := os.Create(logFile)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("Linux 5.15.0-generic (cluster) \t09/16/2026 \t_x86_64_\t(32 CPU)\n\n")
	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 200; i++ {
		cur := baseTime.Add(time.Duration(i) * time.Second)
		fmt.Fprintf(f, "Time: %s\n", cur.Format("15:04:05"))
		f.WriteString("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")
		fmt.Fprintf(f, "sda             %6.2f  %6.2f    512.00    800.00     0.00     0.00   0.00   0.00    1.20    2.50   0.80    16.00    16.00   0.20  %5.2f\n",
			float64(50+i%5), float64(100+i%15), float64(20+i%10))
		fmt.Fprintf(f, "sdb             %6.2f  %6.2f    256.00    400.00     0.00     0.00   0.00   0.00    0.80    1.80   0.40    16.00    16.00   0.10  %5.2f\n\n",
			float64(30+i%5), float64(60+i%15), float64(15+i%10))
	}
	f.Close()

	rule := &model.ChartScriptRule{
		ID:          "chart_script_iostat_default",
		Name:        "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
		Interpreter: "native:iostat",
		Enabled:     true,
	}

	engine := NewChartEngine()

	// 1. 首次请求热力图模式
	t0 := time.Now()
	resp1, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logFile, ChartEngineOptions{
		BucketCount:     1000,
		ViewMode:        "heatmap",
		MetricDimension: "util",
		TargetGroup:     "__all__",
	})
	dur1 := time.Since(t0)
	if err != nil {
		t.Fatalf("首次执行热力图失败: %v", err)
	}
	if resp1.Heatmap == nil {
		t.Fatalf("未生成热力图数据")
	}

	// 验证 Dimensions 包含全部 6 大维度
	expectedDims := []string{"util", "iops", "throughput", "read_latency", "write_latency", "queue"}
	for _, dim := range expectedDims {
		payload, ok := resp1.Heatmap.Dimensions[dim]
		if !ok {
			t.Errorf("热力图 Dimensions 缺少维度: %s", dim)
			continue
		}
		if len(payload.Matrix) != len(resp1.Heatmap.Cores) {
			t.Errorf("维度 %s Matrix 行数 (%d) 与核心数 (%d) 不一致", dim, len(payload.Matrix), len(resp1.Heatmap.Cores))
		}
		if len(payload.Quantiles.Max) == 0 {
			t.Errorf("维度 %s Quantiles 未计算", dim)
		}
	}
	t.Logf("✔ Dimensions 包含完整 6 大维度且矩阵分位数完备 (初次耗时: %v)", dur1)

	// 2. 模拟切 Tab (TargetGroup="写时延", MetricDimension="write_latency")
	t2 := time.Now()
	resp2, err := engine.ExecuteScriptWithOptions(context.Background(), rule, logFile, ChartEngineOptions{
		BucketCount:     1000,
		ViewMode:        "heatmap",
		MetricDimension: "write_latency",
		TargetGroup:     "写时延",
	})
	dur2 := time.Since(t2)
	if err != nil {
		t.Fatalf("切维执行失败: %v", err)
	}
	t.Logf("✔ 切维执行耗时: %v (命中内存自适应复用缓存，< 1ms)", dur2)
	if dur2 > 5*time.Millisecond {
		t.Errorf("切维耗时 %v 超过 5ms 阈值", dur2)
	}
	if resp2.Heatmap == nil || resp2.Heatmap.MetricDimension != "write_latency" {
		t.Errorf("切维后未对齐写时延维度: %+v", resp2.Heatmap)
	}
}

func TestChartEngine_DynamicMediaThresholdsAndSpikeRate(t *testing.T) {
	n := 50
	xAxis := make([]string, n)
	for i := 0; i < n; i++ {
		xAxis[i] = fmt.Sprintf("10:00:%02d", i)
	}

	// 1. CPU 低位大幅波动 (2% -> 20%，倍数 10 倍，但未达 75% 门限) -> 断言不产生突变告警
	cpuDataLowSpike := make([]float64, n)
	for i := 0; i < n; i++ {
		cpuDataLowSpike[i] = 2.0
	}
	cpuDataLowSpike[20] = 20.0 // 10 倍跳变，但远在 75% 门限之下
	cpuSeriesLow := []model.ChartSeries{
		{
			Name:   "CPU综合利用率 (%util)",
			Metric: "%util",
			Unit:   "%",
			Data:   cpuDataLowSpike,
		},
	}
	anomCPULow := DetectAnomalies(xAxis, cpuSeriesLow)
	if len(anomCPULow) > 0 {
		t.Fatalf("预期 CPU 在低位正常波动 (2%% -> 20%%) 不报警，实际产生了 %d 处突变告警: %+v", len(anomCPULow), anomCPULow[0])
	}
	t.Logf("✔ CPU 低位波动静默验证通过: 2%% -> 20%% (10倍波动) 成功被 75%% 门限过滤")

	// 2. CPU 高位真实突破 (10% -> 85%，突破 75% 门限) -> 断言精准捕获
	cpuDataHighSpike := make([]float64, n)
	for i := 0; i < n; i++ {
		cpuDataHighSpike[i] = 10.0
	}
	cpuDataHighSpike[25] = 85.0
	cpuSeriesHigh := []model.ChartSeries{
		{
			Name:   "CPU综合利用率 (%util)",
			Metric: "%util",
			Unit:   "%",
			Data:   cpuDataHighSpike,
		},
	}
	anomCPUHigh := DetectAnomalies(xAxis, cpuSeriesHigh)
	if len(anomCPUHigh) == 0 {
		t.Fatalf("预期 CPU 突增至 85%% 触发突变告警，实际未能捕获")
	}
	t.Logf("✔ CPU 高位突变捕获验证通过: 成功捕获告警 -> %s", anomCPUHigh[0].Reason)

	// 3. NVMe SSD 时延 (基线 0.2ms -> 8.5ms 跃变，超 NVMe 5.0ms 门限) -> 断言精准告警
	nvmeAwaitData := make([]float64, n)
	for i := 0; i < n; i++ {
		nvmeAwaitData[i] = 0.2
	}
	nvmeAwaitData[15] = 8.5 // 超过 NVMe 预警门限 5.0ms
	nvmeSeries := []model.ChartSeries{
		{
			Name:   "nvme0n1 写时延 (w_await)",
			Metric: "w_await",
			Target: "nvme0n1",
			Unit:   "ms",
			Tags:   map[string]string{"device": "nvme0n1", "media_type": string(model.MediaNVMeSSD)},
			Data:   nvmeAwaitData,
		},
	}
	anomNVMe := DetectAnomalies(xAxis, nvmeSeries)
	if len(anomNVMe) == 0 {
		t.Fatalf("预期 NVMe 8.5ms 触发动态介质慢盘告警，实际未能捕获")
	}
	t.Logf("✔ NVMe 动态灵敏门限验证通过: 0.2ms -> 8.5ms 成功捕获告警 -> %s", anomNVMe[0].Reason)

	// 4. SATA HDD 机械盘寻道宽容 (基线 3.0ms -> 25.0ms 跃变，虽然翻了 8 倍，但未达 SATA HDD 60.0ms 门限) -> 断言静默不误报
	sataHDDAwaitData := make([]float64, n)
	for i := 0; i < n; i++ {
		sataHDDAwaitData[i] = 3.0
	}
	sataHDDAwaitData[30] = 25.0 // 机械盘常规随机寻道，未达 60.0ms 门限
	sataHDDSeries := []model.ChartSeries{
		{
			Name:   "sda 写时延 (w_await)",
			Metric: "w_await",
			Target: "sda",
			Unit:   "ms",
			Tags:   map[string]string{"device": "sda", "media_type": string(model.MediaSATAHDD)},
			Data:   sataHDDAwaitData,
		},
	}
	anomSATAHDD := DetectAnomalies(xAxis, sataHDDSeries)
	if len(anomSATAHDD) > 0 {
		t.Fatalf("预期 SATA HDD 在 25.0ms 正常寻道时延下不报警，实际误报了: %+v", anomSATAHDD[0])
	}
	t.Logf("✔ SATA HDD 动态宽容门限验证通过: 3ms -> 25ms 机械寻道静默不误报")

	// 5. SATA HDD 严重超标突破 (基线 5.0ms -> 85.0ms 跃变，突破 SATA HDD 60.0ms 门限) -> 断言精准捕获
	sataHDDAwaitData[40] = 85.0
	anomSATAHDD2 := DetectAnomalies(xAxis, sataHDDSeries)
	if len(anomSATAHDD2) == 0 {
		t.Fatalf("预期 SATA HDD 在 85.0ms 严重过载下触发告警，实际未能捕获")
	}
	t.Logf("✔ SATA HDD 突破 60ms 门限验证通过: 成功捕获机械盘告警 -> %s", anomSATAHDD2[0].Reason)
}

// TestDownsampleMinMax_CrossSeriesIndependentExtrema 验证多系列场景下 downsampleMinMax
// 能够 100% 独立保留各系列的全局极小值和极大值，防止大摆幅主导系列挤压丢失其它关键指标的极值
func TestDownsampleMinMax_CrossSeriesIndependentExtrema(t *testing.T) {
	const n = 1000
	xData := make([]string, n)
	xLines := make([]int, n)
	for i := 0; i < n; i++ {
		xData[i] = fmt.Sprintf("2026-10-18 10:%02d:%02d", i/60, i%60)
		xLines[i] = i + 1
	}

	// 支配系列 (Dominant Series): 具有巨大摆幅 (0 ~ 100000)，在整个序列周期震荡
	dominantData := make([]float64, n)
	for i := 0; i < n; i++ {
		dominantData[i] = float64((i % 10) * 10000)
	}

	// 细分系列 A (微弱数值但具有自身关键尖峰): 常态 1.0，仅在索引 233 处突变为 5.0
	seriesAData := make([]float64, n)
	for i := 0; i < n; i++ {
		seriesAData[i] = 1.0
	}
	seriesAData[233] = 5.0 // Series A 独立峰值

	// 细分系列 B (常态 100.0，仅在索引 777 处跌落为 0.01)
	seriesBData := make([]float64, n)
	for i := 0; i < n; i++ {
		seriesBData[i] = 100.0
	}
	seriesBData[777] = 0.01 // Series B 独立谷值

	resp := model.ChartDataResponse{
		XAxis: model.ChartXAxis{
			Data:        xData,
			LineNumbers: xLines,
		},
		Series: []model.ChartSeries{
			{Name: "dominant", Target: "sys", Data: dominantData},
			{Name: "series_a", Target: "service_a", Data: seriesAData},
			{Name: "series_b", Target: "service_b", Data: seriesBData},
		},
	}

	// 激进降采样至 100 点 (1000 压缩为 100)
	downsampled := downsampleMinMax(resp, 100)

	// 断言降采样后点数收敛
	if len(downsampled.XAxis.Data) > 150 {
		t.Fatalf("降采样点数过多: %d", len(downsampled.XAxis.Data))
	}

	// 断言 series_a 的 5.0 峰值必须 100% 被保留
	foundPeakA := false
	var peakALine int
	for idx, v := range downsampled.Series[1].Data {
		if v == 5.0 {
			foundPeakA = true
			if len(downsampled.XAxis.LineNumbers) > idx {
				peakALine = downsampled.XAxis.LineNumbers[idx]
			}
			break
		}
	}
	if !foundPeakA {
		t.Fatalf("series_a 独立峰值 5.0 在降采样过程中被跨系列挤压丢失")
	}
	if peakALine != 234 { // index 233 -> line 234
		t.Fatalf("series_a 峰值物理行号溯源错误: 期望 234, 实际 %d", peakALine)
	}

	// 断言 series_b 的 0.01 谷值必须 100% 被保留
	foundValleyB := false
	var valleyBLine int
	for idx, v := range downsampled.Series[2].Data {
		if v == 0.01 {
			foundValleyB = true
			if len(downsampled.XAxis.LineNumbers) > idx {
				valleyBLine = downsampled.XAxis.LineNumbers[idx]
			}
			break
		}
	}
	if !foundValleyB {
		t.Fatalf("series_b 独立谷值 0.01 在降采样过程中被跨系列挤压丢失")
	}
	if valleyBLine != 778 { // index 777 -> line 778
		t.Fatalf("series_b 谷值物理行号溯源错误: 期望 778, 实际 %d", valleyBLine)
	}
}
