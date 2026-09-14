package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
