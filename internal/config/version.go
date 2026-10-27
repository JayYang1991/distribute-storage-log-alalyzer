package config

import (
	"fmt"
	"runtime"
	"strings"
)

var (
	// Version 基础语义版本号 (可通过 -ldflags 动态覆盖)
	Version = "1.1.4"
	// GitCommit Git 短提交哈希 (可通过 -ldflags 动态覆盖)
	GitCommit = "0eb84b4"
	// BuildTime 构建时间戳 (可通过 -ldflags 动态覆盖)
	BuildTime = ""
)

// VersionInfo 系统版本与构建元数据
type VersionInfo struct {
	Version     string `json:"version"`      // 完整版本号 (尾部包含 commitid，例如 1.1.4-0eb84b4)
	BaseVersion string `json:"base_version"` // 基础语义版本号 (例如 1.1.4)
	GitCommit   string `json:"git_commit"`   // Git 提交哈希
	BuildTime   string `json:"build_time"`   // 构建时间
	GoVersion   string `json:"go_version"`   // Go 运行时版本
	Platform    string `json:"platform"`     // 操作系统与架构
}

// FullVersion 返回尾部包含 commitid 的完整版本号 (例如 1.1.4-0eb84b4)
func FullVersion() string {
	ver := strings.TrimPrefix(Version, "v")
	commit := strings.TrimSpace(GitCommit)
	if commit != "" && !strings.HasSuffix(ver, commit) {
		if idx := strings.Index(ver, "-"); idx != -1 {
			ver = ver[:idx]
		}
		ver = fmt.Sprintf("%s-%s", ver, commit)
	}
	return ver
}

// DisplayVersion 返回 UI 与日志展示友好的带 v 前缀版本号 (例如 v1.1.4-0eb84b4)
func DisplayVersion() string {
	fv := FullVersion()
	if !strings.HasPrefix(fv, "v") {
		return "v" + fv
	}
	return fv
}

// BaseVersion 返回纯净主版本号 (例如 1.1.4)
func BaseVersion() string {
	ver := strings.TrimPrefix(Version, "v")
	if idx := strings.Index(ver, "-"); idx != -1 {
		ver = ver[:idx]
	}
	return ver
}

// GetVersionInfo 返回系统版本元信息快照
func GetVersionInfo() VersionInfo {
	return VersionInfo{
		Version:     FullVersion(),
		BaseVersion: BaseVersion(),
		GitCommit:   GitCommit,
		BuildTime:   BuildTime,
		GoVersion:   runtime.Version(),
		Platform:    fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH),
	}
}
