package manager

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// TestParseAINoiseRulesFromJSON_RawSettings 测试对原始包含 settings.unmatched_log_exclude_patterns 的配置 JSON 解析
func TestParseAINoiseRulesFromJSON_RawSettings(t *testing.T) {
	fixturePath := filepath.Join("..", "..", "testdata", "test_diagnose_and_noise_rules.json")
	rawBytes, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("读取测试夹具失败: %v", err)
	}

	rules, err := parseAINoiseRulesFromJSON(rawBytes)
	if err != nil {
		t.Fatalf("parseAINoiseRulesFromJSON 解析失败: %v", err)
	}

	if len(rules) != 119 {
		t.Fatalf("预期解析出 119 条误报规则，实际得到: %d 条", len(rules))
	}

	// 验证第一条规则字段
	r0 := rules[0]
	if r0.StorageType != "INDEX" {
		t.Errorf("预期从 filter_pattern 智能提取出组件分类 INDEX，实际为: %s", r0.StorageType)
	}
	if r0.MatchType != "regex" {
		t.Errorf("预期 match_type 为 regex，实际为: %s", r0.MatchType)
	}
	if !strings.Contains(r0.Pattern, "GetGCPlogsFromPriMultiList") {
		t.Errorf("pattern 未包含预期函数特征: %s", r0.Pattern)
	}
	if !strings.Contains(r0.Reason, "GetGCPlogsFromPriMultiList") || !strings.Contains(r0.Reason, "INDEX") {
		t.Errorf("reason 未包含组件或提取出的函数说明: %s", r0.Reason)
	}
	if !r0.Enabled {
		t.Errorf("预期规则默认启用 enabled=true")
	}

	t.Logf("✔ parseAINoiseRulesFromJSON 原始 settings 解析验证通过: 共 %d 条规则", len(rules))
}

// TestHandleAINoiseImport_RawSettingsUpload 测试通过 Web 接口上传原始配置 JSON 导入误报过滤规则
func TestHandleAINoiseImport_RawSettingsUpload(t *testing.T) {
	tempDataDir, err := os.MkdirTemp("", "test_noise_import_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tempDataDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDataDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tempDataDir))

	// 读取夹具数据
	fixturePath := filepath.Join("..", "..", "testdata", "test_diagnose_and_noise_rules.json")
	rawBytes, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("读取测试夹具失败: %v", err)
	}

	// 构造 multipart 上传请求
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "index_rules_and_settings.json")
	if err != nil {
		t.Fatalf("创建 form file 失败: %v", err)
	}
	if _, err := fw.Write(rawBytes); err != nil {
		t.Fatalf("写入上传数据失败: %v", err)
	}
	_ = mw.Close()

	// 预设管理员用户用于认证模拟
	adminUser := &model.User{
		ID:       "admin_test",
		Username: "admin",
		Role:     model.RoleAdmin,
	}
	_ = st.SaveUser(adminUser)
	testToken := "test-noise-import-token"
	srv.sessions.Store(testToken, "admin")

	initialRules, _ := st.GetAINoiseRules()

	req := httptest.NewRequest(http.MethodPost, "/api/ai/noise/import", &body)
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()

	srv.handleAINoiseImport(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/noise/import 失败: code=%d, body=%s", w.Code, w.Body.String())
	}

	var res map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatalf("解析响应 JSON 失败: %v", err)
	}

	addedCount, ok := res["added_count"].(float64)
	if !ok || int(addedCount) != 119 {
		t.Fatalf("预期新增 119 条误报规则，实际响应: %v", res)
	}

	// 验证已落盘存储 (包含初始化默认规则 + 119 条新增规则)
	storedRules, err := st.GetAINoiseRules()
	if err != nil {
		t.Fatalf("获取存储的误报规则失败: %v", err)
	}
	if len(storedRules) != len(initialRules)+119 {
		t.Fatalf("预期 store 中存有 %d 条规则，实际只有: %d 条", len(initialRules)+119, len(storedRules))
	}

	t.Logf("✔ Web 导入原始 JSON 误报规则测试成功，新增: %d 条", int(addedCount))
}

// TestConvertRulesCLI_GoAndPython 验证 Go 原生与 Python 脚本的规则转换命令及双目标输出
func TestConvertRulesCLI_GoAndPython(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_cli_rules_*")
	if err != nil {
		t.Fatalf("创建临时输出目录失败: %v", err)
	}
	defer os.RemoveAll(tempDir)

	fixturePath := filepath.Join("..", "..", "testdata", "test_diagnose_and_noise_rules.json")

	// 1. 测试 Go 版本转换
	goOut := filepath.Join(tempDir, "go_rules.csv")
	goNoiseOut := filepath.Join(tempDir, "go_rules_noise.csv")

	goToolPath := filepath.Join("..", "..", "tools", "convert_rules.go")
	cmdGo := exec.Command("go", "run", goToolPath, "-i", fixturePath, "-o", goOut)
	outputGo, err := cmdGo.CombinedOutput()
	if err != nil {
		t.Fatalf("执行 go run convert_rules.go 失败: %v, 输出: %s", err, string(outputGo))
	}

	// 验证 Go 产物
	if _, err := os.Stat(goOut); os.IsNotExist(err) {
		t.Fatalf("Go 转换未能生成诊断规则文件: %s", goOut)
	}
	if _, err := os.Stat(goNoiseOut); os.IsNotExist(err) {
		t.Fatalf("Go 转换未能生成误报过滤规则文件: %s", goNoiseOut)
	}

	// 检查 Go 导出的误报规则 CSV 行数
	goNoiseBytes, _ := os.ReadFile(goNoiseOut)
	rGo := csv.NewReader(bytes.NewReader(goNoiseBytes))
	recordsGo, err := rGo.ReadAll()
	if err != nil {
		t.Fatalf("解析 Go 导出误报 CSV 失败: %v", err)
	}
	if len(recordsGo) != 120 { // 1 表头 + 119 条记录
		t.Fatalf("Go 导出的误报规则记录数预期 120 行(含表头)，实际: %d 行", len(recordsGo))
	}

	// 2. 测试 Python 版本转换
	pyOut := filepath.Join(tempDir, "py_rules.csv")
	pyNoiseOut := filepath.Join(tempDir, "py_rules_noise.csv")

	pyToolPath := filepath.Join("..", "..", "tools", "convert_rules.py")
	cmdPy := exec.Command("python3", pyToolPath, "-i", fixturePath, "-o", pyOut)
	outputPy, err := cmdPy.CombinedOutput()
	if err != nil {
		t.Fatalf("执行 python3 convert_rules.py 失败: %v, 输出: %s", err, string(outputPy))
	}

	// 验证 Python 产物
	if _, err := os.Stat(pyOut); os.IsNotExist(err) {
		t.Fatalf("Python 转换未能生成诊断规则文件: %s", pyOut)
	}
	if _, err := os.Stat(pyNoiseOut); os.IsNotExist(err) {
		t.Fatalf("Python 转换未能生成误报过滤规则文件: %s", pyNoiseOut)
	}

	// 检查 Python 导出的误报规则 CSV 行数
	pyNoiseBytes, _ := os.ReadFile(pyNoiseOut)
	rPy := csv.NewReader(bytes.NewReader(pyNoiseBytes))
	recordsPy, err := rPy.ReadAll()
	if err != nil {
		t.Fatalf("解析 Python 导出误报 CSV 失败: %v", err)
	}
	if len(recordsPy) != 120 {
		t.Fatalf("Python 导出的误报规则记录数预期 120 行(含表头)，实际: %d 行", len(recordsPy))
	}

	// 验证字段一致性
	for i := 0; i < len(recordsGo); i++ {
		rowGo := recordsGo[i]
		rowPy := recordsPy[i]
		if len(rowGo) != len(rowPy) {
			t.Fatalf("第 %d 行字段数不匹配: Go=%d, Py=%d", i, len(rowGo), len(rowPy))
		}
		for col := 0; col < len(rowGo); col++ {
			if strings.TrimSpace(rowGo[col]) != strings.TrimSpace(rowPy[col]) {
				t.Errorf("第 %d 行第 %d 列不一致: Go='%s' vs Py='%s'", i, col, rowGo[col], rowPy[col])
			}
		}
	}

	t.Logf("✔ Go 原生与 Python 工具转换结果 100%% 一致性验证通过！")
}
