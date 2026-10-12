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

func TestMultiDiskSiblingToolsDiscoveryAndExecution(t *testing.T) {
	storageRoot := t.TempDir()

	// 1. 模拟 disk-sdaa 磁盘已同步工具程序 statFileTool_stream.py
	diskSdaaTools := filepath.Join(storageRoot, "disk-sdaa", "data", "tools", "bin")
	if err := os.MkdirAll(diskSdaaTools, 0755); err != nil {
		t.Fatalf("创建 disk-sdaa tools 失败: %v", err)
	}
	toolScriptPath := filepath.Join(diskSdaaTools, "statFileTool_stream.py")
	toolContent := "#!/bin/sh\necho \"STAT_FILE_TOOL_STREAM_SUCCESS: $1\" > \"$2\"\n"
	if err := os.WriteFile(toolScriptPath, []byte(toolContent), 0755); err != nil {
		t.Fatalf("写入 statFileTool_stream.py 失败: %v", err)
	}

	// 2. 模拟 disk-sdo 磁盘上的深层嵌套解包路径 (12 层目录深度)
	diskSdoExtractDir := filepath.Join(storageRoot, "disk-sdo", "data", "users", "admin", "extracted", "arc_1791462487675100498", "DataCollect", "log", "10.191.3.12_20260604105907", "oam-ftds", "data", "stat")
	if err := os.MkdirAll(diskSdoExtractDir, 0755); err != nil {
		t.Fatalf("创建 disk-sdo 嵌套解压目录失败: %v", err)
	}

	diskSdoArchive := filepath.Join(diskSdoExtractDir, "ftds.stat.data.2026-06-03_01.tar.gz")
	if err := os.WriteFile(diskSdoArchive, []byte("fake-tar-gz"), 0644); err != nil {
		t.Fatalf("写入 dummy archive 失败: %v", err)
	}

	// 3. 验证 ResolveToolsDirs 能够跨 12 层目录深度并从兄弟磁盘 disk-sdaa 中自动解析出 TOOLS_DIR
	primaryDir, allDirs := ResolveToolsDirs(diskSdoExtractDir, filepath.Dir(diskSdoArchive))
	if primaryDir == "" {
		t.Fatalf("ResolveToolsDirs 未能解析出任何 primaryDir")
	}
	if !strings.Contains(primaryDir, "disk-sdaa") {
		t.Errorf("expected primaryDir to point to disk-sdaa tools, got: %s", primaryDir)
	}
	foundSdaa := false
	for _, d := range allDirs {
		if strings.Contains(d, "disk-sdaa") {
			foundSdaa = true
			break
		}
	}
	if !foundSdaa {
		t.Errorf("expected allDirs to contain disk-sdaa tools dir, got: %v", allDirs)
	}

	// 4. 模拟用户的 ftds 解压脚本：检测 $TOOLS_DIR 下的 statFileTool_stream.py
	scriptContent := `#!/bin/bash
set -e
ARCHIVE_PATH="$1"
EXTRACT_DIR="$2"

if [ -n "$TOOLS_DIR" ] && [ -f "$TOOLS_DIR/statFileTool_stream.py" ]; then
    /bin/sh "$TOOLS_DIR/statFileTool_stream.py" "from_tools_dir" "$EXTRACT_DIR/_show.ios"
elif command -v statFileTool_stream.py >/dev/null 2>&1; then
    statFileTool_stream.py "from_path" "$EXTRACT_DIR/_show.ios"
else
    >&2 echo "WARN: 未找到 statFileTool_stream.py，跳过 _show.ios 生成: $ARCHIVE_PATH"
    exit 1
fi
`

	rule := &model.ExtractScriptRule{
		ID:             "rule_ftds_test",
		Name:           "ftds解压",
		ArchivePattern: `(?i).*ftds\.stat.*`,
		Interpreter:    "/bin/bash",
		ScriptContent:  scriptContent,
		TimeoutSec:     10,
		Enabled:        true,
	}

	outDir := filepath.Join(diskSdoExtractDir, "unpacked_result")
	_ = os.MkdirAll(outDir, 0755)

	logger := NewExtractProcessLogger(storageRoot, "admin", "arc_1791462487675100498")

	err := ExecuteCustomExtractScriptWithLogger(context.Background(), rule, diskSdoArchive, outDir, "arc_1791462487675100498", logger)
	if err != nil {
		t.Fatalf("ExecuteCustomExtractScriptWithLogger 失败: %v", err)
	}

	// 5. 验证 _show.ios 文件成功生成
	showIosFile := filepath.Join(outDir, "_show.ios")
	contentBytes, err := os.ReadFile(showIosFile)
	if err != nil {
		t.Fatalf("未能读取生成的 _show.ios: %v", err)
	}
	if !strings.Contains(string(contentBytes), "STAT_FILE_TOOL_STREAM_SUCCESS") {
		t.Errorf("unexpected content in _show.ios: %s", string(contentBytes))
	}

	// 6. 验证 disk-sdo 本地也已自动复制/硬链接该工具
	diskSdoTool := filepath.Join(storageRoot, "disk-sdo", "data", "tools", "bin", "statFileTool_stream.py")
	if fi, err := os.Stat(diskSdoTool); err != nil || fi.Size() == 0 {
		t.Errorf("expected disk-sdo to also have synced statFileTool_stream.py, stat err: %v", err)
	}
}

// TestDirectDiskRootToolsDiscoveryAndExecution 测试工具文件直接放置在 <disk>/tools/bin 下（无 data/ 目录）时的精准识别与注入
func TestDirectDiskRootToolsDiscoveryAndExecution(t *testing.T) {
	storageRoot := t.TempDir()

	// 1. 模拟 disk-sdo 直接挂载路径下的 tools/bin (即 /data/dist-log-storage/disk-sdo/tools/bin)
	directDiskTools := filepath.Join(storageRoot, "disk-sdo", "tools", "bin")
	if err := os.MkdirAll(directDiskTools, 0755); err != nil {
		t.Fatalf("创建 direct tools 目录失败: %v", err)
	}
	toolScriptPath := filepath.Join(directDiskTools, "statFileTool_stream.py")
	toolContent := "#!/bin/sh\necho \"DIRECT_DISK_ROOT_TOOL_SUCCESS\" > \"$2\"\n"
	if err := os.WriteFile(toolScriptPath, []byte(toolContent), 0755); err != nil {
		t.Fatalf("写入 statFileTool_stream.py 失败: %v", err)
	}

	// 2. 模拟深层嵌套解包路径
	extractDir := filepath.Join(storageRoot, "disk-sdo", "data", "users", "admin", "extracted", "arc_1791462487675100498", "DataCollect", "log", "10.191.3.12_20260604105907", "oam-ftds", "data", "stat")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("创建 extractDir 失败: %v", err)
	}
	archivePath := filepath.Join(extractDir, "ftds.stat.data.2026-06-03_01.tar.gz")
	_ = os.WriteFile(archivePath, []byte("tar-content"), 0644)

	// 3. 测试 ResolveToolsDirs 能直接精准命中 directDiskTools
	primaryDir, allDirs := ResolveToolsDirs(extractDir, filepath.Dir(archivePath))
	if primaryDir != directDiskTools {
		t.Errorf("expected primaryDir to be %s, got: %s (all: %v)", directDiskTools, primaryDir, allDirs)
	}

	// 4. 执行定制解压脚本并验证
	outDir := filepath.Join(extractDir, "out")
	_ = os.MkdirAll(outDir, 0755)

	scriptContent := `#!/bin/bash
set -e
if [ -n "$TOOLS_DIR" ] && [ -f "$TOOLS_DIR/statFileTool_stream.py" ]; then
    /bin/sh "$TOOLS_DIR/statFileTool_stream.py" "$1" "$2/_show.ios"
elif command -v statFileTool_stream.py >/dev/null 2>&1; then
    statFileTool_stream.py "$1" "$2/_show.ios"
else
    >&2 echo "WARN: 未找到 statFileTool_stream.py"
    exit 1
fi
`
	rule := &model.ExtractScriptRule{
		ID:             "rule_direct_disk_tools",
		Name:           "ftds解压测试",
		ArchivePattern: `(?i).*ftds.*`,
		Interpreter:    "/bin/bash",
		ScriptContent:  scriptContent,
		TimeoutSec:     10,
		Enabled:        true,
	}

	err := ExecuteCustomExtractScript(context.Background(), rule, archivePath, outDir, "test_arc")
	if err != nil {
		t.Fatalf("ExecuteCustomExtractScript 失败: %v", err)
	}

	resFile := filepath.Join(outDir, "_show.ios")
	bs, err := os.ReadFile(resFile)
	if err != nil {
		t.Fatalf("读取输出文件失败: %v", err)
	}
	if !strings.Contains(string(bs), "DIRECT_DISK_ROOT_TOOL_SUCCESS") {
		t.Fatalf("输出内容不匹配: %s", string(bs))
	}
}


