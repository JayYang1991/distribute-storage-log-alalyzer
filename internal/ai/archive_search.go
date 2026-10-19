package ai

import (
	"context"
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

func searchToolArchive(ctx context.Context, env *ToolEnvironment, q model.SearchQuery) (string, []model.CopilotEvidenceItem, error) {
	if env.SearchService == nil {
		return SearchArchiveLogsWithQuery(ctx, env.ExtractDir, q)
	}
	if len(q.NormalizedTerms()) == 0 && strings.TrimSpace(q.Level) == "" {
		return "", nil, fmt.Errorf("全包日志检索必须至少指定 keyword/terms 或 level 参数")
	}
	q.ArchiveID = env.ArchiveID
	q.Page = 1
	q.PageSize = q.Limit
	if q.PageSize <= 0 {
		q.PageSize = 10
	}
	if q.PageSize > 20 {
		q.PageSize = 20
	}
	q.Limit = q.PageSize
	resp, err := env.SearchService.SearchArchive(ctx, env.CurrentUser, env.ArchiveID, q)
	if err != nil {
		return "", nil, err
	}
	if resp == nil {
		return "", nil, fmt.Errorf("日志检索服务未返回结果")
	}
	var text strings.Builder
	fmt.Fprintf(&text, "=== 全包日志检索 (命中总数: %d 条, 检索耗时: %dms) ===\n", resp.TotalHits, resp.CostMS)
	if resp.TotalHits == 0 {
		text.WriteString("未检索到符合条件的日志\n")
	}
	var evidence []model.CopilotEvidenceItem
	for i, hit := range resp.Hits {
		if i >= q.PageSize {
			break
		}
		content := []rune(hit.Content)
		if len(content) > 200 {
			content = append(content[:200], []rune("...")...)
		}
		fmt.Fprintf(&text, "[出处: %s#L%d] [%s] %s: %s\n", hit.FilePath, hit.LineNumber, hit.Level, hit.Timestamp, string(content))
		evidence = append(evidence, model.CopilotEvidenceItem{
			EvidenceID: fmt.Sprintf("ev_search_%d_%d", time.Now().UnixNano(), i),
			FilePath:   hit.FilePath, LineStart: hit.LineNumber, LineEnd: hit.LineNumber,
			RawText: []string{hit.Content}, Timestamp: hit.Timestamp, Confidence: "verified_fact",
		})
		if text.Len() >= 3500 {
			break
		}
	}
	return text.String(), evidence, nil
}
