package report

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
)

const (
	docxPageContentWidthDxa = 9746 // A4 width 11906 - 2 * 1080 margins
	docxDefaultEastAsiaFont = "Microsoft YaHei"
	docxDefaultLatinFont    = "Calibri"
)

var docxInlineTokenRe = regexp.MustCompile("(\\*\\*[^*\\n]+\\*\\*|`[^`\\n]+`|\\[[^\\]\\n]+\\]\\([^)\\n]+\\)|\\*[^*\\n]+\\*)")

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

type docxMediaEntry struct {
	relID       string
	filename    string
	contentType string
	data        []byte
}

type inlineRun struct {
	text   string
	bold   bool
	italic bool
	code   bool
	color  string
}

func parseInlineRuns(text string) []inlineRun {
	matches := docxInlineTokenRe.FindAllStringIndex(text, -1)
	if len(matches) == 0 {
		return []inlineRun{{text: text}}
	}
	runs := make([]inlineRun, 0, len(matches)*2+1)
	cursor := 0
	for _, m := range matches {
		if m[0] > cursor {
			runs = append(runs, inlineRun{text: text[cursor:m[0]]})
		}
		tok := text[m[0]:m[1]]
		switch {
		case strings.HasPrefix(tok, "**") && strings.HasSuffix(tok, "**") && len(tok) > 4:
			runs = append(runs, inlineRun{text: tok[2 : len(tok)-2], bold: true})
		case strings.HasPrefix(tok, "`") && strings.HasSuffix(tok, "`") && len(tok) > 2:
			runs = append(runs, inlineRun{text: tok[1 : len(tok)-1], code: true, color: "0F172A"})
		case strings.HasPrefix(tok, "[") && strings.HasSuffix(tok, ")") && strings.Contains(tok, "]("):
			sep := strings.Index(tok, "](")
			label := tok[1:sep]
			link := tok[sep+2 : len(tok)-1]
			disp := label
			if link != "" && link != label {
				disp = label + " (" + link + ")"
			}
			runs = append(runs, inlineRun{text: disp, color: "1D4ED8"})
		case strings.HasPrefix(tok, "*") && strings.HasSuffix(tok, "*") && len(tok) > 2:
			runs = append(runs, inlineRun{text: tok[1 : len(tok)-1], italic: true})
		default:
			runs = append(runs, inlineRun{text: tok})
		}
		cursor = m[1]
	}
	if cursor < len(text) {
		runs = append(runs, inlineRun{text: text[cursor:]})
	}
	return runs
}

func writeInlineRuns(buf *strings.Builder, text string, forceBold bool, baseColor string, sizeHalfPt string) {
	for _, run := range parseInlineRuns(text) {
		if run.text == "" {
			continue
		}
		buf.WriteString("<w:r><w:rPr>")
		if run.code {
			buf.WriteString(`<w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:eastAsia="` + docxDefaultEastAsiaFont + `" w:cs="Consolas"/>`)
			buf.WriteString(`<w:shd w:val="clear" w:color="auto" w:fill="F1F5F9"/>`)
		} else {
			buf.WriteString(`<w:rFonts w:ascii="` + docxDefaultLatinFont + `" w:hAnsi="` + docxDefaultLatinFont + `" w:eastAsia="` + docxDefaultEastAsiaFont + `" w:cs="` + docxDefaultLatinFont + `"/>`)
		}
		if forceBold || run.bold {
			buf.WriteString("<w:b/>")
		}
		if run.italic {
			buf.WriteString("<w:i/>")
		}
		color := baseColor
		if run.color != "" && baseColor == "" {
			color = run.color
		}
		if color != "" {
			buf.WriteString(`<w:color w:val="` + color + `"/>`)
		}
		if sizeHalfPt != "" {
			buf.WriteString(`<w:sz w:val="` + sizeHalfPt + `"/>`)
		} else if run.code {
			buf.WriteString(`<w:sz w:val="19"/>`)
		}
		buf.WriteString(`</w:rPr><w:t xml:space="preserve">` + xmlEscape(run.text) + `</w:t></w:r>`)
	}
}

// RenderDOCX generates a valid OOXML .docx binary purely with Go's standard library
// (CGO_ENABLED=0 safe, zero external tools). Supports title banner, CJK fonts,
// inline Markdown (**bold**, *italic*, `code`, [label](url)), Heading 1-4,
// nested unordered/ordered lists, blockquotes, horizontal rules, styled tables,
// shaded monospace evidence blocks, embedded PNG/JPEG images, and footer page numbers.
func RenderDOCX(doc *Document) ([]byte, error) {
	if doc == nil {
		doc = &Document{Title: "诊断报告"}
	}

	var body strings.Builder
	var media []docxMediaEntry
	hasPNG := false
	hasJPG := false
	docPrID := 1
	relSeq := 3 // rId1 = styles.xml, rId2 = footer1.xml

	addMedia := func(img *HydratedImage) (string, int64, int64) {
		ext := "png"
		ct := "image/png"
		if img.Ext == "jpg" || img.MimeType == "image/jpeg" {
			ext = "jpeg"
			ct = "image/jpeg"
			hasJPG = true
		} else {
			hasPNG = true
		}
		relID := fmt.Sprintf("rId%d", relSeq)
		relSeq++
		fname := fmt.Sprintf("image%d.%s", len(media)+1, ext)
		media = append(media, docxMediaEntry{
			relID:       relID,
			filename:    fname,
			contentType: ct,
			data:        img.Data,
		})
		// Max width: 6.0 inches (5486400 EMU). Preserve aspect ratio.
		const maxCX int64 = 5486400
		const defaultCY int64 = 3086100
		w, h := img.Width, img.Height
		if w <= 0 || h <= 0 {
			return relID, maxCX, defaultCY
		}
		cx := maxCX
		if int64(w)*9525 < cx {
			cx = int64(w) * 9525
		}
		cy := cx * int64(h) / int64(w)
		if cy < 9525 {
			cy = 9525
		}
		return relID, cx, cy
	}

	writeParagraph := func(style, text string, bold bool, color, size string) {
		body.WriteString("<w:p>")
		if style != "" {
			body.WriteString(`<w:pPr><w:pStyle w:val="` + style + `"/></w:pPr>`)
		}
		writeInlineRuns(&body, text, bold, color, size)
		body.WriteString("</w:p>")
	}

	writeListItem := func(prefix, text string, depth int) {
		if depth < 0 {
			depth = 0
		}
		if depth > 2 {
			depth = 2
		}
		leftInd := 360 + depth*320
		body.WriteString(fmt.Sprintf(`<w:p><w:pPr><w:spacing w:after="60" w:line="260" w:lineRule="auto"/><w:ind w:left="%d" w:hanging="240"/></w:pPr>`, leftInd))
		writeInlineRuns(&body, prefix, true, "1E3A8A", "21")
		writeInlineRuns(&body, text, false, "", "21")
		body.WriteString("</w:p>")
	}

	writeCodeBox := func(header, content string) {
		if header != "" {
			body.WriteString(`<w:p><w:pPr><w:spacing w:before="80" w:after="0"/><w:shd w:val="clear" w:color="auto" w:fill="EFF6FF"/><w:pBdr><w:left w:val="single" w:sz="12" w:space="6" w:color="1E3A8A"/></w:pBdr></w:pPr><w:r><w:rPr><w:rFonts w:ascii="` + docxDefaultLatinFont + `" w:hAnsi="` + docxDefaultLatinFont + `" w:eastAsia="` + docxDefaultEastAsiaFont + `" w:cs="` + docxDefaultLatinFont + `"/><w:b/><w:color w:val="1E3A8A"/><w:sz w:val="18"/></w:rPr><w:t xml:space="preserve">` + xmlEscape(header) + `</w:t></w:r></w:p>`)
		}
		lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		for _, ln := range lines {
			body.WriteString(`<w:p><w:pPr><w:spacing w:before="0" w:after="0" w:line="220" w:lineRule="auto"/><w:shd w:val="clear" w:color="auto" w:fill="F1F5F9"/><w:pBdr><w:left w:val="single" w:sz="8" w:space="6" w:color="CBD5E1"/></w:pBdr></w:pPr><w:r><w:rPr><w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:eastAsia="` + docxDefaultEastAsiaFont + `" w:cs="Consolas"/><w:sz w:val="16"/><w:color w:val="0F172A"/></w:rPr><w:t xml:space="preserve">` + xmlEscape(ln) + `</w:t></w:r></w:p>`)
		}
		body.WriteString(`<w:p><w:pPr><w:spacing w:before="60" w:after="60"/></w:pPr></w:p>`)
	}

	// Render title header block unless the first block is already an H1 matching doc.Title.
	titleText := strings.TrimSpace(doc.Title)
	hasMatchingH1 := len(doc.Blocks) > 0 && doc.Blocks[0].Kind == BlockHeading && doc.Blocks[0].Level == 1 && strings.TrimSpace(doc.Blocks[0].Text) == titleText
	if titleText != "" && !hasMatchingH1 {
		body.WriteString(`<w:p><w:pPr><w:spacing w:before="60" w:after="80"/></w:pPr>`)
		writeInlineRuns(&body, titleText, true, "1E3A8A", "44")
		body.WriteString("</w:p>")
		if strings.TrimSpace(doc.JobID) != "" {
			body.WriteString(`<w:p><w:pPr><w:spacing w:before="0" w:after="160"/><w:pBdr><w:bottom w:val="single" w:sz="12" w:space="6" w:color="1E3A8A"/></w:pBdr></w:pPr>`)
			writeInlineRuns(&body, "任务编号："+strings.TrimSpace(doc.JobID), false, "475569", "18")
			body.WriteString("</w:p>")
		} else {
			body.WriteString(`<w:p><w:pPr><w:spacing w:before="0" w:after="140"/><w:pBdr><w:bottom w:val="single" w:sz="12" w:space="6" w:color="1E3A8A"/></w:pBdr></w:pPr></w:p>`)
		}
	}

	for _, blk := range doc.Blocks {
		switch blk.Kind {
		case BlockHeading:
			lvl := blk.Level
			if lvl < 1 {
				lvl = 1
			}
			if lvl > 4 {
				lvl = 4
			}
			color := "1E3A8A"
			if lvl >= 3 {
				color = "1E293B"
			}
			writeParagraph(fmt.Sprintf("Heading%d", lvl), blk.Text, true, color, "")
		case BlockParagraph:
			writeParagraph("", blk.Text, false, "", "")
		case BlockBullet:
			prefix := "• "
			if blk.Level == 1 {
				prefix = "◦ "
			} else if blk.Level >= 2 {
				prefix = "▪ "
			}
			writeListItem(prefix, blk.Text, blk.Level)
		case BlockOrderedItem:
			num := blk.OrderNum
			if num <= 0 {
				num = 1
			}
			writeListItem(fmt.Sprintf("%d. ", num), blk.Text, blk.Level)
		case BlockQuote:
			body.WriteString(`<w:p><w:pPr><w:spacing w:before="60" w:after="80" w:line="260" w:lineRule="auto"/><w:ind w:left="360"/><w:shd w:val="clear" w:color="auto" w:fill="F8FAFC"/><w:pBdr><w:left w:val="single" w:sz="16" w:space="8" w:color="3B82F6"/></w:pBdr></w:pPr>`)
			writeInlineRuns(&body, blk.Text, false, "475569", "20")
			body.WriteString("</w:p>")
		case BlockHR:
			body.WriteString(`<w:p><w:pPr><w:spacing w:before="80" w:after="100"/><w:pBdr><w:bottom w:val="single" w:sz="6" w:space="1" w:color="CBD5E1"/></w:pBdr></w:pPr></w:p>`)
		case BlockCode:
			writeCodeBox(blk.Lang, blk.Text)
		case BlockTable:
			numCols := 0
			for _, row := range blk.Rows {
				if len(row) > numCols {
					numCols = len(row)
				}
			}
			if numCols == 0 {
				continue
			}
			colW := docxPageContentWidthDxa / numCols
			body.WriteString(fmt.Sprintf(`<w:tbl><w:tblPr><w:tblW w:w="%d" w:type="dxa"/><w:tblLayout w:type="fixed"/><w:tblBorders><w:top w:val="single" w:sz="4" w:color="CBD5E1"/><w:left w:val="single" w:sz="4" w:color="CBD5E1"/><w:bottom w:val="single" w:sz="4" w:color="CBD5E1"/><w:right w:val="single" w:sz="4" w:color="CBD5E1"/><w:insideH w:val="single" w:sz="4" w:color="CBD5E1"/><w:insideV w:val="single" w:sz="4" w:color="CBD5E1"/></w:tblBorders><w:tblCellMar><w:top w:w="80" w:type="dxa"/><w:left w:w="120" w:type="dxa"/><w:bottom w:w="80" w:type="dxa"/><w:right w:w="120" w:type="dxa"/></w:tblCellMar></w:tblPr><w:tblGrid>`, docxPageContentWidthDxa))
			for cIdx := 0; cIdx < numCols; cIdx++ {
				w := colW
				if cIdx == numCols-1 {
					w = docxPageContentWidthDxa - colW*(numCols-1)
				}
				body.WriteString(fmt.Sprintf(`<w:gridCol w:w="%d"/>`, w))
			}
			body.WriteString("</w:tblGrid>")
			for rIdx, row := range blk.Rows {
				body.WriteString("<w:tr>")
				if rIdx == 0 {
					body.WriteString("<w:trPr><w:tblHeader/></w:trPr>")
				}
				for cIdx := 0; cIdx < numCols; cIdx++ {
					w := colW
					if cIdx == numCols-1 {
						w = docxPageContentWidthDxa - colW*(numCols-1)
					}
					cellText := ""
					if cIdx < len(row) {
						cellText = row[cIdx]
					}
					fill := ""
					if rIdx == 0 {
						fill = "1E3A8A"
					} else if rIdx%2 == 0 {
						fill = "F8FAFC"
					}
					body.WriteString(fmt.Sprintf(`<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/>`, w))
					if fill != "" {
						body.WriteString(`<w:shd w:val="clear" w:color="auto" w:fill="` + fill + `"/>`)
					}
					body.WriteString(`</w:tcPr><w:p><w:pPr><w:spacing w:before="0" w:after="0" w:line="240" w:lineRule="auto"/></w:pPr>`)
					if rIdx == 0 {
						writeInlineRuns(&body, cellText, true, "FFFFFF", "19")
					} else {
						writeInlineRuns(&body, cellText, false, "", "19")
					}
					body.WriteString("</w:p></w:tc>")
				}
				body.WriteString("</w:tr>")
			}
			body.WriteString(`</w:tbl><w:p><w:pPr><w:spacing w:before="60" w:after="60"/></w:pPr></w:p>`)
		case BlockEvidence:
			ev := blk.Evidence
			if ev == nil {
				continue
			}
			hdr := fmt.Sprintf("证据 %s · %s:%d-%d", ev.ID, ev.File, ev.LineStart, ev.LineEnd)
			if ev.SHA256Short != "" {
				hdr += " · sha256:" + ev.SHA256Short
			}
			text := ev.Content
			if ev.TruncatedLines > 0 {
				text += fmt.Sprintf("\n... (truncated %d lines)", ev.TruncatedLines)
			}
			writeCodeBox(hdr, text)
		case BlockImage:
			img := blk.Image
			if img == nil || len(img.Data) == 0 {
				continue
			}
			relID, cx, cy := addMedia(img)
			id := docPrID
			docPrID++
			name := xmlEscape(img.ImageID)
			body.WriteString(fmt.Sprintf(
				`<w:p><w:pPr><w:jc w:val="center"/></w:pPr><w:r><w:drawing><wp:inline distT="0" distB="0" distL="0" distR="0" xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"><wp:extent cx="%d" cy="%d"/><wp:docPr id="%d" name="%s"/><a:graphic xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:nvPicPr><pic:cNvPr id="%d" name="%s"/><pic:cNvPicPr/></pic:nvPicPr><pic:blipFill><a:blip r:embed="%s"/><a:stretch><a:fillRect/></a:stretch></pic:blipFill><pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></pic:spPr></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r></w:p>`,
				cx, cy, id, name, id, name, relID, cx, cy,
			))
			capLine := fmt.Sprintf("%s %s", img.ImageID, img.Caption)
			if img.SenderName != "" {
				capLine += " · 发送人：" + img.SenderName
			}
			writeParagraph("", capLine, false, "475569", "18")
			if img.VisionSummary != "" {
				writeParagraph("", "视觉摘要："+img.VisionSummary, false, "475569", "18")
			}
		}
	}

	if len(doc.Warnings) > 0 {
		writeParagraph("Heading2", "装配告警", true, "B45309", "")
		for _, w := range doc.Warnings {
			writeListItem("• ", w, 0)
		}
	}

	documentXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<w:body>` + body.String() + `<w:sectPr><w:footerReference w:type="default" r:id="rId2"/><w:pgSz w:w="11906" w:h="16838"/><w:pgMar w:top="1080" w:right="1080" w:bottom="1080" w:left="1080" w:footer="540"/></w:sectPr></w:body></w:document>`

	var rels strings.Builder
	rels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>` +
		`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/footer" Target="footer1.xml"/>`)
	for _, m := range media {
		rels.WriteString(fmt.Sprintf(`<Relationship Id="%s" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/%s"/>`, m.relID, m.filename))
	}
	rels.WriteString(`</Relationships>`)

	var ct strings.Builder
	ct.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>`)
	if hasPNG {
		ct.WriteString(`<Default Extension="png" ContentType="image/png"/>`)
	}
	if hasJPG {
		ct.WriteString(`<Default Extension="jpeg" ContentType="image/jpeg"/>`)
	}
	ct.WriteString(`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
		`<Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>` +
		`<Override PartName="/word/footer1.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.footer+xml"/>` +
		`</Types>`)

	rootRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>` +
		`</Relationships>`

	fontTag := `<w:rFonts w:ascii="` + docxDefaultLatinFont + `" w:hAnsi="` + docxDefaultLatinFont + `" w:eastAsia="` + docxDefaultEastAsiaFont + `" w:cs="` + docxDefaultLatinFont + `"/>`
	stylesXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:docDefaults><w:rPrDefault><w:rPr>` + fontTag + `<w:sz w:val="21"/><w:color w:val="1E293B"/></w:rPr></w:rPrDefault><w:pPrDefault><w:pPr><w:spacing w:after="120" w:line="276" w:lineRule="auto"/></w:pPr></w:pPrDefault></w:docDefaults>` +
		`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:pPr><w:spacing w:after="120" w:line="276" w:lineRule="auto"/></w:pPr><w:rPr>` + fontTag + `<w:sz w:val="21"/><w:color w:val="1E293B"/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/><w:pPr><w:spacing w:before="240" w:after="120"/></w:pPr><w:rPr>` + fontTag + `<w:b/><w:sz w:val="36"/><w:color w:val="1E3A8A"/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="heading 2"/><w:pPr><w:spacing w:before="200" w:after="100"/></w:pPr><w:rPr>` + fontTag + `<w:b/><w:sz w:val="28"/><w:color w:val="1E3A8A"/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Heading3"><w:name w:val="heading 3"/><w:pPr><w:spacing w:before="160" w:after="80"/></w:pPr><w:rPr>` + fontTag + `<w:b/><w:sz w:val="24"/><w:color w:val="1E293B"/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Heading4"><w:name w:val="heading 4"/><w:pPr><w:spacing w:before="120" w:after="60"/></w:pPr><w:rPr>` + fontTag + `<w:b/><w:sz w:val="22"/><w:color w:val="334155"/></w:rPr></w:style>` +
		`</w:styles>`

	footerXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:ftr xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:p><w:pPr><w:jc w:val="center"/></w:pPr>` +
		`<w:r><w:rPr>` + fontTag + `<w:sz w:val="18"/><w:color w:val="64748B"/></w:rPr><w:t xml:space="preserve">第 </w:t></w:r>` +
		`<w:fldSimple w:instr="PAGE"><w:r><w:rPr>` + fontTag + `<w:sz w:val="18"/><w:color w:val="64748B"/></w:rPr><w:t>1</w:t></w:r></w:fldSimple>` +
		`<w:r><w:rPr>` + fontTag + `<w:sz w:val="18"/><w:color w:val="64748B"/></w:rPr><w:t xml:space="preserve"> 页</w:t></w:r>` +
		`</w:p></w:ftr>`

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(name string, data []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	for _, entry := range []struct {
		name string
		data []byte
	}{
		{"[Content_Types].xml", []byte(ct.String())},
		{"_rels/.rels", []byte(rootRels)},
		{"word/document.xml", []byte(documentXML)},
		{"word/_rels/document.xml.rels", []byte(rels.String())},
		{"word/styles.xml", []byte(stylesXML)},
		{"word/footer1.xml", []byte(footerXML)},
	} {
		if err := writeEntry(entry.name, entry.data); err != nil {
			return nil, err
		}
	}
	for _, m := range media {
		if err := writeEntry("word/media/"+m.filename, m.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
