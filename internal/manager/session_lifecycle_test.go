package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func TestSessionExpirationAndCascadeDelete(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "session_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.ClusterToken = "test-token"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, nil)

	// 1. 创建测试用户
	pwdHash, _ := bcrypt.GenerateFromPassword([]byte("pass123"), bcrypt.DefaultCost)
	testUser := &model.User{
		ID:           "usr_test_dev",
		Username:     "test_dev_user",
		PasswordHash: string(pwdHash),
		Role:         model.RoleUser,
		Status:       "active",
		Permissions:  []string{model.PermArchiveUpload, model.PermArchiveView, model.PermArchiveDelete},
	}
	if err := st.SaveUser(testUser); err != nil {
		t.Fatal(err)
	}

	// 2. 模拟登录获取会话
	loginBody, _ := json.Marshal(map[string]string{
		"username": "test_dev_user",
		"password": "pass123",
	})
	reqLogin := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	wLogin := httptest.NewRecorder()
	srv.handleLogin(wLogin, reqLogin)

	if wLogin.Code != http.StatusOK {
		t.Fatalf("登录预期 200，实际: %d, body: %s", wLogin.Code, wLogin.Body.String())
	}

	var loginResp map[string]interface{}
	_ = json.Unmarshal(wLogin.Body.Bytes(), &loginResp)
	token, _ := loginResp["token"].(string)
	if token == "" {
		t.Fatal("未返回 session token")
	}

	// 校验 Cookie
	cookies := wLogin.Result().Cookies()
	var sessionCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == "session_token" {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || sessionCookie.Value != token {
		t.Fatalf("未找到匹配的 session_token Cookie: %+v", cookies)
	}
	if sessionCookie.MaxAge != 86400 {
		t.Errorf("Cookie MaxAge 预期 86400 (24h)，实际: %d", sessionCookie.MaxAge)
	}

	// 3. 验证使用此 Token 鉴权成功
	reqAuth := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	reqAuth.Header.Set("Authorization", "Bearer "+token)
	u, err := srv.authenticate(reqAuth)
	if err != nil || u == nil || u.Username != "test_dev_user" {
		t.Fatalf("authenticate 鉴权失败: %v, user: %+v", err, u)
	}

	// 4. 模拟 Session 24 小时过期
	rawInfo, ok := srv.sessions.Load(token)
	if !ok {
		t.Fatal("session map 中未找到 token")
	}
	sessInfo := rawInfo.(SessionInfo)
	// 将过期时间设为过去
	sessInfo.ExpiresAt = time.Now().Add(-1 * time.Minute)
	srv.sessions.Store(token, sessInfo)

	// 再次鉴权，应当提示过期被拒绝
	uExpired, errExpired := srv.authenticate(reqAuth)
	if errExpired == nil || uExpired != nil {
		t.Fatalf("预期会话过期返回错误，实际通过了鉴权: user: %+v", uExpired)
	}
	// 验证过期后 token 已被从 sessions 中剔除
	if _, stillThere := srv.sessions.Load(token); stillThere {
		t.Error("过期 token 未从 sessions 缓存中清除")
	}

	// 5. 重新登录，测试级联彻底删除用户资源
	wLogin2 := httptest.NewRecorder()
	reqLogin2 := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	srv.handleLogin(wLogin2, reqLogin2)
	var loginResp2 map[string]interface{}
	_ = json.Unmarshal(wLogin2.Body.Bytes(), &loginResp2)
	token2, _ := loginResp2["token"].(string)

	// 为该用户创建归档包、报告和分享链接
	arc := &model.LogArchive{
		ID:          "arc_to_cascade",
		Username:    "test_dev_user",
		UserID:      "test_dev_user",
		Filename:    "test.tar.gz",
		ExtractPath: tempDir + "/extract",
		Status:      "ready",
	}
	_ = st.SaveArchive(arc)

	rep := &model.DiagnosisReport{
		ArchiveID:   "arc_to_cascade",
		UserID:      "test_dev_user",
		TotalEvents: 10,
	}
	_ = st.SaveReport(rep)

	share := &model.ShareLink{
		ID:        "share_cascade_token",
		ArchiveID: "arc_to_cascade",
		CreatedBy: "test_dev_user",
	}
	_ = st.SaveShareLink(share)

	// 确认数据存在
	if a, _ := st.GetArchive("arc_to_cascade"); a == nil {
		t.Fatal("archive 应已存入")
	}
	if r, _ := st.GetReport("arc_to_cascade"); r == nil {
		t.Fatal("report 应已存入")
	}
	if s, _ := st.GetShareLink("share_cascade_token"); s == nil {
		t.Fatal("share 应已存入")
	}

	// 管理员执行删除用户接口
	adminUser := &model.User{
		ID:       "usr_admin",
		Username: "admin",
		Role:     model.RoleAdmin,
		Status:   "active",
	}
	_ = st.SaveUser(adminUser)

	adminToken := "session_admin_tok"
	srv.sessions.Store(adminToken, SessionInfo{
		Username:  "admin",
		Role:      model.RoleAdmin,
		ExpiresAt: time.Now().Add(1 * time.Hour),
	})

	reqDel := httptest.NewRequest(http.MethodDelete, "/api/users/test_dev_user", nil)
	reqDel.Header.Set("Authorization", "Bearer "+adminToken)
	wDel := httptest.NewRecorder()
	srv.handleUserItem(wDel, reqDel)
	if wDel.Code != http.StatusOK {
		t.Fatalf("删除用户预期 200，实际: %d, body: %s", wDel.Code, wDel.Body.String())
	}

	// 验证用户在内存中的活跃 Session 已经被彻底注销
	if _, active := srv.sessions.Load(token2); active {
		t.Error("被删除用户的内存 Session 未被清理")
	}

	// 验证该用户下的归档包、报告、分享链接被原子彻底级联清除
	if a, _ := st.GetArchive("arc_to_cascade"); a != nil {
		t.Errorf("被删除用户的归档包未被级联清理: %+v", a)
	}
	if r, _ := st.GetReport("arc_to_cascade"); r != nil {
		t.Errorf("被删除用户的诊断报告未被级联清理: %+v", r)
	}
	if s, _ := st.GetShareLink("share_cascade_token"); s != nil {
		t.Errorf("被删除用户的分享链接未被级联清理: %+v", s)
	}

	t.Log("✔ 登录 Session 24h 过期与删除用户级联资源清理测试全部通过")
}
