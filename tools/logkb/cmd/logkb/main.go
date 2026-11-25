package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/bundle"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/config"
	ctxt "github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/context"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/eval"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/llm"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/pipeline"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/retrieval"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/source"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/state"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/prompts"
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

func computeAnalysisProfileFingerprint(cfg *config.Config, promptVersion string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s", cfg.Analysis.Model, cfg.Analysis.Revision, promptVersion)))
	return "a-" + hex.EncodeToString(h[:6])
}

func computeEmbeddingProfileFingerprint(cfg *config.Config) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d|%s|%s|%s",
		cfg.Embedding.Model, cfg.Embedding.Revision, cfg.Embedding.Dimensions,
		cfg.Embedding.Distance, cfg.Embedding.DocumentPrefix, cfg.Embedding.QueryPrefix)))
	return "e-" + hex.EncodeToString(h[:6])
}

func probeHTTPReachable(rawURL string) (bool, string) {
	if rawURL == "" || !strings.HasPrefix(rawURL, "http") {
		return false, "not an http(s) URL"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(strings.TrimRight(rawURL, "/") + "/health")
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	return resp.StatusCode < 500, fmt.Sprintf("HTTP %d", resp.StatusCode)
}

func compileRuleSet(cfg *config.Config) (*extract.CompiledRuleSet, error) {
	if len(cfg.Source.LogRules) == 0 && cfg.Source.LogRuleMode == "" {
		return nil, nil
	}
	return extract.CompileRules(cfg.Source.LogRuleMode, cfg.Source.LogRules)
}

func extractSnapshotSites(snap *source.Snapshot, cfg *config.Config) ([]extract.LogSite, error) {
	ruleSet, err := compileRuleSet(cfg)
	if err != nil {
		return nil, err
	}
	macroReg := extract.NewMacroRegistry()
	wrapperReg := extract.NewWrapperRegistry()
	for _, f := range snap.Files {
		ext := strings.ToLower(filepath.Ext(f.AbsolutePath))
		switch ext {
		case ".h", ".hpp", ".hh", ".c", ".cpp", ".cc", ".cxx":
			_ = macroReg.ScanFile(f.RelativePath, f.AbsolutePath)
			_ = wrapperReg.ScanFile(f.RelativePath, f.AbsolutePath, "cpp")
		case ".go":
			_ = wrapperReg.ScanFile(f.RelativePath, f.AbsolutePath, "go")
		}
	}
	if len(macroReg.Macros) > 0 || len(macroReg.StringConsts) > 0 || len(wrapperReg.Wrappers) > 0 || cfg.Source.EnableClangPreprocess {
		if ruleSet == nil {
			ruleSet = &extract.CompiledRuleSet{Mode: "merge"}
		}
		ruleSet.Macros = macroReg
		ruleSet.Wrappers = wrapperReg
		ruleSet.RepoRoot = cfg.Source.RepoPath
		ruleSet.EnableClangPreprocess = cfg.Source.EnableClangPreprocess
	}

	var allSites []extract.LogSite
	for _, f := range snap.Files {
		extractor := extract.GetExtractorWithRules(f.AbsolutePath, ruleSet)
		if extractor != nil {
			sites, _ := extractor.ExtractFile(snap.RepoID, snap.ResolvedCommit, f.RelativePath, f.AbsolutePath)
			allSites = append(allSites, sites...)
		}
	}
	return allSites, nil
}

func handleDoctor(args []string) {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to configuration file")
	checkEndpoints := fs.Bool("check-endpoints", false, "Probe HTTP reachability of configured Qdrant/LLM/Embedding URLs")
	_ = fs.Parse(args)

	if *configPath == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "config", "flag --config is required", false)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "config", err.Error(), false)
	}

	var warnings []string
	repoExists := false
	if info, statErr := os.Stat(cfg.Source.RepoPath); statErr == nil && info.IsDir() {
		repoExists = true
	} else {
		warnings = append(warnings, fmt.Sprintf("source.repo_path %q does not exist or is not a directory", cfg.Source.RepoPath))
	}

	workspaceWritable := false
	if mkErr := os.MkdirAll(cfg.Workspace, 0755); mkErr == nil {
		if tmpFile, crErr := os.CreateTemp(cfg.Workspace, ".doctor-write-*"); crErr == nil {
			_ = tmpFile.Close()
			_ = os.Remove(tmpFile.Name())
			workspaceWritable = true
		}
	}
	if !workspaceWritable {
		warnings = append(warnings, fmt.Sprintf("workspace %q is not writable", cfg.Workspace))
	}

	analysisKeySet := cfg.Analysis.APIKeyEnv == "" || os.Getenv(cfg.Analysis.APIKeyEnv) != ""
	if !analysisKeySet {
		warnings = append(warnings, fmt.Sprintf("env %s (analysis.api_key_env) is empty", cfg.Analysis.APIKeyEnv))
	}
	embeddingKeySet := cfg.Embedding.APIKeyEnv == "" || os.Getenv(cfg.Embedding.APIKeyEnv) != ""
	if !embeddingKeySet {
		warnings = append(warnings, fmt.Sprintf("env %s (embedding.api_key_env) is empty", cfg.Embedding.APIKeyEnv))
	}
	qdrantKeySet := cfg.Qdrant.APIKeyEnv == "" || os.Getenv(cfg.Qdrant.APIKeyEnv) != ""

	envChecks := map[string]interface{}{
		"repo_path_exists":   repoExists,
		"workspace_writable": workspaceWritable,
		"analysis_key_set":   analysisKeySet,
		"embedding_key_set":  embeddingKeySet,
		"qdrant_key_set":     qdrantKeySet,
		"embedded_prompt":    len(prompts.DefaultAnalysisPrompt) > 0,
	}

	if *checkEndpoints {
		qOK, qDetail := probeHTTPReachable(cfg.Qdrant.URL)
		envChecks["qdrant_reachable"] = qOK
		envChecks["qdrant_detail"] = qDetail
	}

	out := map[string]interface{}{
		"status":          "ok",
		"config_valid":    true,
		"schema_version":  cfg.SchemaVersion,
		"source_repo_id":  cfg.Source.RepoID,
		"embedding_model": cfg.Embedding.Model,
		"analysis_model":  cfg.Analysis.Model,
		"environment":     envChecks,
		"warnings":        warnings,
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

	allSites, ruleErr := extractSnapshotSites(snap, cfg)
	if ruleErr != nil {
		exitWithError(ExitConfigError, "INVALID_LOG_RULES", "scan", ruleErr.Error(), false)
	}

	result := map[string]interface{}{
		"repo_id":         snap.RepoID,
		"resolved_commit": snap.ResolvedCommit,
		"total_files":     snap.TotalFiles,
		"total_lines":     snap.TotalLines,
		"total_sites":     len(allSites),
		"sites":           allSites,
	}

	if *outputPath != "" {
		f, fErr := os.Create(*outputPath)
		if fErr != nil {
			exitWithError(ExitInputError, "FILE_WRITE_ERROR", "scan", fErr.Error(), false)
		}
		bw := bufio.NewWriterSize(f, 256*1024)
		enc := json.NewEncoder(bw)
		enc.SetIndent("", "  ")
		encErr := enc.Encode(result)
		flushErr := bw.Flush()
		closeErr := f.Close()
		if encErr != nil || flushErr != nil || closeErr != nil {
			errMsg := ""
			switch {
			case encErr != nil:
				errMsg = encErr.Error()
			case flushErr != nil:
				errMsg = flushErr.Error()
			default:
				errMsg = closeErr.Error()
			}
			exitWithError(ExitInputError, "FILE_WRITE_ERROR", "scan", errMsg, false)
		}
	} else {
		bw := bufio.NewWriterSize(os.Stdout, 256*1024)
		enc := json.NewEncoder(bw)
		enc.SetIndent("", "  ")
		_ = enc.Encode(result)
		_ = bw.Flush()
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

	// Initialize LLM and Embedding clients
	var llmClient llm.Client
	apiKey := ""
	if cfg.Analysis.APIKeyEnv != "" {
		apiKey = os.Getenv(cfg.Analysis.APIKeyEnv)
	}
	if cfg.Analysis.BaseURL != "" && strings.HasPrefix(cfg.Analysis.BaseURL, "http") {
		timeout := time.Duration(cfg.Analysis.TimeoutSeconds) * time.Second
		if timeout <= 0 {
			timeout = 180 * time.Second
		}
		client := llm.NewHTTPClient(cfg.Analysis.BaseURL, apiKey, cfg.Analysis.Model, timeout)
		client.Stream = cfg.Analysis.Stream
		llmClient = client
	} else {
		llmClient = &llm.MockClient{}
	}

	var embClient embedding.Client
	embAPIKey := ""
	if cfg.Embedding.APIKeyEnv != "" {
		embAPIKey = os.Getenv(cfg.Embedding.APIKeyEnv)
	}
	if cfg.Embedding.BaseURL != "" && strings.HasPrefix(cfg.Embedding.BaseURL, "http") {
		timeout := 60 * time.Second
		embClient = embedding.NewHTTPClient(
			cfg.Embedding.BaseURL,
			embAPIKey,
			cfg.Embedding.Model,
			cfg.Embedding.Dimensions,
			cfg.Embedding.Distance,
			cfg.Embedding.DocumentPrefix,
			cfg.Embedding.QueryPrefix,
			cfg.Embedding.BatchSize,
			timeout,
		)
	} else {
		embClient = &embedding.MockClient{Dim: cfg.Embedding.Dimensions}
	}

	out, err := runBuildWithClients(context.Background(), cfg, *configPath, *runID, llmClient, embClient)
	if err != nil {
		exitWithError(ExitInputError, "BUILD_FAILED", "build", err.Error(), false)
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
}

func runBuildWithClients(ctx context.Context, cfg *config.Config, configPath, runID string, llmClient llm.Client, embClient embedding.Client) (map[string]interface{}, error) {
	store, err := state.OpenStore(cfg.Workspace, runID)
	if err != nil {
		return nil, fmt.Errorf("state store error: %w", err)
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
		return nil, fmt.Errorf("scan failed: %w", err)
	}

	ruleSet, ruleErr := compileRuleSet(cfg)
	if ruleErr != nil {
		return nil, fmt.Errorf("invalid log_rules: %w", ruleErr)
	}

	// Load system prompt template (allow local override next to config, otherwise use compiled-in prompt)
	systemPrompt := prompts.DefaultAnalysisPrompt
	if systemPrompt == "" {
		systemPrompt = "You are an expert diagnostic engineer analyzing log sites in production source code."
	}
	if configPath != "" {
		promptPath := filepath.Join(filepath.Dir(configPath), "..", "prompts", "analysis_v1.txt")
		if promptData, pErr := os.ReadFile(promptPath); pErr == nil && len(strings.TrimSpace(string(promptData))) > 0 {
			systemPrompt = string(promptData)
		}
	}

	const promptVersion = "1.0.0"
	analysisProfileFP := computeAnalysisProfileFingerprint(cfg, promptVersion)
	embeddingProfileFP := computeEmbeddingProfileFingerprint(cfg)
	_, isMockLLM := llmClient.(*llm.MockClient)

	budgetMgr := pipeline.NewBudgetManager(cfg.Limits)

	type siteJob struct {
		site        extract.LogSite
		siteKey     string
		relatedKeys []string
	}

	var jobs []siteJob
	fileSiteCounts := make(map[string]int)
	tplGroups := make(map[string][]string)
	errGroups := make(map[string][]string)
	for _, f := range snap.Files {
		extractor := extract.GetExtractorWithRules(f.AbsolutePath, ruleSet)
		if extractor == nil {
			continue
		}
		sites, _ := extractor.ExtractFile(snap.RepoID, snap.ResolvedCommit, f.RelativePath, f.AbsolutePath)
		for _, s := range sites {
			fileIdx := fileSiteCounts[s.Path]
			fileSiteCounts[s.Path]++
			sk := card.ComputeSiteKey(s.RepoID, s.Path, s.Symbol, s.RawFormat, fileIdx)
			tid := card.ComputeTemplateID(s.Language, s.RawFormat)
			tplGroups[tid] = append(tplGroups[tid], sk)
			for _, ec := range s.ErrorCodes {
				errGroups[ec] = append(errGroups[ec], sk)
			}
			jobs = append(jobs, siteJob{site: s, siteKey: sk})
		}
	}
	for i := range jobs {
		seenRel := map[string]bool{jobs[i].siteKey: true}
		tid := card.ComputeTemplateID(jobs[i].site.Language, jobs[i].site.RawFormat)
		for _, rk := range tplGroups[tid] {
			if !seenRel[rk] && len(jobs[i].relatedKeys) < 5 {
				seenRel[rk] = true
				jobs[i].relatedKeys = append(jobs[i].relatedKeys, rk)
			}
		}
		for _, ec := range jobs[i].site.ErrorCodes {
			for _, rk := range errGroups[ec] {
				if !seenRel[rk] && len(jobs[i].relatedKeys) < 5 {
					seenRel[rk] = true
					jobs[i].relatedKeys = append(jobs[i].relatedKeys, rk)
				}
			}
		}
	}

	workers := cfg.Analysis.Concurrency
	if workers <= 0 {
		workers = 1
	}
	bufCap := workers * 4
	if bufCap < 32 {
		bufCap = 32
	}
	jobCh := make(chan siteJob, bufCap)

	var totalSites int64
	var succeededCount int64
	var failedCount int64
	var quarantinedCount int64

	go func() {
		defer close(jobCh)
		for _, j := range jobs {
			atomic.AddInt64(&totalSites, 1)
			if st, ok := store.GetTaskStatus(j.siteKey); ok && st == state.StatusSucceeded {
				atomic.AddInt64(&succeededCount, 1)
				continue
			}
			select {
			case jobCh <- j:
			case <-ctx.Done():
				return
			}
		}
	}()

	var processedCount int64
	var wg sync.WaitGroup
	symIndex := ctxt.BuildRepoSymbolIndex(cfg.Source.RepoPath)
	ctxOpts := ctxt.DefaultBuilderOptions()
	ctxOpts.SymbolIndex = symIndex
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobCh {
				s := job.site
				siteKey := job.siteKey

				ctxBundle, bErr := ctxt.BuildContextBundle(s, cfg.Source.RepoPath, ctxOpts)
				if bErr != nil {
					store.PutTask(&state.TaskItem{
						SiteKey:      siteKey,
						Status:       state.StatusFailed,
						ErrorMessage: fmt.Sprintf("context bundle error: %v", bErr),
					})
					atomic.AddInt64(&failedCount, 1)
					continue
				}

				evHash, _ := card.ComputeEvidenceHash(ctxBundle.Evidence)
				cacheKey := pipeline.SemanticAnalysisCacheKey(evHash, promptVersion, cfg.Analysis.Model)

				var analysis *llm.AnalysisResponse
				var usage *llm.UsageInfo
				var aErr error
				cacheHit := false
				if cachedRaw, ok := store.GetAnalysisCache(cacheKey); ok {
					var cachedResp llm.AnalysisResponse
					if uErr := json.Unmarshal(cachedRaw, &cachedResp); uErr == nil {
						analysis = &cachedResp
						cacheHit = true
					}
				}

				if !cacheHit {
					if rErr := budgetMgr.Reserve(ctxBundle.EstimatedTokens); rErr != nil {
						store.PutTask(&state.TaskItem{
							SiteKey:      siteKey,
							Status:       state.StatusQuarantined,
							ErrorMessage: rErr.Error(),
						})
						atomic.AddInt64(&quarantinedCount, 1)
						continue
					}

					userContextJSON, _ := json.Marshal(ctxBundle)
					analysis, usage, aErr = llmClient.AnalyzeLogSite(ctx, systemPrompt, string(userContextJSON))
					if usage != nil && usage.TotalTokens > 0 {
						budgetMgr.Settle(ctxBundle.EstimatedTokens, usage.TotalTokens)
					}
					if aErr != nil {
						store.PutTask(&state.TaskItem{
							SiteKey:      siteKey,
							Status:       state.StatusFailed,
							ErrorMessage: aErr.Error(),
						})
						atomic.AddInt64(&failedCount, 1)
						continue
					}
				}

				var validEvidenceIDs map[string]bool
				if !isMockLLM {
					validEvidenceIDs = make(map[string]bool, len(ctxBundle.Evidence))
					for _, ev := range ctxBundle.Evidence {
						validEvidenceIDs[ev.EvidenceID] = true
					}
				}
				var macroNames []string
				if s.MacroName != "" {
					macroNames = append(macroNames, s.MacroName)
				}
				if vErr := llm.ValidateAnalysisResponseWithContext(analysis, validEvidenceIDs, macroNames, s.Symbol); vErr != nil {
					store.PutTask(&state.TaskItem{
						SiteKey:      siteKey,
						Status:       state.StatusFailed,
						ErrorMessage: fmt.Sprintf("invalid llm analysis: %v", vErr),
					})
					atomic.AddInt64(&failedCount, 1)
					continue
				}
				if !cacheHit {
					if rawResp, mErr := json.Marshal(analysis); mErr == nil {
						_ = store.PutAnalysisCache(cacheKey, rawResp)
					}
				}

				cardID := card.ComputeCardID(siteKey, evHash, analysisProfileFP, card.CardSchemaVersion)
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
					SymbolAliases:   s.SymbolAliases,
					SourceLocation: card.SourceLocation{
						File:      s.Path,
						StartLine: s.StartLine,
						EndLine:   s.EndLine,
					},
					Log: card.LogInfo{
						RawFormat:        s.RawFormat,
						EffectiveFormat:  s.EffectiveFormat,
						MacroName:        s.MacroName,
						InjectedFields:   s.InjectedFields,
						AnchorPhrases:    s.AnchorPhrases,
						TemplateParts:    s.TemplateParts,
						Level:            s.Level,
						Parameters:       s.Parameters,
						ErrorCodes:       s.ErrorCodes,
						StructuredFields: s.StructuredFields,
					},
					DirectTrigger:   analysis.DirectTrigger,
					Propagation:     analysis.Propagation,
					CandidateCauses: analysis.CandidateCauses,
					Verification:    analysis.Verification,
					RelatedSiteKeys: job.relatedKeys,
					RecoverySignals: analysis.RecoverySignals,
					Limitations:     analysis.Limitations,
					Evidence:        ctxBundle.Evidence,
					ParseQuality:    s.ParseQuality,
					Provenance: card.Provenance{
						AnalysisProfileFingerprint: analysisProfileFP,
						ModelName:                  cfg.Analysis.Model,
						PromptVersion:              promptVersion,
						ExtractorVersion:           ToolVersion,
						EvidenceHash:               evHash,
					},
					Review: card.ReviewInfo{Status: "unreviewed"},
				}

				logText := newCard.TemplateLiterals()
				if logText == "" {
					logText = newCard.Log.RawFormat
				}
				if newCard.Symbol != "" {
					logText = "[func:" + newCard.Symbol + "] " + logText
				}
				if newCard.DirectTrigger.Text != "" {
					logText += "\n" + newCard.DirectTrigger.Text
				}
				causeText := ""
				for _, c := range newCard.CandidateCauses {
					if causeText != "" {
						causeText += "\n"
					}
					causeText += c.CauseID + ": " + c.Description
				}
				if causeText == "" && len(newCard.Propagation) > 0 {
					causeText = newCard.Propagation[0].Description
				}
				if causeText == "" {
					causeText = logText
				}

				vecs, vErr := embClient.EmbedDocuments(ctx, []string{logText, causeText})
				if vErr != nil || len(vecs) < 2 {
					errMsg := "embedding returned fewer than 2 vectors"
					if vErr != nil {
						errMsg = vErr.Error()
					}
					store.PutTask(&state.TaskItem{
						SiteKey:      siteKey,
						Status:       state.StatusFailed,
						ErrorMessage: fmt.Sprintf("embedding failed: %s", errMsg),
					})
					atomic.AddInt64(&failedCount, 1)
					continue
				}

				vectors := map[string][]float32{
					"log_dense":   vecs[0],
					"cause_dense": vecs[1],
				}

				store.PutTask(&state.TaskItem{
					SiteKey:       siteKey,
					Status:        state.StatusSucceeded,
					Card:          newCard,
					VectorPointID: fmt.Sprintf("%s-%s-%s-%s-%s", cardID[0:8], cardID[8:12], cardID[12:16], cardID[16:20], cardID[20:32]),
					Vectors:       vectors,
				})
				atomic.AddInt64(&succeededCount, 1)

				if atomic.AddInt64(&processedCount, 1)%20 == 0 {
					_ = store.SaveCheckpoint()
				}
			}
		}()
	}
	wg.Wait()

	finalTotal := int(atomic.LoadInt64(&totalSites))
	finalSucceeded := int(succeededCount)
	finalFailed := int(failedCount)
	finalQuarantined := int(quarantinedCount)

	fileMap := make(map[string]source.SourceFile)
	for _, f := range snap.Files {
		fileMap[f.RelativePath] = f
	}

	_ = store.SaveMetadata(&state.RunMetadata{
		RunID:                       runID,
		RepoID:                      snap.RepoID,
		ResolvedCommit:              snap.ResolvedCommit,
		ProductVersions:             cfg.Source.ProductVersions,
		Dimensions:                  cfg.Embedding.Dimensions,
		Distance:                    cfg.Embedding.Distance,
		SelectedSiteCount:           finalSucceeded,
		ExcludedSiteCount:           finalTotal - finalSucceeded,
		EmbeddingProfileFingerprint: embeddingProfileFP,
		SourceFiles:                 fileMap,
	})
	_ = store.SaveCheckpoint()

	status := "succeeded"
	if finalFailed > 0 && finalSucceeded == 0 && finalTotal > 0 {
		status = "failed"
	} else if finalFailed > 0 || finalQuarantined > 0 {
		status = "partial_success"
	}

	return map[string]interface{}{
		"run_id":            runID,
		"status":            status,
		"total_sites":       finalTotal,
		"succeeded_cards":   finalSucceeded,
		"failed_cards":      finalFailed,
		"quarantined_cards": finalQuarantined,
	}, nil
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

	total, succeeded, failed, pending, _ := store.TaskSummary()

	out := map[string]interface{}{
		"run_id":    *runID,
		"total":     total,
		"succeeded": succeeded,
		"failed":    failed,
		"pending":   pending,
	}
	raw, _ := json.Marshal(out)
	if *jsonOutput {
		fmt.Println(string(raw))
	} else {
		printHuman(os.Stdout, "Run %s: %d total, %d succeeded, %d failed, %d pending\n", *runID, total, succeeded, failed, pending)
	}
}

func handleResume(args []string) {
	// Re-run handleBuild with existing runID
	handleBuild(args)
}

func handleUpdate(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to configuration file")
	runID := fs.String("run-id", "", "Target run identifier")
	baseRunID := fs.String("base-run-id", "", "Base run identifier for incremental comparison")
	_ = fs.Parse(args)

	if *configPath == "" || *runID == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "update", "--config and --run-id are required", false)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "update", err.Error(), false)
	}

	baseID := *baseRunID
	if baseID == "" {
		baseID = *runID
	}

	baseStore, _ := state.OpenStore(cfg.Workspace, baseID)
	var baseFiles map[string]source.SourceFile
	if baseStore != nil {
		if meta := baseStore.GetMetadata(); meta != nil {
			baseFiles = meta.SourceFiles
		}
	}

	if len(baseFiles) == 0 {
		handleBuild([]string{"--config", *configPath, "--run-id", *runID})
		return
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
		exitWithError(ExitInputError, "SCAN_FAILED", "update", err.Error(), false)
	}

	currentFiles := make(map[string]source.SourceFile)
	for _, f := range snap.Files {
		currentFiles[f.RelativePath] = f
	}

	allSites, ruleErr := extractSnapshotSites(snap, cfg)
	if ruleErr != nil {
		exitWithError(ExitConfigError, "INVALID_LOG_RULES", "update", ruleErr.Error(), false)
	}

	baseSiteKeys := baseStore.SucceededSiteKeys()
	invalidationPlan := pipeline.ComputeSiteInvalidationPlan(baseFiles, currentFiles, baseSiteKeys, allSites)
	reusedMap := make(map[string]bool, len(invalidationPlan.ReusedSites))
	for _, sKey := range invalidationPlan.ReusedSites {
		reusedMap[sKey] = true
	}

	var store *state.Store
	if baseID == *runID {
		store = baseStore
		for _, delKey := range invalidationPlan.DeletedSites {
			store.DeleteTask(delKey)
		}
		for _, invKey := range invalidationPlan.InvalidatedSites {
			store.DeleteTask(invKey)
		}
	} else {
		store, err = state.OpenStore(cfg.Workspace, *runID)
		if err != nil {
			exitWithError(ExitInputError, "STATE_STORE_ERROR", "update", err.Error(), false)
		}
		if fErr := baseStore.ForEachTask(func(oldTask *state.TaskItem) error {
			if oldTask.Status == state.StatusSucceeded && oldTask.Card != nil && reusedMap[oldTask.SiteKey] {
				store.PutTask(oldTask)
			}
			return nil
		}); fErr != nil {
			exitWithError(ExitInputError, "STATE_STORE_ERROR", "update", fErr.Error(), false)
		}
	}
	if err := store.SaveCheckpoint(); err != nil {
		exitWithError(ExitInputError, "STATE_STORE_ERROR", "update", err.Error(), false)
	}

	handleBuild([]string{"--config", *configPath, "--run-id", *runID})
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

	meta := store.GetMetadata()
	repoID := "storage-engine"
	commit := "unknown"
	dimensions := 1536
	distance := "Cosine"
	embProfileFP := "p-v1"
	if meta != nil {
		if meta.RepoID != "" {
			repoID = meta.RepoID
		}
		if meta.ResolvedCommit != "" {
			commit = meta.ResolvedCommit
		}
		if meta.Dimensions > 0 {
			dimensions = meta.Dimensions
		}
		if meta.Distance != "" {
			distance = meta.Distance
		}
		if meta.EmbeddingProfileFingerprint != "" {
			embProfileFP = meta.EmbeddingProfileFingerprint
		}
	}

	manifest := &bundle.Manifest{
		FormatVersion:               bundle.BundleFormatVersion,
		SchemaVersion:               card.CardSchemaVersion,
		ToolVersion:                 ToolVersion,
		GenerationID:                *runID,
		CreatedAt:                   time.Now().UTC().Format(time.RFC3339),
		Sources:                     []bundle.SourceRef{{RepoID: repoID, Commit: commit}},
		EmbeddingProfileFingerprint: embProfileFP,
		NormalizationVersion:        "1.0.0",
		VectorNames:                 []string{"log_dense", "cause_dense"},
		Dimensions:                  dimensions,
		Distance:                    distance,
		PayloadProjectionVersion:    "1.0.0",
		RequiredCapabilities:        []string{},
		Files:                       []bundle.BundleFile{},
	}

	var fallbackIdx int
	if err := bundle.CreateBundleStream(*outputPath, manifest, func(emit func(card.KnowledgeCard, bundle.VectorPoint) error) error {
		return store.ForEachTask(func(task *state.TaskItem) error {
			if task.Status != state.StatusSucceeded || task.Card == nil {
				return nil
			}
			fallbackIdx++
			ptID := task.VectorPointID
			if ptID == "" {
				ptID = fmt.Sprintf("%08x-0000-0000-0000-000000000000", fallbackIdx)
			}
			vecs := task.Vectors
			if len(vecs) == 0 {
				v := make([]float32, dimensions)
				v[0] = 1.0
				vecs = map[string][]float32{
					"log_dense":   v,
					"cause_dense": v,
				}
			}
			return emit(*task.Card, bundle.VectorPoint{
				PointID: ptID,
				CardID:  task.Card.CardID,
				Vectors: vecs,
			})
		})
	}); err != nil {
		exitWithError(ExitBundleError, "EXPORT_FAILED", "export", err.Error(), false)
	}

	printHuman(os.Stdout, "Bundle exported to %s with %d cards\n", *outputPath, manifest.CardCount)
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

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "import", err.Error(), false)
	}

	manifest, err := bundle.VerifyBundle(*bundlePath)
	if err != nil {
		exitWithError(ExitBundleError, "VERIFY_FAILED", "import", err.Error(), false)
	}

	stagingColl := fmt.Sprintf("kb_staging_%s", manifest.GenerationID)
	storeDir := filepath.Join(cfg.Workspace, "qdrant_store")
	_ = os.MkdirAll(storeDir, 0755)
	storeFilePath := filepath.Join(storeDir, stagingColl+".json")

	var qClient qdrant.Client
	if cfg.Qdrant.URL != "" && strings.HasPrefix(cfg.Qdrant.URL, "http") {
		qAPIKey := ""
		if cfg.Qdrant.APIKeyEnv != "" {
			qAPIKey = os.Getenv(cfg.Qdrant.APIKeyEnv)
		}
		timeout := 60 * time.Second
		qc := qdrant.NewHTTPClient(cfg.Qdrant.URL, qAPIKey, timeout)
		if err := qc.CreateStagingCollection(context.Background(), stagingColl, manifest.Dimensions, manifest.Distance); err != nil {
			exitWithError(ExitDatabaseError, "CREATE_COLLECTION_FAILED", "import", err.Error(), false)
		}
		_ = qc.CreatePayloadIndexes(context.Background(), stagingColl)
		qClient = qc
	}

	cardCount, pointCount, impErr := importBundleStream(context.Background(), *bundlePath, manifest, stagingColl, storeFilePath, qClient)
	if impErr != nil {
		if qClient != nil && strings.Contains(impErr.Error(), "qdrant upsert") {
			exitWithError(ExitDatabaseError, "UPSERT_FAILED", "import", impErr.Error(), false)
		}
		exitWithError(ExitBundleError, "LOAD_BUNDLE_FAILED", "import", impErr.Error(), false)
	}

	if qClient != nil && !*stageOnly {
		aliasName := cfg.Qdrant.Alias
		if aliasName == "" {
			aliasName = "storage_engine_kb"
		}
		_, _ = qClient.ActivateAlias(context.Background(), aliasName, stagingColl)
	}

	if !*stageOnly {
		aliasName := cfg.Qdrant.Alias
		if aliasName == "" {
			aliasName = "storage_engine_kb"
		}
		activeMeta := map[string]string{
			"alias":             aliasName,
			"active_collection": stagingColl,
			"generation_id":     manifest.GenerationID,
		}
		metaBytes, _ := json.Marshal(activeMeta)
		_ = os.WriteFile(filepath.Join(storeDir, "active_alias.json"), metaBytes, 0644)
	}

	out := map[string]interface{}{
		"status":             "staged",
		"staging_collection": stagingColl,
		"generation_id":      manifest.GenerationID,
		"card_count":         cardCount,
		"point_count":        pointCount,
		"stage_only":         *stageOnly,
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
}

const qdrantUpsertBatchSize = 200

func iterateTarJSONL(tarGzPath, prefix string, onEntry func(dec *json.Decoder) error) error {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return err
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if strings.HasPrefix(hdr.Name, prefix) && strings.HasSuffix(hdr.Name, ".jsonl") {
			dec := json.NewDecoder(tr)
			if err := onEntry(dec); err != nil {
				return err
			}
		}
	}
}

func importBundleStream(ctx context.Context, bundlePath string, manifest *bundle.Manifest, stagingColl, localStorePath string, qClient qdrant.Client) (int, int, error) {
	cardMap := make(map[string]*card.KnowledgeCard)
	if err := iterateTarJSONL(bundlePath, "cards/", func(dec *json.Decoder) error {
		for dec.More() {
			var c card.KnowledgeCard
			if err := dec.Decode(&c); err == nil {
				cc := c
				cardMap[cc.CardID] = &cc
			}
		}
		return nil
	}); err != nil {
		return 0, 0, err
	}

	if err := os.MkdirAll(filepath.Dir(localStorePath), 0755); err != nil {
		return 0, 0, err
	}
	outFile, err := os.Create(localStorePath)
	if err != nil {
		return 0, 0, err
	}
	bw := bufio.NewWriterSize(outFile, 256*1024)
	cleanupFile := func() {
		_ = bw.Flush()
		_ = outFile.Close()
	}

	if err := bw.WriteByte('['); err != nil {
		cleanupFile()
		return 0, 0, err
	}

	pointCount := 0
	var batch []qdrant.PointRecord
	if qClient != nil {
		batch = make([]qdrant.PointRecord, 0, qdrantUpsertBatchSize)
	}

	if err := iterateTarJSONL(bundlePath, "vectors/", func(dec *json.Decoder) error {
		for dec.More() {
			var pt bundle.VectorPoint
			if err := dec.Decode(&pt); err != nil {
				continue
			}
			c, ok := cardMap[pt.CardID]
			if !ok {
				continue
			}
			rec := qdrant.PointRecord{
				ID:            pt.PointID,
				Vector:        pt.Vectors,
				SparseVectors: buildCardSparseVectors(c),
				Payload:       qdrant.BuildPointPayload(c, manifest.GenerationID, manifest.EmbeddingProfileFingerprint),
			}
			rawRec, mErr := json.Marshal(rec)
			if mErr != nil {
				return mErr
			}
			if pointCount > 0 {
				if err := bw.WriteByte(','); err != nil {
					return err
				}
			}
			if _, err := bw.Write(rawRec); err != nil {
				return err
			}
			pointCount++

			if qClient != nil {
				batch = append(batch, rec)
				if len(batch) >= qdrantUpsertBatchSize {
					if uErr := qClient.UpsertBatch(ctx, stagingColl, batch); uErr != nil {
						return fmt.Errorf("qdrant upsert failed: %w", uErr)
					}
					batch = batch[:0]
				}
			}
		}
		return nil
	}); err != nil {
		cleanupFile()
		return 0, 0, err
	}

	if qClient != nil && len(batch) > 0 {
		if uErr := qClient.UpsertBatch(ctx, stagingColl, batch); uErr != nil {
			cleanupFile()
			return 0, 0, fmt.Errorf("qdrant upsert failed: %w", uErr)
		}
	}

	if err := bw.WriteByte(']'); err != nil {
		cleanupFile()
		return 0, 0, err
	}
	if err := bw.Flush(); err != nil {
		_ = outFile.Close()
		return 0, 0, err
	}
	if err := outFile.Close(); err != nil {
		return 0, 0, err
	}

	return len(cardMap), pointCount, nil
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

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "activate", err.Error(), false)
	}

	aliasName := cfg.Qdrant.Alias
	if aliasName == "" {
		aliasName = "storage_engine_kb"
	}
	targetColl := fmt.Sprintf("kb_staging_%s", *generation)

	if cfg.Qdrant.URL != "" && strings.HasPrefix(cfg.Qdrant.URL, "http") {
		qAPIKey := ""
		if cfg.Qdrant.APIKeyEnv != "" {
			qAPIKey = os.Getenv(cfg.Qdrant.APIKeyEnv)
		}
		timeout := 60 * time.Second
		qClient := qdrant.NewHTTPClient(cfg.Qdrant.URL, qAPIKey, timeout)
		if _, err := qClient.ActivateAlias(context.Background(), aliasName, targetColl); err != nil {
			exitWithError(ExitDatabaseError, "ACTIVATE_FAILED", "activate", err.Error(), false)
		}
	}

	storeDir := filepath.Join(cfg.Workspace, "qdrant_store")
	_ = os.MkdirAll(storeDir, 0755)
	activeMeta := map[string]string{
		"alias":             aliasName,
		"active_collection": targetColl,
		"generation_id":     *generation,
	}
	metaBytes, _ := json.Marshal(activeMeta)
	_ = os.WriteFile(filepath.Join(storeDir, "active_alias.json"), metaBytes, 0644)

	out := map[string]string{
		"status":            "activated",
		"generation":        *generation,
		"active_alias":      aliasName,
		"target_collection": targetColl,
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
}

func handleQuery(args []string) {
	fs := flag.NewFlagSet("query", flag.ExitOnError)
	fs.SetOutput(humanWriter{os.Stderr})
	configPath := fs.String("config", "", "Path to query config")
	bundlePath := fs.String("bundle", "", "Path to bundle tar.gz for offline direct search")
	repo := fs.String("repo", "", "Repository ID")
	commit := fs.String("commit", "", "Commit SHA")
	text := fs.String("text", "", "Log text")
	topK := fs.Int("top-k", 5, "Number of top matches")
	_ = fs.Parse(args)

	if *configPath == "" || *text == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "query", "--config and --text are required", false)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "query", err.Error(), false)
	}

	var qClient qdrant.Client
	collName := "storage_engine_kb"

	if *bundlePath != "" {
		// Offline standalone search directly against bundle
		cards, points, bErr := loadBundleContents(*bundlePath)
		if bErr != nil {
			exitWithError(ExitBundleError, "LOAD_BUNDLE_FAILED", "query", bErr.Error(), false)
		}
		cardMap := make(map[string]card.KnowledgeCard)
		for _, c := range cards {
			cardMap[c.CardID] = c
		}
		mockQ := qdrant.NewMockClient()
		collName = "bundle_search"
		_ = mockQ.CreateStagingCollection(context.Background(), collName, cfg.Embedding.Dimensions, cfg.Embedding.Distance)
		var pointRecords []qdrant.PointRecord
		for _, pt := range points {
			c, ok := cardMap[pt.CardID]
			if !ok {
				continue
			}
			pointRecords = append(pointRecords, qdrant.PointRecord{
				ID:            pt.PointID,
				Vector:        pt.Vectors,
				SparseVectors: buildCardSparseVectors(&c),
				Payload:       qdrant.BuildPointPayload(&c, "offline-gen", "p-v1"),
			})
		}
		_ = mockQ.UpsertBatch(context.Background(), collName, pointRecords)
		qClient = mockQ
	} else if cfg.Qdrant.URL != "" && strings.HasPrefix(cfg.Qdrant.URL, "http") {
		qAPIKey := ""
		if cfg.Qdrant.APIKeyEnv != "" {
			qAPIKey = os.Getenv(cfg.Qdrant.APIKeyEnv)
		}
		timeout := 60 * time.Second
		qClient = qdrant.NewHTTPClient(cfg.Qdrant.URL, qAPIKey, timeout)
		if cfg.Qdrant.Alias != "" {
			collName = cfg.Qdrant.Alias
		}
	} else {
		// Fallback to local store file if exists
		storeDir := filepath.Join(cfg.Workspace, "qdrant_store")
		activePath := filepath.Join(storeDir, "active_alias.json")
		activeData, aErr := os.ReadFile(activePath)
		mockQ := qdrant.NewMockClient()
		if aErr == nil {
			var activeMeta map[string]string
			if err := json.Unmarshal(activeData, &activeMeta); err == nil {
				targetColl := activeMeta["active_collection"]
				dataFile := filepath.Join(storeDir, targetColl+".json")
				if recordsData, rErr := os.ReadFile(dataFile); rErr == nil {
					var pts []qdrant.PointRecord
					if err := json.Unmarshal(recordsData, &pts); err == nil {
						collName = targetColl
						_ = mockQ.CreateStagingCollection(context.Background(), collName, cfg.Embedding.Dimensions, cfg.Embedding.Distance)
						_ = mockQ.UpsertBatch(context.Background(), collName, pts)
					}
				}
			}
		}
		qClient = mockQ
	}

	var embClient embedding.Client
	embAPIKey := ""
	if cfg.Embedding.APIKeyEnv != "" {
		embAPIKey = os.Getenv(cfg.Embedding.APIKeyEnv)
	}
	if cfg.Embedding.BaseURL != "" && (embAPIKey != "" || cfg.Embedding.APIKeyEnv == "") {
		timeout := 60 * time.Second
		embClient = embedding.NewHTTPClient(
			cfg.Embedding.BaseURL,
			embAPIKey,
			cfg.Embedding.Model,
			cfg.Embedding.Dimensions,
			cfg.Embedding.Distance,
			cfg.Embedding.DocumentPrefix,
			cfg.Embedding.QueryPrefix,
			cfg.Embedding.BatchSize,
			timeout,
		)
	} else {
		embClient = &embedding.MockClient{Dim: cfg.Embedding.Dimensions}
	}

	engine := retrieval.NewEngine(qClient, embClient, "p-v1", "current-gen")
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
	bundlePath := fs.String("bundle", "", "Path to bundle tar.gz for offline evaluation")
	dataset := fs.String("dataset", "", "Path to dataset jsonl")
	outputPath := fs.String("output", "", "Path to output JSON")
	minRecall1 := fs.Float64("min-recall-at-1", -1, "Optional minimum Recall@1 gate (0..1)")
	minRecall5 := fs.Float64("min-recall-at-5", -1, "Optional minimum Recall@5 gate (0..1)")
	maxFPR := fs.Float64("max-fpr", -1, "Optional maximum false positive rate gate (0..1)")
	_ = fs.Parse(args)

	if *configPath == "" || *dataset == "" {
		exitWithError(ExitConfigError, "MISSING_ARGUMENT", "evaluate", "--config and --dataset are required", false)
	}

	cfg, err := config.LoadConfig(*configPath)
	if err != nil {
		exitWithError(ExitConfigError, "INVALID_CONFIG", "evaluate", err.Error(), false)
	}

	var qClient qdrant.Client
	collName := "eval_coll"

	if *bundlePath != "" {
		cards, points, bErr := loadBundleContents(*bundlePath)
		if bErr != nil {
			exitWithError(ExitBundleError, "LOAD_BUNDLE_FAILED", "evaluate", bErr.Error(), false)
		}
		cardMap := make(map[string]card.KnowledgeCard)
		for _, c := range cards {
			cardMap[c.CardID] = c
		}
		mockQ := qdrant.NewMockClient()
		_ = mockQ.CreateStagingCollection(context.Background(), collName, cfg.Embedding.Dimensions, cfg.Embedding.Distance)
		var pointRecords []qdrant.PointRecord
		for _, pt := range points {
			c, ok := cardMap[pt.CardID]
			if !ok {
				continue
			}
			pointRecords = append(pointRecords, qdrant.PointRecord{
				ID:            pt.PointID,
				Vector:        pt.Vectors,
				SparseVectors: buildCardSparseVectors(&c),
				Payload:       qdrant.BuildPointPayload(&c, "eval-gen", "p-eval"),
			})
		}
		_ = mockQ.UpsertBatch(context.Background(), collName, pointRecords)
		qClient = mockQ
	} else {
		mockQ := qdrant.NewMockClient()
		_ = mockQ.CreateStagingCollection(context.Background(), collName, cfg.Embedding.Dimensions, cfg.Embedding.Distance)
		qClient = mockQ
	}

	var embClient embedding.Client
	embAPIKey := ""
	if cfg.Embedding.APIKeyEnv != "" {
		embAPIKey = os.Getenv(cfg.Embedding.APIKeyEnv)
	}
	if cfg.Embedding.BaseURL != "" && strings.HasPrefix(cfg.Embedding.BaseURL, "http") && (embAPIKey != "" || cfg.Embedding.APIKeyEnv == "") {
		timeout := 60 * time.Second
		embClient = embedding.NewHTTPClient(
			cfg.Embedding.BaseURL,
			embAPIKey,
			cfg.Embedding.Model,
			cfg.Embedding.Dimensions,
			cfg.Embedding.Distance,
			cfg.Embedding.DocumentPrefix,
			cfg.Embedding.QueryPrefix,
			cfg.Embedding.BatchSize,
			timeout,
		)
	} else {
		embClient = &embedding.MockClient{Dim: cfg.Embedding.Dimensions}
	}

	engine := retrieval.NewEngine(qClient, embClient, "p-eval", "gen-eval")
	report, err := eval.RunEvaluation(context.Background(), engine, collName, *dataset)
	if err != nil {
		exitWithError(ExitEvalFailed, "EVAL_FAILED", "evaluate", err.Error(), false)
	}

	raw, _ := json.MarshalIndent(report, "", "  ")
	if *outputPath != "" {
		_ = os.WriteFile(*outputPath, raw, 0644)
	}
	fmt.Println(string(raw))

	if *minRecall1 >= 0 && report.RecallAt1 < *minRecall1 {
		os.Exit(ExitEvalFailed)
	}
	if *minRecall5 >= 0 && report.RecallAt5 < *minRecall5 {
		os.Exit(ExitEvalFailed)
	}
	if *maxFPR >= 0 && report.FalsePositiveRate > *maxFPR {
		os.Exit(ExitEvalFailed)
	}
}

func loadBundleContents(bundlePath string) ([]card.KnowledgeCard, []bundle.VectorPoint, error) {
	f, err := os.Open(bundlePath)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	gr, err := gzip.NewReader(f)
	if err != nil {
		return nil, nil, err
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	var cards []card.KnowledgeCard
	var points []bundle.VectorPoint

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		if strings.HasPrefix(hdr.Name, "cards/") && strings.HasSuffix(hdr.Name, ".jsonl") {
			dec := json.NewDecoder(tr)
			for dec.More() {
				var c card.KnowledgeCard
				if err := dec.Decode(&c); err == nil {
					cards = append(cards, c)
				}
			}
		} else if strings.HasPrefix(hdr.Name, "vectors/") && strings.HasSuffix(hdr.Name, ".jsonl") {
			dec := json.NewDecoder(tr)
			for dec.More() {
				var pt bundle.VectorPoint
				if err := dec.Decode(&pt); err == nil {
					points = append(points, pt)
				}
			}
		}
	}
	return cards, points, nil
}

func buildCardSparseVectors(c *card.KnowledgeCard) map[string]qdrant.SparseVector {
	if c == nil {
		return nil
	}
	var sb strings.Builder
	sb.WriteString(c.Symbol)
	sb.WriteByte(' ')
	sb.WriteString(c.Log.RawFormat)
	sb.WriteByte(' ')
	for _, a := range c.Log.AnchorPhrases {
		sb.WriteString(a)
		sb.WriteByte(' ')
	}
	for _, ec := range c.Log.ErrorCodes {
		sb.WriteString(ec)
		sb.WriteByte(' ')
	}
	sb.WriteString(c.DirectTrigger.Text)

	sparseMap := retrieval.BuildSparseBM25Vector(sb.String())
	if len(sparseMap) == 0 {
		return nil
	}
	sv := qdrant.SparseVector{
		Indices: make([]uint32, 0, len(sparseMap)),
		Values:  make([]float32, 0, len(sparseMap)),
	}
	for idx, val := range sparseMap {
		sv.Indices = append(sv.Indices, idx)
		sv.Values = append(sv.Values, val)
	}
	return map[string]qdrant.SparseVector{"sparse_bm25": sv}
}
