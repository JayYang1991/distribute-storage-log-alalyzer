package model

import "time"

// LogKBBundleAsset 表示已导入平台并映射至诊断组件的 LogKB 源码知识库包
type LogKBBundleAsset struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Description     string    `json:"description,omitempty"`
	GenerationID    string    `json:"generation_id,omitempty"`
	RepoID          string    `json:"repo_id,omitempty"`
	SourceCommit    string    `json:"source_commit,omitempty"`
	ProductVersions []string  `json:"product_versions,omitempty"`
	Components      []string  `json:"components"`
	EmbeddingModel  string    `json:"embedding_model,omitempty"`
	Dimensions      int       `json:"dimensions"`
	Distance        string    `json:"distance,omitempty"`
	CardCount       int       `json:"card_count"`
	PointCount      int       `json:"point_count"`
	BundlePath      string    `json:"bundle_path"`
	Enabled         bool      `json:"enabled"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// LogKBScopeCandidate 表示 LogKB 预检索定界阶段定位出的疑似故障组件及线索摘要
type LogKBScopeCandidate struct {
	Component       string   `json:"component"`
	BundleID        string   `json:"bundle_id"`
	BundleName      string   `json:"bundle_name"`
	ConfidenceScore float64  `json:"confidence_score"`
	MatchedCards    []string `json:"matched_cards"`
	TopTriggers     []string `json:"top_triggers,omitempty"`
	CandidateCauses []string `json:"candidate_causes,omitempty"`
	VerifySteps     []string `json:"verify_steps,omitempty"`
}

// LogKBSearchHit 表示单条命中的 LogKB 知识卡检索结果
type LogKBSearchHit struct {
	CardID          string   `json:"card_id"`
	BundleID        string   `json:"bundle_id"`
	BundleName      string   `json:"bundle_name"`
	Components      []string `json:"components"`
	RepoID          string   `json:"repo_id,omitempty"`
	Module          string   `json:"module,omitempty"`
	Symbol          string   `json:"symbol,omitempty"`
	SourceFile      string   `json:"source_file,omitempty"`
	StartLine       int      `json:"start_line,omitempty"`
	EndLine         int      `json:"end_line,omitempty"`
	RawFormat       string   `json:"raw_format"`
	Level           string   `json:"level,omitempty"`
	DirectTrigger   string   `json:"direct_trigger,omitempty"`
	CandidateCauses []string `json:"candidate_causes,omitempty"`
	VerifySteps     []string `json:"verify_steps,omitempty"`
	RecoverySignals []string `json:"recovery_signals,omitempty"`
	Score           float64  `json:"score"`
	MatchedBy       []string `json:"matched_by,omitempty"`
}
