package ai

import (
	"bufio"
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
)

// SaliencyKeyword 定义高熵 INFO 词法分类配置项
type SaliencyKeyword struct {
	Keyword  string
	Category string
}

// DefaultSaliencyDictionary 五大高价值高熵诱因词典 (保持全局可配置与热更新)
var defaultSaliencyDictionary = []SaliencyKeyword{
	// 1. CONFIG & LIFECYCLE (变更与生命周期)
	{"reload", "CONFIG_LIFECYCLE"},
	{"config", "CONFIG_LIFECYCLE"},
	{"update", "CONFIG_LIFECYCLE"},
	{"apply", "CONFIG_LIFECYCLE"},
	{"enable", "CONFIG_LIFECYCLE"},
	{"disable", "CONFIG_LIFECYCLE"},
	{"feature flag", "CONFIG_LIFECYCLE"},
	{"shutting down", "CONFIG_LIFECYCLE"},
	{"graceful", "CONFIG_LIFECYCLE"},
	{"draining", "CONFIG_LIFECYCLE"},
	{"maintenance", "CONFIG_LIFECYCLE"},
	{"scrub", "CONFIG_LIFECYCLE"},
	{"deep-scrub", "CONFIG_LIFECYCLE"},
	{"compaction", "CONFIG_LIFECYCLE"},

	// 2. TOPOLOGY (拓扑与状态变更)
	{"down", "TOPOLOGY"},
	{"evict", "TOPOLOGY"},
	{"lost lease", "TOPOLOGY"},
	{"election", "TOPOLOGY"},
	{"term", "TOPOLOGY"},
	{"rebalance", "TOPOLOGY"},
	{"failover", "TOPOLOGY"},
	{"isolate", "TOPOLOGY"},
	{"peering", "TOPOLOGY"},
	{"quorum lost", "TOPOLOGY"},

	// 3. RESOURCE (资源与调度压力)
	{"cgroup", "RESOURCE"},
	{"throttle", "RESOURCE"},
	{"memory pressure", "RESOURCE"},
	{"gc pause", "RESOURCE"},
	{"oom", "RESOURCE"},
	{"high alloc", "RESOURCE"},
	{"compact", "RESOURCE"},

	// 4. STORAGE (存储底层异动)
	{"remount read-only", "STORAGE"},
	{"flush timeout", "STORAGE"},
	{"wal commit slow", "STORAGE"},
	{"journal full", "STORAGE"},
	{"xfs", "STORAGE"},
	{"ext4", "STORAGE"},
	{"sync stalled", "STORAGE"},

	// 5. NETWORK (网络与传输断开)
	{"connection reset", "NETWORK"},
	{"tcp rst", "NETWORK"},
	{"reconnect attempt", "NETWORK"},
	{"socket closed", "NETWORK"},
	{"broken pipe", "NETWORK"},
	{"disconnect", "NETWORK"},
}

// 低熵常规心跳过滤词表 (无害例行打点直接忽略)
var benignInfoKeywords = []string{
	"heartbeat ok",
	"ping ok",
	"heartbeat active",
	"status tick",
	"health ok",
	"keepalive ok",
	"probe ack",
	"stat ticker",
	"health check ok",
	"heartbeat success",
	"alive",
}

// SaliencyDictionaryManager 动态管理高熵词表
type SaliencyDictionaryManager struct {
	mu       sync.RWMutex
	keywords []SaliencyKeyword
	benigns  []string
}

var globalSaliencyDict = &SaliencyDictionaryManager{
	keywords: defaultSaliencyDictionary,
	benigns:  benignInfoKeywords,
}

// SetCustomSaliencyKeywords 动态扩展或覆盖诱因词库
func SetCustomSaliencyKeywords(keywords []SaliencyKeyword) {
	globalSaliencyDict.mu.Lock()
	defer globalSaliencyDict.mu.Unlock()
	if len(keywords) > 0 {
		globalSaliencyDict.keywords = keywords
	}
}

// MatchSaliencyCategory 评估单行日志是否具备高熵诱因特征，命中时返回分类
func MatchSaliencyCategory(lineLower string) (string, bool) {
	globalSaliencyDict.mu.RLock()
	defer globalSaliencyDict.mu.RUnlock()

	// 1. 先排除低熵例行打点
	for _, b := range globalSaliencyDict.benigns {
		if strings.Contains(lineLower, b) {
			return "", false
		}
	}

	// 2. 匹配五大类高熵关键词
	for _, item := range globalSaliencyDict.keywords {
		if strings.Contains(lineLower, item.Keyword) {
			return item.Category, true
		}
	}

	return "", false
}

// InfoRingBuffer 高性能固定容量环形缓冲池 (单遍流式扫描暂存)
type InfoRingBuffer struct {
	mu       sync.Mutex
	capacity int
	entries  []model.PreIncidentSaliencyEvent
	head     int
	size     int
}

// NewInfoRingBuffer 创建指定容量的环形缓冲区 (默认 50 条)
func NewInfoRingBuffer(capacity int) *InfoRingBuffer {
	if capacity <= 0 {
		capacity = 50
	}
	return &InfoRingBuffer{
		capacity: capacity,
		entries:  make([]model.PreIncidentSaliencyEvent, capacity),
	}
}

// Add 尝试收录一行高熵 INFO 日志
func (rb *InfoRingBuffer) Add(lineNum int64, ts string, rawContent string) bool {
	contentTrimmed := strings.TrimSpace(rawContent)
	if contentTrimmed == "" {
		return false
	}
	contentLower := strings.ToLower(contentTrimmed)

	category, matched := MatchSaliencyCategory(contentLower)
	if !matched {
		return false
	}

	rb.mu.Lock()
	defer rb.mu.Unlock()

	idx := (rb.head + rb.size) % rb.capacity
	if rb.size == rb.capacity {
		rb.head = (rb.head + 1) % rb.capacity
	} else {
		rb.size++
	}

	rb.entries[idx] = model.PreIncidentSaliencyEvent{
		LineNumber: lineNum,
		Timestamp:  ts,
		Category:   category,
		Content:    contentTrimmed,
	}

	return true
}

// ExtractPreIncidentWindow 逆向抓取首发转折点前序窗口内的高熵 INFO 事件
// targetTime: 故障突变时间戳；targetLine: 故障首发行号；windowSeconds: 追溯时长 (秒，默认 60s)；maxLines: 最大条数 (默认 15)
func (rb *InfoRingBuffer) ExtractPreIncidentWindow(
	targetTime time.Time,
	targetLine int64,
	windowSeconds float64,
	maxLines int,
) []model.PreIncidentSaliencyEvent {
	rb.mu.Lock()
	defer rb.mu.Unlock()

	if rb.size == 0 || targetLine <= 0 {
		return nil
	}

	if windowSeconds <= 0 {
		windowSeconds = 60.0
	}
	if maxLines <= 0 {
		maxLines = 15
	}

	var candidates []model.PreIncidentSaliencyEvent
	hasTargetTime := !targetTime.IsZero()

	// 从最晚发生的日志倒序遍历
	for i := rb.size - 1; i >= 0; i-- {
		idx := (rb.head + i) % rb.capacity
		ev := rb.entries[idx]

		// 只能抓取发生在该故障突变点之前的日志
		if ev.LineNumber >= targetLine {
			continue
		}

		// 若时间戳有效，做时间窗口校验
		if hasTargetTime && ev.Timestamp != "" {
			if t, ok := parseLogTimeToTime(ev.Timestamp); ok {
				diff := targetTime.Sub(t).Seconds()
				if diff < 0 || diff > windowSeconds {
					// 超过时间窗口
					continue
				}
			}
		} else {
			// 若无时间戳，按物理行跨度兜底（最多向前推 300 行）
			if targetLine-ev.LineNumber > 300 {
				continue
			}
		}

		candidates = append(candidates, ev)
		if len(candidates) >= maxLines {
			break
		}
	}

	// 恢复时间先后顺序
	for i, j := 0, len(candidates)-1; i < j; i, j = i+1, j-1 {
		candidates[i], candidates[j] = candidates[j], candidates[i]
	}

	return candidates
}

// isHighSeverityLogLevel 准确探测是否属于 WARN/ERROR/FATAL 等高危严重级别，避免误将告警作为正常 INFO 诱因收录
func isHighSeverityLogLevel(lineBytes []byte) bool {
	lvl := detectLogLevelBytes(lineBytes)
	return lvl != "INFO" && lvl != "DEBUG" && lvl != "TRACE"
}

// ExtractPreIncidentWindowFromFile 针对确立的故障突变锚点执行有界二次反向扫描
// 严格控制扫描边界 (最多向前追溯 1000 行)、最大单行长度 (64KB 自动截断容错)、关键字过滤与上下文取消检查
// 即使后续有成千上万行正常日志，也绝不丢弃突变点前序高熵 INFO 诱因
func ExtractPreIncidentWindowFromFile(
	ctx context.Context,
	filePath string,
	targetLine int64,
	targetTime time.Time,
	windowSeconds float64,
	maxLines int,
	extraOpts ...string,
) ([]model.PreIncidentSaliencyEvent, error) {
	if targetLine <= 1 || filePath == "" {
		return nil, nil
	}
	if windowSeconds <= 0 {
		windowSeconds = 60.0
	}
	if maxLines <= 0 {
		maxLines = 15
	}

	relPath := ""
	fileVersion := ""
	archiveID := ""
	if len(extraOpts) > 0 {
		relPath = extraOpts[0]
	}
	if len(extraOpts) > 1 {
		fileVersion = extraOpts[1]
	}
	if len(extraOpts) > 2 {
		archiveID = extraOpts[2]
	}

	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, sErr := f.Stat()
	if sErr != nil {
		return nil, sErr
	}

	// 确定有界扫描起点：最多向前检索 1000 行
	startScanLine := targetLine - 1000
	if startScanLine < 1 {
		startScanLine = 1
	}

	// 严格以快照字节上限限制读取，杜绝不断追加写入的大文件无界读取
	reader := bufio.NewReaderSize(io.LimitReader(f, fi.Size()), 64*1024)
	var currentLine int64 = 0
	var candidates []model.PreIncidentSaliencyEvent
	hasTargetTime := !targetTime.IsZero()

	for {
		currentLine++

		// 关键防护 1: context 取消检查必须在跳过前序行之前执行，确保对超大文件扫描立即可取消
		if ctx != nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			default:
			}
		}

		if currentLine >= targetLine {
			break
		}

		lineBytes, isPrefix, rErr := reader.ReadLine()
		if rErr != nil {
			if rErr == io.EOF {
				break
			}
			return nil, rErr
		}

		// 关键防护 2: 若单行超过 64KB，循环丢弃后续分片，但不让扫描静默失败
		for isPrefix {
			_, isPrefix, rErr = reader.ReadLine()
			if rErr != nil {
				break
			}
		}

		if currentLine < startScanLine {
			continue
		}

		// 关键防护 3: 准确过滤 WARN/ERROR/FATAL 告警日志，严禁将告警混入正常 INFO 诱因
		if isHighSeverityLogLevel(lineBytes) {
			continue
		}

		lineLower := strings.ToLower(string(lineBytes))
		category, matched := MatchSaliencyCategory(lineLower)
		if !matched {
			continue
		}

		lineStr := strings.TrimSpace(string(lineBytes))
		var tsStr string
		var t time.Time
		var ok bool
		t, tsStr, ok = indexer.ExtractSearchTimestamp(lineStr)

		if hasTargetTime && ok && !t.IsZero() {
			diff := targetTime.Sub(t).Seconds()
			if diff < 0 || diff > windowSeconds {
				continue
			}
		} else if targetLine-currentLine > 300 {
			// 若无时间戳，物理跨度超过 300 行则忽略
			continue
		}

		evID := ""
		if relPath != "" {
			evID = GenerateEvidenceIDWithArchive(archiveID, relPath, currentLine, currentLine, fileVersion)
		}

		candidates = append(candidates, model.PreIncidentSaliencyEvent{
			EvidenceID: evID,
			LineNumber: currentLine,
			Timestamp:  tsStr,
			Category:   category,
			Content:    lineStr,
		})

		// 保持有界队列，避免内存膨胀
		if len(candidates) > maxLines*2 {
			candidates = candidates[1:]
		}
	}

	if len(candidates) > maxLines {
		candidates = candidates[len(candidates)-maxLines:]
	}

	return candidates, nil
}
