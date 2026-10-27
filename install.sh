#!/usr/bin/env bash

# Timestamp human messages only; keep captured values and generated files raw.
log_message() {
    local console_message console_line
    console_message=$(builtin echo "$@")
    while IFS= read -r console_line; do
        builtin printf '[%s] %s\n' "$(date -u '+%Y-%m-%dT%H:%M:%SZ')" "$console_line"
    done <<< "$console_message"
}
# ==============================================================================
# 分布式系统日志分析系统 (Distributed System Log Analyzer)
# 一键安装脚本 (原生适配所有 RedHat / CentOS 衍生 Linux 及主流发行版，零额外依赖)
# ==============================================================================

set -e

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
CURRENT_DIR="$(pwd)"

# 默认配置参数
ROLE="manager"
PORT=8080
INSTALL_DIR="/opt/dist-log-analyzer"
DATA_DIR=""
MANAGER_URL="http://127.0.0.1:8080"
CLUSTER_TOKEN="dist-log-cluster-secret-token"
NODE_NAME=""
AUTO_START=true
HA_MODE="standalone"
PEER_URL=""
VIP=""
VIP_INTERFACE=""
FS_TYPE="ext4"

# 解析命令行参数
while [[ $# -gt 0 ]]; do
    case "$1" in
        --role=*|--component=*)
            ROLE="${1#*=}"
            ;;
        --port=*)
            PORT="${1#*=}"
            ;;
        --install-dir=*)
            INSTALL_DIR="${1#*=}"
            ;;
        --data-dir=*)
            DATA_DIR="${1#*=}"
            ;;
        --ha-mode=*)
            HA_MODE="${1#*=}"
            ;;
        --peer-url=*)
            PEER_URL="${1#*=}"
            ;;
        --vip=*)
            VIP="${1#*=}"
            ;;
        --vip-interface=*)
            VIP_INTERFACE="${1#*=}"
            ;;
        --gateway-ip=*)
            GATEWAY_IP="${1#*=}"
            ;;
        --manager-url=*|--manager=*)
            MANAGER_URL="${1#*=}"
            ;;
        --cluster-token=*)
            CLUSTER_TOKEN="${1#*=}"
            ;;
        --node-name=*)
            NODE_NAME="${1#*=}"
            ;;
        --disk=*|--disks=*)
            DISK_DEVICE="${1#*=}"
            ;;
        --fstype=*)
            FS_TYPE="${1#*=}"
            ;;
        --format)
            FORMAT_DISK=true
            ;;
        --no-start)
            AUTO_START=false
            ;;
        -y|--yes)
            # 无需确认
            ;;
        -h|--help)
            log_message "分布式系统日志分析系统 一键安装程序"
            log_message "使用方法: $0 [选项]"
            log_message ""
            log_message "安装时核心选项:"
            log_message "  --role=manager|worker      安装角色: manager(管理组件, 默认) 或 worker(业务组件)"
            log_message "  --port=<端口>              监听端口 (manager 默认 8080, worker 默认 8081)"
            log_message "  --install-dir=<目录>       程序安装目标路径 (默认: /opt/dist-log-analyzer)"
            log_message "  --data-dir=<目录>          数据存储与隔离根目录 (默认: <安装路径>/data)"
            log_message "  --manager-url=<URL>        连接的管理节点地址 (仅 worker 角色需要，支持主备多地址)"
            log_message "  --cluster-token=<Token>    集群通信安全凭据"
            log_message "  --node-name=<名称>         节点显示名称 (默认: 本机主机名)"
            log_message "  --no-start                 安装完成后不立即启动服务"
            log_message ""
            log_message "存储盘选项 (Worker 角色强制要求，Manager 角色推荐可选):"
            log_message "  --disk=<设备路径>          指定存放数据的物理硬盘 (例如: /dev/sdb，worker 支持逗号分隔多盘)"
            log_message "  --fstype=ext4|xfs          硬盘文件系统格式 (默认: ext4)"
            log_message "  --format                   自动格式化该指定硬盘并由程序后台安全守护挂载 (无需静态配置挂载表)"
            log_message ""
            log_message "💡 提示: 高可用 HA 架构、对端节点同步、网关防脑裂自检 (--gateway-ip)、虚拟 IP (VIP) 等高级参数，"
            log_message "         均已全部移至 Web 管理控制台进行图形化配置并支持在线热生效，无需在安装时复杂指定！"
            exit 0
            ;;
        *)
            # 支持直接传 role，如 ./install.sh manager 或 ./install.sh worker
            if [ "$1" == "manager" ] || [ "$1" == "worker" ]; then
                ROLE="$1"
            else
                log_message "[WARN] 未知参数: $1"
            fi
            ;;
    esac
    shift
done

# 智能继承已有 systemd 服务中持久化的配置 (防止重新执行 install.sh 导致数据目录漂移)
if [ -f "/etc/systemd/system/dist-log-$ROLE.service" ]; then
    SVC_FILE="/etc/systemd/system/dist-log-$ROLE.service"
    if [ -z "$DATA_DIR" ]; then
        EXISTING_DATA_DIR=$(grep -oE -- '--data-dir=[^ ]+' "$SVC_FILE" 2>/dev/null | cut -d= -f2 || true)
        if [ -n "$EXISTING_DATA_DIR" ]; then
            DATA_DIR="$EXISTING_DATA_DIR"
            log_message "  ✔ [智能继承] 从已有系统服务中检测到数据目录配置: $DATA_DIR"
        fi
    fi
    if [ -z "$DISK_DEVICE" ]; then
        EXISTING_DISK=$(grep -oE -- '--disk-dev=[^ ]+' "$SVC_FILE" 2>/dev/null | cut -d= -f2 || true)
        if [ -n "$EXISTING_DISK" ]; then
            DISK_DEVICE="$EXISTING_DISK"
            log_message "  ✔ [智能继承] 从已有系统服务中检测到数据磁盘配置: $DISK_DEVICE"
        fi
    fi
fi

if [ -z "$DATA_DIR" ]; then
    DATA_DIR="$INSTALL_DIR/data"
fi

if [ "$ROLE" == "worker" ] && [ "$PORT" -eq 8080 ]; then
    PORT=8081
fi

IS_ROOT=false
if [ "$(id -u)" -eq 0 ]; then
    IS_ROOT=true
fi

# 如果不是 root 用户且默认安装在 /opt，降级到当前用户主目录下
if [ "$IS_ROOT" = false ] && [[ "$INSTALL_DIR" == "/opt"* ]]; then
    INSTALL_DIR="$HOME/.dist-log-analyzer"
    DATA_DIR="$INSTALL_DIR/data"
    log_message "[INFO] 当前为非 root 用户，自动调整安装目录至: $INSTALL_DIR"
fi

# 初始化安装日志记录 (采用当前有效 UID 区分，避免多用户与 sudo 切换时触发 Linux 内核 fs.protected_regular 机制拦截)
CURRENT_UID="$(id -u 2>/dev/null || echo 0)"
INSTALL_LOG="/tmp/dist-log-install-${CURRENT_UID}.log"

# 如果为 root 且历史遗留了该文件，先尝试清理保证属主干净
if [ "$IS_ROOT" = true ] && [ -f "$INSTALL_LOG" ]; then
    rm -f "$INSTALL_LOG" 2>/dev/null || true
fi

# 检查日志文件是否可创建写入，若不可写则优雅回退
if ! touch "$INSTALL_LOG" 2>/dev/null; then
    INSTALL_LOG="${INSTALL_DIR}/install.log"
    mkdir -p "$(dirname "$INSTALL_LOG")" 2>/dev/null || true
    if ! touch "$INSTALL_LOG" 2>/dev/null; then
        INSTALL_LOG="./dist-log-install.log"
    fi
fi

# 尝试维护通用软链接便于日常排查
if [ "$IS_ROOT" = true ]; then
    rm -f /tmp/dist-log-install.log 2>/dev/null || true
fi
ln -sf "$INSTALL_LOG" /tmp/dist-log-install.log 2>/dev/null || true

{
    log_message "=================================================================="
    log_message "  分布式系统日志分析系统 安装部署详细日志"
    log_message "  启动时间: $(date '+%Y-%m-%d %H:%M:%S')"
    log_message "  执行用户: $(whoami) (UID: $(id -u))"
    log_message "  主机名称: $(hostname 2>/dev/null || echo 'unknown')"
    log_message "  操作系统: $(uname -srm 2>/dev/null || echo 'unknown')"
    log_message "  脚本路径: $0"
    log_message "  执行目录: $CURRENT_DIR"
    log_message "  配置参数: ROLE=$ROLE PORT=$PORT INSTALL_DIR=$INSTALL_DIR DATA_DIR=$DATA_DIR AUTO_START=$AUTO_START"
    log_message "=================================================================="
} >> "$INSTALL_LOG"

# 备份原生文件描述符，确保退出时安全 flush 管道
exec 3>&1 4>&2
exec > >(tee -a "$INSTALL_LOG") 2>&1

# 退出捕获机制 (统一处理 set -e 异常退出与显式 exit 1)
on_install_exit() {
    local exit_code=$?
    # 还原文件描述符，断开管道并等待 tee 完全写入落盘
    exec 1>&3 2>&4 2>/dev/null || true
    wait 2>/dev/null || true

    if [ "$exit_code" -ne 0 ]; then
        log_message ""
        log_message "❌ [安装终止] 脚本执行未完成即退出 (退出码: $exit_code)！"
        log_message "  ▶ 完整安装诊断日志已保存于: $INSTALL_LOG"
        if [ -d "$INSTALL_DIR/logs" ]; then
            cp -f "$INSTALL_LOG" "$INSTALL_DIR/logs/install.log" 2>/dev/null || true
            log_message "  ▶ 诊断日志已同步至: $INSTALL_DIR/logs/install.log"
        fi
        log_message "  ▶ 退出前最近 25 行执行日志如下:"
        log_message "------------------------------------------------------------------"
        tail -n 25 "$INSTALL_LOG" 2>/dev/null || true
        log_message "------------------------------------------------------------------"
    fi
}
trap 'on_install_exit' EXIT

log_message "=================================================================="
log_message "    分布式系统日志分析系统 (Distributed System Log Analyzer)     "
log_message "    一键快速安装部署程序                                          "
log_message "=================================================================="
log_message "  ▶ 安装组件角色: $ROLE"
log_message "  ▶ 程序安装路径: $INSTALL_DIR"
log_message "  ▶ 数据存储路径: $DATA_DIR"
log_message "  ▶ 服务监听端口: $PORT"
log_message "  ▶ 安装过程日志: $INSTALL_LOG"
log_message "=================================================================="

# 1. 查找二进制程序
SRC_BIN=""
if [ -f "$SCRIPT_DIR/bin/dist-log-analyzer" ]; then
    SRC_BIN="$SCRIPT_DIR/bin/dist-log-analyzer"
elif [ -f "$SCRIPT_DIR/dist-log-analyzer" ]; then
    SRC_BIN="$SCRIPT_DIR/dist-log-analyzer"
elif [ -f "$CURRENT_DIR/bin/dist-log-analyzer" ]; then
    SRC_BIN="$CURRENT_DIR/bin/dist-log-analyzer"
else
    log_message "[ERROR] 未找到 dist-log-analyzer 可执行二进制，请确保安装包完整！"
    exit 1
fi

# 2. 物理磁盘解析与系统盘安全防呆检查 (Worker 强制，Manager 可选支持)
DISK_LIST=()
if [ -n "$DISK_DEVICE" ]; then
    IFS=',' read -r -a RAW_DISKS <<< "$DISK_DEVICE"
    for d in "${RAW_DISKS[@]}"; do
        clean_d=$(echo "$d" | xargs)
        if [ -n "$clean_d" ]; then
            DISK_LIST+=("$clean_d")
        fi
    done
fi

if [ "$ROLE" == "worker" ]; then
    if [ ${#DISK_LIST[@]} -eq 0 ]; then
        log_message "=================================================================="
        log_message "  ❌ [安全策略拦截] 严禁使用系统盘存放日志！"
        log_message "=================================================================="
        log_message "  架构安全规范: 业务 Worker 计算节点必须使用独立的物理数据盘，"
        log_message "  严禁将分析日志、解压文件与系统根分区混合存放以防写满宕机。"
        log_message ""
        log_message "  请通过 --disk 参数指定至少一块独立物理硬盘，支持单盘或多盘:"
        log_message "    单盘示例: sudo ./install.sh --role=worker --disk=/dev/sdb --format"
        log_message "    多盘示例: sudo ./install.sh --role=worker --disk=/dev/sdb,/dev/sdc --format"
        log_message "=================================================================="
        exit 1
    fi
elif [ "$ROLE" == "manager" ]; then
    if [ ${#DISK_LIST[@]} -gt 1 ]; then
        log_message "[WARN] Manager 节点当前使用首块指定的存储盘: ${DISK_LIST[0]}"
        DISK_LIST=("${DISK_LIST[0]}")
    fi
fi

# 逐一执行系统盘防呆检测 (无论是 Worker 还是 Manager，只要选了磁盘就绝不能包含系统盘)
if [ ${#DISK_LIST[@]} -gt 0 ]; then
    for d in "${DISK_LIST[@]}"; do
        if command -v lsblk >/dev/null 2>&1; then
            for mp in $(lsblk -n -o MOUNTPOINT "$d" 2>/dev/null); do
                if [ "$mp" == "/" ] || [ "$mp" == "/boot" ] || [[ "$mp" == "/boot/"* ]] || [ "$mp" == "/home" ] || [ "$mp" == "/usr" ] || [ "$mp" == "/var" ] || [[ "$mp" == *swap* ]] || [[ "$mp" == *SWAP* ]]; then
                    log_message "=================================================================="
                    log_message "  🚫 [安全防呆拦截] 严禁使用系统关键磁盘！"
                    log_message "=================================================================="
                    log_message "  检测到目标设备 $d 关联系统关键分区 ($mp)！"
                    log_message "  为保证操作系统稳定与数据安全，严禁使用系统盘作为数据存储盘。"
                    log_message "  请选择未被操作系统占用的独立物理数据盘 (如 /dev/sdb)。"
                    log_message "=================================================================="
                    exit 1
                fi
            done
        fi
    done
fi

# 3. 停止可能运行的旧服务
log_message "[1/4] 检查并停止可能运行的旧版本服务..."
pkill -f "$INSTALL_DIR/bin/dist-log-analyzer $ROLE" 2>/dev/null || true

# 4. 创建目录结构并部署文件
log_message "[2/4] 部署文件到目标目录: $INSTALL_DIR..."
mkdir -p "$INSTALL_DIR/bin" "$INSTALL_DIR/conf" "$INSTALL_DIR/logs" "$INSTALL_DIR/run"

cp -f "$SRC_BIN" "$INSTALL_DIR/bin/dist-log-analyzer"
chmod +x "$INSTALL_DIR/bin/dist-log-analyzer"

mkdir -p "$INSTALL_DIR/scripts"
if [ -f "$SCRIPT_DIR/scripts/service.sh" ]; then
    cp -f "$SCRIPT_DIR/scripts/service.sh" "$INSTALL_DIR/service.sh"
    cp -f "$SCRIPT_DIR/scripts/service.sh" "$INSTALL_DIR/scripts/service.sh"
    chmod +x "$INSTALL_DIR/service.sh" "$INSTALL_DIR/scripts/service.sh"
elif [ -f "$SCRIPT_DIR/service.sh" ]; then
    cp -f "$SCRIPT_DIR/service.sh" "$INSTALL_DIR/service.sh"
    cp -f "$SCRIPT_DIR/service.sh" "$INSTALL_DIR/scripts/service.sh"
    chmod +x "$INSTALL_DIR/service.sh" "$INSTALL_DIR/scripts/service.sh"
fi

if [ -f "$SCRIPT_DIR/scripts/uninstall.sh" ]; then
    cp -f "$SCRIPT_DIR/scripts/uninstall.sh" "$INSTALL_DIR/uninstall.sh"
    cp -f "$SCRIPT_DIR/scripts/uninstall.sh" "$INSTALL_DIR/scripts/uninstall.sh"
    chmod +x "$INSTALL_DIR/uninstall.sh" "$INSTALL_DIR/scripts/uninstall.sh"
    cp -f "$SCRIPT_DIR/uninstall.sh" "$INSTALL_DIR/uninstall.sh"
fi

for script_name in backup.sh restore.sh upgrade.sh rollback.sh; do
    if [ -f "$SCRIPT_DIR/scripts/$script_name" ]; then
        cp -f "$SCRIPT_DIR/scripts/$script_name" "$INSTALL_DIR/scripts/$script_name"
        chmod +x "$INSTALL_DIR/scripts/$script_name"
    elif [ -f "$SCRIPT_DIR/$script_name" ]; then
        cp -f "$SCRIPT_DIR/$script_name" "$INSTALL_DIR/scripts/$script_name"
        chmod +x "$INSTALL_DIR/scripts/$script_name"
    fi
done

# 5. 配置系统日志自动轮转与压缩 (Logrotate)
if [ "$IS_ROOT" = true ] && [ -d "/etc/logrotate.d" ]; then
    cat > "/etc/logrotate.d/dist-log-analyzer" <<EOF
$INSTALL_DIR/logs/*.log {
    daily
    missingok
    rotate 14
    compress
    delaycompress
    notifempty
    copytruncate
    size 100M
}
EOF
    chmod 644 "/etc/logrotate.d/dist-log-analyzer" 2>/dev/null || true
    log_message "  ✔ [日志治理] 已注册系统级日志轮转策略 (/etc/logrotate.d/dist-log-analyzer: 每日/超100MB轮转, 保留14份并压缩)"
fi

# 6. 获取本机 IP
LOCAL_IP="127.0.0.1"
if command -v hostname >/dev/null 2>&1; then
    IP_CANDIDATE=$(hostname -I 2>/dev/null | awk '{print $1}')
    if [ -n "$IP_CANDIDATE" ]; then
        LOCAL_IP="$IP_CANDIDATE"
    fi
fi

# 6. 配置并启动服务 (多盘多进程支持)
SYSTEMD_ENABLED=false
if [ "$IS_ROOT" = true ] && command -v systemctl >/dev/null 2>&1 && [ -d "/etc/systemd/system" ] && [ -d "/run/systemd/system" ]; then
    SYSTEMD_ENABLED=true
fi

INSTALLED_INSTANCES=()

if [ "$ROLE" == "manager" ]; then
    log_message "[3/4] 注册 Manager Systemd 守护服务..."

    MGR_DISK_ARGS=""
    if [ ${#DISK_LIST[@]} -gt 0 ]; then
        mgr_disk="${DISK_LIST[0]}"
        mgr_mount="/data/dist-log-manager"
        log_message "  ▶ 正在为 Manager 配置专用物理存储盘: $mgr_disk (专用挂载点: $mgr_mount)"

        if [ "$IS_ROOT" = true ]; then
            mkdir -p "$mgr_mount"

            current_fs="$FS_TYPE"
            if [ -z "$current_fs" ]; then
                current_fs=$(blkid -s TYPE -o value "$mgr_disk" 2>/dev/null || true)
            fi
            if [ -z "$current_fs" ]; then
                current_fs="ext4"
            fi

            if [ "$FORMAT_DISK" = true ]; then
                log_message "     ⚡ 正在执行 Manager 专用数据盘格式化与旧签名清理 ($current_fs: $mgr_disk)..."
                fuser -km "$mgr_disk" >/dev/null 2>&1 || true
                umount -f "$mgr_disk"* >/dev/null 2>&1 || true
                wipefs -a -f "$mgr_disk" >/dev/null 2>&1 || true
                mgr_format_ok=false
                if [ "$current_fs" == "xfs" ]; then
                    if mkfs.xfs -f -b size=4096 "$mgr_disk"; then
                        mgr_format_ok=true
                    elif mkfs.xfs -f "$mgr_disk"; then
                        mgr_format_ok=true
                    fi
                else
                    if mkfs.ext4 -F -O 64bit "$mgr_disk"; then
                        mgr_format_ok=true
                    elif mkfs.ext4 -F "$mgr_disk"; then
                        mgr_format_ok=true
                    fi
                fi

                if [ "$mgr_format_ok" != true ]; then
                    log_message "     ❌ [严重错误] Manager 专用磁盘 $mgr_disk 格式化失败！"
                    exit 1
                fi
            fi

            # 探测物理磁盘持久化 UUID，优先使用 UUID= 绑定以规避盘符漂移风险
            mgr_disk_uuid=$(blkid -s UUID -o value "$mgr_disk" 2>/dev/null || true)
            mgr_bound_dev="$mgr_disk"
            [ -n "$mgr_disk_uuid" ] && mgr_bound_dev="UUID=$mgr_disk_uuid"

            # 前置挂载验证
            log_message "     ⚡ 正在验证 Manager 专用存储盘挂载可用性 ($mgr_bound_dev -> $mgr_mount)..."
            mgr_mount_opts="defaults,noatime"
            [ "$current_fs" == "xfs" ] && mgr_mount_opts="defaults,noatime,allocsize=64M"
            if ! mountpoint -q "$mgr_mount"; then
                if mount -o "$mgr_mount_opts" "$mgr_disk" "$mgr_mount" 2>/dev/null || mount "$mgr_disk" "$mgr_mount" 2>/dev/null; then
                    log_message "     ✔ [挂载验证通过] Manager 磁盘 $mgr_disk 已成功挂载至专用目录 $mgr_mount"
                else
                    log_message "     ⚠️ [警告] 磁盘 $mgr_disk 暂无法直接挂载至 $mgr_mount，Manager 将在启动时尝试挂载"
                fi
            else
                log_message "     ✔ [挂载点已就绪] 专用目录 $mgr_mount 当前已处于挂载状态"
            fi
            log_message "     ✔ 磁盘绑定标识: $mgr_bound_dev (挂载点: $mgr_mount, 由 Manager 守护进程在启动时安全动态挂载)"
        else
            mgr_bound_dev="$mgr_disk"
        fi

        MGR_DISK_ARGS="--disk-dev=$mgr_bound_dev --mount-point=$mgr_mount --fs-type=$current_fs"
        DATA_DIR="$mgr_mount/data"
    fi

    mkdir -p "$DATA_DIR"
    if [ -f "$DATA_DIR/analyzer.db" ]; then
        mkdir -p "$INSTALL_DIR/backups"
        cp -f "$DATA_DIR/analyzer.db" "$INSTALL_DIR/backups/analyzer_db_pre_install_$(date +%Y%m%d_%H%M%S).db" 2>/dev/null || true
    fi
    MGR_HA_ARGS="--ha-mode=$HA_MODE"
    if [ -n "$PEER_URL" ]; then MGR_HA_ARGS="$MGR_HA_ARGS --peer-url=$PEER_URL"; fi
    if [ -n "$VIP" ]; then MGR_HA_ARGS="$MGR_HA_ARGS --vip=$VIP"; fi
    if [ -n "$VIP_INTERFACE" ]; then MGR_HA_ARGS="$MGR_HA_ARGS --vip-interface=$VIP_INTERFACE"; fi
    if [ -n "$GATEWAY_IP" ]; then MGR_HA_ARGS="$MGR_HA_ARGS --gateway-ip=$GATEWAY_IP"; fi
    EXEC_CMD="$INSTALL_DIR/bin/dist-log-analyzer manager --port=$PORT --data-dir=$DATA_DIR --advertise-ip=$LOCAL_IP --cluster-token=$CLUSTER_TOKEN $MGR_HA_ARGS $MGR_DISK_ARGS"

    if [ "$SYSTEMD_ENABLED" = true ]; then
        SERVICE_NAME="dist-log-manager.service"
        cat > "/etc/systemd/system/$SERVICE_NAME" <<EOF
[Unit]
Description=Distributed Storage Log Analyzer (manager)
After=network.target network-online.target
Wants=network-online.target
StartLimitIntervalSec=60s
StartLimitBurst=10

[Service]
Type=simple
User=root
WorkingDirectory=$INSTALL_DIR
ExecStart=$EXEC_CMD
Restart=always
RestartSec=3s
LimitNOFILE=65536
TimeoutStopSec=15s
KillMode=mixed

[Install]
WantedBy=multi-user.target
EOF
        systemctl daemon-reload
        if systemctl enable "$SERVICE_NAME" >/dev/null 2>&1; then
            log_message "  ✔ [开机自启已配置] 已成功将 $SERVICE_NAME 注册为开机自动拉起服务 (systemctl enable)"
        else
            log_message "  ⚠️ [警告] 设置开机自启失败，请手动执行: systemctl enable $SERVICE_NAME"
        fi
        if [ "$AUTO_START" = true ]; then
            log_message "[4/4] 启动 Manager 服务并验证健康状态..."
            systemctl restart "$SERVICE_NAME"
            sleep 1
            if systemctl is-active --quiet "$SERVICE_NAME"; then
                log_message "  ✔ [健康自检通过] Systemd 服务 $SERVICE_NAME 处于 active 运行状态，故障 3 秒自动拉起 (Restart=always) 已生效！"
                systemctl status "$SERVICE_NAME" --no-pager | head -n 12
            else
                log_message "  ❌ [健康自检失败] Systemd 服务 $SERVICE_NAME 未处于 active 运行状态！"
                log_message "  ▶ 诊断信息 (systemctl status):"
                systemctl status "$SERVICE_NAME" --no-pager || true
                log_message "  ▶ 最近服务日志 (journalctl -u $SERVICE_NAME -n 50 --no-pager):"
                journalctl -u "$SERVICE_NAME" -n 50 --no-pager || true
                exit 1
            fi
        fi
    else
        if [ "$AUTO_START" = true ]; then
            log_message "[4/4] 启动 Manager 进程..."
            nohup $EXEC_CMD </dev/null >> "$INSTALL_DIR/logs/manager.log" 2>&1 &
            echo $! > "$INSTALL_DIR/run/manager.pid"
        fi
    fi
    INSTALLED_INSTANCES+=("Manager: http://$LOCAL_IP:$PORT")

else
    # Worker 角色：为每块物理硬盘启动独立的 Worker 进程实例 (多进程隔离架构)
    log_message "[3/4] 为选定的 ${#DISK_LIST[@]} 块物理存储盘配置专属 Worker 独立进程与挂载点..."
    BASE_STORAGE_MOUNT="/data/dist-log-storage"

    for idx in "${!DISK_LIST[@]}"; do
        disk_dev="${DISK_LIST[$idx]}"
        disk_name=$(basename "$disk_dev")
        inst_port=$((PORT + idx))
        inst_name="${NODE_NAME:-$(hostname)}-$disk_name"
        inst_mount="$BASE_STORAGE_MOUNT/disk-$disk_name"
        inst_data_dir="$inst_mount/data"

        log_message "  --------------------------------------------------"
        log_message "  ▶ 正在配置第 $((idx + 1))/${#DISK_LIST[@]} 块磁盘: $disk_dev"
        log_message "     实例名称: $inst_name"
        log_message "     服务端口: $inst_port"
        log_message "     专用挂载点: $inst_mount"

        # 检查是否格式化与挂载
        if [ "$IS_ROOT" = true ]; then
            mkdir -p "$inst_mount"

            # 智能探测或兜底文件系统类型 (优先使用命令行参数，未指定时探测 blkid，兜底 ext4)
            current_fs="$FS_TYPE"
            if [ -z "$current_fs" ]; then
                current_fs=$(blkid -s TYPE -o value "$disk_dev" 2>/dev/null || true)
            fi
            if [ -z "$current_fs" ]; then
                current_fs="ext4"
            fi

            if [ "$FORMAT_DISK" = true ]; then
                log_message "     ⚡ 正在执行大容量磁盘专业格式化与旧签名清理 ($current_fs: $disk_dev)..."
                # 释放可能占用该设备的残留进程与挂载
                fuser -km "$disk_dev" >/dev/null 2>&1 || true
                umount -f "$disk_dev"* >/dev/null 2>&1 || true
                wipefs -a -f "$disk_dev" >/dev/null 2>&1 || true

                format_ok=false
                if [ "$current_fs" == "xfs" ]; then
                    if mkfs.xfs -f -b size=4096 "$disk_dev"; then
                        format_ok=true
                    elif mkfs.xfs -f "$disk_dev"; then
                        format_ok=true
                    fi
                else
                    if mkfs.ext4 -F -O 64bit "$disk_dev"; then
                        format_ok=true
                    elif mkfs.ext4 -F "$disk_dev"; then
                        format_ok=true
                    fi
                fi

                if [ "$format_ok" != true ]; then
                    log_message "     ❌ [严重错误] 磁盘 $disk_dev 格式化为 $current_fs 失败！可能设备被占用、存在坏道或处于只读状态"
                    exit 1
                fi
            fi

            # 探测物理磁盘持久化 UUID，优先使用 UUID= 绑定以规避盘符漂移风险
            disk_uuid=$(blkid -s UUID -o value "$disk_dev" 2>/dev/null || true)
            bound_dev="$disk_dev"
            [ -n "$disk_uuid" ] && bound_dev="UUID=$disk_uuid"

            # 执行前置挂载验证测试，确保物理设备可正常挂载到 inst_mount
            log_message "     ⚡ 正在验证目标磁盘挂载可用性 ($bound_dev -> $inst_mount)..."
            mount_test_opts="defaults,noatime"
            [ "$current_fs" == "xfs" ] && mount_test_opts="defaults,noatime,allocsize=64M"
            if ! mountpoint -q "$inst_mount"; then
                if mount -o "$mount_test_opts" "$disk_dev" "$inst_mount" 2>/dev/null || mount "$disk_dev" "$inst_mount" 2>/dev/null; then
                    log_message "     ✔ [挂载验证通过] 磁盘 $disk_dev 已成功挂载至专用目录 $inst_mount"
                else
                    log_message "     ⚠️ [警告] 磁盘 $disk_dev 暂无法直接挂载至 $inst_mount，Worker 守护进程将在启动后持续重试动态挂载"
                fi
            else
                log_message "     ✔ [挂载点已就绪] 专用目录 $inst_mount 当前已处于挂载状态"
            fi
            log_message "     ✔ 磁盘绑定标识: $bound_dev (挂载点: $inst_mount)"
        fi

        mkdir -p "$inst_data_dir"
        inst_exec="$INSTALL_DIR/bin/dist-log-analyzer worker --port=$inst_port --manager-url=$MANAGER_URL --data-dir=$inst_data_dir --advertise-ip=$LOCAL_IP --cluster-token=$CLUSTER_TOKEN --node-name=$inst_name --disk-dev=$bound_dev --mount-point=$inst_mount --fs-type=$current_fs"

        if [ "$SYSTEMD_ENABLED" = true ]; then
            svc_file="dist-log-worker-$disk_name.service"
            cat > "/etc/systemd/system/$svc_file" <<EOF
[Unit]
Description=Distributed Storage Log Analyzer Worker (Disk: $disk_dev, Port: $inst_port)
After=network.target network-online.target
Wants=network-online.target
StartLimitIntervalSec=60s
StartLimitBurst=10

[Service]
Type=simple
User=root
WorkingDirectory=$INSTALL_DIR
ExecStart=$inst_exec
Restart=always
RestartSec=3s
LimitNOFILE=65536
TimeoutStopSec=15s
KillMode=mixed

[Install]
WantedBy=multi-user.target
EOF
            systemctl daemon-reload
            if systemctl enable "$svc_file" >/dev/null 2>&1; then
                log_message "     ✔ [开机自启已配置] 已成功将 $svc_file 注册为开机自动拉起服务 (systemctl enable)"
            else
                log_message "     ⚠️ [警告] 设置开机自启失败，请手动执行: systemctl enable $svc_file"
            fi
            if [ "$AUTO_START" = true ]; then
                systemctl restart "$svc_file"
            fi
        else
            if [ "$AUTO_START" = true ]; then
                nohup $inst_exec </dev/null >> "$INSTALL_DIR/logs/worker-$disk_name.log" 2>&1 &
                echo $! > "$INSTALL_DIR/run/worker-$disk_name.pid"
            fi
        fi
        INSTALLED_INSTANCES+=("Worker 实例 (磁盘: $disk_dev): $LOCAL_IP:$inst_port -> 挂载点: $inst_mount")
    done

    if [ "$AUTO_START" = true ]; then
        sleep 1
        log_message "[4/4] 验证所有 Worker 实例服务健康状态..."
        if [ "$SYSTEMD_ENABLED" = true ]; then
            ALL_HEALTHY=true
            for idx in "${!DISK_LIST[@]}"; do
                d_name=$(basename "${DISK_LIST[$idx]}")
                s_file="dist-log-worker-$d_name.service"
                if systemctl is-active --quiet "$s_file"; then
                    log_message "  ✔ [健康自检通过] Systemd 守护服务 $s_file 处于 active 运行状态，故障 3 秒自动拉起 (Restart=always) 已生效！"
                else
                    log_message "  ❌ [健康自检失败] Systemd 守护服务 $s_file 未处于 active 状态！"
                    log_message "  ▶ 诊断信息 (systemctl status):"
                    systemctl status "$s_file" --no-pager || true
                    log_message "  ▶ 最近服务日志 (journalctl -u $s_file -n 50 --no-pager):"
                    journalctl -u "$s_file" -n 50 --no-pager || true
                    ALL_HEALTHY=false
                fi
            done
            if [ "$ALL_HEALTHY" != true ]; then
                log_message "[ERROR] 部分 Worker 实例启动健康检查未通过，请检查日志！"
                exit 1
            fi
        fi
    fi
fi

# 安装日志归档保存
if [ -d "$INSTALL_DIR/logs" ]; then
    cp -f "$INSTALL_LOG" "$INSTALL_DIR/logs/install.log" 2>/dev/null || true
fi

log_message ""
log_message "=================================================================="
log_message "          🎉 安装完成！系统已成功部署并运行                       "
log_message "=================================================================="
if [ "$ROLE" == "manager" ]; then
    log_message "  ▶ 控制台 Web 访问地址: http://$LOCAL_IP:$PORT"
    log_message "  ▶ 初始管理员账号: admin"
    log_message "  ▶ 初始管理员密码: admin123"
    log_message "  ▶ 数据存储隔离目录: $DATA_DIR"
    log_message "  ▶ ⚙️ 高可用与网络配置: 登录 Web 控制台 -> [集群节点] -> [⚙️ 高可用与网络配置]"
    log_message "  ▶ 业务组件后续安装: 登录 Web 控制台 -> [集群节点] -> 一键远程安装 (SSH)"
    log_message ""
    if [ "$SYSTEMD_ENABLED" = true ]; then
        log_message "  ▶ 服务控制命令:"
        log_message "     systemctl status dist-log-manager"
        log_message "     systemctl restart dist-log-manager"
        log_message "     systemctl stop dist-log-manager"
    fi
else
    log_message "  ▶ 业务节点所属管理端: $MANAGER_URL"
    log_message "  ▶ 本机成功拉起 ${#DISK_LIST[@]} 个独立物理磁盘的 Worker 存储进程:"
    for inst in "${INSTALLED_INSTANCES[@]}"; do
        log_message "     ✔ $inst"
    done
    log_message ""
    if [ "$SYSTEMD_ENABLED" = true ]; then
        log_message "  ▶ 实例服务控制命令 (以第一块盘为例):"
        first_disk=$(basename "${DISK_LIST[0]}")
        log_message "     systemctl status dist-log-worker-$first_disk"
        log_message "     systemctl restart dist-log-worker-$first_disk"
        log_message "     systemctl stop dist-log-worker-$first_disk"
    fi
fi
log_message ""
log_message "  ▶ 完整安装部署日志: $INSTALL_LOG"
if [ -f "$INSTALL_DIR/logs/install.log" ]; then
    log_message "  ▶ 本地归档日志路径: $INSTALL_DIR/logs/install.log"
fi
log_message "  ▶ 一键卸载命令:"
log_message "     sudo $INSTALL_DIR/uninstall.sh           # 安全卸载 (保留历史数据)"
log_message "     sudo $INSTALL_DIR/uninstall.sh --purge   # 彻底清除 (含数据与日志)"
log_message "=================================================================="
