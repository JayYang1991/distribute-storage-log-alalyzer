package rules

import (
	"time"

	"dist-log-analyzer/internal/model"
)

// DefaultPresets 返回系统内置的预设规则库（仅保留 Generic 通用 Linux 操作系统与底层硬件规则）
func DefaultPresets() []*model.Rule {
	now := time.Now()
	return []*model.Rule{
		// ================= 通用 Linux / 节点硬件与文件系统基础设施规则 =================
		{
			ID:              "rule_io_001",
			Name:            "节点底层物理磁盘 I/O 硬件错误 (Disk Hardware I/O Error)",
			StorageType:     "Generic",
			Layer:           model.LayerHardware,
			Role:            model.RuleRoleOrigin,
			Severity:        model.SeverityFatal,
			Pattern:         `(?i)(Buffer I/O error|I/O error, dev|blk_update_request: I/O error|SCSI error.*medium or hardware error|ext4_lookup.*error|XFS.*error 5)`,
			IsRegex:         true,
			FilePathPattern: "*dmesg*, *messages*, *syslog*, *kern.log*",
			Description:     "Linux 内核在向物理驱动器下发读写请求时收到 SCSI / SATA 介质损坏或控制器硬件错误",
			Suggestion:      "1. 立即执行 smartctl -a /dev/sdX 查看 Reallocated_Sector_Ct 等关键坏道指标；2. 对该磁盘执行只读下线隔离操作；3. 安排换盘维护，避免单盘故障扩散。",
			Enabled:         true,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
		{
			ID:              "rule_io_002",
			Name:            "节点文件系统变为只读模式 (Read-only Filesystem)",
			StorageType:     "Generic",
			Layer:           model.LayerKernel,
			Role:            model.RuleRoleSymptom,
			Severity:        model.SeverityCritical,
			Pattern:         `(?i)(Read-only file system|Remounting filesystem read-only|Journal commit I/O error|EXT4-fs error)`,
			IsRegex:         true,
			FilePathPattern: "*dmesg*, *messages*, *syslog*, *kern.log*",
			Description:     "由于文件系统日志损坏或元数据 I/O 连续失败，Linux 内核为保护数据安全已将存储卷强制 remount 为只读",
			Suggestion:      "1. 检查底层磁盘链路是否抖动断连；2. 停止相关写业务，尝试运行 fsck / xfs_repair 修复文件系统一致性；3. 检查系统盘与数据盘空间是否彻底耗尽。",
			Enabled:         true,
			CreatedAt:       now,
			UpdatedAt:       now,
		},
	}
}
