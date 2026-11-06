package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"fmt"
	"sort"
	"strings"
)

const maxPrefetchBytes int64 = 500 << 20

type preflightInput struct {
	File string `json:"file"`
	Size int64  `json:"size_bytes"`
}

type preflightPlan struct {
	Entries    []preflightInput `json:"entries"`
	HasMore    bool             `json:"has_more"`
	NextOffset int              `json:"next_offset"`
}

// Catalog entries always come from the authenticated, stage-scoped server tool.
// Expand directories/globs without guessing between equal basenames.
func (c *Client) configuredPrefetchInputs(ctx context.Context, t diagnosis.Task, patterns []string, emit func(string)) []preflightInput {
	var catalog []preflightInput
	loaded := false
	loadCatalog := func() []preflightInput {
		if loaded {
			return catalog
		}
		loaded = true
		for offset := 0; ctx.Err() == nil; {
			var plan preflightPlan
			err := c.call(ctx, "tool", map[string]any{"job_id": t.JobID, "run_id": t.Run.ID, "tool": diagnosis.ToolRequest{Name: "plan_log_analysis", Offset: offset, Limit: 100}}, &plan)
			if err != nil {
				emit(fmt.Sprintf("[PRECHECK] 授权目录展开未完成：%v；剩余文件需按需读取，不能视为全部已下载。\n", err))
				break
			}
			catalog = append(catalog, plan.Entries...)
			if !plan.HasMore {
				break
			}
			if plan.NextOffset <= offset {
				emit("[PRECHECK] 授权目录分页游标未前进，停止预下载发现；剩余文件需按需读取。\n")
				break
			}
			offset = plan.NextOffset
		}
		return catalog
	}
	var result []preflightInput
	seen := map[string]bool{}
	add := func(file preflightInput) {
		if file.File != "" && !seen[file.File] {
			result = append(result, file)
			seen[file.File] = true
		}
	}
	for _, raw := range patterns {
		if ctx.Err() != nil {
			break
		}
		pattern := strings.TrimPrefix(strings.TrimSpace(raw), "./")
		if pattern == "" {
			continue
		}
		wildcard := strings.ContainsAny(pattern, "*?")
		if !wildcard {
			var plan preflightPlan
			err := c.call(ctx, "tool", map[string]any{"job_id": t.JobID, "run_id": t.Run.ID, "tool": diagnosis.ToolRequest{Name: "plan_log_analysis", File: pattern, Limit: 1}}, &plan)
			if err != nil {
				emit(fmt.Sprintf("[PRECHECK] %s 路径规划失败：%v，未预下载。\n", pattern, err))
				continue
			}
			if len(plan.Entries) == 1 && plan.Entries[0].File == pattern {
				add(plan.Entries[0])
				continue
			}
			if len(plan.Entries) > 0 {
				emit(fmt.Sprintf("[PRECHECK] %s 未确认唯一完整路径，未预下载；请查看目录后选择。\n", pattern))
				continue
			}
		}
		matches := 0
		for _, file := range loadCatalog() {
			matched := diagnosis.MatchFilePattern(pattern, file.File)
			if !wildcard {
				matched = strings.HasPrefix(file.File, strings.TrimSuffix(pattern, "/")+"/")
			}
			if matched {
				add(file)
				matches++
			}
		}
		emit(fmt.Sprintf("[PRECHECK] %s 授权目录/规则展开匹配 %d 个文件。\n", pattern, matches))
	}
	sort.Slice(result, func(i, j int) bool { return result[i].File < result[j].File })
	return result
}

func fitsPrefetchLimits(size, used, singleLimit, totalLimit int64) bool {
	if size < 0 || used < 0 {
		return false
	}
	if singleLimit > 0 && size > singleLimit {
		return false
	}
	if totalLimit > 0 && (used > totalLimit || size > totalLimit-used) {
		return false
	}
	return true
}

func fitsPrefetchBudget(size, used int64) bool {
	return fitsPrefetchLimits(size, used, maxPrefetchBytes, maxPrefetchBytes)
}
