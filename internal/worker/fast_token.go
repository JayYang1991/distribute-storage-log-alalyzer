package worker

import (
	"bytes"
	"math"
	"strconv"
)

// FastSplitFields 将字节切片按照空白符（空格、制表符、回车换行）切分为子切片，零堆内存分配
// 结果复用调用方传入的 buffer 切片 dst，若容量不足则追加
func FastSplitFields(data []byte, dst [][]byte) [][]byte {
	dst = dst[:0]
	n := len(data)
	i := 0
	for i < n {
		// 跳过空白字符
		for i < n && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		// 寻找当前单词末尾
		for i < n && data[i] != ' ' && data[i] != '\t' && data[i] != '\r' && data[i] != '\n' {
			i++
		}
		dst = append(dst, data[start:i])
	}
	return dst
}

// FastSplitFieldsN 最多切分 maxFields 个字段，返回子切片及停止扫描处的 byte 索引
func FastSplitFieldsN(data []byte, dst [][]byte, maxFields int) ([][]byte, int) {
	dst = dst[:0]
	n := len(data)
	i := 0
	for i < n {
		for i < n && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && data[i] != ' ' && data[i] != '\t' && data[i] != '\r' && data[i] != '\n' {
			i++
		}
		dst = append(dst, data[start:i])
		if maxFields > 0 && len(dst) == maxFields {
			return dst, i
		}
	}
	return dst, i
}

// FastSplitFieldsRest 从指定索引继续切分剩余字段
func FastSplitFieldsRest(data []byte, dst [][]byte, startIdx int) [][]byte {
	n := len(data)
	i := startIdx
	for i < n {
		for i < n && (data[i] == ' ' || data[i] == '\t' || data[i] == '\r' || data[i] == '\n') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && data[i] != ' ' && data[i] != '\t' && data[i] != '\r' && data[i] != '\n' {
			i++
		}
		dst = append(dst, data[start:i])
	}
	return dst
}

// ParseFloatBytes 直接从 []byte 解析 float64，极大减少 string(b) 临时对象的堆分配
func ParseFloatBytes(b []byte) (float64, bool) {
	n := len(b)
	if n == 0 {
		return 0, false
	}
	if n == 4 && b[0] == '0' && b[1] == '.' && b[2] == '0' && b[3] == '0' {
		return 0.0, true
	}
	if n == 1 && b[0] == '0' {
		return 0.0, true
	}

	// 快速通道：短纯整数和常见带小数的浮点数（如 "0", "12.3", "100.00"）
	hasDot := false
	isNeg := false
	start := 0
	if b[0] == '-' {
		isNeg = true
		start = 1
	} else if b[0] == '+' {
		start = 1
	}
	if start >= n {
		return 0, false
	}

	canFast := true
	var intPart uint64
	var fracPart uint64
	var fracDiv uint64 = 1
	digitCount := 0
	fracDigits := 0

	const maxUint64Safe = (math.MaxUint64 - 9) / 10

	for i := start; i < n; i++ {
		c := b[i]
		if c >= '0' && c <= '9' {
			digitCount++
			if !hasDot {
				if intPart > maxUint64Safe {
					canFast = false
					break
				}
				intPart = intPart*10 + uint64(c-'0')
			} else {
				fracDigits++
				if fracDigits > 9 { // 超过 9 位小数，为保证高精度，回退到标准库
					canFast = false
					break
				}
				fracPart = fracPart*10 + uint64(c-'0')
				fracDiv *= 10
			}
		} else if c == '.' && !hasDot {
			hasDot = true
		} else {
			canFast = false
			break
		}
	}

	// 必须至少包含一个数字（如 "." 或 "-." 不是有效数字）
	if digitCount == 0 {
		return 0, false
	}

	if canFast {
		res := float64(intPart)
		if hasDot && fracDiv > 1 {
			res += float64(fracPart) / float64(fracDiv)
		}
		if isNeg {
			res = -res
		}
		if math.IsNaN(res) || math.IsInf(res, 0) {
			return 0, false
		}
		return res, true
	}

	// 回退到 Go 标准库
	val, err := strconv.ParseFloat(string(b), 64)
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return 0, false
	}
	return val, true
}

// ParseIntBytes 直接从 []byte 解析 int64，零堆内存分配，具备严格越界溢出防护
func ParseIntBytes(b []byte) (int64, bool) {
	n := len(b)
	if n == 0 {
		return 0, false
	}
	isNeg := false
	start := 0
	if b[0] == '-' {
		isNeg = true
		start = 1
	} else if b[0] == '+' {
		start = 1
	}
	if start >= n {
		return 0, false
	}

	digitCount := 0
	var acc uint64
	var maxAbs uint64
	if isNeg {
		maxAbs = 1 << 63
	} else {
		maxAbs = math.MaxInt64
	}
	cutoff := maxAbs / 10
	maxLast := maxAbs % 10

	for i := start; i < n; i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		digitCount++
		d := uint64(c - '0')
		if acc > cutoff || (acc == cutoff && d > maxLast) {
			return 0, false // 溢出防护
		}
		acc = acc*10 + d
	}
	if digitCount == 0 {
		return 0, false
	}
	if isNeg {
		if acc == 1<<63 {
			return math.MinInt64, true
		}
		return -int64(acc), true
	}
	return int64(acc), true
}

// BytesEqualFold 快速判断两个 ASCII 字节切片在忽略大小写时是否相等（零分配）
func BytesEqualFold(s1, s2 []byte) bool {
	if len(s1) != len(s2) {
		return false
	}
	for i := 0; i < len(s1); i++ {
		c1 := s1[i]
		c2 := s2[i]
		if c1 == c2 {
			continue
		}
		if c1 >= 'A' && c1 <= 'Z' {
			c1 += 'a' - 'A'
		}
		if c2 >= 'A' && c2 <= 'Z' {
			c2 += 'a' - 'A'
		}
		if c1 != c2 {
			return false
		}
	}
	return true
}

// BytesHasPrefixFold 快速判断字节切片前缀（忽略大小写，零分配）
func BytesHasPrefixFold(s, prefix []byte) bool {
	if len(s) < len(prefix) {
		return false
	}
	return BytesEqualFold(s[:len(prefix)], prefix)
}

// BytesTrim 移除首尾空白字符
func BytesTrim(b []byte) []byte {
	return bytes.Trim(b, " \t\r\n")
}

// QuickSelect 求切片中第 k 小的元素（0-indexed），平均时间复杂度 O(N)，原地分区零内存分配
// 采用 3-way partition (Dutch National Flag) 算法，彻底消灭大量重复元素场景下的 O(N²) 退化问题
func QuickSelect(arr []float64, k int) float64 {
	if len(arr) == 0 {
		return 0
	}
	if k < 0 {
		k = 0
	}
	if k >= len(arr) {
		k = len(arr) - 1
	}

	left := 0
	right := len(arr) - 1

	for left <= right {
		if left == right {
			return arr[left]
		}
		// 三数取中选择 pivot 避免有序极端情况
		mid := left + (right-left)/2
		if arr[mid] < arr[left] {
			arr[left], arr[mid] = arr[mid], arr[left]
		}
		if arr[right] < arr[left] {
			arr[left], arr[right] = arr[right], arr[left]
		}
		if arr[right] < arr[mid] {
			arr[mid], arr[right] = arr[right], arr[mid]
		}
		pivot := arr[mid]

		// 3-way 分区:
		// [left, lt-1] < pivot
		// [lt, i-1] == pivot
		// [gt+1, right] > pivot
		lt := left
		gt := right
		i := left
		for i <= gt {
			if arr[i] < pivot {
				arr[lt], arr[i] = arr[i], arr[lt]
				lt++
				i++
			} else if arr[i] > pivot {
				arr[i], arr[gt] = arr[gt], arr[i]
				gt--
			} else {
				i++
			}
		}

		if k < lt {
			right = lt - 1
		} else if k > gt {
			left = gt + 1
		} else {
			return arr[k]
		}
	}

	return arr[k]
}

// FastMedian 使用快速选择算法在平均 O(N) 时间内计算中位数
func FastMedian(vals []float64) float64 {
	n := len(vals)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return vals[0]
	}
	if n == 2 {
		return (vals[0] + vals[1]) / 2.0
	}

	mid := n / 2
	if n%2 == 1 {
		return QuickSelect(vals, mid)
	}
	// 偶数个元素取中间两项平均 (安全支持负数与重复值)
	m2 := QuickSelect(vals, mid)
	m1 := vals[0]
	for i := 1; i < mid; i++ {
		if vals[i] > m1 {
			m1 = vals[i]
		}
	}
	return (m1 + m2) / 2.0
}

// Top2SwingPicker 在 O(1) 空间和 O(K) 时间内从分桶的所有指标中挑选波动最大的 Top 2 索引
type Top2SwingPicker struct {
	top1Idx   int
	top1Swing float64
	top2Idx   int
	top2Swing float64
}

func NewTop2SwingPicker() Top2SwingPicker {
	return Top2SwingPicker{
		top1Idx:   -1,
		top1Swing: -math.MaxFloat64,
		top2Idx:   -1,
		top2Swing: -math.MaxFloat64,
	}
}

// Consider 考虑一个候选点及其波动分值
func (p *Top2SwingPicker) Consider(idx int, swing float64) {
	if idx == p.top1Idx {
		if swing > p.top1Swing {
			p.top1Swing = swing
		}
		return
	}
	if idx == p.top2Idx {
		if swing > p.top2Swing {
			p.top2Swing = swing
		}
		return
	}

	if swing > p.top1Swing {
		p.top2Idx = p.top1Idx
		p.top2Swing = p.top1Swing
		p.top1Idx = idx
		p.top1Swing = swing
	} else if swing > p.top2Swing {
		p.top2Idx = idx
		p.top2Swing = swing
	}
}

// Collect 将挑出的有效索引写入 map 中
func (p *Top2SwingPicker) Collect(selectedMap map[int]struct{}) {
	if p.top1Idx >= 0 {
		selectedMap[p.top1Idx] = struct{}{}
	}
	if p.top2Idx >= 0 && p.top2Idx != p.top1Idx {
		selectedMap[p.top2Idx] = struct{}{}
	}
}
