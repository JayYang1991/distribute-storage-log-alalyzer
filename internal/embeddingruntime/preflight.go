package embeddingruntime

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// RunPreflight 检测当前宿主机的 CPU 指令集、可用内存及 TEI 运行时可用性（Docker / 原生二进制）。
func RunPreflight(ctx context.Context, nodeID, customBinaryPath string) *model.TEIPreflightResult {
	res := &model.TEIPreflightResult{
		NodeID:   nodeID,
		OS:       runtime.GOOS,
		Arch:     runtime.GOARCH,
		CPUCores: runtime.NumCPU(),
	}

	if cpuRaw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		flags := ParseCPUFlags(string(cpuRaw))
		res.HasAVX2 = flags["avx2"]
		res.HasAVX512 = flags["avx512f"]
		res.HasFMA = flags["fma"]
	}

	if memRaw, err := os.ReadFile("/proc/meminfo"); err == nil {
		res.AvailableMemMB = ParseMemAvailableMB(string(memRaw))
	}

	if runtime.GOARCH == "amd64" && !res.HasAVX2 {
		res.Warnings = append(res.Warnings, "CPU 缺少 AVX2 指令集，HuggingFace TEI CPU 版本可能会触发 SIGILL (Illegal instruction) 崩溃")
	}
	if res.AvailableMemMB > 0 && res.AvailableMemMB < 1024 {
		res.Warnings = append(res.Warnings, "当前可用内存低于 1024MB，加载中等以上 Embedding 模型可能触发 OOM")
	}

	// 检测 Docker 可用性
	dCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(dCtx, "docker", "version", "--format", "{{.Server.Version}}").Output(); err == nil {
		res.DockerAvailable = true
		res.DockerVersion = strings.TrimSpace(string(out))
	}

	// 检测原生 text-embeddings-router 二进制
	binCandidates := []string{}
	if strings.TrimSpace(customBinaryPath) != "" {
		binCandidates = append(binCandidates, strings.TrimSpace(customBinaryPath))
	}
	binCandidates = append(binCandidates, "text-embeddings-router", "/usr/local/bin/text-embeddings-router", "/opt/tei/text-embeddings-router")
	for _, cand := range binCandidates {
		if path, err := exec.LookPath(cand); err == nil {
			res.NativeAvailable = true
			res.NativeBinaryPath = path
			break
		}
	}

	switch {
	case res.DockerAvailable:
		res.RecommendedMode = "docker"
	case res.NativeAvailable:
		res.RecommendedMode = "native"
	default:
		res.RecommendedMode = "none"
		res.Warnings = append(res.Warnings, "未检测到可用的 Docker Daemon 或 text-embeddings-router 原生二进制程序")
	}

	res.Ready = (res.DockerAvailable || res.NativeAvailable) && (runtime.GOARCH != "amd64" || res.HasAVX2)
	return res
}

// ParseCPUFlags 解析 /proc/cpuinfo 中的 flags / Features 行
func ParseCPUFlags(cpuinfo string) map[string]bool {
	flags := make(map[string]bool)
	for _, line := range strings.Split(cpuinfo, "\n") {
		lower := strings.ToLower(line)
		if !strings.HasPrefix(lower, "flags") && !strings.HasPrefix(lower, "features") {
			continue
		}
		parts := strings.SplitN(lower, ":", 2)
		if len(parts) != 2 {
			continue
		}
		for _, tok := range strings.Fields(parts[1]) {
			flags[tok] = true
		}
	}
	return flags
}

// ParseMemAvailableMB 解析 /proc/meminfo 中的 MemAvailable（或 MemFree）为 MB
func ParseMemAvailableMB(meminfo string) uint64 {
	var memFreeKB uint64
	for _, line := range strings.Split(meminfo, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		val, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemAvailable:":
			return val / 1024
		case "MemFree:":
			memFreeKB = val
		}
	}
	return memFreeKB / 1024
}
