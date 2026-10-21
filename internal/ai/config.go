package ai

import (
	"time"

	"dist-log-analyzer/internal/model"
)

// GetDefaultGlossary 提供开箱即用的企业级自研分布式系统专有术语词典
func GetDefaultGlossary() []model.AIGlossaryTerm {
	return []model.AIGlossaryTerm{
		{
			Term:          "CHUNK_SEAL",
			FullName:      "数据分块定稿封装 (Chunk Seal)",
			StorageType:   "Generic",
			Module:        "DataEngine/WorkerNode",
			Definition:    "客户端写满一个标准分块（通常64MB）或主动Close文件时触发。将分块状态由追加态(APPENDING)置为只读定稿态(SEALED)，并计算全局校验和提交至元数据服务。",
			FailureImpact: "定稿失败会导致元数据状态不一致，客户端产生写悬挂 (Write Hang) 或返回 EIO。",
			CommonPatterns: []string{
				"failed to seal chunk",
				"seal chunk timeout",
				"CHUNK_SEAL_TIMEOUT",
				"chunk seal failed",
			},
		},
		{
			Term:          "BUMP_VER",
			FullName:      "集群视图拓扑版本递增 (Epoch Version Bumping)",
			StorageType:   "Generic",
			Module:        "Coordinator/MDS/Monitor",
			Definition:    "分布式集群拓扑视图或心跳租约发生变更（如检测到节点失联、宕机或网络分区）时，协调节点自增集群版本号并向全网广播最新 Map。",
			FailureImpact: "频繁触发 BUMP_VER 说明集群存在网络抖动或节点震荡（Flapping），会导致客户端频繁刷新路由并重发 RPC。",
			CommonPatterns: []string{
				"bump epoch",
				"bump map version",
				"BUMP_VER",
				"epoch bumped to",
			},
		},
		{
			Term:          "PEER_WAL_COMMIT",
			FullName:      "多副本对端预写日志落盘 (Peer WAL Commit)",
			StorageType:   "Generic",
			Module:        "Replication/Raft",
			Definition:    "主节点将写请求并发扇出（Fan-out）复制到从节点时，从节点将数据或操作日志写入本地 WAL/RocksDB 成功的确认确认阶段。",
			FailureImpact: "该阶段超时通常由从副本节点物理磁盘 I/O 夯死、写入延迟飙升或从节点 GC 停顿引起。",
			CommonPatterns: []string{
				"peer wal commit timeout",
				"waiting for peer wal",
				"PEER_WAL_COMMIT",
				"peer ack timeout",
			},
		},
		{
			Term:          "MDS_LEASE",
			FullName:      "元数据主备同步租约 (MDS Lease)",
			StorageType:   "Generic",
			Module:        "MetadataService",
			Definition:    "分布式元数据目录树或子树分区在多个 MDS 节点间动态负载均衡时分配的排他访问租约，包含心跳保活机制，超时通常为 3~5 秒。",
			FailureImpact: "租约超时会触发子树迁移紧急回滚，客户端在此期间对该目录的元数据请求将被阻塞等待。",
			CommonPatterns: []string{
				"mds lease expired",
				"lease renew timeout",
				"MDS_LEASE_LOST",
				"subtree lease lost",
			},
		},
		{
			Term:          "QUORUM_ACK",
			FullName:      "多数派达成确认 (Quorum Acknowledge)",
			StorageType:   "Generic",
			Module:        "Consensus/Replication",
			Definition:    "强一致性写入流程中，主节点等待超过半数（N/2+1）副本完成落盘后，判定写入成功并向客户端返回 ACK 的阶段。",
			FailureImpact: "未能达成 Quorum 会导致写请求阻塞直至客户端产生 15s/30s 超时报错。",
			CommonPatterns: []string{
				"quorum ack failed",
				"waiting for quorum",
				"quorum not reached",
				"QUORUM_TIMEOUT",
			},
		},
	}
}

// GetDefaultNoiseRules 提供开箱即用的误打 WARN/ERR 抑制白名单规则
func GetDefaultNoiseRules() []model.AINoiseRule {
	now := time.Now()
	return []model.AINoiseRule{
		{
			ID:          "NOISE-001",
			Pattern:     `(?i)(lease file not found.*creating new one|config.*not found.*using defaults?)`,
			MatchType:   "regex",
			Reason:      "初始化检测分支，不存在时自动按默认值新建，属于正常冷启动逻辑而非真实报错",
			StorageType: "ALL",
			Enabled:     true,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
		{
			ID:          "NOISE-002",
			Pattern:     `(?i)(connection reset by peer.*during (health_?check|probe)|probe disconnected)`,
			MatchType:   "regex",
			Reason:      "外部负载均衡或健康探针在探测TCP端口存活后主动Reset断开，属于正常探活现象",
			StorageType: "ALL",
			Enabled:     true,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
		{
			ID:          "NOISE-003",
			Pattern:     `(?i)(broken pipe.*closing idle connection|idle connection closed)`,
			MatchType:   "regex",
			Reason:      "连接池回收长时间空闲的长连接，正常资源释放",
			StorageType: "ALL",
			Enabled:     true,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
		{
			ID:          "NOISE-004",
			Pattern:     `(?i)(metric stat directory /tmp/.* does not exist|temp file.*already removed)`,
			MatchType:   "regex",
			Reason:      "临时统计缓存目录或临时文件在定时清理后已被删除，属于良性静默清理",
			StorageType: "ALL",
			Enabled:     true,
			CreatedAt:   now,
			UpdatedAt:   now,
		},
	}
}
