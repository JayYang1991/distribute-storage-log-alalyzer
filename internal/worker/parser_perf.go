package worker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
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
	name       string
	module     string
	unresolved bool
}

type perfParseOptions struct {
	forceDSOFromBinary bool
	symbolModeHint     string
	symbolNoticeHint   string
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

	// 1. 嗅探是否为二进制 perf.data 文件 (魔数 PERFILE2 / 2ELIFREP)
	header := make([]byte, 8)
	n, _ := file.ReadAt(header, 0)
	if n >= 8 && (string(header[:8]) == "PERFILE2" || string(header[:8]) == "2ELIFREP") {
		// 优先使用纯 Go 跨平台直解引擎：直接解析 perf.data 的 COMM/MMAP/CALLCHAIN，
		// 彻底不接触宿主机符号表，避免跨环境符号错乱。
		if binResp, binErr := parsePerfBinaryFile(ctx, pCtx.TargetFilePath); binErr == nil {
			return binResp, nil
		} else if !errors.Is(binErr, errPerfBinaryFallback) {
			return nil, binErr
		}

		// 回退路径：检查系统是否安装 perf 工具（如压缩段/pipe 模式/测试桩），并严格沙箱隔离宿主机符号
		perfBin, lookErr := exec.LookPath("perf")
		if lookErr != nil {
			return nil, fmt.Errorf("检测到二进制 perf.data 文件。当前宿主环境未安装 Linux perf 命令行工具，无法自动执行 perf script 转储。\n建议在采集端机器执行 'perf script -i perf.data > perf.script' 导出为文本格式后再行展示")
		}

		isoDir, isoErr := os.MkdirTemp("", "perf-iso-*")
		if isoErr != nil {
			return nil, fmt.Errorf("创建 perf 隔离目录失败: %w", isoErr)
		}
		defer os.RemoveAll(isoDir)

		emptySymfs := filepath.Join(isoDir, "symfs")
		emptyBuildID := filepath.Join(isoDir, "buildid")
		emptyKallsyms := filepath.Join(isoDir, "kallsyms")
		_ = os.MkdirAll(emptySymfs, 0700)
		_ = os.MkdirAll(emptyBuildID, 0700)
		_ = os.WriteFile(emptyKallsyms, nil, 0600)

		ctxChild, cancelChild := context.WithCancel(ctx)
		defer cancelChild()

		cmd := exec.CommandContext(
			ctxChild,
			perfBin,
			"script",
			"-i", pCtx.TargetFilePath,
			"--symfs", emptySymfs,
			"--kallsyms", emptyKallsyms,
		)
		cmd.Env = buildIsolatedPerfEnv(os.Environ(), emptyBuildID, isoDir)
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

		parseResp, parseErr := parsePerfStreamWithOptions(ctxChild, stdout, perfParseOptions{
			forceDSOFromBinary: true,
			symbolModeHint:     "dso_only",
			symbolNoticeHint:   crossEnvBinaryNotice,
		})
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

	// 2. 文本格式流式解析 (大文件多核并行分块，独立局部前缀树汇聚)
	fi, statErr := file.Stat()
	if statErr == nil && fi.Size() >= 4*1024*1024 && runtime.GOMAXPROCS(0) > 1 {
		return parsePerfFileParallel(ctx, pCtx.TargetFilePath, fi.Size())
	}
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
	perfHeaderRegex = regexp.MustCompile(`^\s*(\S.*?)\s+(\d+(?:/\d+)?)\s+(?:\[\d+\]\s+)?(?:\d+(?:\.\d+)?:\s+)?(?:(\d+)\s+)?([a-zA-Z0-9_\-:]+:)\s*$`)
	addrModuleRegex = regexp.MustCompile(`^(?:0x)?[0-9a-fA-F]+\s+(\S.*?)(?:\s+\((.*?)\))?$`)
)

var errPerfOverflow = errors.New("perf 采样计数累加溢出")

func safeAddInt64(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, errPerfOverflow
	}
	return a + b, nil
}

func parseFastInt64Bytes(b []byte) (int64, bool) {
	n := len(b)
	for n > 0 && (b[0] == ' ' || b[0] == '\t') {
		b = b[1:]
		n--
	}
	for n > 0 && (b[n-1] == ' ' || b[n-1] == '\t') {
		b = b[:n-1]
		n--
	}
	if n == 0 {
		return 0, false
	}
	var val int64
	for i := 0; i < n; i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		d := int64(c - '0')
		if val > (math.MaxInt64-d)/10 {
			return 0, false
		}
		val = val*10 + d
	}
	return val, true
}

func matchPerfHeader(rawLine string) (comm, event string, weight int64, ok bool) {
	if len(rawLine) > 0 && rawLine[0] == '\t' {
		return "", "", 0, false
	}
	trimmed := strings.TrimSpace(rawLine)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return "", "", 0, false
	}
	match := perfHeaderRegex.FindStringSubmatch(rawLine)
	if len(match) < 5 {
		return "", "", 0, false
	}
	commCandidate := cleanSymbolName(match[1])
	if commCandidate == "" {
		return "", "", 0, false
	}
	// 若行首有缩进且第一项为十六进制地址，则为栈帧而非 Header
	if len(rawLine) > 0 && (rawLine[0] == ' ' || rawLine[0] == '\t') {
		parts := strings.Fields(trimmed)
		if len(parts) > 0 && isHexAddr(parts[0]) {
			return "", "", 0, false
		}
	}
	evt := strings.Trim(match[4], ":")
	weight = 1
	if match[3] != "" {
		if w, err := strconv.ParseInt(match[3], 10, 64); err == nil && w > 0 {
			weight = w
		}
	}
	return commCandidate, evt, weight, true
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
	if _, _, _, isH := matchPerfHeader(rawLine); isH || isHexAddr(stackPart) || strings.HasPrefix(rawLine, "\t") || strings.HasPrefix(rawLine, "    ") {
		return false
	}
	countPart := strings.TrimSpace(trimmed[idx+1:])
	if _, err := strconv.ParseInt(countPart, 10, 64); err == nil {
		return true
	}
	return false
}

// moduleAgg 聚合每个共享库/二进制/内核模块的采样与关联进程分布
type moduleAgg struct {
	module       string
	fullPath     string
	category     string
	selfSamples  int64
	totalSamples int64
	procCounts   map[string]int64
}

// perfAccumulator 流式聚合火焰图 Trie 树，杜绝堆积全量 rawStack 切片，常数级内存占用
type perfAccumulator struct {
	root                   *trieNode
	totalSamples           int64
	maxDepth               int
	processSet             map[string]bool
	hotFuncMap             map[string]*model.FlameGraphHotFunc
	hotModuleMap           map[string]*moduleAgg
	resolvedFrameSamples   int64
	unresolvedFrameSamples int64
	nodeCount              int
	maxNodes               int
	symbolIntern           map[string]string
}

func newPerfAccumulator(maxNodes int) *perfAccumulator {
	if maxNodes <= 0 {
		maxNodes = 2000000 // 默认 200 万节点上限，避免内存无界 DoS
	}
	return &perfAccumulator{
		root: &trieNode{
			name:        "all",
			childrenMap: make(map[string]*trieNode),
		},
		processSet:   make(map[string]bool),
		hotFuncMap:   make(map[string]*model.FlameGraphHotFunc),
		hotModuleMap: make(map[string]*moduleAgg),
		nodeCount:    1,
		maxNodes:     maxNodes,
		symbolIntern: make(map[string]string, 4096),
	}
}

func (acc *perfAccumulator) intern(s string) string {
	if s == "" {
		return ""
	}
	if interned, ok := acc.symbolIntern[s]; ok {
		return interned
	}
	if len(acc.symbolIntern) < 100000 {
		acc.symbolIntern[s] = s
	}
	return s
}

func (acc *perfAccumulator) internBytes(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	// 利用 Go 编译器对 map[string]T[string(byteSlice)] 的零分配查询优化
	if interned, ok := acc.symbolIntern[string(b)]; ok {
		return interned
	}
	s := string(b)
	if len(acc.symbolIntern) < 100000 {
		acc.symbolIntern[s] = s
	}
	return s
}

func (acc *perfAccumulator) AddSample(frames []frameItem, count int64) error {
	if count <= 0 || len(frames) == 0 {
		return nil
	}
	var err error
	acc.totalSamples, err = safeAddInt64(acc.totalSamples, count)
	if err != nil {
		return err
	}
	acc.root.value, err = safeAddInt64(acc.root.value, count)
	if err != nil {
		return err
	}

	if len(frames) > acc.maxDepth {
		acc.maxDepth = len(frames)
	}
	acc.processSet[frames[0].name] = true

	procName := frames[0].name
	seenMods := make(map[string]bool, len(frames))
	curr := acc.root
	for i, f := range frames {
		childKey := frameTrieKey(f)
		child, exists := curr.childrenMap[childKey]
		if !exists {
			if acc.nodeCount >= acc.maxNodes {
				return fmt.Errorf("perf 火焰图节点数超出安全预算上限 (%d nodes)，防止内存溢出", acc.maxNodes)
			}
			hf, hfExists := acc.hotFuncMap[childKey]
			if !hfExists {
				hf = &model.FlameGraphHotFunc{
					Name:   f.name,
					Module: f.module,
				}
				acc.hotFuncMap[childKey] = hf
			}
			child = &trieNode{
				name:        f.name,
				module:      f.module,
				unresolved:  f.unresolved,
				childrenMap: make(map[string]*trieNode),
				hotFunc:     hf,
			}
			curr.childrenMap[childKey] = child
			curr.children = append(curr.children, child)
			acc.nodeCount++
		}
		child.value, err = safeAddInt64(child.value, count)
		if err != nil {
			return err
		}
		if child.module == "" && f.module != "" {
			child.module = f.module
		}

		hf := child.hotFunc
		if hf.Module == "" && f.module != "" {
			hf.Module = f.module
		}

		// 检查当前栈内前序层级是否已经统计过该函数（去重递归调用对 TotalSamples 的重复计算）
		hasPrev := false
		for j := 0; j < i; j++ {
			if frameTrieKey(frames[j]) == childKey {
				hasPrev = true
				break
			}
		}
		if !hasPrev {
			hf.TotalSamples, err = safeAddInt64(hf.TotalSamples, count)
			if err != nil {
				return err
			}
		}

		if i == len(frames)-1 {
			child.self, err = safeAddInt64(child.self, count)
			if err != nil {
				return err
			}
			hf.SelfSamples, err = safeAddInt64(hf.SelfSamples, count)
			if err != nil {
				return err
			}
		}

		if i > 0 && f.module != "process" {
			if f.unresolved {
				acc.unresolvedFrameSamples, err = safeAddInt64(acc.unresolvedFrameSamples, count)
			} else {
				acc.resolvedFrameSamples, err = safeAddInt64(acc.resolvedFrameSamples, count)
			}
			if err != nil {
				return err
			}
			if f.module != "" {
				modKey := f.module
				ma, maExists := acc.hotModuleMap[modKey]
				if !maExists {
					ma = &moduleAgg{
						module:     acc.intern(shortModuleName(f.module)),
						fullPath:   f.module,
						category:   classifyPerfModule(f.module),
						procCounts: make(map[string]int64, 4),
					}
					acc.hotModuleMap[modKey] = ma
				}
				if !seenMods[modKey] {
					seenMods[modKey] = true
					ma.totalSamples, err = safeAddInt64(ma.totalSamples, count)
					if err != nil {
						return err
					}
					if procName != "" {
						ma.procCounts[procName], err = safeAddInt64(ma.procCounts[procName], count)
						if err != nil {
							return err
						}
					}
				}
				if i == len(frames)-1 {
					ma.selfSamples, err = safeAddInt64(ma.selfSamples, count)
					if err != nil {
						return err
					}
				}
			}
		}

		curr = child
	}
	return nil
}

func (acc *perfAccumulator) AddCollapsedSampleBytes(stackPart []byte, cnt int64) error {
	if cnt <= 0 || len(stackPart) == 0 {
		return nil
	}
	var err error
	acc.totalSamples, err = safeAddInt64(acc.totalSamples, cnt)
	if err != nil {
		return err
	}
	acc.root.value, err = safeAddInt64(acc.root.value, cnt)
	if err != nil {
		return err
	}

	curr := acc.root
	var pathNamesBuf [128]string
	pathNames := pathNamesBuf[:0]
	depth := 0
	rem := stackPart

	for len(rem) > 0 {
		semi := bytes.IndexByte(rem, ';')
		var seg []byte
		if semi >= 0 {
			seg = rem[:semi]
			rem = rem[semi+1:]
		} else {
			seg = rem
			rem = nil
		}
		if len(seg) == 0 {
			continue
		}
		cleaned := cleanSymbolBytes(seg)
		if len(cleaned) == 0 {
			continue
		}

		var child *trieNode
		if curr.lastChild != nil && curr.lastChild.name == string(cleaned) {
			child = curr.lastChild
		} else {
			var exists bool
			child, exists = curr.childrenMap[string(cleaned)]
			if !exists {
				if acc.nodeCount >= acc.maxNodes {
					return fmt.Errorf("perf 火焰图节点数超出安全预算上限 (%d nodes)，防止内存溢出", acc.maxNodes)
				}
				nameStr := acc.internBytes(cleaned)
				hf, hfExists := acc.hotFuncMap[nameStr]
				if !hfExists {
					hf = &model.FlameGraphHotFunc{
						Name: nameStr,
					}
					acc.hotFuncMap[nameStr] = hf
				}
				child = &trieNode{
					name:        nameStr,
					childrenMap: make(map[string]*trieNode),
					hotFunc:     hf,
				}
				curr.childrenMap[nameStr] = child
				curr.children = append(curr.children, child)
				acc.nodeCount++
			}
			curr.lastChild = child
		}

		child.value, err = safeAddInt64(child.value, cnt)
		if err != nil {
			return err
		}

		// 检查当前栈内前序层级是否已经统计过该函数（去重递归调用对 TotalSamples 的重复计算）
		hasPrev := false
		for _, prevName := range pathNames {
			if prevName == child.name {
				hasPrev = true
				break
			}
		}
		if !hasPrev {
			child.hotFunc.TotalSamples, err = safeAddInt64(child.hotFunc.TotalSamples, cnt)
			if err != nil {
				return err
			}
		}

		pathNames = append(pathNames, child.name)
		depth++
		curr = child
	}

	if depth > 0 {
		curr.self, err = safeAddInt64(curr.self, cnt)
		if err != nil {
			return err
		}
		curr.hotFunc.SelfSamples, err = safeAddInt64(curr.hotFunc.SelfSamples, cnt)
		if err != nil {
			return err
		}
		if depth > acc.maxDepth {
			acc.maxDepth = depth
		}
		acc.processSet[pathNames[0]] = true
		if depth > 1 {
			acc.resolvedFrameSamples, err = safeAddInt64(acc.resolvedFrameSamples, cnt*int64(depth-1))
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (acc *perfAccumulator) ToResponse(eventName string, ignoredEvents map[string]int) (*model.ChartDataResponse, error) {
	return acc.ToResponseWithMeta(eventName, ignoredEvents, "", "")
}

func (acc *perfAccumulator) ToResponseWithMeta(eventName string, ignoredEvents map[string]int, symbolModeHint, symbolNoticeHint string) (*model.ChartDataResponse, error) {
	if acc.totalSamples == 0 {
		return nil, fmt.Errorf("有效采样数总和为 0")
	}

	totalSamples := acc.totalSamples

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

		// 按采样总值倒序排列子节点，平局时按名称与模块字典序排列确保绝对确定性
		sort.Slice(t.children, func(i, j int) bool {
			if t.children[i].value != t.children[j].value {
				return t.children[i].value > t.children[j].value
			}
			if t.children[i].name != t.children[j].name {
				return t.children[i].name < t.children[j].name
			}
			return t.children[i].module < t.children[j].module
		})

		for _, ch := range t.children {
			node.Children = append(node.Children, convertNode(ch))
		}
		return node
	}

	rootNode := convertNode(acc.root)

	// 计算热点函数百分比并排序提取 Top 20
	hotList := make([]model.FlameGraphHotFunc, 0, len(acc.hotFuncMap))
	for _, hf := range acc.hotFuncMap {
		hf.SelfPercent = mathRound2(float64(hf.SelfSamples) * 100.0 / float64(totalSamples))
		hf.TotalPercent = mathRound2(float64(hf.TotalSamples) * 100.0 / float64(totalSamples))
		hotList = append(hotList, *hf)
	}

	// 优先按自身耗时(Self Samples)倒序，其次按总耗时(Total Samples)，平局按名称与模块字典序
	sort.Slice(hotList, func(i, j int) bool {
		if hotList[i].SelfSamples != hotList[j].SelfSamples {
			return hotList[i].SelfSamples > hotList[j].SelfSamples
		}
		if hotList[i].TotalSamples != hotList[j].TotalSamples {
			return hotList[i].TotalSamples > hotList[j].TotalSamples
		}
		if hotList[i].Name != hotList[j].Name {
			return hotList[i].Name < hotList[j].Name
		}
		return hotList[i].Module < hotList[j].Module
	})
	if len(hotList) > 20 {
		hotList = hotList[:20]
	}

	// 计算按 .so / 二进制 / 内核模块聚合的 Top 30 热点模块排行
	hotModules := make([]model.FlameGraphHotModule, 0, len(acc.hotModuleMap))
	for _, ma := range acc.hotModuleMap {
		type procPair struct {
			name string
			cnt  int64
		}
		procs := make([]procPair, 0, len(ma.procCounts))
		for pName, cnt := range ma.procCounts {
			procs = append(procs, procPair{name: pName, cnt: cnt})
		}
		sort.Slice(procs, func(i, j int) bool {
			if procs[i].cnt != procs[j].cnt {
				return procs[i].cnt > procs[j].cnt
			}
			return procs[i].name < procs[j].name
		})
		topProcs := make([]string, 0, 3)
		for idx := 0; idx < len(procs) && idx < 3; idx++ {
			topProcs = append(topProcs, procs[idx].name)
		}
		hotModules = append(hotModules, model.FlameGraphHotModule{
			Module:       ma.module,
			FullPath:     ma.fullPath,
			Category:     ma.category,
			SelfSamples:  ma.selfSamples,
			SelfPercent:  mathRound2(float64(ma.selfSamples) * 100.0 / float64(totalSamples)),
			TotalSamples: ma.totalSamples,
			TotalPercent: mathRound2(float64(ma.totalSamples) * 100.0 / float64(totalSamples)),
			TopProcesses: topProcs,
		})
	}
	sort.Slice(hotModules, func(i, j int) bool {
		if hotModules[i].SelfSamples != hotModules[j].SelfSamples {
			return hotModules[i].SelfSamples > hotModules[j].SelfSamples
		}
		if hotModules[i].TotalSamples != hotModules[j].TotalSamples {
			return hotModules[i].TotalSamples > hotModules[j].TotalSamples
		}
		return hotModules[i].FullPath < hotModules[j].FullPath
	})
	if len(hotModules) > 30 {
		hotModules = hotModules[:30]
	}

	// 自动判定符号模式与防错乱提示文案
	symbolMode := symbolModeHint
	if symbolMode == "" {
		switch {
		case acc.unresolvedFrameSamples > 0 && acc.resolvedFrameSamples == 0:
			symbolMode = "dso_only"
		case acc.unresolvedFrameSamples > 0 && acc.resolvedFrameSamples > 0:
			symbolMode = "mixed"
		default:
			symbolMode = "symbolized"
		}
	}
	symbolNotice := symbolNoticeHint
	if symbolNotice == "" {
		switch symbolMode {
		case "dso_only":
			symbolNotice = "无符号安全模式：未携带调试符号，已按归属 .so / 二进制 / 内核模块聚合火焰图，彻底避免跨环境符号错乱。"
		case "mixed":
			symbolNotice = "混合符号模式：已保留局部符号并将无符号/裸地址栈帧自动归一化至所属 .so / 二进制模块。"
		}
	}

	// 进程清单排序
	processes := make([]string, 0, len(acc.processSet))
	for p := range acc.processSet {
		processes = append(processes, p)
	}
	sort.Strings(processes)

	if eventName == "" {
		eventName = "cpu-clock / cycles"
	}

	desc := fmt.Sprintf("总采样样本: %d | 栈深度: %d | 涉及进程数: %d | 采样事件: %s", totalSamples, acc.maxDepth, len(processes), eventName)
	if len(hotModules) > 0 {
		desc += fmt.Sprintf(" | 涉及模块数: %d", len(acc.hotModuleMap))
	}
	if symbolMode == "dso_only" {
		desc += " | 无符号安全模式(按 SO/二进制聚合)"
	}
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
			MaxDepth:     acc.maxDepth,
			EventName:    eventName,
			SymbolMode:   symbolMode,
			SymbolNotice: symbolNotice,
			TopFunctions: hotList,
			TopModules:   hotModules,
			Processes:    processes,
		},
	}

	return resp, nil
}

type perfPartition struct {
	start int64
	end   int64
}

// parsePerfFileParallel 采用多核并行流式分块解析大文本 perf 文件 (折叠栈与 script 格式)
func parsePerfFileParallel(ctx context.Context, filePath string, fileSize int64) (*model.ChartDataResponse, error) {
	return parsePerfFileParallelForced(ctx, filePath, fileSize, 0)
}

// parsePerfFileParallelForced 支持显式指定分块数的并行解析实现 (供真实解析与测试强制多块验证)
func parsePerfFileParallelForced(ctx context.Context, filePath string, fileSize int64, forcedWorkers int) (*model.ChartDataResponse, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("无法打开 perf 文件: %w", err)
	}
	defer file.Close()

	// 动态探测首个真实格式与主事件 (流式跳过前导注释/元数据，杜绝 64KiB 局部探测截断)
	isCollapsed := false
	detectedEvent := ""
	hasFoundValid := false

	probeReader := bufio.NewReaderSize(file, 64*1024)
	var probeLineBuf []byte
	for {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lineBytes, nConsumed, pErr := ReadPhysicalLine(probeReader, probeLineBuf)
		if nConsumed <= 0 && pErr != nil {
			break
		}
		if len(lineBytes) > 1024*1024 {
			return nil, fmt.Errorf("读取 perf 文本流失败: bufio.Scanner: token too long")
		}
		rawLine := string(bytes.TrimRight(lineBytes, "\r\n"))
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			if pErr != nil {
				break
			}
			continue
		}
		if isLikelyCollapsedLine(rawLine) {
			isCollapsed = true
			hasFoundValid = true
			break
		} else if _, evt, _, isH := matchPerfHeader(rawLine); isH {
			isCollapsed = false
			if evt != "" {
				detectedEvent = evt
			}
			hasFoundValid = true
			break
		}
		if pErr != nil {
			break
		}
	}
	if !hasFoundValid {
		return nil, fmt.Errorf("未在目标日志中解析到任何有效的 perf 调用栈采样数据")
	}

	if _, sErr := file.Seek(0, io.SeekStart); sErr != nil {
		return nil, fmt.Errorf("重置 perf 文件游标失败: %w", sErr)
	}

	workers := runtime.GOMAXPROCS(0)
	if workers > 16 {
		workers = 16
	}
	if workers < 1 {
		workers = 1
	}
	if forcedWorkers > 0 {
		workers = forcedWorkers
	} else {
		maxWorkersByChunk := int(fileSize / (1024 * 1024))
		if workers > maxWorkersByChunk {
			workers = maxWorkersByChunk
		}
	}
	if workers <= 1 {
		_, _ = file.Seek(0, io.SeekStart)
		return parsePerfStream(ctx, file)
	}

	// 规划分块边界 (O(numberworkers * boundedboundaryscan))
	cuts := make([]int64, workers+1)
	cuts[0] = 0
	cuts[workers] = fileSize
	chunkTarget := fileSize / int64(workers)

	for i := 1; i < workers; i++ {
		approx := int64(i) * chunkTarget
		if isCollapsed {
			// 折叠栈行对齐：定位到 approx 后的首个 '\n'
			lfOffset := findNextLF(file, approx, fileSize)
			if lfOffset >= fileSize {
				cuts[i] = fileSize
			} else {
				cuts[i] = lfOffset + 1
			}
		} else {
			// perf script 样本头对齐：定位到 approx 后的首个合法 sample header 起始偏移
			hdrOffset := findNextScriptHeader(ctx, file, approx, fileSize)
			if hdrOffset >= fileSize {
				cuts[i] = fileSize
			} else {
				cuts[i] = hdrOffset
			}
		}
	}

	// 整理并去重分块 (若未探测到安全 Header 则合并邻近分区，绝不丢弃数据)
	var partitions []perfPartition
	var lastCut int64 = 0
	for i := 1; i <= workers; i++ {
		cut := cuts[i]
		if cut <= lastCut {
			continue
		}
		if cut > fileSize {
			cut = fileSize
		}
		partitions = append(partitions, perfPartition{start: lastCut, end: cut})
		lastCut = cut
		if lastCut >= fileSize {
			break
		}
	}

	if len(partitions) <= 1 {
		_, _ = file.Seek(0, io.SeekStart)
		return parsePerfStream(ctx, file)
	}

	type workerResult struct {
		acc           *perfAccumulator
		ignoredEvents map[string]int
	}

	results := make([]workerResult, len(partitions))
	ctxWorkers, cancelWorkers := context.WithCancel(ctx)
	defer cancelWorkers()

	var wg sync.WaitGroup
	var onceErr sync.Once
	var firstErr error

	maxNodesPerWorker := 2000000 / len(partitions)
	if maxNodesPerWorker < 200000 {
		maxNodesPerWorker = 200000
	}

	for idx, part := range partitions {
		wg.Add(1)
		go func(wIdx int, p perfPartition) {
			defer wg.Done()
			fWorker, oErr := os.Open(filePath)
			if oErr != nil {
				onceErr.Do(func() {
					firstErr = oErr
					cancelWorkers()
				})
				return
			}
			defer fWorker.Close()

			if _, sErr := fWorker.Seek(p.start, io.SeekStart); sErr != nil {
				onceErr.Do(func() {
					firstErr = sErr
					cancelWorkers()
				})
				return
			}

			limitR := io.LimitReader(fWorker, p.end-p.start)
			localAcc := newPerfAccumulator(maxNodesPerWorker)
			ignMap, pErr := parsePerfChunkReader(ctxWorkers, limitR, isCollapsed, detectedEvent, localAcc)
			if pErr != nil {
				onceErr.Do(func() {
					firstErr = pErr
					cancelWorkers()
				})
				return
			}

			results[wIdx] = workerResult{
				acc:           localAcc,
				ignoredEvents: ignMap,
			}
		}(idx, part)
	}

	wg.Wait()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if firstErr != nil {
		return nil, firstErr
	}

	// 顺序安全汇聚所有 Worker 的 local trie
	masterAcc := newPerfAccumulator(2000000)
	mergedIgnoredEvents := make(map[string]int)

	for _, res := range results {
		if res.acc == nil {
			continue
		}
		if err := mergePerfAccumulators(masterAcc, res.acc); err != nil {
			return nil, err
		}
		for evt, cnt := range res.ignoredEvents {
			mergedIgnoredEvents[evt] += cnt
		}
	}

	if masterAcc.totalSamples == 0 {
		return nil, fmt.Errorf("未在目标日志中解析到任何有效的 perf 调用栈采样数据")
	}

	return masterAcc.ToResponse(detectedEvent, mergedIgnoredEvents)
}

func findNextLF(file *os.File, startOffset int64, maxOffset int64) int64 {
	buf := make([]byte, 64*1024)
	curr := startOffset
	for curr < maxOffset {
		toRead := int64(len(buf))
		if curr+toRead > maxOffset {
			toRead = maxOffset - curr
		}
		n, err := file.ReadAt(buf[:toRead], curr)
		if n <= 0 {
			break
		}
		idx := bytes.IndexByte(buf[:n], '\n')
		if idx >= 0 {
			return curr + int64(idx)
		}
		curr += int64(n)
		if err != nil {
			break
		}
	}
	return maxOffset
}

func findNextScriptHeader(ctx context.Context, file *os.File, startOffset int64, maxOffset int64) int64 {
	if startOffset >= maxOffset {
		return maxOffset
	}

	curr := startOffset
	if curr > 0 {
		var prev [1]byte
		n, err := file.ReadAt(prev[:], curr-1)
		if err == nil && n == 1 && prev[0] == '\n' {
			// curr 恰好对齐到行首 (如测试或分块恰好切在 Header 起始)
		} else {
			firstLF := findNextLF(file, curr, maxOffset)
			if firstLF >= maxOffset {
				return maxOffset
			}
			curr = firstLF + 1
		}
	}

	if curr >= maxOffset {
		return maxOffset
	}

	// 限制病态前缀搜索边界，防止无 Header 场景出现 O(workers * fileSize) 二次方扫描
	const maxBoundaryScan = 16 * 1024 * 1024 // 16 MiB
	scanLimit := maxOffset
	if curr+maxBoundaryScan < scanLimit {
		scanLimit = curr + maxBoundaryScan
	}

	sr := io.NewSectionReader(file, curr, scanLimit-curr)
	reader := bufio.NewReaderSize(sr, 64*1024)
	var lineBuf []byte
	var consumed int64

	for {
		if ctx != nil && ctx.Err() != nil {
			return maxOffset
		}

		lineOffset := curr + consumed
		lineBytes, nConsumed, err := ReadPhysicalLine(reader, lineBuf)
		if nConsumed <= 0 && err != nil {
			break
		}
		consumed += nConsumed

		// 绝不掩盖 > 1MiB 超长异常行：若遇到超长行，停止向前切分并返回 maxOffset，
		// 使得分区安全合并，由解析器在单流处理时严格报错 (bufio.Scanner: token too long)
		if len(lineBytes) > 1024*1024 {
			return maxOffset
		}

		rawLine := string(bytes.TrimRight(lineBytes, "\r\n"))
		if _, _, _, isH := matchPerfHeader(rawLine); isH {
			return lineOffset
		}

		if err != nil {
			break
		}
	}

	return maxOffset
}

func mergePerfAccumulators(dest, src *perfAccumulator) error {
	var err error
	dest.totalSamples, err = safeAddInt64(dest.totalSamples, src.totalSamples)
	if err != nil {
		return err
	}
	dest.resolvedFrameSamples, err = safeAddInt64(dest.resolvedFrameSamples, src.resolvedFrameSamples)
	if err != nil {
		return err
	}
	dest.unresolvedFrameSamples, err = safeAddInt64(dest.unresolvedFrameSamples, src.unresolvedFrameSamples)
	if err != nil {
		return err
	}
	if src.maxDepth > dest.maxDepth {
		dest.maxDepth = src.maxDepth
	}
	for p := range src.processSet {
		dest.processSet[p] = true
	}
	dest.root.value, err = safeAddInt64(dest.root.value, src.root.value)
	if err != nil {
		return err
	}

	// 合并 hotFuncMap
	for key, srcHF := range src.hotFuncMap {
		destHF, exists := dest.hotFuncMap[key]
		if !exists {
			nameInterned := dest.intern(srcHF.Name)
			modInterned := dest.intern(srcHF.Module)
			destHF = &model.FlameGraphHotFunc{
				Name:   nameInterned,
				Module: modInterned,
			}
			dest.hotFuncMap[key] = destHF
		}
		destHF.SelfSamples, err = safeAddInt64(destHF.SelfSamples, srcHF.SelfSamples)
		if err != nil {
			return err
		}
		destHF.TotalSamples, err = safeAddInt64(destHF.TotalSamples, srcHF.TotalSamples)
		if err != nil {
			return err
		}
		if destHF.Module == "" && srcHF.Module != "" {
			destHF.Module = dest.intern(srcHF.Module)
		}
	}

	// 合并 hotModuleMap
	for modKey, srcMod := range src.hotModuleMap {
		destMod, exists := dest.hotModuleMap[modKey]
		if !exists {
			destMod = &moduleAgg{
				module:     dest.intern(srcMod.module),
				fullPath:   dest.intern(srcMod.fullPath),
				category:   srcMod.category,
				procCounts: make(map[string]int64, len(srcMod.procCounts)),
			}
			dest.hotModuleMap[modKey] = destMod
		}
		destMod.selfSamples, err = safeAddInt64(destMod.selfSamples, srcMod.selfSamples)
		if err != nil {
			return err
		}
		destMod.totalSamples, err = safeAddInt64(destMod.totalSamples, srcMod.totalSamples)
		if err != nil {
			return err
		}
		for procName, cnt := range srcMod.procCounts {
			destMod.procCounts[dest.intern(procName)], err = safeAddInt64(destMod.procCounts[procName], cnt)
			if err != nil {
				return err
			}
		}
	}

	// 递归合并 trie
	return mergeTrieNodes(dest.root, src.root, dest)
}

func mergeTrieNodes(destNode, srcNode *trieNode, destAcc *perfAccumulator) error {
	for _, srcChild := range srcNode.children {
		childKey := trieNodeKey(srcChild)
		destChild, exists := destNode.childrenMap[childKey]
		if !exists {
			if destAcc.nodeCount >= destAcc.maxNodes {
				return fmt.Errorf("perf 火焰图节点数超出安全预算上限 (%d nodes)，防止内存溢出", destAcc.maxNodes)
			}
			nameInterned := destAcc.intern(srcChild.name)
			modInterned := destAcc.intern(srcChild.module)
			hf := destAcc.hotFuncMap[childKey]
			destChild = &trieNode{
				name:        nameInterned,
				module:      modInterned,
				unresolved:  srcChild.unresolved,
				childrenMap: make(map[string]*trieNode),
				hotFunc:     hf,
			}
			destNode.childrenMap[childKey] = destChild
			destNode.children = append(destNode.children, destChild)
			destAcc.nodeCount++
		}
		var err error
		destChild.value, err = safeAddInt64(destChild.value, srcChild.value)
		if err != nil {
			return err
		}
		destChild.self, err = safeAddInt64(destChild.self, srcChild.self)
		if err != nil {
			return err
		}
		if destChild.module == "" && srcChild.module != "" {
			destChild.module = destAcc.intern(srcChild.module)
		}
		if err := mergeTrieNodes(destChild, srcChild, destAcc); err != nil {
			return err
		}
	}
	return nil
}

// parsePerfStream 核心流式解析逻辑 (直接汇聚至 Trie 树，单流顺序解析)
func parsePerfStream(ctx context.Context, r io.Reader) (*model.ChartDataResponse, error) {
	return parsePerfStreamWithOptions(ctx, r, perfParseOptions{})
}

func parsePerfStreamWithOptions(ctx context.Context, r io.Reader, opts perfParseOptions) (*model.ChartDataResponse, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	reader := bufio.NewReaderSize(r, 64*1024)
	var lineBuf []byte
	isCollapsed := false
	detectedEvent := ""
	var firstValidLine []byte

	for {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lineBytes, nConsumed, err := ReadPhysicalLine(reader, lineBuf)
		if nConsumed <= 0 && err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("读取 perf 文本流失败: %w", err)
		}

		if len(lineBytes) > 1024*1024 {
			return nil, fmt.Errorf("读取 perf 文本流失败: bufio.Scanner: token too long")
		}

		rawLine := string(bytes.TrimRight(lineBytes, "\r\n"))
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			if err != nil {
				break
			}
			continue
		}

		if isLikelyCollapsedLine(rawLine) {
			isCollapsed = true
			firstValidLine = make([]byte, len(lineBytes))
			copy(firstValidLine, lineBytes)
			break
		} else if _, evt, _, isH := matchPerfHeader(rawLine); isH {
			isCollapsed = false
			if evt != "" {
				detectedEvent = evt
			}
			firstValidLine = make([]byte, len(lineBytes))
			copy(firstValidLine, lineBytes)
			break
		}

		if err != nil {
			break
		}
	}

	if len(firstValidLine) == 0 {
		return nil, fmt.Errorf("未在目标日志中解析到任何有效的 perf 调用栈采样数据")
	}

	combinedReader := io.MultiReader(bytes.NewReader(firstValidLine), reader)
	acc := newPerfAccumulator(2000000)
	ignoredEvents, err := parsePerfChunkReaderWithOptions(ctx, combinedReader, isCollapsed, detectedEvent, acc, opts)
	if err != nil {
		return nil, err
	}

	if acc.totalSamples == 0 {
		return nil, fmt.Errorf("未在目标日志中解析到任何有效的 perf 调用栈采样数据")
	}

	return acc.ToResponseWithMeta(detectedEvent, ignoredEvents, opts.symbolModeHint, opts.symbolNoticeHint)
}

func isHexAddrBytes(b []byte) bool {
	if len(b) >= 2 && b[0] == '0' && (b[1] == 'x' || b[1] == 'X') {
		b = b[2:]
	}
	if len(b) < 4 {
		return false
	}
	for _, c := range b {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func parsePerfStackLineBytes(line []byte, acc *perfAccumulator) frameItem {
	n := len(line)
	if n == 0 {
		return frameItem{}
	}

	start := 0
	for start < n && (line[start] == ' ' || line[start] == '\t') {
		start++
	}
	if start >= n || line[start] == '#' {
		return frameItem{}
	}

	end := n
	for end > start && (line[end-1] == ' ' || line[end-1] == '\t' || line[end-1] == '\r' || line[end-1] == '\n') {
		end--
	}
	if start >= end {
		return frameItem{}
	}

	trimmed := line[start:end]
	tLen := len(trimmed)

	// 快速路径：末尾带有模块括号 " ([kernel.kallsyms])" 或 " (/lib...)"
	if tLen > 3 && (trimmed[tLen-1] == ')' || trimmed[tLen-1] == ']') {
		openChar := byte('(')
		if trimmed[tLen-1] == ']' {
			openChar = '['
		}
		searchEnd := tLen
		if openChar == '(' && bytes.HasSuffix(trimmed, []byte(" (deleted))")) {
			searchEnd = tLen - len(" (deleted))")
		}
		spaceParenIdx := bytes.LastIndex(trimmed[:searchEnd], []byte{' ', openChar})
		if spaceParenIdx > 0 {
			modBytes := trimmed[spaceParenIdx+2 : tLen-1]
			if bytes.HasSuffix(modBytes, []byte(" (deleted)")) {
				modBytes = bytes.TrimSpace(modBytes[:len(modBytes)-len(" (deleted)")])
			}
			before := bytes.TrimSpace(trimmed[:spaceParenIdx])
			spaceIdx := bytes.IndexAny(before, " \t")
			if spaceIdx > 0 {
				firstToken := before[:spaceIdx]
				if isHexAddrBytes(firstToken) {
					symBytes := bytes.TrimSpace(before[spaceIdx+1:])
					cleanedSym := cleanSymbolBytes(symBytes)
					if len(cleanedSym) > 0 {
						cleanedMod := cleanSymbolBytes(modBytes)
						nameStr := acc.internBytes(cleanedSym)
						modStr := ""
						if len(cleanedMod) > 0 {
							modStr = acc.internBytes(cleanedMod)
						}
						return frameItem{name: nameStr, module: modStr}
					}
				}
			} else if isHexAddrBytes(before) {
				// 无符号双段行: "7f8a1234 (/vendor/lib64/libfoo.so)"
				cleanedMod := cleanSymbolBytes(modBytes)
				modStr := ""
				if len(cleanedMod) > 0 {
					modStr = acc.internBytes(cleanedMod)
				}
				return frameItem{name: "[unknown]", module: modStr, unresolved: true}
			}
		}
	}

	// 尝试快速提取无模块的 "0x12345 symbol"
	spaceIdx := bytes.IndexAny(trimmed, " \t")
	if spaceIdx > 0 {
		firstTok := trimmed[:spaceIdx]
		if isHexAddrBytes(firstTok) {
			symBytes := bytes.TrimSpace(trimmed[spaceIdx+1:])
			if !bytes.ContainsAny(symBytes, "() \t") {
				cleaned := cleanSymbolBytes(symBytes)
				if len(cleaned) > 0 {
					return frameItem{name: acc.internBytes(cleaned)}
				}
			}
		}
	}

	// 兜底至通用字符串正则与解析逻辑
	return parsePerfStackLine(string(trimmed))
}

func parsePerfChunkReader(ctx context.Context, r io.Reader, isCollapsed bool, primaryEvent string, acc *perfAccumulator) (map[string]int, error) {
	return parsePerfChunkReaderWithOptions(ctx, r, isCollapsed, primaryEvent, acc, perfParseOptions{})
}

func parsePerfChunkReaderWithOptions(ctx context.Context, r io.Reader, isCollapsed bool, primaryEvent string, acc *perfAccumulator, opts perfParseOptions) (map[string]int, error) {
	scanner := bufio.NewScanner(r)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 1024*1024) // 严格 1MiB 行上限

	var currentComm string
	var currentFrames []frameItem
	var normalizedLeafFirst []frameItem
	var reversedFrames []frameItem
	var currentEvent string
	ignoredEvents := make(map[string]int)
	hasActiveSample := false

	flushPerfBlock := func() error {
		if !hasActiveSample || len(currentFrames) == 0 {
			currentFrames = currentFrames[:0]
			hasActiveSample = false
			return nil
		}
		if currentEvent != "" && primaryEvent != "" && currentEvent != primaryEvent {
			ignoredEvents[currentEvent]++
			currentFrames = currentFrames[:0]
			hasActiveSample = false
			return nil
		}

		commName := currentComm
		if commName == "" {
			commName = "all"
		}
		procFrame := frameItem{name: acc.intern(commName), module: "process"}

		normalizedLeafFirst = normalizedLeafFirst[:0]
		for _, rawF := range currentFrames {
			nf := normalizePerfFrame(rawF, opts.forceDSOFromBinary)
			if nf.name == "" {
				continue
			}
			if nf.module != "" {
				nf.module = acc.intern(nf.module)
			}
			nf.name = acc.intern(nf.name)
			normalizedLeafFirst = append(normalizedLeafFirst, nf)
		}

		reversedFrames = foldNormalizedPerfFramesInto(reversedFrames[:0], procFrame, normalizedLeafFirst)

		if len(reversedFrames) > 1 {
			if err := acc.AddSample(reversedFrames, 1); err != nil {
				return err
			}
		}
		currentFrames = currentFrames[:0]
		hasActiveSample = false
		return nil
	}

	for scanner.Scan() {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		lineBytes := scanner.Bytes()
		trimmedBytes := bytes.TrimSpace(lineBytes)
		if len(trimmedBytes) == 0 {
			if !isCollapsed && hasActiveSample {
				if err := flushPerfBlock(); err != nil {
					return nil, err
				}
			}
			continue
		}

		if trimmedBytes[0] == '#' {
			continue
		}

		if isCollapsed {
			// Brendan Gregg 折叠栈格式: func1;func2;func3 100 或 app 100
			n := len(trimmedBytes)
			idx := -1
			for i := n - 1; i >= 0; i-- {
				c := trimmedBytes[i]
				if c == ' ' || c == '\t' {
					idx = i
					break
				}
			}
			if idx <= 0 {
				continue
			}

			cnt, ok := parseFastInt64Bytes(trimmedBytes[idx+1:])
			if !ok || cnt <= 0 {
				continue
			}

			end := idx
			for end > 0 && (trimmedBytes[end-1] == ' ' || trimmedBytes[end-1] == '\t') {
				end--
			}
			if end == 0 {
				continue
			}
			stackPart := trimmedBytes[:end]
			if err := acc.AddCollapsedSampleBytes(stackPart, cnt); err != nil {
				return nil, err
			}
		} else {
			// perf script 格式快速路径：行首为 '\t' 或者是地址栈帧
			if hasActiveSample && len(lineBytes) > 0 && (lineBytes[0] == '\t' || (len(trimmedBytes) > 0 && isHexAddrBytes(bytes.Fields(trimmedBytes)[0]))) {
				frame := parsePerfStackLineBytes(lineBytes, acc)
				if frame.name != "" {
					currentFrames = append(currentFrames, frame)
				}
				continue
			}

			rawLine := string(trimmedBytes)
			if comm, evt, _, isHeader := matchPerfHeader(rawLine); isHeader {
				if hasActiveSample {
					if err := flushPerfBlock(); err != nil {
						return nil, err
					}
				}
				currentComm = comm
				currentEvent = evt
				if primaryEvent == "" && evt != "" {
					primaryEvent = evt
				}
				hasActiveSample = true
				continue
			}

			if !hasActiveSample {
				continue
			}

			frame := parsePerfStackLineBytes(trimmedBytes, acc)
			if frame.name != "" {
				currentFrames = append(currentFrames, frame)
			}
		}
	}

	if !isCollapsed && hasActiveSample {
		if err := flushPerfBlock(); err != nil {
			return nil, err
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取 perf 文本流失败: %w", err)
	}

	return ignoredEvents, nil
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

// cleanSymbolBytes 零分配清洗规范化符号名切片
func cleanSymbolBytes(sym []byte) []byte {
	n := len(sym)
	if n == 0 {
		return sym
	}
	for n > 0 && (sym[0] == ' ' || sym[0] == '\t') {
		sym = sym[1:]
		n--
	}
	for n > 0 && (sym[n-1] == ' ' || sym[n-1] == '\t') {
		sym = sym[:n-1]
		n--
	}
	if n == 0 {
		return sym
	}
	if plusIdx := bytes.IndexByte(sym, '+'); plusIdx >= 0 && plusIdx+2 < n && sym[plusIdx+1] == '0' && (sym[plusIdx+2] == 'x' || sym[plusIdx+2] == 'X') {
		sym = sym[:plusIdx]
		n = len(sym)
		for n > 0 && (sym[n-1] == ' ' || sym[n-1] == '\t') {
			sym = sym[:n-1]
			n--
		}
	}
	if n >= 2 && sym[n-1] == ')' && sym[n-2] == '(' {
		sym = sym[:n-2]
		n -= 2
		for n > 0 && (sym[n-1] == ' ' || sym[n-1] == '\t') {
			sym = sym[:n-1]
			n--
		}
	}
	return sym
}

// parsePerfStackLine 解析单行栈帧文本 (带 fast path 避免百万行正则开销)
func parsePerfStackLine(line string) frameItem {
	n := len(line)
	if n == 0 {
		return frameItem{}
	}

	// 快速路径：末尾带有括号模块名如 " ([kernel.kallsyms])" 或 " (/lib64/libfoo.so)"
	trimmed := strings.TrimSpace(line)
	tLen := len(trimmed)
	if tLen > 3 && trimmed[tLen-1] == ')' {
		searchEnd := tLen
		if strings.HasSuffix(trimmed, " (deleted))") {
			searchEnd = tLen - len(" (deleted))")
		}
		spaceParenIdx := strings.LastIndex(trimmed[:searchEnd], " (")
		if spaceParenIdx > 0 {
			mod := strings.TrimSpace(trimmed[spaceParenIdx+2 : tLen-1])
			mod = strings.TrimSpace(strings.TrimSuffix(mod, "(deleted)"))
			before := strings.TrimSpace(trimmed[:spaceParenIdx])
			spaceIdx := strings.IndexAny(before, " \t")
			if spaceIdx > 0 {
				firstToken := before[:spaceIdx]
				if isHexAddr(firstToken) {
					sym := cleanSymbolName(before[spaceIdx+1:])
					if sym != "" {
						return frameItem{name: sym, module: mod}
					}
				}
			} else if isHexAddr(before) {
				return frameItem{name: "[unknown]", module: mod, unresolved: true}
			}
		}
	}

	// 尝试匹配 "ffffffff81064560 func_name (module)" 正则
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
	unresolved  bool
	value       int64
	self        int64
	childrenMap map[string]*trieNode
	children    []*trieNode
	hotFunc     *model.FlameGraphHotFunc
	lastChild   *trieNode
}

func buildIsolatedPerfEnv(baseEnv []string, buildIDDir, homeDir string) []string {
	env := make([]string, 0, len(baseEnv)+2)
	for _, kv := range baseEnv {
		if strings.HasPrefix(kv, "PERF_BUILDID_DIR=") || strings.HasPrefix(kv, "HOME=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "PERF_BUILDID_DIR="+buildIDDir, "HOME="+homeDir)
	return env
}

func isUnresolvedSymbolName(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	if lower == "[unknown]" || lower == "unknown" || strings.HasPrefix(lower, "[unknown]") {
		return true
	}
	return isHexAddr(trimmed)
}

func shortModuleName(rawMod string) string {
	mod := strings.TrimSpace(rawMod)
	mod = strings.TrimSpace(strings.TrimSuffix(mod, "(deleted)"))
	if mod == "" || strings.EqualFold(mod, "[unknown]") || strings.EqualFold(mod, "unknown") {
		return "[unknown]"
	}
	lower := strings.ToLower(mod)
	if strings.Contains(lower, "kernel.kallsyms") || lower == "[kernel]" || lower == "vmlinux" || strings.HasSuffix(lower, "/vmlinux") {
		return "[kernel]"
	}
	if mod == "//anon" || strings.HasPrefix(lower, "//anon") {
		return "[anon]"
	}
	if strings.HasPrefix(mod, "[") && strings.HasSuffix(mod, "]") {
		return mod
	}
	if idx := strings.LastIndexByte(mod, '/'); idx >= 0 && idx+1 < len(mod) {
		return mod[idx+1:]
	}
	return mod
}

func classifyPerfModule(rawMod string) string {
	mod := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rawMod), "(deleted)"))
	lower := strings.ToLower(mod)
	if lower == "" || lower == "[unknown]" || lower == "unknown" {
		return "unknown"
	}
	if strings.Contains(lower, "kernel") || strings.Contains(lower, "vmlinux") || strings.HasSuffix(lower, ".ko") || strings.HasPrefix(lower, "[kernel") {
		return "kernel"
	}
	if strings.Contains(lower, "anon") || strings.Contains(lower, "jit") || strings.Contains(lower, "dalvik") ||
		strings.HasSuffix(lower, ".oat") || strings.HasSuffix(lower, ".odex") ||
		strings.HasSuffix(lower, ".vdex") || strings.HasSuffix(lower, ".dex") ||
		strings.HasSuffix(lower, ".art") {
		return "jit"
	}
	if strings.HasSuffix(lower, ".so") || strings.Contains(lower, ".so.") || strings.Contains(lower, ".so!") {
		return "so"
	}
	return "binary"
}

func normalizePerfFrame(f frameItem, forceDSO bool) frameItem {
	if f.module == "process" {
		return f
	}
	mod := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(f.module), "(deleted)"))
	if mod != "" {
		f.module = mod
	}
	if (forceDSO && f.module != "") || isUnresolvedSymbolName(f.name) {
		f.unresolved = true
		if f.module != "" && !strings.EqualFold(f.module, "[unknown]") && !strings.EqualFold(f.module, "unknown") {
			f.name = shortModuleName(f.module)
		} else {
			f.name = "[unknown]"
			f.module = "[unknown]"
		}
	}
	return f
}

func foldNormalizedPerfFrames(procFrame frameItem, leafFirst []frameItem, acc *perfAccumulator) []frameItem {
	return foldNormalizedPerfFramesInto(make([]frameItem, 0, len(leafFirst)+1), procFrame, leafFirst)
}

func foldNormalizedPerfFramesInto(dst []frameItem, procFrame frameItem, leafFirst []frameItem) []frameItem {
	dst = append(dst, procFrame)
	for i := len(leafFirst) - 1; i >= 0; i-- {
		f := leafFirst[i]
		if f.name == "" {
			continue
		}
		if len(dst) > 1 {
			prev := dst[len(dst)-1]
			if prev.unresolved && f.unresolved && prev.module == f.module && prev.module != "process" {
				continue
			}
		}
		dst = append(dst, f)
	}
	return dst
}

func frameTrieKey(f frameItem) string {
	if f.unresolved && f.module != "" {
		return f.name + "\x00" + f.module
	}
	return f.name
}

func trieNodeKey(n *trieNode) string {
	if n.unresolved && n.module != "" {
		return n.name + "\x00" + n.module
	}
	return n.name
}

// buildFlameGraphResponse 将栈列表聚合为火焰图树与热点函数排行榜 (保留对外公共兼容层)
func buildFlameGraphResponse(stacks []rawStack, eventName string, ignoredEvents map[string]int) (*model.ChartDataResponse, error) {
	acc := newPerfAccumulator(2000000)
	for _, s := range stacks {
		if err := acc.AddSample(s.frames, s.count); err != nil {
			return nil, err
		}
	}
	return acc.ToResponse(eventName, ignoredEvents)
}

func mathRound2(val float64) float64 {
	return float64(int64(val*100+0.5)) / 100
}
