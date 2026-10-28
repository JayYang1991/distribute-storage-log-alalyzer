package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/console"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/diskutil"
	"dist-log-analyzer/internal/manager"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/web"
	"dist-log-analyzer/internal/worker"
)

var Version = config.FullVersion()

func init() {
	if Version != "" && Version != config.FullVersion() {
		config.Version = Version
	}
}

func main() {
	console.ConfigureLog()
	if len(os.Args) < 2 {
		printHelp()
		os.Exit(1)
	}

	subCmd := os.Args[1]
	switch subCmd {
	case "-h", "--help", "help":
		printHelp()
		return
	case "manager":
		runManager(os.Args[2:])
	case "worker":
		runWorker(os.Args[2:])
	case "agent-client":
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		client := diagnosisclient.Client{ManagerURL: os.Getenv("DIAGNOSIS_MANAGER_URL"), Token: os.Getenv("DIAGNOSIS_RUNTIME_TOKEN"), Model: model.AIConfig{Enabled: true, Provider: os.Getenv("DIAGNOSIS_AI_PROVIDER"), BaseURL: os.Getenv("DIAGNOSIS_AI_BASE_URL"), APIKey: os.Getenv("DIAGNOSIS_AI_API_KEY"), Model: os.Getenv("DIAGNOSIS_AI_MODEL"), TimeoutSec: 7200}}
		if err := client.Run(ctx); err != nil {
			log.Fatal(err)
		}
	case "version", "-v", "--version":
		info := config.GetVersionInfo()
		fmt.Fprintf(console.NewWriter(os.Stdout), "分布式系统日志分析系统 (Distributed System Log Analyzer)\n")
		fmt.Fprintf(console.NewWriter(os.Stdout), "版本: %s\n", info.Version)
		if info.GitCommit != "" {
			fmt.Fprintf(console.NewWriter(os.Stdout), "Git Commit: %s\n", info.GitCommit)
		}
		if info.BuildTime != "" {
			fmt.Fprintf(console.NewWriter(os.Stdout), "构建时间: %s\n", info.BuildTime)
		}
		fmt.Fprintf(console.NewWriter(os.Stdout), "运行时环境: %s (%s)\n", info.GoVersion, info.Platform)
		fmt.Fprintf(console.NewWriter(os.Stdout), "架构特性: 纯静态单一二进制 (CGO_ENABLED=0), 零外部依赖, 原生适配所有通用 RedHat/CentOS 衍生 Linux\n")
	default:
		printHelp()
		os.Exit(1)
	}
}

func printHelp() {
	fmt.Fprintf(console.NewWriter(os.Stdout), `分布式系统日志分析系统 (Distributed System Log Analyzer)

使用方法:
  dist-log-analyzer <子命令> [参数]

可用子命令:
  manager    启动管理组件服务（提供 Web 管理界面、多用户空间隔离、集群调度与一键远程安装）
  worker     启动业务分析计算节点（负责解压、分布式检索与故障诊断）
  agent-client  启动远程诊断专家客户端（使用 DIAGNOSIS_* 环境变量配置）
  version    查看系统版本与构建信息

示例:
  # 启动管理节点
  ./dist-log-analyzer manager --port=8080 --data-dir=/opt/dist-log/data

  # 启动业务节点
  ./dist-log-analyzer worker --port=8081 --manager-url=http://192.168.1.100:8080 --cluster-token=...
`)
}

func runManager(args []string) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := runManagerWithContext(ctx, args); err != nil {
		log.Fatalf("管理组件启动失败: %v", err)
	}
}

func runManagerWithContext(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("manager", flag.ContinueOnError)
	fs.SetOutput(console.NewWriter(os.Stderr))
	port := fs.Int("port", 8080, "管理节点 HTTP 监听端口")
	host := fs.String("host", "0.0.0.0", "监听地址")
	dataDir := fs.String("data-dir", "./data", "数据存储与用户隔离根目录")
	advertiseIP := fs.String("advertise-ip", "", "管理节点对外广播 IP (默认自动探测)")
	token := fs.String("cluster-token", "dist-log-cluster-secret-token", "集群内部通信握手 Token")
	adminUser := fs.String("admin-user", "admin", "初始管理员账号")
	adminPass := fs.String("admin-pass", "admin123", "初始管理员密码")

	// HA 参数
	haMode := fs.String("ha-mode", "standalone", "部署模式: standalone (单节点) | primary (主节点) | backup (备节点)")
	peerURL := fs.String("peer-url", "", "对端 Manager 节点地址 (例如 http://192.168.1.11:8080)")
	vip := fs.String("vip", "", "高可用虚拟 IP (例如 192.168.1.200/24)")
	vipInterface := fs.String("vip-interface", "", "虚拟 IP 绑定网卡 (默认自动探测)")
	gatewayIP := fs.String("gateway-ip", "", "默认网关 IP (用于防脑裂自检，默认自动探测)")

	// 专用物理存储盘挂载参数
	diskDev := fs.String("disk-dev", "", "绑定的物理磁盘设备或唯一标识 (如 UUID=xxxx 或 /dev/sdb)")
	mountPoint := fs.String("mount-point", "", "磁盘专用挂载目录 (如 /data/dist-log-manager)")
	fsType := fs.String("fs-type", "ext4", "文件系统类型 (ext4/xfs)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg := config.DefaultConfig()
	cfg.Role = "manager"
	cfg.Port = *port
	cfg.ListenHost = *host
	cfg.DataDir = *dataDir
	cfg.ClusterToken = *token
	cfg.InitialAdmin.Username = *adminUser
	cfg.InitialAdmin.Password = *adminPass
	cfg.HAMode = *haMode
	cfg.PeerURL = *peerURL
	cfg.VIP = *vip
	cfg.VIPInterface = *vipInterface
	cfg.GatewayIP = *gatewayIP
	cfg.DiskDev = *diskDev
	cfg.MountPoint = *mountPoint
	cfg.FSType = *fsType

	if *advertiseIP != "" {
		cfg.AdvertiseIP = *advertiseIP
	} else {
		cfg.AdvertiseIP = manager.GetOutboundIP()
	}

	// 若配置了独立存储盘与专用挂载点，必须在打开 BoltDB 前确保磁盘安全挂载就绪
	if cfg.DiskDev != "" && cfg.MountPoint != "" {
		log.Printf("[Manager] 检测到配置了专用独立数据盘 %s -> %s，正在执行就绪检查与挂载...", cfg.DiskDev, cfg.MountPoint)
		if err := diskutil.EnsureDiskReadyAndMounted(ctx, cfg.DiskDev, cfg.MountPoint, cfg.FSType, 30*time.Second); err != nil {
			return fmt.Errorf("管理节点专用数据盘挂载未就绪: %w", err)
		}
		// 若用户未自定义子路径（仍为默认相对路径 ./data），自动将数据目录修正至专用挂载盘子目录下
		if cfg.DataDir == "./data" || cfg.DataDir == "data" {
			cfg.DataDir = filepath.Join(cfg.MountPoint, "data")
		}
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		return fmt.Errorf("初始化数据存储引擎失败: %w", err)
	}
	defer st.Close()

	// 启动时自动清理历史时序解析磁盘缓存，保障升级后数据无残留
	worker.CleanAllChartDiskCaches()

	// 若数据库中已有通过 Web 管理页面配置的高可用与网络配置，自动加载并应用 (支持网页配置持久化)
	if savedHACfg, err := st.GetHAConfig(); err == nil && savedHACfg != nil {
		cfg.ApplyHAConfig(*savedHACfg)
	}

	// 保存自身作为管理节点展示
	mgrNode := &model.Node{
		ID:       fmt.Sprintf("manager_%s", cfg.HAMode),
		Name:     fmt.Sprintf("manager-%s", cfg.HAMode),
		IP:       cfg.AdvertiseIP,
		Port:     cfg.Port,
		Role:     "manager",
		Status:   "online",
		Version:  config.DisplayVersion(),
		Resource: model.SystemResource{OS: "linux", Arch: "amd64"},
	}
	_ = st.SaveNode(mgrNode)

	staticFS := web.GetFileSystem()
	server := manager.NewServer(cfg, st, staticFS)

	fmt.Fprintln(console.NewWriter(os.Stdout), "==================================================================")
	fmt.Fprintln(console.NewWriter(os.Stdout), "   分布式系统日志分析系统 (Distributed System Log Analyzer)      ")
	fmt.Fprintln(console.NewWriter(os.Stdout), "==================================================================")
	fmt.Fprintf(console.NewWriter(os.Stdout), " 管理节点 Web 控制台已就绪: http://%s:%d\n", cfg.AdvertiseIP, cfg.Port)
	fmt.Fprintf(console.NewWriter(os.Stdout), " 部署运行模式: %s (HA Mode)\n", cfg.HAMode)
	if cfg.PeerURL != "" {
		fmt.Fprintf(console.NewWriter(os.Stdout), " 对端节点地址: %s\n", cfg.PeerURL)
	}
	if cfg.VIP != "" {
		fmt.Fprintf(console.NewWriter(os.Stdout), " 虚拟高可用 IP: %s\n", cfg.VIP)
	}
	if cfg.DiskDev != "" {
		fmt.Fprintf(console.NewWriter(os.Stdout), " 专用数据磁盘: %s (挂载点: %s, 文件系统: %s)\n", cfg.DiskDev, cfg.MountPoint, cfg.FSType)
	}
	fmt.Fprintf(console.NewWriter(os.Stdout), " 本机数据存储隔离目录: %s\n", cfg.DataDir)
	fmt.Fprintf(console.NewWriter(os.Stdout), " 默认管理员初始账号: %s\n", cfg.InitialAdmin.Username)
	if cfg.InitialAdmin.Password == "admin123" {
		fmt.Fprintln(console.NewWriter(os.Stdout), " ⚠️  [安全警告] 当前使用默认初始密码 admin123，生产环境请立即登录系统修改！")
	}
	fmt.Fprintln(console.NewWriter(os.Stdout), "==================================================================")

	return server.Start(ctx)
}

func runWorker(args []string) {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := runWorkerWithContext(ctx, args); err != nil {
		log.Fatalf("业务组件启动失败: %v", err)
	}
}

func runWorkerWithContext(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	fs.SetOutput(console.NewWriter(os.Stderr))
	port := fs.Int("port", 8081, "业务节点 HTTP 监听端口")
	host := fs.String("host", "0.0.0.0", "监听地址")
	managerURL := fs.String("manager-url", "http://127.0.0.1:8080", "管理节点访问 URL")
	token := fs.String("cluster-token", "dist-log-cluster-secret-token", "集群内部通信握手 Token")
	nodeName := fs.String("node-name", "", "节点名称 (默认主机名)")
	advertiseIP := fs.String("advertise-ip", "", "业务节点对外 IP (默认自动探测)")
	dataDir := fs.String("data-dir", "./worker_data", "工作数据目录")
	diskDev := fs.String("disk-dev", "", "绑定的物理磁盘设备或唯一标识 (如 UUID=xxxx 或 /dev/sdb)")
	mountPoint := fs.String("mount-point", "", "磁盘专用挂载目录 (如 /data/dist-log-storage/disk-sdb)")
	fsType := fs.String("fs-type", "ext4", "文件系统类型 (ext4/xfs)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg := config.DefaultConfig()
	cfg.Role = "worker"
	cfg.Port = *port
	cfg.ListenHost = *host
	cfg.ManagerURL = *managerURL
	cfg.ClusterToken = *token
	cfg.DataDir = *dataDir
	cfg.DiskDev = *diskDev
	cfg.MountPoint = *mountPoint
	cfg.FSType = *fsType

	if *advertiseIP != "" {
		cfg.AdvertiseIP = *advertiseIP
	} else {
		cfg.AdvertiseIP = manager.GetOutboundIP()
	}

	if *nodeName != "" {
		cfg.NodeName = *nodeName
	}

	agent := worker.NewAgent(cfg)

	fmt.Fprintln(console.NewWriter(os.Stdout), "==================================================================")
	fmt.Fprintln(console.NewWriter(os.Stdout), "   分布式系统日志分析系统 - 业务组件 Worker                      ")
	fmt.Fprintln(console.NewWriter(os.Stdout), "==================================================================")
	fmt.Fprintf(console.NewWriter(os.Stdout), " 业务组件运行端口: %d\n", cfg.Port)
	fmt.Fprintf(console.NewWriter(os.Stdout), " 目标管理节点 URL: %s\n", cfg.ManagerURL)
	fmt.Fprintln(console.NewWriter(os.Stdout), "==================================================================")

	return agent.Start(ctx)
}
