package worker

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

var (
	nvmeRegex = regexp.MustCompile(`(?i)^nvme\d+`)
	pmemRegex = regexp.MustCompile(`(?i)^pmem\d+`)
	vdRegex   = regexp.MustCompile(`(?i)^x?vd[a-z]+`)
	sdRegex   = regexp.MustCompile(`(?i)^sd[a-z]+`)
)

// MediaThresholds 存储介质专属性能与慢盘/突变判定阈值门限
type MediaThresholds struct {
	WarnLatency    float64 // 预警时延 (ms)
	CritLatency    float64 // 严重慢盘时延 (ms)
	MinLatencyDiff float64 // 时延跳变起步门槛 (ms)

	WarnUtil    float64 // 高负荷利用率 (%)
	CritUtil    float64 // 极度饱和利用率 (%)
	MinUtilDiff float64 // 利用率跳变起步门槛 (%)

	WarnIOPS    float64 // 吞吐突发预警 IOPS
	CritIOPS    float64 // 严重过载 IOPS
	MinIOPSDiff float64 // IOPS 跳变起步门槛

	WarnQueue    float64 // 队列积压预警深度
	CritQueue    float64 // 队列阻塞严重深度
	MinQueueDiff float64 // 队列跳变起步门槛
}

var defaultMediaThresholds = map[model.DiskMediaType]MediaThresholds{
	model.MediaNVMeSSD: {
		WarnLatency: 5.0, CritLatency: 15.0, MinLatencyDiff: 2.0,
		WarnUtil: 80.0, CritUtil: 92.0, MinUtilDiff: 10.0,
		WarnIOPS: 5000.0, CritIOPS: 15000.0, MinIOPSDiff: 2000.0,
		WarnQueue: 16.0, CritQueue: 32.0, MinQueueDiff: 4.0,
	},
	model.MediaSASSSD: {
		WarnLatency: 8.0, CritLatency: 25.0, MinLatencyDiff: 3.0,
		WarnUtil: 80.0, CritUtil: 92.0, MinUtilDiff: 10.0,
		WarnIOPS: 2500.0, CritIOPS: 8000.0, MinIOPSDiff: 1000.0,
		WarnQueue: 12.0, CritQueue: 24.0, MinQueueDiff: 3.0,
	},
	model.MediaSATASSD: {
		WarnLatency: 12.0, CritLatency: 35.0, MinLatencyDiff: 5.0,
		WarnUtil: 80.0, CritUtil: 92.0, MinUtilDiff: 10.0,
		WarnIOPS: 1500.0, CritIOPS: 5000.0, MinIOPSDiff: 800.0,
		WarnQueue: 8.0, CritQueue: 16.0, MinQueueDiff: 2.0,
	},
	model.MediaSATASASSSD: {
		WarnLatency: 12.0, CritLatency: 35.0, MinLatencyDiff: 5.0,
		WarnUtil: 80.0, CritUtil: 92.0, MinUtilDiff: 10.0,
		WarnIOPS: 1500.0, CritIOPS: 5000.0, MinIOPSDiff: 800.0,
		WarnQueue: 8.0, CritQueue: 16.0, MinQueueDiff: 2.0,
	},
	model.MediaSASHDD: {
		WarnLatency: 30.0, CritLatency: 80.0, MinLatencyDiff: 15.0,
		WarnUtil: 75.0, CritUtil: 90.0, MinUtilDiff: 10.0,
		WarnIOPS: 350.0, CritIOPS: 800.0, MinIOPSDiff: 150.0,
		WarnQueue: 4.0, CritQueue: 8.0, MinQueueDiff: 2.0,
	},
	model.MediaSATAHDD: {
		WarnLatency: 60.0, CritLatency: 150.0, MinLatencyDiff: 25.0,
		WarnUtil: 75.0, CritUtil: 90.0, MinUtilDiff: 10.0,
		WarnIOPS: 200.0, CritIOPS: 450.0, MinIOPSDiff: 100.0,
		WarnQueue: 4.0, CritQueue: 8.0, MinQueueDiff: 2.0,
	},
	model.MediaGeneric: {
		WarnLatency: 25.0, CritLatency: 80.0, MinLatencyDiff: 10.0,
		WarnUtil: 80.0, CritUtil: 92.0, MinUtilDiff: 10.0,
		WarnIOPS: 1000.0, CritIOPS: 4000.0, MinIOPSDiff: 500.0,
		WarnQueue: 8.0, CritQueue: 20.0, MinQueueDiff: 3.0,
	},
}

// GetMediaThresholds 获取特定介质的时延与饱和度阈值
func GetMediaThresholds(m model.DiskMediaType) MediaThresholds {
	if th, ok := defaultMediaThresholds[m]; ok {
		return th
	}
	return defaultMediaThresholds[model.MediaGeneric]
}

// ClassifyDeviceMedia 执行四级渐进介质推断 (向下兼容旧签名)
func ClassifyDeviceMedia(devName string, minLatency, maxIOPS float64, meta map[string]string) (model.DiskMediaType, string) {
	return ClassifyDeviceMediaWithProfile(devName, minLatency, 0, maxIOPS, 0, meta)
}

// ClassifyDeviceMediaWithProfile 执行四级渐进介质推断 (综合考量极值硬墙与稳态均值特征)
// 1. 伴生硬件元数据匹配 (ROTA, TRAN)
// 2. 内核设备命名规范 (nvme, pmem, vd)
// 3. I/O 运行动态指纹推断 (稳态均值时延、寻道谷值时延、峰值与稳态 IOPS 交叉验证)
func ClassifyDeviceMediaWithProfile(devName string, minLatency, avgLatency, maxIOPS, avgIOPS float64, meta map[string]string) (model.DiskMediaType, string) {
	name := strings.TrimSpace(devName)
	lowerName := strings.ToLower(name)

	// Level 1: 伴生硬件元数据
	if meta != nil {
		rota := strings.TrimSpace(meta["ROTA"])
		tran := strings.ToLower(strings.TrimSpace(meta["TRAN"]))
		if rota == "0" {
			if tran == "nvme" {
				return model.MediaNVMeSSD, "硬件元数据匹配: NVMe SSD (ROTA=0, TRAN=nvme)"
			}
			if tran == "sas" {
				return model.MediaSASSSD, "硬件元数据匹配: SAS SSD (ROTA=0, TRAN=sas)"
			}
			if tran == "sata" || tran == "ata" {
				return model.MediaSATASSD, "硬件元数据匹配: SATA SSD (ROTA=0, TRAN=" + tran + ")"
			}
			return model.MediaSATASASSSD, "硬件元数据匹配: 固态硬盘 (ROTA=0, 接口未明确)"
		} else if rota == "1" {
			if tran == "sas" {
				return model.MediaSASHDD, "硬件元数据匹配: SAS HDD (ROTA=1, TRAN=sas)"
			}
			if tran == "sata" || tran == "ata" {
				return model.MediaSATAHDD, "硬件元数据匹配: SATA HDD (ROTA=1, TRAN=" + tran + ")"
			}
			return model.MediaSATAHDD, "硬件元数据匹配: 机械硬盘 (ROTA=1)"
		}
	}

	// Level 2: 设备命名规范模式匹配
	if nvmeRegex.MatchString(lowerName) {
		return model.MediaNVMeSSD, "内核命名匹配: nvme 前缀 (PCIe 闪存)"
	}
	if pmemRegex.MatchString(lowerName) {
		return model.MediaNVMeSSD, "内核命名匹配: pmem 前缀 (持久内存/闪存)"
	}
	if vdRegex.MatchString(lowerName) {
		if maxIOPS >= 1000.0 && minLatency > 0 && minLatency < 1.8 {
			return model.MediaGeneric, fmt.Sprintf("内核命名匹配: 虚拟化/云硬盘 (低时延 %.2fms, 高吞吐 %.0f IOPS 闪存特征)", minLatency, maxIOPS)
		}
		if maxIOPS >= 1000.0 {
			return model.MediaGeneric, fmt.Sprintf("内核命名匹配: 虚拟化/云硬盘 (高吞吐闪存特征 %.0f IOPS)", maxIOPS)
		}
		if minLatency > 0 && minLatency < 1.8 {
			return model.MediaGeneric, fmt.Sprintf("内核命名匹配: 虚拟化/云硬盘 (低时延动态特征 %.2fms)", minLatency)
		}
		return model.MediaGeneric, "内核命名匹配: 虚拟化/云硬盘"
	}

	// Level 3: I/O 运行动态指纹推断 (针对 sd* 命名)
	if sdRegex.MatchString(lowerName) {
		// 1. 优先校验稳态时延与吞吐特征 (防偶发缓存命中/IO合并误判)
		// 机械盘物理特性：7.2k SATA 物理寻道时延在 8~18ms，10k/15k SAS 寻道在 3~8ms。
		// 若平时稳态时延 avgLatency >= 5.0ms (且未呈现持续极高固态吞吐 avgIOPS < 400)，必然是机械盘。
		if avgLatency >= 5.0 && (avgIOPS < 400.0 || maxIOPS < 1500.0) {
			if minLatency > 0 && minLatency < 1.8 {
				return model.MediaSATAHDD, fmt.Sprintf("I/O动态指纹: 稳态均值时延 %.1fms 具典型机械寻道特征 (谷值 %.2fms 系阵列卡/板载写缓存命中)", avgLatency, minLatency)
			}
			return model.MediaSATAHDD, fmt.Sprintf("I/O动态指纹: 稳态均值时延 %.1fms (SATA 机械物理寻道特征)", avgLatency)
		}

		// 2. 真实固态闪存判定: 低谷时延 < 1.8ms 且稳态均值必须处于固态基准 (< 4.0ms，或未提供稳态时延)
		if minLatency > 0 && minLatency < 1.8 && (avgLatency <= 0 || avgLatency < 4.0) {
			if avgLatency > 0 {
				return model.MediaSATASASSSD, fmt.Sprintf("I/O动态指纹: 寻道谷值时延 %.2fms < 1.8ms 且稳态均值 %.2fms (SATA/SAS 固态闪存特征)", minLatency, avgLatency)
			}
			return model.MediaSATASASSSD, fmt.Sprintf("I/O动态指纹: 寻道谷值时延 %.2fms < 1.8ms (SATA/SAS 固态闪存特征)", minLatency)
		}

		// 3. 吞吐突破判定: 峰值 IOPS 突破机械盘物理极限 (需配合一定稳态均值，避免单次偶发秒级统计脉冲)
		if (maxIOPS >= 1500.0 && (avgIOPS >= 200.0 || maxIOPS >= 4000.0)) || (maxIOPS >= 1000.0 && avgLatency > 0 && avgLatency < 4.0) {
			return model.MediaSATASASSSD, fmt.Sprintf("I/O动态指纹: 峰值 IOPS %.0f 突破机械盘极限 (SATA/SAS 固态闪存特征)", maxIOPS)
		}

		// 4. 谷值物理寻道硬墙特征 (minLatency >= 4.0ms)
		if minLatency >= 4.0 {
			return model.MediaSATAHDD, fmt.Sprintf("I/O动态指纹: 寻道谷值时延 %.2fms >= 4.0ms (机械物理寻道特征)", minLatency)
		}

		// 5. 稳态轻微机械寻道 (avgLatency >= 3.0ms 且 < 5.0ms)
		if avgLatency >= 3.0 {
			return model.MediaSASHDD, fmt.Sprintf("I/O动态指纹: 稳态均值时延 %.1fms (SAS/高性能机械盘寻道特征)", avgLatency)
		}

		// 默认归入 SATA/SAS 机械硬盘模板
		return model.MediaSATAHDD, "通用存储设备 (按主流机械盘模板判定)"
	}

	if maxIOPS >= 1000.0 && minLatency > 0 && minLatency < 1.8 {
		return model.MediaGeneric, fmt.Sprintf("通用块设备 (低时延 %.2fms, 高吞吐 %.0f IOPS 闪存特征)", minLatency, maxIOPS)
	}
	if maxIOPS >= 1000.0 {
		return model.MediaGeneric, fmt.Sprintf("通用块设备 (高吞吐闪存特征 %.0f IOPS)", maxIOPS)
	}
	if minLatency > 0 && minLatency < 1.8 {
		return model.MediaGeneric, fmt.Sprintf("通用块设备 (低时延动态特征 %.2fms)", minLatency)
	}
	return model.MediaGeneric, "通用块设备"
}

// DeviceRuntimeStats 单盘时序聚合特征，供慢盘诊断与同侪比对
type DeviceRuntimeStats struct {
	Device         string
	MediaType      model.DiskMediaType
	MediaReason    string
	PeakUtil       float64
	AvgUtil        float64
	PeakReadAwait  float64
	AvgReadAwait   float64
	PeakWriteAwait float64
	AvgWriteAwait  float64
	PeakAwait      float64
	AvgAwait       float64
	MinAwait       float64
	PeakIOPS       float64
	AvgIOPS        float64
	PeakQueue      float64
	AvgQueue       float64
}

// ComputePeerBaselines 按介质类型分组计算同机健康盘群的中位数时延基线
func ComputePeerBaselines(statsMap map[string]*DeviceRuntimeStats) map[model.DiskMediaType]float64 {
	groupAwaits := make(map[model.DiskMediaType][]float64)
	for _, s := range statsMap {
		if s.AvgAwait > 0 {
			groupAwaits[s.MediaType] = append(groupAwaits[s.MediaType], s.AvgAwait)
		}
	}

	baselines := make(map[model.DiskMediaType]float64)
	for m, vals := range groupAwaits {
		if len(vals) == 0 {
			continue
		}
		sort.Float64s(vals)
		mid := len(vals) / 2
		median := vals[mid]
		if len(vals)%2 == 0 && mid > 0 {
			median = (vals[mid-1] + vals[mid]) / 2.0
		}
		baselines[m] = median
	}
	return baselines
}

// EvaluateSlowDiskScore 结合介质专属阈值与同侪相对偏斜度，量化诊断慢盘与瓶颈盘
func EvaluateSlowDiskScore(
	stats *DeviceRuntimeStats,
	peerBaseline float64,
	avgClusterIOPS float64,
) (score float64, peerSkew float64, cause string, desc string) {
	th := GetMediaThresholds(stats.MediaType)

	// 1. 同侪偏斜倍数 (Peer Skew Ratio)
	effectivePeerBase := math.Max(peerBaseline, 0.2)
	peerSkew = stats.AvgAwait / effectivePeerBase
	if peerSkew < 0.1 {
		peerSkew = 1.0
	}

	// 2. 慢盘偏斜评分 (Slow Disk Score, 0~100)
	// 核心公式：绝对时延超标度 * 同侪偏离度 * 队列与IOPS不匹配度
	latencyRatio := stats.AvgAwait / math.Max(th.WarnLatency, 0.1)
	peakLatencyRatio := stats.PeakAwait / math.Max(th.CritLatency, 0.5)

	// 计算 IOPS 萎缩惩罚 (时延很高但 IOPS 很小，典型故障重试)
	iopsPenalty := 1.0
	if avgClusterIOPS > 50 && stats.AvgIOPS < (avgClusterIOPS*0.4) {
		iopsPenalty = 1.8
	}

	rawScore := (latencyRatio*20.0 + peakLatencyRatio*25.0 + math.Max(0, peerSkew-1.0)*15.0) * iopsPenalty
	if stats.AvgQueue > 2.0 && stats.AvgUtil < 70.0 {
		// 队列阻塞但利用率不高，强烈暗示驱动或控制器慢盘挂死
		rawScore += 25.0
	}
	score = math.Min(100.0, math.Max(0.0, rawScore))

	// 3. 根因分类 (Dominant Cause)
	// Case A: 严重慢盘 (Slow Disk) - 时延超标且同侪偏斜显著，或时延突破临界硬墙
	if (stats.AvgAwait >= th.CritLatency) ||
		(stats.PeakAwait >= th.CritLatency*1.5 && peerSkew >= 2.5) ||
		(peerSkew >= 3.5 && stats.AvgAwait >= th.WarnLatency) {
		cause = "slow_disk"
		desc = fmt.Sprintf("🚨 严重慢盘: %s平均时延达 %.1fms(峰值 %.1fms), 超标同侪 %.1fx, 疑为介质坏道/GC卡顿",
			formatMediaName(stats.MediaType), stats.AvgAwait, stats.PeakAwait, peerSkew)
		if score < 70.0 {
			score = 70.0 + math.Min(30.0, peerSkew*5.0)
		}
		return
	}

	// Case B: 极度饱和 (I/O Saturated) - %util >= 90%
	if stats.AvgUtil >= th.CritUtil || (stats.PeakUtil >= 98.0 && stats.AvgUtil >= th.WarnUtil) {
		cause = "saturated"
		desc = fmt.Sprintf("🔥 极度饱和: 利用率持续 %.1f%%(峰值 %.1f%%), 队列堆积 %.1f, 触碰物理带宽/IOPS瓶颈",
			stats.AvgUtil, stats.PeakUtil, stats.AvgQueue)
		satScore := 50.0 + (stats.AvgUtil-th.WarnUtil)*1.5
		if satScore > 69.0 {
			satScore = 69.0 // 饱和盘上限 69 分，确保慢盘故障 (>=70 分) 永远置顶排在最前
		}
		if score < satScore {
			score = satScore
		}
		return
	}

	// Case C: 负载严重倾斜 (Load Skew) - 单盘 IOPS 偏离全机均值 3 倍以上
	if avgClusterIOPS > 20 && stats.AvgIOPS >= (avgClusterIOPS*3.0) && stats.AvgUtil >= th.WarnUtil {
		cause = "skew"
		desc = fmt.Sprintf("⚖️ 负载严重倾斜: 单盘承载 %.0f IOPS(超集群均值 %.1fx), 分布式分片热点不均",
			stats.AvgIOPS, stats.AvgIOPS/math.Max(avgClusterIOPS, 1.0))
		if score < 40.0 {
			score = 45.0
		}
		return
	}

	// Case D: 正常运行 (Normal)
	cause = "normal"
	desc = fmt.Sprintf("✅ 运行平稳: 平均时延 %.2fms, 利用率 %.1f%%, 处于 %s 正常基准范围",
		stats.AvgAwait, stats.AvgUtil, formatMediaName(stats.MediaType))
	score = math.Min(score, 25.0)
	return
}

func formatMediaName(m model.DiskMediaType) string {
	switch m {
	case model.MediaNVMeSSD:
		return "NVMe SSD"
	case model.MediaSASSSD:
		return "SAS SSD"
	case model.MediaSATASSD:
		return "SATA SSD"
	case model.MediaSATASASSSD:
		return "SATA/SAS SSD"
	case model.MediaSASHDD:
		return "SAS HDD"
	case model.MediaSATAHDD:
		return "SATA HDD"
	default:
		return "通用介质"
	}
}
