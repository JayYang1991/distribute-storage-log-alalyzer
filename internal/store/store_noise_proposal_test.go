package store

import (
	"os"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestStoreAINoiseProposals(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "store_noise_prop_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	// 1. 测试创建提案
	prop := model.AINoiseProposal{
		ID: "prop-test-001",
		Rule: model.AINoiseRule{
			ID:          "rule-001",
			Pattern:     "connection reset by peer",
			MatchType:   "exact",
			StorageType: "ALL",
			Reason:      "网络抖动",
			Enabled:     true,
		},
		SubmittedBy:   "dev_alice",
		SubmitterRole: model.RoleUser,
		Status:        model.ProposalStatusPending,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}

	err = st.SaveSingleAINoiseProposal(prop)
	if err != nil {
		t.Fatalf("SaveSingleAINoiseProposal 失败: %v", err)
	}

	// 2. 测试查询单个提案
	got, err := st.GetAINoiseProposal("prop-test-001")
	if err != nil {
		t.Fatalf("GetAINoiseProposal 失败: %v", err)
	}
	if got.ID != "prop-test-001" || got.Status != model.ProposalStatusPending {
		t.Fatalf("获取的提案内容不符合预期: %+v", got)
	}

	// 3. 测试查询列表
	list, err := st.GetAINoiseProposals()
	if err != nil || len(list) != 1 {
		t.Fatalf("GetAINoiseProposals 应当返回 1 条提案，实际: %d, err: %v", len(list), err)
	}

	// 4. 测试审核批准
	appliedRule, err := st.ReviewAINoiseProposal("prop-test-001", true, "admin_bob", "准予生效")
	if err != nil {
		t.Fatalf("ReviewAINoiseProposal 失败: %v", err)
	}
	if appliedRule == nil || appliedRule.Pattern != "connection reset by peer" {
		t.Fatalf("审核批准返回的已生效规则不符合预期: %+v", appliedRule)
	}

	reviewedProp, err := st.GetAINoiseProposal("prop-test-001")
	if err != nil {
		t.Fatalf("获取审核后的提案失败: %v", err)
	}
	if reviewedProp.Status != model.ProposalStatusApproved || reviewedProp.ReviewedBy != "admin_bob" || reviewedProp.ReviewComment != "准予生效" {
		t.Fatalf("审核后的提案字段不符合预期: %+v", reviewedProp)
	}

	// 验证规则已自动存入生产规则库 AINoiseRules
	activeRules, err := st.GetAINoiseRules()
	if err != nil {
		t.Fatalf("GetAINoiseRules 失败: %v", err)
	}
	found := false
	for _, r := range activeRules {
		if r.Pattern == "connection reset by peer" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("批准的提案规则未能成功合流到生产规则库")
	}

	// 5. 测试删除提案
	err = st.DeleteAINoiseProposal("prop-test-001")
	if err != nil {
		t.Fatalf("DeleteAINoiseProposal 失败: %v", err)
	}
	afterDelete, _ := st.GetAINoiseProposals()
	if len(afterDelete) != 0 {
		t.Fatalf("删除后提案库应当为空，实际条数: %d", len(afterDelete))
	}
}
