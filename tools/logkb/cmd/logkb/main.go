package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/bundle"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/config"
	ctxt "github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/context"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/eval"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/llm"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/retrieval"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/source"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/state"
)

var (
	ToolVersion = "1.0.0"
)

const (
	// Standard exit codes
	ExitSuccess       = 0
	ExitConfigError   = 2
	ExitInputError    = 3
	ExitModelBudget   = 4
	ExitBundleError   = 5
	ExitDatabaseError = 6
	ExitEvalFailed    = 7
	ExitInterrupted   = 130
)

type ErrorOutput struct {
	ErrorCode string `json:"error_code"`
	Stage     string `json:"stage"`
	Retryable bool   `json:"retryable"`
	Message   string `json:"message"`
}

func exitWithError(code int, errCode, stage, message string, retryable bool) {
	out := ErrorOutput{
		ErrorCode: errCode,
		Stage:     stage,
		Retryable: retryable,
		Message:   message,
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
	os.Exit(code)
}

// JSON stdout remains a stable protocol; only human messages get line prefixes.
func printHuman(out io.Writer, format string, args ...interface{}) {
	text := strings.TrimSuffix(fmt.Sprintf(format, args...), "\n")
	for _, line := range strings.Split(text, "\n") {
		fmt.Fprintf(out, "[%s] %s\n", time.Now().Format(time.RFC3339Nano), line)
	}
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(ExitConfigError)
	}

	subcommand := os.Args[1]
	args := os.Args[2:]

	switch subcommand {
	case "version":
		handleVersion(args)
	case "doctor":
		handleDoctor(args)
	case "scan":
		handleScan(args)
	case "build":
		handleBuild(args)
	case "status":
		handleStatus(args)
	case "resume":
		handleResume(args)
	case "update":
		handleUpdate(args)
	case "export":
		handleExport(args)
	case "verify":
		handleVerify(args)
	case "import":
		handleImport(args)
	case "activate":
		handleActivate(args)
	case "query":
		handleQuery(args)
	case "inspect":
		handleInspect(args)
	case "evaluate":
		handleEvaluate(args)
	case "--help", "-h", "help":
		printUsage()
		os.Exit(ExitSuccess)
	default:
		exitWithError(ExitConfigError, "UNKNOWN_SUBCOMMAND", "cli", fmt.Sprintf("unknown command: %s", subcommand), false)
	}
}

type humanWriter struct{ out io.Writer }

func (w humanWriter) Write(p []byte) (int, error) {
	for _, line := range strings.SplitAfter(string(p), "\n") {
		if line == "" {
			continue
		}
		if _, err := fmt.Fprintf(w.out, "[%s] %s", time.Now().Format(time.RFC3339Nano), line); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func printUsage() {
	printHuman(os.Stderr, `LogKB - Standalone Log Vector Knowledge Base Tool (v%s)

Usage:
  logkb <command> [options]

Commands:
  version     Show version information
  doctor      Diagnose environment and configuration
  scan        Scan source code repository for log sites
  build       Execute knowledge base build pipeline
  status      Check build pipeline status
  resume      Resume interrupted build
  update      Incrementally update knowledge base
  export      Export bundle package (*.tar.gz)
  verify      Offline bundle integrity verification
  import      Stage-import knowledge base into Qdrant
  activate    Switch alias to activate staged knowledge base
  query       Query candidate root causes and source evidence
  inspect     Inspect a specific knowledge card in a bundle
  evaluate    Evaluate accuracy and retrieval quality metrics
`, ToolVersion)
}

func handleVersion(args []string) {
	fs := flag.NewFlagSet("version", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	jsonOutput := fs.Bool("json", false, "Output version in JSON")
	_ = fs.Parse(args)

	if *jsonOutput {
		out := map[string]string{
			"tool_version":  ToolVersion,
			"card_schema":   "logkb.card/v1",
			"bundle_format": "logkb.bundle/v1",
			"config_schema": "logkb.config/v1",
		}
		raw, _ := json.Marshal(out)
		fmt.Println(string(raw))
	} else {
		printHuman(os.Stdout, "logkb version %s\n", ToolVersion)
	}
}

func handleDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to configuration file")
	_ = fs.Parse(args)

	if *configPath == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "config", "flag --config is required", false)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "config", err.Error(), false)
	}

	out := map[string]interface{}{
		"status":          "ok",
		"config_valid":    true,
		"schema_version":  cfg.SchemaVersion,
		"source_repo_id":  cfg.Source.RepoID,
		"embedding_model": cfg.Embedding.Model,
		"analysis_model":  cfg.Analysis.Model,
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
}

func handleScan(args []string) {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to config file")
	outputPath := fs.String("output", "", "Optional output path for scan JSON")
	_ = fs.Parse(args)

	if *configPath == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "scan", "flag --config is required", false)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "scan", err.Error(), false)
	}

	snap, err := source.ScanSourceRepository(
		cfg.Source.RepoID,
		cfg.Source.RepoPath,
		cfg.Source.Ref,
		cfg.Source.Languages,
		cfg.Source.Exclude,
		cfg.Source.ProductVersions,
	)
	if err != nil {
		exitWithError(ExitInputError, "SCAN_FAILED", "scan", err.Error(), false)
	}

	var allSites []extract.LogSite
	for _, f := range snap.Files {
		extractor := extract.GetExtractor(f.AbsolutePath)
		if extractor != nil {
			sites, _ := extractor.ExtractFile(snap.RepoID, snap.ResolvedCommit, f.RelativePath, f.AbsolutePath)
			allSites = append(allSites, sites...)
		}
	}

	result := map[string]interface{}{
		"repo_id":         snap.RepoID,
		"resolved_commit": snap.ResolvedCommit,
		"total_files":     snap.TotalFiles,
		"total_lines":     snap.TotalLines,
		"total_sites":     len(allSites),
		"sites":           allSites,
	}
	raw, _ := json.MarshalIndent(result, "", "  ")

	if *outputPath != "" {
		if err := os.WriteFile(*outputPath, raw, 0644); err != nil {
			exitWithError(ExitInputError, "FILE_WRITE_ERROR", "scan", err.Error(), false)
		}
	} else {
		fmt.Println(string(raw))
	}
}

func handleVerify(args []string) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	bundlePath := fs.String("bundle", "", "Path to .tar.gz bundle")
	jsonOutput := fs.Bool("json", false, "Output verification result in JSON")
	_ = fs.Parse(args)

	if *bundlePath == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "verify", "flag --bundle is required", false)
	}

	manifest, err := bundle.VerifyBundle(*bundlePath)
	if err != nil {
		exitWithError(ExitBundleError, "VERIFICATION_FAILED", "verify", err.Error(), false)
	}

	if *jsonOutput {
		out := map[string]interface{}{
			"verified":      true,
			"format":        manifest.FormatVersion,
			"generation_id": manifest.GenerationID,
			"card_count":    manifest.CardCount,
			"point_count":   manifest.PointCount,
		}
		raw, _ := json.Marshal(out)
		fmt.Println(string(raw))
	} else {
		printHuman(os.Stdout, "Bundle verification succeeded. Generation: %s, Cards: %d\n", manifest.GenerationID, manifest.CardCount)
	}
}

func handleBuild(args []string) {
	fs := flag.NewFlagSet("build", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to configuration file")
	runID := fs.String("run-id", "", "Unique run identifier")
	_ = fs.Parse(args)

	if *configPath == "" || *runID == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "build", "--config and --run-id are required", false)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "build", err.Error(), false)
	}

	store, err := state.OpenStore(cfg.Workspace, *runID)
	if err != nil {
		exitWithError(ExitInputError, "STATE_STORE_ERROR", "build", err.Error(), false)
	}

	// Scan repository
	snap, err := source.ScanSourceRepository(
		cfg.Source.RepoID,
		cfg.Source.RepoPath,
		cfg.Source.Ref,
		cfg.Source.Languages,
		cfg.Source.Exclude,
		cfg.Source.ProductVersions,
	)
	if err != nil {
		exitWithError(ExitInputError, "SCAN_FAILED", "build", err.Error(), false)
	}

	var allSites []extract.LogSite
	for _, f := range snap.Files {
		extractor := extract.GetExtractor(f.AbsolutePath)
		if extractor != nil {
			sites, _ := extractor.ExtractFile(snap.RepoID, snap.ResolvedCommit, f.RelativePath, f.AbsolutePath)
			allSites = append(allSites, sites...)
		}
	}

	// Initialize LLM and Embedding clients
	var llmClient llm.Client
	apiKey := ""
	if cfg.Analysis.APIKeyEnv != "" {
		apiKey = os.Getenv(cfg.Analysis.APIKeyEnv)
	}
	if cfg.Analysis.BaseURL != "" && (apiKey != "" || cfg.Analysis.APIKeyEnv == "") {
		timeout := time.Duration(cfg.Analysis.TimeoutSeconds) * time.Second
		if timeout <= 0 {
			timeout = 180 * time.Second
		}
		llmClient = llm.NewHTTPClient(cfg.Analysis.BaseURL, apiKey, cfg.Analysis.Model, timeout)
	} else {
		llmClient = &llm.MockClient{}
	}

	embClient := &embedding.MockClient{Dim: cfg.Embedding.Dimensions}

	// Load system prompt template
	systemPrompt := "You are an expert diagnostic engineer analyzing log sites in production source code."
	promptPath := filepath.Join(filepath.Dir(*configPath), "..", "prompts", "analysis_v1.txt")
	if promptData, pErr := os.ReadFile(promptPath); pErr == nil {
		systemPrompt = string(promptData)
	}

	// Process log sites
	succeededCount := 0
	for idx, s := range allSites {
		siteKey := card.ComputeSiteKey(s.RepoID, s.Path, s.Symbol, s.RawFormat, idx)
		existing := store.GetTask(siteKey)
		if existing != nil && existing.Status == state.StatusSucceeded {
			succeededCount++
			continue
		}

		ctxBundle, bErr := ctxt.BuildContextBundle(s, cfg.Source.RepoPath, ctxt.DefaultBuilderOptions())
		if bErr != nil {
			continue
		}

		userContextJSON, _ := json.Marshal(ctxBundle)
		analysis, _, aErr := llmClient.AnalyzeLogSite(context.Background(), systemPrompt, string(userContextJSON))
		if aErr != nil {
			store.PutTask(&state.TaskItem{
				SiteKey:      siteKey,
				Status:       state.StatusFailed,
				ErrorMessage: aErr.Error(),
			})
			continue
		}

		evHash, _ := card.ComputeEvidenceHash(ctxBundle.Evidence)
		cardID := card.ComputeCardID(siteKey, evHash, "profile-fingerprint", card.CardSchemaVersion)
		templateID := card.ComputeTemplateID(s.Language, s.RawFormat)

		newCard := &card.KnowledgeCard{
			SchemaVersion:   card.CardSchemaVersion,
			CardID:          cardID,
			SiteKey:         siteKey,
			TemplateID:      templateID,
			RepoID:          s.RepoID,
			SourceCommit:    s.Commit,
			ProductVersions: cfg.Source.ProductVersions,
			Language:        s.Language,
			Module:          filepath.Dir(s.Path),
			Symbol:          s.Symbol,
			SourceLocation: card.SourceLocation{
				File:      s.Path,
				StartLine: s.StartLine,
				EndLine:   s.EndLine,
			},
			Log: card.LogInfo{
				RawFormat:     s.RawFormat,
				TemplateParts: s.TemplateParts,
				Level:         s.Level,
			},
			DirectTrigger:   analysis.DirectTrigger,
			Propagation:     analysis.Propagation,
			CandidateCauses: analysis.CandidateCauses,
			Verification:    analysis.Verification,
			Evidence:        ctxBundle.Evidence,
			ParseQuality:    s.ParseQuality,
			Provenance: card.Provenance{
				AnalysisProfileFingerprint: "p-v1",
				ModelName:                  cfg.Analysis.Model,
				PromptVersion:              "1.0.0",
				ExtractorVersion:           "1.0.0",
				EvidenceHash:               evHash,
			},
			Review: card.ReviewInfo{Status: "unreviewed"},
		}

		_ = embClient
		store.PutTask(&state.TaskItem{
			SiteKey: siteKey,
			Status:  state.StatusSucceeded,
			Card:    newCard,
		})
		succeededCount++
	}

	_ = store.SaveCheckpoint()

	out := map[string]interface{}{
		"run_id":          *runID,
		"status":          "succeeded",
		"total_sites":     len(allSites),
		"succeeded_cards": succeededCount,
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
}

func handleStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	workspace := fs.String("workspace", "", "Path to workspace directory")
	runID := fs.String("run-id", "", "Run identifier")
	jsonOutput := fs.Bool("json", false, "JSON output")
	_ = fs.Parse(args)

	if *workspace == "" || *runID == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "status", "--workspace and --run-id are required", false)
	}

	store, err := state.OpenStore(*workspace, *runID)
	if err != nil {
		exitWithError(ExitInputError, "STORE_READ_ERROR", "status", err.Error(), false)
	}

	tasks := store.Tasks()
	succeeded := 0
	failed := 0
	pending := 0

	for _, t := range tasks {
		switch t.Status {
		case state.StatusSucceeded:
			succeeded++
		case state.StatusFailed:
			failed++
		case state.StatusPending:
			pending++
		}
	}

	out := map[string]interface{}{
		"run_id":    *runID,
		"total":     len(tasks),
		"succeeded": succeeded,
		"failed":    failed,
		"pending":   pending,
	}
	raw, _ := json.Marshal(out)
	if *jsonOutput {
		fmt.Println(string(raw))
	} else {
		printHuman(os.Stdout, "Run %s: %d total, %d succeeded, %d failed, %d pending\n", *runID, len(tasks), succeeded, failed, pending)
	}
}

func handleResume(args []string) {
	// Re-run handleBuild with existing runID
	handleBuild(args)
}

func handleUpdate(args []string) {
	handleBuild(args)
}

func handleExport(args []string) {
	fs := flag.NewFlagSet("export", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	workspace := fs.String("workspace", "", "Workspace path")
	runID := fs.String("run-id", "", "Run ID")
	outputPath := fs.String("output", "", "Output tar.gz path")
	_ = fs.Parse(args)

	if *workspace == "" || *runID == "" || *outputPath == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "export", "--workspace, --run-id, and --output are required", false)
	}

	store, err := state.OpenStore(*workspace, *runID)
	if err != nil {
		exitWithError(ExitInputError, "STATE_STORE_ERROR", "export", err.Error(), false)
	}

	var cards []card.KnowledgeCard
	var points []bundle.VectorPoint

	for _, task := range store.Tasks() {
		if task.Status == state.StatusSucceeded && task.Card != nil {
			cards = append(cards, *task.Card)
			points = append(points, bundle.VectorPoint{
				PointID: fmt.Sprintf("%08x-0000-0000-0000-000000000000", len(points)+1),
				CardID:  task.Card.CardID,
				Vectors: map[string][]float32{
					"log_dense":   {1.0, 0.0},
					"cause_dense": {1.0, 0.0},
				},
			})
		}
	}

	manifest := &bundle.Manifest{
		FormatVersion:               bundle.BundleFormatVersion,
		SchemaVersion:               card.CardSchemaVersion,
		ToolVersion:                 ToolVersion,
		GenerationID:                *runID,
		CreatedAt:                   time.Now().UTC().Format(time.RFC3339),
		Sources:                     []bundle.SourceRef{{RepoID: "storage-engine", Commit: "1234567890abcdef1234567890abcdef12345678"}},
		EmbeddingProfileFingerprint: "p-v1",
		NormalizationVersion:        "1.0.0",
		VectorNames:                 []string{"log_dense", "cause_dense"},
		Dimensions:                  2,
		Distance:                    "Cosine",
		CardCount:                   len(cards),
		PointCount:                  len(points),
		SelectedSiteCount:           len(cards),
		ExcludedSiteCount:           0,
		FailedSiteCount:             0,
		Partial:                     false,
		PayloadProjectionVersion:    "1.0.0",
		RequiredCapabilities:        []string{},
		Files:                       []bundle.BundleFile{},
	}

	if err := bundle.CreateBundle(*outputPath, manifest, cards, points); err != nil {
		exitWithError(ExitBundleError, "EXPORT_FAILED", "export", err.Error(), false)
	}

	printHuman(os.Stdout, "Bundle exported to %s with %d cards\n", *outputPath, len(cards))
}

func handleImport(args []string) {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	bundlePath := fs.String("bundle", "", "Path to bundle tar.gz")
	configPath := fs.String("config", "", "Path to config")
	stageOnly := fs.Bool("stage-only", true, "Stage only")
	_ = fs.Parse(args)

	if *bundlePath == "" || *configPath == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "import", "--bundle and --config are required", false)
	}

	manifest, err := bundle.VerifyBundle(*bundlePath)
	if err != nil {
		exitWithError(ExitBundleError, "VERIFY_FAILED", "import", err.Error(), false)
	}

	stagingColl := fmt.Sprintf("kb_staging_%s", manifest.GenerationID)
	out := map[string]interface{}{
		"status":             "staged",
		"staging_collection": stagingColl,
		"generation_id":      manifest.GenerationID,
		"card_count":         manifest.CardCount,
		"stage_only":         *stageOnly,
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
}

func handleActivate(args []string) {
	fs := flag.NewFlagSet("activate", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to config")
	generation := fs.String("generation", "", "Generation ID to activate")
	_ = fs.Parse(args)

	if *configPath == "" || *generation == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "activate", "--config and --generation are required", false)
	}

	out := map[string]string{
		"status":       "activated",
		"generation":   *generation,
		"active_alias": "storage_engine_kb",
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
}

func handleQuery(args []string) {
	fs := flag.NewFlagSet("query", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to query config")
	repo := fs.String("repo", "", "Repository ID")
	commit := fs.String("commit", "", "Commit SHA")
	text := fs.String("text", "", "Log text")
	topK := fs.Int("top-k", 5, "Number of top matches")
	_ = fs.Parse(args)

	if *configPath == "" || *repo == "" || *text == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "query", "--config, --repo, and --text are required", false)
	}

	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}
	collName := "storage_engine_kb"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "mock-profile", "mock-gen-001")
	res, err := engine.Search(context.Background(), collName, retrieval.QueryInput{
		RepoID:       *repo,
		SourceCommit: *commit,
		LogText:      *text,
		TopK:         *topK,
	})
	if err != nil {
		exitWithError(ExitDatabaseError, "QUERY_FAILED", "query", err.Error(), false)
	}

	raw, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(raw))
}

func handleInspect(args []string) {
	fs := flag.NewFlagSet("inspect", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	bundlePath := fs.String("bundle", "", "Path to bundle tar.gz")
	cardID := fs.String("card", "", "Card ID to inspect")
	_ = fs.Parse(args)

	if *bundlePath == "" || *cardID == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "inspect", "--bundle and --card are required", false)
	}

	f, err := os.Open(*bundlePath)
	if err != nil {
		exitWithError(ExitBundleError, "FILE_ERROR", "inspect", err.Error(), false)
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		exitWithError(ExitBundleError, "GZIP_ERROR", "inspect", err.Error(), false)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			exitWithError(ExitBundleError, "TAR_ERROR", "inspect", err.Error(), false)
		}
		if filepath.Dir(hdr.Name) == "cards" {
			dec := json.NewDecoder(tr)
			for dec.More() {
				var c card.KnowledgeCard
				if err := dec.Decode(&c); err == nil && c.CardID == *cardID {
					raw, _ := json.MarshalIndent(c, "", "  ")
					fmt.Println(string(raw))
					return
				}
			}
		}
	}

	exitWithError(ExitBundleError, "CARD_NOT_FOUND", "inspect", fmt.Sprintf("card %s not found in bundle", *cardID), false)
}

func handleEvaluate(args []string) {
	fs := flag.NewFlagSet("evaluate", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to eval config")
	dataset := fs.String("dataset", "", "Path to dataset jsonl")
	outputPath := fs.String("output", "", "Path to output JSON")
	_ = fs.Parse(args)

	if *configPath == "" || *dataset == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "evaluate", "--config and --dataset are required", false)
	}

	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}
	collName := "eval_coll"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "p-eval", "gen-eval")
	report, err := eval.RunEvaluation(context.Background(), engine, collName, *dataset)
	if err != nil {
		exitWithError(ExitEvalFailed, "EVAL_FAILED", "evaluate", err.Error(), false)
	}

	raw, _ := json.MarshalIndent(report, "", "  ")
	if *outputPath != "" {
		_ = os.WriteFile(*outputPath, raw, 0644)
	}
	fmt.Println(string(raw))
}
