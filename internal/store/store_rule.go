package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

// ================= 规则管理 =================

func (s *Store) SaveRule(r *model.Rule) error {
	r.UpdatedAt = time.Now()
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketRules)
		if err != nil {
			return err
		}
		return b.Put([]byte(r.ID), data)
	})
}

func (s *Store) GetRule(id string) (*model.Rule, error) {
	var r *model.Rule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		if b == nil {
			return errors.New("rule not found")
		}
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListRules() ([]*model.Rule, error) {
	var list []*model.Rule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var r model.Rule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	return list, err
}

func (s *Store) DeleteRule(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(id))
	})
}

// ================= 文本预处理与变量掩码定制规则 =================

func (s *Store) SavePreprocessRule(r *model.PreprocessRule) error {
	r.UpdatedAt = time.Now()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bucketPreprocessRules)
		if err != nil {
			return err
		}
		return b.Put([]byte(r.ID), data)
	})
}

func (s *Store) GetPreprocessRule(id string) (*model.PreprocessRule, error) {
	var r *model.PreprocessRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		if b == nil {
			return errors.New("preprocess rule not found")
		}
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("preprocess rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListPreprocessRules() ([]*model.PreprocessRule, error) {
	var list []*model.PreprocessRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var r model.PreprocessRule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 按 Order 与创建时间升序排序
	sort.Slice(list, func(i, j int) bool {
		if list[i].Order != list[j].Order {
			return list[i].Order < list[j].Order
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeletePreprocessRule(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketPreprocessRules)
		if b == nil {
			return nil
		}
		return b.Delete([]byte(id))
	})
}

// ================= 分布式系统配置差分规则管理 (ConfigDiffProfile) =================

func (s *Store) SaveConfigProfile(p *model.ConfigDiffProfile) error {
	if p.ID == "" {
		p.ID = fmt.Sprintf("profile_%d", time.Now().UnixNano())
	}
	p.UpdatedAt = time.Now()
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfigProfiles)
		return b.Put([]byte(p.ID), data)
	})
}

func (s *Store) GetConfigProfile(id string) (*model.ConfigDiffProfile, error) {
	var p *model.ConfigDiffProfile
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfigProfiles)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("config diff profile not found")
		}
		return json.Unmarshal(data, &p)
	})
	return p, err
}

func (s *Store) ListConfigProfiles() ([]*model.ConfigDiffProfile, error) {
	var list []*model.ConfigDiffProfile
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfigProfiles)
		return b.ForEach(func(k, v []byte) error {
			var p model.ConfigDiffProfile
			if err := json.Unmarshal(v, &p); err == nil {
				list = append(list, &p)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 按更新时间降序排序
	sort.Slice(list, func(i, j int) bool {
		return list[i].UpdatedAt.After(list[j].UpdatedAt)
	})
	return list, nil
}

func (s *Store) DeleteConfigProfile(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketConfigProfiles)
		return b.Delete([]byte(id))
	})
}

// ================= 时序图表解析脚本管理 =================

func (s *Store) SaveChartScript(rule *model.ChartScriptRule) error {
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("chart_script_%d", time.Now().UnixNano())
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = time.Now()
	}
	rule.UpdatedAt = time.Now()

	data, err := json.Marshal(rule)
	if err != nil {
		return err
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.Put([]byte(rule.ID), data)
	})
}

func (s *Store) GetChartScript(id string) (*model.ChartScriptRule, error) {
	var r *model.ChartScriptRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("chart script rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListChartScripts() ([]*model.ChartScriptRule, error) {
	var list []*model.ChartScriptRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.ForEach(func(k, v []byte) error {
			var r model.ChartScriptRule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 按创建时间升序排序
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteChartScript(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketChartScripts)
		return b.Delete([]byte(id))
	})
}

func (s *Store) getDefaultChartScripts() []*model.ChartScriptRule {
	nativeIostatNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 100M+ 巨型 iostat 具备流式零拷贝秒级解析能力，无需维护 Python 脚本。
# 如需针对特殊格式编写客户自定义 Python/Shell 规则，请新建规则并将解释器选择为 /usr/bin/python3 或 /bin/bash。
`
	nativeSarDevNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 sar -n DEV 周期性网卡吞吐/报文数(PPS)/利用率日志具备零拷贝并发秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与Average汇总统计)，按 6 大核心网络性能维度聚合展示。
`
	nativeBuddyInfoNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 while true; do echo "[ date: $(date) ]"; cat /proc/buddyinfo; sleep 300; done 等周期性输出具备零拷贝并发秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关杂质日志)，支持全部 Order 0~10 各阶内存块、总空闲容量与碎片化比率分析。
`
	nativeVmstatNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 echo "[ date: $(date) ]"; vmstat -t 1 15 等周期性输出具备零拷贝并发秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关文本)，支持 CPU利用率、进程队列、系统中断/上下文切换、内存分布、块设备IO与Swap 6 核心维度分析。
`
	nativeMeminfoNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 echo "timestamp $(awk '{print $1}' /proc/meminfo | tr -d ':' | xargs)" 等周期性平铺或多行输出具备零拷贝秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关文本)，支持物理内存核心水位、脏页刷盘、Slab开销、匿名页、Swap及巨页 6 核心维度分析。
`
	nativeIpcsNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 echo "[ date: $(date) ]"; ipcs 等周期性输出具备零拷贝秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关文本)，支持全局总量概览、共享内存(段数/容量/连接)、信号量集与消息队列 4 核心维度分析。
`
	nativeMpstatNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 mpstat -P ALL 5 等周期性多核 CPU 输出具备零拷贝秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显、Average汇总统计与各类无关文本)，支持 CPU 综合利用率、用户态、内核系统态及 I/O等待 4 核心维度分析。
`
	nativeInterruptsNote := `# 内置 Go 原生高性能解析引擎 (微内核插件架构)
# 针对 echo "[ date: $(date) ]"; cat /proc/interrupts 等周期性输出具备零拷贝秒级解析能力。
# 智能过滤杂乱日志行(Syslog、内核报错、Shell回显与各类无关文本)，自动计算中断速率(IRQs/s)，支持存储网卡硬件外设、CPU核间IPI、系统架构时钟中断及各核负载分布 4 核心维度分析。
`
	nativePerfNote := `# 内置 Go 原生高性能火焰图解析引擎 (微内核插件架构)
# 支持解析 Linux perf record 抓取并通过 perf script 转储的多行调用栈文本、折叠栈(folded stacks)以及二进制 perf.data。
# 自动聚合调用链路、逆序构建前缀树(Trie)，计算总耗时占比与自身耗时(Self Time)，一键生成交互式火焰图(Flame Graph)与热点函数排行榜。
`
	nativePUMPNote := `# 内置 Go 原生高性能解析引擎 (PUMP 通用性能打点引擎)
# 针对 300M+ 巨型 pump 日志 (单采样点 100+ 异构点位) 具备流式零拷贝多核秒级解析能力。
# 支持基于文件名特征动态匹配服务聚类规则，未配置点位自动提取前缀聚类或兜底 Others。
# 支持异构指标行内相对波动归一化热力图呈现。
`

	now := time.Now()
	defaultIostatRule := &model.ChartScriptRule{
		ID:                   "chart_script_iostat_default",
		Name:                 "Linux iostat 全盘多维度性能时序分析 (Go 原生)",
		FilePattern:          `(?i).*iostat.*\.log$`,
		Interpreter:          "native:iostat",
		ScriptContent:        nativeIostatNote,
		ScriptName:           "builtin:iostat",
		Description:          "Go 原生流式高性能解析 iostat -xz 多磁盘全指标数据，100M+ 秒级响应；兼容新老内核，按读写IOPS/时延/大小、磁盘利用率与队列深度等 9 核心性能维度展示",
		DeviceExcludePattern: `^(loop|dm-|ram|sr).*$`,
		Enabled:              true,
		IsBuiltin:            true,
		IsUserCustomized:     false,
		DefaultVersion:       1,
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	defaultSarDevRule := &model.ChartScriptRule{
		ID:                   "chart_script_sar_dev_default",
		Name:                 "Linux sar -n DEV 网卡流量多维时序分析 (Go 原生)",
		FilePattern:          `(?i).*(?:sar.*dev|network|nic|net).*\.log$`,
		Interpreter:          "native:sar_dev",
		ScriptContent:        nativeSarDevNote,
		ScriptName:           "builtin:sar_dev",
		Description:          "Go 原生高性能解析 sar -n DEV 周期性网卡日志，自动过滤各类无关杂质日志，按吞吐/报文数/丢包/错包等 6 核心网络性能维度聚合展示",
		DeviceExcludePattern: `^(lo|docker|veth|cali|br-).*$`,
		Enabled:              true,
		IsBuiltin:            true,
		IsUserCustomized:     false,
		DefaultVersion:       1,
		CreatedAt:            now,
		UpdatedAt:            now,
	}

	defaultBuddyInfoRule := &model.ChartScriptRule{
		ID:               "chart_script_buddyinfo_default",
		Name:             "Linux /proc/buddyinfo 内存碎片化多维时序分析 (Go 原生)",
		FilePattern:      `(?i).*(?:buddyinfo|buddy_info|buddy).*\.log$`,
		Interpreter:      "native:buddyinfo",
		ScriptContent:    nativeBuddyInfoNote,
		ScriptName:       "builtin:buddyinfo",
		Description:      "Go 原生高性能解析 /proc/buddyinfo 周期性内存分页日志，自动过滤各类无关杂质日志，按各区空闲容量/高阶大块/中阶/低阶/碎片化比率 5 核心维度聚合展示",
		Enabled:          true,
		IsBuiltin:        true,
		IsUserCustomized: false,
		DefaultVersion:   1,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	defaultVmstatRule := &model.ChartScriptRule{
		ID:               "chart_script_vmstat_default",
		Name:             "Linux vmstat 系统核心指标多维时序分析 (Go 原生)",
		FilePattern:      `(?i).*(?:vmstat|vm_stat).*\.log$`,
		Interpreter:      "native:vmstat",
		ScriptContent:    nativeVmstatNote,
		ScriptName:       "builtin:vmstat",
		Description:      "Go 原生高性能解析 vmstat 周期性时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，按 CPU利用率、进程队列、中断与上下文切换、内存分布、块设备IO与Swap 6 核心维度聚合展示",
		Enabled:          true,
		IsBuiltin:        true,
		IsUserCustomized: false,
		DefaultVersion:   1,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	defaultMeminfoRule := &model.ChartScriptRule{
		ID:               "chart_script_meminfo_default",
		Name:             "Linux /proc/meminfo 内存全景多维时序分析 (Go 原生)",
		FilePattern:      `(?i).*(?:meminfo|mem_info|memory).*\.log$`,
		Interpreter:      "native:meminfo",
		ScriptContent:    nativeMeminfoNote,
		ScriptName:       "builtin:meminfo",
		Description:      "Go 原生高性能解析 /proc/meminfo 周期性平铺或多行时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，按核心水位、脏页刷盘、Slab开销、进程匿名页、Swap及大页 6 核心维度聚合展示",
		Enabled:          true,
		IsBuiltin:        true,
		IsUserCustomized: false,
		DefaultVersion:   1,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	defaultIpcsRule := &model.ChartScriptRule{
		ID:               "chart_script_ipcs_default",
		Name:             "Linux ipcs 进程间通信多维时序分析 (Go 原生)",
		FilePattern:      `(?i).*(?:ipcs|ipc_info|ipc).*\.log$`,
		Interpreter:      "native:ipcs",
		ScriptContent:    nativeIpcsNote,
		ScriptName:       "builtin:ipcs",
		Description:      "Go 原生高性能解析 ipcs 周期性时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，按全局总量、共享内存、信号量集与消息队列 4 核心维度聚合展示",
		Enabled:          true,
		IsBuiltin:        true,
		IsUserCustomized: false,
		DefaultVersion:   1,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	defaultMpstatRule := &model.ChartScriptRule{
		ID:               "chart_script_mpstat_default",
		Name:             "Linux mpstat CPU 多核多维时序分析 (Go 原生)",
		FilePattern:      `(?i).*(?:mpstat|cpu_stat|cpu).*\.log$`,
		Interpreter:      "native:mpstat",
		ScriptContent:    nativeMpstatNote,
		ScriptName:       "builtin:mpstat",
		Description:      "Go 原生高性能解析 mpstat 周期性时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，按 CPU综合利用率、用户态应用负载、内核态与中断及 I/O等待 4 核心维度聚合展示",
		Enabled:          true,
		IsBuiltin:        true,
		IsUserCustomized: false,
		DefaultVersion:   1,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	defaultInterruptsRule := &model.ChartScriptRule{
		ID:               "chart_script_interrupts_default",
		Name:             "Linux /proc/interrupts 中断性能多维时序分析 (Go 原生)",
		FilePattern:      `(?i).*(?:interrupt|irq).*\.log$`,
		Interpreter:      "native:interrupts",
		ScriptContent:    nativeInterruptsNote,
		ScriptName:       "builtin:interrupts",
		Description:      "Go 原生高性能解析 /proc/interrupts 周期性时序数据，自动强力过滤夹杂的系统/内核日志与shell回显，自动计算每秒中断速率(IRQs/s)，按硬件外设、CPU核间IPI、系统时钟中断及各核负载分布 4 核心维度聚合展示",
		Enabled:          true,
		IsBuiltin:        true,
		IsUserCustomized: false,
		DefaultVersion:   1,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	defaultPerfRule := &model.ChartScriptRule{
		ID:               "chart_script_perf_default",
		Name:             "Linux perf 采样与调用栈火焰图 (Go 原生)",
		FilePattern:      `(?i).*(?:perf.*\.script|perf.*\.out|perf.*\.txt|\.perf|perf.*\.data|stackcollapse.*)$`,
		Interpreter:      "native:perf",
		ScriptContent:    nativePerfNote,
		ScriptName:       "builtin:perf",
		Description:      "Go 原生高性能流式解析 Linux perf 采样文件 (支持 perf script 导出的调用栈文本、折叠栈及 perf.data)，自动聚合折叠调用链，生成全交互式 CPU/调用栈性能火焰图 (Flame Graph)",
		Enabled:          true,
		IsBuiltin:        true,
		IsUserCustomized: false,
		DefaultVersion:   1,
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	defaultPUMPRule := &model.ChartScriptRule{
		ID:               "chart_script_pump_default",
		Name:             "PUMP 通用性能打点多维时序分析 (Go 原生)",
		FilePattern:      `(?i).*pump.*\.log.*$`,
		Interpreter:      "native:pump",
		ScriptContent:    nativePUMPNote,
		ScriptName:       "builtin:pump",
		Description:      "Go 原生流式多核高性能解析 PUMP 性能打点日志，基于文件名特征动态匹配服务聚类，全量点位支持下拉搜索勾选展示，纯折线图模式",
		Enabled:          true,
		IsBuiltin:        true,
		IsUserCustomized: false,
		DefaultVersion:   2, // v1.1.1 升级为架构版本 2 (全面支持极值双包络与 500MB+ 日志秒级分析)
		CreatedAt:        now,
		UpdatedAt:        now,
	}

	return []*model.ChartScriptRule{
		defaultIostatRule, defaultSarDevRule, defaultBuddyInfoRule,
		defaultVmstatRule, defaultMeminfoRule, defaultIpcsRule,
		defaultMpstatRule, defaultInterruptsRule, defaultPerfRule,
		defaultPUMPRule,
	}
}

func (s *Store) initDefaultChartScripts() error {
	defaultRules := s.getDefaultChartScripts()

	rules, err := s.ListChartScripts()
	if err == nil && len(rules) > 0 {
		ruleMap := make(map[string]*model.ChartScriptRule)
		for _, r := range rules {
			ruleMap[r.ID] = r
		}
		for _, def := range defaultRules {
			existing, exists := ruleMap[def.ID]
			if !exists {
				_ = s.SaveChartScript(def)
				continue
			}

			// 存量兼容：确保出厂内置规则标记正确
			existing.IsBuiltin = true

			// 用户自定义保护机制：若已有 ClusterMappings 或已被标记为自定义，绝对不覆盖用户配置
			if len(existing.ClusterMappings) > 0 || existing.IsUserCustomized {
				existing.IsUserCustomized = true
				needSave := false
				// 仅当新增了出厂设备排除正则且用户当前未配置时，安全补充默认项
				if existing.DeviceExcludePattern == "" && def.DeviceExcludePattern != "" {
					existing.DeviceExcludePattern = def.DeviceExcludePattern
					needSave = true
				}
				if existing.DefaultVersion < def.DefaultVersion {
					existing.DefaultVersion = def.DefaultVersion
					needSave = true
				}
				if needSave {
					_ = s.SaveChartScript(existing)
				}
				continue
			}

			// 针对纯净未被用户定制的出厂规则：当且仅当内置 DefaultVersion 大于数据库版本时执行声明式安全平滑升级
			if def.DefaultVersion > existing.DefaultVersion {
				existing.Interpreter = def.Interpreter
				existing.ScriptName = def.ScriptName
				existing.ScriptContent = def.ScriptContent
				existing.Name = def.Name
				existing.Description = def.Description
				existing.FilePattern = def.FilePattern
				if existing.DeviceExcludePattern == "" && def.DeviceExcludePattern != "" {
					existing.DeviceExcludePattern = def.DeviceExcludePattern
				}
				existing.DefaultVersion = def.DefaultVersion
				existing.IsBuiltin = true
				existing.IsUserCustomized = false
				existing.UpdatedAt = time.Now()
				_ = s.SaveChartScript(existing)
			}
		}
		return nil
	}

	for _, def := range defaultRules {
		_ = s.SaveChartScript(def)
	}
	return nil
}

// ResetChartScriptToDefault 重置指定内置规则至官方默认配置 (保留已配置的聚类映射)
func (s *Store) ResetChartScriptToDefault(id string) (*model.ChartScriptRule, error) {
	defaultRules := s.getDefaultChartScripts()
	var def *model.ChartScriptRule
	for _, r := range defaultRules {
		if r.ID == id {
			def = r
			break
		}
	}
	if def == nil {
		return nil, errors.New("该规则非系统内置出厂规则，无法重置")
	}

	existing, err := s.GetChartScript(id)
	if err != nil {
		clone := *def
		clone.UpdatedAt = time.Now()
		if err := s.SaveChartScript(&clone); err != nil {
			return nil, err
		}
		return &clone, nil
	}

	// 保持现存的 ClusterMappings
	clusterMappings := existing.ClusterMappings
	*existing = *def
	existing.ClusterMappings = clusterMappings
	existing.IsBuiltin = true
	existing.IsUserCustomized = false
	existing.UpdatedAt = time.Now()
	if err := s.SaveChartScript(existing); err != nil {
		return nil, err
	}
	return existing, nil
}

// ================= 定制解压脚本管理 (仅管理员配置) =================

func (s *Store) SaveExtractScript(rule *model.ExtractScriptRule) error {
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("extract_script_%d", time.Now().UnixNano())
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = time.Now()
	}
	if rule.Priority == 0 {
		rule.Priority = 10
	}
	if rule.TimeoutSec <= 0 {
		rule.TimeoutSec = 300
	}
	rule.UpdatedAt = time.Now()

	data, err := json.Marshal(rule)
	if err != nil {
		return err
	}

	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketExtractScripts)
		return b.Put([]byte(rule.ID), data)
	})
}

func (s *Store) GetExtractScript(id string) (*model.ExtractScriptRule, error) {
	var r *model.ExtractScriptRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketExtractScripts)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("extract script rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListExtractScripts() ([]*model.ExtractScriptRule, error) {
	var list []*model.ExtractScriptRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketExtractScripts)
		return b.ForEach(func(k, v []byte) error {
			var r model.ExtractScriptRule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 按优先级降序，次按创建时间升序排序
	sort.Slice(list, func(i, j int) bool {
		if list[i].Priority != list[j].Priority {
			return list[i].Priority > list[j].Priority
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteExtractScript(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketExtractScripts)
		return b.Delete([]byte(id))
	})
}

// ================= 软件版本识别规则管理 =================

func (s *Store) SaveVersionRule(rule *model.SoftwareVersionRule) error {
	if rule.ID == "" {
		rule.ID = fmt.Sprintf("version_rule_%d", time.Now().UnixNano())
	}
	if rule.CreatedAt.IsZero() {
		rule.CreatedAt = time.Now()
	}
	if rule.Priority == 0 {
		rule.Priority = 10
	}
	if rule.TimeoutSec <= 0 {
		rule.TimeoutSec = 15
	}
	rule.UpdatedAt = time.Now()

	data, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketVersionRules)
		return b.Put([]byte(rule.ID), data)
	})
}

func (s *Store) GetVersionRule(id string) (*model.SoftwareVersionRule, error) {
	var r *model.SoftwareVersionRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketVersionRules)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("version rule not found")
		}
		return json.Unmarshal(data, &r)
	})
	return r, err
}

func (s *Store) ListVersionRules() ([]*model.SoftwareVersionRule, error) {
	var list []*model.SoftwareVersionRule
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketVersionRules)
		return b.ForEach(func(k, v []byte) error {
			var r model.SoftwareVersionRule
			if err := json.Unmarshal(v, &r); err == nil {
				list = append(list, &r)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Priority != list[j].Priority {
			return list[i].Priority > list[j].Priority
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteVersionRule(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketVersionRules)
		return b.Delete([]byte(id))
	})
}

func (s *Store) FindMatchingExtractScript(filename string) (*model.ExtractScriptRule, error) {
	rules, err := s.ListExtractScripts()
	if err != nil {
		return nil, err
	}

	for _, r := range rules {
		if !r.Enabled || strings.TrimSpace(r.ArchivePattern) == "" {
			continue
		}
		pattern := strings.TrimSpace(r.ArchivePattern)
		re, err := regexp.Compile(pattern)
		if err != nil {
			// 若非有效正则，尝试通配或大小写不敏感后缀匹配
			if strings.EqualFold(pattern, filename) || strings.HasSuffix(strings.ToLower(filename), strings.ToLower(pattern)) {
				return r, nil
			}
			continue
		}
		if re.MatchString(filename) {
			return r, nil
		}
	}
	return nil, nil
}

func (s *Store) initDefaultExtractScripts() error {
	zstdScript := `#!/bin/bash
set -e
# $1: 压缩包路径, $2: 目标解压目录
ARCHIVE_PATH="$1"
EXTRACT_DIR="$2"

mkdir -p "$EXTRACT_DIR"
if command -v zstd &>/dev/null; then
    tar --zstd -xf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
elif command -v unzstd &>/dev/null; then
    unzstd -c "$ARCHIVE_PATH" | tar -xf - -C "$EXTRACT_DIR"
else
    tar -xf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
fi
`
	tarXzScript := `#!/bin/bash
set -e
# $1: 压缩包路径, $2: 目标解压目录
ARCHIVE_PATH="$1"
EXTRACT_DIR="$2"

mkdir -p "$EXTRACT_DIR"
tar -Jxf "$ARCHIVE_PATH" -C "$EXTRACT_DIR"
`

	defaultZstd := &model.ExtractScriptRule{
		ID:                "extract_script_zstd_default",
		Name:              "Zstandard 高速解包 (.tar.zst)",
		ArchivePattern:    `(?i).*\.(tar\.zst|tzst)$`,
		Priority:          10,
		Interpreter:       "/bin/bash",
		ScriptContent:     zstdScript,
		ScriptName:        "unpack_zstd.sh",
		TimeoutSec:        300,
		Description:       "针对分布式存储 (如 Ceph/RocksDB) 常用 Zstandard 高性能压缩日志包的定制解包脚本",
		AutoUnpackNested:  true,
		AutoMergePrefixes: true,
		Enabled:           true,
		CreatedAt:         time.Now(),
		UpdatedAt:         time.Now(),
	}

	defaultTarXz := &model.ExtractScriptRule{
		ID:                "extract_script_tar_xz_default",
		Name:              "XZ 压缩包通用解压 (.tar.xz)",
		ArchivePattern:    `(?i).*\.(tar\.xz|txz)$`,
		Priority:          10,
		Interpreter:       "/bin/bash",
		ScriptContent:     tarXzScript,
		ScriptName:        "unpack_tar_xz.sh",
		TimeoutSec:        300,
		Description:       "针对高压缩比 .tar.xz / .txz 日志归档包的标准解包脚本",
		AutoUnpackNested:  true,
		AutoMergePrefixes: true,
		Enabled:           true,
		CreatedAt:         time.Now(),
		UpdatedAt:         time.Now(),
	}

	defaults := []*model.ExtractScriptRule{defaultZstd, defaultTarXz}

	existingRules, err := s.ListExtractScripts()
	if err == nil && len(existingRules) > 0 {
		return nil
	}

	for _, def := range defaults {
		_ = s.SaveExtractScript(def)
	}
	return nil
}

// ================= 工具程序管理 (仅管理员配置) =================

func (s *Store) SaveTool(tool *model.ToolProgram) error {
	if tool.ID == "" {
		tool.ID = fmt.Sprintf("tool_%d", time.Now().UnixNano())
	}
	if tool.CreatedAt.IsZero() {
		tool.CreatedAt = time.Now()
	}
	tool.UpdatedAt = time.Now()

	data, err := json.Marshal(tool)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		return b.Put([]byte(tool.ID), data)
	})
}

func (s *Store) GetTool(id string) (*model.ToolProgram, error) {
	var tool *model.ToolProgram
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		v := b.Get([]byte(id))
		if v == nil {
			return nil
		}
		var t model.ToolProgram
		if err := json.Unmarshal(v, &t); err != nil {
			return err
		}
		tool = &t
		return nil
	})
	return tool, err
}

func (s *Store) ListTools() ([]*model.ToolProgram, error) {
	var list []*model.ToolProgram
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		c := b.Cursor()
		for k, v := c.First(); k != nil; k, v = c.Next() {
			var t model.ToolProgram
			if err := json.Unmarshal(v, &t); err == nil {
				list = append(list, &t)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteTool(id string) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		return b.Delete([]byte(id))
	})
}

func (s *Store) UpdateToolSyncStatus(id string, nodeID string, status model.ToolSyncNodeStatus) error {
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketTools)
		v := b.Get([]byte(id))
		if v == nil {
			return fmt.Errorf("tool %s not found", id)
		}
		var t model.ToolProgram
		if err := json.Unmarshal(v, &t); err != nil {
			return err
		}
		if t.SyncStatus == nil {
			t.SyncStatus = make(map[string]model.ToolSyncNodeStatus)
		}
		t.SyncStatus[nodeID] = status
		t.UpdatedAt = time.Now()
		data, err := json.Marshal(&t)
		if err != nil {
			return err
		}
		return b.Put([]byte(id), data)
	})
}

// ================= 系统组件分类管理 =================

func (s *Store) initDefaultCategories() error {
	cat, err := s.GetCategory("cat_generic")
	if err == nil && cat != nil {
		return nil
	}
	now := time.Now()
	genericCat := &model.ComponentCategory{
		ID:            "cat_generic",
		Name:          "Generic",
		Remark:        "通用 Linux 操作系统与底层硬件",
		DetectPattern: "",
		IsBuiltin:     true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	return s.SaveCategory(genericCat)
}

func (s *Store) SaveCategory(c *model.ComponentCategory) error {
	c.UpdatedAt = time.Now()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	if c.ID == "" {
		c.ID = fmt.Sprintf("cat_%d", time.Now().UnixNano())
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		return b.Put([]byte(c.ID), data)
	})
}

func (s *Store) GetCategory(id string) (*model.ComponentCategory, error) {
	var c *model.ComponentCategory
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		data := b.Get([]byte(id))
		if data == nil {
			return errors.New("category not found")
		}
		return json.Unmarshal(data, &c)
	})
	return c, err
}

func (s *Store) GetCategoryByName(name string) (*model.ComponentCategory, error) {
	var found *model.ComponentCategory
	trimmed := strings.ToLower(strings.TrimSpace(name))
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var c model.ComponentCategory
			if err := json.Unmarshal(v, &c); err == nil {
				if strings.ToLower(strings.TrimSpace(c.Name)) == trimmed {
					found = &c
					return nil
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, errors.New("category not found")
	}
	return found, nil
}

func (s *Store) ListCategories() ([]*model.ComponentCategory, error) {
	var list []*model.ComponentCategory
	err := s.view(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		if b == nil {
			return nil
		}
		return b.ForEach(func(k, v []byte) error {
			var c model.ComponentCategory
			if err := json.Unmarshal(v, &c); err == nil {
				list = append(list, &c)
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	// 确保 Generic 在首位，其余按创建时间升序排列
	sort.Slice(list, func(i, j int) bool {
		if list[i].IsBuiltin != list[j].IsBuiltin {
			return list[i].IsBuiltin
		}
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list, nil
}

func (s *Store) DeleteCategory(id string) error {
	cat, err := s.GetCategory(id)
	if err != nil {
		return err
	}
	if cat.IsBuiltin || strings.EqualFold(cat.Name, "Generic") {
		return errors.New("系统内置 Generic 分类禁止删除")
	}
	return s.update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketCategories)
		return b.Delete([]byte(id))
	})
}
