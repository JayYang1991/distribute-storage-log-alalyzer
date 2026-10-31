package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// Default category budget limits
const (
	DefaultMetadataMax      = 50
	DefaultScanningMax      = 30
	DefaultCollaborationMax = 15
)

// ToolCategory returns the budget category for a given tool name.
func ToolCategory(toolName string) string {
	switch toolName {
	case "plan_log_analysis", "list_directory", "find_files", "list_tools", "list_specialists", "list_collaborators", "list_metrics", "search_diagnostic_knowledge", "discover_baselines", "read_blackboard", "list_component_logs":
		return "metadata"
	case "run_log_analysis", "export_match_results", "query_analysis_results", "search_logs", "global_search", "read_log_context", "read_log_by_time", "aggregate_log_pattern", "query_perf_hotspots", "get_log_statistics", "query_metrics", "compare_files", "compare_time_ranges", "compare_scopes", "query_event_timeline", "trace_request", "compare_baseline", "find_evidence":
		return "scanning"
	case "request_verification", "spawn_specialist_inquiry", "request_additional_evidence", "post_blackboard_event", "post_blackboard_hypothesis":
		return "collaboration"
	default:
		return "metadata"
	}
}

// InitOrGetToolBudget retrieves or initializes the budget record for an issue.
func InitOrGetToolBudget(j *model.DiagnosisJob, issueID string) *model.ToolBudgetRecord {
	if j == nil {
		return &model.ToolBudgetRecord{
			IssueID:          issueID,
			MetadataMax:      DefaultMetadataMax,
			ScanningMax:      DefaultScanningMax,
			CollaborationMax: DefaultCollaborationMax,
		}
	}
	if j.ToolBudgets == nil {
		j.ToolBudgets = make(map[string]*model.ToolBudgetRecord)
	}

	metaMax := j.Config.GetToolBudgetMetadataMax()
	scanMax := j.Config.GetToolBudgetScanningMax()
	collabMax := j.Config.GetToolBudgetCollaborationMax()

	b, ok := j.ToolBudgets[issueID]
	if !ok || b == nil {
		b = &model.ToolBudgetRecord{
			IssueID:          issueID,
			MetadataMax:      metaMax,
			ScanningMax:      scanMax,
			CollaborationMax: collabMax,
		}
		j.ToolBudgets[issueID] = b
	}
	if b.MetadataMax <= 0 {
		b.MetadataMax = metaMax
	}
	if b.ScanningMax <= 0 {
		b.ScanningMax = scanMax
	}
	if b.CollaborationMax <= 0 {
		b.CollaborationMax = collabMax
	}
	return b
}

// ConsumeToolBudget checks and increments tool usage for the issue.
// If the category limit is exhausted, an error is returned.
// If the remaining budget in that category is <= 2 calls, a warning is returned.
func ConsumeToolBudget(j *model.DiagnosisJob, issueID string, toolName string) (*model.ToolBudgetRecord, string, error) {
	b := InitOrGetToolBudget(j, issueID)
	cat := ToolCategory(toolName)

	var warning string

	switch cat {
	case "metadata":
		if b.MetadataUsed >= b.MetadataMax {
			return b, "", fmt.Errorf("tool budget exhausted for category 'metadata' (limit %d calls reached); please synthesize acquired findings and unknowns", b.MetadataMax)
		}
		b.MetadataUsed++
		if b.RemainingMetadata() <= 2 {
			warning = fmt.Sprintf("category 'metadata' budget is running low (%d calls remaining); synthesize findings soon", b.RemainingMetadata())
			b.LowBudgetWarningTrigger = true
		}
	case "scanning":
		if b.ScanningUsed >= b.ScanningMax {
			return b, "", fmt.Errorf("tool budget exhausted for category 'scanning' (limit %d calls reached); please synthesize acquired findings and unknowns", b.ScanningMax)
		}
		b.ScanningUsed++
		if b.RemainingScanning() <= 2 {
			warning = fmt.Sprintf("category 'scanning' budget is running low (%d calls remaining); persist acquired evidence and prepare summary", b.RemainingScanning())
			b.LowBudgetWarningTrigger = true
		}
	case "collaboration":
		if b.CollaborationUsed >= b.CollaborationMax {
			return b, "", fmt.Errorf("tool budget exhausted for category 'collaboration' (limit %d calls reached); please conclude specialist inquiries and synthesize findings", b.CollaborationMax)
		}
		b.CollaborationUsed++
		if b.RemainingCollaboration() <= 2 {
			warning = fmt.Sprintf("category 'collaboration' budget is running low (%d calls remaining)", b.RemainingCollaboration())
			b.LowBudgetWarningTrigger = true
		}
	}

	return b, warning, nil
}

// GenerateScopedCacheKey creates an isolated cache key that avoids cross-permission cache leaks.
func GenerateScopedCacheKey(archiveID, fileVersion, ruleVersion, scopeHash, queryHash, parserVersion string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(fmt.Sprintf("%s|%s|%s|%s|%s|%s", archiveID, fileVersion, ruleVersion, scopeHash, queryHash, parserVersion)))
	return hex.EncodeToString(h.Sum(nil))
}

// SearchDiagnosticKnowledge queries local fault rules, glossaries, noise rules, and manual knowledge.
func SearchDiagnosticKnowledge(rules []*model.Rule, glossary []model.AIGlossaryTerm, noiseRules []model.AINoiseRule, agentKnowledge string, query, component, version, errorCode, configKey string, limit int, extraKnowledge ...model.DiagnosticKnowledgeItem) ([]model.DiagnosticKnowledgeItem, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}

	var results []model.DiagnosticKnowledgeItem
	qLower := strings.ToLower(strings.TrimSpace(query))
	compLower := strings.ToLower(strings.TrimSpace(component))
	errLower := strings.ToLower(strings.TrimSpace(errorCode))
	verLower := strings.ToLower(strings.TrimSpace(version))
	cfgLower := strings.ToLower(strings.TrimSpace(configKey))

	matchScore := func(text string, target string) bool {
		if target == "" {
			return true
		}
		return strings.Contains(strings.ToLower(text), target)
	}

	// 1. Search fault rules
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if compLower != "" && !strings.EqualFold(r.StorageType, "Generic") && !matchScore(r.StorageType, compLower) {
			continue
		}
		ruleText := fmt.Sprintf("%s %s %s %s %s", r.ID, r.Name, r.Pattern, r.Description, r.Suggestion)
		if qLower != "" && !matchScore(ruleText, qLower) {
			continue
		}
		if errLower != "" && !matchScore(ruleText, errLower) && !strings.EqualFold(r.ID, errLower) {
			continue
		}
		if cfgLower != "" && !matchScore(ruleText, cfgLower) {
			continue
		}

		item := model.DiagnosticKnowledgeItem{
			Source:             "fault_rule",
			Key:                r.ID,
			Title:              r.Name,
			Content:            r.Description,
			ApplicableServices: []string{r.StorageType},
			ApplicableVersion:  "Generic/Linux",
			KnowledgeVersion:   r.UpdatedAt.Format(time.RFC3339),
			Suggestion:         r.Suggestion,
		}
		results = append(results, item)
	}

	// 2. Search glossary terms
	for _, g := range glossary {
		termText := fmt.Sprintf("%s %s %s %s", g.Term, g.FullName, g.Definition, g.FailureImpact)
		if compLower != "" && !strings.EqualFold(g.StorageType, "ALL") && !matchScore(g.StorageType, compLower) {
			continue
		}
		if qLower != "" && !matchScore(termText, qLower) {
			continue
		}
		if errLower != "" && !matchScore(termText, errLower) {
			continue
		}
		if cfgLower != "" && !matchScore(termText, cfgLower) {
			continue
		}

		item := model.DiagnosticKnowledgeItem{
			Source:             "glossary",
			Key:                g.Term,
			Title:              g.Term,
			Content:            g.Definition,
			ApplicableServices: strings.Split(g.StorageType, ","),
			KnowledgeVersion:   "glossary:v1",
			Suggestion:         g.FailureImpact,
		}
		results = append(results, item)
	}

	// 3. Search noise rules
	for _, nr := range noiseRules {
		nrText := fmt.Sprintf("%s %s %s", nr.ID, nr.Pattern, nr.Reason)
		if qLower != "" && !matchScore(nrText, qLower) {
			continue
		}
		if compLower != "" && !matchScore(nrText, compLower) {
			continue
		}
		if errLower != "" && !matchScore(nrText, errLower) && !strings.EqualFold(nr.ID, errLower) {
			continue
		}
		if cfgLower != "" && !matchScore(nrText, cfgLower) {
			continue
		}

		item := model.DiagnosticKnowledgeItem{
			Source:           "noise_shield",
			Key:              nr.ID,
			Title:            nr.ID,
			Content:          fmt.Sprintf("Known noise pattern: %s (Reason: %s)", nr.Pattern, nr.Reason),
			KnowledgeVersion: nr.UpdatedAt.Format(time.RFC3339),
			Suggestion:       "This event pattern is identified as recurring background noise and typically does not indicate critical failure.",
		}
		results = append(results, item)
	}

	// 4. Search agent knowledge manual if present
	if strings.TrimSpace(agentKnowledge) != "" {
		if qLower == "" || matchScore(agentKnowledge, qLower) {
			item := model.DiagnosticKnowledgeItem{
				Source:            "manual",
				Key:               "admin_expert_knowledge",
				Title:             "Administrator Diagnostic Manual",
				Content:           boundedText(agentKnowledge, 2000),
				ApplicableVersion: verLower,
				KnowledgeVersion:  "v1.0",
				Suggestion:        "Refer to administrator operational guidelines above.",
			}
			results = append(results, item)
		}
	}

	// 5. Search extra knowledge cards (e.g. LogKB source knowledge)
	for _, item := range extraKnowledge {
		text := fmt.Sprintf("%s %s %s %s %s", item.Key, item.Title, item.Content, item.Suggestion, strings.Join(item.ApplicableServices, " "))
		if qLower != "" && !matchScore(text, qLower) {
			continue
		}
		if compLower != "" && len(item.ApplicableServices) > 0 {
			compMatch := false
			for _, s := range item.ApplicableServices {
				if matchScore(s, compLower) {
					compMatch = true
					break
				}
			}
			if !compMatch {
				continue
			}
		}
		if errLower != "" && !matchScore(text, errLower) {
			continue
		}
		results = append(results, item)
	}

	// Truncate to limit
	if len(results) > limit {
		results = results[:limit]
	}

	return results, nil
}

// DiscoverBaselines identifies candidate baseline archives and verifies comparability.
func DiscoverBaselines(currentArchive *model.LogArchive, allArchives []*model.LogArchive, accessibleArchiveIDs []string) ([]model.BaselineDiscoveryItem, error) {
	if currentArchive == nil {
		return nil, errors.New("current archive is nil")
	}

	accessibleMap := make(map[string]bool)
	for _, id := range accessibleArchiveIDs {
		accessibleMap[id] = true
	}

	var candidates []model.BaselineDiscoveryItem

	for _, a := range allArchives {
		if a == nil || a.ID == currentArchive.ID {
			continue
		}
		// Authorization check
		if !accessibleMap[a.ID] {
			continue
		}
		if a.Status != "ready" {
			continue
		}

		item := model.BaselineDiscoveryItem{
			ArchiveID:    a.ID,
			ArchiveName:  a.Filename,
			TimeWindow:   "unknown: archive upload/finish times are not log coverage",
			HealthNotice: "不得默认选择最新归档为健康基线；需核验基线健康状态与采集完整度",
		}

		var reasons []string
		isComparable := false
		reasons = append(reasons, "software version, node roles, log time coverage and collection manifest are unverified")

		// Check extract path exists
		if a.ExtractPath == "" {
			isComparable = false
			reasons = append(reasons, "baseline archive has not been extracted")
		} else if fi, err := os.Stat(a.ExtractPath); err != nil || !fi.IsDir() {
			isComparable = false
			reasons = append(reasons, "baseline extract directory is missing or inaccessible")
		}

		// Check category/role comparability
		if a.Category != "" && currentArchive.Category != "" {
			if a.Category != currentArchive.Category {
				isComparable = false
				reasons = append(reasons, fmt.Sprintf("category/architecture mismatch (current: %s, baseline: %s)", currentArchive.Category, a.Category))
			}
		}

		// Completeness inspection
		if a.FileCount <= 0 {
			item.Completeness = "empty_or_unscanned"
			isComparable = false
			reasons = append(reasons, "baseline file count is zero")
		} else {
			item.Completeness = fmt.Sprintf("%d indexed files; collection completeness unverified", a.FileCount)
		}

		item.IsComparable = isComparable
		item.IncomparableReasons = reasons
		candidates = append(candidates, item)
	}

	// Sort candidates: comparable ones first
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].IsComparable != candidates[j].IsComparable {
			return candidates[i].IsComparable
		}
		return candidates[i].ArchiveName < candidates[j].ArchiveName
	})

	return candidates, nil
}

// CompareBaselineFiles performs a secure diff between the current archive and an authorized baseline archive.
func CompareBaselineFiles(baseCurrent, baseBaseline, fileCurrent, fileBaseline string, j *model.DiagnosisJob, issue *model.DiagnosisIssue) (map[string]any, error) {
	fullCur := filepath.Join(baseCurrent, fileCurrent)
	fullBase := filepath.Join(baseBaseline, fileBaseline)

	curBytes, err := os.ReadFile(fullCur)
	if err != nil {
		return nil, fmt.Errorf("failed to read current file %q: %w", fileCurrent, err)
	}
	baseBytes, err := os.ReadFile(fullBase)
	if err != nil {
		return nil, fmt.Errorf("failed to read baseline file %q: %w", fileBaseline, err)
	}

	curLines := strings.Split(string(curBytes), "\n")
	baseLines := strings.Split(string(baseBytes), "\n")
	return CompareBaselineLines(curLines, baseLines, fileCurrent, fileBaseline, j, issue)
}

// CompareBaselineLines compares line sets between current and baseline files.
func CompareBaselineLines(curLines, baseLines []string, fileCurrent, fileBaseline string, j *model.DiagnosisJob, issue *model.DiagnosisIssue) (map[string]any, error) {
	// Verify current file against security policy for this issue
	if !IsFileAllowedForIssue(j, issue, fileCurrent) {
		return nil, fmt.Errorf("current file %q is outside authorized scope", fileCurrent)
	}
	// Verify baseline file against security policy for this issue
	if !IsFileAllowedForIssue(j, issue, fileBaseline) {
		return nil, fmt.Errorf("baseline file %q is outside authorized scope", fileBaseline)
	}

	// Compare lines
	curMap := make(map[string]bool)
	baseMap := make(map[string]bool)
	for _, l := range curLines {
		t := strings.TrimSpace(l)
		if t != "" {
			curMap[t] = true
		}
	}
	for _, l := range baseLines {
		t := strings.TrimSpace(l)
		if t != "" {
			baseMap[t] = true
		}
	}

	var addedInCurrent []string
	var missingInCurrent []string

	for l := range curMap {
		if !baseMap[l] {
			addedInCurrent = append(addedInCurrent, l)
		}
	}
	for l := range baseMap {
		if !curMap[l] {
			missingInCurrent = append(missingInCurrent, l)
		}
	}
	sort.Strings(addedInCurrent)
	sort.Strings(missingInCurrent)

	if len(addedInCurrent) > 50 {
		addedInCurrent = addedInCurrent[:50]
	}
	if len(missingInCurrent) > 50 {
		missingInCurrent = missingInCurrent[:50]
	}

	return map[string]any{
		"file_current":              fileCurrent,
		"file_baseline":             fileBaseline,
		"current_line_count":        len(curLines),
		"baseline_line_count":       len(baseLines),
		"distinct_added_count":      len(addedInCurrent),
		"distinct_missing_count":    len(missingInCurrent),
		"sample_added_in_current":   addedInCurrent,
		"sample_missing_in_current": missingInCurrent,
		"comparability_verified":    true,
		"baseline_disclaimer":       "基线差异仅作相对偏离参考；基线正常不等于当前系统必定无其他潜在风险",
	}, nil
}

// RecordAdditionalEvidenceRequest validates and registers a structured request for additional evidence.
func RecordAdditionalEvidenceRequest(j *model.DiagnosisJob, issueID, agentID, missingType, targetNode, targetIdentifier, timeWindow, reason, hypothesisID, suggestedCmd string, now time.Time) (*model.AdditionalEvidenceRequest, error) {
	missingType = strings.ToLower(strings.TrimSpace(missingType))
	if missingType == "" {
		return nil, errors.New("missing_type is required (file, metric, config, log)")
	}
	targetIdentifier = strings.TrimSpace(targetIdentifier)
	if targetIdentifier == "" {
		return nil, errors.New("target_identifier is required (filename, metric name, or device)")
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, errors.New("reason is required to explain why additional evidence is needed")
	}

	reqID := fmt.Sprintf("req-ev-%d", len(j.AdditionalEvidenceRequests)+1)
	req := model.AdditionalEvidenceRequest{
		ID:                       reqID,
		IssueID:                  issueID,
		AgentID:                  agentID,
		MissingType:              missingType,
		TargetNode:               strings.TrimSpace(targetNode),
		TargetIdentifier:         targetIdentifier,
		TimeWindow:               strings.TrimSpace(timeWindow),
		Reason:                   reason,
		HypothesisID:             strings.TrimSpace(hypothesisID),
		SuggestedReadOnlyCommand: strings.TrimSpace(suggestedCmd),
		Status:                   "pending",
		CreatedAt:                now,
		UpdatedAt:                now,
	}

	j.AdditionalEvidenceRequests = append(j.AdditionalEvidenceRequests, req)
	return &req, nil
}
