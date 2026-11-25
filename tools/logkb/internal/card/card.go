package card

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	CardSchemaVersion = "logkb.card/v1"
	MaxCardSizeBytes  = 128 * 1024 // 128 KiB
	MaxSnippetBytes   = 8 * 1024   // 8 KiB
)

// KnowledgeCard matches the schema defined in logkb.card/v1.
type KnowledgeCard struct {
	SchemaVersion   string             `json:"schema_version"`
	CardID          string             `json:"card_id"`
	SiteKey         string             `json:"site_key"`
	TemplateID      string             `json:"template_id"`
	RepoID          string             `json:"repo_id"`
	SourceCommit    string             `json:"source_commit"`
	ProductVersions []string           `json:"product_versions"`
	Language        string             `json:"language"`
	Module          string             `json:"module"`
	Symbol          string             `json:"symbol"`
	SymbolAliases   []string           `json:"symbol_aliases,omitempty"`
	SourceLocation  SourceLocation     `json:"source_location"`
	Log             LogInfo            `json:"log"`
	DirectTrigger   DirectTrigger      `json:"direct_trigger"`
	Propagation     []PropagationEdge  `json:"propagation"`
	CandidateCauses []CandidateCause   `json:"candidate_causes"`
	Verification    []VerificationStep `json:"verification_steps"`
	Evidence        []EvidenceItem     `json:"evidence"`
	RelatedSiteKeys []string           `json:"related_site_keys"`
	RecoverySignals []string           `json:"recovery_signals"`
	Limitations     []string           `json:"limitations"`
	ParseQuality    string             `json:"parse_quality"`
	Provenance      Provenance         `json:"provenance"`
	Review          ReviewInfo         `json:"review"`
}

type SourceLocation struct {
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	ByteStart int    `json:"byte_start,omitempty"`
	ByteEnd   int    `json:"byte_end,omitempty"`
}

type LogInfo struct {
	RawFormat        string            `json:"raw_format"`
	EffectiveFormat  string            `json:"effective_format,omitempty"`
	MacroName        string            `json:"macro_name,omitempty"`
	InjectedFields   []string          `json:"injected_fields,omitempty"`
	AnchorPhrases    []string          `json:"anchor_phrases,omitempty"`
	TemplateParts    []TemplatePart    `json:"template_parts"`
	Level            string            `json:"level"`
	Parameters       []string          `json:"parameters,omitempty"`
	ErrorCodes       []string          `json:"error_codes,omitempty"`
	StructuredFields map[string]string `json:"structured_fields,omitempty"`
}

type TemplatePart struct {
	Type      string `json:"type"` // "literal" | "placeholder"
	Value     string `json:"value"`
	Specifier string `json:"specifier,omitempty"`
}

type DirectTrigger struct {
	Text        string   `json:"text"`
	EvidenceIDs []string `json:"evidence_ids"`
}

type PropagationEdge struct {
	FromEvidenceID string `json:"from_evidence_id"`
	ToEvidenceID   string `json:"to_evidence_id"`
	RelationType   string `json:"relation_type"` // calls, returns_error_from, uses_constant, uses_config, wrapped_by, unresolved
	Description    string `json:"description"`
}

type CandidateCause struct {
	CauseID              string   `json:"cause_id"`
	Description          string   `json:"description"`
	EvidenceLevel        string   `json:"evidence_level"` // source_supported, hypothesis, insufficient, human_verified
	EvidenceIDs          []string `json:"evidence_ids"`
	RequiredObservations []string `json:"required_observations,omitempty"`
	CounterEvidence      []string `json:"counter_evidence,omitempty"`
}

type VerificationStep struct {
	StepID          string   `json:"step_id"`
	Description     string   `json:"description"`
	RequiredLogs    []string `json:"required_logs,omitempty"`
	RequiredMetrics []string `json:"required_metrics,omitempty"`
	RequiredConfigs []string `json:"required_configs,omitempty"`
	ReadOnlyAction  string   `json:"read_only_action,omitempty"`
}

type EvidenceItem struct {
	EvidenceID   string `json:"evidence_id"`
	RepoID       string `json:"repo_id"`
	Commit       string `json:"commit"`
	Path         string `json:"path"`
	Symbol       string `json:"symbol"`
	LineStart    int    `json:"line_start"`
	LineEnd      int    `json:"line_end"`
	Snippet      string `json:"snippet"`
	SnippetSHA   string `json:"snippet_sha256"`
	EvidenceType string `json:"evidence_type"`
}

type Provenance struct {
	AnalysisProfileFingerprint string `json:"analysis_profile_fingerprint"`
	ModelName                  string `json:"model_name"`
	PromptVersion              string `json:"prompt_version"`
	ExtractorVersion           string `json:"extractor_version"`
	EvidenceHash               string `json:"evidence_hash"`
}

type ReviewInfo struct {
	Status    string `json:"status"` // unreviewed, accepted, rejected
	Reviewer  string `json:"reviewer,omitempty"`
	Notes     string `json:"notes,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
}

// CanonicalJSON encodes an arbitrary value deterministically (sorted keys, no extra whitespace).
func CanonicalJSON(v interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	// Trim trailing newline from Encoder
	return bytes.TrimSpace(buf.Bytes()), nil
}

// ComputeSiteKey computes SHA-256 for a log call site (excluding line numbers).
func ComputeSiteKey(repoID, normPath, symbol, callFingerprint string, callIndex int) string {
	raw := fmt.Sprintf("%s|%s|%s|%s|%d", repoID, normPath, symbol, callFingerprint, callIndex)
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

// ComputeTemplateID computes SHA-256 for normalized template structure.
func ComputeTemplateID(language, templateStructure string) string {
	raw := fmt.Sprintf("%s|%s", language, templateStructure)
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

// ComputeEvidenceHash hashes the canonical representation of all evidence items.
func ComputeEvidenceHash(evidence []EvidenceItem) (string, error) {
	data, err := CanonicalJSON(evidence)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:]), nil
}

// ComputeCardID computes SHA-256 for the card based on siteKey, evidenceHash, profileFingerprint, and schemaVersion.
func ComputeCardID(siteKey, evidenceHash, profileFingerprint, schemaVersion string) string {
	raw := fmt.Sprintf("%s|%s|%s|%s", siteKey, evidenceHash, profileFingerprint, schemaVersion)
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

// Validate checks card structural integrity and size limits.
func (c *KnowledgeCard) Validate() error {
	if c.SchemaVersion != CardSchemaVersion {
		return fmt.Errorf("invalid schema_version %q, expected %q", c.SchemaVersion, CardSchemaVersion)
	}
	if len(c.CardID) != 64 {
		return fmt.Errorf("card_id must be a 64-char sha256 hex string, got %q", c.CardID)
	}
	if len(c.SiteKey) != 64 {
		return fmt.Errorf("site_key must be a 64-char sha256 hex string, got %q", c.SiteKey)
	}
	if len(c.TemplateID) != 64 {
		return fmt.Errorf("template_id must be a 64-char sha256 hex string, got %q", c.TemplateID)
	}
	if c.RepoID == "" || c.SourceCommit == "" {
		return fmt.Errorf("repo_id and source_commit must not be empty")
	}

	// Validate evidence snippets and sizes
	evidenceMap := make(map[string]bool)
	for _, ev := range c.Evidence {
		if ev.EvidenceID == "" {
			return fmt.Errorf("evidence item has empty evidence_id")
		}
		if len(ev.Snippet) > MaxSnippetBytes {
			return fmt.Errorf("evidence %s snippet exceeds %d bytes", ev.EvidenceID, MaxSnippetBytes)
		}
		evidenceMap[ev.EvidenceID] = true
	}

	// Validate that direct_trigger references existing evidence
	for _, id := range c.DirectTrigger.EvidenceIDs {
		if !evidenceMap[id] {
			return fmt.Errorf("direct_trigger references non-existent evidence_id %q", id)
		}
	}

	// Validate candidate causes
	for _, cause := range c.CandidateCauses {
		switch cause.EvidenceLevel {
		case "source_supported", "hypothesis", "insufficient", "human_verified":
		default:
			return fmt.Errorf("invalid cause evidence_level %q", cause.EvidenceLevel)
		}
		for _, id := range cause.EvidenceIDs {
			if !evidenceMap[id] {
				return fmt.Errorf("candidate_cause %q references non-existent evidence_id %q", cause.CauseID, id)
			}
		}
	}

	// Check total card JSON size
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("failed to marshal card: %w", err)
	}
	if len(raw) > MaxCardSizeBytes {
		return fmt.Errorf("card size %d exceeds limit of %d bytes", len(raw), MaxCardSizeBytes)
	}

	return nil
}

// TemplateLiterals concatenates literal template parts for text search.
func (c *KnowledgeCard) TemplateLiterals() string {
	var sb strings.Builder
	for _, part := range c.Log.TemplateParts {
		if part.Type == "literal" {
			sb.WriteString(part.Value)
			sb.WriteString(" ")
		}
	}
	return strings.TrimSpace(sb.String())
}
