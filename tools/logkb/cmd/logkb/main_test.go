package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/bundle"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/config"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/llm"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/state"
)

func TestCLI_VersionCommand(t *testing.T) {
	cmd := exec.Command("go", "run", ".", "version", "--json")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("version command failed: %v, output: %s", err, string(out))
	}

	var res map[string]string
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("expected valid JSON from version --json, got: %v", err)
	}

	if res["tool_version"] == "" {
		t.Errorf("expected non-empty tool_version")
	}
	if res["card_schema"] != "logkb.card/v1" {
		t.Errorf("expected logkb.card/v1, got %s", res["card_schema"])
	}
}

func TestCLI_DoctorCommand(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "configs", "config.template.json")
	cmd := exec.Command("go", "run", ".", "doctor", "--config", cfgPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("doctor command failed: %v, output: %s", err, string(out))
	}

	var res map[string]interface{}
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("expected valid JSON from doctor, got: %v", err)
	}

	if res["status"] != "ok" {
		t.Errorf("expected status ok, got %v", res["status"])
	}
}

func TestCLI_ScanCommand(t *testing.T) {
	cfgPath := filepath.Join("..", "..", "configs", "config.template.json")
	cmd := exec.Command("go", "run", ".", "scan", "--config", cfgPath)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// The template path /path/to/source/repo does not exist, so it should exit with ExitInputError (code 3)
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected error on non-existent repo_path, got nil")
	}

	var errOut ErrorOutput
	if err := json.Unmarshal(stdout.Bytes(), &errOut); err == nil {
		if errOut.ErrorCode != "SCAN_FAILED" {
			t.Errorf("expected SCAN_FAILED error code, got %s", errOut.ErrorCode)
		}
	}
}

func TestCLI_EndToEndLifecycleAndBundleValidation(t *testing.T) {
	tmpDir := t.TempDir()
	repoDir := filepath.Join(tmpDir, "repo")
	workspaceDir := filepath.Join(tmpDir, "workspace")
	bundlePath := filepath.Join(tmpDir, "dist", "logkb.bundle.tar.gz")
	evalDatasetPath := filepath.Join(tmpDir, "eval.jsonl")
	_ = os.MkdirAll(repoDir, 0755)
	_ = os.MkdirAll(workspaceDir, 0755)
	_ = os.MkdirAll(filepath.Dir(bundlePath), 0755)

	// Write mock source files
	goCode := `package storage
import "log/slog"
func SyncData(id string) error {
	slog.Error("chunk allocation failure", "chunk_id", id)
	return nil
}
`
	if err := os.WriteFile(filepath.Join(repoDir, "storage.go"), []byte(goCode), 0644); err != nil {
		t.Fatalf("failed to write mock go code: %v", err)
	}

	// Write config
	cfg := map[string]interface{}{
		"schema_version": "logkb.config/v1",
		"source": map[string]interface{}{
			"repo_path":        repoDir,
			"repo_id":          "test-storage",
			"ref":              "main",
			"languages":        []string{"go"},
			"exclude":          []string{},
			"product_versions": []string{"v1.0.0"},
		},
		"workspace": workspaceDir,
		"analysis": map[string]interface{}{
			"base_url":          "mock://llm",
			"model":             "mock-model",
			"context_window":    32768,
			"max_input_tokens":  8000,
			"max_output_tokens": 4096,
			"temperature":       0.1,
			"timeout_seconds":   30,
			"concurrency":       2,
		},
		"embedding": map[string]interface{}{
			"base_url":   "mock://embed",
			"model":      "mock-embed",
			"dimensions": 128,
			"distance":   "Cosine",
			"batch_size": 16,
		},
		"limits": map[string]interface{}{
			"parse_workers":       2,
			"max_call_depth":      3,
			"max_context_symbols": 5,
			"requests_per_minute": 60,
			"tokens_per_minute":   100000,
			"max_total_tokens":    1000000,
			"max_retries":         2,
		},
		"qdrant": map[string]interface{}{
			"url":   "mock://qdrant",
			"alias": "test_kb",
		},
	}
	cfgData, _ := json.MarshalIndent(cfg, "", "  ")
	cfgPath := filepath.Join(tmpDir, "config.json")
	if err := os.WriteFile(cfgPath, cfgData, 0644); err != nil {
		t.Fatalf("failed to write config: %v", err)
	}

	// 1. Build
	buildCmd := exec.Command("go", "run", ".", "build", "--config", cfgPath, "--run-id", "test-run-1")
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("build command failed: %v, output: %s", err, string(out))
	}
	var buildRes map[string]interface{}
	if err := json.Unmarshal(out, &buildRes); err != nil || buildRes["status"] != "succeeded" {
		t.Fatalf("expected build succeeded, got: %s", string(out))
	}

	// 2. Export
	exportCmd := exec.Command("go", "run", ".", "export", "--workspace", workspaceDir, "--run-id", "test-run-1", "--output", bundlePath)
	if out, err := exportCmd.CombinedOutput(); err != nil {
		t.Fatalf("export failed: %v, output: %s", err, string(out))
	}

	// 3. Verify
	verifyCmd := exec.Command("go", "run", ".", "verify", "--bundle", bundlePath, "--json")
	out, err = verifyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("verify failed: %v, output: %s", err, string(out))
	}
	var verifyRes map[string]interface{}
	if err := json.Unmarshal(out, &verifyRes); err != nil || verifyRes["verified"] != true {
		t.Fatalf("expected verify verified=true, got: %s", string(out))
	}

	// 4. Import & Activate
	importCmd := exec.Command("go", "run", ".", "import", "--bundle", bundlePath, "--config", cfgPath)
	if out, err := importCmd.CombinedOutput(); err != nil {
		t.Fatalf("import failed: %v, output: %s", err, string(out))
	}

	activateCmd := exec.Command("go", "run", ".", "activate", "--config", cfgPath, "--generation", "test-run-1")
	if out, err := activateCmd.CombinedOutput(); err != nil {
		t.Fatalf("activate failed: %v, output: %s", err, string(out))
	}

	// 5. Query via --bundle (clean-room direct offline query)
	queryBundleCmd := exec.Command("go", "run", ".", "query", "--config", cfgPath, "--bundle", bundlePath, "--text", "chunk allocation failure")
	out, err = queryBundleCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("query --bundle failed: %v, output: %s", err, string(out))
	}
	var queryRes map[string]interface{}
	if err := json.Unmarshal(out, &queryRes); err != nil {
		t.Fatalf("expected valid JSON from query, got: %s", string(out))
	}
	matches, _ := queryRes["matches"].([]interface{})
	if len(matches) == 0 {
		t.Fatalf("expected at least 1 match from query --bundle, got: %s", string(out))
	}

	// 6. Evaluate via --bundle
	matchedCardID := ""
	if m0, ok := matches[0].(map[string]interface{}); ok {
		matchedCardID, _ = m0["card_id"].(string)
	}

	evalSample := map[string]interface{}{
		"log_text":         "chunk allocation failure",
		"expected_card_id": matchedCardID,
	}
	sampleLine, _ := json.Marshal(evalSample)
	_ = os.WriteFile(evalDatasetPath, append(sampleLine, '\n'), 0644)

	evalCmd := exec.Command("go", "run", ".", "evaluate", "--config", cfgPath, "--bundle", bundlePath, "--dataset", evalDatasetPath)
	out, err = evalCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("evaluate failed: %v, output: %s", err, string(out))
	}
	var evalRes map[string]interface{}
	if err := json.Unmarshal(out, &evalRes); err != nil {
		t.Fatalf("expected valid JSON from evaluate, got: %s", string(out))
	}
	recallAt1, _ := evalRes["recall_at_1"].(float64)
	if recallAt1 != 1.0 {
		t.Errorf("expected recall_at_1 == 1.0, got %v", recallAt1)
	}
}

func TestCLI_IncrementalUpdate(t *testing.T) {
	tmpDir := t.TempDir()
	repoDir := filepath.Join(tmpDir, "repo")
	workspaceDir := filepath.Join(tmpDir, "workspace")
	_ = os.MkdirAll(repoDir, 0755)
	_ = os.MkdirAll(workspaceDir, 0755)

	f1 := filepath.Join(repoDir, "a.go")
	_ = os.WriteFile(f1, []byte("package storage\nimport \"log/slog\"\nfunc A() { slog.Error(\"msg from A\") }\n"), 0644)
	f2 := filepath.Join(repoDir, "b.go")
	_ = os.WriteFile(f2, []byte("package storage\nimport \"log/slog\"\nfunc B() { slog.Error(\"msg from B\") }\n"), 0644)

	cfg := map[string]interface{}{
		"schema_version": "logkb.config/v1",
		"source": map[string]interface{}{
			"repo_path":        repoDir,
			"repo_id":          "test-storage",
			"ref":              "main",
			"languages":        []string{"go"},
			"exclude":          []string{},
			"product_versions": []string{"v1.0.0"},
		},
		"workspace": workspaceDir,
		"analysis": map[string]interface{}{
			"base_url":          "mock://llm",
			"model":             "mock-model",
			"context_window":    32768,
			"max_input_tokens":  8000,
			"max_output_tokens": 4096,
			"temperature":       0.1,
			"timeout_seconds":   30,
			"concurrency":       2,
		},
		"embedding": map[string]interface{}{
			"base_url":   "mock://embed",
			"model":      "mock-embed",
			"dimensions": 64,
			"distance":   "Cosine",
			"batch_size": 16,
		},
		"limits": map[string]interface{}{
			"parse_workers":       2,
			"max_call_depth":      3,
			"max_context_symbols": 5,
			"requests_per_minute": 60,
			"tokens_per_minute":   100000,
			"max_total_tokens":    1000000,
			"max_retries":         2,
		},
		"qdrant": map[string]interface{}{
			"url":   "mock://qdrant",
			"alias": "test_kb",
		},
	}
	cfgData, _ := json.MarshalIndent(cfg, "", "  ")
	cfgPath := filepath.Join(tmpDir, "config.json")
	_ = os.WriteFile(cfgPath, cfgData, 0644)

	// 1. Initial full build run-1
	buildCmd := exec.Command("go", "run", ".", "build", "--config", cfgPath, "--run-id", "run-1")
	out, err := buildCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("initial build failed: %v, output: %s", err, string(out))
	}

	// 2. Modify b.go, keep a.go untouched, add c.py, and verify deleted file cleanup
	_ = os.WriteFile(f2, []byte("package storage\nimport \"log/slog\"\nfunc B() { slog.Error(\"msg from B updated\") }\n"), 0644)

	// 3. Run incremental update run-2 with base-run-id run-1
	updateCmd := exec.Command("go", "run", ".", "update", "--config", cfgPath, "--run-id", "run-2", "--base-run-id", "run-1")
	out, err = updateCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("incremental update failed: %v, output: %s", err, string(out))
	}

	var updateRes map[string]interface{}
	if err := json.Unmarshal(out, &updateRes); err != nil || updateRes["status"] != "succeeded" {
		t.Fatalf("expected update succeeded, got: %s", string(out))
	}
	if succeededCards, ok := updateRes["succeeded_cards"].(float64); !ok || succeededCards != 2 {
		t.Fatalf("expected 2 succeeded cards in run-2, got: %v", updateRes["succeeded_cards"])
	}

	// 4. Delete b.go and update to run-3, then export full bundle and verify only a.go card remains
	_ = os.Remove(f2)
	updateCmd3 := exec.Command("go", "run", ".", "update", "--config", cfgPath, "--run-id", "run-3", "--base-run-id", "run-2")
	out, err = updateCmd3.CombinedOutput()
	if err != nil {
		t.Fatalf("incremental update run-3 failed: %v, output: %s", err, string(out))
	}
	var updateRes3 map[string]interface{}
	if err := json.Unmarshal(out, &updateRes3); err != nil || updateRes3["status"] != "succeeded" {
		t.Fatalf("expected run-3 update succeeded, got: %s", string(out))
	}
	if succeededCards, ok := updateRes3["succeeded_cards"].(float64); !ok || succeededCards != 1 {
		t.Fatalf("expected 1 succeeded card in run-3 after deleting b.go, got: %v", updateRes3["succeeded_cards"])
	}

	bundleOut := filepath.Join(tmpDir, "run3.bundle.tar.gz")
	exportCmd := exec.Command("go", "run", ".", "export", "--workspace", workspaceDir, "--run-id", "run-3", "--output", bundleOut)
	if expOut, err := exportCmd.CombinedOutput(); err != nil {
		t.Fatalf("export run-3 failed: %v, output: %s", err, string(expOut))
	}
	verifyCmd := exec.Command("go", "run", ".", "verify", "--bundle", bundleOut, "--json")
	verOut, err := verifyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("verify run-3 bundle failed: %v, output: %s", err, string(verOut))
	}
	var verRes map[string]interface{}
	if err := json.Unmarshal(verOut, &verRes); err != nil || verRes["verified"] != true {
		t.Fatalf("expected verified=true, got: %s", string(verOut))
	}
	if cardCnt, ok := verRes["card_count"].(float64); !ok || cardCnt != 1 {
		t.Fatalf("expected 1 card in re-packed run-3 bundle, got: %v", verRes["card_count"])
	}
}

type failingBuildEmbedClient struct{}

func (f *failingBuildEmbedClient) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	return nil, errors.New("mock embedding outage")
}

func (f *failingBuildEmbedClient) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	return nil, errors.New("mock embedding outage")
}

func (f *failingBuildEmbedClient) Dimensions() int { return 64 }

func TestBuild_EmbeddingFailureDoesNotProduceFakeSuccess(t *testing.T) {
	tmpDir := t.TempDir()
	repoDir := filepath.Join(tmpDir, "repo")
	workspaceDir := filepath.Join(tmpDir, "workspace")
	_ = os.MkdirAll(repoDir, 0755)
	_ = os.MkdirAll(workspaceDir, 0755)

	goCode := `package storage
import "log/slog"
func WriteBlock() {
	slog.Error("block write failed")
}
`
	_ = os.WriteFile(filepath.Join(repoDir, "block.go"), []byte(goCode), 0644)

	cfg := &config.Config{
		SchemaVersion: "logkb.config/v1",
		Source: config.SourceConfig{
			RepoPath:        repoDir,
			RepoID:          "test-storage",
			Ref:             "main",
			Languages:       []string{"go"},
			ProductVersions: []string{"v1.0.0"},
		},
		Workspace: workspaceDir,
		Analysis: config.AnalysisConfig{
			BaseURL: "mock://llm",
			Model:   "mock-model",
		},
		Embedding: config.EmbeddingConfig{
			BaseURL:    "mock://embed",
			Model:      "mock-embed",
			Dimensions: 64,
			Distance:   "Cosine",
		},
		Limits: config.LimitsConfig{
			MaxTotalTokens: 100000,
		},
	}

	out, err := runBuildWithClients(context.Background(), cfg, "", "run-emb-fail", &llm.MockClient{}, &failingBuildEmbedClient{})
	if err != nil {
		t.Fatalf("runBuildWithClients returned unexpected error: %v", err)
	}

	if out["status"] != "failed" {
		t.Errorf("expected status 'failed' when all embeddings fail, got %v", out["status"])
	}
	if out["succeeded_cards"] != 0 {
		t.Errorf("expected 0 succeeded_cards, got %v", out["succeeded_cards"])
	}
	if out["failed_cards"] != 1 {
		t.Errorf("expected 1 failed_cards, got %v", out["failed_cards"])
	}

	st, err := state.OpenStore(workspaceDir, "run-emb-fail")
	if err != nil {
		t.Fatalf("failed to reopen store: %v", err)
	}
	tasks := st.Tasks()
	if len(tasks) != 1 {
		t.Fatalf("expected 1 task in state store, got %d", len(tasks))
	}
	for _, tk := range tasks {
		if tk.Status != state.StatusFailed {
			t.Errorf("expected task status failed, got %s", tk.Status)
		}
		if len(tk.Vectors) != 0 {
			t.Errorf("expected no fake vectors persisted on embedding failure")
		}
	}
}

type capturePromptMockLLM struct {
	mu      sync.Mutex
	prompts []string
}

func (m *capturePromptMockLLM) AnalyzeLogSite(ctx context.Context, systemPrompt, userContext string) (*llm.AnalysisResponse, *llm.UsageInfo, error) {
	m.mu.Lock()
	m.prompts = append(m.prompts, systemPrompt)
	m.mu.Unlock()

	var bundle struct {
		Evidence []struct {
			EvidenceID string `json:"evidence_id"`
		} `json:"evidence"`
	}
	_ = json.Unmarshal([]byte(userContext), &bundle)
	var evIDs []string
	if len(bundle.Evidence) > 0 {
		evIDs = []string{bundle.Evidence[0].EvidenceID}
	}
	return &llm.AnalysisResponse{
		DirectTrigger: card.DirectTrigger{Text: "triggered by err != nil", EvidenceIDs: evIDs},
		CandidateCauses: []card.CandidateCause{
			{CauseID: "cause-1", Description: "peer unreachable", EvidenceLevel: "source_supported", EvidenceIDs: evIDs},
		},
		RecoverySignals: []string{"replica sync resumed"},
		Limitations:     []string{"peer timeout threshold is dynamic"},
	}, &llm.UsageInfo{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150}, nil
}

func TestRunBuild_EmbeddedPromptRecoverySignalsAndConcurrency(t *testing.T) {
	tmpDir := t.TempDir()
	repoDir := filepath.Join(tmpDir, "repo")
	workspaceDir := filepath.Join(tmpDir, "workspace")
	_ = os.MkdirAll(repoDir, 0755)
	_ = os.MkdirAll(workspaceDir, 0755)

	goCode := `package storage
import "log/slog"
func Op1() { slog.Error("op1 failed") }
func Op2() { slog.Error("op2 failed") }
func Op3() { slog.Error("op3 failed") }
`
	if err := os.WriteFile(filepath.Join(repoDir, "ops.go"), []byte(goCode), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		SchemaVersion: "logkb.config/v1",
		Source: config.SourceConfig{
			RepoPath:        repoDir,
			RepoID:          "test-repo",
			Ref:             "main",
			Languages:       []string{"go"},
			ProductVersions: []string{"1.0.0"},
		},
		Workspace: workspaceDir,
		Analysis: config.AnalysisConfig{
			BaseURL:     "mock://llm",
			Model:       "gpt-4o",
			Revision:    "2026-01",
			Concurrency: 3,
		},
		Embedding: config.EmbeddingConfig{
			BaseURL:    "mock://embed",
			Model:      "bge-m3",
			Revision:   "v1",
			Dimensions: 16,
			Distance:   "Cosine",
		},
		Limits: config.LimitsConfig{MaxTotalTokens: 100000},
	}

	llmSpy := &capturePromptMockLLM{}
	embMock := &embedding.MockClient{Dim: 16}
	out, err := runBuildWithClients(context.Background(), cfg, filepath.Join(tmpDir, "isolated.json"), "run-conc", llmSpy, embMock)
	if err != nil {
		t.Fatalf("runBuildWithClients failed: %v", err)
	}
	if out["succeeded_cards"] != 3 {
		t.Fatalf("expected 3 succeeded cards, got %v", out["succeeded_cards"])
	}
	for _, p := range llmSpy.prompts {
		if !strings.Contains(p, "OUTPUT SPECIFICATION") {
			t.Fatalf("expected compiled-in embedded prompt with OUTPUT SPECIFICATION, got: %q", p)
		}
	}

	st, err := state.OpenStore(workspaceDir, "run-conc")
	if err != nil {
		t.Fatal(err)
	}
	meta := st.GetMetadata()
	if meta == nil || meta.EmbeddingProfileFingerprint == "" || meta.EmbeddingProfileFingerprint == "p-v1" {
		t.Errorf("expected computed embedding profile fingerprint, got %+v", meta)
	}
	for _, tk := range st.Tasks() {
		if tk.Card == nil {
			t.Fatalf("expected card on task %s", tk.SiteKey)
		}
		if len(tk.Card.RecoverySignals) != 1 || tk.Card.RecoverySignals[0] != "replica sync resumed" {
			t.Errorf("expected recovery_signals preserved, got %+v", tk.Card.RecoverySignals)
		}
		if len(tk.Card.Limitations) != 1 || tk.Card.Limitations[0] != "peer timeout threshold is dynamic" {
			t.Errorf("expected limitations preserved, got %+v", tk.Card.Limitations)
		}
		if tk.Card.Provenance.AnalysisProfileFingerprint == "p-v1" {
			t.Errorf("expected computed analysis profile fingerprint, got p-v1")
		}
	}
}

type spyBatchQdrantClient struct {
	batchSizes []int
}

func (s *spyBatchQdrantClient) CreateStagingCollection(ctx context.Context, collectionName string, dim int, distance string) error {
	return nil
}
func (s *spyBatchQdrantClient) CreatePayloadIndexes(ctx context.Context, collectionName string) error {
	return nil
}
func (s *spyBatchQdrantClient) UpsertBatch(ctx context.Context, collectionName string, points []qdrant.PointRecord) error {
	s.batchSizes = append(s.batchSizes, len(points))
	return nil
}
func (s *spyBatchQdrantClient) ActivateAlias(ctx context.Context, aliasName, targetCollection string) (string, error) {
	return "", nil
}
func (s *spyBatchQdrantClient) QueryVectors(ctx context.Context, collectionName, vectorName string, vector []float32, topK int) ([]qdrant.ScoredPoint, error) {
	return nil, nil
}

func TestImportBundleStream_BatchedUpsertAndLocalStore(t *testing.T) {
	tmpDir := t.TempDir()
	bundlePath := filepath.Join(tmpDir, "batch.tar.gz")
	localStorePath := filepath.Join(tmpDir, "qdrant_store", "kb_staging_gen-batch.json")

	manifest := &bundle.Manifest{
		FormatVersion:               bundle.BundleFormatVersion,
		SchemaVersion:               card.CardSchemaVersion,
		ToolVersion:                 ToolVersion,
		GenerationID:                "gen-batch",
		CreatedAt:                   time.Now().UTC().Format(time.RFC3339),
		Sources:                     []bundle.SourceRef{{RepoID: "repo", Commit: "abc"}},
		EmbeddingProfileFingerprint: "e-batch",
		NormalizationVersion:        "1.0.0",
		VectorNames:                 []string{"log_dense", "cause_dense"},
		Dimensions:                  4,
		Distance:                    "Cosine",
		PayloadProjectionVersion:    "1.0.0",
		RequiredCapabilities:        []string{},
		Files:                       []bundle.BundleFile{},
	}

	const total = 450
	if err := bundle.CreateBundleStream(bundlePath, manifest, func(emit func(card.KnowledgeCard, bundle.VectorPoint) error) error {
		for i := 0; i < total; i++ {
			c := card.KnowledgeCard{
				SchemaVersion: card.CardSchemaVersion,
				CardID:        fmt.Sprintf("card-%04d", i),
				RepoID:        "repo",
				SourceCommit:  "abc",
				Symbol:        "Write",
				Log:           card.LogInfo{RawFormat: fmt.Sprintf("err %d", i), Level: "ERROR"},
			}
			pt := bundle.VectorPoint{
				PointID: fmt.Sprintf("%08x-0000-0000-0000-000000000000", i+1),
				CardID:  c.CardID,
				Vectors: map[string][]float32{
					"log_dense":   {0.1, 0.2, 0.3, 0.4},
					"cause_dense": {0.4, 0.3, 0.2, 0.1},
				},
			}
			if err := emit(c, pt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("CreateBundleStream failed: %v", err)
	}

	spy := &spyBatchQdrantClient{}
	cardCnt, ptCnt, err := importBundleStream(context.Background(), bundlePath, manifest, "kb_staging_gen-batch", localStorePath, spy)
	if err != nil {
		t.Fatalf("importBundleStream failed: %v", err)
	}
	if cardCnt != total || ptCnt != total {
		t.Fatalf("expected %d cards/points, got %d/%d", total, cardCnt, ptCnt)
	}
	if len(spy.batchSizes) != 3 || spy.batchSizes[0] != 200 || spy.batchSizes[1] != 200 || spy.batchSizes[2] != 50 {
		t.Fatalf("expected UpsertBatch sizes [200 200 50], got %v", spy.batchSizes)
	}

	localBytes, err := os.ReadFile(localStorePath)
	if err != nil {
		t.Fatalf("failed to read local store JSON: %v", err)
	}
	var records []qdrant.PointRecord
	if err := json.Unmarshal(localBytes, &records); err != nil {
		t.Fatalf("expected valid JSON array in local store: %v", err)
	}
	if len(records) != total {
		t.Fatalf("expected %d records in local store, got %d", total, len(records))
	}
}

func TestCLI_InPlaceIncrementalUpdate(t *testing.T) {
	tmpDir := t.TempDir()
	repoDir := filepath.Join(tmpDir, "repo")
	workspaceDir := filepath.Join(tmpDir, "workspace")
	_ = os.MkdirAll(repoDir, 0755)
	_ = os.MkdirAll(workspaceDir, 0755)

	f1 := filepath.Join(repoDir, "a.go")
	_ = os.WriteFile(f1, []byte("package storage\nimport \"log/slog\"\nfunc A() { slog.Error(\"msg A\") }\n"), 0644)

	cfg := map[string]interface{}{
		"schema_version": "logkb.config/v1",
		"source": map[string]interface{}{
			"repo_path":        repoDir,
			"repo_id":          "test-storage",
			"ref":              "main",
			"languages":        []string{"go"},
			"exclude":          []string{},
			"product_versions": []string{"v1.0.0"},
		},
		"workspace": workspaceDir,
		"analysis": map[string]interface{}{
			"base_url": "mock://llm",
			"model":    "mock-model",
		},
		"embedding": map[string]interface{}{
			"base_url":   "mock://embed",
			"model":      "mock-embed",
			"dimensions": 32,
			"distance":   "Cosine",
		},
		"limits": map[string]interface{}{
			"parse_workers":       1,
			"max_call_depth":      1,
			"max_context_symbols": 5,
			"requests_per_minute": 60,
			"tokens_per_minute":   100000,
			"max_total_tokens":    100000,
			"max_retries":         1,
		},
		"qdrant": map[string]interface{}{
			"url":   "mock://qdrant",
			"alias": "test_kb",
		},
	}
	cfgData, _ := json.MarshalIndent(cfg, "", "  ")
	cfgPath := filepath.Join(tmpDir, "config.json")
	_ = os.WriteFile(cfgPath, cfgData, 0644)

	if out, err := exec.Command("go", "run", ".", "build", "--config", cfgPath, "--run-id", "same-run").CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v, output: %s", err, string(out))
	}

	// Update in-place using same run-id and verify status counts remain accurate (no duplication)
	_ = os.WriteFile(filepath.Join(repoDir, "b.go"), []byte("package storage\nimport \"log/slog\"\nfunc B() { slog.Error(\"msg B\") }\n"), 0644)
	out, err := exec.Command("go", "run", ".", "update", "--config", cfgPath, "--run-id", "same-run", "--base-run-id", "same-run").CombinedOutput()
	if err != nil {
		t.Fatalf("in-place update failed: %v, output: %s", err, string(out))
	}
	var res map[string]interface{}
	if err := json.Unmarshal(out, &res); err != nil || res["succeeded_cards"] != float64(2) {
		t.Fatalf("expected 2 succeeded_cards after in-place update, got: %s", string(out))
	}

	statusOut, err := exec.Command("go", "run", ".", "status", "--workspace", workspaceDir, "--run-id", "same-run", "--json").CombinedOutput()
	if err != nil {
		t.Fatalf("status failed: %v, output: %s", err, string(statusOut))
	}
	var stRes map[string]interface{}
	if err := json.Unmarshal(statusOut, &stRes); err != nil || stRes["total"] != float64(2) || stRes["succeeded"] != float64(2) {
		t.Fatalf("expected total=2, succeeded=2 from status, got: %s", string(statusOut))
	}
}
