package store

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestStore_AIWorkflowCRUDAndCategoryFilter(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	s, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	// 1. 初始列表应为空
	initialWfs, err := s.GetAIWorkflows()
	if err != nil {
		t.Fatalf("GetAIWorkflows failed: %v", err)
	}
	if len(initialWfs) != 0 {
		t.Errorf("expected 0 workflows initially, got %d", len(initialWfs))
	}

	// 2. 创建并保存两个不同组件分类的自定义业务流
	wfCeph := model.AIWorkflowDefinition{
		ID:          "wf-ceph-io",
		Name:        "Ceph分布式多副本写入流",
		Description: "客户端 -> Mon -> OSD",
		StorageType: "Ceph",
		Stages: []model.AIWorkflowStage{
			{
				Step:           1,
				Name:           "客户端写入请求",
				ComponentName:  "Client",
				FilePattern:    "*client*.log",
				ExpectedAction: "校验读写并发与RPC超时",
			},
			{
				Step:           2,
				Name:           "OSD副本写入",
				ComponentName:  "OSD",
				FilePattern:    "*osd*.log",
				ExpectedAction: "校验底层刷盘与副本提交",
			},
		},
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	wfK8s := model.AIWorkflowDefinition{
		ID:          "wf-k8s-pod",
		Name:        "K8s Pod 调度与挂载流水线",
		Description: "APIServer -> Kubelet",
		StorageType: "Kubernetes,K8s",
		Stages: []model.AIWorkflowStage{
			{
				Step:          1,
				Name:          "APIServer 调度",
				ComponentName: "APIServer",
				FilePattern:   "*apiserver*.log",
			},
		},
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	wfGeneric := model.AIWorkflowDefinition{
		ID:          "wf-generic-health",
		Name:        "通用多节点健康巡检",
		Description: "适用于所有组件",
		StorageType: "ALL",
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}

	wfsToSave := []model.AIWorkflowDefinition{wfCeph, wfK8s, wfGeneric}
	if err := s.SaveAIWorkflows(wfsToSave); err != nil {
		t.Fatalf("SaveAIWorkflows failed: %v", err)
	}

	// 3. 验证全量读取
	all, err := s.GetAIWorkflows()
	if err != nil {
		t.Fatalf("GetAIWorkflows failed: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 workflows, got %d", len(all))
	}

	// 4. 验证分类检索 GetAIWorkflowsByCategory
	// 对于 Ceph: 应匹配 wfCeph + wfGeneric (ALL) = 2 个
	matchedCeph, err := s.GetAIWorkflowsByCategory("Ceph")
	if err != nil {
		t.Fatalf("GetAIWorkflowsByCategory(Ceph) failed: %v", err)
	}
	if len(matchedCeph) != 2 {
		t.Errorf("GetAIWorkflowsByCategory(Ceph) count = %d, expected 2", len(matchedCeph))
	}

	// 对于 K8s: 应匹配 wfK8s + wfGeneric (ALL) = 2 个
	matchedK8s, err := s.GetAIWorkflowsByCategory("kubernetes")
	if err != nil {
		t.Fatalf("GetAIWorkflowsByCategory(kubernetes) failed: %v", err)
	}
	if len(matchedK8s) != 2 {
		t.Errorf("GetAIWorkflowsByCategory(kubernetes) count = %d, expected 2", len(matchedK8s))
	}

	// 对于未知或不匹配组件 (MySQL): 应仅匹配 wfGeneric (ALL) = 1 个
	matchedMySQL, err := s.GetAIWorkflowsByCategory("MySQL")
	if err != nil {
		t.Fatalf("GetAIWorkflowsByCategory(MySQL) failed: %v", err)
	}
	if len(matchedMySQL) != 1 || matchedMySQL[0].ID != "wf-generic-health" {
		t.Errorf("GetAIWorkflowsByCategory(MySQL) should only match generic ALL, got %+v", matchedMySQL)
	}

	// 5. 验证更新已存在的业务流
	wfCeph.Description = "更新后的描述信息"
	wfsToSave[0] = wfCeph
	if err := s.SaveAIWorkflows(wfsToSave); err != nil {
		t.Fatalf("Update SaveAIWorkflows failed: %v", err)
	}
	updatedList, _ := s.GetAIWorkflows()
	if len(updatedList) != 3 || updatedList[0].Description != "更新后的描述信息" {
		t.Errorf("expected updated description in workflow list, got %+v", updatedList)
	}

	// 6. 验证删除 (通过保存过滤后的列表)
	var filtered []model.AIWorkflowDefinition
	for _, w := range updatedList {
		if w.ID != "wf-ceph-io" {
			filtered = append(filtered, w)
		}
	}
	if err := s.SaveAIWorkflows(filtered); err != nil {
		t.Fatalf("SaveAIWorkflows after delete failed: %v", err)
	}
	afterDel, err := s.GetAIWorkflows()
	if err != nil {
		t.Fatalf("GetAIWorkflows after delete failed: %v", err)
	}
	if len(afterDel) != 2 {
		t.Errorf("expected 2 workflows after delete, got %d", len(afterDel))
	}
	for _, wf := range afterDel {
		if wf.ID == "wf-ceph-io" {
			t.Errorf("deleted workflow wf-ceph-io still exists in store")
		}
	}
}
