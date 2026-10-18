package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"dist-log-analyzer/internal/model"
)

type perfNativeParser struct{}

func (p *perfNativeParser) ID() string {
	return "native:perf"
}

func (p *perfNativeParser) Name() string {
	return "Go 原生 perf 火焰图引擎 (内置)"
}

func (p *perfNativeParser) Description() string {
	return "内核级高性能流式解析 Linux perf script、折叠栈及 perf.data 采样，自动聚合调用树并生成全交互式火焰图"
}

func (p *perfNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	fLower := strings.ToLower(filePath)
	if strings.Contains(fLower, "perf") || strings.Contains(fLower, "stackcollapse") || strings.HasSuffix(fLower, ".folded") {
		return true
	}
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:perf" || rule.ID == "chart_script_perf_default" {
		return true
	}

	rNameLower := strings.ToLower(rule.Name + " " + rule.Description)
	if strings.Contains(rNameLower, "perf") || strings.Contains(rNameLower, "flamegraph") || strings.Contains(rNameLower, "火焰图") {
		return true
	}
	return false
}

func init() {
	RegisterNativeParser(&perfNativeParser{})
}

// frameItem 内部临时表示一个调用帧
type frameItem struct {
	name   string
	module string
}

// rawStack 记录单次采样的调用链路与权重
type rawStack struct {
	frames []frameItem
	count  int64
}

// ParseStream 流式解析 perf 文件
func (p *perfNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	file, err := os.Open(pCtx.TargetFilePath)
	if err != nil {
		return nil, fmt.Errorf("无法打开 perf 文件: %w", err)
	}
	defer file.Close()

	// 1. 嗅探是否为二进制 perf.data 文件 (魔数 PERFILE2)
	header := make([]byte, 8)
	n, _ := file.ReadAt(header, 0)
	if n >= 8 && string(header[:8]) == "PERFILE2" {
		// 检查系统是否安装 perf 工具
		perfBin, lookErr := exec.LookPath("perf")
		if lookErr != nil {
			return nil, fmt.Errorf("检测到二进制 perf.data 文件。当前宿主环境未安装 Linux perf 命令行工具，无法自动执行 perf script 转储。\n建议在采集端机器执行 'perf script -i perf.data > perf.script' 导出为文本格式后再行展示")
		}

		ctxChild, cancelChild := context.WithCancel(ctx)
		defer cancelChild()

		cmd := exec.CommandContext(ctxChild, perfBin, "script", "-i", pCtx.TargetFilePath)
		cmd.WaitDelay = 3 * time.Second
		stdout, pipeErr := cmd.StdoutPipe()
		if pipeErr != nil {
			return nil, fmt.Errorf("创建 perf script 管道失败: %w", pipeErr)
		}
		stderrBuf := newBoundedBuffer(64 * 1024)
		cmd.Stderr = stderrBuf

		if startErr := cmd.Start(); startErr != nil {
			return nil, fmt.Errorf("启动 perf script 转换失败: %w", startErr)
		}

		parseResp, parseErr := parsePerfStream(ctxChild, stdout)
		_ = stdout.Close()

		if parseErr != nil {
			cancelChild()
			waitErr := cmd.Wait()
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if waitErr != nil {
				stderrStr := strings.TrimSpace(stderrBuf.String())
				if len(stderrStr) > 512 {
					stderrStr = stderrStr[:512] + "..."
				}
				if stderrStr != "" {
					return nil, fmt.Errorf("perf script 执行失败 (%w): %s", waitErr, stderrStr)
				}
				return nil, fmt.Errorf("perf script 执行失败: %w", waitErr)
			}
			return nil, parseErr
		}

		waitErr := cmd.Wait()
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if waitErr != nil {
			stderrStr := strings.TrimSpace(stderrBuf.String())
			if len(stderrStr) > 512 {
				stderrStr = stderrStr[:512] + "..."
			}
			if stderrStr != "" {
				return nil, fmt.Errorf("perf script 执行失败 (%w): %s", waitErr, stderrStr)
			}
			return nil, fmt.Errorf("perf script 执行失败: %w", waitErr)
		}

		return parseResp, nil
	}

	// 2. 文本格式流式解析
	_, _ = file.Seek(0, io.SeekStart)
	return parsePerfStream(ctx, file)
}

type boundedBuffer struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func newBoundedBuffer(max int) *boundedBuffer {
	return &boundedBuffer{max: max}
}

func (b *boundedBuffer) Write(p []byte) (n int, err error) {
	n = len(p)
	if b.buf.Len() < b.max {
		rem := b.max - b.buf.Len()
		if len(p) <= rem {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:rem])
			b.overflow = true
		}
	} else {
		b.overflow = true
	}
	return n, nil
}

func (b *boundedBuffer) String() string {
	s := b.buf.String()
	if b.overflow {
		s += "... (stderr output truncated)"
	}
	return s
}

// perfHeaderRegex 匹配 perf script 样本头部:
//
//	swapper     0 [000] 12345.678901:   1000000 cpu-clock:
//	fio  1234 [001] 12345.679100:   1000000 cpu-clock:
//
// fio 1234/5678 12345.679100: cycles:ppp:
// node 1234 12345.678901: cycles:
var (
	perfHeaderRegex = regexp.MustCompile(`^\s*(\S.*?)\s+(\d+(?:/\d+)?)\s+(?:\[\d+\]\s+)?(?:\d+(?:\.\d+)?:\s+)?(?:\d+\s+)?([a-zA-Z0-9_\-:]+:)\s*$`)
	addrModuleRegex = regexp.MustCompile(`^(?:0x)?[0-9a-fA-F]+\s+(\S.*?)(?:\s+\((.*?)\))?$`)
)

func safeAddInt64(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, fmt.Errorf("perf 采样计数累加溢出 (int64 overflow: %d + %d)", a, b)
	}
	return a + b, nil
}

func matchPerfHeader(rawLine string) (comm, event string, ok bool) {
	if len(rawLine) > 0 && rawLine[0] == '\t' {
		return "", "", false
	}
	trimmed := strings.TrimSpace(rawLine)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", false
	}
	match := perfHeaderRegex.FindStringSubmatch(rawLine)
	if len(match) < 4 {
		return "", "", false
	}
	commCandidate := cleanSymbolName(match[1])
	if commCandidate == "" {
		return "", "", false
	}
	// 若行首有缩进且第一项为十六进制地址，则为栈帧而非 Header
	if len(rawLine) > 0 && (rawLine[0] == ' ' || rawLine[0] == '\t') {
		parts := strings.Fields(trimmed)
		if len(parts) > 0 && isHexAddr(parts[0]) {
			return "", "", false
		}
	}
	evt := strings.Trim(match[3], ":")
	return commCandidate, evt, true
}

func isLikelyCollapsedLine(rawLine string) bool {
	trimmed := strings.TrimSpace(rawLine)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return false
	}
	idx := strings.LastIndexAny(trimmed, " \t")
	if idx == -1 {
		return strings.Contains(trimmed, ";")
	}
	stackPart := strings.TrimSpace(trimmed[:idx])
	if strings.Contains(stackPart, ";") {
		return true
	}
	// 单帧折叠栈：如 "app 100"，排除 header 及地址
	if _, _, isH := matchPerfHeader(rawLine); isH || isHexAddr(stackPart) || strings.HasPrefix(rawLine, "\t") || strings.HasPrefix(rawLine, "    ") {
		return false
	}
	countPart := strings.TrimSpace(trimmed[idx+1:])
	if _, err := strconv.ParseInt(countPart, 10, 64); err == nil {
		return true
	}
	return false
}

// parsePerfStream 核心流式解析逻辑
func parsePerfStream(ctx context.Context, r io.Reader) (*model.ChartDataResponse, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	scanner := bufio.NewScanner(r)
	// 允许扫描超长栈深度单行 (最高 1MB 单行缓冲区)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024)

	var stacks []rawStack
	var currentComm string
	var currentFrames []frameItem
	var currentEvent string
	var detectedEvent string
	ignoredEvents := make(map[string]int)
	isCollapsedFormat := false
	checkedFormat := false
	hasActiveSample := false

	// 处理已收集的单块 perf script 样本
	flushPerfBlock := func() {
		if !hasActiveSample || len(currentFrames) == 0 {
			currentFrames = currentFrames[:0]
			hasActiveSample = false
			return
		}
		// 校验混合事件：若样本事件与 detectedEvent 不一致，则过滤并记录
		if currentEvent != "" && detectedEvent != "" && currentEvent != detectedEvent {
			ignoredEvents[currentEvent]++
			currentFrames = currentFrames[:0]
			hasActiveSample = false
			return
		}

		// perf script 格式输出的调用栈通常为 Leaf-first (当前函数在最上方，调用者在下方)
		// 火焰图需要 Root-first (根进程 -> main -> 调用者 -> 叶子)，因此需要逆序
		n := len(currentFrames)
		reversed := make([]frameItem, 0, n+1)
		commName := currentComm
		if commName == "" {
			commName = "all"
		}
		reversed = append(reversed, frameItem{name: commName, module: "process"})
		for i := n - 1; i >= 0; i-- {
			f := currentFrames[i]
			if f.name == "" || f.name == "[unknown]" || f.name == "[unknown] ([unknown])" {
				continue
			}
			reversed = append(reversed, f)
		}

		if len(reversed) > 1 {
			stacks = append(stacks, rawStack{
				frames: reversed,
				count:  1,
			})
		}
		currentFrames = currentFrames[:0]
		hasActiveSample = false
	}

	for scanner.Scan() {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		rawLine := scanner.Text()
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			if !isCollapsedFormat && hasActiveSample {
				flushPerfBlock()
			}
			continue
		}

		// 忽略注释行
		if strings.HasPrefix(trimmed, "#") {
			continue
		}

		// 格式探测
		if !checkedFormat {
			if isLikelyCollapsedLine(rawLine) {
				isCollapsedFormat = true
				checkedFormat = true
			} else if _, _, isH := matchPerfHeader(rawLine); isH {
				isCollapsedFormat = false
				checkedFormat = true
			}
		}

		if isCollapsedFormat {
			// Brendan Gregg 折叠栈格式: func1;func2;func3 100 或 app 100
			idx := strings.LastIndexAny(trimmed, " \t")
			if idx == -1 {
				continue
			}

			stackPart := strings.TrimSpace(trimmed[:idx])
			countPart := strings.TrimSpace(trimmed[idx+1:])
			cnt, err := strconv.ParseInt(countPart, 10, 64)
			if err != nil || cnt <= 0 {
				// 严格拒绝非正整数、非法或溢出的权重
				continue
			}

			parts := strings.Split(stackPart, ";")
			frames := make([]frameItem, 0, len(parts))
			for _, p := range parts {
				cleaned := cleanSymbolName(p)
				if cleaned != "" {
					frames = append(frames, frameItem{name: cleaned})
				}
			}
			if len(frames) > 0 {
				stacks = append(stacks, rawStack{
					frames: frames,
					count:  cnt,
				})
			}
		} else {
			// perf script 标准多行格式
			if comm, evt, isHeader := matchPerfHeader(rawLine); isHeader {
				if hasActiveSample {
					flushPerfBlock()
				}
				currentComm = comm
				if evt != "" {
					currentEvent = evt
					if detectedEvent == "" {
						detectedEvent = evt
					}
				}
				hasActiveSample = true
				continue
			}

			// 仅在当前有活跃 Header/样本时才接受栈帧行，直接丢弃孤儿杂项
			if !hasActiveSample {
				continue
			}

			// 收集栈帧行:
			// ffffffff81064560 native_safe_halt ([kernel.kallsyms])
			// 或者直接包含符号名
			frame := parsePerfStackLine(trimmed)
			if frame.name != "" {
				currentFrames = append(currentFrames, frame)
			}
		}
	}
	if !isCollapsedFormat && hasActiveSample {
		flushPerfBlock()
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取 perf 文本流失败: %w", err)
	}

	if len(stacks) == 0 {
		return nil, fmt.Errorf("未在目标日志中解析到任何有效的 perf 调用栈采样数据")
	}

	// 3. 构建火焰图树结构 (Trie 聚合) 与统计指标
	return buildFlameGraphResponse(stacks, detectedEvent, ignoredEvents)
}

// cleanSymbolName 清洗并规范化符号名
func cleanSymbolName(sym string) string {
	s := strings.TrimSpace(sym)
	// 去除内联偏移, 如 do_sys_open+0x1b/0x30
	if plusIdx := strings.Index(s, "+0x"); plusIdx != -1 {
		s = s[:plusIdx]
	}
	// 去除末尾空括号
	s = strings.TrimSuffix(s, "()")
	return strings.TrimSpace(s)
}

// parsePerfStackLine 解析单行栈帧文本
func parsePerfStackLine(line string) frameItem {
	// 尝试匹配 "ffffffff81064560 func_name (module)"
	if m := addrModuleRegex.FindStringSubmatch(line); len(m) > 1 {
		sym := cleanSymbolName(m[1])
		mod := ""
		if len(m) > 2 {
			mod = strings.TrimSpace(m[2])
		}
		return frameItem{name: sym, module: mod}
	}

	// 降级拆分
	parts := strings.Fields(line)
	if len(parts) == 0 {
		return frameItem{}
	}

	// 如果第一段看起来像 16 进制地址
	startIdx := 0
	if isHexAddr(parts[0]) && len(parts) > 1 {
		startIdx = 1
	}

	sym := parts[startIdx]
	mod := ""
	for i := startIdx + 1; i < len(parts); i++ {
		p := parts[i]
		if strings.HasPrefix(p, "(") || strings.HasPrefix(p, "[") {
			mod = strings.Trim(p, "()[]")
			break
		}
	}

	return frameItem{
		name:   cleanSymbolName(sym),
		module: mod,
	}
}

func isHexAddr(s string) bool {
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		s = s[2:]
	}
	if len(s) < 4 {
		return false
	}
	for _, c := range s {
		if !unicode.Is(unicode.Hex_Digit, c) {
			return false
		}
	}
	return true
}

// trieNode 内部前缀树节点
type trieNode struct {
	name        string
	module      string
	value       int64
	self        int64
	childrenMap map[string]*trieNode
	children    []*trieNode
}

// buildFlameGraphResponse 将栈列表聚合为火焰图树与热点函数排行榜
func buildFlameGraphResponse(stacks []rawStack, eventName string, ignoredEvents map[string]int) (*model.ChartDataResponse, error) {
	rootTrie := &trieNode{
		name:        "all",
		childrenMap: make(map[string]*trieNode),
	}

	var totalSamples int64
	maxDepth := 0
	processSet := make(map[string]bool)

	// 热点函数统计
	hotFuncMap := make(map[string]*model.FlameGraphHotFunc)

	for _, s := range stacks {
		var err error
		totalSamples, err = safeAddInt64(totalSamples, s.count)
		if err != nil {
			return nil, err
		}
		curr := rootTrie
		curr.value, err = safeAddInt64(curr.value, s.count)
		if err != nil {
			return nil, err
		}

		if len(s.frames) > maxDepth {
			maxDepth = len(s.frames)
		}

		if len(s.frames) > 0 {
			processSet[s.frames[0].name] = true
		}

		visitedInStack := make(map[string]bool)

		for i, f := range s.frames {
			child, exists := curr.childrenMap[f.name]
			if !exists {
				child = &trieNode{
					name:        f.name,
					module:      f.module,
					childrenMap: make(map[string]*trieNode),
				}
				curr.childrenMap[f.name] = child
				curr.children = append(curr.children, child)
			}
			child.value, err = safeAddInt64(child.value, s.count)
			if err != nil {
				return nil, err
			}
			if child.module == "" && f.module != "" {
				child.module = f.module
			}

			// 如果是叶子节点，累计 self samples
			if i == len(s.frames)-1 {
				child.self, err = safeAddInt64(child.self, s.count)
				if err != nil {
					return nil, err
				}
			}

			// 热点函数统计
			hf, exists := hotFuncMap[f.name]
			if !exists {
				hf = &model.FlameGraphHotFunc{
					Name:   f.name,
					Module: f.module,
				}
				hotFuncMap[f.name] = hf
			}
			if hf.Module == "" && f.module != "" {
				hf.Module = f.module
			}

			if !visitedInStack[f.name] {
				hf.TotalSamples, err = safeAddInt64(hf.TotalSamples, s.count)
				if err != nil {
					return nil, err
				}
				visitedInStack[f.name] = true
			}
			if i == len(s.frames)-1 {
				hf.SelfSamples, err = safeAddInt64(hf.SelfSamples, s.count)
				if err != nil {
					return nil, err
				}
			}

			curr = child
		}
	}

	if totalSamples == 0 {
		return nil, fmt.Errorf("有效采样数总和为 0")
	}

	// 递归转换为对外 API 数据模型并计算占比
	var convertNode func(t *trieNode) *model.FlameGraphNode
	convertNode = func(t *trieNode) *model.FlameGraphNode {
		node := &model.FlameGraphNode{
			Name:        t.name,
			Value:       t.value,
			Self:        t.self,
			Module:      t.module,
			Percent:     mathRound2(float64(t.value) * 100.0 / float64(totalSamples)),
			SelfPercent: mathRound2(float64(t.self) * 100.0 / float64(totalSamples)),
		}

		// 按采样总值倒序排列子节点，确保火焰图大块居左、层级视觉规范
		sort.Slice(t.children, func(i, j int) bool {
			return t.children[i].value > t.children[j].value
		})

		for _, ch := range t.children {
			node.Children = append(node.Children, convertNode(ch))
		}
		return node
	}

	rootNode := convertNode(rootTrie)

	// 计算热点函数百分比并排序提取 Top 20
	hotList := make([]model.FlameGraphHotFunc, 0, len(hotFuncMap))
	for _, hf := range hotFuncMap {
		hf.SelfPercent = mathRound2(float64(hf.SelfSamples) * 100.0 / float64(totalSamples))
		hf.TotalPercent = mathRound2(float64(hf.TotalSamples) * 100.0 / float64(totalSamples))
		hotList = append(hotList, *hf)
	}

	// 优先按自身耗时(Self Samples)倒序，其次按总耗时(Total Samples)
	sort.Slice(hotList, func(i, j int) bool {
		if hotList[i].SelfSamples != hotList[j].SelfSamples {
			return hotList[i].SelfSamples > hotList[j].SelfSamples
		}
		return hotList[i].TotalSamples > hotList[j].TotalSamples
	})
	if len(hotList) > 20 {
		hotList = hotList[:20]
	}

	// 进程清单排序
	processes := make([]string, 0, len(processSet))
	for p := range processSet {
		processes = append(processes, p)
	}
	sort.Strings(processes)

	if eventName == "" {
		eventName = "cpu-clock / cycles"
	}

	desc := fmt.Sprintf("总采样样本: %d | 栈深度: %d | 涉及进程数: %d | 采样事件: %s", totalSamples, maxDepth, len(processes), eventName)
	if len(ignoredEvents) > 0 {
		var ignList []string
		for evt, cnt := range ignoredEvents {
			ignList = append(ignList, fmt.Sprintf("%s(%d个样本)", evt, cnt))
		}
		sort.Strings(ignList)
		desc += fmt.Sprintf(" (已自动过滤混合事件: %s)", strings.Join(ignList, ", "))
	}

	resp := &model.ChartDataResponse{
		Title:       "Linux perf 性能分析与调用栈火焰图",
		Description: desc,
		ViewMode:    "flamegraph",
		TotalPoints: int(totalSamples),
		Flamegraph: &model.ChartFlamegraphData{
			Root:         rootNode,
			TotalSamples: totalSamples,
			MaxDepth:     maxDepth,
			EventName:    eventName,
			TopFunctions: hotList,
			Processes:    processes,
		},
	}

	return resp, nil
}

func mathRound2(val float64) float64 {
	return float64(int64(val*100+0.5)) / 100
}
