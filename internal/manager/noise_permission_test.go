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

func TestNoiseRulePermissionAndReviewWorkflow(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "noise_perm_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 1. 设置不同角色和权限的测试用户
	// (a) 管理员
	adminUser := &model.User{
		Username: "admin_user",
		Role:     model.RoleAdmin,
	}
	_ = st.SaveUser(adminUser)
	adminToken := "tok_admin"
	srv.sessions.Store(adminToken, adminUser.Username)

	// (b) 具有 noise:add 的普通用户
	privilegedUser := &model.User{
		Username:    "priv_user",
		Role:        model.RoleUser,
		Permissions: []string{model.PermNoiseView, model.PermNoiseAdd},
	}
	_ = st.SaveUser(privilegedUser)
	privToken := "tok_priv"
	srv.sessions.Store(privToken, privilegedUser.Username)

	// (c) 普通用户 (仅 noise:view)
	normalUser := &model.User{
		Username:    "normal_user",
		Role:        model.RoleUser,
		Permissions: []string{model.PermNoiseView},
	}
	_ = st.SaveUser(normalUser)
	normalToken := "tok_normal"
	srv.sessions.Store(normalToken, normalUser.Username)

	// (d) 具有审核权限的用户 (noise:review)
	reviewerUser := &model.User{
		Username:    "reviewer_user",
		Role:        model.RoleUser,
		Permissions: []string{model.PermNoiseView, model.PermNoiseReview},
	}
	_ = st.SaveUser(reviewerUser)
	reviewerToken := "tok_reviewer"
	srv.sessions.Store(reviewerToken, reviewerUser.Username)

	initialRules, _ := st.GetAINoiseRules()
	initialCount := len(initialRules)

	// ----------------------------------------------------
	// 2. 测试用例 1: 管理员直接添加规则
	// ----------------------------------------------------
	t.Run("Admin Direct Add Noise Rule", func(t *testing.T) {
		rulePayload := map[string]interface{}{
			"pattern":           "probe health check timeout",
			"match_type":        "exact",
			"file_path_pattern": "node.log",
			"storage_type":      "ALL",
			"reason":            "定期健康检查探针",
			"enabled":           true,
		}
		body, _ := json.Marshal(rulePayload)
		req := httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session_token", Value: adminToken})
		w := httptest.NewRecorder()

		srv.handleAINoise(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("管理员添加规则失败，状态码: %d, 返回: %s", w.Code, w.Body.String())
		}

		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp["direct"] != true {
			t.Fatalf("管理员添加应当直接生效 (direct=true)，但返回: %v", resp)
		}

		// 验证规则已存在于生产规则库中
		activeRules, err := st.GetAINoiseRules()
		if err != nil || len(activeRules) != initialCount+1 {
			t.Fatalf("预期生产规则库中有 %d 条规则，实际: %d条, err: %v", initialCount+1, len(activeRules), err)
		}
	})

	// ----------------------------------------------------
	// 3. 测试用例 2: 拥有 noise:add 权限的普通用户直接添加规则
	// ----------------------------------------------------
	t.Run("Privileged User With noise:add Direct Add", func(t *testing.T) {
		rulePayload := map[string]interface{}{
			"pattern":           "cache miss fallback to db",
			"match_type":        "normalized",
			"file_path_pattern": "service.log",
			"storage_type":      "ALL",
			"reason":            "缓存未命中回源",
			"enabled":           true,
		}
		body, _ := json.Marshal(rulePayload)
		req := httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session_token", Value: privToken})
		w := httptest.NewRecorder()

		srv.handleAINoise(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("特权用户直接添加规则失败，状态码: %d, 返回: %s", w.Code, w.Body.String())
		}

		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp["direct"] != true {
			t.Fatalf("特权用户添加应当直接生效 (direct=true)，但返回: %v", resp)
		}

		activeRules, _ := st.GetAINoiseRules()
		if len(activeRules) != initialCount+2 {
			t.Fatalf("预期生产规则库中有 %d 条规则，实际: %d条", initialCount+2, len(activeRules))
		}
	})

	// ----------------------------------------------------
	// 4. 测试用例 3: 普通用户提报 -> 自动转化为 pending 提案
	// ----------------------------------------------------
	var submittedProposalID string
	t.Run("Normal User Submits Rule -> Pending Proposal", func(t *testing.T) {
		rulePayload := map[string]interface{}{
			"pattern":           "heartbeat ping lost retry",
			"match_type":        "contains",
			"file_path_pattern": "worker.log",
			"storage_type":      "ALL",
			"reason":            "心跳轻微丢包重试，良性日志",
			"enabled":           true,
		}
		body, _ := json.Marshal(rulePayload)
		req := httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "session_token", Value: normalToken})
		w := httptest.NewRecorder()

		srv.handleAINoise(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("普通用户提报失败，状态码: %d, 返回: %s", w.Code, w.Body.String())
		}

		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		if resp["direct"] != false || resp["pending"] != true {
			t.Fatalf("普通用户提报应当转化为待审核提案 (direct=false, pending=true)，但返回: %v", resp)
		}

		propMap, ok := resp["proposal"].(map[string]interface{})
		if !ok || propMap["id"] == nil {
			t.Fatalf("返回应包含 proposal 结构: %v", resp)
		}
		submittedProposalID = propMap["id"].(string)

		// 检查生产规则库，数量仍应为 initialCount+2 (未批准前不得污染生产规则)
		activeRules, _ := st.GetAINoiseRules()
		if len(activeRules) != initialCount+2 {
			t.Fatalf("未批准前生产规则库不应增加，当前数量: %d", len(activeRules))
		}

		// 检查提案库
		proposals, err := st.GetAINoiseProposals()
		if err != nil || len(proposals) != 1 {
			t.Fatalf("提案库应有 1 条提案，实际: %d, err: %v", len(proposals), err)
		}
		if proposals[0].Status != model.ProposalStatusPending {
			t.Errorf("提案状态应为 pending，实际: %s", proposals[0].Status)
		}
		if proposals[0].SubmittedBy != "normal_user" {
			t.Errorf("提案提报人应为 normal_user，实际: %s", proposals[0].SubmittedBy)
		}
	})

	// ----------------------------------------------------
	// 5. 测试用例 4: 提案列表查询权限隔离
	// ----------------------------------------------------
	t.Run("Proposal List Access Isolation", func(t *testing.T) {
		// 普通用户查询: 只能看到自己提报的 1 条
		reqNormal := httptest.NewRequest(http.MethodGet, "/api/ai/noise/proposals", nil)
		reqNormal.AddCookie(&http.Cookie{Name: "session_token", Value: normalToken})
		wNormal := httptest.NewRecorder()
		srv.handleAINoiseProposals(wNormal, reqNormal)
		if wNormal.Code != http.StatusOK {
			t.Fatalf("普通用户获取提案列表失败: %d", wNormal.Code)
		}
		var normalList []model.AINoiseProposal
		_ = json.Unmarshal(wNormal.Body.Bytes(), &normalList)
		if len(normalList) != 1 || normalList[0].SubmittedBy != "normal_user" {
			t.Fatalf("普通用户应只能查看到自己的提案: %v", normalList)
		}

		// 审核员查询: 可以查看到所有待审核提案
		reqReviewer := httptest.NewRequest(http.MethodGet, "/api/ai/noise/proposals", nil)
		reqReviewer.AddCookie(&http.Cookie{Name: "session_token", Value: reviewerToken})
		wReviewer := httptest.NewRecorder()
		srv.handleAINoiseProposals(wReviewer, reqReviewer)
		if wReviewer.Code != http.StatusOK {
			t.Fatalf("审核员获取提案列表失败: %d", wReviewer.Code)
		}
		var reviewerList []model.AINoiseProposal
		_ = json.Unmarshal(wReviewer.Body.Bytes(), &reviewerList)
		if len(reviewerList) != 1 {
			t.Fatalf("审核员应看到全部提案，当前数量: %d", len(reviewerList))
		}
	})

	// ----------------------------------------------------
	// 6. 测试用例 5: 审核操作权限控制 (普通用户无权审核，审核员批准)
	// ----------------------------------------------------
	t.Run("Review Access Control And Approval", func(t *testing.T) {
		// (a) 普通用户尝试审核 -> 403 Forbidden
		reviewPayload := map[string]string{
			"id":      submittedProposalID,
			"action":  "approve",
			"comment": "我自己批准我自己",
		}
		body, _ := json.Marshal(reviewPayload)
		reqUnauth := httptest.NewRequest(http.MethodPost, "/api/ai/noise/proposals/review", bytes.NewReader(body))
		reqUnauth.AddCookie(&http.Cookie{Name: "session_token", Value: normalToken})
		wUnauth := httptest.NewRecorder()
		srv.handleAINoiseProposalReview(wUnauth, reqUnauth)
		if wUnauth.Code != http.StatusForbidden {
			t.Fatalf("无审核权限的用户进行审核应被拒绝 (403)，实际返回: %d", wUnauth.Code)
		}

		// (b) 审核员正式批准 -> 200 OK 并生效入库
		reqApprove := httptest.NewRequest(http.MethodPost, "/api/ai/noise/proposals/review", bytes.NewReader(body))
		reqApprove.AddCookie(&http.Cookie{Name: "session_token", Value: reviewerToken})
		wApprove := httptest.NewRecorder()
		srv.handleAINoiseProposalReview(wApprove, reqApprove)
		if wApprove.Code != http.StatusOK {
			t.Fatalf("审核员批准提案失败: %d, %s", wApprove.Code, wApprove.Body.String())
		}

		// 检查提案状态变为 approved
		prop, err := st.GetAINoiseProposal(submittedProposalID)
		if err != nil || prop.Status != model.ProposalStatusApproved {
			t.Fatalf("提案状态应为 approved，实际: %s, err: %v", prop.Status, err)
		}
		if prop.ReviewedBy != "reviewer_user" {
			t.Errorf("审核人应记录为 reviewer_user，实际: %s", prop.ReviewedBy)
		}

		// 检查生产规则库: 数量应增加 1！
		activeRules, _ := st.GetAINoiseRules()
		if len(activeRules) != initialCount+3 {
			t.Fatalf("批准后生产规则库数量应增加到 %d，实际: %d", initialCount+3, len(activeRules))
		}
		found := false
		for _, r := range activeRules {
			if r.Pattern == "heartbeat ping lost retry" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("批准生效后的新规则未在生产规则库中找到")
		}
	})

	// ----------------------------------------------------
	// 7. 测试用例 6: 驳回提案流程
	// ----------------------------------------------------
	t.Run("Reject Noise Proposal", func(t *testing.T) {
		// 普通用户再提报一条
		rulePayload := map[string]interface{}{
			"pattern": "fatal disk corruption",
			"reason":  "假性致命损坏",
		}
		body, _ := json.Marshal(rulePayload)
		reqSubmit := httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(body))
		reqSubmit.AddCookie(&http.Cookie{Name: "session_token", Value: normalToken})
		wSubmit := httptest.NewRecorder()
		srv.handleAINoise(wSubmit, reqSubmit)
		if wSubmit.Code != http.StatusOK {
			t.Fatalf("提报失败: %d", wSubmit.Code)
		}
		var submitResp map[string]interface{}
		_ = json.Unmarshal(wSubmit.Body.Bytes(), &submitResp)
		prop2ID := submitResp["proposal"].(map[string]interface{})["id"].(string)

		// 管理员驳回
		rejectPayload := map[string]string{
			"id":      prop2ID,
			"action":  "reject",
			"comment": "磁盘致命错误不可过滤，驳回申请！",
		}
		rejBody, _ := json.Marshal(rejectPayload)
		reqReject := httptest.NewRequest(http.MethodPost, "/api/ai/noise/proposals/review", bytes.NewReader(rejBody))
		reqReject.AddCookie(&http.Cookie{Name: "session_token", Value: adminToken})
		wReject := httptest.NewRecorder()
		srv.handleAINoiseProposalReview(wReject, reqReject)
		if wReject.Code != http.StatusOK {
			t.Fatalf("驳回提案失败: %d", wReject.Code)
		}

		// 验证状态为 rejected，且生产规则数量保持为 initialCount+3
		prop2, _ := st.GetAINoiseProposal(prop2ID)
		if prop2.Status != model.ProposalStatusRejected {
			t.Fatalf("提案状态应为 rejected，实际: %s", prop2.Status)
		}
		activeRules, _ := st.GetAINoiseRules()
		if len(activeRules) != initialCount+3 {
			t.Fatalf("被驳回提案不得注入生产库，实际规则数: %d", len(activeRules))
		}
	})

	// ----------------------------------------------------
	// 8. 测试用例 7: 删除生产误报规则权限
	// ----------------------------------------------------
	t.Run("Delete Active Noise Rule Permissions", func(t *testing.T) {
		activeRules, _ := st.GetAINoiseRules()
		ruleToDelete := activeRules[0].ID

		// 普通用户无 noise:delete 权限 -> 403 Forbidden
		reqDelUnauth := httptest.NewRequest(http.MethodDelete, "/api/ai/noise?id="+ruleToDelete, nil)
		reqDelUnauth.AddCookie(&http.Cookie{Name: "session_token", Value: normalToken})
		wDelUnauth := httptest.NewRecorder()
		srv.handleAINoise(wDelUnauth, reqDelUnauth)
		if wDelUnauth.Code != http.StatusForbidden {
			t.Fatalf("无删除权限删除生产规则应返回 403，实际: %d", wDelUnauth.Code)
		}

		// 管理员删除 -> 200 OK
		reqDelAdmin := httptest.NewRequest(http.MethodDelete, "/api/ai/noise?id="+ruleToDelete, nil)
		reqDelAdmin.AddCookie(&http.Cookie{Name: "session_token", Value: adminToken})
		wDelAdmin := httptest.NewRecorder()
		srv.handleAINoise(wDelAdmin, reqDelAdmin)
		if wDelAdmin.Code != http.StatusOK {
			t.Fatalf("管理员删除生产规则失败: %d", wDelAdmin.Code)
		}

		afterDeleteRules, _ := st.GetAINoiseRules()
		if len(afterDeleteRules) != len(activeRules)-1 {
			t.Errorf("删除后生产规则数量应减少 1，实际: %d", len(afterDeleteRules))
		}
	})

	// ----------------------------------------------------
	// 9. 测试用例 8: 一键启用/禁用所有误报规则权限与执行
	// ----------------------------------------------------
	t.Run("Toggle All Noise Rules Permissions and Execution", func(t *testing.T) {
		// (a) 未登录用户 -> 401 Unauthorized
		reqNoAuth := httptest.NewRequest(http.MethodPost, "/api/ai/noise/toggle-all", bytes.NewReader([]byte(`{"enabled":false}`)))
		wNoAuth := httptest.NewRecorder()
		srv.handleAINoiseToggleAll(wNoAuth, reqNoAuth)
		if wNoAuth.Code != http.StatusUnauthorized {
			t.Fatalf("未登录请求应返回 401，实际: %d", wNoAuth.Code)
		}

		// (b) 普通用户无 noise:add 权限 -> 403 Forbidden
		reqUnauth := httptest.NewRequest(http.MethodPost, "/api/ai/noise/toggle-all", bytes.NewReader([]byte(`{"enabled":false}`)))
		reqUnauth.AddCookie(&http.Cookie{Name: "session_token", Value: normalToken})
		wUnauth := httptest.NewRecorder()
		srv.handleAINoiseToggleAll(wUnauth, reqUnauth)
		if wUnauth.Code != http.StatusForbidden {
			t.Fatalf("普通用户调用 toggle-all 应返回 403，实际: %d", wUnauth.Code)
		}

		// (c) 缺少 enabled 字段 -> 400 Bad Request
		reqBad := httptest.NewRequest(http.MethodPost, "/api/ai/noise/toggle-all", bytes.NewReader([]byte(`{}`)))
		reqBad.AddCookie(&http.Cookie{Name: "session_token", Value: adminToken})
		wBad := httptest.NewRecorder()
		srv.handleAINoiseToggleAll(wBad, reqBad)
		if wBad.Code != http.StatusBadRequest {
			t.Fatalf("缺少 enabled 字段应返回 400，实际: %d", wBad.Code)
		}

		// (d) 非 POST 请求 -> 405 Method Not Allowed
		reqGet := httptest.NewRequest(http.MethodGet, "/api/ai/noise/toggle-all", nil)
		reqGet.AddCookie(&http.Cookie{Name: "session_token", Value: adminToken})
		wGet := httptest.NewRecorder()
		srv.handleAINoiseToggleAll(wGet, reqGet)
		if wGet.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET 请求应返回 405，实际: %d", wGet.Code)
		}

		// (e) 具备 noise:add 权限的用户一键禁用所有规则 -> 200 OK
		reqDisable := httptest.NewRequest(http.MethodPost, "/api/ai/noise/toggle-all", bytes.NewReader([]byte(`{"enabled":false}`)))
		reqDisable.AddCookie(&http.Cookie{Name: "session_token", Value: privToken})
		wDisable := httptest.NewRecorder()
		srv.handleAINoiseToggleAll(wDisable, reqDisable)
		if wDisable.Code != http.StatusOK {
			t.Fatalf("具备权限用户调用 toggle-all 失败: code=%d, body=%s", wDisable.Code, wDisable.Body.String())
		}
		var disResp map[string]interface{}
		_ = json.Unmarshal(wDisable.Body.Bytes(), &disResp)
		if disResp["status"] != "ok" || disResp["enabled"] != false {
			t.Errorf("禁用响应字段不符合预期: %+v", disResp)
		}

		// 检查底层 store 规则均已禁用
		allRules, _ := st.GetAINoiseRules()
		for _, r := range allRules {
			if r.Enabled {
				t.Errorf("规则 %s 应当已被禁用", r.ID)
			}
		}

		// (f) 管理员一键启用所有规则 -> 200 OK
		reqEnable := httptest.NewRequest(http.MethodPost, "/api/ai/noise/toggle-all", bytes.NewReader([]byte(`{"enabled":true}`)))
		reqEnable.AddCookie(&http.Cookie{Name: "session_token", Value: adminToken})
		wEnable := httptest.NewRecorder()
		srv.handleAINoiseToggleAll(wEnable, reqEnable)
		if wEnable.Code != http.StatusOK {
			t.Fatalf("管理员调用 toggle-all 失败: code=%d, body=%s", wEnable.Code, wEnable.Body.String())
		}
		allRules, _ = st.GetAINoiseRules()
		for _, r := range allRules {
			if !r.Enabled {
				t.Errorf("规则 %s 应当已被启用", r.ID)
			}
		}
	})
}
