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
