package ai

import (
	"bufio"
	"fmt"
	"os"
	"regexp"
	"strings"

	"dist-log-analyzer/internal/store"
)

// SearchLogContext 从指定日志文件中提取目标行附近的原始上下文日志
func SearchLogContext(filePath string, targetLine int64, windowBefore, windowAfter int) ([]string, error) {
	if filePath == "" || targetLine <= 0 {
		return nil, fmt.Errorf("invalid file path or line number")
	}

	if windowBefore < 0 {
		windowBefore = 5
	}
	if windowAfter < 0 {
		windowAfter = 5
	}
	if windowBefore > 50 {
		windowBefore = 50
	}
	if windowAfter > 50 {
		windowAfter = 50
	}

	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("open log file failed: %w", err)
	}
	defer f.Close()

	startLine := targetLine - int64(windowBefore)
	if startLine < 1 {
		startLine = 1
	}
	endLine := targetLine + int64(windowAfter)

	var lines []string
	scanner := bufio.NewScanner(f)
	var currentLine int64 = 0

	for scanner.Scan() {
		currentLine++
		if currentLine < startLine {
			continue
		}
		if currentLine > endLine {
			break
		}

		lineText := scanner.Text()
		prefix := "  "
		if currentLine == targetLine {
			prefix = "➔ "
		}
		lines = append(lines, fmt.Sprintf("%s%6d | %s", prefix, currentLine, lineText))
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan log lines failed: %w", err)
	}

	return lines, nil
}

// GetClusterTopology 获取当前集群架构与节点健康概览
func GetClusterTopology(s *store.Store) (map[string]interface{}, error) {
	if s == nil {
		return nil, fmt.Errorf("store is nil")
	}

	nodes, err := s.ListNodes()
	if err != nil {
		return nil, err
	}

	onlineCount := 0
	offlineCount := 0
	var totalStorage int64 = 0
	var nodeList []map[string]interface{}

	for _, n := range nodes {
		if n.Status == "online" {
			onlineCount++
		} else {
			offlineCount++
		}
		totalStorage += n.StorageUsedBytes

		nodeList = append(nodeList, map[string]interface{}{
			"id":            n.ID,
			"role":          n.Role,
			"ip":            n.IP,
			"port":          n.Port,
			"status":        n.Status,
			"storage_bytes": n.StorageUsedBytes,
		})
	}

	return map[string]interface{}{
		"total_nodes":   len(nodes),
		"online_nodes":  onlineCount,
		"offline_nodes": offlineCount,
		"total_storage": totalStorage,
		"nodes":         nodeList,
	}, nil
}

var (
	reDangerousCmds = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\brm\s+-(?:r|f|rf|fr)\s+[/~*]`),
		regexp.MustCompile(`(?i)\bmkfs(?:\.\w+)?\b`),
		regexp.MustCompile(`(?i)\bmke2fs\b`),
		regexp.MustCompile(`(?i)\bdd\s+.*if=/dev/(?:zero|null|urandom)\b`),
		regexp.MustCompile(`(?i)\bdd\s+.*of=/dev/(?:sd[a-z]|nvme|vd[a-z])\b`),
		regexp.MustCompile(`(?i)\b(?:fdisk|parted|sfdisk|gdisk)\b`),
		regexp.MustCompile(`(?i)\bwipefs\b`),
		regexp.MustCompile(`(?i)\b>\s*/dev/sd[a-z]\b`),
		regexp.MustCompile(`(?i):\(\)\s*\{\s*:\|\:&\s*\};:`), // Fork bomb
	}

	reHighRiskCmds = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:reboot|shutdown|poweroff|init\s+[06])\b`),
		regexp.MustCompile(`(?i)\bkillall\s+-9\b`),
		regexp.MustCompile(`(?i)\bkill\s+-9\s+-1\b`),
		regexp.MustCompile(`(?i)\bdrop\s+database\b`),
		regexp.MustCompile(`(?i)\btruncate\s+table\b`),
	}

	reMediumRiskCmds = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bdrain-node\b`),
		regexp.MustCompile(`(?i)\bsystemctl\s+(?:stop|restart)\b`),
		regexp.MustCompile(`(?i)\biptables\b`),
		regexp.MustCompile(`(?i)\bkill\b`),
		regexp.MustCompile(`(?i)\bchmod\s+[-+]?[0-7]{3,4}\b`),
	}
)

// VerifyCommandSafety 对专家行动建议中的 CLI 命令进行安全规则审查
func VerifyCommandSafety(cmd string) (riskLevel string, isDangerous bool, reason string) {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return "low", false, "命令为空"
	}

	// 1. 检查极度危险破坏性命令
	for _, reg := range reDangerousCmds {
		if reg.MatchString(trimmed) {
			return "dangerous", true, "检测到高危磁盘格式化、全盘删除或块设备覆写操作，已严格阻断！"
		}
	}

	// 2. 检查高风险停机/杀死进程命令
	for _, reg := range reHighRiskCmds {
		if reg.MatchString(trimmed) {
			return "high", false, "命令包含整机重启或强制终止关键进程操作，可能导致业务瞬间中断，请谨慎审批！"
		}
	}

	// 3. 检查中风险变更操作
	for _, reg := range reMediumRiskCmds {
		if reg.MatchString(trimmed) {
			return "medium", false, "命令包含服务启停或节点驱逐操作，请确认业务具备副本冗余后再执行。"
		}
	}

	return "low", false, "只读探测或安全排查指令，无破坏性风险。"
}
