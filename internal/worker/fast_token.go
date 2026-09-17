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

// ParseFloatBytes 直接从 []byte 解析 float64，极大减少 string(b) 临时对象的堆分配
func ParseFloatBytes(b []byte) (float64, bool) {
	n := len(b)
	if n == 0 {
		return 0, false
	}

	// 快速通道：短纯整数和常见带1位小数的浮点数（如 "0", "12.3", "100.00"）
	// 先检查是否包含科学计数法或非常规格式
	hasDot := false
	dotPos := 0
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

	for i := start; i < n; i++ {
		c := b[i]
		if c >= '0' && c <= '9' {
			if !hasDot {
				intPart = intPart*10 + uint64(c-'0')
			} else {
				if fracDiv < 10000000000 { // 避免过长溢出
					fracPart = fracPart*10 + uint64(c-'0')
					fracDiv *= 10
				}
			}
		} else if c == '.' && !hasDot {
			hasDot = true
			dotPos = i
			_ = dotPos
		} else {
			canFast = false
			break
		}
	}

	if canFast {
		res := float64(intPart)
		if hasDot && fracDiv > 1 {
			res += float64(fracPart) / float64(fracDiv)
		}
		if isNeg {
			res = -res
		}
		return res, true
	}

	// 回退到 Go 标准库
	val, err := strconv.ParseFloat(string(b), 64)
	if err != nil {
		return 0, false
	}
	return val, true
}

// ParseIntBytes 直接从 []byte 解析 int64，零堆内存分配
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

	var res int64
	for i := start; i < n; i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		res = res*10 + int64(c-'0')
	}
	if isNeg {
		res = -res
	}
	return res, true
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
		// 三数取中避免极坏情况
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
		arr[mid], arr[right] = arr[right], arr[mid] // 将 pivot 暂存至右端

		// 分区
		i := left
		for j := left; j < right; j++ {
			if arr[j] <= pivot {
				arr[i], arr[j] = arr[j], arr[i]
				i++
			}
		}
		arr[i], arr[right] = arr[right], arr[i]

		if i == k {
			return arr[i]
		} else if i < k {
			left = i + 1
		} else {
			right = i - 1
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
	// 偶数个元素取中间两项平均
	m2 := QuickSelect(vals, mid)
	m1 := vals[0]
	for i := 0; i < mid; i++ {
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
