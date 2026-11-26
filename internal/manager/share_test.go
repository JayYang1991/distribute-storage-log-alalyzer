package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func TestShareAndCrossUserAccess(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "share_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 1. 初始化两个普通用户: userA 和 userB
	pwdHashA, _ := bcrypt.GenerateFromPassword([]byte("passA123"), bcrypt.DefaultCost)
	userA := &model.User{
		ID:           "usr_a",
		Username:     "userA",
		PasswordHash: string(pwdHashA),
		Role:         model.RoleUser,
		Status:       "active",
		CreatedAt:    time.Now(),
	}
	_ = st.SaveUser(userA)

	pwdHashB, _ := bcrypt.GenerateFromPassword([]byte("passB123"), bcrypt.DefaultCost)
	userB := &model.User{
		ID:           "usr_b",
		Username:     "userB",
		PasswordHash: string(pwdHashB),
		Role:         model.RoleUser,
		Status:       "active",
		CreatedAt:    time.Now(),
	}
	_ = st.SaveUser(userB)

	tokenA := "session-token-userA"
	tokenB := "session-token-userB"
	server.sessions.Store(tokenA, "userA")
	server.sessions.Store(tokenB, "userB")

	authHeaderA := "Bearer " + tokenA
	authHeaderB := "Bearer " + tokenB

	// 2. 创建由 userA 上传的模拟归档日志包
	extractDir := filepath.Join(tmpDir, "extracted_arcA")
	_ = os.MkdirAll(extractDir, 0755)
	sampleLogFile := filepath.Join(extractDir, "system.log")
	_ = os.WriteFile(sampleLogFile, []byte("2026-09-14 10:00:00 [ERROR] OSD disk failure detected\n2026-09-14 10:00:05 [INFO] heartbeat ok\n"), 0644)

	archiveA := &model.LogArchive{
		ID:          "arc_userA_001",
		UserID:      userA.ID,
		Username:    userA.Username,
		Filename:    "ceph_cluster_logs.tar.gz",
		Size:        1024 * 1024,
		Format:      "tar.gz",
		Status:      "ready",
		ExtractPath: extractDir,
		FileCount:   1,
		TotalLines:  2,
		UploadTime:  time.Now(),
	}
	_ = st.SaveArchive(archiveA)

	// 保存一份初始诊断报告
	reportA := &model.DiagnosisReport{
		ArchiveID:   archiveA.ID,
		UserID:      userA.ID,
		ArchiveName: archiveA.Filename,
		Status:      "completed",
		HealthScore: 80,
		TotalEvents: 1,
	}
	_ = st.SaveReport(reportA)

	// ================= 3. 验证跨用户全员查阅 =================

	// 3.1 userB 查询全员日志列表 (默认应当能看到 userA 上传的日志包)
	reqList := httptest.NewRequest(http.MethodGet, "/api/archives", nil)
	reqList.Header.Set("Authorization", authHeaderB)
	recList := httptest.NewRecorder()
	server.handleArchives(recList, reqList)

	if recList.Code != http.StatusOK {
		t.Fatalf("userB 获取归档列表失败: %d", recList.Code)
	}
	var listAll []*model.LogArchive
	_ = json.Unmarshal(recList.Body.Bytes(), &listAll)
	foundA := false
	for _, arc := range listAll {
		if arc.ID == archiveA.ID {
			foundA = true
			break
		}
	}
	if !foundA {
		t.Fatalf("userB 的全员日志列表中未找到 userA 上传的日志包 arc_userA_001")
	}

	// 3.2 userB 查询自己上传的日志 (?scope=mine 应当为空)
	reqMine := httptest.NewRequest(http.MethodGet, "/api/archives?scope=mine", nil)
	reqMine.Header.Set("Authorization", authHeaderB)
	recMine := httptest.NewRecorder()
	server.handleArchives(recMine, reqMine)

	var listMine []*model.LogArchive
	_ = json.Unmarshal(recMine.Body.Bytes(), &listMine)
	if len(listMine) != 0 {
		t.Fatalf("userB 未上传日志，但 scope=mine 返回了 %d 条记录", len(listMine))
	}

	// 3.3 userB 获取 userA 日志包的文件列表
	reqFiles := httptest.NewRequest(http.MethodGet, "/api/archives/"+archiveA.ID+"/files", nil)
	reqFiles.Header.Set("Authorization", authHeaderB)
	recFiles := httptest.NewRecorder()
	server.handleArchiveItem(recFiles, reqFiles)

	if recFiles.Code != http.StatusOK {
		t.Fatalf("userB 查看 userA 日志包文件列表被拦截: %d", recFiles.Code)
	}

	// 3.4 userB 获取 userA 日志包的诊断报告
	reqRep := httptest.NewRequest(http.MethodGet, "/api/reports/"+archiveA.ID, nil)
	reqRep.Header.Set("Authorization", authHeaderB)
	recRep := httptest.NewRecorder()
	server.handleReports(recRep, reqRep)

	if recRep.Code != http.StatusOK {
		t.Fatalf("userB 查看 userA 日志包诊断报告被拦截: %d", recRep.Code)
	}

	// ================= 4. 验证严格的写操作保护 =================

	// 4.1 userB 尝试删除 userA 上传的日志包 -> 必须 403 Forbidden
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/archives/"+archiveA.ID, nil)
	reqDel.Header.Set("Authorization", authHeaderB)
	recDel := httptest.NewRecorder()
	server.handleArchiveItem(recDel, reqDel)

	if recDel.Code != http.StatusForbidden {
		t.Fatalf("期望 userB 删除他人日志被 403 拦截，实际返回 %d", recDel.Code)
	}

	// 4.2 userB 尝试修改 userA 日志包的标签与备注 -> 必须 403 Forbidden
	tagPayload, _ := json.Marshal(map[string]interface{}{
		"tags":   []string{"HackedTag"},
		"remark": "Hacked",
	})
	reqTag := httptest.NewRequest(http.MethodPut, "/api/archives/"+archiveA.ID, bytes.NewReader(tagPayload))
	reqTag.Header.Set("Authorization", authHeaderB)
	reqTag.Header.Set("Content-Type", "application/json")
	recTag := httptest.NewRecorder()
	server.handleArchiveItem(recTag, reqTag)

	if recTag.Code != http.StatusForbidden {
		t.Fatalf("期望 userB 修改他人日志标签备注被 403 拦截，实际返回 %d", recTag.Code)
	}

	// ================= 5. 验证一键生成分享链接与访客直达 =================

	// 5.1 userA 一键生成分享链接 (指定文件 system.log)
	sharePayload, _ := json.Marshal(map[string]string{
		"archive_id": archiveA.ID,
		"file_path":  "system.log",
	})
	reqShare := httptest.NewRequest(http.MethodPost, "/api/shares", bytes.NewReader(sharePayload))
	reqShare.Header.Set("Authorization", authHeaderA)
	reqShare.Header.Set("Content-Type", "application/json")
	recShare := httptest.NewRecorder()
	server.handleShares(recShare, reqShare)

	if recShare.Code != http.StatusOK {
		t.Fatalf("生成分享链接失败: %d, body: %s", recShare.Code, recShare.Body.String())
	}
	var shareResp struct {
		ShareID     string `json:"share_id"`
		ArchiveID   string `json:"archive_id"`
		FilePath    string `json:"file_path"`
		ArchiveName string `json:"archive_name"`
	}
	_ = json.Unmarshal(recShare.Body.Bytes(), &shareResp)
	if shareResp.ShareID == "" || shareResp.ArchiveID != archiveA.ID || shareResp.FilePath != "system.log" {
		t.Fatalf("分享返回数据不符合预期: %+v", shareResp)
	}

	// 5.2 未登录访客直接通过 GET /api/shares/{share_id} 查询分享元数据
	reqGetShare := httptest.NewRequest(http.MethodGet, "/api/shares/"+shareResp.ShareID, nil)
	recGetShare := httptest.NewRecorder()
	server.handleShareItem(recGetShare, reqGetShare)

	if recGetShare.Code != http.StatusOK {
		t.Fatalf("访客解析分享链接失败: %d", recGetShare.Code)
	}

	// 5.3 未登录访客携带 shareToken 浏览目标日志包文件列表 -> 200 OK
	reqGuestFiles := httptest.NewRequest(http.MethodGet, "/api/archives/"+archiveA.ID+"/files?share="+shareResp.ShareID, nil)
	recGuestFiles := httptest.NewRecorder()
	server.handleArchiveItem(recGuestFiles, reqGuestFiles)

	if recGuestFiles.Code != http.StatusOK {
		t.Fatalf("访客使用分享凭证查看文件列表失败: %d", recGuestFiles.Code)
	}

	// 5.4 未登录访客尝试用该 shareToken 访问未授权的其他日志包 -> 必须 403 Forbidden
	reqHackFiles := httptest.NewRequest(http.MethodGet, "/api/archives/arc_other_999/files?share="+shareResp.ShareID, nil)
	recHackFiles := httptest.NewRecorder()
	server.handleArchiveItem(recHackFiles, reqHackFiles)

	if recHackFiles.Code != http.StatusForbidden && recHackFiles.Code != http.StatusNotFound {
		t.Fatalf("访客越权查看未授权日志包应被拦截，实际返回 %d", recHackFiles.Code)
	}

	// 5.5 未登录访客尝试使用 shareToken 上传日志 -> 必须 403 Forbidden
	reqGuestUpload := httptest.NewRequest(http.MethodPost, "/api/archives/upload?share="+shareResp.ShareID, nil)
	recGuestUpload := httptest.NewRecorder()
	server.handleUploadArchive(recGuestUpload, reqGuestUpload)

	if recGuestUpload.Code != http.StatusForbidden {
		t.Fatalf("访客模式上传日志应被 403 拦截，实际返回: %d", recGuestUpload.Code)
	}

	// 5.6 未登录访客尝试使用 shareToken 删除日志 -> 必须 403 Forbidden
	reqGuestDel := httptest.NewRequest(http.MethodDelete, "/api/archives/"+archiveA.ID+"?share="+shareResp.ShareID, nil)
	recGuestDel := httptest.NewRecorder()
	server.handleArchiveItem(recGuestDel, reqGuestDel)

	if recGuestDel.Code != http.StatusForbidden {
		t.Fatalf("访客模式删除日志应被 403 拦截，实际返回: %d", recGuestDel.Code)
	}

	t.Log("✔ 日志一键分享链接生成、访客直达阅读与全员共享权限隔离验证全量通过！")
}

func TestDiagnosisJobShareAndGuestAccess(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "diag_share_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 1. 初始化普通用户 userA
	pwdHashA, _ := bcrypt.GenerateFromPassword([]byte("passA123"), bcrypt.DefaultCost)
	userA := &model.User{
		ID:           "usr_a",
		Username:     "userA",
		PasswordHash: string(pwdHashA),
		Role:         model.RoleUser,
		Status:       "active",
		CreatedAt:    time.Now(),
	}
	_ = st.SaveUser(userA)
	tokenA := "session-token-userA"
	server.sessions.Store(tokenA, SessionInfo{Username: "userA", Role: model.RoleUser, ExpiresAt: time.Now().Add(24 * time.Hour)})

	// 2. 初始化归档与诊断任务
	archiveA := &model.LogArchive{
		ID:          "arc_diag_share_1",
		Filename:    "storage-cluster.tar.gz",
		Status:      "ready",
		Username:    "userA",
		ExtractPath: tmpDir,
	}
	_ = st.SaveArchive(archiveA)

	diagJob := &model.DiagnosisJob{
		ID:        "job_diag_share_123",
		ArchiveID: archiveA.ID,
		Owner:     "userA",
		Symptom:   "存储节点 IO 延迟过高告警",
		CreatedAt: time.Now(),
		Issues: []model.DiagnosisIssue{
			{
				ID:     "iss_1",
				Kind:   "synthesis",
				Status: "completed",
				Phase:  "final_delivered",
				Result: &model.DiagnosisFinding{
					Summary: "存储磁盘坏道导致写入卡顿",
					Verdict: "root_cause_found",
					Report:  "### 最终诊断交付报告\n\n已锁定根因：OSD-04 磁盘写入超时。",
				},
			},
		},
	}
	_ = st.CreateDiagnosis(diagJob)

	// 3. 用户创建带 job_id 的一键分享链接
	sharePayload, _ := json.Marshal(map[string]string{
		"archive_id": archiveA.ID,
		"job_id":     diagJob.ID,
	})
	reqShare := httptest.NewRequest(http.MethodPost, "/api/shares", bytes.NewReader(sharePayload))
	reqShare.Header.Set("Authorization", "Bearer "+tokenA)
	recShare := httptest.NewRecorder()
	server.handleShares(recShare, reqShare)

	if recShare.Code != http.StatusOK {
		t.Fatalf("创建诊断一键分享链接失败: %d %s", recShare.Code, recShare.Body.String())
	}

	var shareResp struct {
		ShareID   string `json:"share_id"`
		ArchiveID string `json:"archive_id"`
		JobID     string `json:"job_id"`
	}
	_ = json.Unmarshal(recShare.Body.Bytes(), &shareResp)
	if shareResp.ShareID == "" || shareResp.JobID != diagJob.ID {
		t.Fatalf("预期返回有效的 share_id 和 job_id, 实际: %+v", shareResp)
	}

	// 4. 访客通过 GET /api/shares/{id} 查询元数据
	reqGetShare := httptest.NewRequest(http.MethodGet, "/api/shares/"+shareResp.ShareID, nil)
	recGetShare := httptest.NewRecorder()
	server.handleShareItem(recGetShare, reqGetShare)
	if recGetShare.Code != http.StatusOK {
		t.Fatalf("访客获取分享详情失败: %d", recGetShare.Code)
	}
	var shareMeta struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal(recGetShare.Body.Bytes(), &shareMeta)
	if shareMeta.JobID != diagJob.ID {
		t.Fatalf("预期分享元数据包含 job_id: %s, 实际: %s", diagJob.ID, shareMeta.JobID)
	}

	// 5. 访客使用 shareToken (通过 X-Share-Token) 免登录只读查看诊断详情 -> 200 OK
	reqGuestJob := httptest.NewRequest(http.MethodGet, "/api/diagnosis/jobs/"+diagJob.ID, nil)
	reqGuestJob.Header.Set("X-Share-Token", shareResp.ShareID)
	recGuestJob := httptest.NewRecorder()
	server.handleDiagnosis(recGuestJob, reqGuestJob)

	if recGuestJob.Code != http.StatusOK {
		t.Fatalf("访客使用分享凭证查看诊断详情失败: %d %s", recGuestJob.Code, recGuestJob.Body.String())
	}
	var fetchedJob model.DiagnosisJob
	_ = json.Unmarshal(recGuestJob.Body.Bytes(), &fetchedJob)
	if fetchedJob.ID != diagJob.ID || len(fetchedJob.Issues) == 0 {
		t.Fatalf("访客获取诊断详情数据不完整: %+v", fetchedJob)
	}

	// 6. 访客尝试调用变更操作 (如 POST cancel) -> 必须 403 Forbidden 被安全拦截
	reqGuestCancel := httptest.NewRequest(http.MethodPost, "/api/diagnosis/jobs/"+diagJob.ID+"/cancel", strings.NewReader("{}"))
	reqGuestCancel.Header.Set("X-Share-Token", shareResp.ShareID)
	recGuestCancel := httptest.NewRecorder()
	server.handleDiagnosis(recGuestCancel, reqGuestCancel)

	if recGuestCancel.Code != http.StatusForbidden {
		t.Fatalf("访客模式执行 cancel 操作应被 403 拦截，实际返回: %d %s", recGuestCancel.Code, recGuestCancel.Body.String())
	}

	t.Log("✔ 诊断任务一键分享链接生成、元数据携带 job_id、访客免登录只读与写操作隔离验证全量通过！")
}

func TestShareGuestDownloadAndViewWithoutLogin(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "share_guest_dl_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	userA := &model.User{
		ID:       "usr_share_a",
		Username: "userA",
		Role:     model.RoleUser,
		Status:   "active",
	}
	_ = st.SaveUser(userA)

	// 准备原始压缩包文件与解压日志目录
	archiveDir := st.GetUserArchiveDir(userA.Username)
	if err := os.MkdirAll(archiveDir, 0755); err != nil {
		t.Fatalf("创建归档目录失败: %v", err)
	}
	archiveFilename := "cluster-logs.tar.gz"
	archiveRawBytes := []byte("mock-tar-gz-archive-content-for-guest-download")
	if err := os.WriteFile(filepath.Join(archiveDir, archiveFilename), archiveRawBytes, 0644); err != nil {
		t.Fatalf("写入模拟压缩包失败: %v", err)
	}

	extractDir := filepath.Join(tmpDir, "extracted_arc_1")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("创建解压目录失败: %v", err)
	}
	logContent := "2026-11-26 10:00:00 [INFO] storage node started\n2026-11-26 10:00:01 [ERROR] disk timeout\n"
	if err := os.WriteFile(filepath.Join(extractDir, "system.log"), []byte(logContent), 0644); err != nil {
		t.Fatalf("写入日志文件失败: %v", err)
	}

	archive := &model.LogArchive{
		ID:          "arc_guest_dl_1",
		Filename:    archiveFilename,
		Status:      "ready",
		Username:    userA.Username,
		UserID:      userA.ID,
		ExtractPath: extractDir,
	}
	_ = st.SaveArchive(archive)

	share := &model.ShareLink{
		ID:        "sh_guest_dl_valid",
		ArchiveID: archive.ID,
		FilePath:  "system.log",
		CreatedBy: userA.Username,
		CreatedAt: time.Now(),
	}
	if err := st.SaveShareLink(share); err != nil {
		t.Fatalf("保存分享链接失败: %v", err)
	}

	// 1. 未登录访客携带 ?share= 下载原压缩包 -> 200 OK
	reqDL := httptest.NewRequest(http.MethodGet, "/api/archives/"+archive.ID+"/download?share="+share.ID, nil)
	recDL := httptest.NewRecorder()
	server.handleArchiveItem(recDL, reqDL)
	if recDL.Code != http.StatusOK {
		t.Fatalf("未登录访客下载原压缩包失败: %d, body: %s", recDL.Code, recDL.Body.String())
	}
	if recDL.Body.String() != string(archiveRawBytes) {
		t.Fatalf("下载的原压缩包内容不匹配: got %q, want %q", recDL.Body.String(), string(archiveRawBytes))
	}

	// 2. 未登录访客携带 ?share= 下载单个日志文件 -> 200 OK
	reqDLFile := httptest.NewRequest(http.MethodGet, "/api/archives/"+archive.ID+"/download-file?path=system.log&share="+share.ID, nil)
	recDLFile := httptest.NewRecorder()
	server.handleArchiveItem(recDLFile, reqDLFile)
	if recDLFile.Code != http.StatusOK {
		t.Fatalf("未登录访客下载单个日志文件失败: %d, body: %s", recDLFile.Code, recDLFile.Body.String())
	}
	if recDLFile.Body.String() != logContent {
		t.Fatalf("下载的日志文件内容不匹配: got %q", recDLFile.Body.String())
	}

	// 3. 未登录访客携带 X-Share-Token 查看日志内容 -> 200 OK
	reqContent := httptest.NewRequest(http.MethodGet, "/api/archives/"+archive.ID+"/file-content?path=system.log&start_line=1&limit=50", nil)
	reqContent.Header.Set("X-Share-Token", share.ID)
	recContent := httptest.NewRecorder()
	server.handleArchiveItem(recContent, reqContent)
	if recContent.Code != http.StatusOK {
		t.Fatalf("未登录访客查看日志内容失败: %d, body: %s", recContent.Code, recContent.Body.String())
	}
	if !strings.Contains(recContent.Body.String(), "storage node started") {
		t.Fatalf("访客查看日志内容未包含预期日志行: %s", recContent.Body.String())
	}

	// 4. 浏览器携带已过期的 session_token Cookie 或过期 Authorization，但同时携带有效分享凭证 -> 仍应免登录放行 (200 OK)
	reqStaleCookieDL := httptest.NewRequest(http.MethodGet, "/api/archives/"+archive.ID+"/download?share="+share.ID, nil)
	reqStaleCookieDL.AddCookie(&http.Cookie{Name: "session_token", Value: "expired_session_xyz"})
	recStaleCookieDL := httptest.NewRecorder()
	server.handleArchiveItem(recStaleCookieDL, reqStaleCookieDL)
	if recStaleCookieDL.Code != http.StatusOK {
		t.Fatalf("携带过期 session_token Cookie 的分享下载应降级为访客放行，实际返回: %d %s", recStaleCookieDL.Code, recStaleCookieDL.Body.String())
	}

	reqStaleHeaderView := httptest.NewRequest(http.MethodGet, "/api/archives/"+archive.ID+"/files", nil)
	reqStaleHeaderView.Header.Set("Authorization", "Bearer expired_session_xyz")
	reqStaleHeaderView.Header.Set("X-Share-Token", share.ID)
	recStaleHeaderView := httptest.NewRecorder()
	server.handleArchiveItem(recStaleHeaderView, reqStaleHeaderView)
	if recStaleHeaderView.Code != http.StatusOK {
		t.Fatalf("携带过期 Authorization 的分享浏览应降级为访客放行，实际返回: %d %s", recStaleHeaderView.Code, recStaleHeaderView.Body.String())
	}

	// 5. 未登录访客尝试用该分享凭证越权下载其他日志包 -> 403/404 拦截
	reqHackDL := httptest.NewRequest(http.MethodGet, "/api/archives/arc_other_unauthorized/download?share="+share.ID, nil)
	recHackDL := httptest.NewRecorder()
	server.handleArchiveItem(recHackDL, reqHackDL)
	if recHackDL.Code != http.StatusForbidden && recHackDL.Code != http.StatusNotFound {
		t.Fatalf("访客越权下载其他日志包应被拦截，实际返回: %d", recHackDL.Code)
	}
}
