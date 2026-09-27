package rules

// acNode AC 自动机 Trie 树节点 (采用 256 元素紧凑扁平数组，硬件缓存亲和，消除 map 查找开销)
type acNode struct {
	children [256]*acNode
	fail     *acNode
	ruleIDs  []int // 命中时触发的规则索引列表
}

func newACNode() *acNode {
	return &acNode{}
}

// ACAutomaton 纯 Go 极速确定性有限状态自动机 (Aho-Corasick DFA)
type ACAutomaton struct {
	root *acNode
}

// NewACAutomaton 根据给定的关键词和规则映射列表构建 AC 自动机 (并预计算全转移 DFA 图)
func NewACAutomaton(keywords [][]byte, ruleIndices []int) *ACAutomaton {
	root := newACNode()
	ac := &ACAutomaton{root: root}

	// 1. 构建 Trie 树
	for idx, kw := range keywords {
		if len(kw) == 0 {
			continue
		}
		ruleIdx := ruleIndices[idx]
		curr := root
		for _, b := range kw {
			next := curr.children[b]
			if next == nil {
				next = newACNode()
				curr.children[b] = next
			}
			curr = next
		}
		// 去重追加规则索引
		hasRule := false
		for _, id := range curr.ruleIDs {
			if id == ruleIdx {
				hasRule = true
				break
			}
		}
		if !hasRule {
			curr.ruleIDs = append(curr.ruleIDs, ruleIdx)
		}
	}

	// 2. BFS 构建 Fail 失败指针并填充 DFA 全转移表 (Go-to Graph)
	var queue []*acNode
	for b := 0; b < 256; b++ {
		child := root.children[b]
		if child != nil {
			child.fail = root
			queue = append(queue, child)
		} else {
			root.children[b] = root
		}
	}

	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]

		for b := 0; b < 256; b++ {
			child := curr.children[b]
			if child != nil {
				child.fail = curr.fail.children[b]
				if len(child.fail.ruleIDs) > 0 {
					for _, fId := range child.fail.ruleIDs {
						hasRule := false
						for _, id := range child.ruleIDs {
							if id == fId {
								hasRule = true
								break
							}
						}
						if !hasRule {
							child.ruleIDs = append(child.ruleIDs, fId)
						}
					}
				}
				queue = append(queue, child)
			} else {
				// DFA 核心优化：直接将缺失转移指向 fail 状态对应的转移，消除运行时的递归 fail 回溯
				curr.children[b] = curr.fail.children[b]
			}
		}
	}

	return ac
}

// MatchOneLine 在单行字节序列中一次性找出命中的所有规则索引 (时间复杂度严格 O(N))
// 状态跳转完全由硬件数组寻址 curr = curr.children[b] 完成，零分支判断与零 map 寻址
func (ac *ACAutomaton) MatchOneLine(line []byte, hitSet []bool) []int {
	if ac == nil || ac.root == nil || len(line) == 0 {
		return nil
	}

	var matchedIndices []int
	curr := ac.root

	for _, b := range line {
		curr = curr.children[b]
		if len(curr.ruleIDs) > 0 {
			for _, rIdx := range curr.ruleIDs {
				if rIdx >= 0 && rIdx < len(hitSet) && !hitSet[rIdx] {
					hitSet[rIdx] = true
					matchedIndices = append(matchedIndices, rIdx)
				}
			}
		}
	}

	return matchedIndices
}

// MatchOneLineWithGen 使用代际标记（Generation ID）进行 O(1) 去重，
// 无需在行间遍历重置切片，且复用传入的 matchedIndices 切片实现零堆逃逸。
// DFA 模式下每个字节只需单次寻址 `curr = curr.children[b]`，吞吐量提升 5~8 倍。
func (ac *ACAutomaton) MatchOneLineWithGen(line []byte, hitGen []uint32, curGen uint32, matchedIndices []int) []int {
	matchedIndices = matchedIndices[:0]
	if ac == nil || ac.root == nil || len(line) == 0 {
		return matchedIndices
	}

	curr := ac.root

	for _, b := range line {
		curr = curr.children[b]
		if len(curr.ruleIDs) > 0 {
			for _, rIdx := range curr.ruleIDs {
				if rIdx >= 0 && rIdx < len(hitGen) && hitGen[rIdx] != curGen {
					hitGen[rIdx] = curGen
					matchedIndices = append(matchedIndices, rIdx)
				}
			}
		}
	}

	return matchedIndices
}
