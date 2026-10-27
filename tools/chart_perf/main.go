package main

import (
	"dist-log-analyzer/internal/console"
	"flag"
	"fmt"
	"os"
	"time"
)

func main() {
	flag.CommandLine.SetOutput(console.NewWriter(os.Stderr))
	browserAddress := flag.String("serve-browser", "", "Serve isolated production UI benchmark on loopback (use private TMPDIR)")
	// 内部工作子进程标识
	internalWorkerEngine := flag.String("internal-worker-engine", "", "Internal worker flag: engine to execute in child process")
	internalWorkerFile := flag.String("internal-worker-file", "", "Internal worker flag: path of log file to parse")
	internalWorkerManifest := flag.String("internal-worker-manifest", "", "Internal worker flag: path of manifest file to validate")
	internalWorkerCpuProf := flag.String("internal-worker-cpuprof", "", "Internal worker flag: path to save CPU pprof")
	internalWorkerMemProf := flag.String("internal-worker-memprof", "", "Internal worker flag: path to save heap/memory pprof")
	internalTestMode := flag.String("internal-test-mode", "", "Internal test helper mode: sleep | oom | invalid_json")

	// 外部主控 Supervisor 参数
	engineFlag := flag.String("engine", "", "Filter specific engine (e.g. iostat, mpstat, pump, perf). Empty runs all 10.")
	sizeMiBFlag := flag.Int("size-mib", 512, "Size of generated test dataset in MiB (default 512, strict mode rejects < 512)")
	memBudgetMBFlag := flag.Int("mem-budget-mb", 2048, "Memory budget in MB per engine child process (default 2048 = 2GB)")
	timeoutSecFlag := flag.Int("timeout-sec", 30, "Timeout deadline in seconds per engine parse (default 30)")
	reportPathFlag := flag.String("report", "/tmp/chart-perf-baseline.json", "Path to output machine-readable baseline JSON report")
	enforceFlag := flag.Bool("enforce", false, "Exit nonzero if any engine fails against 1.0s SLO, timeout, safety budget or invalid")
	smokeFlag := flag.Bool("smoke", false, "Allow smoke test sizes < 512MiB for quick harness verification")
	perfVariantFlag := flag.String("perf-variant", "folded", "Perf fixture format: folded or script")
	profileEngineFlag := flag.String("profile-engine", "", "Engine ID to collect CPU and heap profiles into /tmp (or 'all')")

	flag.Parse()
	if *browserAddress != "" {
		if err := serveBrowserBenchmark(*browserAddress); err != nil {
			fmt.Fprintln(console.NewWriter(os.Stderr), err)
			os.Exit(1)
		}
		return
	}

	// 内部测试辅助模式
	if *internalTestMode != "" {
		switch *internalTestMode {
		case "sleep":
			time.Sleep(10 * time.Second)
			os.Exit(0)
		case "oom":
			var leak [][]byte
			for {
				leak = append(leak, make([]byte, 10*1024*1024))
				time.Sleep(5 * time.Millisecond)
			}
		case "invalid_json":
			fmt.Println("this is not valid json {")
			os.Exit(0)
		default:
			fmt.Fprintf(console.NewWriter(os.Stderr), "unknown internal-test-mode: %s\n", *internalTestMode)
			os.Exit(2)
		}
		return
	}

	// 内部子进程调度
	if *internalWorkerEngine != "" {
		if *internalWorkerFile == "" {
			fmt.Fprintf(console.NewWriter(os.Stderr), "error: --internal-worker-file is required\n")
			os.Exit(2)
		}
		if err := RunWorkerInChildProcess(*internalWorkerEngine, *internalWorkerFile, *internalWorkerManifest, *internalWorkerCpuProf, *internalWorkerMemProf); err != nil {
			fmt.Fprintf(console.NewWriter(os.Stderr), "worker error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// 外部参数安全校验
	if *enforceFlag && *smokeFlag {
		fmt.Fprintf(console.NewWriter(os.Stderr), "error: --enforce cannot be combined with --smoke: smoke runs must never report 512MiB SLO pass\n")
		os.Exit(2)
	}
	if *sizeMiBFlag <= 0 || *sizeMiBFlag > 16384 {
		fmt.Fprintf(console.NewWriter(os.Stderr), "error: --size-mib must be between 1 and 16384\n")
		os.Exit(2)
	}
	if *memBudgetMBFlag <= 0 {
		fmt.Fprintf(console.NewWriter(os.Stderr), "error: --mem-budget-mb must be positive\n")
		os.Exit(2)
	}
	if *timeoutSecFlag <= 0 {
		fmt.Fprintf(console.NewWriter(os.Stderr), "error: --timeout-sec must be positive\n")
		os.Exit(2)
	}
	if *perfVariantFlag != "folded" && *perfVariantFlag != "script" {
		fmt.Fprintf(console.NewWriter(os.Stderr), "error: --perf-variant must be 'folded' or 'script'\n")
		os.Exit(2)
	}

	// 外部 Supervisor 主调度
	_, err := RunHarness(
		*engineFlag,
		*sizeMiBFlag,
		*memBudgetMBFlag,
		*timeoutSecFlag,
		*perfVariantFlag,
		*profileEngineFlag,
		*reportPathFlag,
		*enforceFlag,
		*smokeFlag,
	)

	if err != nil {
		fmt.Fprintf(console.NewWriter(os.Stderr), "\n❌ 运行终止: %v\n", err)
		os.Exit(1)
	}
}
