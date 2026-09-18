package rules

import (
	"dist-log-analyzer/internal/model"
	"fmt"
	"sort"
	"strings"
	"time"
)

// severityRank 严重级别数值权重
func severityRank(sev string) int {
	switch strings.ToUpper(strings.TrimSpace(sev)) {
	case model.SeverityFatal:
		return 4
	case model.SeverityCritical:
		return 3
	case model.SeverityWarning:
		return 2
	default:
		return 1
	}
}

// parseTimestampSafe 解析常见日志时间戳，无法解析时返回零值
func parseTimestampSafe(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	formats := []string{
		"2006-01-02 15:04:05.000000",
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.000000",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05",
		"2006/01/02 15:04:05",
		"Jan _2 15:04:05",
	}
	for _, f := range formats {
		if t, err := time.Parse(f, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}

// ruleGroup 按规则聚合的事件组
type ruleGroup struct {
	ruleID       string
	ruleName     string
	severity     string
	storageType  string
	layer        int
	role         string
	suppresses   []string
	events       []*model.DiagnosisEvent
	firstSeen    time.Time
	firstSeenStr string
	isRootCause  bool
	suppressed   bool
	suppressedBy string
	suppReason   string
}

// ArbitrateReportEvents 执行四级仲裁收敛与规则抑制流水线
// 输入 report.Events，识别 1~2 项核心根因，将其余次生衍生报错打上抑制标记
func ArbitrateReportEvents(report *model.DiagnosisReport, availableRules []*model.Rule) {
	if report == nil || len(report.Events) == 0 {
		return
	}

	// 1. 构建规则元数据映射索引
	rulesMap := make(map[string]*model.Rule)
	rulesByName := make(map[string]*model.Rule)
	for _, r := range availableRules {
		if r == nil {
			continue
		}
		if r.ID != "" {
			rulesMap[r.ID] = r
		}
		if r.Name != "" {
			rulesByName[strings.ToLower(strings.TrimSpace(r.Name))] = r
		}
	}

	// 2. 补齐所有事件的 Layer 与 Role
	for i := range report.Events {
		ev := &report.Events[i]
		if ev.Layer <= 0 || ev.Role == "" {
			var matchedRule *model.Rule
			if ev.RuleID != "" {
				matchedRule = rulesMap[ev.RuleID]
			}
			if matchedRule == nil && ev.RuleName != "" {
				matchedRule = rulesByName[strings.ToLower(strings.TrimSpace(ev.RuleName))]
			}

			if matchedRule != nil {
				if ev.Layer <= 0 && matchedRule.Layer > 0 {
					ev.Layer = matchedRule.Layer
				}
				if ev.Role == "" && matchedRule.Role != "" {
					ev.Role = matchedRule.Role
				}
			}

			// 如果仍未设置，使用智能推断兜底
			if ev.Layer <= 0 || ev.Role == "" {
				inferredLayer, inferredRole := model.InferRuleLayerAndRole(ev.RuleName, ev.MatchedContent, ev.StorageType, ev.Description)
				if ev.Layer <= 0 {
					ev.Layer = inferredLayer
				}
				if ev.Role == "" {
					ev.Role = inferredRole
				}
			}
		}
	}

	// 3. 按规则名称分组
	groupMap := make(map[string]*ruleGroup)
	var groupList []*ruleGroup

	for i := range report.Events {
		ev := &report.Events[i]
		key := ev.RuleName
		if key == "" {
			key = ev.RuleID
		}
		if key == "" {
			key = "未知规则"
		}

		g, ok := groupMap[key]
		if !ok {
			var rSupp []string
			if r, exists := rulesByName[strings.ToLower(strings.TrimSpace(key))]; exists && len(r.Suppresses) > 0 {
				rSupp = r.Suppresses
			} else if r, exists := rulesMap[ev.RuleID]; exists && len(r.Suppresses) > 0 {
				rSupp = r.Suppresses
			}

			g = &ruleGroup{
				ruleID:      ev.RuleID,
				ruleName:    ev.RuleName,
				severity:    ev.Severity,
				storageType: ev.StorageType,
				layer:       ev.Layer,
				role:        ev.Role,
				suppresses:  rSupp,
				events:      make([]*model.DiagnosisEvent, 0),
			}
			groupMap[key] = g
			groupList = append(groupList, g)
		}

		// 跟踪首发时间
		evTime := parseTimestampSafe(ev.Timestamp)
		if !evTime.IsZero() {
			if g.firstSeen.IsZero() || evTime.Before(g.firstSeen) {
				g.firstSeen = evTime
				g.firstSeenStr = ev.Timestamp
			}
		} else if g.firstSeenStr == "" && ev.Timestamp != "" {
			g.firstSeenStr = ev.Timestamp
		}

		// 提升组内最高严重级别
		if severityRank(ev.Severity) > severityRank(g.severity) {
			g.severity = ev.Severity
		}
		// 提升组内层级 (越小优先级越高)
		if ev.Layer > 0 && (g.layer <= 0 || ev.Layer < g.layer) {
			g.layer = ev.Layer
		}
		// 若有原发型则优先标记为 origin
		if ev.Role == model.RuleRoleOrigin {
			g.role = model.RuleRoleOrigin
		}

		g.events = append(g.events, ev)
	}

	if len(groupList) == 0 {
		return
	}

	// ==========================================
	// 第一阶段：显式规则对抑制 (Explicit Suppression)
	// ==========================================
	for _, g1 := range groupList {
		if len(g1.suppresses) == 0 {
			continue
		}
		for _, targetPattern := range g1.suppresses {
			patLower := strings.ToLower(strings.TrimSpace(targetPattern))
			if patLower == "" {
				continue
			}
			for _, g2 := range groupList {
				if g1 == g2 || g2.suppressed {
					continue
				}
				if strings.Contains(strings.ToLower(g2.ruleID), patLower) ||
					strings.Contains(strings.ToLower(g2.ruleName), patLower) {
					g2.suppressed = true
					g2.suppressedBy = g1.ruleName
					g2.suppReason = fmt.Sprintf("由规则【%s】配置显式抑制", g1.ruleName)
				}
			}
		}
	}

	// ==========================================
	// 第二阶段：跨层级拓扑抑制 (Cross-Layer Suppression)
	// ==========================================
	// 寻找活跃的最低层级（L1硬件 > L2内核 > L3存储引擎）
	minLayer := 999
	var lowestRankGroups []*ruleGroup
	for _, g := range groupList {
		if g.suppressed {
			continue
		}
		// 重点关注 FATAL 与 CRITICAL 级别故障
		if severityRank(g.severity) >= severityRank(model.SeverityCritical) {
			if g.layer > 0 && g.layer < minLayer {
				minLayer = g.layer
			}
		}
	}

	// 如果没有 CRITICAL 以上，则按所有未抑制的最小层级兜底
	if minLayer == 999 {
		for _, g := range groupList {
			if !g.suppressed && g.layer > 0 && g.layer < minLayer {
				minLayer = g.layer
			}
		}
	}

	if minLayer <= model.LayerStorageCore {
		// 收集最低层级的原发代表
		for _, g := range groupList {
			if !g.suppressed && g.layer == minLayer {
				lowestRankGroups = append(lowestRankGroups, g)
			}
		}
		if len(lowestRankGroups) > 0 {
			rootRep := lowestRankGroups[0]
			for _, g := range groupList {
				if g.suppressed || g == rootRep {
					continue
				}
				// 若当前规则处于较高层级 (L4 存储网关/接入层 或 L5 计算客户端层)，且非明确的原发根因角色，自动抑制
				if g.layer >= model.LayerStorageAccess && g.layer > minLayer && g.role != model.RuleRoleOrigin {
					// 时序安全阀校验：若上层报错时间明显晚于或伴随底层原发报错，则抑制
					if rootRep.firstSeen.IsZero() || g.firstSeen.IsZero() || !g.firstSeen.Before(rootRep.firstSeen.Add(-2*time.Minute)) {
						g.suppressed = true
						g.suppressedBy = rootRep.ruleName
						layerName := getLayerName(minLayer)
						g.suppReason = fmt.Sprintf("受底层【%s】(%s) 原发严重故障级联反压与次生传播抑制", rootRep.ruleName, layerName)
					}
				}
			}
		}
	}

	// ==========================================
	// 第三阶段：同层仲裁收敛 (Intra-Layer Arbitration)
	// ==========================================
	var unsuppressed []*ruleGroup
	for _, g := range groupList {
		if !g.suppressed {
			unsuppressed = append(unsuppressed, g)
		}
	}

	if len(unsuppressed) > 0 {
		// 排序规则：
		// 1. Layer 升序 (L1 < L2 < L3 < L4 < L5)
		// 2. 严重级别降序 (FATAL > CRITICAL > WARNING > INFO)
		// 3. 角色 origin 优先于 symptom
		// 4. 首发时间升序 (先发生者优先)
		// 5. 命中次数降序
		sort.Slice(unsuppressed, func(i, j int) bool {
			gi, gj := unsuppressed[i], unsuppressed[j]
			if gi.layer != gj.layer {
				return gi.layer < gj.layer
			}
			ri, rj := severityRank(gi.severity), severityRank(gj.severity)
			if ri != rj {
				return ri > rj
			}
			if gi.role != gj.role {
				return gi.role == model.RuleRoleOrigin
			}
			if !gi.firstSeen.IsZero() && !gj.firstSeen.IsZero() && !gi.firstSeen.Equal(gj.firstSeen) {
				return gi.firstSeen.Before(gj.firstSeen)
			}
			return len(gi.events) > len(gj.events)
		})

		primaryRoot := unsuppressed[0]
		primaryRoot.isRootCause = true

		// 检查同层其他候选：是作为并列多根因保留，还是作为同层反压现象收敛
		for _, other := range unsuppressed[1:] {
			if isIndependentRootCause(primaryRoot, other) {
				// 并列独立根因（例如 L1 硬件层同时发生磁盘损坏与物理网卡断开，或不同组件独立故障）
				other.isRootCause = true
			} else if other.role == model.RuleRoleSymptom {
				// 明确为伴生表象角色，进行同层反压收敛
				other.suppressed = true
				other.suppressedBy = primaryRoot.ruleName
				other.suppReason = fmt.Sprintf("由同层核心故障【%s】的反压次生现象收敛", primaryRoot.ruleName)
			} else if other.layer > primaryRoot.layer {
				// 处于较高层级，进行时序反压收敛
				other.suppressed = true
				other.suppressedBy = primaryRoot.ruleName
				other.suppReason = fmt.Sprintf("由核心故障【%s】按时序因果先后收敛", primaryRoot.ruleName)
			} else if strings.EqualFold(primaryRoot.storageType, other.storageType) &&
				!other.firstSeen.IsZero() && !primaryRoot.firstSeen.IsZero() &&
				other.firstSeen.After(primaryRoot.firstSeen.Add(2*time.Second)) {
				// 同组件下后发生的次生级联事件收敛
				other.suppressed = true
				other.suppressedBy = primaryRoot.ruleName
				other.suppReason = fmt.Sprintf("由同组件核心故障【%s】按时序因果先后收敛", primaryRoot.ruleName)
			} else {
				// 同为 origin 原发故障且时序并发或不同模块，保留为并列显式故障！
				other.isRootCause = true
			}
		}
	}

	// ==========================================
	// 第四阶段：回写事件标记与组装诊断报告
	// ==========================================
	var rootCauseEvents []model.DiagnosisEvent
	suppressedCount := 0

	for _, g := range groupList {
		for _, ev := range g.events {
			if g.isRootCause {
				ev.IsRootCause = true
			}
			if g.suppressed {
				ev.Suppressed = true
				ev.SuppressedByRule = g.suppressedBy
				ev.SuppressionReason = g.suppReason
				suppressedCount++
			}
		}
		if g.isRootCause && len(g.events) > 0 {
			// 将首条典型命中作为根因代表展示
			rootCauseEvents = append(rootCauseEvents, *g.events[0])
		}
	}

	report.RootCauses = rootCauseEvents
	report.SuppressedCount = suppressedCount

	// 优化总结文案：增加核心根因定位与抑制统计提示
	if len(rootCauseEvents) > 0 {
		var rcNames []string
		for _, rc := range rootCauseEvents {
			rcNames = append(rcNames, fmt.Sprintf("【%s】", rc.RuleName))
		}
		rcSummary := fmt.Sprintf("🎯【核心根因定位】系统经拓扑与因果仲裁，已精准收敛定位到 %d 项根本原因：%s；同时自动抑制收敛了 %d 处上层级联与反压报错。\n",
			len(rootCauseEvents), strings.Join(rcNames, "、"), suppressedCount)
		report.SummaryText = rcSummary + report.SummaryText
	}
}

// isIndependentRootCause 判断两个候选规则是否为独立的并列根因
func isIndependentRootCause(r1, r2 *ruleGroup) bool {
	// 检查是否分属不同的组件分类 (例如 Ceph vs Kubernetes 或 Kafka vs ClickHouse)
	if r1.storageType != "" && r2.storageType != "" &&
		!strings.EqualFold(r1.storageType, r2.storageType) &&
		!strings.EqualFold(r1.storageType, "Generic") &&
		!strings.EqualFold(r2.storageType, "Generic") {
		return true
	}

	// 必须处于物理底层 (L1 或 L2)
	if r1.layer != r2.layer || r1.layer > model.LayerKernel {
		return false
	}
	// 两个必须都是原发型严重故障 (CRITICAL / FATAL)
	if r1.role != model.RuleRoleOrigin || r2.role != model.RuleRoleOrigin {
		return false
	}
	if severityRank(r1.severity) < severityRank(model.SeverityCritical) ||
		severityRank(r2.severity) < severityRank(model.SeverityCritical) {
		return false
	}
	// 检查特征是否涉及完全不同的硬件子系统 (如磁盘 vs 网卡 vs 内存)
	s1 := strings.ToLower(r1.ruleName + " " + r1.storageType)
	s2 := strings.ToLower(r2.ruleName + " " + r2.storageType)

	isDisk1 := strings.Contains(s1, "disk") || strings.Contains(s1, "盘") || strings.Contains(s1, "io error") || strings.Contains(s1, "scsi")
	isNet1 := strings.Contains(s1, "nic") || strings.Contains(s1, "网") || strings.Contains(s1, "link") || strings.Contains(s1, "connect")
	isMem1 := strings.Contains(s1, "oom") || strings.Contains(s1, "mem") || strings.Contains(s1, "内存")

	isDisk2 := strings.Contains(s2, "disk") || strings.Contains(s2, "盘") || strings.Contains(s2, "io error") || strings.Contains(s2, "scsi")
	isNet2 := strings.Contains(s2, "nic") || strings.Contains(s2, "网") || strings.Contains(s2, "link") || strings.Contains(s2, "connect")
	isMem2 := strings.Contains(s2, "oom") || strings.Contains(s2, "mem") || strings.Contains(s2, "内存")

	if (isDisk1 && isNet2) || (isNet1 && isDisk2) ||
		(isDisk1 && isMem2) || (isMem1 && isDisk2) ||
		(isNet1 && isMem2) || (isMem1 && isNet2) {
		return true
	}

	return false
}

func getLayerName(layer int) string {
	switch layer {
	case model.LayerHardware:
		return "L1 物理硬件层"
	case model.LayerKernel:
		return "L2 系统内核层"
	case model.LayerStorageCore:
		return "L3 存储核心引擎层"
	case model.LayerStorageAccess:
		return "L4 存储协议网关层"
	case model.LayerCompute:
		return "L5 计算客户端层"
	default:
		return fmt.Sprintf("L%d 层", layer)
	}
}
