package model

import (
	"log"
	"path/filepath"
	"regexp"
	"runtime/debug"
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
	SandboxStatus    *SandboxStatus `json:"sandbox_status,omitempty"`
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
