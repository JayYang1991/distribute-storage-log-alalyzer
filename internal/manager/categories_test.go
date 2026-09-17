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
