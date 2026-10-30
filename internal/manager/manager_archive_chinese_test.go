package manager

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

func TestChineseArchiveUploadAndFileContent(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "chinese_arc_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.ClusterToken = "test-cluster-token-123"
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, nil)

	// 登录获取 Token
	loginBody, _ := json.Marshal(map[string]string{
		"username": "admin",
		"password": "admin123",
	})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	srv.handleLogin(loginRec, loginReq)
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp.Token
	if token == "" {
		t.Fatalf("登录获取 Token 失败: %s", loginRec.Body.String())
	}

	// 1. 构建一个包含 GBK 目录与 CSV 文件的 Zip 压缩包，文件名本身为中文
	gbkEncoder := simplifiedchinese.GBK.NewEncoder()
	dirEntryName, _, _ := transform.Bytes(gbkEncoder, []byte("集群监控目录/节点指标.csv"))
	csvBody, _, _ := transform.Bytes(gbkEncoder, []byte("指标名称,节点,当前值,状态\n磁盘延迟,node-1,15ms,正常\n网络丢包,node-2,0.1%,告警\n"))

	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	h, err := zw.CreateHeader(&zip.FileHeader{
		Name:   string(dirEntryName),
		Method: zip.Deflate,
		Flags:  0, // GBK non-utf8
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = h.Write(csvBody)
	_ = zw.Close()

	// 2. 模拟前端上传包含中文文件名的压缩包
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	chineseFilename := "分布式存储排障包_2026.zip"
	part, err := mw.CreateFormFile("file", chineseFilename)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(part, bytes.NewReader(zipBuf.Bytes()))
	_ = mw.WriteField("tags", "chinese_tag_001")
	_ = mw.Close()

	// 手动解包到用户的 extracted 目录，模拟 Worker 解压并建立归档记录
	archiveID := "arc_chinese_001"
	extractDir := filepath.Join(tempDir, "users", "admin", "extracted", archiveID)
	archiveDiskPath := filepath.Join(tempDir, "users", "admin", "archives", chineseFilename)
	_ = os.MkdirAll(filepath.Dir(archiveDiskPath), 0755)
	_ = os.WriteFile(archiveDiskPath, zipBuf.Bytes(), 0644)

	files, lines, _, err := worker.ExtractArchiveWithCustomRulesAndLogger(archiveDiskPath, extractDir, nil, nil)
	if err != nil {
		t.Fatalf("解包失败: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("解压文件数为空")
	}

	// 归档记录入库 (验证文件名归一化)
	arc := &model.LogArchive{
		ID:             archiveID,
		UserID:         "user_admin",
		Username:       "admin",
		Filename:       model.NormalizeFilename(chineseFilename),
		Category:       "Generic",
		Size:           int64(zipBuf.Len()),
		Format:         "zip",
		Status:         "ready",
		DiagnoseStatus: "completed",
		FileCount:      len(files),
		TotalLines:     lines,
		ExtractPath:    extractDir,
		StorageNodeID:  "manager_primary",
		Tags:           []string{"chinese_tag_001"},
	}
	if err := st.SaveArchive(arc); err != nil {
		t.Fatal(err)
	}

	// 3. 测试 /api/archives/{id}/files API，验证文件树中无 \ufffd
	reqFiles := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/archives/%s/files", archiveID), nil)
	reqFiles.Header.Set("Authorization", "Bearer "+token)
	recFiles := httptest.NewRecorder()
	srv.handleArchiveItem(recFiles, reqFiles)

	if recFiles.Code != http.StatusOK {
		t.Fatalf("请求 /files 失败: code=%d, body=%s", recFiles.Code, recFiles.Body.String())
	}

	var retFiles []*model.LogFileItem
	if err := json.Unmarshal(recFiles.Body.Bytes(), &retFiles); err != nil {
		t.Fatalf("解析 files 响应 JSON 失败: %v", err)
	}
	if len(retFiles) == 0 {
		t.Fatal("返回文件列表为空")
	}

	targetRelPath := ""
	for _, f := range retFiles {
		if strings.Contains(f.RelativePath, "\ufffd") {
			t.Errorf("文件相对路径包含乱码字符 \\ufffd: %s", f.RelativePath)
		}
		if strings.Contains(f.RelativePath, "集群监控目录/节点指标.csv") {
			targetRelPath = f.RelativePath
		}
	}
	if targetRelPath == "" {
		t.Fatalf("未在文件树中找到还原为 UTF-8 的 '集群监控目录/节点指标.csv'，返回: %+v", retFiles)
	}

	// 4. 测试 /api/archives/{id}/file-content API，验证 CSV 文件的中文内容完整且无乱码
	reqContent := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/archives/%s/file-content?path=%s&start_line=1&limit=50", archiveID, targetRelPath), nil)
	reqContent.Header.Set("Authorization", "Bearer "+token)
	recContent := httptest.NewRecorder()
	srv.handleArchiveItem(recContent, reqContent)

	if recContent.Code != http.StatusOK {
		t.Fatalf("请求 /file-content 失败: code=%d, body=%s", recContent.Code, recContent.Body.String())
	}

	var contentResp struct {
		FilePath  string   `json:"file_path"`
		LineCount int      `json:"line_count"`
		Lines     []string `json:"lines"`
	}
	if err := json.Unmarshal(recContent.Body.Bytes(), &contentResp); err != nil {
		t.Fatalf("解析 /file-content JSON 失败: %v", err)
	}

	if len(contentResp.Lines) != 3 {
		t.Fatalf("预期 3 行 CSV，实际返回: %d 行", len(contentResp.Lines))
	}

	for i, l := range contentResp.Lines {
		if !utf8.ValidString(l) {
			t.Errorf("第 %d 行不是有效 UTF-8: %s", i+1, l)
		}
		if strings.Contains(l, "\ufffd") {
			t.Errorf("第 %d 行包含乱码替换字符 \\ufffd: %s", i+1, l)
		}
	}
	if !strings.Contains(contentResp.Lines[0], "指标名称,节点,当前值,状态") {
		t.Errorf("CSV 表头中文未正确还原: %s", contentResp.Lines[0])
	}
	if !strings.Contains(contentResp.Lines[1], "磁盘延迟,node-1") {
		t.Errorf("CSV 内容中文未正确还原: %s", contentResp.Lines[1])
	}

	// 5. 测试下载归档包 /api/archives/{id}/download，验证 RFC 5987 标头
	reqDownload := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/archives/%s/download", archiveID), nil)
	reqDownload.Header.Set("Authorization", "Bearer "+token)
	recDownload := httptest.NewRecorder()
	srv.handleArchiveItem(recDownload, reqDownload)

	if recDownload.Code != http.StatusOK {
		t.Fatalf("下载归档失败: %d", recDownload.Code)
	}
	dispHeader := recDownload.Header().Get("Content-Disposition")
	if !strings.Contains(dispHeader, "filename*=") {
		t.Errorf("下载归档响应头未包含 RFC 5987 filename* 标头: %s", dispHeader)
	}
	if !strings.Contains(dispHeader, "UTF-8''") {
		t.Errorf("下载归档响应头未声明 UTF-8 编码: %s", dispHeader)
	}

	// 6. 测试导入 GBK 编码的故障规则 CSV
	gbkRuleCSV, _, _ := transform.Bytes(gbkEncoder, []byte("name,storage_type,severity,pattern,is_regex,file_path_pattern,description,suggestion\n存储连接断开,Generic,CRITICAL,connection reset,false,*.log,监控节点断连,检查网线与交换机\n"))
	var importBody bytes.Buffer
	mwRules := multipart.NewWriter(&importBody)
	rulePart, _ := mwRules.CreateFormFile("file", "excel_rules.csv")
	_, _ = rulePart.Write(gbkRuleCSV)
	_ = mwRules.Close()

	reqImport := httptest.NewRequest(http.MethodPost, "/api/rules/import", &importBody)
	reqImport.Header.Set("Content-Type", mwRules.FormDataContentType())
	reqImport.Header.Set("Authorization", "Bearer "+token)
	recImport := httptest.NewRecorder()
	srv.handleImportRules(recImport, reqImport)

	if recImport.Code != http.StatusOK {
		t.Fatalf("导入 GBK 规则失败: %d, body=%s", recImport.Code, recImport.Body.String())
	}

	savedRules, _ := st.ListRules()
	foundRule := false
	for _, r := range savedRules {
		if r.Name == "存储连接断开" {
			foundRule = true
			if !strings.Contains(r.Description, "监控节点断连") {
				t.Errorf("规则描述解码错误: %s", r.Description)
			}
		}
	}
	if !foundRule {
		t.Errorf("GBK 规则未被成功识别并存储: %+v", savedRules)
	}
}
