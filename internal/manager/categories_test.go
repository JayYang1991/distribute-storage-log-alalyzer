package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestCategoryAPIEndpoints(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "cat_api_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	srv := NewServer(cfg, s, http.Dir(tmpDir))

	token := "admin-cat-token"
	srv.sessions.Store(token, "admin")
	_ = s.SaveUser(&model.User{
		ID:       "usr_admin",
		Username: "admin",
		Role:     model.RoleAdmin,
	})

	// 1. GET /api/categories 应该默认包含 Generic
	req := httptest.NewRequest(http.MethodGet, "/api/categories", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	srv.handleCategories(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/categories 状态码异常: %d, body: %s", w.Code, w.Body.String())
	}
	var cats []*model.ComponentCategory
	_ = json.NewDecoder(w.Body).Decode(&cats)
	if len(cats) == 0 || cats[0].Name != "Generic" {
		t.Fatalf("期望首个分类为 Generic，实际为: %+v", cats)
	}
	t.Logf("✔ 获取分类列表成功，包含内置 Generic: %s", cats[0].Remark)

	// 2. POST /api/categories 创建自定义分类
	newCat := model.ComponentCategory{
		Name:          "Kubernetes",
		Remark:        "K8s 集群控制面与容器运行日志",
		DetectPattern: "*k8s*, *kube*, kubelet*.log, containerd*.log",
	}
	data, _ := json.Marshal(newCat)
	req = httptest.NewRequest(http.MethodPost, "/api/categories", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleCategories(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("POST /api/categories 状态码异常: %d, body: %s", w.Code, w.Body.String())
	}
	var created model.ComponentCategory
	_ = json.NewDecoder(w.Body).Decode(&created)
	if created.ID == "" || created.Name != "Kubernetes" {
		t.Fatalf("创建分类返回异常: %+v", created)
	}
	t.Logf("✔ 创建自定义分类成功: ID=%s, Name=%s", created.ID, created.Name)

	// 3. POST 重复名称拦截
	dupCat := model.ComponentCategory{
		Name:   "Kubernetes",
		Remark: "重复创建",
	}
	data, _ = json.Marshal(dupCat)
	req = httptest.NewRequest(http.MethodPost, "/api/categories", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleCategories(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望重复名称拦截返回 400，实际: %d", w.Code)
	}
	t.Logf("✔ 成功拦截重复分类名称创建")

	// 4. DELETE /api/categories/cat_generic 保护内置分类不可删除
	req = httptest.NewRequest(http.MethodDelete, "/api/categories/cat_generic", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleCategoryItem(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望内置分类删除返回 400，实际: %d", w.Code)
	}
	t.Logf("✔ 成功防护内置 Generic 分类不可删除")

	// 5. DELETE 自定义分类
	req = httptest.NewRequest(http.MethodDelete, "/api/categories/"+created.ID, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleCategoryItem(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("删除自定义分类异常: %d, body: %s", w.Code, w.Body.String())
	}
	t.Logf("✔ 成功删除自定义分类: %s", created.ID)
}

func TestMultiCategoryRuleAndNoiseValidation(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "cat_multi_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	srv := NewServer(cfg, s, http.Dir(tmpDir))

	token := "admin-token-multi"
	srv.sessions.Store(token, "admin")
	_ = s.SaveUser(&model.User{
		ID:       "usr_admin",
		Username: "admin",
		Role:     model.RoleAdmin,
	})

	// 添加两个测试分类: Kubernetes, Kafka
	_ = s.SaveCategory(&model.ComponentCategory{ID: "cat-k8s", Name: "Kubernetes"})
	_ = s.SaveCategory(&model.ComponentCategory{ID: "cat-kafka", Name: "Kafka"})

	// 1. 创建多分类规则: "Kubernetes, Kafka" -> 成功
	rule1 := model.Rule{
		Name:        "MULTI_CAT_RULE_1",
		StorageType: "Kubernetes, Kafka",
		Pattern:     "leader lost",
		Severity:    model.SeverityCritical,
	}
	data, _ := json.Marshal(rule1)
	req := httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	srv.handleRules(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("创建多分类规则失败: code=%d, body=%s", w.Code, w.Body.String())
	}
	var createdRule model.Rule
	_ = json.NewDecoder(w.Body).Decode(&createdRule)
	if createdRule.StorageType != "Kubernetes, Kafka" && createdRule.StorageType != "Kafka, Kubernetes" {
		t.Fatalf("创建多分类规则 storage_type 异常: %s", createdRule.StorageType)
	}
	t.Logf("✔ 多分类规则创建成功: %s", createdRule.StorageType)

	// 2. 拦截未定义分类的规则: "Kubernetes, NonExistent" -> 400
	ruleBad := model.Rule{
		Name:        "BAD_RULE",
		StorageType: "Kubernetes, NonExistent",
		Pattern:     "some error",
	}
	data, _ = json.Marshal(ruleBad)
	req = httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleRules(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望未定义分类返回 400，实际: %d", w.Code)
	}
	t.Logf("✔ 未定义组件分类规则拦截成功: %s", w.Body.String())

	// 3. 拦截多分类相同特征重复规则: "Kafka, Kubernetes" 等价于 "Kubernetes, Kafka"
	ruleDup := model.Rule{
		Name:        "MULTI_CAT_RULE_DUP",
		StorageType: "Kafka, Kubernetes",
		Pattern:     "leader lost",
	}
	data, _ = json.Marshal(ruleDup)
	req = httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleRules(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望等价多分类特征重复拦截返回 400，实际: %d", w.Code)
	}
	t.Logf("✔ 多分类等价顺序特征重复拦截成功: %s", w.Body.String())

	// 4. 误报规则创建: 支持 "ALL"
	noiseAll := map[string]interface{}{
		"pattern":      "info heartbeat ok",
		"storage_type": "ALL",
		"match_type":   "exact",
	}
	data, _ = json.Marshal(noiseAll)
	req = httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleAINoise(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("创建 ALL 误报规则失败: code=%d, body=%s", w.Code, w.Body.String())
	}
	t.Logf("✔ 误报规则支持 ALL 分类成功")

	// 5. 误报规则创建: 多分类 "Kubernetes, Kafka"
	noiseMulti := map[string]interface{}{
		"pattern":      "k8s kafka sync ok",
		"storage_type": "Kubernetes, Kafka",
		"match_type":   "exact",
	}
	data, _ = json.Marshal(noiseMulti)
	req = httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleAINoise(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("创建多分类误报规则失败: code=%d, body=%s", w.Code, w.Body.String())
	}
	t.Logf("✔ 误报规则支持多分类成功")

	// 6. 误报规则创建: 拦截未定义分类
	noiseBad := map[string]interface{}{
		"pattern":      "some unknown pattern",
		"storage_type": "InvalidCategory",
		"match_type":   "exact",
	}
	data, _ = json.Marshal(noiseBad)
	req = httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleAINoise(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望未定义分类误报规则返回 400，实际: %d", w.Code)
	}
	t.Logf("✔ 误报规则未定义分类拦截成功: %s", w.Body.String())

	// 7. 误报规则重叠拦截: "Kafka" 与 "Kubernetes, Kafka" 重叠
	noiseDupOverlap := map[string]interface{}{
		"pattern":      "k8s kafka sync ok",
		"storage_type": "Kafka",
		"match_type":   "exact",
	}
	data, _ = json.Marshal(noiseDupOverlap)
	req = httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	w = httptest.NewRecorder()
	srv.handleAINoise(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望重叠分类误报规则返回 400，实际: %d", w.Code)
	}
	t.Logf("✔ 误报规则重叠分类重复拦截成功: %s", w.Body.String())
}

func TestAutoCleanupLegacyDistributedSystemRules(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "cat_cleanup_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	// 模拟遗留数据库中存在的 DistributedSystem 规则
	legacyRules := []*model.Rule{
		{ID: "rule_dist_oom_001", Name: "OOM Rule", StorageType: "DistributedSystem", Pattern: "oom"},
		{ID: "rule_dist_panic_002", Name: "Panic Rule", StorageType: "DistributedSystem", Pattern: "panic"},
		{ID: "rule_ceph_001", Name: "Ceph Rule", StorageType: "Ceph", Pattern: "osd down"},
	}
	for _, lr := range legacyRules {
		_ = s.SaveRule(lr)
	}

	// 验证保存成功
	rulesBefore, _ := s.ListRules()
	if len(rulesBefore) < 3 {
		t.Fatalf("预备数据写入失败")
	}

	// 启动 Server，触发自动清理
	_ = NewServer(cfg, s, http.Dir(tmpDir))

	// 验证遗留规则已被完全清理
	rulesAfter, _ := s.ListRules()
	for _, r := range rulesAfter {
		if r.StorageType == "DistributedSystem" || r.StorageType == "Ceph" {
			t.Fatalf("期望已清理遗留规则，但仍存在: %+v", r)
		}
	}
	t.Logf("✔ 成功自动清理遗留 DistributedSystem 和存储专用规则，仅保留 Generic")
}

func TestRedetectSingleArchiveCategory(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "cat_redetect_single_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	srv := NewServer(cfg, s, http.Dir(tmpDir))

	// 创建用户与 token
	adminToken := "tok_admin_redetect"
	userToken := "tok_user_redetect"
	srv.sessions.Store(adminToken, "admin")
	srv.sessions.Store(userToken, "user1")
	_ = s.SaveUser(&model.User{ID: "u_admin", Username: "admin", Role: model.RoleAdmin})
	_ = s.SaveUser(&model.User{ID: "u_user1", Username: "user1", Role: model.RoleUser})

	// 创建分类: Kubernetes, 匹配 "*k8s*, *kube*"
	_ = s.SaveCategory(&model.ComponentCategory{
		ID:            "cat-k8s",
		Name:          "Kubernetes",
		DetectPattern: "*k8s*, *kube*",
	})

	// 创建历史归档包 1 (属于 user1，初始分类为 Generic)
	arc1 := &model.LogArchive{
		ID:       "arc_test_01",
		Filename: "cluster-k8s-node.tar.gz",
		Username: "user1",
		Category: "Generic",
		Status:   "ready",
	}
	_ = s.SaveArchive(arc1)

	// 创建关联诊断报告
	rep1 := &model.DiagnosisReport{
		ArchiveID:   arc1.ID,
		ArchiveName: arc1.Filename,
		Category:    "Generic",
		TotalEvents: 2,
	}
	_ = s.SaveReport(rep1)

	// 创建历史归档包 2 (属于 admin)
	arc2 := &model.LogArchive{
		ID:       "arc_test_02",
		Filename: "server-other.tar.gz",
		Username: "admin",
		Category: "Generic",
		Status:   "ready",
	}
	_ = s.SaveArchive(arc2)

	// 1. 普通用户 user1 尝试重检 admin 的日志包 -> 403 Forbidden
	reqForbidden := httptest.NewRequest(http.MethodPost, "/api/archives/arc_test_02/redetect-category", nil)
	reqForbidden.Header.Set("Authorization", "Bearer "+userToken)
	wForbidden := httptest.NewRecorder()
	srv.handleArchiveItem(wForbidden, reqForbidden)
	if wForbidden.Code != http.StatusForbidden {
		t.Fatalf("期望越权重新检测返回 403，实际: %d", wForbidden.Code)
	}
	t.Logf("✔ 成功拦截普通用户越权重新检测其他用户日志包")

	// 2. user1 重新检测自己的 arc_test_01 -> 200 OK，分类由 Generic 升级为 Kubernetes
	reqOk := httptest.NewRequest(http.MethodPost, "/api/archives/arc_test_01/redetect-category", nil)
	reqOk.Header.Set("Authorization", "Bearer "+userToken)
	wOk := httptest.NewRecorder()
	srv.handleArchiveItem(wOk, reqOk)
	if wOk.Code != http.StatusOK {
		t.Fatalf("单包重新检测失败: code=%d, body=%s", wOk.Code, wOk.Body.String())
	}

	var resData map[string]interface{}
	_ = json.NewDecoder(wOk.Body).Decode(&resData)
	if resData["category"] != "Kubernetes" || resData["old_category"] != "Generic" || resData["changed"] != true {
		t.Fatalf("重检返回数据不符预期: %+v", resData)
	}
	t.Logf("✔ 单包重新检测成功返回: %v -> %v (changed=%v)", resData["old_category"], resData["category"], resData["changed"])

	// 3. 校验数据库中的 Archive 和 Report 分类均已同步更新
	savedArc, _ := s.GetArchive("arc_test_01")
	if savedArc.Category != "Kubernetes" {
		t.Fatalf("归档包存储分类未同步更新，当前为: %s", savedArc.Category)
	}
	savedRep, _ := s.GetReport("arc_test_01")
	if savedRep.Category != "Kubernetes" {
		t.Fatalf("诊断报告存储分类未同步更新，当前为: %s", savedRep.Category)
	}
	t.Logf("✔ 数据库中 Archive 与 Report 分类均已同步为 Kubernetes")

	// 4. 再次重检，此时 changed 应该为 false
	reqAgain := httptest.NewRequest(http.MethodPost, "/api/archives/arc_test_01/redetect-category", nil)
	reqAgain.Header.Set("Authorization", "Bearer "+userToken)
	wAgain := httptest.NewRecorder()
	srv.handleArchiveItem(wAgain, reqAgain)
	var resDataAgain map[string]interface{}
	_ = json.NewDecoder(wAgain.Body).Decode(&resDataAgain)
	if resDataAgain["category"] != "Kubernetes" || resDataAgain["changed"] != false {
		t.Fatalf("二次重检期望 changed=false，实际: %+v", resDataAgain)
	}
	t.Logf("✔ 二次重检无规则变化时 changed=false 验证通过")
}

func TestBatchRedetectArchiveCategories(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "cat_redetect_batch_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	srv := NewServer(cfg, s, http.Dir(tmpDir))

	adminToken := "tok_admin_batch"
	srv.sessions.Store(adminToken, "admin")
	_ = s.SaveUser(&model.User{ID: "u_admin", Username: "admin", Role: model.RoleAdmin})

	// 创建几个初始均为 Generic 分类的归档包
	_ = s.SaveArchive(&model.LogArchive{
		ID:       "arc_ceph_01",
		Filename: "ceph-storage-cluster.tar.gz",
		Username: "admin",
		Category: "Generic",
		Status:   "ready",
	})
	_ = s.SaveArchive(&model.LogArchive{
		ID:       "arc_ceph_02",
		Filename: "osd-daemon.log.gz",
		Username: "admin",
		Category: "Generic",
		Status:   "ready",
	})
	_ = s.SaveArchive(&model.LogArchive{
		ID:       "arc_linux_03",
		Filename: "syslog-host-backup.tar.gz",
		Username: "admin",
		Category: "Generic",
		Status:   "ready",
	})

	// 此时全量重检：没有任何特定匹配规则，全部保持 Generic
	req1 := httptest.NewRequest(http.MethodPost, "/api/archives/redetect-categories", nil)
	req1.Header.Set("Authorization", "Bearer "+adminToken)
	w1 := httptest.NewRecorder()
	srv.handleRedetectArchiveCategories(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("批量重检请求失败: code=%d, body=%s", w1.Code, w1.Body.String())
	}
	var res1 map[string]interface{}
	_ = json.NewDecoder(w1.Body).Decode(&res1)
	if int(res1["total"].(float64)) != 3 || int(res1["updated"].(float64)) != 0 {
		t.Fatalf("初次批量重检期望 total=3, updated=0，实际: %+v", res1)
	}
	t.Logf("✔ 无新规则时批量重检通过: total=%v, updated=%v", res1["total"], res1["updated"])

	// 管理员新增 Ceph 分类与特征
	_ = s.SaveCategory(&model.ComponentCategory{
		ID:            "cat-ceph",
		Name:          "Ceph",
		DetectPattern: "*ceph*, osd*.log*",
	})

	// 再次执行全量重检
	req2 := httptest.NewRequest(http.MethodPost, "/api/archives/redetect-categories", nil)
	req2.Header.Set("Authorization", "Bearer "+adminToken)
	w2 := httptest.NewRecorder()
	srv.handleRedetectArchiveCategories(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("二次批量重检请求失败: code=%d, body=%s", w2.Code, w2.Body.String())
	}
	var res2 map[string]interface{}
	_ = json.NewDecoder(w2.Body).Decode(&res2)
	if int(res2["total"].(float64)) != 3 || int(res2["updated"].(float64)) != 2 {
		t.Fatalf("二次批量重检期望 total=3, updated=2，实际: %+v", res2)
	}
	t.Logf("✔ 新增 Ceph 分类后批量重检成功更新 2 个日志包: %+v", res2)

	// 校验各个包的存储结果
	a1, _ := s.GetArchive("arc_ceph_01")
	a2, _ := s.GetArchive("arc_ceph_02")
	a3, _ := s.GetArchive("arc_linux_03")
	if a1.Category != "Ceph" || a2.Category != "Ceph" {
		t.Fatalf("Ceph 归档包分类未更新: a1=%s, a2=%s", a1.Category, a2.Category)
	}
	if a3.Category != "Generic" {
		t.Fatalf("非 Ceph 归档包分类发生异常变动: a3=%s", a3.Category)
	}
	t.Logf("✔ 数据库中全部日志包分类状态准确无误")
}

