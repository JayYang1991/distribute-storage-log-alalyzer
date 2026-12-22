package model

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FaultSeverity 故障等级
const (
	SeverityFatal    = "FATAL"
	SeverityCritical = "CRITICAL"
	SeverityWarning  = "WARNING"
	SeverityInfo     = "INFO"
)

// ParseValueMapping 将字符串格式（JSON 字符串、嵌套 JSON 字典、换行/分号/逗号分隔的键值对等）解析为 map[string]string 字典
func ParseValueMapping(raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}

	// 1. 优先尝试作为 JSON 反序列化 (支持嵌套分组对象如 {"code": {"0x15": "SCSI"}} 与平铺对象)
	var anyMap map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &anyMap); err == nil && len(anyMap) > 0 {
		res := make(map[string]string)
		for k, v := range anyMap {
			if subMap, ok := v.(map[string]interface{}); ok {
				for subK, subV := range subMap {
					res[fmt.Sprintf("[%s]%s", strings.TrimSpace(k), strings.TrimSpace(subK))] = fmt.Sprintf("%v", subV)
				}
			} else {
				res[k] = fmt.Sprintf("%v", v)
			}
		}
		if len(res) > 0 {
			return res
		}
	}

	// 2. 尝试解析分隔符文本 (支持换行符、分号、回车)
	delims := func(r rune) bool {
		return r == '\n' || r == '\r' || r == ';'
	}
	parts := strings.FieldsFunc(raw, delims)
	if len(parts) <= 1 && !strings.ContainsAny(raw, "\n\r;") && strings.Count(raw, ",") > 0 && !strings.HasPrefix(raw, "{") {
		// 逗号分隔的多组键值对，如 "[1]0x15:SCSI, [2]0x20:ECC"
		parts = strings.Split(raw, ",")
	}

	res := make(map[string]string)
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		var k, v string
		if idx := strings.Index(p, "=>"); idx != -1 {
			k, v = strings.TrimSpace(p[:idx]), strings.TrimSpace(p[idx+2:])
		} else if idx := strings.Index(p, "➔"); idx != -1 {
			k, v = strings.TrimSpace(p[:idx]), strings.TrimSpace(p[idx+len("➔"):])
		} else if idx := strings.Index(p, "->"); idx != -1 {
			k, v = strings.TrimSpace(p[:idx]), strings.TrimSpace(p[idx+2:])
		} else if idx := strings.Index(p, "="); idx != -1 {
			k, v = strings.TrimSpace(p[:idx]), strings.TrimSpace(p[idx+1:])
		} else if idx := strings.Index(p, ":"); idx != -1 {
			k, v = strings.TrimSpace(p[:idx]), strings.TrimSpace(p[idx+1:])
		}
		k = strings.Trim(k, `"'`)
		v = strings.Trim(v, `"'`)
		if k != "" && v != "" {
			// 规范化分组键: 如果形如 "[group] raw"
			if strings.HasPrefix(k, "[") && strings.Contains(k, "]") {
				bEnd := strings.Index(k, "]")
				grp := strings.TrimSpace(k[1:bEnd])
				subK := strings.TrimSpace(k[bEnd+1:])
				if grp != "" && subK != "" {
					k = fmt.Sprintf("[%s]%s", grp, subK)
				}
			}
			res[k] = v
		}
	}

	if len(res) > 0 {
		return res
	}
	return nil
}

// LookupValueMapping 根据分组名称/分组编号及原始捕获子串查找翻译结论
// 匹配优先级:
// 1. 指定分组名精确映射: [name]rawVal, name:rawVal, name.rawVal (忽略大小写)
// 2. 指定分组编号精确映射: [idx]rawVal, idx:rawVal, idx.rawVal (如 [1]rawVal)
// 3. 全局通用映射: rawVal, [ALL]rawVal, [*]rawVal
func LookupValueMapping(mapping map[string]string, groupName string, groupIdx int, rawVal string) (string, bool) {
	if len(mapping) == 0 || rawVal == "" {
		return rawVal, false
	}

	keysToTry := func(grp, val string) []string {
		var list []string
		if grp != "" {
			list = append(list,
				fmt.Sprintf("[%s]%s", grp, val),
				fmt.Sprintf("%s:%s", grp, val),
				fmt.Sprintf("%s.%s", grp, val),
			)
		} else {
			list = append(list,
				val,
				fmt.Sprintf("[*]%s", val),
				fmt.Sprintf("[ALL]%s", val),
				fmt.Sprintf("[all]%s", val),
			)
		}
		return list
	}

	valsToTry := []string{rawVal, strings.ToUpper(rawVal), strings.ToLower(rawVal)}

	// 1. 尝试按 groupName 匹配
	if groupName != "" {
		for _, v := range valsToTry {
			for _, k := range keysToTry(groupName, v) {
				if mapped, ok := mapping[k]; ok {
					return mapped, true
				}
			}
			for _, k := range keysToTry(strings.ToLower(groupName), v) {
				if mapped, ok := mapping[k]; ok {
					return mapped, true
				}
			}
			for _, k := range keysToTry(strings.ToUpper(groupName), v) {
				if mapped, ok := mapping[k]; ok {
					return mapped, true
				}
			}
		}
	}

	// 2. 尝试按 groupIdx 匹配 (如 "1", "2")
	if groupIdx > 0 {
		idxStr := strconv.Itoa(groupIdx)
		for _, v := range valsToTry {
			for _, k := range keysToTry(idxStr, v) {
				if mapped, ok := mapping[k]; ok {
					return mapped, true
				}
			}
		}
	}

	// 3. 尝试全局通用匹配 (无分组前缀或 ALL / *)
	for _, v := range valsToTry {
		for _, k := range keysToTry("", v) {
			if mapped, ok := mapping[k]; ok {
				return mapped, true
			}
		}
	}

	// 4. 尝试默认兜底映射 (如 __default__, default, *)
	defaultKeys := []string{"__default__", "default", "*"}
	if groupName != "" {
		for _, dk := range defaultKeys {
			for _, k := range keysToTry(groupName, dk) {
				if mapped, ok := mapping[k]; ok {
					return strings.ReplaceAll(mapped, "{value}", rawVal), true
				}
			}
			for _, k := range keysToTry(strings.ToLower(groupName), dk) {
				if mapped, ok := mapping[k]; ok {
					return strings.ReplaceAll(mapped, "{value}", rawVal), true
				}
			}
		}
	}
	if groupIdx > 0 {
		idxStr := strconv.Itoa(groupIdx)
		for _, dk := range defaultKeys {
			for _, k := range keysToTry(idxStr, dk) {
				if mapped, ok := mapping[k]; ok {
					return strings.ReplaceAll(mapped, "{value}", rawVal), true
				}
			}
		}
	}
	for _, dk := range defaultKeys {
		for _, k := range keysToTry("", dk) {
			if mapped, ok := mapping[k]; ok {
				return strings.ReplaceAll(mapped, "{value}", rawVal), true
			}
		}
	}

	return rawVal, false
}

// 架构分层拓扑常量定义 (Layer 1~5，数值越小越靠近物理底层，在根因仲裁中优先级越高)
const (
	LayerHardware    = 1 // 1、物理硬件层 (磁盘坏道/掉盘/物理网卡/内存ECC/阵列卡)
	LayerKernel      = 2 // 2、系统内核层 (SCSI链路异常/内核挂起/OOM/驱动异常)
	LayerPersistence = 3 // 3、持久化层 (OSD/Chunk/元数据/WAL/Journal/状态协商失败)
	LayerService     = 4 // 4、服务层 (iSCSI/NFS/S3/网关接入/连接池满/RPC调度/QoS反压)
	LayerBusiness    = 5 // 5、计算业务层 (计算客户端/文件系统只读/任务阻塞>120s/挂载超时/容器业务Pod)

	// 历史兼容别名
	LayerStorageCore   = LayerPersistence
	LayerStorageAccess = LayerService
	LayerCompute       = LayerBusiness
)

// 规则性质角色常量定义
const (
	RuleRoleOrigin  = "origin"  // 原发根因型错误 (自身真正出错)
	RuleRoleSymptom = "symptom" // 次生反压/现象型错误 (因上下游阻塞被迫表现出的受害症状)
)

// Rule 故障匹配规则
type Rule struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	StorageType     string            `json:"storage_type"` // Ceph, HDFS, MinIO, GlusterFS, Generic
	Severity        string            `json:"severity"`     // FATAL, CRITICAL, WARNING, INFO
	Pattern         string            `json:"pattern"`      // 正则或关键词
	IsRegex         bool              `json:"is_regex"`
	FilePathPattern string            `json:"file_path_pattern"` // 指定匹配的文件名或全路径 (支持通配符，为空匹配全部日志)
	Description     string            `json:"description"`
	Suggestion      string            `json:"suggestion"`              // 专家排查建议
	ValueMapping    map[string]string `json:"value_mapping,omitempty"` // 正则表达式匹配字符串到故障描述结论的映射转换字典
	Layer           int               `json:"layer,omitempty"`         // 架构分层: 1(物理硬件层), 2(系统内核层), 3(持久化层), 4(服务层), 5(计算业务层)
	Role            string            `json:"role,omitempty"`          // 规则角色: origin (原发), symptom (次生现象)
	Suppresses      []string          `json:"suppresses,omitempty"`    // 显式抑制的规则ID或特征
	Enabled         bool              `json:"enabled"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

// UnmarshalJSON 兼容处理 JSON 中 value_mapping 字段既可为对象映射也可为序列化字符串，并实现历史存量规则自适应平滑升级与架构分层/角色识别
func (r *Rule) UnmarshalJSON(data []byte) error {
	type Alias Rule
	aux := &struct {
		RawMapping json.RawMessage `json:"value_mapping,omitempty"`
		Enabled    *bool           `json:"enabled,omitempty"`
		Layer      json.RawMessage `json:"layer,omitempty"`
		Role       json.RawMessage `json:"role,omitempty"`
		// 支持中文键名直接解析
		NameZH     string          `json:"规则名称,omitempty"`
		StorageZH  string          `json:"服务类型,omitempty"`
		SevZH      string          `json:"严重级别,omitempty"`
		PatternZH  string          `json:"匹配特征,omitempty"`
		IsRegexZH  *bool           `json:"是否正则,omitempty"`
		FilePathZH string          `json:"作用文件,omitempty"`
		DescZH     string          `json:"故障描述,omitempty"`
		SuggZH     string          `json:"处置建议,omitempty"`
		EnabledZH  *bool           `json:"是否启用,omitempty"`
		LayerZH    json.RawMessage `json:"架构分层,omitempty"`
		RoleZH     json.RawMessage `json:"规则角色,omitempty"`
		*Alias
	}{
		Alias: (*Alias)(r),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if len(aux.RawMapping) > 0 {
		var str string
		if err := json.Unmarshal(aux.RawMapping, &str); err == nil {
			r.ValueMapping = ParseValueMapping(str)
		} else {
			r.ValueMapping = ParseValueMapping(string(aux.RawMapping))
		}
	}

	// 中文别名回填兜底
	if r.Name == "" && aux.NameZH != "" {
		r.Name = aux.NameZH
	}
	if r.StorageType == "" && aux.StorageZH != "" {
		r.StorageType = aux.StorageZH
	}
	if r.Severity == "" && aux.SevZH != "" {
		r.Severity = aux.SevZH
	}
	if r.Pattern == "" && aux.PatternZH != "" {
		r.Pattern = aux.PatternZH
	}
	if aux.IsRegexZH != nil {
		r.IsRegex = *aux.IsRegexZH
	}
	if r.FilePathPattern == "" && aux.FilePathZH != "" {
		r.FilePathPattern = aux.FilePathZH
	}
	if r.Description == "" && aux.DescZH != "" {
		r.Description = aux.DescZH
	}
	if r.Suggestion == "" && aux.SuggZH != "" {
		r.Suggestion = aux.SuggZH
	}

	// 1. 平滑升级：历史老数据若未包含 enabled 字段，默认为启用状态 (true)，避免老规则被误禁用
	if aux.Enabled != nil {
		r.Enabled = *aux.Enabled
	} else if aux.EnabledZH != nil {
		r.Enabled = *aux.EnabledZH
	} else {
		r.Enabled = true
	}

	// 2. 解析分层 (layer) 与因果角色 (role)
	var rawLayerVal interface{}
	if len(aux.Layer) > 0 {
		_ = json.Unmarshal(aux.Layer, &rawLayerVal)
	} else if len(aux.LayerZH) > 0 {
		_ = json.Unmarshal(aux.LayerZH, &rawLayerVal)
	}
	if rawLayerVal != nil {
		r.Layer = NormalizeLayer(rawLayerVal, 0)
	}

	var rawRoleVal interface{}
	if len(aux.Role) > 0 {
		_ = json.Unmarshal(aux.Role, &rawRoleVal)
	} else if len(aux.RoleZH) > 0 {
		_ = json.Unmarshal(aux.RoleZH, &rawRoleVal)
	}
	if rawRoleVal != nil {
		r.Role = NormalizeRole(rawRoleVal, "")
	}

	// 3. 自适应推断补全缺失的架构分层 (Layer 1~5) 与因果角色 (Role)
	if r.Layer <= 0 || r.Role == "" {
		il, ir := InferRuleLayerAndRole(r.Name, r.Pattern, r.StorageType, r.Description)
		if r.Layer <= 0 {
			r.Layer = il
		}
		if r.Role == "" {
			r.Role = ir
		}
	}
	r.Role = NormalizeRole(r.Role, RuleRoleOrigin)

	// 4. 平滑升级：补齐默认系统服务类型
	if strings.TrimSpace(r.StorageType) == "" {
		r.StorageType = "Generic"
	}

	return nil
}

// InferRuleLayerAndRole 针对未打标规则根据名称、特征、服务类型与描述进行智能层级与角色推断
func InferRuleLayerAndRole(name, pattern, storageType, desc string) (int, string) {
	combined := strings.ToLower(fmt.Sprintf("%s %s %s %s", name, pattern, storageType, desc))

	// L1: 1、物理硬件层 (硬盘坏道、介质错误、SMART、物理网卡、物理链路、掉盘、阵列卡)
	if strings.Contains(combined, "buffer i/o error") ||
		strings.Contains(combined, "medium error") ||
		strings.Contains(combined, "bad sector") ||
		strings.Contains(combined, "bad block") ||
		strings.Contains(combined, "smart") ||
		strings.Contains(combined, "disk error") ||
		strings.Contains(combined, "drive timeout") ||
		strings.Contains(combined, "disk not found") ||
		strings.Contains(combined, "link is down") ||
		strings.Contains(combined, "nic ") ||
		strings.Contains(combined, "掉盘") ||
		strings.Contains(combined, "物理磁盘") ||
		strings.Contains(combined, "硬件错误") {
		return LayerHardware, RuleRoleOrigin
	}

	// L2: 2、系统内核层 (SCSI链路超时重置、内核hung_task、内存OOM、Panic、驱动异常)
	if strings.Contains(combined, "scsi") ||
		strings.Contains(combined, "out of memory") ||
		strings.Contains(combined, "oom-killer") ||
		strings.Contains(combined, "oom_reaper") ||
		strings.Contains(combined, "kernel panic") ||
		strings.Contains(combined, "hung_task") ||
		strings.Contains(combined, "kern.log") {
		return LayerKernel, RuleRoleOrigin
	}

	// L5: 5、计算业务层 (计算客户端、文件系统只读、挂载点I/O超时、Task blocked > 120s、Pod Crash、应用写超时)
	if strings.Contains(combined, "task blocked") ||
		strings.Contains(combined, "remounted read-only") ||
		strings.Contains(combined, "read-only file system") ||
		strings.Contains(combined, "mount") ||
		strings.Contains(combined, "client") ||
		strings.Contains(combined, "ext4_lookup") ||
		strings.Contains(combined, "xfs_force_shutdown") {
		return LayerBusiness, RuleRoleSymptom
	}

	// L4: 4、服务层 (iSCSI、NFS、S3网关、服务连接池满、RPC超时、QoS令牌限流、VAAI并发、超时反压)
	if strings.Contains(combined, "qos") ||
		strings.Contains(combined, "token") ||
		strings.Contains(combined, "concur") ||
		strings.Contains(combined, "throttle") ||
		strings.Contains(combined, "限流") ||
		strings.Contains(combined, "vaai") ||
		strings.Contains(combined, "gateway") ||
		strings.Contains(combined, "iscsi") ||
		strings.Contains(combined, "nfs") ||
		strings.Contains(combined, "s3") ||
		strings.Contains(combined, "rgw") ||
		strings.Contains(combined, "令牌") ||
		strings.Contains(combined, "retry") ||
		strings.Contains(combined, "timeout") ||
		strings.Contains(combined, "超时") {
		return LayerService, RuleRoleSymptom
	}

	// L3: 3、持久化层 (OSD崩溃下线、读写Index失败、Chunk损坏、心跳超时、WAL、Journal、数据一致性校验失败)
	if strings.Contains(combined, "read from index") ||
		strings.Contains(combined, "write to index") ||
		strings.Contains(combined, "index failed") ||
		strings.Contains(combined, "osd down") ||
		strings.Contains(combined, "failed to start osd") ||
		strings.Contains(combined, "peering") ||
		strings.Contains(combined, "heartbeat") ||
		strings.Contains(combined, "datanode") ||
		strings.Contains(combined, "namenode") ||
		strings.Contains(combined, "dif") ||
		strings.Contains(combined, "wal") ||
		strings.Contains(combined, "journal") ||
		strings.Contains(combined, "verify failed") {
		return LayerPersistence, RuleRoleOrigin
	}

	// 默认兜底：L3 持久化层，原发根因型
	return LayerPersistence, RuleRoleOrigin
}

// NormalizeLayer 格式化层级输入 (兼容数字 1~5，或 "L1", "hardware", "物理硬件", "持久化", "服务", "计算业务" 等字符串)
func NormalizeLayer(raw interface{}, defaultLayer int) int {
	if raw == nil {
		return defaultLayer
	}
	switch v := raw.(type) {
	case int:
		if v >= 1 && v <= 5 {
			return v
		}
	case float64:
		iv := int(v)
		if iv >= 1 && iv <= 5 {
			return iv
		}
	case string:
		s := strings.TrimSpace(strings.ToLower(v))
		switch {
		case s == "1" || s == "l1" || strings.Contains(s, "hard") || strings.Contains(s, "硬件") || strings.Contains(s, "物理"):
			return LayerHardware
		case s == "2" || s == "l2" || strings.Contains(s, "kern") || strings.Contains(s, "内核"):
			return LayerKernel
		case s == "3" || s == "l3" || strings.Contains(s, "persist") || strings.Contains(s, "持久") || strings.Contains(s, "core") || strings.Contains(s, "引擎") || strings.Contains(s, "存储核心"):
			return LayerPersistence
		case s == "4" || s == "l4" || strings.Contains(s, "serv") || strings.Contains(s, "服务") || strings.Contains(s, "access") || strings.Contains(s, "接入") || strings.Contains(s, "网关") || strings.Contains(s, "协议"):
			return LayerService
		case s == "5" || s == "l5" || strings.Contains(s, "busi") || strings.Contains(s, "业务") || strings.Contains(s, "comp") || strings.Contains(s, "计算") || strings.Contains(s, "客户"):
			return LayerBusiness
		}
	}
	return defaultLayer
}

// NormalizeRole 格式化角色输入 (兼容 "origin", "原发", "根因", "诱发根因", "symptom", "次生", "伴生", "伴生表象" 等多种中英文表达)
func NormalizeRole(raw interface{}, defaultRole string) string {
	if raw == nil {
		return defaultRole
	}
	var s string
	switch v := raw.(type) {
	case string:
		s = strings.TrimSpace(strings.ToLower(v))
	case []byte:
		s = strings.TrimSpace(strings.ToLower(string(v)))
	default:
		s = strings.TrimSpace(strings.ToLower(fmt.Sprintf("%v", raw)))
	}
	if s == "" {
		return defaultRole
	}
	switch {
	case s == "origin" || s == "root" || s == "cause" || s == "root_cause" || s == "1" ||
		strings.Contains(s, "原发") || strings.Contains(s, "根因") || strings.Contains(s, "诱发"):
		return RuleRoleOrigin
	case s == "symptom" || s == "phenomenon" || s == "2" ||
		strings.Contains(s, "次生") || strings.Contains(s, "伴生") || strings.Contains(s, "表象") || strings.Contains(s, "反压"):
		return RuleRoleSymptom
	default:
		if s == RuleRoleOrigin || s == RuleRoleSymptom {
			return s
		}
		return defaultRole
	}
}

// DiagnosisEvent 诊断命中的故障事件
type DiagnosisEvent struct {
	ID                string `json:"id"`
	ArchiveID         string `json:"archive_id"`
	RuleID            string `json:"rule_id"`
	RuleName          string `json:"rule_name"`
	Severity          string `json:"severity"`
	StorageType       string `json:"storage_type"`
	FilePath          string `json:"file_path"`
	LineNumber        int64  `json:"line_number"`
	MatchedContent    string `json:"matched_content"`
	Description       string `json:"description,omitempty"` // 替换正则匹配组及经 ValueMapping 翻译后的故障描述
	Suggestion        string `json:"suggestion"`
	Timestamp         string `json:"timestamp"`
	Layer             int    `json:"layer,omitempty"`              // 架构分层 (1~5)
	Role              string `json:"role,omitempty"`               // origin 或 symptom
	IsRootCause       bool   `json:"is_root_cause,omitempty"`      // 是否判定为核心故障根因
	Suppressed        bool   `json:"suppressed,omitempty"`         // 是否被因果抑制为次生伴生报错
	SuppressedByRule  string `json:"suppressed_by_rule,omitempty"` // 被哪个根因规则抑制
	SuppressionReason string `json:"suppression_reason,omitempty"` // 抑制原因说明
}

// LogPatternMutation 同一归档包内部日志故障模式突变识别结果
type LogPatternMutation struct {
	Pattern      string  `json:"pattern"`       // 突变的日志模板/特征
	Level        string  `json:"level"`         // 日志级别 (ERROR, FATAL, WARN)
	SampleLog    string  `json:"sample_log"`    // 典型样例日志
	SampleFile   string  `json:"sample_file"`   // 样例所在文件相对路径
	SampleLine   int64   `json:"sample_line"`   // 样例所在行号
	FirstSeen    string  `json:"first_seen"`    // 首次发生时间戳
	PeakTime     string  `json:"peak_time"`     // 突变峰值时间戳
	BaselineFreq float64 `json:"baseline_freq"` // 故障前期基线频次 (次/分钟)
	SurgeFreq    float64 `json:"surge_freq"`    // 突发期峰值频次 (次/分钟)
	SurgeRatio   float64 `json:"surge_ratio"`   // 突增暴涨倍数
	MutationType string  `json:"mutation_type"` // EMERGING (突发涌现模式), SURGING (频次暴增模式)
	Description  string  `json:"description"`   // 故障突变分析结论说明
}

// DiagnosisReport 压缩包自动诊断报告
type DiagnosisReport struct {
	// Bounded raw anomaly patterns supplement rule matches during RCA.
	ObservedPatterns []LogTemplate    `json:"observed_patterns,omitempty"`
	ArchiveID        string           `json:"archive_id"`
	UserID           string           `json:"user_id"`
	ArchiveName      string           `json:"archive_name"`
	Category         string           `json:"category,omitempty"` // 所属组件分类
	Status           string           `json:"status"`             // pending, running, completed, failed
	TotalEvents      int              `json:"total_events"`
	SeveritySummary  map[string]int   `json:"severity_summary"`
	StorageSummary   map[string]int   `json:"storage_summary"`
	Events           []DiagnosisEvent `json:"events"`
	HealthScore      int              `json:"health_score"` // 0-100
	SummaryText      string           `json:"summary_text"`
	AnalyzedAt       time.Time        `json:"analyzed_at"`

	// 根因智能收敛与次生抑制分析增强结果
	RootCauses      []DiagnosisEvent `json:"root_causes,omitempty"`      // 经四级仲裁收敛后的 1~2 项核心根因事件
	SuppressedCount int              `json:"suppressed_count,omitempty"` // 因果抑制的次生衍生报错总数

	// 故障模式突变与噪声过滤分析
	PatternMutations []LogPatternMutation `json:"pattern_mutations,omitempty"` // 同包内自动识别的故障模式突变
	IgnoredNoises    []string             `json:"ignored_noises,omitempty"`    // 诊断期识别并过滤的误打良性/噪声日志

	// AI 深度分析增强结果 (根因、传播链路、降噪忽略说明等)
	AIAnalysis *AIAnalysisResult `json:"ai_analysis,omitempty"`
}

// ArchiveCallbackReq Worker 异步解包与诊断完成后向 Manager 回调上报的数据包
type ArchiveCallbackReq struct {
	ArchiveID                string                    `json:"archive_id"`
	Category                 string                    `json:"category,omitempty"` // 自动识别出的分类
	SoftwareVersion          string                    `json:"software_version,omitempty"`
	SoftwareVersionSource    string                    `json:"software_version_source,omitempty"`
	DetectedVersions         []DetectedSoftwareVersion `json:"detected_versions,omitempty"`
	Status                   string                    `json:"status"`                    // ready, failed
	DiagnoseStatus           string                    `json:"diagnose_status,omitempty"` // pending, running, completed, failed
	ErrorMsg                 string                    `json:"error_msg,omitempty"`
	Files                    []*LogFileItem            `json:"files,omitempty"`
	FileCount                int                       `json:"file_count"`
	TotalLines               int64                     `json:"total_lines"`
	Size                     int64                     `json:"size,omitempty"`
	ExtractPath              string                    `json:"extract_path"`
	Report                   *DiagnosisReport          `json:"report,omitempty"`
	AppliedExtractScriptID   string                    `json:"applied_extract_script_id,omitempty"`
	AppliedExtractScriptName string                    `json:"applied_extract_script_name,omitempty"`
	RepackStatus             string                    `json:"repack_status,omitempty"`
	AppendRecord             *ArchiveAppendRecord      `json:"append_record,omitempty"`
}

// SearchQuery 日志检索请求
type SearchQuery struct {
	ArchiveID      string   `json:"archive_id"`
	FilePath       string   `json:"file_path"`
	FilePaths      []string `json:"file_paths,omitempty"`       // 限定多文件范围
	ExactFilePaths bool     `json:"exact_file_paths,omitempty"` // Authorization scopes must not use legacy substring matching.
	Keyword        string   `json:"keyword"`
	Terms          []string `json:"terms,omitempty"`    // 结构化多关键词列表
	Operator       string   `json:"operator,omitempty"` // AND 或 OR (默认 AND)
	IsRegex        bool     `json:"is_regex"`
	CaseSensitive  bool     `json:"case_sensitive"`
	WholeWord      bool     `json:"whole_word"` // 全词匹配模式
	Level          string   `json:"level"`      // ALL, INFO, WARN, ERROR, etc.
	StartTime      string   `json:"start_time"`
	EndTime        string   `json:"end_time"`
	Page           int      `json:"page"`
	PageSize       int      `json:"page_size"`
	Offset         int      `json:"offset,omitempty"`           // 精确起始偏移（用于单文件展开更多时避免跳行/重复）
	Limit          int      `json:"limit,omitempty"`            // 兼容限制字段 (等同于 PageSize 或 maxResults)
	ContextLines   int      `json:"context_lines"`              // 上下文前后行数，如 2
	GroupByFile    bool     `json:"group_by_file,omitempty"`    // 是否按命中文件分页返回文件分组预览
	PerFilePreview int      `json:"per_file_preview,omitempty"` // 每个文件首屏预览命中数（默认 10）
	FilePage       int      `json:"file_page,omitempty"`        // 文件分页页码（默认 1）
	FilePageSize   int      `json:"file_page_size,omitempty"`   // 每页返回的命中文件数（默认 20）
	FileSort       string   `json:"file_sort,omitempty"`        // 文件排序: "severity" | "hits" | "path"
}

func splitTrimNonEmpty(s, sep string) []string {
	parts := strings.Split(s, sep)
	var res []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			res = append(res, trimmed)
		}
	}
	return res
}

// NormalizedTerms 获取归一化检索词列表 (兼容单 Keyword 与分词 Terms)
func (q *SearchQuery) NormalizedTerms() []string {
	if len(q.Terms) > 0 {
		var res []string
		for _, t := range q.Terms {
			trimmed := strings.TrimSpace(t)
			if trimmed != "" {
				res = append(res, trimmed)
			}
		}
		if len(res) > 0 {
			return res
		}
	}
	kw := strings.TrimSpace(q.Keyword)
	if kw == "" {
		return nil
	}
	if !q.IsRegex && strings.Contains(kw, "&&") {
		return splitTrimNonEmpty(kw, "&&")
	}
	if !q.IsRegex && strings.Contains(kw, " | ") {
		return splitTrimNonEmpty(kw, " | ")
	}
	return []string{kw}
}

// NormalizedOperator 获取归一化操作符 (AND 或 OR)
func (q *SearchQuery) NormalizedOperator() string {
	op := strings.ToUpper(strings.TrimSpace(q.Operator))
	if op == "OR" || op == "ANY" {
		return "OR"
	}
	if !q.IsRegex && strings.Contains(q.Keyword, "&&") && (op == "" || op == "ALL" || op == "AND") {
		return "AND"
	}
	if !q.IsRegex && strings.Contains(q.Keyword, " | ") && (op == "" || op == "ALL") {
		return "OR"
	}
	return "AND"
}

// SearchHit 单条搜索命中
type SearchHit struct {
	FilePath      string   `json:"file_path"`
	LineNumber    int64    `json:"line_number"`
	Content       string   `json:"content"`
	Level         string   `json:"level"`
	Timestamp     string   `json:"timestamp"`
	ContextBefore []string `json:"context_before"`
	ContextAfter  []string `json:"context_after"`
}

// SearchFileSummary 单个文件的检索匹配汇总
type SearchFileSummary struct {
	FilePath  string `json:"file_path"`
	TotalHits int64  `json:"total_hits"`
	MaxLevel  string `json:"max_level,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// SearchFileGroup 按文件分组的检索结果载荷（支持首屏每文件预览 + 文件内独立翻页）
type SearchFileGroup struct {
	FilePath  string      `json:"file_path"`
	TotalHits int64       `json:"total_hits"`
	MaxLevel  string      `json:"max_level,omitempty"`
	Truncated bool        `json:"truncated,omitempty"`
	Hits      []SearchHit `json:"hits"`
	HasMore   bool        `json:"has_more,omitempty"`
}

// TimeHistogramBucket 单个时序分桶中的日志频次统计
type TimeHistogramBucket struct {
	Timestamp  string `json:"timestamp"`            // 桶时间刻度标签，如 "2026-09-12 14:00:00"
	StartTime  string `json:"start_time,omitempty"` // 该桶的起始时间窗口 (如 "2026-09-12 14:00:00")
	EndTime    string `json:"end_time,omitempty"`   // 该桶的结束时间窗口 (如 "2026-09-12 14:05:00")
	TotalCount int64  `json:"total_count"`          // 该时段总日志数
	InfoCount  int64  `json:"info_count"`           // INFO 级别日志数
	WarnCount  int64  `json:"warn_count"`           // WARN 级别日志数
	ErrorCount int64  `json:"error_count"`          // ERROR 级别日志数
	FatalCount int64  `json:"fatal_count"`          // FATAL 级别日志数
}

// LogTemplate 通用 Drain 日志模式提取聚类模板
type LogTemplate struct {
	ID         string   `json:"id"`                    // 模板唯一 ID
	Pattern    string   `json:"pattern"`               // 提取的通配模式 (例如: Failed to connect to <*>:<*>)
	Sample     string   `json:"sample"`                // 代表性原始日志样例
	SampleFile string   `json:"sample_file,omitempty"` // 样例所在相对文件路径 (例如: logs/ceph.log)
	SampleLine int64    `json:"sample_line,omitempty"` // 样例所在文件行号 (1-based)
	ArchiveID  string   `json:"archive_id,omitempty"`  // 所在归档包 ID
	Count      int64    `json:"count"`                 // 匹配该模板的日志频次
	Level      string   `json:"level,omitempty"`       // 聚合最高级别 (INFO/WARN/ERROR/FATAL)
	FirstSeen  string   `json:"first_seen,omitempty"`  // 首次出现时间
	LastSeen   string   `json:"last_seen,omitempty"`   // 最后出现时间
	LastLine   int64    `json:"last_line,omitempty"`   // 最后出现的物理行号
	Files      []string `json:"files,omitempty"`       // 关联文件列表
}

// 预处理规则类型
const (
	PreprocessTypeMask         = "mask"          // 动态变量通配替换 (如将租户ID/订单号等替换为 <*>)
	PreprocessTypeLevelMapping = "level_mapping" // 自定义特定模式映射为指定日志级别
)

// PreprocessRule 管理员定制文本预处理与变量掩码规则
type PreprocessRule struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`                   // 规则名称 (例如: "业务租户ID通配")
	Type        string    `json:"type"`                   // mask 或 level_mapping
	Pattern     string    `json:"pattern"`                // 正则表达式
	Replacement string    `json:"replacement,omitempty"`  // 替换占位符 (默认 <*>，或对应目标日志级别)
	TargetValue string    `json:"target_value,omitempty"` // 前端兼容别名字段 (与 Replacement 保持同步)
	Description string    `json:"description,omitempty"`  // 规则说明
	Enabled     bool      `json:"enabled"`                // 是否启用
	Order       int       `json:"order"`                  // 执行优先级顺序
	Priority    int       `json:"priority,omitempty"`     // 前端兼容别名字段 (与 Order 保持同步)
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// Normalize 同步与规整 Replacement/TargetValue 与 Order/Priority 双向字段
func (r *PreprocessRule) Normalize() {
	if r == nil {
		return
	}
	if r.Replacement == "" && r.TargetValue != "" {
		r.Replacement = r.TargetValue
	} else if r.TargetValue == "" && r.Replacement != "" {
		r.TargetValue = r.Replacement
	}
	if r.Order == 0 && r.Priority != 0 {
		r.Order = r.Priority
	} else if r.Priority == 0 && r.Order != 0 {
		r.Priority = r.Order
	}
}

// SubArchiveItem 归档包内嵌套子压缩包/独立子模块元数据
type SubArchiveItem struct {
	Name       string `json:"name"`        // 子包或子模块名称 (如 "node-01")
	Path       string `json:"path"`        // 相对解压路径 (如 "node-01" 或 "sosreport-node1")
	TotalFiles int    `json:"total_files"` // 涵盖的总文件数 (包含所有深层递归子文件)
	TotalSize  int64  `json:"total_size"`  // 占用空间字节数
	HasNested  bool   `json:"has_nested"`  // 是否包含更深层的嵌套目录或子包
}

// DiffTemplateItem 带对比度量的差分日志模式项
type DiffTemplateItem struct {
	LogTemplate
	CountA     int64   `json:"count_a"`     // 基准端出现次数
	CountB     int64   `json:"count_b"`     // 待测端出现次数
	SurgeRatio float64 `json:"surge_ratio"` // 突增倍率 (CountB / CountA)
	SurgeBadge string  `json:"surge_badge"` // 突增标识标签，如 "15x 暴涨"
	DiffType   string  `json:"diff_type"`   // SURGE (暴增), NEW (独有)
}

// DiffReport 双日志包横向基准差分对比报告
type DiffReport struct {
	ArchiveIDA       string             `json:"archive_id_a"`
	ArchiveNameA     string             `json:"archive_name_a"`
	SubPathA         string             `json:"sub_path_a,omitempty"` // 子包相对路径
	ArchiveIDB       string             `json:"archive_id_b"`
	ArchiveNameB     string             `json:"archive_name_b"`
	SubPathB         string             `json:"sub_path_b,omitempty"` // 子包相对路径
	ScopeType        string             `json:"scope_type,omitempty"` // inter_archive (跨包) 或 intra_archive (同包子包对比) 或 time_range (同文件时间段对比)
	FilePath         string             `json:"file_path,omitempty"`  // 单文件时间段对比模式下的目标文件相对路径
	StartTimeA       string             `json:"start_time_a,omitempty"`
	EndTimeA         string             `json:"end_time_a,omitempty"`
	StartTimeB       string             `json:"start_time_b,omitempty"`
	EndTimeB         string             `json:"end_time_b,omitempty"`
	TotalLinesA      int64              `json:"total_lines_a,omitempty"`
	TotalLinesB      int64              `json:"total_lines_b,omitempty"`
	TotalFilesA      int                `json:"total_files_a"`
	TotalFilesB      int                `json:"total_files_b"`
	AddedFiles       []string           `json:"added_files,omitempty"`
	RemovedFiles     []string           `json:"removed_files,omitempty"`
	TotalEventsA     int                `json:"total_events_a"`
	TotalEventsB     int                `json:"total_events_b"`
	SeverityA        map[string]int     `json:"severity_a"`
	SeverityB        map[string]int     `json:"severity_b"`
	NewFatalEvents   []DiagnosisEvent   `json:"new_fatal_events,omitempty"`
	NewTemplates     []LogTemplate      `json:"new_templates,omitempty"`     // 仅在对比包/时间段 B 中出现的新增异常模式
	SurgingTemplates []DiffTemplateItem `json:"surging_templates,omitempty"` // 已在基准中存在但频次急剧暴涨的异常模式
	ConfigDiff       *ConfigDiffReport  `json:"config_diff,omitempty"`       // 配置与系统参数差分比对子报告
	FilteredLevels   []string           `json:"filtered_levels,omitempty"`   // 差分对比时生效的日志级别过滤列表 (如 WARN, ERR, CRITIC)
	SummaryText      string             `json:"summary_text"`
	AnalyzedAt       time.Time          `json:"analyzed_at"`
	SuppressedNoises int                `json:"suppressed_noises,omitempty"` // 误报库过滤的已知良性/假告警模式数
}

// ConfigDiffProfile 自研/标准分布式系统配置差分规则模板
type ConfigDiffProfile struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Targets     []ConfigTargetRule `json:"targets"`
	NoiseKeys   []string           `json:"noise_keys"`
	RiskRules   []DynamicRiskRule  `json:"risk_rules"`
	Enabled     bool               `json:"enabled"`
	UpdatedAt   time.Time          `json:"updated_at"`
}

// ConfigTargetRule 目标文件通配与原语指定
type ConfigTargetRule struct {
	TargetName      string            `json:"target_name"`
	FilePathPattern string            `json:"file_path_pattern"` // 如 "**/ceph*.conf", "**/*_startup.log"
	Primitive       string            `json:"primitive"`         // generic_kv | hierarchical_flatten | regex_named_capture | log_startup_banner
	Options         map[string]string `json:"options"`
}

// DynamicRiskRule 动态高危参数判定表达式
type DynamicRiskRule struct {
	KeyPrefix   string `json:"key_prefix"` // 支持前缀或包含，如 "raft.heartbeat_timeout_ms"
	Operator    string `json:"operator"`   // ==, !=, >, <, >=, <=, in, not_in, contains, regex
	Threshold   string `json:"threshold"`
	RiskLevel   string `json:"risk_level"` // CRITICAL | WARNING | NOTICE
	Description string `json:"description"`
	Advice      string `json:"advice"`
}

// ConfigParamDiffItem 单条参数漂移明细
type ConfigParamDiffItem struct {
	Key         string `json:"key"`
	BaseValue   string `json:"base_value"`
	TargetValue string `json:"target_value"`
	Status      string `json:"status"`               // MODIFIED | ADDED | DELETED
	RiskLevel   string `json:"risk_level,omitempty"` // CRITICAL | WARNING | NOTICE
	RiskReason  string `json:"risk_reason,omitempty"`
	Advice      string `json:"advice,omitempty"`
	SourceFile  string `json:"source_file"`
}

// ConfigFileDiffItem 单文件差异汇总
type ConfigFileDiffItem struct {
	FilePath    string `json:"file_path"`
	DriftCount  int    `json:"drift_count"`
	BaseExists  bool   `json:"base_exists"`
	TargetExist bool   `json:"target_exists"`
}

// ConfigDiffReport 配置差分独立诊断子报告
type ConfigDiffReport struct {
	TotalDriftCount int                   `json:"total_drift_count"`
	CriticalCount   int                   `json:"critical_count"`
	WarningCount    int                   `json:"warning_count"`
	Items           []ConfigParamDiffItem `json:"items,omitempty"`
	FileSummaries   []ConfigFileDiffItem  `json:"file_summaries,omitempty"`
}

// SearchResponse 检索响应
type SearchResponse struct {
	ExactFilePaths      bool                        `json:"exact_file_paths,omitempty"`
	TotalHits           int64                       `json:"total_hits"`
	Page                int                         `json:"page"`
	PageSize            int                         `json:"page_size"`
	Hits                []SearchHit                 `json:"hits"`
	FileGroups          []SearchFileGroup           `json:"file_groups,omitempty"`
	FileSummaries       []SearchFileSummary         `json:"file_summaries,omitempty"`
	TotalFiles          int                         `json:"total_files,omitempty"`
	FilePage            int                         `json:"file_page,omitempty"`
	FilePageSize        int                         `json:"file_page_size,omitempty"`
	FileSort            string                      `json:"file_sort,omitempty"`
	Histogram           []TimeHistogramBucket       `json:"histogram,omitempty"`              // 检索命中事件的时序分布直方图
	ExtractedTraces     []string                    `json:"extracted_traces,omitempty"`       // 从检索结果中提取到的 TraceID / RequestID
	Facets              map[string]map[string]int64 `json:"facets,omitempty"`                 // 多维分面统计 (如 level, file)
	Truncated           bool                        `json:"truncated,omitempty"`              // 检索命中是否触发防 DoS 阈值截断
	ExcludedNoTimeCount int64                       `json:"excluded_no_time_count,omitempty"` // 因用户显式指定时间范围过滤，排除的时间戳未知候选记录数
	CostMS              int64                       `json:"cost_ms"`
}

// HAStatus 高可用主备状态
type HAStatus struct {
	Mode           string    `json:"mode"`                      // standalone | primary | backup
	Role           string    `json:"role"`                      // active (主) | standby (备) | candidate (竞选晋升中)
	NodeName       string    `json:"node_name"`                 // 本节点名称
	LocalAddr      string    `json:"local_addr"`                // 本地管理地址
	PeerURL        string    `json:"peer_url"`                  // 对端地址
	PeerOnline     bool      `json:"peer_online"`               // 对端是否在线
	PeerLatencyMS  int64     `json:"peer_latency_ms"`           // 对端心跳往返延迟 (毫秒)
	LastHeartbeat  time.Time `json:"last_heartbeat"`            // 最后心跳探测时间
	LastSyncTime   time.Time `json:"last_sync_time"`            // 备机最后数据同步时间
	LastSyncBytes  int64     `json:"last_sync_bytes"`           // 最后一次快照同步数据量 (字节)
	SyncStatus     string    `json:"sync_status"`               // synced (已同步) | syncing (同步中) | error (同步异常) | none
	VIP            string    `json:"vip"`                       // 绑定的虚拟高可用 IP
	VIPActive      bool      `json:"vip_active"`                // 本机当前是否持有 VIP
	FailoverCount  int       `json:"failover_count"`            // 发生故障切换次数
	SchedulerEpoch uint64    `json:"scheduler_epoch,omitempty"` // 调度租约 Fencing Epoch

	// 防脑裂指标
	GatewayIP          string `json:"gateway_ip"`           // 探测的网关 IP
	GatewayOnline      bool   `json:"gateway_online"`       // 网关连通性自检状态
	WorkerQuorumTotal  int    `json:"worker_quorum_total"`  // 集群 Worker 总数
	WorkerQuorumOnline int    `json:"worker_quorum_online"` // 本机连通的 Worker 数
	QuorumPassed       bool   `json:"quorum_passed"`        // 多数派仲裁是否通过
	SplitBrainBlocked  bool   `json:"split_brain_blocked"`  // 是否触发防脑裂拦截阻止晋升
	BlockedReason      string `json:"blocked_reason"`       // 拦截原因说明
}

// ================= 告警系统模型 =================

// 告警生命周期状态
const (
	AlarmStatusActive       = "active"       // 活跃中 (未解除/未恢复)
	AlarmStatusAcknowledged = "acknowledged" // 已确认 (已知晓，等待处理或恢复)
	AlarmStatusResolved     = "resolved"     // 已解除 / 已自动恢复
)

// 告警特征类型
const (
	AlarmTypeNodeOffline  = "NODE_OFFLINE"  // 业务计算节点离线失联 (心跳丢失)
	AlarmTypeDiskFull     = "DISK_FULL"     // 业务存储挂载盘空间告急 / 耗尽
	AlarmTypeDiskReadOnly = "DISK_READONLY" // 存储文件系统只读或 I/O 挂载异常
	AlarmTypeHighMemory   = "HIGH_MEMORY"   // 内存使用率超过危险阈值 (>90%)
	AlarmTypeTaskFailed   = "TASK_FAILED"   // 核心日志解包/分析/诊断任务严重执行失败
	AlarmTypeNetworkError = "NETWORK_ERROR" // 业务节点网络通信异常
)

// Alarm 告警记录实体
type Alarm struct {
	ID           string     `json:"id"`
	NodeID       string     `json:"node_id"`               // 产生告警的节点 ID
	NodeName     string     `json:"node_name"`             // 节点名称
	NodeIP       string     `json:"node_ip"`               // 节点 IP 地址
	Component    string     `json:"component"`             // 组件名称 (如 worker)
	AlarmType    string     `json:"alarm_type"`            // 告警类型 (NODE_OFFLINE, DISK_FULL 等)
	Severity     string     `json:"severity"`              // CRITICAL | WARNING | INFO
	Title        string     `json:"title"`                 // 告警标题
	Message      string     `json:"message"`               // 告警详细信息与排查线索
	Status       string     `json:"status"`                // active | acknowledged | resolved
	Count        int        `json:"count"`                 // 连续发生频次 (告警聚合防风暴)
	FirstOccurAt time.Time  `json:"first_occur_at"`        // 首次触发时间
	LastOccurAt  time.Time  `json:"last_occur_at"`         // 最近触发时间
	ResolvedAt   *time.Time `json:"resolved_at,omitempty"` // 自动或手动恢复时间
}

// AlarmReportReq 业务组件主动上报告警的请求载荷
type AlarmReportReq struct {
	NodeID    string `json:"node_id"`
	AlarmType string `json:"alarm_type"`
	Severity  string `json:"severity"`
	Title     string `json:"title"`
	Message   string `json:"message"`
	Action    string `json:"action,omitempty"` // "report"(默认产生/更新告警) 或 "resolve"(自愈解除告警)
}

// AlarmSummary 告警全局指标统计
type AlarmSummary struct {
	TotalActive   int `json:"total_active"`
	CriticalCount int `json:"critical_count"`
	WarningCount  int `json:"warning_count"`
	InfoCount     int `json:"info_count"`
}

// DetectedSoftwareVersion 记录从日志包中识别出的单个软件版本结果
type DetectedSoftwareVersion struct {
	RuleID   string `json:"rule_id,omitempty"`
	RuleName string `json:"rule_name,omitempty"`
	Software string `json:"software,omitempty"`
	Version  string `json:"version"`
	File     string `json:"file,omitempty"`
	Source   string `json:"source,omitempty"` // "auto" | "manual"
}

// SoftwareVersionRule 软件版本识别规则 (支持正则提取或自定义解析脚本)
type SoftwareVersionRule struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Software      string    `json:"software,omitempty"`
	FilePattern   string    `json:"file_pattern"`
	ParserMode    string    `json:"parser_mode"` // "regex" | "script"
	RegexPattern  string    `json:"regex_pattern,omitempty"`
	Interpreter   string    `json:"interpreter,omitempty"`
	ScriptName    string    `json:"script_name,omitempty"`
	ScriptContent string    `json:"script_content,omitempty"`
	TimeoutSec    int       `json:"timeout_sec"`
	Priority      int       `json:"priority"`
	Description   string    `json:"description,omitempty"`
	Author        string    `json:"author,omitempty"`
	Enabled       bool      `json:"enabled"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ExtractScriptRule 压缩包定制解压脚本规则 (仅管理员可配置)
type ExtractScriptRule struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`                  // 规则名称，例如 "Ceph Zstandard 日志解包"
	ArchivePattern    string    `json:"archive_pattern"`       // 目标压缩包文件名通配符/正则表达式，例如 "(?i).*\.tar\.zst$"
	Priority          int       `json:"priority"`              // 优先级 (数值越大越优先，默认 10)
	Interpreter       string    `json:"interpreter"`           // 解释器，如 "/bin/bash", "/usr/bin/python3"
	ScriptContent     string    `json:"script_content"`        // 脚本源码文本
	ScriptName        string    `json:"script_name,omitempty"` // 上传原始脚本文件名，如 "unpack_zst.sh"
	TimeoutSec        int       `json:"timeout_sec"`           // 执行超时时间 (秒)，默认 300
	Description       string    `json:"description,omitempty"` // 规则说明
	AutoUnpackNested  bool      `json:"auto_unpack_nested"`    // 是否继续内置嵌套解压 (默认 true)
	AutoMergePrefixes bool      `json:"auto_merge_prefixes"`   // 是否继续内置前缀合并 (默认 true)
	Enabled           bool      `json:"enabled"`               // 是否启用
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// ExtractScriptExecRecord 记录每次自定义解压脚本运行的审计与排障细节
type ExtractScriptExecRecord struct {
	ID             string    `json:"id"`
	ArchiveID      string    `json:"archive_id"`
	ScriptID       string    `json:"script_id"`
	ScriptName     string    `json:"script_name"`
	TargetFile     string    `json:"target_file"`
	ArchivePattern string    `json:"archive_pattern,omitempty"`
	FilePattern    string    `json:"file_pattern,omitempty"`
	Interpreter    string    `json:"interpreter"`
	Command        string    `json:"command"`
	CommandLine    string    `json:"command_line,omitempty"`
	StartTime      time.Time `json:"start_time"`
	EndTime        time.Time `json:"end_time"`
	DurationMs     int64     `json:"duration_ms"`
	ExitCode       int       `json:"exit_code"`
	Status         string    `json:"status"` // "success", "failed", "timeout"
	Stdout         string    `json:"stdout"`
	Stderr         string    `json:"stderr"`
	ErrorMsg       string    `json:"error_msg,omitempty"`
	SecurityOK     bool      `json:"security_ok"`
}

// ArchiveExtractLogResponse 返回归档包解压综合运行记录与流水线日志
type ArchiveExtractLogResponse struct {
	ArchiveID     string                     `json:"archive_id"`
	Filename      string                     `json:"filename"`
	Status        string                     `json:"status"`
	ExtractLog    string                     `json:"extract_log"`
	ScriptRecords []*ExtractScriptExecRecord `json:"script_records,omitempty"`
}

// ToolTargetScope 工具程序分发目标范围
type ToolTargetScope string

const (
	ToolTargetAll     ToolTargetScope = "all"     // 全部节点 (Manager + 全部活跃 Worker, 默认)
	ToolTargetManager ToolTargetScope = "manager" // 仅 Manager 管理节点
	ToolTargetWorkers ToolTargetScope = "workers" // 全部 Worker 节点
	ToolTargetCustom  ToolTargetScope = "custom"  // 指定具体节点列表
)

// ToolSyncNodeStatus 单节点分发同步状态
type ToolSyncNodeStatus struct {
	NodeID   string    `json:"node_id"`
	NodeName string    `json:"node_name"`
	NodeRole string    `json:"node_role"` // manager | worker
	NodeAddr string    `json:"node_addr"`
	Status   string    `json:"status"` // synced | failed | pending | skipped
	Message  string    `json:"message,omitempty"`
	SyncedAt time.Time `json:"synced_at"`
}

// ToolProgram 用户/管理员上传的工具程序元数据模型
type ToolProgram struct {
	ID          string                        `json:"id"`                     // 工具唯一ID，如 "tool_zstd"
	Name        string                        `json:"name"`                   // 工具显示名称，如 "Zstandard 压缩加速 CLI"
	FileName    string                        `json:"filename"`               // 可执行文件名，如 "zstd" 或 "mytool.sh"
	FileSize    int64                         `json:"file_size"`              // 文件字节大小
	FileHash    string                        `json:"file_hash"`              // SHA256 哈希值
	TargetScope ToolTargetScope               `json:"target_scope"`           // all | manager | workers | custom
	TargetNodes []string                      `json:"target_nodes,omitempty"` // 当 target_scope 为 custom 时的指定节点ID列表
	Description string                        `json:"description,omitempty"`  // 用途描述及在脚本中的调用示例
	Version     string                        `json:"version,omitempty"`      // 工具版本号
	Enabled     bool                          `json:"enabled"`                // 是否启用 (启用时才注入 PATH)
	SyncStatus  map[string]ToolSyncNodeStatus `json:"sync_status,omitempty"`  // 各节点同步状态字典
	CreatedBy   string                        `json:"created_by"`             // 上传者 (管理员用户名)
	CreatedAt   time.Time                     `json:"created_at"`
	UpdatedAt   time.Time                     `json:"updated_at"`
}
