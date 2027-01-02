package report

import (
	"fmt"
	"strings"
)

// RenderMarkdown renders a hydrated Document back into clean Markdown with verbatim
// evidence blocks, relative image links, and an optional warnings appendix.
func RenderMarkdown(doc *Document) string {
	if doc == nil {
		return ""
	}
	var b strings.Builder
	for _, blk := range doc.Blocks {
		switch blk.Kind {
		case BlockHeading:
			lvl := blk.Level
			if lvl < 1 {
				lvl = 1
			}
			if lvl > 6 {
				lvl = 6
			}
			b.WriteString(strings.Repeat("#", lvl) + " " + blk.Text + "\n\n")
		case BlockParagraph:
			b.WriteString(blk.Text + "\n\n")
		case BlockBullet:
			indent := strings.Repeat("  ", blk.Level)
			b.WriteString(indent + "- " + blk.Text + "\n")
		case BlockOrderedItem:
			indent := strings.Repeat("  ", blk.Level)
			num := blk.OrderNum
			if num <= 0 {
				num = 1
			}
			b.WriteString(fmt.Sprintf("%s%d. %s\n", indent, num, blk.Text))
		case BlockQuote:
			b.WriteString("> " + blk.Text + "\n\n")
		case BlockHR:
			b.WriteString("---\n\n")
		case BlockCode:
			b.WriteString("```" + blk.Lang + "\n")
			b.WriteString(blk.Text)
			if !strings.HasSuffix(blk.Text, "\n") && blk.Text != "" {
				b.WriteString("\n")
			}
			b.WriteString("```\n\n")
		case BlockTable:
			for rIdx, row := range blk.Rows {
				b.WriteString("| " + strings.Join(row, " | ") + " |\n")
				if rIdx == 0 {
					seps := make([]string, len(row))
					for i := range seps {
						seps[i] = "---"
					}
					b.WriteString("| " + strings.Join(seps, " | ") + " |\n")
				}
			}
			b.WriteString("\n")
		case BlockEvidence:
			ev := blk.Evidence
			if ev == nil {
				continue
			}
			b.WriteString(fmt.Sprintf("> **证据 `%s`** · `%s:%d-%d`", ev.ID, ev.File, ev.LineStart, ev.LineEnd))
			if ev.SHA256Short != "" {
				b.WriteString(fmt.Sprintf(" · `sha256:%s`", ev.SHA256Short))
			}
			b.WriteString("\n\n```log\n")
			b.WriteString(ev.Content)
			if !strings.HasSuffix(ev.Content, "\n") && ev.Content != "" {
				b.WriteString("\n")
			}
			if ev.TruncatedLines > 0 {
				b.WriteString(fmt.Sprintf("... (truncated %d lines)\n", ev.TruncatedLines))
			}
			b.WriteString("```\n\n")
		case BlockImage:
			img := blk.Image
			if img == nil {
				continue
			}
			link := img.DownloadURL
			if link == "" {
				link = img.ImageID
			}
			b.WriteString(fmt.Sprintf("![%s](%s)\n", img.Caption, link))
			if img.SenderName != "" || img.VisionSummary != "" {
				var meta []string
				if img.SenderName != "" {
					meta = append(meta, "发送人："+img.SenderName)
				}
				if img.VisionSummary != "" {
					meta = append(meta, "视觉摘要："+img.VisionSummary)
				}
				b.WriteString("*" + strings.Join(meta, " · ") + "*\n")
			}
			b.WriteString("\n")
		}
	}
	if len(doc.Warnings) > 0 {
		b.WriteString("## 装配告警\n\n")
		for _, w := range doc.Warnings {
			b.WriteString("- " + w + "\n")
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String()) + "\n"
}
