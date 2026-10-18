package main

import (
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

// BenchmarkEngineIDs 定义官方基准测试涵盖的 10 大出厂内置引擎代号
var BenchmarkEngineIDs = []string{
	"iostat",
	"sar_dev",
	"vmstat",
	"mpstat",
	"meminfo",
	"buddyinfo",
	"ipcs",
	"interrupts",
	"perf",
	"pump",
}

// NormalizeEngineID 规范化引擎代号，支持别名与 native: 前缀映射
func NormalizeEngineID(id string) string {
	clean := strings.ToLower(strings.TrimSpace(id))
	clean = strings.TrimPrefix(clean, "native:")
	switch clean {
	case "cpu":
		return "mpstat"
	case "irq":
		return "interrupts"
	default:
		return clean
	}
}

// VerifyRegisteredParserCoverage 校验内部 worker 注册的原生引擎均在基准测试范围内，防止未来新增引擎被静默遗漏
func VerifyRegisteredParserCoverage() error {
	registered := worker.ListNativeParsers()
	benchSet := make(map[string]bool, len(BenchmarkEngineIDs))
	for _, id := range BenchmarkEngineIDs {
		benchSet["native:"+id] = true
	}

	for _, p := range registered {
		if !benchSet[p.ID] {
			return fmt.Errorf("registered native parser %s is not covered in BenchmarkEngineIDs", p.ID)
		}
	}
	return nil
}

// BuildBenchmarkRule 为指定引擎构造评测所需的最小图表规则
func BuildBenchmarkRule(engineID string) *model.ChartScriptRule {
	norm := NormalizeEngineID(engineID)
	now := time.Now()

	switch norm {
	case "iostat":
		return &model.ChartScriptRule{
			ID:                   "chart_script_iostat_default",
			Name:                 "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
			FilePattern:          `(?i).*iostat.*\.log$`,
			Interpreter:          "native:iostat",
			ScriptName:           "builtin:iostat",
			DeviceExcludePattern: `^(loop|dm-|ram|sr).*$`,
			Enabled:              true,
			IsBuiltin:            true,
			DefaultVersion:       1,
			CreatedAt:            now,
			UpdatedAt:            now,
		}
	case "sar_dev":
		return &model.ChartScriptRule{
			ID:                   "chart_script_sar_dev_default",
			Name:                 "Linux sar -n DEV 网卡流量多维时序分析 (Go 原生)",
			FilePattern:          `(?i).*(?:sar.*dev|network|nic|net).*\.log$`,
			Interpreter:          "native:sar_dev",
			ScriptName:           "builtin:sar_dev",
			DeviceExcludePattern: `^(lo|docker|veth|cali|br-).*$`,
			Enabled:              true,
			IsBuiltin:            true,
			DefaultVersion:       1,
			CreatedAt:            now,
			UpdatedAt:            now,
		}
	case "buddyinfo":
		return &model.ChartScriptRule{
			ID:             "chart_script_buddyinfo_default",
			Name:           "Linux /proc/buddyinfo 内存碎片化多维时序分析 (Go 原生)",
			FilePattern:    `(?i).*(?:buddyinfo|buddy_info|buddy).*\.log$`,
			Interpreter:    "native:buddyinfo",
			ScriptName:     "builtin:buddyinfo",
			Enabled:        true,
			IsBuiltin:      true,
			DefaultVersion: 1,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	case "vmstat":
		return &model.ChartScriptRule{
			ID:             "chart_script_vmstat_default",
			Name:           "Linux vmstat 系统核心指标多维时序分析 (Go 原生)",
			FilePattern:    `(?i).*(?:vmstat|vm_stat).*\.log$`,
			Interpreter:    "native:vmstat",
			ScriptName:     "builtin:vmstat",
			Enabled:        true,
			IsBuiltin:      true,
			DefaultVersion: 1,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	case "meminfo":
		return &model.ChartScriptRule{
			ID:             "chart_script_meminfo_default",
			Name:           "Linux /proc/meminfo 内存全景多维时序分析 (Go 原生)",
			FilePattern:    `(?i).*(?:meminfo|mem_info|memory).*\.log$`,
			Interpreter:    "native:meminfo",
			ScriptName:     "builtin:meminfo",
			Enabled:        true,
			IsBuiltin:      true,
			DefaultVersion: 1,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	case "ipcs":
		return &model.ChartScriptRule{
			ID:             "chart_script_ipcs_default",
			Name:           "Linux ipcs 进程间通信多维时序分析 (Go 原生)",
			FilePattern:    `(?i).*(?:ipcs|ipc_info|ipc).*\.log$`,
			Interpreter:    "native:ipcs",
			ScriptName:     "builtin:ipcs",
			Enabled:        true,
			IsBuiltin:      true,
			DefaultVersion: 1,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	case "mpstat":
		return &model.ChartScriptRule{
			ID:             "chart_script_mpstat_default",
			Name:           "Linux mpstat CPU 多核多维时序分析 (Go 原生)",
			FilePattern:    `(?i).*(?:mpstat|cpu_stat|cpu).*\.log$`,
			Interpreter:    "native:mpstat",
			ScriptName:     "builtin:mpstat",
			Enabled:        true,
			IsBuiltin:      true,
			DefaultVersion: 1,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	case "interrupts":
		return &model.ChartScriptRule{
			ID:             "chart_script_interrupts_default",
			Name:           "Linux /proc/interrupts 中断性能多维时序分析 (Go 原生)",
			FilePattern:    `(?i).*(?:interrupt|irq).*\.log$`,
			Interpreter:    "native:interrupts",
			ScriptName:     "builtin:interrupts",
			Enabled:        true,
			IsBuiltin:      true,
			DefaultVersion: 1,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	case "perf":
		return &model.ChartScriptRule{
			ID:             "chart_script_perf_default",
			Name:           "Linux perf 采样与调用栈火焰图 (Go 原生)",
			FilePattern:    `(?i).*(?:perf.*\.script|perf.*\.out|perf.*\.txt|\.perf|perf.*\.data|stackcollapse.*|\.folded)$`,
			Interpreter:    "native:perf",
			ScriptName:     "builtin:perf",
			Enabled:        true,
			IsBuiltin:      true,
			DefaultVersion: 1,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	case "pump":
		return &model.ChartScriptRule{
			ID:          "chart_script_pump_default",
			Name:        "PUMP 通用性能打点多维时序分析 (Go 原生)",
			FilePattern: `(?i).*pump.*\.log.*$`,
			Interpreter: "native:pump",
			ScriptName:  "builtin:pump",
			ClusterMappings: []model.FileClusterMapping{
				{
					FilePattern: `(?i).*pump.*\.log.*$`,
					ServiceName: "存储守护服务",
					Clusters: []model.PointClusterGroup{
						{Name: "核心时延", Pattern: `^OSD_.*lat.*`},
						{Name: "网络消息", Pattern: `^XNET_.*`},
						{Name: "常规指标", Pattern: `^COMMON_.*`},
					},
					ExcludePointPattern: `^DEBUG_.*`,
				},
			},
			Enabled:        true,
			IsBuiltin:      true,
			DefaultVersion: 2,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
	default:
		return nil
	}
}
