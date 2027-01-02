package report

import (
	"encoding/base64"
	"fmt"
	"html"
	"regexp"
	"strings"
)

var (
	inlineCodeRe = regexp.MustCompile("`([^`]+)`")
	boldRe       = regexp.MustCompile(`\*\*([^*]+)\*\*`)
)

func renderInlineHTML(raw string) string {
	esc := html.EscapeString(raw)
	esc = inlineCodeRe.ReplaceAllString(esc, "<code>$1</code>")
	esc = boldRe.ReplaceAllString(esc, "<strong>$1</strong>")
	return esc
}

// RenderHTML renders a self-contained single-file HTML report with strict XSS escaping,
// embedded CSS, collapsible log evidence blocks, and base64-inlined images.
func RenderHTML(doc *Document) string {
	if doc == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>` + html.EscapeString(doc.Title) + `</title>
<style>
  :root { color-scheme: light dark; }
  body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif; line-height: 1.6; max-width: 960px; margin: 0 auto; padding: 24px 20px 60px; color: #1e293b; background: #f8fafc; }
  .sheet { background: #ffffff; border: 1px solid #e2e8f0; border-radius: 12px; padding: 28px 32px; box-shadow: 0 2px 8px rgba(15,23,42,0.05); }
  h1 { font-size: 24px; margin: 0 0 12px; border-bottom: 2px solid #e2e8f0; padding-bottom: 8px; }
  h2 { font-size: 19px; margin: 24px 0 10px; color: #0f172a; }
  h3 { font-size: 16px; margin: 18px 0 8px; color: #334155; }
  h4 { font-size: 14px; margin: 14px 0 6px; color: #475569; }
  p { margin: 8px 0; }
  ul { margin: 6px 0 10px 22px; padding: 0; }
  li { margin: 3px 0; }
  code { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 0.9em; background: #f1f5f9; padding: 1px 5px; border-radius: 4px; }
  pre { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12.5px; background: #0f172a; color: #e2e8f0; padding: 12px 14px; border-radius: 8px; overflow-x: auto; white-space: pre; line-height: 1.45; margin: 8px 0; }
  details.evidence { border: 1px solid #cbd5e1; border-left: 4px solid #2563eb; border-radius: 8px; margin: 12px 0; background: #f8fafc; overflow: hidden; }
  details.evidence summary { cursor: pointer; padding: 8px 12px; font-size: 12.5px; font-weight: 600; color: #1e3a8a; background: #eff6ff; }
  details.evidence pre { margin: 0; border-radius: 0; }
  figure.chat-image { margin: 14px 0; padding: 12px; border: 1px solid #e2e8f0; border-radius: 8px; background: #ffffff; text-align: center; }
  figure.chat-image img { max-width: 100%; height: auto; border-radius: 6px; border: 1px solid #e2e8f0; }
  figure.chat-image figcaption { font-size: 12px; color: #64748b; margin-top: 8px; text-align: left; }
  table { border-collapse: collapse; width: 100%; margin: 12px 0; font-size: 13px; }
  th, td { border: 1px solid #cbd5e1; padding: 6px 10px; text-align: left; }
  th { background: #f1f5f9; font-weight: 600; }
  .warnings { margin-top: 24px; border: 1px solid #f59e0b; border-left: 4px solid #d97706; background: #fffbeb; border-radius: 8px; padding: 12px 16px; color: #92400e; font-size: 13px; }
  .meta { font-size: 12px; color: #64748b; margin-bottom: 16px; }
</style>
</head>
<body><div class="sheet">
`)
	if doc.JobID != "" {
		b.WriteString(fmt.Sprintf(`<div class="meta">任务编号：%s</div>`+"\n", html.EscapeString(doc.JobID)))
	}

	listTag := ""
	closeList := func() {
		if listTag != "" {
			b.WriteString("</" + listTag + ">\n")
			listTag = ""
		}
	}

	for _, blk := range doc.Blocks {
		if blk.Kind != BlockBullet && blk.Kind != BlockOrderedItem {
			closeList()
		}
		switch blk.Kind {
		case BlockHeading:
			lvl := blk.Level
			if lvl < 1 {
				lvl = 1
			}
			if lvl > 6 {
				lvl = 6
			}
			b.WriteString(fmt.Sprintf("<h%d>%s</h%d>\n", lvl, renderInlineHTML(blk.Text), lvl))
		case BlockParagraph:
			b.WriteString("<p>" + renderInlineHTML(blk.Text) + "</p>\n")
		case BlockBullet:
			if listTag != "ul" {
				closeList()
				b.WriteString("<ul>\n")
				listTag = "ul"
			}
			styleAttr := ""
			if blk.Level > 0 {
				styleAttr = fmt.Sprintf(` style="margin-left:%dpx"`, blk.Level*18)
			}
			b.WriteString("<li" + styleAttr + ">" + renderInlineHTML(blk.Text) + "</li>\n")
		case BlockOrderedItem:
			if listTag != "ol" {
				closeList()
				b.WriteString("<ol>\n")
				listTag = "ol"
			}
			styleAttr := ""
			if blk.Level > 0 {
				styleAttr = fmt.Sprintf(` style="margin-left:%dpx"`, blk.Level*18)
			}
			b.WriteString("<li" + styleAttr + ">" + renderInlineHTML(blk.Text) + "</li>\n")
		case BlockQuote:
			b.WriteString(`<blockquote style="margin:8px 0;padding:8px 12px;border-left:4px solid #3b82f6;background:#f8fafc;color:#475569;">` + renderInlineHTML(blk.Text) + "</blockquote>\n")
		case BlockHR:
			b.WriteString(`<hr style="border:none;border-top:1px solid #cbd5e1;margin:14px 0;">` + "\n")
		case BlockCode:
			b.WriteString("<pre><code>" + html.EscapeString(blk.Text) + "</code></pre>\n")
		case BlockTable:
			b.WriteString("<table>\n")
			for rIdx, row := range blk.Rows {
				tag := "td"
				if rIdx == 0 {
					tag = "th"
				}
				b.WriteString("<tr>")
				for _, c := range row {
					b.WriteString("<" + tag + ">" + renderInlineHTML(c) + "</" + tag + ">")
				}
				b.WriteString("</tr>\n")
			}
			b.WriteString("</table>\n")
		case BlockEvidence:
			ev := blk.Evidence
			if ev == nil {
				continue
			}
			sha := ""
			if ev.SHA256Short != "" {
				sha = " · sha256:" + html.EscapeString(ev.SHA256Short)
			}
			body := ev.Content
			if ev.TruncatedLines > 0 {
				body += fmt.Sprintf("\n... (truncated %d lines)", ev.TruncatedLines)
			}
			b.WriteString(fmt.Sprintf(`<details class="evidence" open><summary>证据 %s · %s:%d-%d%s</summary><pre><code>%s</code></pre></details>`+"\n",
				html.EscapeString(ev.ID),
				html.EscapeString(ev.File),
				ev.LineStart, ev.LineEnd,
				sha,
				html.EscapeString(body),
			))
		case BlockImage:
			img := blk.Image
			if img == nil {
				continue
			}
			dataURI := fmt.Sprintf("data:%s;base64,%s", html.EscapeString(img.MimeType), base64.StdEncoding.EncodeToString(img.Data))
			caption := fmt.Sprintf("<strong>%s</strong> %s", html.EscapeString(img.ImageID), html.EscapeString(img.Caption))
			if img.SenderName != "" {
				caption += " · 发送人：" + html.EscapeString(img.SenderName)
			}
			if img.VisionSummary != "" {
				caption += "<br>视觉摘要：" + html.EscapeString(img.VisionSummary)
			}
			b.WriteString(fmt.Sprintf(`<figure class="chat-image"><img src="%s" alt="%s"><figcaption>%s</figcaption></figure>`+"\n",
				dataURI, html.EscapeString(img.Caption), caption))
		}
	}
	closeList()

	if len(doc.Warnings) > 0 {
		b.WriteString(`<div class="warnings"><strong>装配告警</strong><ul>` + "\n")
		for _, w := range doc.Warnings {
			b.WriteString("<li>" + html.EscapeString(w) + "</li>\n")
		}
		b.WriteString("</ul></div>\n")
	}

	b.WriteString("</div></body></html>\n")
	return b.String()
}
