package model

import (
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// User 角色定义
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
	RoleToken = "token"
)

// 细分权限常量定义
const (
	// 故障规则细分权限
	PermRuleView   = "rule:view"   // 查询规则 / 查看规则列表及详情
	PermRuleAdd    = "rule:add"    // 增加规则 / 添加自定义规则
	PermRuleEdit   = "rule:edit"   // 修改规则 / 编辑规则内容及状态启停
	PermRuleDelete = "rule:delete" // 删除规则
	PermRuleImport = "rule:import" // 导入规则 (CSV/JSON)
	PermRuleExport = "rule:export" // 导出规则

	// 日志分析与操作权限
	PermArchiveView    = "archive:view"    // 浏览日志归档与文件
	PermArchiveUpload  = "archive:upload"  // 上传日志
	PermArchiveDelete  = "archive:delete"  // 删除日志归档
	PermSearchQuery    = "search:query"    // 日志全局检索
	PermDiffView       = "diff:view"       // 基准差分对比
	PermArchiveCopilot = "archive:copilot" // 在日志归档列表中显示并使用 Copilot 快捷按钮

	// 误报白名单与工单审核权限
	PermNoiseView   = "noise:view"   // 查看误报白名单与工单
	PermNoiseAdd    = "noise:add"    // 免审直接新增/编辑误报规则
	PermNoiseReview = "noise:review" // 审批/驳回误报规则提案
	PermNoiseDelete = "noise:delete" // 删除误报规则

	// 系统审计与平滑升级权限
	PermAuditView   = "audit:view"   // 查看操作审计日志
	PermAuditExport = "audit:export" // 导出操作审计日志
	PermUpgradeView = "upgrade:view" // 查看系统升级历史日志

	// 用户管理与备份权限
	PermUserExport = "user:export" // 导出全量用户配置备份 (供自动化运维与灾备对接)

	// 定制解压脚本管理权限 (仅管理员配置)
	PermExtractScriptManage = "extract_script:manage" // 管理与配置自定义日志解压脚本

	// 工具程序管理权限 (仅管理员配置)
	PermToolManage        = "tool:manage" // 上传与分发集群自定义工具程序
	PermCategoryManage    = "category:manage"
	PermPreprocessManage  = "preprocess:manage"
	PermChartScriptManage = "chart_script:manage"
	PermDiffManage        = "diff:manage"
	PermAIManage          = "ai:manage"
	PermDiagnosisManage   = "diagnosis:manage"
	PermRuntimeManage     = "runtime:manage"
	PermAlarmManage       = "alarm:manage"
	PermRetentionManage   = "retention:manage"
	PermAuditClear        = "audit:clear"
)

// PermissionMeta 权限元数据描述
type PermissionMeta struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Group       string `json:"group"` // 分组名称: "规则管理", "日志与分析", "误报治理", "系统与安全审计"
	Description string `json:"description"`
}

// AllPermissionMetas 系统支持的所有细分权限列表
var AllPermissionMetas = []PermissionMeta{
	{Key: PermCategoryManage, Label: "管理服务分类", Group: "配置变更", Description: "新增、修改和删除服务分类"},
	{Key: PermPreprocessManage, Label: "管理预处理规则", Group: "配置变更", Description: "新增、修改和删除预处理规则"},
	{Key: PermChartScriptManage, Label: "管理图表脚本", Group: "配置变更", Description: "新增、修改、启停和删除图表脚本"},
	{Key: PermDiffManage, Label: "管理差分模板", Group: "配置变更", Description: "新增、修改和删除配置差分模板"},
	{Key: PermAIManage, Label: "管理系统 AI 配置与知识库", Group: "配置变更", Description: "修改系统默认模型、术语词典和业务知识"},
	{Key: PermDiagnosisManage, Label: "管理 Agent 与小队配置", Group: "配置变更", Description: "修改 Agent、共享技能、小队和组件分工配置"},
	{Key: PermRuntimeManage, Label: "管理执行环境", Group: "配置变更", Description: "批准、停用和删除 Agent 执行环境，不包含升级权限"},
	{Key: PermAlarmManage, Label: "处理系统告警", Group: "配置变更", Description: "确认、解除和删除告警记录"},
	{Key: PermRetentionManage, Label: "管理存储生命周期", Group: "配置变更", Description: "修改日志保留与全局合并前缀设置"},
	{Key: PermAuditClear, Label: "清理审计记录", Group: "配置变更", Description: "清理系统操作审计记录"},
	{Key: PermRuleView, Label: "查询规则", Group: "规则管理", Description: "查看系统预设及自定义故障规则列表与详情"},
	{Key: PermRuleAdd, Label: "增加规则", Group: "规则管理", Description: "新增自定义故障特征规则"},
	{Key: PermRuleEdit, Label: "修改规则", Group: "规则管理", Description: "编辑已有规则内容与切换启用/禁用状态"},
	{Key: PermRuleDelete, Label: "删除规则", Group: "规则管理", Description: "删除系统中的故障特征规则"},
	{Key: PermRuleImport, Label: "导入规则", Group: "规则管理", Description: "批量导入规则文件 (JSON/CSV)"},
	{Key: PermRuleExport, Label: "导出规则", Group: "规则管理", Description: "导出规则库为标准文件 (JSON/CSV)"},
	{Key: PermExtractScriptManage, Label: "定制解压脚本", Group: "规则管理", Description: "配置与管理压缩包自定义解压脚本规则"},
	{Key: PermToolManage, Label: "工具程序管理", Group: "规则管理", Description: "上传与分发集群自定义工具程序"},
	{Key: PermArchiveView, Label: "浏览日志", Group: "日志与分析", Description: "在线查看与解包浏览日志归档文件 (包含他人上传日志)"},
	{Key: PermArchiveUpload, Label: "上传日志", Group: "日志与分析", Description: "上传日志压缩包进行智能诊断"},
	{Key: PermArchiveDelete, Label: "删除他人日志", Group: "日志与分析", Description: "删除其他成员上传的日志归档包 (用户默认可删除自己上传的日志)"},
	{Key: PermSearchQuery, Label: "全局检索", Group: "日志与分析", Description: "在日志归档中执行多维度全文搜索"},
	{Key: PermDiffView, Label: "差分对比", Group: "日志与分析", Description: "执行基准包与故障包的智能差分对比"},
	{Key: PermArchiveCopilot, Label: "归档Copilot按钮", Group: "日志与分析", Description: "在日志归档列表中显示并使用 🤖 Copilot 操作按钮"},
	{Key: PermNoiseView, Label: "查看误报库", Group: "误报治理", Description: "查看系统误报与假告警规则库列表及自身提报记录"},
	{Key: PermNoiseAdd, Label: "免审直接添加", Group: "误报治理", Description: "点击标记误报或新增规则时可直接生效入库，无需管理员审核"},
	{Key: PermNoiseReview, Label: "审核误报工单", Group: "误报治理", Description: "审核并批准/驳回普通工程师提交的误报规则工单"},
	{Key: PermNoiseDelete, Label: "删除误报规则", Group: "误报治理", Description: "删除已入库生效的误报白名单规则"},
	{Key: PermAuditView, Label: "查看操作审计", Group: "系统与安全审计", Description: "查看系统全量用户变更类操作的审计日志"},
	{Key: PermAuditExport, Label: "导出审计日志", Group: "系统与安全审计", Description: "导出用户变更操作审计日志为标准 CSV 报表"},
	{Key: PermUpgradeView, Label: "查看升级历史", Group: "系统与安全审计", Description: "查看系统平滑升级全链路记录与各节点协同升级详情"},
	{Key: PermUserExport, Label: "导出用户备份", Group: "系统与安全审计", Description: "支持管理员或通过自动化 API Token 导出全量用户配置备份 (供灾备与迁移)"},
}

// DefaultUserPermissions 普通用户初始默认拥有的基础业务权限 (上传、查看他人日志、检索、差分、查看误报库)
var DefaultUserPermissions = []string{
	PermArchiveView,
	PermArchiveUpload,
	PermSearchQuery,
	PermDiffView,
	PermArchiveCopilot,
	PermNoiseView,
	PermRuleView,
}

// DefaultViewPermissions applies to human users, never API tokens or share guests.
var DefaultViewPermissions = []string{PermRuleView, PermNoiseView}

// User 用户实体
type User struct {
	ID                    string    `json:"id"`
	Username              string    `json:"username"`
	PasswordHash          string    `json:"password_hash"`
	Role                  string    `json:"role"`                        // admin | user | token
	SpaceQuotaBytes       int64     `json:"space_quota_bytes"`           // 存储空间配额（字节），0为不限
	UsedStorageBytes      int64     `json:"used_storage_bytes"`          // 已使用空间
	Status                string    `json:"status"`                      // active | disabled | revoked
	DisplayName           string    `json:"display_name"`                // 真实姓名/昵称
	Email                 string    `json:"email"`                       // 联系邮箱
	Remark                string    `json:"remark"`                      // 备注说明
	Permissions           []string  `json:"permissions"`                 // 细分权限列表
	ArchiveCopilotVisible bool      `json:"archive_copilot_visible"`     // 针对当前用户的归档列表 Copilot 按钮可视性 (动态鉴权结果)
	IsAPIToken            bool      `json:"is_api_token,omitempty"`      // 是否为独立 API Token 凭证
	TokenID               string    `json:"token_id,omitempty"`          // 关联的 Token ID
	TokenName             string    `json:"token_name,omitempty"`        // 关联的 Token 名称
	TokenPermissions      []string  `json:"token_permissions,omitempty"` // Token 授予的细分权限
	SystemVersion         string    `json:"system_version,omitempty"`    // 当前服务端运行版本号
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// APIToken 自动化脚本/CI/CD 独立访问凭证实体（不与任何用户绑定，独立命名与审计）
type APIToken struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`                   // 凭证名称 (唯一标识，如 "ci-uploader")
	Token            string     `json:"token,omitempty"`        // 明文Token（仅创建/重置时返回一次，不持久化）
	TokenHash        string     `json:"token_hash"`             // SHA-256 哈希值（用于持久化索引与安全比对）
	TokenPrefix      string     `json:"token_prefix"`           // 前缀摘要展示，例如 "dlat_a1b2...9f"
	Permissions      []string   `json:"permissions"`            // 允许执行的操作权限列表
	SpaceQuotaBytes  int64      `json:"space_quota_bytes"`      // 上传日志存储配额（字节，0 为不限）
	UsedStorageBytes int64      `json:"used_storage_bytes"`     // 该 Token 归档使用的存储空间
	Description      string     `json:"description"`            // 用途说明
	Status           string     `json:"status"`                 // active | revoked
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`   // 过期时间，nil 表示不过期
	LastUsedAt       *time.Time `json:"last_used_at,omitempty"` // 最后调用时间
	CreatedAt        time.Time  `json:"created_at"`
	CreatedBy        string     `json:"created_by"` // 创建者用户名
}

// HasPermission 判断用户是否具备某个细分权限
func (u *User) HasPermission(perm string) bool {
	if u == nil {
		return false
	}
	// 如果是独立 API Token 主体，必须严格依据其授予的权限列表校验，绝不走管理员全通或普通用户默认通逻辑
	if u.Role == RoleToken || u.IsAPIToken {
		perms := u.TokenPermissions
		if len(perms) == 0 {
			perms = u.Permissions
		}
		for _, p := range perms {
			if p == perm || p == "*" {
				return true
			}
		}
		return false
	}
	// 超级管理员拥有全量所有权限
	if u.Role == RoleAdmin {
		return true
	}
	if u.Role == RoleUser {
		for _, view := range DefaultViewPermissions {
			if perm == view {
				return true
			}
		}
	}
	// 普通用户默认具备上传日志、日志查看以及归档 Copilot 按钮权限（即使未显式在 permissions 中配置）
	if perm == PermArchiveView || perm == PermArchiveUpload || perm == PermArchiveCopilot {
		if len(u.Permissions) == 0 {
			return true
		}
	}
	for _, p := range u.Permissions {
		if p == perm || p == "*" {
			return true
		}
	}
	return false
}

// CanDeleteArchive 判断用户是否有权删除指定日志包
// 规则：管理员可删除任意日志包；用户对自己上传的日志默认拥有删除权限；删除他人日志需要管理员角色或 PermArchiveDelete 权限
func (u *User) CanDeleteArchive(archiveOwner string) bool {
	if u == nil {
		return false
	}
	if u.Role == RoleToken || u.IsAPIToken {
		if !u.HasPermission(PermArchiveDelete) {
			return false
		}
		if archiveOwner != "" && u.Username == archiveOwner {
			return true
		}
		return u.HasPermission("*")
	}
	if u.Role == RoleAdmin {
		return true
	}
	// 用户对自己上传的日志默认有删除权限
	if archiveOwner != "" && u.Username == archiveOwner {
		return true
	}
	// 拥有删除他人日志权限
	return u.HasPermission(PermArchiveDelete)
}

// SystemResource 节点系统资源上报
type SystemResource struct {
	CPUPercent      float64 `json:"cpu_percent"`
	MemTotalMB      int64   `json:"mem_total_mb"`
	MemUsedMB       int64   `json:"mem_used_mb"`
	DiskTotalMB     int64   `json:"disk_total_mb"`     // 磁盘总空间 (MB)
	DiskUsedMB      int64   `json:"disk_used_mb"`      // 磁盘已用空间 (MB)
	DiskFreeMB      int64   `json:"disk_free_mb"`      // 磁盘剩余可用空间 (MB)
	DiskUsedPercent float64 `json:"disk_used_percent"` // 磁盘已使用率 (0-100%)
	OS              string  `json:"os"`
	Arch            string  `json:"arch"`
}

// DiskInfo 远程物理磁盘信息
type DiskInfo struct {
	Name       string   `json:"name"`        // sdb, nvme0n1
	Path       string   `json:"path"`        // /dev/sdb
	Size       string   `json:"size"`        // 100G
	SizeBytes  int64    `json:"size_bytes"`  // 字节数
	Type       string   `json:"type"`        // disk, part
	MountPoint string   `json:"mount_point"` // 挂载点，如 /mnt/data
	FSType     string   `json:"fs_type"`     // ext4, xfs
	Model      string   `json:"model"`       // 硬件型号
	HasFS      bool     `json:"has_fs"`      // 是否已存在文件系统或分区（防呆判断依据）
	IsSystem   bool     `json:"is_system"`   // 是否包含系统分区（/, /boot等）
	Partitions []string `json:"partitions"`  // 包含的子分区详情说明
	StatusText string   `json:"status_text"` // 界面防呆状态文本
	CanFormat  bool     `json:"can_format"`  // 是否允许格式化（只有未格式化裸盘为 true）
}

// Node 节点实体
type Node struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	IP               string         `json:"ip"`
	Port             int            `json:"port"`
	Role             string         `json:"role"`              // manager | worker
	Status           string         `json:"status"`            // online | offline | installing | failed
	Version          string         `json:"version,omitempty"` // 节点运行程序版本号 (例如 v1.1.4-0eb84b4)
	Resource         SystemResource `json:"resource"`
	StorageUsedBytes int64          `json:"storage_used_bytes"`    // 该节点上已保存的日志包总大小(字节)
	DiskDevice       string         `json:"disk_device,omitempty"` // 格式化挂载的磁盘设备，如 /dev/sdb
	MountPoint       string         `json:"mount_point,omitempty"` // 挂载路径，如 /data/dist-log-storage
	FSType           string         `json:"fs_type,omitempty"`     // 文件系统类型 ext4/xfs
	ActiveTasks      int            `json:"active_tasks"`
	InstallLog       string         `json:"install_log,omitempty"`
	LastHeartbeat    time.Time      `json:"last_heartbeat"`
	JoinedAt         time.Time      `json:"joined_at"`
}

// ArchiveAppendRecord 记录向已有归档日志包追加合并压缩包的审计明细
type ArchiveAppendRecord struct {
	AppendID   string    `json:"append_id"`
	Filename   string    `json:"filename"`
	AddedSize  int64     `json:"added_size"`
	AddedFiles int       `json:"added_files"`
	AddedLines int64     `json:"added_lines"`
	Operator   string    `json:"operator"`
	AppendTime time.Time `json:"append_time"`
}

// LogArchive 用户上传的压缩包日志记录
type LogArchive struct {
	ID                       string                    `json:"id"`
	UserID                   string                    `json:"user_id"`
	Username                 string                    `json:"username"`
	Filename                 string                    `json:"filename"`
	Size                     int64                     `json:"size"`
	Format                   string                    `json:"format"` // tar.gz, zip, tgz, tar, gz, bz2
	Status                   string                    `json:"status"` // uploading, extracting, analyzing, ready, failed
	ErrorMsg                 string                    `json:"error_msg,omitempty"`
	FileCount                int                       `json:"file_count"`
	TotalLines               int64                     `json:"total_lines"`
	ExtractPath              string                    `json:"extract_path"`
	StorageNodeID            string                    `json:"storage_node_id"`             // 存放该日志包的目标业务节点ID
	StorageNodeName          string                    `json:"storage_node_name,omitempty"` // 存放业务节点名称
	StorageNodeIP            string                    `json:"storage_node_ip,omitempty"`   // 存放业务节点IP
	StorageNodePort          int                       `json:"storage_node_port,omitempty"` // 存放业务节点端口
	AssignedWorker           string                    `json:"assigned_worker,omitempty"`
	Tags                     []string                  `json:"tags,omitempty"`                        // 自定义标签列表，如 ["Ceph", "OSD故障", "生产环境"]
	Category                 string                    `json:"category,omitempty"`                    // 解包识别出的系统组件分类 (如 "Generic", "Kubernetes" 等)
	SoftwareVersion          string                    `json:"software_version,omitempty"`            // 识别或手动设置的软件版本 (如 "Ceph 17.2.6")
	SoftwareVersionSource    string                    `json:"software_version_source,omitempty"`     // 版本来源: "manual" | "auto"
	DetectedVersions         []DetectedSoftwareVersion `json:"detected_versions,omitempty"`           // 自动识别出的软件版本明细
	Remark                   string                    `json:"remark,omitempty"`                      // 备注说明信息
	CustomMergePrefixes      []string                  `json:"custom_merge_prefixes,omitempty"`       // 客户自定义合并字符串前缀
	AppliedExtractScriptID   string                    `json:"applied_extract_script_id,omitempty"`   // 命中的定制解压脚本规则ID (若使用了定制脚本)
	AppliedExtractScriptName string                    `json:"applied_extract_script_name,omitempty"` // 命中的定制解压脚本名称
	Pinned                   bool                      `json:"pinned"`                                // 保护锁定标记（锁定后禁止自动生命周期清理）
	DiagnoseStatus           string                    `json:"diagnose_status"`                       // pending, running, completed, failed
	HasReport                bool                      `json:"has_report"`                            // 是否已生成就绪诊断报告
	Revision                 int                       `json:"revision,omitempty"`                    // 内容版本号，每次追加合并成功递增
	RepackStatus             string                    `json:"repack_status,omitempty"`               // 原压缩包后台重打包状态: running, completed, failed
	MergeHistory             []ArchiveAppendRecord     `json:"merge_history,omitempty"`               // 追加合并历史记录
	UploadTime               time.Time                 `json:"upload_time"`
	ExtractStartTime         time.Time                 `json:"extract_start_time,omitempty"` // 本轮解压/分析实际启动时间，避免重新解压时被后台巡检依据历史 UploadTime 误杀
	FinishTime               time.Time                 `json:"finish_time"`
}

// ComponentCategory 系统组件分类实体
type ComponentCategory struct {
	ID            string    `json:"id"`                       // 分类唯一标识 (如 cat_generic, cat_xxx)
	Name          string    `json:"name"`                     // 分类名称/标识 (如 "Generic", "Kubernetes", "Kafka")
	Remark        string    `json:"remark"`                   // 分类备注说明 (如 "通用 Linux 操作系统与底层硬件")
	DetectPattern string    `json:"detect_pattern,omitempty"` // 自动识别规则 (文件名或解压后文件相对路径通配符/正则，如 "*kubelet*, *k8s*, *coredns*")
	IsBuiltin     bool      `json:"is_builtin"`               // 是否为系统内置分类 (内置分类如 Generic 禁止删除)
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ShareLink 日志分享链接实体 (支持一键生成安全直达链接)
type ShareLink struct {
	ID        string    `json:"id"`               // 分享唯一标识/Token，如 "sh_abc123"
	ArchiveID string    `json:"archive_id"`       // 所属日志归档包ID
	FilePath  string    `json:"file_path"`        // 可选：指定直接打开的文件路径
	JobID     string    `json:"job_id,omitempty"` // 可选：指定直接打开的诊断任务ID
	CreatedBy string    `json:"created_by"`       // 创建分享的用户名
	CreatedAt time.Time `json:"created_at"`       // 创建时间
	ExpiresAt time.Time `json:"expires_at"`       // 过期时间 (零值表示永久有效)
}

// RetentionConfig 日志生命周期保留与磁盘高水位自愈配置
type RetentionConfig struct {
	RetentionDays             int      `json:"retention_days"`                   // 保留天数 (默认 180 天，即 6 个月；0 为不限)
	HighWatermarkPercent      int      `json:"high_watermark_percent"`           // 高水位阈值 (默认 85%)
	EmergencyWatermarkPercent int      `json:"emergency_watermark_percent"`      // 紧急自愈清理水位 (默认 92%)
	TargetWatermarkPercent    int      `json:"target_watermark_percent"`         // 自愈清理回落目标 (默认 75%)
	AutoCleanEnabled          bool     `json:"auto_clean_enabled"`               // 是否启用自愈清理
	ExemptTags                []string `json:"exempt_tags,omitempty"`            // 管理员设置指导的免清理保护标签白名单 (如 ["永久保留", "重要故障"])
	DefaultMergePrefixes      []string `json:"default_merge_prefixes,omitempty"` // 全局默认文件合并自定义字符串前缀
}

// LogFileItem 日志解压后的单文件结构
type LogFileItem struct {
	ArchiveID    string    `json:"archive_id"`
	RelativePath string    `json:"relative_path"`
	Size         int64     `json:"size"`
	ModTime      time.Time `json:"mod_time"`
	IsDirectory  bool      `json:"is_directory"`
	LineCount    int64     `json:"line_count"`
}

// TreeNodeItem 目录树按需懒加载单节点结构
type TreeNodeItem struct {
	ArchiveID    string    `json:"archive_id"`
	Name         string    `json:"name"`
	RelativePath string    `json:"relative_path"`
	Size         int64     `json:"size"`
	ModTime      time.Time `json:"mod_time"`
	IsDirectory  bool      `json:"is_directory"`
	ChildCount   int       `json:"child_count"`
}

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
	Limit          int      `json:"limit,omitempty"` // 兼容限制字段 (等同于 PageSize 或 maxResults)
	ContextLines   int      `json:"context_lines"`   // 上下文前后行数，如 2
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
	FileSummaries       []SearchFileSummary         `json:"file_summaries,omitempty"`
	Histogram           []TimeHistogramBucket       `json:"histogram,omitempty"`              // 检索命中事件的时序分布直方图
	ExtractedTraces     []string                    `json:"extracted_traces,omitempty"`       // 从检索结果中提取到的 TraceID / RequestID
	Facets              map[string]map[string]int64 `json:"facets,omitempty"`                 // 多维分面统计 (如 level, file)
	Truncated           bool                        `json:"truncated,omitempty"`              // 检索命中是否触发防 DoS 阈值截断
	ExcludedNoTimeCount int64                       `json:"excluded_no_time_count,omitempty"` // 因用户显式指定时间范围过滤，排除的时间戳未知候选记录数
	CostMS              int64                       `json:"cost_ms"`
}

// HAStatus 高可用主备状态
type HAStatus struct {
	Mode          string    `json:"mode"`            // standalone | primary | backup
	Role          string    `json:"role"`            // active (主) | standby (备) | candidate (竞选晋升中)
	NodeName      string    `json:"node_name"`       // 本节点名称
	LocalAddr     string    `json:"local_addr"`      // 本地管理地址
	PeerURL       string    `json:"peer_url"`        // 对端地址
	PeerOnline    bool      `json:"peer_online"`     // 对端是否在线
	PeerLatencyMS int64     `json:"peer_latency_ms"` // 对端心跳往返延迟 (毫秒)
	LastHeartbeat time.Time `json:"last_heartbeat"`  // 最后心跳探测时间
	LastSyncTime  time.Time `json:"last_sync_time"`  // 备机最后数据同步时间
	LastSyncBytes int64     `json:"last_sync_bytes"` // 最后一次快照同步数据量 (字节)
	SyncStatus    string    `json:"sync_status"`     // synced (已同步) | syncing (同步中) | error (同步异常) | none
	VIP           string    `json:"vip"`             // 绑定的虚拟高可用 IP
	VIPActive     bool      `json:"vip_active"`      // 本机当前是否持有 VIP
	FailoverCount int       `json:"failover_count"`  // 发生故障切换次数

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

// IsInternalIndexFile 判断文件相对路径或名称是否属于系统生成的稀疏矩阵索引、布隆过滤器等内部辅助文件
func IsInternalIndexFile(p string) bool {
	if p == "" {
		return false
	}
	name := strings.ToLower(p)
	return strings.HasSuffix(name, ".lidx") || strings.HasSuffix(name, ".bidx") ||
		strings.HasSuffix(name, ".lidx.tmp") || strings.HasSuffix(name, ".bidx.tmp")
}

// IsSafeSubpath 检查 target 是否严格位于 base 根目录之下（包含 base 本身），防止任意路径遍历或前缀截断绕过
func IsSafeSubpath(base, target string) bool {
	cleanBase := filepath.Clean(base)
	cleanTarget := filepath.Clean(target)
	if cleanBase == cleanTarget {
		return true
	}
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// GetToolsBinDir 返回集群工具程序的可执行存放目录: <dataDir>/tools/bin
func GetToolsBinDir(dataDir string) string {
	return filepath.Join(dataDir, "tools", "bin")
}

var validToolNameRegex = regexp.MustCompile(`^[a-zA-Z0-9_\-\.]+$`)

var reservedToolCommands = map[string]bool{
	"sudo": true, "su": true, "sh": true, "bash": true,
	"rm": true, "mv": true, "cp": true, "chmod": true,
	"chown": true, "systemctl": true, "journalctl": true,
	"init": true, "reboot": true, "shutdown": true, "passwd": true,
}

// IsValidToolFileName 校验用户上传工具程序文件名的合法性 (防止路径穿越与系统核心关键指令劫持)
func IsValidToolFileName(name string) bool {
	if name == "" || len(name) > 100 {
		return false
	}
	if filepath.Base(name) != name || strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return false
	}
	if !validToolNameRegex.MatchString(name) {
		return false
	}
	lower := strings.ToLower(name)
	if reservedToolCommands[lower] {
		return false
	}
	return true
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

// ChartScriptRule 客户自定义时序图表解析脚本规则
type ChartScriptRule struct {
	ID                   string               `json:"id"`
	Name                 string               `json:"name"`                             // 规则名称，例如 "Linux iostat 磁盘性能与利用率"
	FilePattern          string               `json:"file_pattern"`                     // 目标文件名通配符/正则表达式，例如 "(?i).*iostat.*\.log$" 或 "**/iostat*.txt"
	Interpreter          string               `json:"interpreter"`                      // 解释器，如 "/usr/bin/python3" 或 "/bin/bash"
	ScriptContent        string               `json:"script_content"`                   // 脚本源码文本
	ScriptName           string               `json:"script_name"`                      // 上传原始文件名，如 "parse_iostat.py"
	Description          string               `json:"description"`                      // 规则描述与指标说明
	DeviceExcludePattern string               `json:"device_exclude_pattern,omitempty"` // 默认排除设备/对象正则或逗号通配符，如 "^(loop|dm-|ram|sr).*$" 或 "loop*,dm-*"
	DeviceIncludePattern string               `json:"device_include_pattern,omitempty"` // 默认只看设备/对象正则或逗号通配符，如 "^(sd|nvme).*$" 或 "sd*,nvme*"
	ClusterMappings      []FileClusterMapping `json:"cluster_mappings,omitempty"`       // 基于文件名特征匹配的用户自定义服务点位聚类分组
	EnableCompare        bool                 `json:"enable_compare"`                   // 是否允许跨节点共图对比 (默认关闭)
	Enabled              bool                 `json:"enabled"`                          // 是否启用
	IsBuiltin            bool                 `json:"is_builtin"`                       // 是否为系统内置出厂规则
	IsUserCustomized     bool                 `json:"is_user_customized"`               // 用户是否进行过自主调整 (防覆盖锁)
	DefaultVersion       int                  `json:"default_version"`                  // 出厂内置规则架构版本号
	CreatedAt            time.Time            `json:"created_at"`
	UpdatedAt            time.Time            `json:"updated_at"`
}

// PointClusterGroup 用户点位聚类分组定义
type PointClusterGroup struct {
	Name        string   `json:"name"`                  // 聚类组名称，如 "关键时延分析"
	Pattern     string   `json:"pattern"`               // 正则表达式，如 "^(WRITE_LATENCY|COMMIT_LATENCY).*"
	Description string   `json:"description,omitempty"` // 说明
	Metrics     []string `json:"metrics,omitempty"`     // 纳入该分组的指标列表，如 ["avg", "max"]
}

// FileClusterMapping 基于文件名特征的服务进程点位聚类映射
type FileClusterMapping struct {
	FilePattern           string              `json:"file_pattern"`                      // 文件名正则，如 "(?i).*osd.*pump\.log.*$"
	ServiceName           string              `json:"service_name"`                      // 服务名称，如 "OSD 存储守护进程"
	ExcludePointPattern   string              `json:"exclude_point_pattern,omitempty"`   // 该服务下需过滤/排除的点位正则，如 "(?i).*(debug|trace|tick|heartbeat|verbose).*"
	Clusters              []PointClusterGroup `json:"clusters"`                          // 用户显式配置的聚类列表
	LatencyPointPattern   string              `json:"latency_point_pattern,omitempty"`   // 时延点位正则 (选填，留空则完全保持原始值，如 ^.*lat$)
	BandwidthPointPattern string              `json:"bandwidth_point_pattern,omitempty"` // 带宽点位正则 (选填，留空则完全保持原始值，如 ^.*bytes$)
	QPSPointPattern       string              `json:"qps_point_pattern,omitempty"`       // 请求数点位正则 (选填，留空则完全保持原始值，如 ^.*(req|msg)$)
	LatencyUnit           string              `json:"latency_unit,omitempty"`            // 时延基准单位: "ms" | "us" | "us_raw" | "s" (留空默认 "ms")
}

// ChartXAxis 图表横坐标配置
type ChartXAxis struct {
	Label       string   `json:"label"`                  // 横坐标标题，如 "采集时间"
	Type        string   `json:"type"`                   // "time" | "category"
	Data        []string `json:"data"`                   // 时间标签数组，如 ["14:00:01", "14:00:02"]
	LineNumbers []int    `json:"line_numbers,omitempty"` // 采样点对应的原始物理行号数组 (用于 100% 精确穿透)
}

// ChartSeries 图表指标数据系列
type ChartSeries struct {
	Name        string            `json:"name"`                   // 展示全名，如 "sda: 最大写时延"
	Metric      string            `json:"metric,omitempty"`       // 纯指标标识，如 "w_await"
	Group       string            `json:"group,omitempty"`        // 业务大类分组，如 "时延分析 (ms)"、"IO 大小与队列"
	Groups      []string          `json:"groups,omitempty"`       // 所属多业务分组列表 (支持单点位共享归属于多个业务分组)
	Target      string            `json:"target,omitempty"`       // 对应目标对象/设备，如 "sda"、"osd.12"
	Unit        string            `json:"unit"`                   // 单位，如 "%", "KB/s", "ms", "IOPS"
	ChartType   string            `json:"chart_type,omitempty"`   // "line" | "area" | "bar"
	Color       string            `json:"color,omitempty"`        // 专属折线与图例颜色 (如 "#38bdf8")，为空则由前端智能调色盘渲染
	Tags        map[string]string `json:"tags,omitempty"`         // 灵活维度标签，如 {"device": "sda", "direction": "write"}
	Data        []float64         `json:"data"`                   // 对应的数值数组
	LineNumbers []int             `json:"line_numbers,omitempty"` // 该系列每个采样点对应的原始物理行号 (用于精准穿透)
}

// ChartGroupMeta 时序指标分组元数据
type ChartGroupMeta struct {
	ID            string   `json:"id"`                        // 分组标识，如 "latency"
	Name          string   `json:"name"`                      // 分组名称，如 "时延分析 (ms)"
	Unit          string   `json:"unit"`                      // 该分组统一单位，如 "ms"
	Count         int      `json:"count"`                     // 包含的系列数量
	Description   string   `json:"description,omitempty"`     // 分组说明
	ViewMode      string   `json:"view_mode,omitempty"`       // 该分组推荐的视图模式 ("line" | "heatmap" | "bar")
	IsUserDefined bool     `json:"is_user_defined,omitempty"` // 是否为用户显式配置的聚类组 (前端优先展示与高光标记)
	Points        []string `json:"points,omitempty"`          // 该分组下包含的所有点位名称（轻量元数据，供前端下拉点位选择器直接消费）
}

// ChartAnomaly 突变异常点
type ChartAnomaly struct {
	Time       string  `json:"time"`                  // 发生时间戳
	Index      int     `json:"index"`                 // 对应横坐标的数据点索引
	Metric     string  `json:"metric"`                // 突变指标系列名称
	Value      float64 `json:"value"`                 // 突变时刻数值
	Severity   string  `json:"severity"`              // CRITICAL | WARNING
	Reason     string  `json:"reason"`                // 突变描述，如 "利用率骤增至 99.8% (+86.3%)"
	LineNumber int     `json:"line_number,omitempty"` // 原始日志文件对应的绝对行号 (用于穿透高亮)
	Diff       float64 `json:"diff,omitempty"`        // 突变跳变/跃变绝对值 (用于排序 Top 变化)
}

// ChartQuantiles 全核整体统计分位数时序，供上方概览带渲染
type ChartQuantiles struct {
	Max []float64 `json:"max"` // 各时间桶内全核最高利用率 (保留瞬态突变峰值)
	P95 []float64 `json:"p95"` // 各时间桶内 P95 分位数
	Avg []float64 `json:"avg"` // 各时间桶内全核平均利用率
	Min []float64 `json:"min"` // 各时间桶内最低利用率
}

// ChartCoreSummary 记录单核全局负载峰值、均值与根因分布，供前端 0ms 即时排序与根因看板呈现
type ChartCoreSummary struct {
	Core          string  `json:"core"`                // 核心名，如 "cpu37"
	PeakUtil      float64 `json:"peak_util"`           // 峰值总利用率 (%)
	PeakLine      int     `json:"peak_line,omitempty"` // 峰值对应物理行号溯源
	PeakTime      string  `json:"peak_time,omitempty"` // 峰值对应时间戳
	AvgUtil       float64 `json:"avg_util"`            // 平均总利用率 (%)
	PeakUsr       float64 `json:"peak_usr"`            // 峰值用户态 (%)
	AvgUsr        float64 `json:"avg_usr"`             // 平均用户态 (%)
	PeakSys       float64 `json:"peak_sys"`            // 峰值内核态 (%)
	AvgSys        float64 `json:"avg_sys"`             // 平均内核态 (%)
	PeakSoft      float64 `json:"peak_soft"`           // 峰值软中断 (%)
	AvgSoft       float64 `json:"avg_soft"`            // 平均软中断 (%)
	PeakIowait    float64 `json:"peak_iowait"`         // 峰值IO等待 (%)
	AvgIowait     float64 `json:"avg_iowait"`          // 平均IO等待 (%)
	PeakSteal     float64 `json:"peak_steal"`          // 峰值虚拟化窃取 (%)
	AvgSteal      float64 `json:"avg_steal"`           // 平均虚拟化窃取 (%)
	DominantCause string  `json:"dominant_cause"`      // 主要瓶颈根因: "soft" | "iowait" | "sys" | "usr" | "steal" | "normal"
}

// DiskMediaType 存储介质分类
type DiskMediaType string

const (
	MediaNVMeSSD    DiskMediaType = "nvme_ssd"     // NVMe 固态硬盘 (时延基线 0.05~0.5ms)
	MediaSASSSD     DiskMediaType = "sas_ssd"      // SAS 固态硬盘 (时延基线 0.2~1.5ms)
	MediaSATASSD    DiskMediaType = "sata_ssd"     // SATA 固态硬盘 (时延基线 0.5~2.5ms)
	MediaSATASASSSD DiskMediaType = "sata_sas_ssd" // SATA/SAS 固态硬盘 (未区分子类型，时延基线 0.5~2.5ms)
	MediaSASHDD     DiskMediaType = "sas_hdd"      // SAS 机械硬盘 10k/15k (时延基线 3~8ms)
	MediaSATAHDD    DiskMediaType = "sata_hdd"     // SATA 机械硬盘 7.2k (时延基线 8~18ms)
	MediaGeneric    DiskMediaType = "generic"      // 通用/虚拟介质
)

// ChartDeviceSummary 记录单个磁盘全局负载峰值、均值与慢盘根因诊断
type ChartDeviceSummary struct {
	Device         string        `json:"device"`                   // 磁盘名，如 "sda", "nvme0n1"
	MediaType      DiskMediaType `json:"media_type"`               // 推断或匹配到的介质类型
	MediaReason    string        `json:"media_reason,omitempty"`   // 介质判定依据 (如 "命名匹配: nvme", "动态指纹: 谷值时延0.4ms")
	PeakUtil       float64       `json:"peak_util"`                // 峰值利用率 (%)
	PeakLine       int           `json:"peak_line,omitempty"`      // 峰值对应物理行号溯源
	PeakTime       string        `json:"peak_time,omitempty"`      // 峰值对应时间戳
	AvgUtil        float64       `json:"avg_util"`                 // 平均利用率 (%)
	PeakReadAwait  float64       `json:"peak_r_await"`             // 峰值读时延 (ms)
	AvgReadAwait   float64       `json:"avg_r_await"`              // 平均读时延 (ms)
	PeakWriteAwait float64       `json:"peak_w_await"`             // 峰值写时延 (ms)
	AvgWriteAwait  float64       `json:"avg_w_await"`              // 平均写时延 (ms)
	PeakIOPS       float64       `json:"peak_iops"`                // 峰值总 IOPS
	AvgIOPS        float64       `json:"avg_iops"`                 // 平均总 IOPS
	PeakQueue      float64       `json:"peak_queue"`               // 峰值队列深度 (aqu-sz)
	AvgQueue       float64       `json:"avg_queue"`                // 平均队列深度
	PeerSkewRatio  float64       `json:"peer_skew_ratio"`          // 同侪偏斜倍数 (相比同类组中位数的倍数)
	SlowDiskScore  float64       `json:"slow_disk_score"`          // 综合慢盘偏斜指数 (0.0~100.0)
	DominantCause  string        `json:"dominant_cause"`           // "slow_disk" | "saturated" | "skew" | "normal"
	DiagnosisDesc  string        `json:"diagnosis_desc,omitempty"` // 人类可读诊断结论 (如 "NVMe 读时延 12.8ms 超标严重, 疑为坏道/GC卡死")
}

// ChartHeatmapDimension 单个指标维度的预分桶热力矩阵与分位数
type ChartHeatmapDimension struct {
	Metric     string         `json:"metric"`                // 指标标签 (如 "%util", "r_await")
	Matrix     [][]float64    `json:"matrix"`                // M 设备/核 × N 分桶数据矩阵
	LineMatrix [][]int        `json:"line_matrix,omitempty"` // M 设备/核 × N 分桶峰值物理行号矩阵
	Quantiles  ChartQuantiles `json:"quantiles"`             // 对应的时序分位数曲线
}

// ChartHeatmapData 多核 CPU / 磁盘阵列时序热力图与分位数概览数据
type ChartHeatmapData struct {
	Cores           []string                         `json:"cores"`                      // 核心/设备标识列表，如 ["sda", "sdb"] 或 ["cpu0", "cpu1"]
	Timestamps      []string                         `json:"timestamps"`                 // 时间分桶序列 (对应矩阵各列)
	Matrix          [][]float64                      `json:"matrix"`                     // 矩阵数据: M 行 × N 列，Matrix[devIdx][timeIdx]
	LineMatrix      [][]int                          `json:"line_matrix,omitempty"`      // 物理行号矩阵: M 行 × N 列，LineMatrix[devIdx][timeIdx]
	Quantiles       ChartQuantiles                   `json:"quantiles"`                  // 全局分位数时序，供上方概览带渲染
	Metric          string                           `json:"metric"`                     // 当前呈现的主指标名称，如 "%util"
	MetricDimension string                           `json:"metric_dimension,omitempty"` // 当前透视维度: "util" | "read_latency" | "write_latency" | "read_iops" | "write_iops"
	CoreSummaries   []ChartCoreSummary               `json:"core_summaries,omitempty"`   // 全核统计汇总
	DeviceSummaries []ChartDeviceSummary             `json:"device_summaries,omitempty"` // 全盘统计与慢盘诊断汇总
	Dimensions      map[string]ChartHeatmapDimension `json:"dimensions,omitempty"`       // 所有指标维度预分桶数据字典 (支持前端 0ms 本地切换)
}

// FlameGraphNode 火焰图单节点树结构
type FlameGraphNode struct {
	Name        string            `json:"name"`                   // 符号/函数名，如 "vfs_write", "fio"
	Value       int64             `json:"value"`                  // 总采样数 (含自身与子调用)
	Self        int64             `json:"self"`                   // 自身采样数 (仅当前函数占用)
	Children    []*FlameGraphNode `json:"children,omitempty"`     // 子调用栈数组
	Percent     float64           `json:"percent,omitempty"`      // 占全局总采样的百分比 (0~100)
	SelfPercent float64           `json:"self_percent,omitempty"` // 自身采样占全局的百分比
	Module      string            `json:"module,omitempty"`       // 所属内核模块或动态库 (如 "[kernel.kallsyms]", "libc.so")
}

// FlameGraphHotFunc 性能热点函数条目
type FlameGraphHotFunc struct {
	Name         string  `json:"name"`          // 函数名
	Module       string  `json:"module"`        // 所属模块或库
	SelfSamples  int64   `json:"self_samples"`  // 自身采样数 (Self Time)
	SelfPercent  float64 `json:"self_percent"`  // 自身占比 (%)
	TotalSamples int64   `json:"total_samples"` // 总采样数 (Total Time)
	TotalPercent float64 `json:"total_percent"` // 总占比 (%)
}

// ChartFlamegraphData 火焰图全景数据载荷
type ChartFlamegraphData struct {
	Root         *FlameGraphNode     `json:"root"`                    // 根节点
	TotalSamples int64               `json:"total_samples"`           // 总采样样本数
	MaxDepth     int                 `json:"max_depth"`               // 最大栈深度
	EventName    string              `json:"event_name,omitempty"`    // 采样事件 (如 "cycles", "cpu-clock")
	TopFunctions []FlameGraphHotFunc `json:"top_functions,omitempty"` // Top 热点函数排行榜
	Processes    []string            `json:"processes,omitempty"`     // 涉及的进程/命令列表 (COMM)
}

// ChartDataResponse 完整的时序图表响应数据载荷
type ChartDataResponse struct {
	Title                string               `json:"title"`                            // 图表主标题
	Description          string               `json:"description,omitempty"`            // 图表辅助描述
	XAxis                ChartXAxis           `json:"x_axis"`                           // 横坐标定义
	Series               []ChartSeries        `json:"series"`                           // 指标系列数据
	Groups               []ChartGroupMeta     `json:"groups,omitempty"`                 // 指标分组元数据列表
	AvailablePoints      []string             `json:"available_points,omitempty"`       // 当前日志文件提取到的全量打点点位名称列表 (轻量名录，供点位梳理使用)
	Anomalies            []ChartAnomaly       `json:"anomalies,omitempty"`              // 识别出的突变异常事件列表
	TotalPoints          int                  `json:"total_points"`                     // 原始全量点位总数
	Downsampled          bool                 `json:"downsampled"`                      // 是否经过了框架自动极值降采样
	Resolution           string               `json:"resolution,omitempty"`             // 当前分辨率描述 (如 "降采样全景 (1500点)" 或 "高精原始秒级点位")
	StartTime            string               `json:"start_time,omitempty"`             // 当前视口起始时间
	EndTime              string               `json:"end_time,omitempty"`               // 当前视口结束时间
	MatchedFile          string               `json:"matched_file,omitempty"`           // 命中的日志文件相对路径
	ScriptRuleID         string               `json:"script_rule_id,omitempty"`         // 执行的脚本规则ID
	Heatmap              *ChartHeatmapData    `json:"heatmap,omitempty"`                // 多核 CPU 时序热力图及分位数概览
	Flamegraph           *ChartFlamegraphData `json:"flamegraph,omitempty"`             // 调用栈火焰图全景数据
	SelectedCore         string               `json:"selected_core,omitempty"`          // 当前下钻的特定单核标识 (如 "cpu37")
	ViewMode             string               `json:"view_mode,omitempty"`              // 建议或当前展示模式 ("heatmap" | "line" | "flamegraph")
	TimeFormat           string               `json:"time_format,omitempty"`            // 原始日志时间制式 ("12h" | "24h")
	DeviceExcludePattern string               `json:"device_exclude_pattern,omitempty"` // 当前生效的设备排除模式
	DeviceIncludePattern string               `json:"device_include_pattern,omitempty"` // 当前生效的设备包含模式
	FilteredDeviceCount  int                  `json:"filtered_device_count,omitempty"`  // 本次过滤掉的设备/对象数量
}

// AvailableChartItem 归档包中嗅探识别到的单个可用图表项
type AvailableChartItem struct {
	FileRelativePath  string   `json:"file_relative_path"`  // 归档内相对路径，如 "storage-node-01/var/log/iostat.log"
	FileName          string   `json:"file_name"`           // 文件名，如 "iostat.log"
	FileSize          int64    `json:"file_size"`           // 文件字节大小
	FileSizeFormatted string   `json:"file_size_formatted"` // 人类可读大小，如 "42.5 MB"
	HostOrNode        string   `json:"host_or_node"`        // 推断出的主机或节点名，如 "storage-node-01"
	RuleID            string   `json:"rule_id"`             // 匹配命中的图表解析规则ID
	RuleName          string   `json:"rule_name"`           // 规则显示名称
	Category          string   `json:"category"`            // 指标分类: "disk" | "cpu" | "memory" | "network" | "interrupts" | "perf" | "pump" | "custom"
	CategoryLabel     string   `json:"category_label"`      // 分类标签: "磁盘 I/O" | "CPU 与负载" 等
	CategoryIcon      string   `json:"category_icon"`       // 图标，如 "💽", "⚡", "🧠", "🌐", "🔀", "🔥", "📊"
	Interpreter       string   `json:"interpreter"`         // 解释器 ("native:iostat" 等)
	ViewMode          string   `json:"view_mode"`           // 建议视图 ("line" | "heatmap" | "flamegraph")
	Description       string   `json:"description"`         // 规则描述
	MetricTags        []string `json:"metric_tags"`         // 典型指标标签预览
}

// ChartCategoryCount 分类统计元数据
type ChartCategoryCount struct {
	Key   string `json:"key"`   // "disk", "cpu", etc.
	Label string `json:"label"` // "磁盘 I/O"
	Icon  string `json:"icon"`  // "💽"
	Count int    `json:"count"`
}

// ChartFamily 相同图表类型在多节点间的聚类家族定义 (支持按图表分类展示不同节点)
type ChartFamily struct {
	FamilyID       string               `json:"family_id"`       // 家族唯一代号，如 "family_chart_script_iostat_default"
	RuleID         string               `json:"rule_id"`         // 对应规则ID
	RuleName       string               `json:"rule_name"`       // 规则名称
	Category       string               `json:"category"`        // 分类代码
	CategoryLabel  string               `json:"category_label"`  // 分类标签
	CategoryIcon   string               `json:"category_icon"`   // 分类图标
	ViewMode       string               `json:"view_mode"`       // "line" | "heatmap" | "flamegraph"
	SupportedModes []string             `json:"supported_modes"` // ["overlay", "delta"]
	MetricOptions  []string             `json:"metric_options"`  // 适合对比的核心指标清单
	CompareEnabled bool                 `json:"compare_enabled"` // 对应规则是否开启了跨节点共图对比
	NodeCount      int                  `json:"node_count"`      // 覆盖节点数
	NodeItems      []AvailableChartItem `json:"node_items"`      // 各节点对应的文件条目
}

// AvailableChartsResponse 归档包可用图表发现清单完整响应载荷
type AvailableChartsResponse struct {
	ArchiveID   string               `json:"archive_id"`
	ArchiveName string               `json:"archive_name"`
	TotalCharts int                  `json:"total_charts"`
	Categories  []ChartCategoryCount `json:"categories"`
	Nodes       []string             `json:"nodes"`
	Families    []ChartFamily        `json:"families"`
	Charts      []AvailableChartItem `json:"charts"`
}

// ChartCompareRequest 多节点共图对比请求载荷
type ChartCompareRequest struct {
	ArchiveID    string   `json:"archive_id"`
	RuleID       string   `json:"rule_id"`
	FilePaths    []string `json:"file_paths"`
	Nodes        []string `json:"nodes,omitempty"`
	TargetGroup  string   `json:"target_group,omitempty"`  // 目标指标分组 (复用单节点独立查看的 Groups，如 "磁盘利用率"、"CPU利用率分布")
	Metric       string   `json:"metric,omitempty"`        // 单指标 (向后兼容)
	Metrics      []string `json:"metrics,omitempty"`       // 用户勾选指定的 1 个或多个指标
	TargetDevice string   `json:"target_device,omitempty"` // 可选设备过滤 (针对 iostat 等多盘文件)
	StartTime    string   `json:"start_time,omitempty"`
	EndTime      string   `json:"end_time,omitempty"`
	MaxPoints    int      `json:"max_points,omitempty"`
	CompareMode  string   `json:"compare_mode,omitempty"` // "overlay" | "delta"
}

// MetricCompareGroup 单个指标在多个节点上的时序折线对比组
type MetricCompareGroup struct {
	Metric string        `json:"metric"` // 指标名称，如 "%util"
	Unit   string        `json:"unit"`   // 指标单位，如 "%" 或 "ms"
	Series []ChartSeries `json:"series"` // 该指标下各节点的折线系列
}

// NodeComparisonSkew 记录各节点在对比周期内的离群偏斜度统计
type NodeComparisonSkew struct {
	Node      string  `json:"node"`
	PeakValue float64 `json:"peak_value"`
	AvgValue  float64 `json:"avg_value"`
	SkewRatio float64 `json:"skew_ratio"`
	IsOutlier bool    `json:"is_outlier"`
	SlowScore float64 `json:"slow_score"`
}

// MultiNodeChartResponse 多节点共图对比响应数据载荷
type MultiNodeChartResponse struct {
	Title            string               `json:"title"`
	Metric           string               `json:"metric"`
	Metrics          []string             `json:"metrics,omitempty"`
	Unit             string               `json:"unit"`
	XAxis            ChartXAxis           `json:"x_axis"`
	Series           []ChartSeries        `json:"series"`
	MetricCharts     []MetricCompareGroup `json:"metric_charts,omitempty"` // 用户勾选的 1 个或多个指标对应的多节点对比折线图组
	BaselineSeries   *ChartSeries         `json:"baseline_series,omitempty"`
	DeltaSeries      []ChartSeries        `json:"delta_series,omitempty"`
	NodeSkews        []NodeComparisonSkew `json:"node_skews,omitempty"`
	Groups           []ChartGroupMeta     `json:"groups,omitempty"`        // 所有节点汇总的指标性能分组 (复用独立查看)
	TargetGroup      string               `json:"target_group,omitempty"`  // 当前生效的指标分组
	GroupMetrics     map[string][]string  `json:"group_metrics,omitempty"` // 各分组包含的指标标识列表 (Group -> []Metric)
	MetricLabels     map[string]string    `json:"metric_labels,omitempty"` // 指标展示名映射 (Metric -> Label)
	AvailableMetrics []string             `json:"available_metrics"`
	AvailableDevices []string             `json:"available_devices,omitempty"` // 可选设备清单 (如 sda, sdb 等)
	Downsampled      bool                 `json:"downsampled"`
}

// SuggestedAction AI 建议的可执行专家处置行动
type SuggestedAction struct {
	Title       string `json:"title"`       // 行动标题，如 "排查从节点磁盘队列"
	Command     string `json:"command"`     // 建议执行的 CLI 命令
	RiskLevel   string `json:"risk_level"`  // low, medium, high, dangerous
	Description string `json:"description"` // 操作目的与安全建议
	DryRun      bool   `json:"dry_run"`     // 是否支持预检/无害化检测
}

// AICopilotMessage 多轮交互问答消息
type AICopilotMessage struct {
	Role      string    `json:"role"`      // user, assistant, system
	Content   string    `json:"content"`   // 消息内容 (Markdown 格式)
	Timestamp time.Time `json:"timestamp"` // 发送时间
}

// AICopilotTurn 描述一整轮具备原子闭环的排障问答
type AICopilotTurn struct {
	TurnID          string    `json:"turn_id"`
	UserMessage     string    `json:"user_message"`
	ReActTraces     []string  `json:"react_traces,omitempty"`
	AssistantAnswer string    `json:"assistant_answer"`
	EstimatedTokens int       `json:"estimated_tokens"`
	Timestamp       time.Time `json:"timestamp"`
}

// CausalAnchor 带物理证据锚点的因果断言
type CausalAnchor struct {
	Claim    string `json:"claim"`    // 结论/假设 (如 "网络连接中断")
	Evidence string `json:"evidence"` // 物理锚点 (如 "osd.0#L120", "/dev/sdb#L45")
}

// TroubleshootingStateMachine 故障排查因果状态机 (严格控制在 100~150 Tokens 预算内)
type TroubleshootingStateMachine struct {
	ConfirmedFacts   []CausalAnchor `json:"confirmed_facts"`   // 已确认事实（硬上限: 3 条）
	RuledOutCauses   []CausalAnchor `json:"ruled_out_causes"`  // 已排除项（硬上限: 3 条）
	ActiveHypotheses []CausalAnchor `json:"active_hypotheses"` // 存疑/待证假设（硬上限: 3 条）
	PendingActions   []string       `json:"pending_actions"`   // 建议下一步行动（硬上限: 2 条）
	Version          int64          `json:"version"`           // 状态自增版本
	UpdatedAt        time.Time      `json:"updated_at"`
}

// AICopilotSessionData 描述持久化会话实体 (支持归档级与单文件级排障会话落盘)
type AICopilotSessionData struct {
	Key            string                       `json:"key"` // username:archiveID or username:archiveID:filePath
	ArchiveID      string                       `json:"archive_id"`
	FilePath       string                       `json:"file_path,omitempty"`
	RollingSummary string                       `json:"rolling_summary,omitempty"`
	StateMachine   *TroubleshootingStateMachine `json:"state_machine,omitempty"` // 因果状态机实体
	Messages       []AICopilotMessage           `json:"messages,omitempty"`
	Turns          []AICopilotTurn              `json:"turns,omitempty"`
	Version        int64                        `json:"version"` // 乐观锁版本号
	UpdatedAt      time.Time                    `json:"updated_at"`
	CreatedAt      time.Time                    `json:"created_at"`
}

// MetricAnomaly 描述特定时段内的底层硬件/系统指标突变区段 (用于多模态时空对齐)
type MetricAnomaly struct {
	SourceFile string  `json:"source_file,omitempty"` // Archive-relative source; same disk name on different nodes is not the same device.
	Timestamp  string  `json:"timestamp"`             // 突变发生时段 (如 "2026-10-02 00:15:30")
	Device     string  `json:"device"`                // 异常设备名 (如 "/dev/sdb")
	MetricType string  `json:"metric_type"`           // "await", "%util", "retrans_rate"
	PeakValue  float64 `json:"peak_value"`            // 突变峰值
	Baseline   float64 `json:"baseline"`              // 正常基线值
	Unit       string  `json:"unit"`                  // 单位 (ms, %)
	Severity   string  `json:"severity"`              // CRITICAL / WARN
}

// AIAnalysisResult 大模型深度根因与传播链推导结果
type AIAnalysisResult struct {
	Status            string            `json:"status"`                       // analyzing, completed, failed
	ModelName         string            `json:"model_name"`                   // 使用的模型名称
	Confidence        float64           `json:"confidence"`                   // 根因推断置信度 (0.0 ~ 1.0)
	RootCause         string            `json:"root_cause"`                   // 推断的根本原因 (RCA)
	PropagationChain  []string          `json:"propagation_chain"`            // 故障传播链条 (如 ["从节点磁盘超时", "主节点等待失败", "客户端EIO"])
	BrokenStage       string            `json:"broken_stage"`                 // 中断的业务流程阶段 (如 "PEER_WAL_COMMIT")
	IgnoredNoises     []string          `json:"ignored_noises"`               // 识别并过滤的误报/良性干扰日志
	ActionPlan        []string          `json:"action_plan"`                  // 建议的专家处置命令与行动方案
	SuggestedActions  []SuggestedAction `json:"suggested_actions,omitempty"`  // 结构化专家处置方案
	RawMarkdown       string            `json:"raw_markdown"`                 // 生成的完整 Markdown 报告
	PromptTokens      int               `json:"prompt_tokens"`                // 消耗的 Prompt Token 数
	CompletionTokens  int               `json:"completion_tokens"`            // 消耗的输出 Token 数
	CacheHitTokens    int               `json:"cache_hit_tokens,omitempty"`   // Prompt Caching 命中的 Token 数量
	UsageEstimated    bool              `json:"usage_estimated,omitempty"`    // 当上游未返回确切 Token Usage 时标记为字符估算值
	ContinuationCount int               `json:"continuation_count,omitempty"` // 多轮或 Agent 下钻延续调用次数
	MetricAnomalies   []MetricAnomaly   `json:"metric_anomalies,omitempty"`   // 对齐抽取的底层指标异动
	AnalyzedAt        time.Time         `json:"analyzed_at"`                  // 分析完成时间
}

// AIGlossaryTerm 企业专有术语与缩写定义
type AIGlossaryTerm struct {
	Term           string   `json:"term"`                   // 缩写或术语名称，如 "CHUNK_SEAL"
	FullName       string   `json:"full_name"`              // 全称，如 "数据分块定稿封装"
	StorageType    string   `json:"storage_type,omitempty"` // 适用服务类型 (如 "Generic", "Ceph, MinIO", 逗号分隔)
	Module         string   `json:"module"`                 // 所属服务内组件/模块，如 "StorageEngine", "MDS", "Raft"
	Definition     string   `json:"definition"`             // 核心业务机理定义
	FailureImpact  string   `json:"failure_impact"`         // 异常时的连锁反应与影响
	CommonPatterns []string `json:"common_patterns"`        // 日志中出现的常见匹配关键词
}

// MatchesCategory 判断专有术语是否适用于目标服务分类 (支持多服务逗号切分)
func (t *AIGlossaryTerm) MatchesCategory(targetCategory string) bool {
	target := strings.TrimSpace(targetCategory)
	if target == "" {
		target = "Generic"
	}
	raw := strings.TrimSpace(t.StorageType)
	if raw == "" || strings.EqualFold(raw, "ALL") || raw == "*" || strings.EqualFold(raw, "Generic") {
		return true
	}
	parts := strings.Split(raw, ",")
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if strings.EqualFold(trimmed, "ALL") || trimmed == "*" || strings.EqualFold(trimmed, "Generic") || strings.EqualFold(trimmed, target) {
			return true
		}
	}
	return false
}

// AINoiseRule 误报与假告警抑制规则
type AINoiseRule struct {
	ID              string    `json:"id"`                // 规则ID
	Pattern         string    `json:"pattern"`           // 匹配模式/特征文本
	MatchType       string    `json:"match_type"`        // exact(精确匹配-O(1)), template(聚类模式通配-支持<*>), normalized(模板指纹-O(1)), contains(子串), prefix(前缀), regex(正则)
	FilePathPattern string    `json:"file_path_pattern"` // 指定限定文件名或文件全路径 (支持通配符与逗号分隔，留空为全部)
	Reason          string    `json:"reason"`            // 排除原因说明
	StorageType     string    `json:"storage_type"`      // 适用服务类型 (ALL, Ceph, HDFS, Generic 等)
	Enabled         bool      `json:"enabled"`           // 是否启用
	CreatedAt       time.Time `json:"created_at"`        // 创建时间
	UpdatedAt       time.Time `json:"updated_at"`        // 更新时间
}

// 误报提案状态常量
const (
	ProposalStatusPending  = "pending"
	ProposalStatusApproved = "approved"
	ProposalStatusRejected = "rejected"
)

// AINoiseProposal 误报抑制规则审核工单/提案
type AINoiseProposal struct {
	ID            string      `json:"id"`
	Rule          AINoiseRule `json:"rule"`
	SubmittedBy   string      `json:"submitted_by"`              // 提交人用户名
	SubmitterRole string      `json:"submitter_role"`            // 提交人角色 (admin | user)
	ArchiveID     string      `json:"archive_id,omitempty"`      // 来源归档日志包ID
	SourceLogFile string      `json:"source_log_file,omitempty"` // 来源具体日志文件
	Status        string      `json:"status"`                    // pending (待审核), approved (已通过), rejected (已驳回)
	ReviewComment string      `json:"review_comment,omitempty"`  // 审核意见/批注
	ReviewedBy    string      `json:"reviewed_by,omitempty"`     // 审核管理员用户名
	ReviewedAt    time.Time   `json:"reviewed_at,omitempty"`     // 审核时间
	CreatedAt     time.Time   `json:"created_at"`                // 提报时间
	UpdatedAt     time.Time   `json:"updated_at"`                // 更新时间
}

// AIModelProfile 单个大模型服务配置档案
type AIModelProfile struct {
	Capabilities    []string          `json:"capabilities,omitempty"`
	Pricing         *InferencePricing `json:"pricing,omitempty"`
	ContextFallback bool              `json:"context_fallback,omitempty"`
	APIProxy        bool              `json:"api_proxy,omitempty"`
	RuntimeID       string            `json:"runtime_id,omitempty"`
	RuntimeGroup    string            `json:"runtime_group,omitempty"`
	ExecutorID      string            `json:"executor_id,omitempty"`
	Group           string            `json:"group,omitempty"`           // 所属模型分组名称 (如 "fast-pool", "reasoning")
	Weight          int               `json:"weight,omitempty"`          // 调度权重 (默认 1, 1..100)
	MaxConcurrency  int               `json:"max_concurrency,omitempty"` // 单端点最大并发请求上限 (0 表示不限)
	Enabled         *bool             `json:"enabled,omitempty"`         // 是否参与调度 (默认 true)
	ID              string            `json:"id"`                        // 唯一标识 (UUID 或 prof-xxx)
	Name            string            `json:"name"`                      // 展示备注名称 (如 "Ollama 本地私有 R1", "阿里云百炼 Qwen-Plus")
	Provider        string            `json:"provider"`                  // openai, ollama, vllm, mock
	BaseURL         string            `json:"base_url"`                  // 接口端点地址
	APIKey          string            `json:"api_key,omitempty"`         // 访问凭据 (存储脱敏或明文)
	Model           string            `json:"model"`                     // 真实模型名称 (如 deepseek-r1:70b)
	Temperature     *float64          `json:"temperature,omitempty"`     // 采样温度 (0.0 ~ 2.0，默认 0.35)
	TimeoutSec      int               `json:"timeout_sec,omitempty"`     // 单次推演超时秒数 (默认 600)
	ContextWindow   int               `json:"context_window,omitempty"`  // 部署上下文总上限，0 自动探测
	MaxTokens       int               `json:"max_tokens,omitempty"`      // 单次最大输出 Token (默认 8192)
	CreatedAt       string            `json:"created_at,omitempty"`
	UpdatedAt       string            `json:"updated_at,omitempty"`
}

// AIConfig 大模型配置
type AIConfig struct {
	Capabilities          []string           `json:"capabilities,omitempty"`
	Pricing               *InferencePricing  `json:"pricing,omitempty"`
	APIProxy              bool               `json:"api_proxy,omitempty"`
	RuntimeID             string             `json:"runtime_id,omitempty"`
	RuntimeGroup          string             `json:"runtime_group,omitempty"`
	ExecutorID            string             `json:"executor_id,omitempty"`
	Enabled               bool               `json:"enabled"`                            // 是否启用 AI 分析
	Provider              string             `json:"provider"`                           // openai, ollama, vllm, mock
	BaseURL               string             `json:"base_url"`                           // 接口地址，如 http://localhost:11434/v1 或 https://api.deepseek.com/v1
	APIKey                string             `json:"api_key"`                            // API 密钥 (本地 Ollama/vLLM 可为空)
	Model                 string             `json:"model"`                              // 模型名称，如 deepseek-r1:70b, qwen2.5:72b, gpt-4o
	TimeoutSec            int                `json:"timeout_sec"`                        // 请求超时时间 (秒)，默认 600 (10分钟)
	ContextWindow         int                `json:"context_window,omitempty"`           // 部署上下文总上限，0 自动探测
	MaxTokens             int                `json:"max_tokens,omitempty"`               // 单次最大输出 Token 上限，默认 8192
	Temperature           *float64           `json:"temperature,omitempty"`              // 采样温度 (0.0 ~ 2.0，默认 0.35)
	AutoAnalyzeCritical   bool               `json:"auto_analyze_critical"`              // 是否对 CRITICAL/FATAL 级别日志自动执行后台分析
	ActiveModelID         string             `json:"active_model_id,omitempty"`          // 当前生效模型档案 ID
	Models                []AIModelProfile   `json:"models,omitempty"`                   // 用户已配置的模型档案列表
	ShowArchiveCopilotBtn *bool              `json:"show_archive_copilot_btn,omitempty"` // 是否对普通用户在归档列表显示 Copilot 按钮 (默认 true)
	CopilotReActPolicy    *ReActEnginePolicy `json:"copilot_react_policy,omitempty"`     // Copilot 与追问交互专用的 ReAct 引擎治理策略
}

const AIProviderExecutionClient = "execution_client"

func (c AIConfig) UsesExecutionProxy() bool {
	return c.Provider == AIProviderExecutionClient || c.APIProxy
}

func (c AIConfig) IsConfigured() bool {
	if c.APIProxy {
		return c.BaseURL != "" && c.Model != "" && (c.RuntimeID != "" || c.RuntimeGroup != "") && c.ExecutorID != ""
	}
	if c.Provider == AIProviderExecutionClient {
		return (strings.TrimSpace(c.RuntimeID) != "" || strings.TrimSpace(c.RuntimeGroup) != "") && strings.TrimSpace(c.ExecutorID) != ""
	}
	return strings.TrimSpace(c.BaseURL) != ""
}

// IsArchiveCopilotBtnVisible 判断是否对普通用户在归档列表显示 Copilot 按钮 (默认为 true)
func (c *AIConfig) IsArchiveCopilotBtnVisible() bool {
	if c != nil && c.ShowArchiveCopilotBtn != nil {
		return *c.ShowArchiveCopilotBtn
	}
	return true
}

// EffectiveCopilotReActPolicy 获取生效的 Copilot ReAct 策略
func (c *AIConfig) EffectiveCopilotReActPolicy() ReActEnginePolicy {
	if c != nil && c.CopilotReActPolicy != nil {
		return c.CopilotReActPolicy.Effective()
	}
	return DefaultCopilotReActPolicy()
}

// DefaultCopilotReActPolicy 返回 Copilot 的默认 ReAct 引擎治理策略
func DefaultCopilotReActPolicy() ReActEnginePolicy {
	def := DefaultReActEnginePolicy()
	def.LoopGuardMaxDuplicates = 2
	def.LoopGuardMaxZeroHits = 3
	def.MaxParallelTools = 4
	return def
}

// IsEnabled 判断模型档案是否启用参与调度
func (p AIModelProfile) IsEnabled() bool {
	if p.Enabled != nil {
		return *p.Enabled
	}
	return true
}

// EffectiveWeight 获取有效调度权重 (1..100，默认 1)
func (p AIModelProfile) EffectiveWeight() int {
	if p.Weight <= 0 {
		return 1
	}
	if p.Weight > 100 {
		return 100
	}
	return p.Weight
}

const (
	MinTokenLimit    = 1024
	MaxContextWindow = 1048576 // 1M (1024 * 1024) Tokens
	MaxOutputTokens  = 1048576 // 1M (1024 * 1024) Tokens
)

// ValidateContextWindows rejects invalid limits before persisting/probing profiles.
func (c *AIConfig) ValidateContextWindows() error {
	validateMetadata := func(caps []string, price *InferencePricing) error {
		if len(caps) > 16 {
			return fmt.Errorf("too many model capabilities")
		}
		seen := map[string]bool{}
		for _, cap := range caps {
			if cap != "platform_json" && cap != "vision" && cap != "native_tools" {
				return fmt.Errorf("unsupported model capability %q", cap)
			}
			if seen[cap] {
				return fmt.Errorf("duplicate model capability")
			}
			seen[cap] = true
		}
		if price != nil && (price.InputMicrousdPerMillion < 0 || price.OutputMicrousdPerMillion < 0 || price.InputMicrousdPerMillion > 1000000000 || price.OutputMicrousdPerMillion > 1000000000) {
			return fmt.Errorf("invalid configured inference prices")
		}
		return nil
	}
	if err := validateMetadata(c.Capabilities, c.Pricing); err != nil {
		return err
	}
	for _, p := range c.Models {
		if err := validateMetadata(p.Capabilities, p.Pricing); err != nil {
			return err
		}
	}

	validContext := func(n int) bool { return n == 0 || (n >= MinTokenLimit && n <= MaxContextWindow) }
	validMaxTokens := func(n int) bool { return n == 0 || (n >= MinTokenLimit && n <= MaxOutputTokens) }
	if !validContext(c.ContextWindow) {
		return fmt.Errorf("上下文总上限必须为 0 (自动获取) 或 1024~1048576 (1M) Token")
	}
	if !validMaxTokens(c.MaxTokens) {
		return fmt.Errorf("最大输出 Token 上限必须为 0 或 1024~1048576 (1M) Token")
	}
	if c.ContextWindow > 0 && c.MaxTokens > c.ContextWindow {
		return fmt.Errorf("最大输出 Token 上限 (%d) 不能大于上下文总上限 (%d)", c.MaxTokens, c.ContextWindow)
	}
	for _, profile := range c.Models {
		if !validContext(profile.ContextWindow) {
			return fmt.Errorf("模型档案的上下文总上限必须为 0 (自动获取) 或 1024~1048576 (1M) Token")
		}
		if !validMaxTokens(profile.MaxTokens) {
			return fmt.Errorf("模型档案的最大输出 Token 上限必须为 0 或 1024~1048576 (1M) Token")
		}
		if profile.ContextWindow > 0 && profile.MaxTokens > profile.ContextWindow {
			return fmt.Errorf("模型档案的最大输出 Token 上限 (%d) 不能大于上下文总上限 (%d)", profile.MaxTokens, profile.ContextWindow)
		}
	}
	return nil
}

// GetEffectiveTemperature 获取有效采样温度 (若未设置返回 0.35 默认值)
func (c *AIConfig) GetEffectiveTemperature() float64 {
	if c.Temperature != nil {
		if *c.Temperature < 0.0 {
			return 0.0
		}
		if *c.Temperature > 2.0 {
			return 2.0
		}
		return *c.Temperature
	}
	return 0.35
}

// EnsureModelProfiles 确保 Models 列表中至少包含一个有效 Profile 并保证 ActiveModelID 有效
func (c *AIConfig) EnsureModelProfiles() {
	if len(c.Models) == 0 {
		if c.IsConfigured() || strings.TrimSpace(c.Model) != "" {
			name := c.Model
			if name == "" {
				name = "默认模型"
			}
			defaultProfile := AIModelProfile{
				Capabilities:  append([]string{}, c.Capabilities...),
				Pricing:       c.Pricing,
				APIProxy:      c.APIProxy,
				RuntimeID:     c.RuntimeID,
				RuntimeGroup:  c.RuntimeGroup,
				ExecutorID:    c.ExecutorID,
				ID:            "default",
				Name:          name,
				Provider:      c.Provider,
				BaseURL:       c.BaseURL,
				APIKey:        c.APIKey,
				Model:         c.Model,
				Temperature:   c.Temperature,
				TimeoutSec:    c.TimeoutSec,
				MaxTokens:     c.MaxTokens,
				ContextWindow: c.ContextWindow,
			}
			c.Models = []AIModelProfile{defaultProfile}
			c.ActiveModelID = "default"
		}
		return
	}
	found := false
	for _, m := range c.Models {
		if m.ID == c.ActiveModelID {
			found = true
			break
		}
	}
	if !found && len(c.Models) > 0 {
		c.ActiveModelID = c.Models[0].ID
	}
}

// SyncActiveFields 将当前生效的模型档案字段同步到根属性 (保障存量下游透明调用)
func (c *AIConfig) SyncActiveFields() {
	c.EnsureModelProfiles()
	for _, m := range c.Models {
		if m.ID == c.ActiveModelID {
			c.Capabilities = append([]string{}, m.Capabilities...)
			c.Pricing = m.Pricing
			c.APIProxy = m.APIProxy
			c.RuntimeID = m.RuntimeID
			c.RuntimeGroup = m.RuntimeGroup
			c.ExecutorID = m.ExecutorID
			c.Provider = m.Provider
			c.BaseURL = m.BaseURL
			c.APIKey = m.APIKey
			c.Model = m.Model
			c.Temperature = m.Temperature
			c.ContextWindow = m.ContextWindow
			if m.TimeoutSec > 0 {
				c.TimeoutSec = m.TimeoutSec
			}
			c.MaxTokens = m.MaxTokens
			return
		}
	}
}

// SetActiveModel 切换当前生效模型并同步字段
func (c *AIConfig) SetActiveModel(modelID string) bool {
	c.EnsureModelProfiles()
	for _, m := range c.Models {
		if m.ID == modelID {
			c.ActiveModelID = modelID
			c.SyncActiveFields()
			return true
		}
	}
	return false
}

// SingleFileAIScanStats 单日志文件扫描与消噪统计战报
type SingleFileAIScanStats struct {
	ArchiveID            string                     `json:"archive_id"`
	FilePath             string                     `json:"file_path"`
	TotalLinesScanned    int64                      `json:"total_lines_scanned"`
	FileTotalLines       int64                      `json:"file_total_lines,omitempty"`   // 文件真实物理总行数
	ScannedStartLine     int64                      `json:"scanned_start_line,omitempty"` // 扫描子集的物理起始行
	ScannedEndLine       int64                      `json:"scanned_end_line,omitempty"`   // 扫描子集的物理结束行
	FileVersion          string                     `json:"file_version,omitempty"`       // 物理日志文件版本指纹
	MatchedLevelLines    int                        `json:"matched_level_lines"`
	SuppressedNoises     int                        `json:"suppressed_noises"`
	MatchedKnownFaults   int                        `json:"matched_known_faults"` // 已识别已知故障总行数/频次
	FilteredCoreLines    int                        `json:"filtered_core_lines"`
	NoiseSuppressionRate float64                    `json:"noise_suppression_rate"` // 消噪率百分比 (0.0 ~ 100.0)
	DurationMs           int64                      `json:"duration_ms"`
	FromCache            bool                       `json:"from_cache,omitempty"`           // 是否命中二级缓存
	RuleOutdated         bool                       `json:"rule_outdated,omitempty"`        // 规则库是否已更新（提示用户可重新推演）
	RuleVersion          string                     `json:"rule_version,omitempty"`         // 规则库版本指纹
	SaliencyInfoEvents   []PreIncidentSaliencyEvent `json:"saliency_info_events,omitempty"` // 逆向抓取的前序高熵 INFO 诱因

	// 聚类筛选与 Token 预算截断指示
	TotalClusters    int  `json:"total_clusters,omitempty"`    // 检出的聚类总数
	SelectedClusters int  `json:"selected_clusters,omitempty"` // 最终精选注入 Prompt 的事件聚类数
	OmittedClusters  int  `json:"omitted_clusters,omitempty"`  // 因预算或上限折叠省略的聚类数
	IsTruncated      bool `json:"is_truncated,omitempty"`      // 是否因预算保护对聚类或单样本执行了截断

	// 前端驼峰兼容字段
	TotalLines        int64 `json:"totalLines,omitempty"`
	MatchedWarnError  int   `json:"matchedWarnError,omitempty"`
	SuppressedNoise   int   `json:"suppressedNoise,omitempty"`
	MatchedKnownFault int   `json:"matchedKnownFault,omitempty"`
	ClusterCount      int   `json:"clusterCount,omitempty"`
	ScanDurationMs    int64 `json:"scanDurationMs,omitempty"`

	// 覆盖范围警告 (如反向扫描追溯上限截断)
	CoverageWarnings []string `json:"coverage_warnings,omitempty"`
}

// PreIncidentSaliencyEvent 逆向抓取的故障前序关键诱因 INFO 事件
type PreIncidentSaliencyEvent struct {
	EvidenceID string `json:"evidence_id,omitempty"` // 稳定证据溯源 ID (格式: ev_<file>_L<line>)
	LineNumber int64  `json:"line_number"`
	Timestamp  string `json:"timestamp"`
	Category   string `json:"category"` // "CONFIG_LIFECYCLE", "TOPOLOGY", "RESOURCE", "STORAGE", "NETWORK"
	Content    string `json:"content"`
}

// ParamMetricStats 聚类内数值变元的分布与长尾毛刺统计
type ParamMetricStats struct {
	MetricName  string  `json:"metric_name"` // 如 "latency(ms)", "timeout(s)"
	Min         float64 `json:"min"`
	Max         float64 `json:"max"`
	Avg         float64 `json:"avg"`
	Sum         float64 `json:"sum,omitempty"`
	P95         float64 `json:"p95"`                     // 95分位长尾数值 (蓄水池近似估计)
	IsP95Approx bool    `json:"is_p95_approx,omitempty"` // 显式标识 P95 是否为蓄水池采样分位数估计值
	SpikeCount  int     `json:"spike_count,omitempty"`   // 超过判定阈值(如 >1000ms)的尖峰毛刺频次
	Count       int     `json:"count"`                   // 全局精确统计样本总数
	SampleCount int     `json:"sample_count,omitempty"`  // 蓄水池采样样本数 (用于区分真实精确统计与P95近似样本数)
}

// SingleFileAILimits 单文件 AI 智能分析容量限制与安全配额 (Phase 3a)
type SingleFileAILimits struct {
	MaxActiveGlobal         int   `json:"max_active_global"`          // 全局最大并发推演任务数 (默认 3)
	MaxActivePerUser        int   `json:"max_active_per_user"`        // 单用户最大并发推演任务数 (默认 1)
	MaxPendingQueue         int   `json:"max_pending_queue"`          // 排队等待队列容量上限 (默认 16)
	QueueWaitTimeoutSec     int   `json:"queue_wait_timeout_sec"`     // 排队等待最大超时秒数 (默认 15s)
	TotalAnalysisTimeoutSec int   `json:"total_analysis_timeout_sec"` // 单次分析全局端到端总超时 (默认 600s)
	MaxScanCPU              int   `json:"max_scan_cpu"`               // 单次扫描最大核数限制 (默认 min(4, GOMAXPROCS))
	MaxInputBytes           int64 `json:"max_input_bytes"`            // 待扫描单日志文件最大输入字节数 (默认 1GiB)
	MaxTempBytes            int64 `json:"max_temp_bytes"`             // Manager 本地临时存储最大配额 (默认 2GiB)
	MaxResultSizeBytes      int64 `json:"max_result_size_bytes"`      // 单次推演结果最大存储字节数 (默认 10MB)
	CompletedJobTTLSec      int   `json:"completed_job_ttl_sec"`      // 已完成任务保留 TTL (默认 24h = 86400s)
	MaxCompletedJobs        int   `json:"max_completed_jobs"`         // 已完成任务元数据保留总数上限 (默认 1000)
}

// Normalize 对零值或非法配置执行平滑保底归一化
func (l SingleFileAILimits) Normalize() SingleFileAILimits {
	norm := l
	if norm.MaxActiveGlobal <= 0 {
		norm.MaxActiveGlobal = 3
	}
	if norm.MaxActivePerUser <= 0 {
		norm.MaxActivePerUser = 1
	}
	if norm.MaxPendingQueue <= 0 {
		norm.MaxPendingQueue = 16
	}
	if norm.QueueWaitTimeoutSec <= 0 {
		norm.QueueWaitTimeoutSec = 15
	}
	if norm.TotalAnalysisTimeoutSec <= 0 {
		norm.TotalAnalysisTimeoutSec = 600
	}
	gomax := runtime.GOMAXPROCS(0)
	if norm.MaxScanCPU <= 0 || norm.MaxScanCPU > gomax || norm.MaxScanCPU > 4 {
		target := gomax
		if target > 4 {
			target = 4
		}
		if target < 1 {
			target = 1
		}
		norm.MaxScanCPU = target
	}
	if norm.MaxInputBytes <= 0 {
		norm.MaxInputBytes = 1 * 1024 * 1024 * 1024 // 1GiB
	}
	if norm.MaxTempBytes <= 0 {
		norm.MaxTempBytes = 2 * 1024 * 1024 * 1024 // 2GiB
	}
	if norm.MaxResultSizeBytes <= 0 {
		norm.MaxResultSizeBytes = 10 * 1024 * 1024 // 10MB
	}
	if norm.CompletedJobTTLSec <= 0 {
		norm.CompletedJobTTLSec = 86400 // 24h
	}
	if norm.MaxCompletedJobs <= 0 {
		norm.MaxCompletedJobs = 1000
	}
	return norm
}

// SingleFileEvent 表示经清洗、消噪、规则匹配与聚类后的单文件核心异常事件
type SingleFileEvent struct {
	EvidenceID        string  `json:"evidence_id,omitempty"`     // 稳定证据唯一 ID (格式: ev_<file>_L<line>)
	LineNumber        int64   `json:"line_number"`               // 样本捕获首行
	LastLine          int64   `json:"last_line"`                 // 聚类模式在全局末次出现的物理行号 (聚合指标)
	SampleEndLine     int64   `json:"sample_end_line,omitempty"` // 样本本身连续物理行结束号 (多行堆栈折叠)
	StartByte         int64   `json:"start_byte,omitempty"`      // 物理文件起始字节偏移
	EndByte           int64   `json:"end_byte,omitempty"`        // 物理文件结束字节偏移
	FileVersion       string  `json:"file_version,omitempty"`    // 稳定的文件版本指纹
	Level             string  `json:"level"`
	Timestamp         string  `json:"timestamp"`
	EndTimestamp      string  `json:"end_timestamp,omitempty"`
	Content           string  `json:"content"`
	Template          string  `json:"template"`
	Count             int     `json:"count"`
	BurstVelocity     float64 `json:"burst_velocity,omitempty"`      // 突发速率 (次/分)
	AnomalyType       string  `json:"anomaly_type,omitempty"`        // SURGE (突发雪崩), EMERGING (首发涌现), PERIODIC (常态分布)
	IsStackTruncated  bool    `json:"is_stack_truncated,omitempty"`  // 多行堆栈是否超过最大捕获行(25行)而发生了尾部省略
	CapturedLineCount int     `json:"captured_line_count,omitempty"` // 样本实际捕获的物理连续行数

	// 已知故障规则识别关联字段
	RuleID       string `json:"rule_id,omitempty"`
	RuleName     string `json:"rule_name,omitempty"`
	Description  string `json:"description,omitempty"`
	Suggestion   string `json:"suggestion,omitempty"`
	Layer        int    `json:"layer,omitempty"`
	Role         string `json:"role,omitempty"` // origin / symptom
	IsKnownFault bool   `json:"is_known_fault,omitempty"`

	// Phase 2: 参数感知特征
	AffectedEntities []string          `json:"affected_entities,omitempty"` // 提取的关键物理实体 (如 ["/dev/nvme0n1", "10.0.1.5"])
	ParamMetrics     *ParamMetricStats `json:"param_metrics,omitempty"`     // 关键数值变元的分布与长尾毛刺统计
}

// SingleFileAIScanOptions 单文件流式扫描与聚类配置选项
type SingleFileAIScanOptions struct {
	ArchiveID       string  `json:"archive_id,omitempty"`        // 归档包 ID
	StartTime       string  `json:"start_time,omitempty"`        // 起始时间过滤 (如 "2026-09-28 10:00:00")
	EndTime         string  `json:"end_time,omitempty"`          // 结束时间过滤 (如 "2026-09-28 10:30:00")
	TailLines       int     `json:"tail_lines,omitempty"`        // 仅采样末尾最新 N 行 (0 为全量扫描)
	BypassCache     bool    `json:"bypass_cache,omitempty"`      // 是否绕过缓存强制重新扫描与推演
	EnableAgentHops bool    `json:"enable_agent_hops,omitempty"` // 是否允许 Agent 跨文件自主下钻 (Phase 3)
	MaxHops         int     `json:"max_hops,omitempty"`          // 最大跳数限制 (默认 2，上限 3)
	MaxScanCPU      int     `json:"max_scan_cpu,omitempty"`      // 单次扫描最大 CPU 核数限制 (默认 min(4, GOMAXPROCS))
	FaultRules      []*Rule `json:"-"`                           // 可选：传入系统故障规则库进行已知故障匹配
	FileVersion     string  `json:"file_version,omitempty"`      // 远程/上游文件的稳定版本标识 (如 worker 返回的 nanosecond 或内容哈希)
	FileSize        int64   `json:"file_size,omitempty"`         // 远程/上游文件大小
	RuleVersion     string  `json:"rule_version,omitempty"`      // 扫描所使用的规则库指纹/版本

	// Phase 3a: 显式 Artifact 输入 Seam，允许上游/Worker本地扫描成果直接注入，规避向后兼容虚拟文件创建与二次开销
	PrecomputedStats  *SingleFileAIScanStats `json:"-"`
	PrecomputedEvents []SingleFileEvent      `json:"-"`
}

// WorkerScanFileRequest 请求 Worker 节点就地执行结构化日志扫描 (Phase 3a)
type WorkerScanFileRequest struct {
	ArchiveID       string                  `json:"archive_id"`
	ExtractPath     string                  `json:"extract_path"`
	FilePath        string                  `json:"file_path"`
	TargetLevels    []string                `json:"target_levels,omitempty"`
	MaxEvents       int                     `json:"max_events,omitempty"`
	ExpectedVersion string                  `json:"expected_version,omitempty"` // 期望的文件版本指纹 (Size_ModNano)
	ExpectedSize    int64                   `json:"expected_size,omitempty"`    // 期望的文件大小
	RuleVersion     string                  `json:"rule_version,omitempty"`     // 扫描规则库指纹/版本
	Options         SingleFileAIScanOptions `json:"options"`
	NoiseRules      []AINoiseRule           `json:"noise_rules,omitempty"`
	FaultRules      []*Rule                 `json:"fault_rules,omitempty"`
}

// WorkerScanFileResponse Worker 节点就地结构化扫描返回的结果 (Phase 3a)
type WorkerScanFileResponse struct {
	Stats       *SingleFileAIScanStats `json:"stats"`
	Events      []SingleFileEvent      `json:"events"`
	FileVersion string                 `json:"file_version"`
	FileSize    int64                  `json:"file_size"`
	RuleVersion string                 `json:"rule_version,omitempty"`
}

// AgentHopTrace 记录 Agent 自主下钻单跳轨迹 (Phase 3)
type AgentHopTrace struct {
	HopIndex     int    `json:"hop_index"`               // 跳数序号 (1, 2, 3)
	Target       string `json:"target"`                  // 探查目标 (如 osd.2, 192.168.1.10)
	ToolName     string `json:"tool_name"`               // 工具名称 (query_peer_log, list_archive_nodes)
	ResolvedFile string `json:"resolved_file,omitempty"` // 命中的物理日志文件相对路径
	Thought      string `json:"thought"`                 // 模型当步思考动因
	ActionInput  string `json:"action_input"`            // 工具入参 JSON
	Observation  string `json:"observation"`             // 工具返回观测摘要
	LinesMatched int    `json:"lines_matched"`           // 命中的日志行数
	DurationMs   int64  `json:"duration_ms"`             // 该步工具执行耗时
}

// PeerLogEvidence 记录跨文件探查获取到的对端日志物理证据 (用于跨文件出处校验防幻觉)
type PeerLogEvidence struct {
	EvidenceID  string `json:"evidence_id,omitempty"`  // 稳定证据唯一 ID
	StartByte   int64  `json:"start_byte,omitempty"`   // 物理文件起始字节偏移
	EndByte     int64  `json:"end_byte,omitempty"`     // 物理文件结束字节偏移
	FileVersion string `json:"file_version,omitempty"` // 稳定文件版本指纹
	NodeID      string `json:"node_id,omitempty"`      // 节点标识 (如 "192.168.1.10" 或 "osd.2")
	RelPath     string `json:"rel_path"`               // 对端相对路径 (如 "osd.2.log")
	LineNumber  int64  `json:"line_number"`            // 对端物理行号
	Timestamp   string `json:"timestamp"`              // 日志时间戳
	Level       string `json:"level"`                  // 日志级别
	Content     string `json:"content"`                // 日志原始文本
}

// CitationVerificationDetail 单处引用校验明细 (后台留痕)
type CitationVerificationDetail struct {
	OriginalText string `json:"original_text"`         // 原始引文字符串，如 "[出处: L105]" 或 "[证据: ev_xxx]"
	FileTarget   string `json:"file_target,omitempty"` // 引用的目标文件 (主文件或对端文件)
	LineStart    int64  `json:"line_start"`
	LineEnd      int64  `json:"line_end"`
	IsValid      bool   `json:"is_valid"`     // 是否有效
	IsCorrected  bool   `json:"is_corrected"` // 是否静默纠偏
	CorrectedTo  int64  `json:"corrected_to"` // 纠偏后的真实行号 (如 L102)
	Reason       string `json:"reason"`       // 校验留痕说明
}

// CitationVerificationReport 行号真实性防幻觉校验战报
type CitationVerificationReport struct {
	TotalCitations        int                          `json:"total_citations"`
	ValidCitations        int                          `json:"valid_citations"`
	HallucinatedCitations int                          `json:"hallucinated_citations"`
	CorrectedCitations    int                          `json:"corrected_citations"`
	AccuracyRate          float64                      `json:"accuracy_rate"`              // 真实度比率 (0.0% ~ 100.0%)
	LocationQuality       string                       `json:"location_quality"`           // verified, partially_verified, unverified, not_assessed
	AssessmentStatus      string                       `json:"assessment_status"`          // assessed, not_assessed, unknown
	SemanticSupport       string                       `json:"semantic_support,omitempty"` // not_assessed (与位置核验正交，不背书业务推演事实真实性)
	Warnings              []string                     `json:"warnings,omitempty"`         // 引用与范围相关的明确告警
	Details               []CitationVerificationDetail `json:"details,omitempty"`
}

// SingleFileAICachedRecord BoltDB 与内存持久化缓存载荷
type SingleFileAICachedRecord struct {
	CacheKey           string                      `json:"cache_key"`
	ArchiveID          string                      `json:"archive_id"`
	FilePath           string                      `json:"file_path"`
	ModelName          string                      `json:"model_name"`
	RuleVersion        string                      `json:"rule_version"` // 生成推演时的规则库指纹
	AnalyzedAt         time.Time                   `json:"analyzed_at"`
	ExpiresAt          time.Time                   `json:"expires_at,omitempty"`
	ByteSize           int64                       `json:"byte_size,omitempty"`
	Status             string                      `json:"status,omitempty"` // completed
	Stats              SingleFileAIScanStats       `json:"stats"`
	Events             []SingleFileEvent           `json:"events"`
	SaliencyInfoEvents []PreIncidentSaliencyEvent  `json:"saliency_info_events,omitempty"`
	AgentTraces        []AgentHopTrace             `json:"agent_traces,omitempty"`
	PeerEvidences      []PeerLogEvidence           `json:"peer_evidences,omitempty"`
	SystemPrompt       string                      `json:"system_prompt,omitempty"`
	Prompt             string                      `json:"prompt"`
	RawResponse        string                      `json:"raw_response,omitempty"`
	FinalContent       string                      `json:"final_content"`
	CitationReport     *CitationVerificationReport `json:"citation_report,omitempty"`
	CoverageWarnings   []string                    `json:"coverage_warnings,omitempty"`
	AIAnalysis         *AIAnalysisResult           `json:"ai_analysis,omitempty"`
}

// SingleFileAIAnalysisResult 单日志文件 AI 深度分析推演结果
type SingleFileAIAnalysisResult struct {
	Status             string                      `json:"status,omitempty"` // completed, partial, failed
	Stats              SingleFileAIScanStats       `json:"stats"`
	Events             []SingleFileEvent           `json:"events,omitempty"`
	SaliencyInfoEvents []PreIncidentSaliencyEvent  `json:"saliency_info_events,omitempty"`
	AgentTraces        []AgentHopTrace             `json:"agent_traces,omitempty"`
	PeerEvidences      []PeerLogEvidence           `json:"peer_evidences,omitempty"`
	AIAnalysis         *AIAnalysisResult           `json:"ai_analysis"`
	IsExternal         bool                        `json:"is_external"`
	SystemPrompt       string                      `json:"system_prompt,omitempty"`
	Prompt             string                      `json:"prompt,omitempty"`
	RawResponse        string                      `json:"raw_response,omitempty"`
	FinalContent       string                      `json:"final_content,omitempty"`
	FromCache          bool                        `json:"from_cache,omitempty"`
	RuleOutdated       bool                        `json:"rule_outdated,omitempty"`
	RuleVersion        string                      `json:"rule_version,omitempty"`
	CitationReport     *CitationVerificationReport `json:"citation_report,omitempty"`
	CoverageWarnings   []string                    `json:"coverage_warnings,omitempty"`
}

// SingleFileAIChatRequest 单文件推演报告对话追问请求
type SingleFileAIChatRequest struct {
	ArchiveID      string             `json:"archive_id"`
	FilePath       string             `json:"file_path"`
	Question       string             `json:"question"`
	History        []AICopilotMessage `json:"history,omitempty"`
	ContextSummary string             `json:"context_summary,omitempty"`
}

// WorkerUpgradeItem 记录单个 Worker 节点协同升级的反馈结果
type WorkerUpgradeItem struct {
	NodeID   string `json:"node_id"`
	NodeName string `json:"node_name"`
	IP       string `json:"ip"`
	Port     int    `json:"port"`
	Status   string `json:"status"` // "success" | "skipped" | "failed"
	Message  string `json:"message"`
}

// ManagerUpgradeResult 记录 Manager 管理节点主程序自身升级结果
type ManagerUpgradeResult struct {
	Status     string `json:"status"` // "success" | "failed"
	TargetBin  string `json:"target_bin"`
	BackupFile string `json:"backup_file"`
	Error      string `json:"error,omitempty"`
}

// UpgradeLog 系统平滑升级全链路审计日志
type UpgradeLog struct {
	ID             string               `json:"id"`
	UpgradeTime    time.Time            `json:"upgrade_time"`
	Operator       string               `json:"operator"`      // 操作人 (用户名)
	OperatorRole   string               `json:"operator_role"` // 角色
	ClientIP       string               `json:"client_ip"`
	PackageName    string               `json:"package_name"`             // 上传包文件名
	PackageSize    int64                `json:"package_size"`             // 包大小 (字节)
	PackageMD5     string               `json:"package_md5"`              // MD5 哈希校验码
	SourceVersion  string               `json:"source_version,omitempty"` // 升级前源版本 (例如 v1.1.1)
	TargetVersion  string               `json:"target_version,omitempty"` // 升级后目标版本 (例如 v1.1.4-0eb84b4)
	Status         string               `json:"status"`                   // "success" | "partial_success" | "failed"
	Message        string               `json:"message"`
	ManagerUpgrade ManagerUpgradeResult `json:"manager_upgrade"`
	WorkerUpgrades []WorkerUpgradeItem  `json:"worker_upgrades"`
	BackupFile     string               `json:"backup_file"`
	DurationMs     int64                `json:"duration_ms"`
	CreatedAt      time.Time            `json:"created_at"`
}

// AuditLog 用户变更类操作审计日志
type AuditLog struct {
	ID         string    `json:"id"`
	Timestamp  time.Time `json:"timestamp"`
	Username   string    `json:"username"`
	UserRole   string    `json:"user_role"`
	ClientIP   string    `json:"client_ip"`
	UserAgent  string    `json:"user_agent,omitempty"`
	Module     string    `json:"module"`      // 用户管理 / 故障规则 / 误报治理 / 系统升级 / 日志归档 / 集群节点 / 告警运维 / 预处理清洗 / AI知识库 / 认证授权
	Action     string    `json:"action"`      // 创建 / 更新 / 删除 / 导入 / 导出 / 审核批准 / 审核驳回 / 升级 / 恢复 / 标记误报 / 确认告警 / 解除告警 / 登录 / 登出
	TargetID   string    `json:"target_id"`   // 资源标识 (ID/名称/文件名)
	TargetDesc string    `json:"target_desc"` // 资源描述或摘要
	Detail     string    `json:"detail"`      // 变更具体详情或关键参数 (JSON/文本)
	Status     string    `json:"status"`      // "success" | "failed"
	ErrorMsg   string    `json:"error_msg,omitempty"`
	DurationMs int64     `json:"duration_ms"` // 操作耗时 (毫秒)
}

// AuditLogFilter 审计日志多维条件查询过滤器
type AuditLogFilter struct {
	Module    string
	Action    string
	Username  string
	Status    string
	Keyword   string
	StartTime *time.Time
	EndTime   *time.Time
	Page      int
	PageSize  int
}

// SafeGo 安全运行后台协程，自动捕获并记录 panic，杜绝未捕获恐慌导致整进程崩溃
func SafeGo(name string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[PANIC RECOVERED] 后台协程 [%s] 发生严重异常: %v\n堆栈跟踪:\n%s", name, r, debug.Stack())
			}
		}()
		fn()
	}()
}

// EmbeddingModelAsset 本地或已同步的 HuggingFace Embedding 模型资产元数据
type EmbeddingModelAsset struct {
	ID                     string    `json:"id"`
	Name                   string    `json:"name"`
	SourceType             string    `json:"source_type"` // "upload" | "local_path"
	NodeID                 string    `json:"node_id"`     // "manager" 或目标 Worker NodeID
	LocalDir               string    `json:"local_dir"`
	SizeBytes              int64     `json:"size_bytes"`
	SHA256                 string    `json:"sha256"`
	Dimensions             int       `json:"dimensions"`
	MaxSequenceLength      int       `json:"max_sequence_length"`
	ModelType              string    `json:"model_type"`
	RecommendedQueryPrefix string    `json:"recommended_query_prefix,omitempty"`
	Status                 string    `json:"status"` // "validating" | "ready" | "invalid"
	ErrorMessage           string    `json:"error_message,omitempty"`
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
}

// TEIDeployment HuggingFace TEI CPU 部署实例元数据与运行时状态
type TEIDeployment struct {
	ID                    string    `json:"id"`
	ModelID               string    `json:"model_id"`
	ModelName             string    `json:"model_name,omitempty"`
	NodeID                string    `json:"node_id"`      // "manager" 或目标 Worker NodeID
	RuntimeMode           string    `json:"runtime_mode"` // "auto" | "docker" | "native"
	ActualRuntime         string    `json:"actual_runtime,omitempty"`
	ImageOrBinary         string    `json:"image_or_binary,omitempty"`
	BindHost              string    `json:"bind_host"`
	Port                  int       `json:"port"`
	OMPNumThreads         int       `json:"omp_num_threads"`
	MaxConcurrentRequests int       `json:"max_concurrent_requests"`
	MaxBatchTokens        int       `json:"max_batch_tokens"`
	MaxClientBatchSize    int       `json:"max_client_batch_size"`
	Dimensions            int       `json:"dimensions"`
	Status                string    `json:"status"` // "stopped" | "starting" | "running" | "unhealthy" | "failed"
	EndpointURL           string    `json:"endpoint_url,omitempty"`
	ContainerOrPID        string    `json:"container_or_pid,omitempty"`
	LastError             string    `json:"last_error,omitempty"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// TEIPreflightResult 宿主机 TEI CPU 部署前硬件与运行时体检报告
type TEIPreflightResult struct {
	NodeID           string   `json:"node_id"`
	OS               string   `json:"os"`
	Arch             string   `json:"arch"`
	CPUCores         int      `json:"cpu_cores"`
	HasAVX2          bool     `json:"has_avx2"`
	HasAVX512        bool     `json:"has_avx512"`
	HasFMA           bool     `json:"has_fma"`
	AvailableMemMB   uint64   `json:"available_mem_mb"`
	DockerAvailable  bool     `json:"docker_available"`
	DockerVersion    string   `json:"docker_version,omitempty"`
	NativeBinaryPath string   `json:"native_binary_path,omitempty"`
	NativeAvailable  bool     `json:"native_available"`
	RecommendedMode  string   `json:"recommended_mode"`
	Warnings         []string `json:"warnings,omitempty"`
	Ready            bool     `json:"ready"`
}

// TEITestResult TEI /v1/embeddings 连通性与维度实测结果
type TEITestResult struct {
	OK           bool   `json:"ok"`
	EndpointURL  string `json:"endpoint_url"`
	LatencyMs    int64  `json:"latency_ms"`
	Dimensions   int    `json:"dimensions"`
	ExpectedDim  int    `json:"expected_dim"`
	DimensionOK  bool   `json:"dimension_ok"`
	ErrorMessage string `json:"error_message,omitempty"`
}
