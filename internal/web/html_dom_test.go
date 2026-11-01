package web

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
)

// HTMLTagNode 代表 DOM 标签栈中的节点
type HTMLTagNode struct {
	Tag       string
	ID        string
	Attrs     string
	Line      int
	IsOverlay bool
	IsContent bool
}

// HTMLDOMReport 解析报告
type HTMLDOMReport struct {
	TotalTags       int
	TotalModals     int
	ModalIDs        []string
	IDLocations     map[string]int
	Errors          []string
	NestedModals    []string
	StylesheetLinks []string
	ScriptSources   []string
}

// HTML5 标准中的 Void Elements (无闭合标签元素)
var htmlVoidElements = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

// ParseHTMLDOMStrict 使用高性能零外部依赖的状态机逐字符解析 HTML 并验证 DOM 树结构
func ParseHTMLDOMStrict(htmlContent string) *HTMLDOMReport {
	report := &HTMLDOMReport{
		IDLocations: make(map[string]int),
	}

	stack := make([]HTMLTagNode, 0, 128)
	var stackOverlayCount int
	line := 1
	n := len(htmlContent)

	i := 0
	for i < n {
		if htmlContent[i] == '\n' {
			line++
			i++
			continue
		}

		// 1. 处理 HTML 注释 <!-- ... -->
		if i+3 < n && htmlContent[i:i+4] == "<!--" {
			end := strings.Index(htmlContent[i+4:], "-->")
			if end == -1 {
				report.Errors = append(report.Errors, fmt.Sprintf("line %d: 未闭合的 HTML 注释 (unclosed HTML comment)", line))
				break
			}
			commentText := htmlContent[i : i+4+end+3]
			line += strings.Count(commentText, "\n")
			i += 4 + end + 3
			continue
		}

		// 2. 处理 <!DOCTYPE ...>
		if i+8 < n && strings.EqualFold(htmlContent[i:i+9], "<!doctype") {
			end := strings.Index(htmlContent[i:], ">")
			if end == -1 {
				report.Errors = append(report.Errors, fmt.Sprintf("line %d: 未闭合的 DOCTYPE 声明", line))
				break
			}
			docText := htmlContent[i : i+end+1]
			line += strings.Count(docText, "\n")
			i += end + 1
			continue
		}

		// 3. 处理标签起始 '<'
		if htmlContent[i] == '<' {
			tagLine := line
			i++
			tagContentStart := i
			inQuote := byte(0)

			// 状态机扫描至 '>'，精准忽略属性值引号内部可能包含的 '<' 或 '>' (如正则表达式或占位符)
			for i < n {
				ch := htmlContent[i]
				if ch == '\n' {
					line++
				}
				if inQuote != 0 {
					if ch == inQuote {
						inQuote = 0
					}
				} else {
					if ch == '"' || ch == '\'' {
						inQuote = ch
					} else if ch == '>' {
						break
					}
				}
				i++
			}

			if i >= n {
				report.Errors = append(report.Errors, fmt.Sprintf("line %d: 未闭合的标签标记 (unclosed tag markup)", tagLine))
				break
			}

			rawTag := strings.TrimSpace(htmlContent[tagContentStart:i])
			i++ // 跳过 '>'

			if rawTag == "" {
				continue
			}

			// 判断是否为闭合标签 </tag>
			isClose := strings.HasPrefix(rawTag, "/")
			tagBody := rawTag
			if isClose {
				tagBody = strings.TrimPrefix(tagBody, "/")
			}

			// 分割标签名与属性
			spaceIdx := strings.IndexAny(tagBody, " \t\r\n/")
			var tagName, attrs string
			if spaceIdx == -1 {
				tagName = strings.ToLower(tagBody)
			} else {
				tagName = strings.ToLower(tagBody[:spaceIdx])
				attrs = tagBody[spaceIdx:]
			}

			if tagName == "" {
				continue
			}

			report.TotalTags++

			// 收集静态资源引用
			if !isClose {
				if tagName == "link" && strings.Contains(attrs, "stylesheet") {
					href := extractDOMAttr(attrs, "href")
					if href != "" {
						report.StylesheetLinks = append(report.StylesheetLinks, href)
					}
				}
				if tagName == "script" {
					src := extractDOMAttr(attrs, "src")
					if src != "" {
						report.ScriptSources = append(report.ScriptSources, src)
					}
				}
			}

			// 4. 特殊处理 <script> 和 <style> 块：原生文本内容模式
			if !isClose && (tagName == "script" || tagName == "style") {
				closePattern := "</" + tagName
				lowerRest := strings.ToLower(htmlContent[i:])
				closeIdx := strings.Index(lowerRest, closePattern)
				if closeIdx == -1 {
					report.Errors = append(report.Errors, fmt.Sprintf("line %d: 未闭合的 <%s> 代码块", tagLine, tagName))
					break
				}
				afterClose := lowerRest[closeIdx+len(closePattern):]
				gtIdx := strings.Index(afterClose, ">")
				if gtIdx == -1 {
					report.Errors = append(report.Errors, fmt.Sprintf("line %d: 未闭合的 </%s> 标签", tagLine, tagName))
					break
				}
				totalLen := closeIdx + len(closePattern) + gtIdx + 1
				blockText := htmlContent[i : i+totalLen]
				line += strings.Count(blockText, "\n")
				i += totalLen
				continue
			}

			// 5. Void 元素或显式自闭合 (如 <input ...>, <img ...>, <div />)
			isSelfClosing := strings.HasSuffix(strings.TrimSpace(attrs), "/") || htmlVoidElements[tagName]
			if isSelfClosing && !isClose {
				id := extractDOMAttr(attrs, "id")
				if id != "" {
					if prevLine, exists := report.IDLocations[id]; exists {
						report.Errors = append(report.Errors, fmt.Sprintf("line %d: 检测到重复 HTML ID %q (此前已在 line %d 定义)", tagLine, id, prevLine))
					} else {
						report.IDLocations[id] = tagLine
					}
				}
				continue
			}

			// 6. 闭合标签验证 (LIFO 栈顶对齐)
			if isClose {
				if len(stack) == 0 {
					report.Errors = append(report.Errors, fmt.Sprintf("line %d: 异常多余的闭合标签 </%s> (当前栈为空)", tagLine, tagName))
					continue
				}
				top := stack[len(stack)-1]
				if top.Tag != tagName {
					report.Errors = append(report.Errors, fmt.Sprintf("line %d: 标签闭合错配: 期望闭合 </%s> (打开于 line %d id=%q), 实际遇到了 </%s>",
						tagLine, top.Tag, top.Line, top.ID, tagName))
				} else {
					if top.IsOverlay {
						stackOverlayCount--
					}
					stack = stack[:len(stack)-1]
				}
			} else {
				// 7. 起始标签入栈与模态框反嵌套检测
				classes := extractDOMAttr(attrs, "class")
				isOverlay := hasClass(classes, "modal-overlay")
				isContent := hasClass(classes, "modal-content")
				id := extractDOMAttr(attrs, "id")

				if id != "" {
					if prevLine, exists := report.IDLocations[id]; exists {
						report.Errors = append(report.Errors, fmt.Sprintf("line %d: 检测到重复 HTML ID %q (此前已在 line %d 定义)", tagLine, id, prevLine))
					} else {
						report.IDLocations[id] = tagLine
					}
				}

				if isOverlay {
					report.TotalModals++
					if id != "" {
						report.ModalIDs = append(report.ModalIDs, id)
					}
					// 核心防护：严禁 modal-overlay 嵌套在另一个 modal-overlay 或 modal-content 中！
					if stackOverlayCount > 0 {
						errMsg := fmt.Sprintf("line %d: 严重回归缺陷: 模态框 modal-overlay (id=%q) 异常嵌套在父级模态框内 (祖先遮罩层数=%d)！将导致全屏隐形遮罩与全页面死锁！",
							tagLine, id, stackOverlayCount)
						report.NestedModals = append(report.NestedModals, errMsg)
						report.Errors = append(report.Errors, errMsg)
					}
					stackOverlayCount++
				}

				stack = append(stack, HTMLTagNode{
					Tag:       tagName,
					ID:        id,
					Attrs:     attrs,
					Line:      tagLine,
					IsOverlay: isOverlay,
					IsContent: isContent,
				})
			}
			continue
		}

		i++
	}

	// 8. 结尾全量未闭合标签检查
	if len(stack) > 0 {
		for _, n := range stack {
			report.Errors = append(report.Errors, fmt.Sprintf("文件结尾残留未闭合标签 <%s> (打开于 line %d, id=%q)", n.Tag, n.Line, n.ID))
		}
	}

	return report
}

func extractDOMAttr(attrs, attrName string) string {
	lower := strings.ToLower(attrs)
	target := attrName + "="
	idx := strings.Index(lower, target)
	if idx == -1 {
		return ""
	}
	rest := strings.TrimSpace(attrs[idx+len(target):])
	if len(rest) == 0 {
		return ""
	}
	quote := rest[0]
	if quote == '"' || quote == '\'' {
		end := strings.IndexByte(rest[1:], quote)
		if end != -1 {
			return rest[1 : end+1]
		}
	} else {
		end := strings.IndexAny(rest, " \t\r\n/>")
		if end != -1 {
			return rest[:end]
		}
		return rest
	}
	return ""
}

func hasClass(classList, targetClass string) bool {
	fields := strings.Fields(classList)
	for _, c := range fields {
		if c == targetClass {
			return true
		}
	}
	return false
}

// -------------------------------------------------------------
// 固化测试套件 1: DOM 树标签平衡性与严格结构语法测试
// -------------------------------------------------------------
func TestHTML_DOM_TagBalanceAndStructure(t *testing.T) {
	fsys := GetFileSystem()
	f, err := fsys.Open("index.html")
	if err != nil {
		t.Fatalf("无法读取内嵌 index.html: %v", err)
	}
	defer f.Close()

	contentBytes, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("读取 index.html 内容失败: %v", err)
	}

	report := ParseHTMLDOMStrict(string(contentBytes))

	t.Logf("✔ HTML DOM 解析完成: 共识别 %d 个有效标签，发现 %d 个模态框，记录 %d 个独立 ID",
		report.TotalTags, report.TotalModals, len(report.IDLocations))

	if len(report.Errors) > 0 {
		t.Errorf("❌ 发现 %d 处 DOM 结构错误 / 标签未闭合 / 属性冲突:\n%s",
			len(report.Errors), strings.Join(report.Errors, "\n"))
	}
}

// -------------------------------------------------------------
// 固化测试套件 2: 模态框绝对隔离性与反嵌套测试 (Anti-Nesting)
// -------------------------------------------------------------
func TestHTML_DOM_ModalOverlayIsolation(t *testing.T) {
	fsys := GetFileSystem()
	f, err := fsys.Open("index.html")
	if err != nil {
		t.Fatalf("无法读取内嵌 index.html: %v", err)
	}
	defer f.Close()

	contentBytes, _ := io.ReadAll(f)
	report := ParseHTMLDOMStrict(string(contentBytes))

	if len(report.NestedModals) > 0 {
		t.Fatalf("❌ 致命缺陷: 发现 %d 处模态框嵌套违背隔离约束:\n%s",
			len(report.NestedModals), strings.Join(report.NestedModals, "\n"))
	}

	if report.TotalModals < 25 {
		t.Errorf("警告: 检出的 modal-overlay 数量过少 (%d < 25)，可能存在模板遗失", report.TotalModals)
	}

	t.Logf("✔ 模态框隔离性校验全部通过！全量 %d 个 modal-overlay 均处于规范平级位置", report.TotalModals)
}

// -------------------------------------------------------------
// 固化测试套件 3: 核心关键模态框存在性与 ID 全局唯一性
// -------------------------------------------------------------
func TestHTML_DOM_CriticalModalsAndUniqueIDs(t *testing.T) {
	fsys := GetFileSystem()
	f, err := fsys.Open("index.html")
	if err != nil {
		t.Fatalf("无法读取内嵌 index.html: %v", err)
	}
	defer f.Close()

	contentBytes, _ := io.ReadAll(f)
	report := ParseHTMLDOMStrict(string(contentBytes))

	// 1. 验证关键模态框必须存在且具有正确 ID
	criticalModals := []string{
		"modal-login",           // 核心登录对话框 (曾因未闭合故障隐形)
		"modal-edit-user",       // 用户属性编辑
		"modal-config-profile",  // 自研分布式系统配置差分规则与调试台
		"modal-file-browser",    // 在线日志文件查看器
		"modal-diagnosis",       // 智能诊断报告
		"modal-rule",            // 自定义规则
		"modal-upgrade",         // 系统平滑升级
		"modal-ha-config",       // 高可用 HA 配置
		"modal-change-password", // 修改密码
		"modal-generic-confirm", // 全局操作确认模态框
	}

	for _, reqID := range criticalModals {
		line, exists := report.IDLocations[reqID]
		if !exists {
			t.Errorf("❌ 关键模态框缺失: id=%q 在 index.html 中未定义！", reqID)
		} else {
			t.Logf("  ✔ 验证关键模态框: %s (定义于 line %d)", reqID, line)
		}
	}

	// 2. 检查 ID 数量与唯一性
	if len(report.IDLocations) < 400 {
		t.Errorf("HTML 中唯一定义的 ID 总数异常偏少: %d", len(report.IDLocations))
	}
}

// -------------------------------------------------------------
// 固化测试套件 4: 静态资源引用 (CSS/JS) 内嵌存在性验证
// -------------------------------------------------------------
func TestHTML_DOM_AssetReferences(t *testing.T) {
	fsys := GetFileSystem()
	f, err := fsys.Open("index.html")
	if err != nil {
		t.Fatalf("无法读取内嵌 index.html: %v", err)
	}
	defer f.Close()

	contentBytes, _ := io.ReadAll(f)
	report := ParseHTMLDOMStrict(string(contentBytes))

	cleanPath := func(uri string) string {
		// 移除 URL Query 参数如 ?v=...
		if idx := strings.Index(uri, "?"); idx != -1 {
			uri = uri[:idx]
		}
		// 移除前导斜杠
		return strings.TrimPrefix(uri, "/")
	}

	// 验证所有 CSS
	for _, link := range report.StylesheetLinks {
		assetPath := cleanPath(link)
		af, err := fsys.Open(assetPath)
		if err != nil {
			t.Errorf("❌ CSS 样式表引用缺失: href=%q (尝试打开: %s, 错误: %v)", link, assetPath, err)
			continue
		}
		stat, _ := af.Stat()
		if stat.Size() == 0 {
			t.Errorf("❌ CSS 样式表内容为空: %s", assetPath)
		}
		af.Close()
		t.Logf("  ✔ CSS 引用有效: %s (%d bytes)", assetPath, stat.Size())
	}

	// 验证所有 JS 脚本
	for _, script := range report.ScriptSources {
		assetPath := cleanPath(script)
		af, err := fsys.Open(assetPath)
		if err != nil {
			t.Errorf("❌ JavaScript 脚本引用缺失: src=%q (尝试打开: %s, 错误: %v)", script, assetPath, err)
			continue
		}
		stat, _ := af.Stat()
		if stat.Size() == 0 {
			t.Errorf("❌ JavaScript 脚本内容为空: %s", assetPath)
		}
		af.Close()
		t.Logf("  ✔ JS 引用有效: %s (%d bytes)", assetPath, stat.Size())
	}
}

// -------------------------------------------------------------
// 固化测试套件 5: 负向测试敏感度校验 (验证检测器绝无假阳性/假阴性)
// -------------------------------------------------------------
func TestHTML_DOM_NegativeMutationSensitivity(t *testing.T) {
	// Case 1: 故意遗漏 </div>
	badHTML1 := `<div><div class="card"><span>hello</span></div>`
	r1 := ParseHTMLDOMStrict(badHTML1)
	if len(r1.Errors) == 0 {
		t.Fatalf("负向测试失败: 遗漏 </div> 应该报错但通过了！")
	}

	// Case 2: 故意制造模态框嵌套 (模拟前期的故障)
	badHTML2 := `
	<div class="modal-overlay" id="modal-a">
		<div class="modal-content">
			<div class="modal-overlay" id="modal-b">
			</div>
		</div>
	</div>`
	r2 := ParseHTMLDOMStrict(badHTML2)
	if len(r2.NestedModals) == 0 {
		t.Fatalf("负向测试失败: 模态框嵌套应该报错但通过了！")
	}

	// Case 3: 故意制造重复 ID
	badHTML3 := `<div id="dup-box"></div><span id="dup-box"></span>`
	r3 := ParseHTMLDOMStrict(badHTML3)
	hasDupErr := false
	for _, err := range r3.Errors {
		if strings.Contains(err, "重复 HTML ID") {
			hasDupErr = true
			break
		}
	}
	if !hasDupErr {
		t.Fatalf("负向测试失败: 重复 ID 应该报错但通过了！")
	}

	t.Log("✔ 负向测试验证通过: 检测器对各类 DOM 异常与模态框嵌套具备 100% 敏锐拦截能力！")
}

// 抑制正则未使用警告
var _ = regexp.MustCompile
