package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func createWorkerToolMultipartRequest(t *testing.T, token string, fileName string, fileContent []byte, expectedHash string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	_ = writer.WriteField("filename", fileName)
	if expectedHash != "" {
		_ = writer.WriteField("sha256", expectedHash)
	}

	part, err := writer.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatalf("failed to create form file: %v", err)
	}
	if _, err := part.Write(fileContent); err != nil {
		t.Fatalf("failed to write file content: %v", err)
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("failed to close writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/worker/tools/sync", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if token != "" {
		req.Header.Set("X-Cluster-Token", token)
	}
	return req
}

func TestWorkerToolSyncAndEndpoints(t *testing.T) {
	tempDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-worker-cluster-token-456"
	cfg.DataDir = tempDir

	agent := NewAgent(cfg)

	toolBytes := []byte("#!/bin/sh\necho 'worker-tool-payload'\n")
	hasher := sha256.New()
	hasher.Write(toolBytes)
	toolHash := hex.EncodeToString(hasher.Sum(nil))

	// 1. 无 Token 或错误 Token -> 401
	{
		reqNoToken := createWorkerToolMultipartRequest(t, "", "my-tool", toolBytes, toolHash)
		wNoToken := httptest.NewRecorder()
		agent.handleWorkerToolSync(wNoToken, reqNoToken)
		if wNoToken.Code != http.StatusUnauthorized {
			t.Fatalf("无 Token 预期 401，实际: %d", wNoToken.Code)
		}

		reqBadToken := createWorkerToolMultipartRequest(t, "wrong-token", "my-tool", toolBytes, toolHash)
		wBadToken := httptest.NewRecorder()
		agent.handleWorkerToolSync(wBadToken, reqBadToken)
		if wBadToken.Code != http.StatusUnauthorized {
			t.Fatalf("错误 Token 预期 401，实际: %d", wBadToken.Code)
		}
	}

	// 2. 哈希校验失败 -> 400
	{
		reqBadHash := createWorkerToolMultipartRequest(t, cfg.ClusterToken, "my-tool", toolBytes, "badhash123")
		wBadHash := httptest.NewRecorder()
		agent.handleWorkerToolSync(wBadHash, reqBadHash)
		if wBadHash.Code != http.StatusBadRequest {
			t.Fatalf("错误哈希预期 400，实际: %d", wBadHash.Code)
		}
	}

	// 3. 非法文件名 (路径穿越或高危保留命令) -> 400
	{
		reqBadName := createWorkerToolMultipartRequest(t, cfg.ClusterToken, "../../badtool", toolBytes, "")
		wBadName := httptest.NewRecorder()
		agent.handleWorkerToolSync(wBadName, reqBadName)
		if wBadName.Code != http.StatusBadRequest {
			t.Fatalf("非法文件名预期 400，实际: %d", wBadName.Code)
		}

		reqSudo := createWorkerToolMultipartRequest(t, cfg.ClusterToken, "sudo", toolBytes, "")
		wSudo := httptest.NewRecorder()
		agent.handleWorkerToolSync(wSudo, reqSudo)
		if wSudo.Code != http.StatusBadRequest {
			t.Fatalf("系统保留命令预期 400，实际: %d", wSudo.Code)
		}
	}

	// 4. 正确同步工具 -> 200，落地文件具有 0755 权限
	{
		reqValid := createWorkerToolMultipartRequest(t, cfg.ClusterToken, "my-test-tool", toolBytes, toolHash)
		wValid := httptest.NewRecorder()
		agent.handleWorkerToolSync(wValid, reqValid)
		if wValid.Code != http.StatusOK {
			t.Fatalf("合法工具同步失败: %d, %s", wValid.Code, wValid.Body.String())
		}

		savedFile := filepath.Join(model.GetToolsBinDir(tempDir), "my-test-tool")
		fi, err := os.Stat(savedFile)
		if err != nil {
			t.Fatalf("落地文件不存在: %v", err)
		}
		if fi.Mode().Perm()&0111 == 0 {
			t.Fatalf("落地文件应具有可执行权限: %v", fi.Mode().Perm())
		}
		data, _ := os.ReadFile(savedFile)
		if !bytes.Equal(data, toolBytes) {
			t.Fatalf("落地文件内容不一致")
		}
	}

	// 5. GET /api/worker/tools 列表查询
	{
		reqList := httptest.NewRequest(http.MethodGet, "/api/worker/tools", nil)
		reqList.Header.Set("X-Cluster-Token", cfg.ClusterToken)
		wList := httptest.NewRecorder()
		agent.handleWorkerTools(wList, reqList)
		if wList.Code != http.StatusOK {
			t.Fatalf("获取工具列表失败: %d", wList.Code)
		}
		var listResp []map[string]interface{}
		if err := json.Unmarshal(wList.Body.Bytes(), &listResp); err != nil || len(listResp) == 0 {
			t.Fatalf("工具列表反序列化失败或为空: %v, body: %s", err, wList.Body.String())
		}
	}

	// 6. DELETE /api/worker/tools/{filename}
	{
		reqDel := httptest.NewRequest(http.MethodDelete, "/api/worker/tools/my-test-tool", nil)
		reqDel.Header.Set("X-Cluster-Token", cfg.ClusterToken)
		wDel := httptest.NewRecorder()
		agent.handleWorkerToolItem(wDel, reqDel)
		if wDel.Code != http.StatusOK {
			t.Fatalf("删除工具失败: %d, %s", wDel.Code, wDel.Body.String())
		}

		savedFile := filepath.Join(model.GetToolsBinDir(tempDir), "my-test-tool")
		if _, err := os.Stat(savedFile); !os.IsNotExist(err) {
			t.Fatalf("工具文件删除后仍存在: %s", savedFile)
		}
	}
}

func TestWorkerToolExecutionInExtractScript(t *testing.T) {
	tempDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir

	// 1. 在 tools/bin 目录下放置一个自定义测试工具程序 mock-helper
	toolsDir := model.GetToolsBinDir(tempDir)
	if err := os.MkdirAll(toolsDir, 0755); err != nil {
		t.Fatalf("创建 toolsDir 失败: %v", err)
	}
	mockToolPath := filepath.Join(toolsDir, "mock-helper")
	mockToolScript := `#!/bin/sh
echo "MOCK_HELPER_OUTPUT: ARG1=$1"
`
	if err := os.WriteFile(mockToolPath, []byte(mockToolScript), 0755); err != nil {
		t.Fatalf("写入 mock-helper 失败: %v", err)
	}

	// 2. 编写定制解压脚本，直接调用 mock-helper (无需写绝对路径，依赖 PATH 注入) 以及依赖 $TOOLS_DIR
	scriptContent := `#!/bin/bash
ARCHIVE=$1
OUT_DIR=$2

# 直接调用 tools/bin 中的 mock-helper (验证 PATH 自动前置生效)
mock-helper "hello_world" > "$OUT_DIR/tool_result.txt"

# 验证 TOOLS_DIR 环境变量存在
if [ -n "$TOOLS_DIR" ]; then
  echo "TOOLS_DIR_OK=$TOOLS_DIR" >> "$OUT_DIR/tool_result.txt"
fi

# 解压一个模拟日志
echo "log content from custom extract tool" > "$OUT_DIR/system.log"
`

	rule := &model.ExtractScriptRule{
		ID:             "test_rule_tool_exec",
		Name:           "工具执行解压测试",
		ArchivePattern: `(?i).*\.mock$`,
		Interpreter:    "/bin/bash",
		ScriptContent:  scriptContent,
		TimeoutSec:     30,
		Enabled:        true,
	}

	dummyArchive := filepath.Join(tempDir, "sample.mock")
	if err := os.WriteFile(dummyArchive, []byte("dummy-archive"), 0644); err != nil {
		t.Fatalf("写入 dummyArchive 失败: %v", err)
	}

	extractTargetDir := filepath.Join(tempDir, "extracted_output")
	_ = os.MkdirAll(extractTargetDir, 0755)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 执行定制解压脚本
	err := ExecuteCustomExtractScript(ctx, rule, dummyArchive, extractTargetDir, tempDir)
	if err != nil {
		t.Fatalf("执行定制解压脚本失败: %v", err)
	}

	// 验证结果文件中的输出
	resFile := filepath.Join(extractTargetDir, "tool_result.txt")
	contentBytes, err := os.ReadFile(resFile)
	if err != nil {
		t.Fatalf("未能读取解压结果文件: %v", err)
	}
	content := string(contentBytes)

	if !strings.Contains(content, "MOCK_HELPER_OUTPUT: ARG1=hello_world") {
		t.Fatalf("未在输出中找到 mock-helper 执行结果: %s", content)
	}
	if !strings.Contains(content, "TOOLS_DIR_OK=") {
		t.Fatalf("未在输出中找到 TOOLS_DIR 环境变量: %s", content)
	}
}
