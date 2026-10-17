package ai

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// QueryPeerLogResult 对端日志微窗口探查返回结构
type QueryPeerLogResult struct {
	ResolvedFile string                  `json:"resolved_file"`
	FullPath     string                  `json:"full_path"`
	MatchedLines []string                `json:"matched_lines"`
	StartLine    int64                   `json:"start_line"`
	EndLine      int64                   `json:"end_line"`
	TotalMatches int                     `json:"total_matches"`
	Notice       string                  `json:"notice,omitempty"`
	Evidences    []model.PeerLogEvidence `json:"evidences,omitempty"`
	Observation  string                  `json:"observation"`
}

type peerMatchedLine struct {
	lineNum   int64
	text      string
	t         time.Time
	hasTime   bool
	isWarning bool
}

func extractLineTime(lineStr string) (time.Time, bool) {
	if m := timestampRegex.FindStringSubmatch(lineStr); len(m) > 1 {
		if t, ok := parseLogTimeToTime(m[1]); ok {
			return t, true
		}
	}
	return parseLogTimeToTime(lineStr)
}

// QueryPeerLog 执行跨节点/跨文件微时间窗口探查
// 具备沙箱安全校验、时钟漂移 (Clock Skew) 自适应扩窗 (±30s -> ±60s -> 最近异常) 与行数上限保护 (Max 10 行)
func QueryPeerLog(
	archivePath string,
	index *ArchiveNodeIndex,
	target string,
	timestampStr string,
	windowSec int,
	keyword string,
	preferredComponent string,
	archiveIDs ...string,
) (*QueryPeerLogResult, error) {
	if strings.TrimSpace(archivePath) == "" {
		return nil, fmt.Errorf("归档解压路径为空，无法进行跨文件关联")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, fmt.Errorf("探查目标标识为空")
	}

	if index == nil {
		var err error
		index, err = BuildArchiveNodeIndex(archivePath)
		if err != nil {
			return nil, fmt.Errorf("构建归档节点索引失败: %w", err)
		}
	}

	// 1. 解析目标标识到物理日志文件
	relPath, score := index.ResolveTargetToFile(target, preferredComponent)
	if relPath == "" || score <= 0 {
		return nil, fmt.Errorf("无法在归档中定位与目标 [%s] 相关的日志文件", target)
	}

	fullPath := filepath.Join(archivePath, relPath)

	// 2. 沙箱安全校验 (防止跨目录逃逸)
	if !model.IsSafeSubpath(archivePath, fullPath) {
		return nil, fmt.Errorf("安全拦截: 目标文件 [%s] 超出归档沙箱范围", relPath)
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return nil, fmt.Errorf("无法读取目标文件 [%s]: %w", relPath, err)
	}
	defer f.Close()

	// 3. 参数归一化与微窗口约束 (5s ~ 60s，默认 30s)
	if windowSec <= 0 {
		windowSec = 30
	} else if windowSec < 5 {
		windowSec = 5
	} else if windowSec > 60 {
		windowSec = 60
	}

	targetTime, hasTargetTime := parseLogTimeToTime(strings.TrimSpace(timestampStr))
	lowerKeyword := strings.ToLower(strings.TrimSpace(keyword))

	// 4. 单遍扫描目标对端日志文件
	scanner := bufio.NewScanner(f)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	var allScanned []peerMatchedLine
	var inWindowMatches []peerMatchedLine
	var lastInWindow bool
	var curLineNum int64 = 0

	windowDuration := time.Duration(windowSec) * time.Second

	for scanner.Scan() {
		curLineNum++
		lineBytes := scanner.Bytes()
		lineStr := string(lineBytes)
		trimmed := bytes.TrimSpace(lineBytes)
		if len(trimmed) == 0 {
			continue
		}

		lineTime, ok := extractLineTime(lineStr)
		isWarnOrErr := hasExplicitLogLevel(trimmed) && (bytes.Contains(trimmed, []byte("ERR")) ||
			bytes.Contains(trimmed, []byte("err")) ||
			bytes.Contains(trimmed, []byte("WARN")) ||
			bytes.Contains(trimmed, []byte("warn")) ||
			bytes.Contains(trimmed, []byte("FATAL")) ||
			bytes.Contains(trimmed, []byte("fatal")) ||
			bytes.Contains(trimmed, []byte("CRIT")) ||
			bytes.Contains(trimmed, []byte("crit")))

		entry := peerMatchedLine{
			lineNum:   curLineNum,
			text:      lineStr,
			t:         lineTime,
			hasTime:   ok,
			isWarning: isWarnOrErr,
		}

		// 保留最多前/后各 500 行用于近邻兜底，防止内存过大
		if len(allScanned) < 1000 {
			allScanned = append(allScanned, entry)
		}

		// 检查关键词匹配 (若指定)
		matchesKeyword := true
		if lowerKeyword != "" {
			matchesKeyword = strings.Contains(strings.ToLower(lineStr), lowerKeyword)
		}

		if hasTargetTime && ok {
			diff := lineTime.Sub(targetTime)
			if diff < 0 {
				diff = -diff
			}
			if diff <= windowDuration {
				lastInWindow = true
				if matchesKeyword {
					inWindowMatches = append(inWindowMatches, entry)
				}
			} else {
				lastInWindow = false
			}
		} else if lastInWindow && isMultilineContinuation(trimmed) {
			// 多行堆栈延续
			if matchesKeyword {
				inWindowMatches = append(inWindowMatches, entry)
			}
		} else if !hasTargetTime && matchesKeyword {
			// 若无时间戳限制，纯基于关键词匹配
			inWindowMatches = append(inWindowMatches, entry)
		}
	}

	notice := ""
	finalMatches := inWindowMatches

	// 5. 跨节点时钟偏移 (Clock Skew) 空结果自适应扩窗兜底
	if len(finalMatches) == 0 && hasTargetTime && len(allScanned) > 0 {
		// 5.1 扩窗至硬上限 ±60s
		expandedDuration := 60 * time.Second
		for _, entry := range allScanned {
			if entry.hasTime {
				diff := entry.t.Sub(targetTime)
				if diff < 0 {
					diff = -diff
				}
				if diff <= expandedDuration {
					if lowerKeyword == "" || strings.Contains(strings.ToLower(entry.text), lowerKeyword) {
						finalMatches = append(finalMatches, entry)
					}
				}
			}
		}

		if len(finalMatches) > 0 {
			notice = fmt.Sprintf("微时间窗口 ±%ds 内无匹配日志，已自适应触发时钟偏移(Clock Skew)扩窗至 ±60s 命中 %d 条线索", windowSec, len(finalMatches))
		} else {
			// 5.2 若 ±60s 仍无结果，就近取距离目标时间最近的 5 条异常/关键日志
			type cand struct {
				entry peerMatchedLine
				diff  time.Duration
			}
			var cands []cand
			for _, entry := range allScanned {
				if entry.hasTime {
					d := entry.t.Sub(targetTime)
					if d < 0 {
						d = -d
					}
					cands = append(cands, cand{entry: entry, diff: d})
				} else if entry.isWarning {
					cands = append(cands, cand{entry: entry, diff: 24 * time.Hour})
				}
			}

			// 按时间距离和警告优先级排序
			sort.Slice(cands, func(i, j int) bool {
				if cands[i].entry.isWarning && !cands[j].entry.isWarning {
					return true
				}
				if !cands[i].entry.isWarning && cands[j].entry.isWarning {
					return false
				}
				return cands[i].diff < cands[j].diff
			})

			limit := 5
			if len(cands) < limit {
				limit = len(cands)
			}
			for i := 0; i < limit; i++ {
				finalMatches = append(finalMatches, cands[i].entry)
			}

			// 恢复按物理行号递增排序
			sort.Slice(finalMatches, func(i, j int) bool {
				return finalMatches[i].lineNum < finalMatches[j].lineNum
			})

			if len(finalMatches) > 0 {
				notice = fmt.Sprintf("时钟偏移较大 (超出 ±60s)，已自适应检索对端最邻近的 %d 条关键异常线索兜底", len(finalMatches))
			}
		}
	}

	// 6. 截断保护: 最多返回 10 行日志，卡死 Token 膨胀
	totalMatches := len(finalMatches)
	if len(finalMatches) > 10 {
		finalMatches = finalMatches[:10]
	}

	matchedLinesText := make([]string, 0, len(finalMatches))
	evidences := make([]model.PeerLogEvidence, 0, len(finalMatches))
	var startLine int64 = 0
	var endLine int64 = 0

	var obsSb strings.Builder
	obsSb.WriteString(fmt.Sprintf("[Observation: Target=%s File=%s TotalMatches=%d", target, relPath, totalMatches))
	if notice != "" {
		obsSb.WriteString(" Notice=\"" + notice + "\"")
	}
	obsSb.WriteString("]\n")

	if len(finalMatches) == 0 {
		obsSb.WriteString("未在指定时间窗口内检索到相关日志行。\n")
	} else {
		startLine = finalMatches[0].lineNum
		endLine = finalMatches[len(finalMatches)-1].lineNum

		archiveID := ""
		if len(archiveIDs) > 0 {
			archiveID = archiveIDs[0]
		}
		var fileVer string
		if fi, sErr := os.Stat(fullPath); sErr == nil {
			fileVer = fmt.Sprintf("%d_%d", fi.Size(), fi.ModTime().UnixNano())
		}
		canonicalPath := relPath
		if target != "" && !strings.Contains(relPath, target) {
			canonicalPath = target + "/" + relPath
		}

		for _, m := range finalMatches {
			level := "INFO"
			if m.isWarning {
				level = "WARN"
			}
			ts := ""
			if m.hasTime {
				ts = m.t.Format("2006-01-02 15:04:05.000000")
			}
			evID := GenerateEvidenceIDWithArchive(archiveID, canonicalPath, m.lineNum, m.lineNum, fileVer)
			lineFmt := fmt.Sprintf("[证据: %s] L%d: %s", evID, m.lineNum, m.text)
			matchedLinesText = append(matchedLinesText, lineFmt)
			obsSb.WriteString(lineFmt)
			obsSb.WriteString("\n")

			evidences = append(evidences, model.PeerLogEvidence{
				EvidenceID: evID,
				NodeID:     target,
				RelPath:    relPath,
				LineNumber: m.lineNum,
				Timestamp:  ts,
				Level:      level,
				Content:    m.text,
			})
		}
	}

	return &QueryPeerLogResult{
		ResolvedFile: relPath,
		FullPath:     fullPath,
		MatchedLines: matchedLinesText,
		StartLine:    startLine,
		EndLine:      endLine,
		TotalMatches: totalMatches,
		Notice:       notice,
		Evidences:    evidences,
		Observation:  obsSb.String(),
	}, nil
}

// ListArchiveNodes 获取归档中所有已发现节点与主要组件日志拓扑
// 标记为轻量元数据查询，不消耗下钻 Hop 额度
func ListArchiveNodes(archivePath string, index *ArchiveNodeIndex) (string, error) {
	if strings.TrimSpace(archivePath) == "" {
		return "", fmt.Errorf("归档解压路径为空")
	}
	if index == nil {
		var err error
		index, err = BuildArchiveNodeIndex(archivePath)
		if err != nil {
			return "", err
		}
	}
	summary := index.GetTopologySummary(30)
	var sb strings.Builder
	sb.WriteString("[Observation: ListArchiveNodes Summary]\n")
	sb.WriteString(summary)
	return sb.String(), nil
}
