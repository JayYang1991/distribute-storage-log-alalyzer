package manager

import (
	"encoding/json"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestDiagnosisRuntime_TagsAndGroupManagement(t *testing.T) {
	s, _ := diagnosisServer(t)

	// 1. 初始化一个待测运行环境
	legacy := seedLegacyRuntime(t, s, "Node Alpha")
	runtimeID := legacy.Runtime.ID

	// 2. 普通操作员（无 runtime:manage 权限）尝试修改分组与标签 -> 应被 403 拦截
	opUser := &model.User{ID: "op1", Username: "op1", Role: model.RoleUser, Status: "active", Permissions: []string{model.PermArchiveView}}
	if err := s.store.SaveUser(opUser); err != nil {
		t.Fatalf("failed to create operator user: %v", err)
	}
	s.sessions.Store("op-token", opUser.Username)

	wForbidden := diagnosisRequest(s, "PUT", "runtimes/"+runtimeID, "op-token", map[string]interface{}{
		"group": "非法分组",
		"tags":  []string{"hack"},
	})
	if wForbidden.Code != 403 {
		t.Fatalf("expected 403 Forbidden for non-admin without runtime:manage, got %d: %s", wForbidden.Code, wForbidden.Body)
	}

	// 3. 管理员设置分组与标签（包含前后空格、重复项、空项）
	adminToken := "admin-token"
	updateReq := map[string]interface{}{
		"group": "  生产集群-华东A区  ",
		"tags":  []string{"  GPU加速  ", "ARM64", "gpu加速", "离线专用", "", "   "},
		"name":  "  Node Alpha-Renamed  ",
	}
	wUpdate := diagnosisRequest(s, "PUT", "runtimes/"+runtimeID, adminToken, updateReq)
	if wUpdate.Code != 200 {
		t.Fatalf("failed to update runtime group and tags: %d %s", wUpdate.Code, wUpdate.Body)
	}

	var updated model.DiagnosisRuntime
	if err := json.Unmarshal(wUpdate.Body.Bytes(), &updated); err != nil {
		t.Fatalf("failed to unmarshal updated runtime: %v", err)
	}

	if updated.Group != "生产集群-华东A区" {
		t.Fatalf("expected trimmed group '生产集群-华东A区', got '%s'", updated.Group)
	}
	if updated.Name != "Node Alpha-Renamed" {
		t.Fatalf("expected trimmed name 'Node Alpha-Renamed', got '%s'", updated.Name)
	}
	// 校验消重与过滤
	if len(updated.Tags) != 3 {
		t.Fatalf("expected 3 cleaned tags, got %d: %v", len(updated.Tags), updated.Tags)
	}
	expectedTags := []string{"GPU加速", "ARM64", "离线专用"}
	for i, tag := range expectedTags {
		if updated.Tags[i] != tag {
			t.Fatalf("expected tag[%d] == %s, got %s", i, tag, updated.Tags[i])
		}
	}

	// 4. GET /runtimes 验证持久化生效
	wList := diagnosisRequest(s, "GET", "runtimes", adminToken, nil)
	if wList.Code != 200 {
		t.Fatalf("failed to list runtimes: %d", wList.Code)
	}
	var runtimesList []model.DiagnosisRuntime
	if err := json.Unmarshal(wList.Body.Bytes(), &runtimesList); err != nil {
		t.Fatalf("failed to parse runtimes list: %v", err)
	}
	var found *model.DiagnosisRuntime
	for i := range runtimesList {
		if runtimesList[i].ID == runtimeID {
			found = &runtimesList[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("runtime %s not found in list", runtimeID)
	}
	if found.Group != "生产集群-华东A区" || len(found.Tags) != 3 {
		t.Fatalf("persisted runtime group/tags mismatch: group=%s, tags=%v", found.Group, found.Tags)
	}

	// 5. 模拟客户端心跳 / 重新注册，验证服务端绝不覆写或抹除管理员已配置的分组与标签
	wReRegister := diagnosisRequest(s, "POST", "client/register", legacy.Token, map[string]interface{}{
		"platform":       "linux/amd64",
		"client_version": "v1.2.0",
		"agents": []model.DiagnosisCapability{
			{ID: "opencode", Kind: "opencode", Available: true},
		},
	})
	if wReRegister.Code != 200 {
		t.Fatalf("client re-registration failed: %d %s", wReRegister.Code, wReRegister.Body)
	}

	// 重新读取并断言分组与标签保持完好
	runtimesAfterHeartbeat, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		t.Fatalf("failed to list runtimes from store: %v", err)
	}
	var checked *model.DiagnosisRuntime
	for i := range runtimesAfterHeartbeat {
		if runtimesAfterHeartbeat[i].ID == runtimeID {
			checked = &runtimesAfterHeartbeat[i]
			break
		}
	}
	if checked == nil {
		t.Fatalf("runtime not found after heartbeat")
	}
	if checked.Group != "生产集群-华东A区" || len(checked.Tags) != 3 {
		t.Fatalf("heartbeat wiped or mutated group/tags: group=%s, tags=%v", checked.Group, checked.Tags)
	}

	// 6. 清空分组与标签
	wClear := diagnosisRequest(s, "PUT", "runtimes/"+runtimeID, adminToken, map[string]interface{}{
		"group": "",
		"tags":  []string{},
	})
	if wClear.Code != 200 {
		t.Fatalf("failed to clear group and tags: %d %s", wClear.Code, wClear.Body)
	}
	var cleared model.DiagnosisRuntime
	if err := json.Unmarshal(wClear.Body.Bytes(), &cleared); err != nil {
		t.Fatalf("failed to unmarshal cleared runtime: %v", err)
	}
	if cleared.Group != "" {
		t.Fatalf("expected empty group, got '%s'", cleared.Group)
	}
	if len(cleared.Tags) != 0 {
		t.Fatalf("expected empty tags slice, got %v", cleared.Tags)
	}

	// 7. 测试超长保护：超过 64 字符的分组名自动截断，超过 20 个的标签自动截断，超过 32 字符的标签自动截断
	longGroup := strings.Repeat("A", 100)
	tooManyTags := make([]string, 30)
	for i := range tooManyTags {
		tooManyTags[i] = string(rune('A'+i)) + strings.Repeat("T", 40)
	}
	wOverflow := diagnosisRequest(s, "PUT", "runtimes/"+runtimeID, adminToken, map[string]interface{}{
		"group": longGroup,
		"tags":  tooManyTags,
	})
	if wOverflow.Code != 200 {
		t.Fatalf("failed on overflow input: %d %s", wOverflow.Code, wOverflow.Body)
	}
	var overflowed model.DiagnosisRuntime
	_ = json.Unmarshal(wOverflow.Body.Bytes(), &overflowed)
	if len(overflowed.Group) != 64 {
		t.Fatalf("expected group truncated to 64 chars, got %d", len(overflowed.Group))
	}
	if len(overflowed.Tags) != 20 {
		t.Fatalf("expected tags capped at 20, got %d", len(overflowed.Tags))
	}
	if len(overflowed.Tags[0]) != 32 {
		t.Fatalf("expected tag[0] truncated to 32 chars, got %d", len(overflowed.Tags[0]))
	}

	// 8. 测试多分组支持：通过 groups 数组配置多个分组，以及通过逗号分隔字符串配置
	wMultiGroups := diagnosisRequest(s, "PUT", "runtimes/"+runtimeID, adminToken, map[string]interface{}{
		"groups": []string{"  gpu-workers  ", "storage-pool", "GPU-WORKERS", "prod-nodes", ""},
		"tags":   []string{"多分组测试"},
	})
	if wMultiGroups.Code != 200 {
		t.Fatalf("failed to update multiple groups: %d %s", wMultiGroups.Code, wMultiGroups.Body)
	}
	var multiGroupRT model.DiagnosisRuntime
	_ = json.Unmarshal(wMultiGroups.Body.Bytes(), &multiGroupRT)
	if len(multiGroupRT.Groups) != 3 {
		t.Fatalf("expected 3 deduplicated groups, got %d: %v", len(multiGroupRT.Groups), multiGroupRT.Groups)
	}
	if multiGroupRT.Group != "gpu-workers" {
		t.Fatalf("expected primary group to be first group 'gpu-workers', got '%s'", multiGroupRT.Group)
	}
	if !multiGroupRT.HasGroup("gpu-workers") || !multiGroupRT.HasGroup("storage-pool") || !multiGroupRT.HasGroup("prod-nodes") {
		t.Fatalf("HasGroup should return true for all configured groups: %v", multiGroupRT.Groups)
	}
	if multiGroupRT.HasGroup("non-existent") {
		t.Fatalf("HasGroup should return false for unassigned group")
	}

	// 逗号分隔字符串更新测试
	wCommaGroups := diagnosisRequest(s, "PUT", "runtimes/"+runtimeID, adminToken, map[string]interface{}{
		"group": "  cluster-a, cluster-b, cluster-c  ",
	})
	if wCommaGroups.Code != 200 {
		t.Fatalf("failed comma group update: %d %s", wCommaGroups.Code, wCommaGroups.Body)
	}
	var commaRT model.DiagnosisRuntime
	_ = json.Unmarshal(wCommaGroups.Body.Bytes(), &commaRT)
	if len(commaRT.Groups) != 3 {
		t.Fatalf("expected 3 comma parsed groups, got %d: %v", len(commaRT.Groups), commaRT.Groups)
	}
	if !commaRT.HasGroup("cluster-a") || !commaRT.HasGroup("cluster-b") || !commaRT.HasGroup("cluster-c") {
		t.Fatalf("HasGroup should match all comma parsed groups: %v", commaRT.Groups)
	}

	t.Logf("✔ 执行环境标签与多分组管理、权限隔离、心跳保护与超长防呆测试 100%% 通过！")
}
