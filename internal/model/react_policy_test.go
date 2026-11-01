package model

import (
	"testing"
)

func TestReActEnginePolicy_DefaultsAndClamping(t *testing.T) {
	// 空策略默认值
	def := DefaultReActEnginePolicy()
	if def.MaxStepsPerSlice != 20 || def.MaxParallelTools != 4 || def.ObsMaskHotTurns != 3 {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	// 边界裁剪
	p := ReActEnginePolicy{
		MaxStepsPerSlice:       1,   // 应裁剪为 5
		SoftDeadlineWarnSteps:  10,  // 应裁剪为 5
		MaxParallelTools:       20,  // 应裁剪为 8
		LoopGuardMaxDuplicates: 0,   // 恢复默认 2
		LoopGuardMaxZeroHits:   100, // 应裁剪为 10
		ObsMaskThresholdBytes:  100, // 应裁剪为 500
		CompactionWatermarkPct: 15,  // 应裁剪为 50
	}
	eff := p.Effective()
	if eff.MaxStepsPerSlice != 5 {
		t.Errorf("expected MaxStepsPerSlice=5, got %d", eff.MaxStepsPerSlice)
	}
	if eff.SoftDeadlineWarnSteps != 5 {
		t.Errorf("expected SoftDeadlineWarnSteps=5, got %d", eff.SoftDeadlineWarnSteps)
	}
	if eff.MaxParallelTools != 8 {
		t.Errorf("expected MaxParallelTools=8, got %d", eff.MaxParallelTools)
	}
	if eff.LoopGuardMaxDuplicates != 2 {
		t.Errorf("expected LoopGuardMaxDuplicates=2, got %d", eff.LoopGuardMaxDuplicates)
	}
	if eff.LoopGuardMaxZeroHits != 10 {
		t.Errorf("expected LoopGuardMaxZeroHits=10, got %d", eff.LoopGuardMaxZeroHits)
	}
	if eff.ObsMaskThresholdBytes != 500 {
		t.Errorf("expected ObsMaskThresholdBytes=500, got %d", eff.ObsMaskThresholdBytes)
	}
	if eff.CompactionWatermarkPct != 50 {
		t.Errorf("expected CompactionWatermarkPct=50, got %d", eff.CompactionWatermarkPct)
	}
}

func TestDiagnosisConfig_EffectiveReActPolicyOverride(t *testing.T) {
	cfg := DiagnosisConfig{
		ReActPolicy: &ReActEnginePolicy{
			MaxStepsPerSlice: 30,
			MaxParallelTools: 6,
		},
	}

	// 无 Agent 覆盖时继承全局
	eff := cfg.EffectiveReActPolicy(nil)
	if eff.MaxStepsPerSlice != 30 || eff.MaxParallelTools != 6 || eff.ObsMaskHotTurns != 3 {
		t.Fatalf("unexpected global inheritance: %+v", eff)
	}

	// 局部覆盖
	agent := &DiagnosisAgent{
		ID: "deep-storage-expert",
		ReActPolicy: &ReActEnginePolicy{
			MaxStepsPerSlice: 45,
			ObsMaskHotTurns:  5,
		},
	}
	agentEff := cfg.EffectiveReActPolicy(agent)
	if agentEff.MaxStepsPerSlice != 45 {
		t.Errorf("expected overridden MaxStepsPerSlice=45, got %d", agentEff.MaxStepsPerSlice)
	}
	if agentEff.MaxParallelTools != 6 {
		t.Errorf("expected inherited MaxParallelTools=6, got %d", agentEff.MaxParallelTools)
	}
	if agentEff.ObsMaskHotTurns != 5 {
		t.Errorf("expected overridden ObsMaskHotTurns=5, got %d", agentEff.ObsMaskHotTurns)
	}
}

func TestAIConfig_EffectiveCopilotReActPolicy(t *testing.T) {
	// 默认未配置策略
	cfg := AIConfig{}
	eff := cfg.EffectiveCopilotReActPolicy()
	if eff.LoopGuardMaxDuplicates != 2 || eff.LoopGuardMaxZeroHits != 3 || eff.MaxParallelTools != 4 {
		t.Fatalf("unexpected default copilot policy: %+v", eff)
	}

	// 用户自定义策略覆盖
	cfg.CopilotReActPolicy = &ReActEnginePolicy{
		LoopGuardMaxDuplicates: 3,
		LoopGuardMaxZeroHits:   5,
		MaxParallelTools:       6,
	}
	custom := cfg.EffectiveCopilotReActPolicy()
	if custom.LoopGuardMaxDuplicates != 3 || custom.LoopGuardMaxZeroHits != 5 || custom.MaxParallelTools != 6 {
		t.Fatalf("unexpected custom copilot policy: %+v", custom)
	}
}
