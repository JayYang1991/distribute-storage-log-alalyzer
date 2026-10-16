package ai

import (
	"fmt"
	"strings"
)

// StreamLoopDetector 用于检测大语言模型 (LLM) 流式输出中的自回归解码退化死循环 (Repetition Degeneration)
type StreamLoopDetector struct {
	window          []rune
	maxWindow       int
	minPeriod       int
	minRepeat       int
	minUniqChars    int
	triggered       bool
	detectedLoopLen int
	detectedTotalLen int
	repeatedPattern string
}

// NewStreamLoopDetector 创建一个新的流式死循环检测器
func NewStreamLoopDetector() *StreamLoopDetector {
	return &StreamLoopDetector{
		window:       make([]rune, 0, 2048),
		maxWindow:    2048,
		minPeriod:    15, // 周期长度至少 15 个字符 (过滤短标记重复)
		minRepeat:    3,  // 至少连续重复 3 次完整周期
		minUniqChars: 4,  // 周期内至少有 4 个不同字符 (避免分割线如 ------------ 误触发)
	}
}

// Feed 传入新接收到的增量 chunk，检测是否触发死循环。
// 若检测到重复死循环，返回 (isLoop, alertMsg)。
func (d *StreamLoopDetector) Feed(chunk string) (bool, string) {
	if d.triggered || chunk == "" {
		return d.triggered, ""
	}

	runes := []rune(chunk)
	d.window = append(d.window, runes...)
	if len(d.window) > d.maxWindow {
		d.window = d.window[len(d.window)-d.maxWindow:]
	}

	wLen := len(d.window)
	maxL := wLen / d.minRepeat
	if maxL < d.minPeriod {
		return false, ""
	}

	// 逆向遍历周期 L (优先匹配较长语义段落)
	for l := maxL; l >= d.minPeriod; l-- {
		totalLen := l * d.minRepeat
		startIdx := wLen - totalLen

		// 检查 suffix 是否满足以 l 为周期的重复
		isPeriodic := true
		for i := 0; i < (d.minRepeat-1)*l; i++ {
			if d.window[startIdx+i] != d.window[startIdx+i+l] {
				isPeriodic = false
				break
			}
		}

		if !isPeriodic {
			continue
		}

		// 周期性成立，进一步检查该周期的信息熵/字符多样性，排除纯标点/空格/分割线 (如 "----------------")
		uniq := make(map[rune]struct{}, d.minUniqChars)
		for i := 0; i < l; i++ {
			uniq[d.window[startIdx+i]] = struct{}{}
			if len(uniq) >= d.minUniqChars {
				break
			}
		}

		if len(uniq) >= d.minUniqChars {
			d.triggered = true
			d.detectedLoopLen = l
			d.detectedTotalLen = totalLen
			repeatedSample := string(d.window[startIdx : startIdx+l])
			d.repeatedPattern = repeatedSample
			if len([]rune(repeatedSample)) > 30 {
				repeatedSample = string([]rune(repeatedSample)[:30]) + "..."
			}
			// 移除多余换行以便提示美观
			repeatedSample = strings.ReplaceAll(repeatedSample, "\n", " ")

			alert := fmt.Sprintf(
				"\n\n> ⚠️ **[系统提示]** 检测到大模型输出陷入自回归解码退化死循环 (检测到重复模式: %q 已连续生成 %d 次)，系统已自动熔断截断流，保护系统算力并防止界面刷屏。",
				repeatedSample, d.minRepeat,
			)
			return true, alert
		}
	}

	return false, ""
}

// IsTriggered 返回是否已经触发过熔断
func (d *StreamLoopDetector) IsTriggered() bool {
	return d.triggered
}

// TrimRedundantRunesCount 返回需要从输出末尾裁掉的冗余重复 Rune 数量 (保留第 1 次出现，裁剪后续冗余迭代)
func (d *StreamLoopDetector) TrimRedundantRunesCount() int {
	if !d.triggered || d.detectedLoopLen <= 0 {
		return 0
	}
	return (d.minRepeat - 1) * d.detectedLoopLen
}

// TrimAllLoopRunesCount 返回需要裁掉的整个循环周期（包含第 1 次出现）的 Rune 数量
func (d *StreamLoopDetector) TrimAllLoopRunesCount() int {
	if !d.triggered || d.detectedTotalLen <= 0 {
		return 0
	}
	return d.detectedTotalLen
}

// GetRepeatedPattern 返回触发死循环的原始特征片段
func (d *StreamLoopDetector) GetRepeatedPattern() string {
	return d.repeatedPattern
}
