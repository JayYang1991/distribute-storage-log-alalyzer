package manager

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// TestUniversalParsers 测试通用解析原语
func TestUniversalParsers(t *testing.T) {
	// 1. Generic KV (INI / Conf / Properties)
	iniContent := `
# 集群全局配置
[global]
cluster_network = 192.168.1.0/24 # 内网
fsid = a7f6428f-6234-4b52-b43e-b833441639c4

[osd]
osd_heartbeat_grace = 20
osd_op_thread_timeout = 30
debug_osd = 0/0
`
	kv1 := ParseGenericKV(iniContent, "=", []string{"#", ";"}, true)
	if kv1["osd.osd_heartbeat_grace"] != "20" {
		t.Fatalf("expected osd.osd_heartbeat_grace to be 20, got %s", kv1["osd.osd_heartbeat_grace"])
	}
	if kv1["global.cluster_network"] != "192.168.1.0/24" {
		t.Fatalf("expected global.cluster_network, got %s", kv1["global.cluster_network"])
	}

	// 2. Hierarchical Flatten (JSON)
	jsonContent := `{
		"raft": {
			"election_timeout_ms": 5000,
			"peers": ["node1", "node2"]
		},
		"storage": {
			"cache_mb": 4096
		}
	}`
	kv2, err := ParseHierarchicalFlatten(jsonContent)
	if err != nil {
		t.Fatalf("json flatten failed: %v", err)
	}
	if kv2["raft.election_timeout_ms"] != "5000" {
		t.Fatalf("expected raft.election_timeout_ms 5000, got %s", kv2["raft.election_timeout_ms"])
	}
	if kv2["raft.peers[0]"] != "node1" {
		t.Fatalf("expected raft.peers[0] node1, got %s", kv2["raft.peers[0]"])
	}

	// 3. XML Properties (HDFS)
	xmlContent := `<?xml version="1.0"?>
	<configuration>
		<property>
			<name>dfs.replication</name>
			<value>3</value>
		</property>
		<property>
			<name>dfs.datanode.handler.count</name>
			<value>10</value>
		</property>
	</configuration>`
	kv3, err := ParseXMLProperties(xmlContent)
	if err != nil {
		t.Fatalf("xml property parse failed: %v", err)
	}
	if kv3["dfs.replication"] != "3" {
		t.Fatalf("expected dfs.replication 3, got %s", kv3["dfs.replication"])
	}

	// 4. Regex Named Capture (自研专有语法)
	customDSL := `
	SET PARAM chunk_size = 64MB
	SET PARAM enable_wal = true
	`
	kv4 := ParseRegexNamed(customDSL, `SET\s+PARAM\s+(?P<key>[\w\.\-]+)\s*=\s*(?P<val>[^\r\n#;]+)`)
	if kv4["chunk_size"] != "64MB" || kv4["enable_wal"] != "true" {
		t.Fatalf("custom DSL parse failed: %+v", kv4)
	}

	// 5. Log Startup Banner (纯日志无配置文件逆向推导)
	logText := `
2026-09-27 10:00:01.123 [INFO] System boot starting...
2026-09-27 10:00:02.000 [INIT] NebulaStorage engine starting with parameters:
max_connections = 5000
worker_threads = 64
raft_sync_mode = sync
2026-09-27 10:00:02.500 [INFO] Engine initialization complete.
2026-09-27 10:00:03.000 [INFO] Listening on 0.0.0.0:9000
`
	kv5 := ParseLogStartupBanner(logText, "starting with parameters:", "initialization complete", "")
	if kv5["max_connections"] != "5000" || kv5["raft_sync_mode"] != "sync" {
		t.Fatalf("log startup banner extraction failed: %+v", kv5)
	}
}

// TestNoiseFilterAndEquivalence 测试环境噪点过滤与多单位等价性
func TestNoiseFilterAndEquivalence(t *testing.T) {
	rawKV := map[string]string{
		"server.listen_ip":  "10.0.0.1",
		"cluster.node_uuid": "f81d4fae-7dec-11d0-a765-00a0c91e6bf6",
		"engine.cache_size": "1024MB",
		"storage.wal_mode":  "sync",
	}

	filtered := FilterNoiseKeys(rawKV, nil)
	if _, exists := filtered["server.listen_ip"]; exists {
		t.Fatalf("expected listen_ip to be filtered out as noise")
	}
	if _, exists := filtered["cluster.node_uuid"]; exists {
		t.Fatalf("expected node_uuid to be filtered out as noise")
	}
	if filtered["engine.cache_size"] != "1024MB" {
		t.Fatalf("expected engine.cache_size to be kept")
	}

	// 等价性测试
	if !AreValuesEquivalent("1024MB", "1GB") {
		t.Fatalf("expected 1024MB == 1GB")
	}
	if !AreValuesEquivalent("true", "1") {
		t.Fatalf("expected true == 1")
	}
	if !AreValuesEquivalent("500ms", "0.5s") {
		t.Fatalf("expected 500ms == 0.5s")
	}
	if AreValuesEquivalent("2048MB", "1GB") {
		t.Fatalf("expected 2048MB != 1GB")
	}
}

// TestDynamicRiskEvaluator 测试动态高危参数判定
func TestDynamicRiskEvaluator(t *testing.T) {
	rules := []model.DynamicRiskRule{
		{
			KeyPrefix:   "raft.sync_log",
			Operator:    "==",
			Threshold:   "false",
			RiskLevel:   "CRITICAL",
			Description: "物理刷盘被禁用",
			Advice:      "请恢复 raft.sync_log = true，否则掉电将导致数据丢失！",
		},
		{
			KeyPrefix:   "vm.swappiness",
			Operator:    ">",
			Threshold:   "10",
			RiskLevel:   "WARNING",
			Description: "内存换页倾向过高",
			Advice:      "请调低 vm.swappiness <= 10 避免 I/O 堵塞",
		},
		{
			KeyPrefix:   "dfs.replication",
			Operator:    "<",
			Threshold:   "3",
			RiskLevel:   "CRITICAL",
			Description: "副本数低于 3 副本",
			Advice:      "生产环境请保持 3 副本保障数据安全性",
		},
	}

	// 1. 验证 raft.sync_log == false 触发 CRITICAL
	lvl1, reason1, advice1 := EvaluateParamRisk("raft.sync_log", "true", "false", rules)
	if lvl1 != "CRITICAL" || reason1 == "" || advice1 == "" {
		t.Fatalf("expected CRITICAL, got %s, reason: %s", lvl1, reason1)
	}

	// 2. 验证 vm.swappiness = 60 触发 WARNING
	lvl2, _, _ := EvaluateParamRisk("vm.swappiness", "10", "60", rules)
	if lvl2 != "WARNING" {
		t.Fatalf("expected WARNING for swappiness=60, got %s", lvl2)
	}

	// 3. 验证正常参数不触发
	lvl3, _, _ := EvaluateParamRisk("raft.sync_log", "false", "true", rules)
	if lvl3 != "" {
		t.Fatalf("expected safe, got %s", lvl3)
	}
}

// TestEndToEndConfigDiffSuite 端到端归档包配置差分比对测试
func TestEndToEndConfigDiffSuite(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "config_diff_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 创建基准包 A 目录与待测包 B 目录
	dirA := filepath.Join(tmpDir, "archive_a")
	dirB := filepath.Join(tmpDir, "archive_b")
	_ = os.MkdirAll(filepath.Join(dirA, "etc"), 0755)
	_ = os.MkdirAll(filepath.Join(dirB, "etc"), 0755)

	// 基准端配置
	confA := `
[osd]
osd_heartbeat_grace = 20
osd_op_thread_timeout = 15
raft_sync = true
`
	// 待测端配置 (修改了 heartbeat，且 raft_sync 改为 false 触发高危)
	confB := `
[osd]
osd_heartbeat_grace = 60
osd_op_thread_timeout = 15
raft_sync = false
new_feature_enabled = true
`
	_ = os.WriteFile(filepath.Join(dirA, "etc", "ceph.conf"), []byte(confA), 0644)
	_ = os.WriteFile(filepath.Join(dirB, "etc", "ceph.conf"), []byte(confB), 0644)

	arcA := &model.LogArchive{
		ID:          "arc_base_01",
		Filename:    "base.tar.gz",
		ExtractPath: dirA,
	}
	arcB := &model.LogArchive{
		ID:          "arc_target_01",
		Filename:    "target.tar.gz",
		ExtractPath: dirB,
	}
	_ = st.SaveArchive(arcA)
	_ = st.SaveArchive(arcB)

	// 配置一套针对自研系统的 Profile
	profile := &model.ConfigDiffProfile{
		ID:          "ceph_profile",
		Name:        "Ceph 生产规则",
		Description: "Ceph 核心存储差分",
		Enabled:     true,
		Targets: []model.ConfigTargetRule{
			{
				TargetName:      "Ceph 主配置",
				FilePathPattern: "**/ceph*.conf",
				Primitive:       "generic_kv",
				Options:         map[string]string{"delimiter": "="},
			},
		},
		RiskRules: []model.DynamicRiskRule{
			{
				KeyPrefix:   "osd.raft_sync",
				Operator:    "==",
				Threshold:   "false",
				RiskLevel:   "CRITICAL",
				Description: "物理刷盘被禁用",
				Advice:      "请恢复 raft_sync 为 true",
			},
			{
				KeyPrefix:   "osd.osd_heartbeat_grace",
				Operator:    ">",
				Threshold:   "30",
				RiskLevel:   "WARNING",
				Description: "心跳容忍时间过长",
				Advice:      "容易导致故障 OSD 踢出不及时",
			},
		},
	}
	_ = st.SaveConfigProfile(profile)

	// 执行跨包差分比对 (传入 profile)
	report, err := srv.CompareArchiveScopes(arcA.ID, "", arcB.ID, "", profile)
	if err != nil {
		t.Fatalf("CompareArchiveScopes failed: %v", err)
	}

	if report.ConfigDiff == nil {
		t.Fatalf("expected ConfigDiff to be populated in report")
	}

	t.Logf("ConfigDiff Result: TotalDrift=%d, Critical=%d, Warning=%d",
		report.ConfigDiff.TotalDriftCount, report.ConfigDiff.CriticalCount, report.ConfigDiff.WarningCount)

	if report.ConfigDiff.TotalDriftCount != 3 {
		t.Fatalf("expected 3 drift items (heartbeat_grace, raft_sync, new_feature_enabled), got %d", report.ConfigDiff.TotalDriftCount)
	}
	if report.ConfigDiff.CriticalCount != 1 {
		t.Fatalf("expected 1 critical risk (raft_sync), got %d", report.ConfigDiff.CriticalCount)
	}
	if report.ConfigDiff.WarningCount != 1 {
		t.Fatalf("expected 1 warning risk (heartbeat_grace > 30), got %d", report.ConfigDiff.WarningCount)
	}

	// 验证 summary text 包含配置漂移结论
	if !strings.Contains(report.SummaryText, "配置高危漂移") {
		t.Fatalf("expected summary to contain configuration drift warning, got: %s", report.SummaryText)
	}
}
