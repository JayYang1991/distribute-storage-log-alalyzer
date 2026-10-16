package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// ValidateSafePath 检查目标文件是否物理上完全属于归档解压目录，严防软链接逃逸与 .. 越权
func ValidateSafePath(archiveExtractDir, userPath string) (string, error) {
	cleanDir := filepath.Clean(archiveExtractDir)
	if cleanDir == "" || cleanDir == "." {
		return "", fmt.Errorf("归档解压根目录无效")
	}

	target := filepath.Join(cleanDir, filepath.Clean(userPath))

	// 1. 相对路径前缀校验
	rel, err := filepath.Rel(cleanDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("路径越权访问: %s", userPath)
	}

	// 2. 解析真实的物理符号链接，严防软链接逃逸至外部敏感目录
	evalDir, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		evalDir = cleanDir
	}

	evalTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		// 如果文件尚未创建或不存在，验证其父目录真实物理路径
		parentEval, pErr := filepath.EvalSymlinks(filepath.Dir(target))
		if pErr != nil || (!strings.HasPrefix(parentEval, evalDir) && parentEval != evalDir) {
			return "", fmt.Errorf("非法软链接逃逸路径: %s", userPath)
		}
		evalTarget = target
	}

	if !strings.HasPrefix(evalTarget, evalDir) && evalTarget != evalDir {
		return "", fmt.Errorf("软链接指向外部未授权区域: %s -> %s", userPath, evalTarget)
	}

	return evalTarget, nil
}

// ReadLogWindow 读取指定日志文件的局部窗口 (最多读取 80 行，防止撑爆上下文)
func ReadLogWindow(archiveExtractDir, relPath string, startLine, endLine int) (string, error) {
	if startLine <= 0 {
		startLine = 1
	}
	if endLine < startLine {
		endLine = startLine + 40
	}
	// 硬上限 80 行
	if endLine-startLine > 80 {
		endLine = startLine + 80
	}

	realPath, err := ValidateSafePath(archiveExtractDir, relPath)
	if err != nil {
		return "", err
	}

	f, err := os.Open(realPath)
	if err != nil {
		return "", fmt.Errorf("无法打开日志文件: %w", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	currentLine := 0
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 文件: %s (行号: L%d - L%d) ===\n", filepath.Base(relPath), startLine, endLine))

	captured := 0
	for scanner.Scan() {
		currentLine++
		if currentLine < startLine {
			continue
		}
		if currentLine > endLine {
			break
		}

		line := scanner.Text()
		if len([]rune(line)) > 200 {
			line = string([]rune(line)[:200]) + "..."
		}
		sb.WriteString(fmt.Sprintf("L%d: %s\n", currentLine, line))
		captured++
	}

	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("读取日志流发生错误: %w", err)
	}

	if captured == 0 {
		return fmt.Sprintf("=== 文件: %s (未检索到指定行号 L%d-L%d 范围内的日志) ===", filepath.Base(relPath), startLine, endLine), nil
	}

	return strings.TrimSpace(sb.String()), nil
}

// SearchLogPattern 在日志文件中检索指定关键字或正则表达式
// 严格具备：1500ms 超时限制、每 1000 行主动检查 ctx.Err()、最大匹配 20 条、单行 200 字符截断、总字符 3000 限制
func SearchLogPattern(ctx context.Context, archiveExtractDir, relPath, pattern string, maxMatches int) (string, error) {
	if strings.TrimSpace(pattern) == "" {
		return "", fmt.Errorf("检索 pattern 不能为空")
	}
	if maxMatches <= 0 {
		maxMatches = 10
	} else if maxMatches > 20 {
		maxMatches = 20
	}

	realPath, err := ValidateSafePath(archiveExtractDir, relPath)
	if err != nil {
		return "", err
	}

	// 1.5 秒硬超时控制
	searchCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	reg, regErr := regexp.Compile("(?i)" + pattern)

	f, err := os.Open(realPath)
	if err != nil {
		return "", fmt.Errorf("无法打开日志文件: %w", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	lineNum := 0
	matchedCount := 0

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 日志检索结果: %s (匹配规则: %s, 上限: %d 条) ===\n", filepath.Base(relPath), pattern, maxMatches))

	for scanner.Scan() {
		lineNum++

		// 每 1000 行显式检查一次 context 是否已超时或取消，立刻退出循环释放句柄
		if lineNum%1000 == 0 {
			if err := searchCtx.Err(); err != nil {
				sb.WriteString(fmt.Sprintf("> ⚠️ [探针提示] 文件扫描耗时达 1500ms 上限，已提前截断保护。共检索至 L%d 行。\n", lineNum))
				break
			}
		}

		line := scanner.Text()
		matched := false
		if regErr == nil {
			matched = reg.MatchString(line)
		} else {
			matched = strings.Contains(strings.ToLower(line), strings.ToLower(pattern))
		}

		if matched {
			matchedCount++
			if len([]rune(line)) > 200 {
				line = string([]rune(line)[:200]) + "..."
			}
			sb.WriteString(fmt.Sprintf("L%d: %s\n", lineNum, line))

			// 防撑爆：若结果文本已超过 3000 字符或达到上限条数，立刻退出
			if matchedCount >= maxMatches || sb.Len() >= 3000 {
				if matchedCount >= maxMatches {
					sb.WriteString(fmt.Sprintf("> *[已达到最大匹配数 %d 条，后续匹配已自动截断]*\n", maxMatches))
				}
				break
			}
		}
	}

	if matchedCount == 0 {
		return fmt.Sprintf("=== 日志检索结果: %s ===\n未检索到包含 '%s' 的日志行 (已扫描 %d 行)", filepath.Base(relPath), pattern, lineNum), nil
	}

	return strings.TrimSpace(sb.String()), nil
}

// InspectDeviceMetric 查询指定设备在诊断报告或指标中的历史异常详情
func InspectDeviceMetric(report *model.DiagnosisReport, deviceName string) (string, error) {
	if report == nil {
		return "未找到对应归档的诊断报告元数据", nil
	}
	target := strings.ToLower(strings.TrimSpace(deviceName))
	if target == "" {
		return "未指定有效的设备名", nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 设备指标与异常排查: %s ===\n", deviceName))

	foundCount := 0

	// 1. 检索模式突变异常
	for _, mut := range report.PatternMutations {
		mutText := strings.ToLower(mut.Pattern + " " + mut.SampleFile + " " + mut.SampleLog)
		if strings.Contains(mutText, target) {
			foundCount++
			sb.WriteString(fmt.Sprintf("- [模式突变 %s] 样本: `%s` (文件: `%s#L%d`), 频次激增: `%.1fx` (首次: %s, 峰值: %s)\n",
				mut.Level, mut.SampleLog, mut.SampleFile, mut.SampleLine, mut.SurgeRatio, mut.FirstSeen, mut.PeakTime))
			if foundCount >= 5 {
				break
			}
		}
	}

	// 2. 检索日志诊断事件中的设备关联
	for _, ev := range report.Events {
		evLower := strings.ToLower(ev.MatchedContent + " " + ev.Description + " " + ev.FilePath + " " + ev.RuleName)
		if strings.Contains(evLower, target) {
			foundCount++
			lineInfo := ""
			if ev.LineNumber > 0 {
				lineInfo = fmt.Sprintf(" (%s#L%d)", filepath.Base(ev.FilePath), ev.LineNumber)
			}
			desc := ev.Description
			if desc == "" {
				desc = ev.MatchedContent
			}
			if len([]rune(desc)) > 100 {
				desc = string([]rune(desc)[:100]) + "..."
			}
			ruleInfo := ""
			if ev.RuleName != "" {
				ruleInfo = fmt.Sprintf(" %s", ev.RuleName)
			}
			sb.WriteString(fmt.Sprintf("- [事件 %s%s]%s: %s\n", ev.Severity, ruleInfo, lineInfo, desc))
			if foundCount >= 10 {
				break
			}
		}
	}

	if foundCount == 0 {
		return fmt.Sprintf("=== 设备指标与异常排查: %s ===\n诊断报告中未发现该设备的直接严重指标突变或异常事件。", deviceName), nil
	}

	return strings.TrimSpace(sb.String()), nil
}

// RenderSREToolsPrompt 构建注入给大模型的 SRE 工具箱说明
func RenderSREToolsPrompt(enabled bool) string {
	if !enabled {
		return "### 【工具探针状态】\n当前探针调用已达到最大轮次上限或已关闭，请直接综合已知证据输出最终诊断结论与操作指导，请勿再次调用 Action。\n\n"
	}

	var sb strings.Builder
	sb.WriteString("### 【按需只读 SRE 探针工具箱 (ReAct Tools)】\n")
	sb.WriteString("如需进一步查证日志上下文或设备状态，你可在回答中按 ReAct 协议调用以下工具：\n\n")

	sb.WriteString("1. `read_log_window`：查看目标日志指定行号范围的上下文窗口 (单次最多 80 行)\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"start_line\": 100, \"end_line\": 140}`\n\n")

	sb.WriteString("2. `search_log_pattern`：在指定日志中检索关键字或正则表达式 (自动限速限流)\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"pattern\": \"heartbeat|timeout\", \"max_matches\": 10}`\n\n")

	sb.WriteString("3. `inspect_device_metric`：查询特定磁盘或 OSD 节点的指标突变与异常事件\n")
	sb.WriteString("   参数：`{\"device_name\": \"osd.0\" 或 \"/dev/sdb\"}`\n\n")

	sb.WriteString("#### 交互协议规范：\n")
	sb.WriteString("Thought: 思考是否需要查证底层日志或设备指标\n")
	sb.WriteString("Action: 工具名 (read_log_window, search_log_pattern, inspect_device_metric)\n")
	sb.WriteString("Action Input: JSON 格式参数\n")
	sb.WriteString("Observation: [系统将回传客观排查事实]\n")
	sb.WriteString("... (最多连续调用 3 次)\n")
	sb.WriteString("Thought: 证据已充分\n")
	sb.WriteString("Final Answer: [输出最终完整的诊断结论与排查命令]\n\n")

	return sb.String()
}

// ExecuteSRETool 执行指定工具并返回 Observation 结果
func ExecuteSRETool(
	ctx context.Context,
	archiveExtractDir string,
	report *model.DiagnosisReport,
	action string,
	actionInput string,
) string {
	cleanAction := strings.ToLower(strings.TrimSpace(action))

	switch cleanAction {
	case "read_log_window":
		var p struct {
			FilePath  string `json:"file_path"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := ReadLogWindow(archiveExtractDir, p.FilePath, p.StartLine, p.EndLine)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	case "search_log_pattern":
		var p struct {
			FilePath   string `json:"file_path"`
			Pattern    string `json:"pattern"`
			MaxMatches int    `json:"max_matches"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := SearchLogPattern(ctx, archiveExtractDir, p.FilePath, p.Pattern, p.MaxMatches)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	case "inspect_device_metric":
		var p struct {
			DeviceName string `json:"device_name"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := InspectDeviceMetric(report, p.DeviceName)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	default:
		return fmt.Sprintf("[Observation Error: 未知工具 '%s']", action)
	}
}
