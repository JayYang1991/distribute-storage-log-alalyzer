package report

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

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

// RenderDOCX generates a valid OOXML .docx binary purely with Go's standard library
// (CGO_ENABLED=0 safe, zero external tools). Supports headings, paragraphs, bullets,
// shaded monospace log evidence blocks, tables, and embedded PNG/JPEG images.
func RenderDOCX(doc *Document) ([]byte, error) {
	if doc == nil {
		doc = &Document{Title: "诊断报告"}
	}

	var body strings.Builder
	var media []docxMediaEntry
	hasPNG := false
	hasJPG := false
	docPrID := 1
	relSeq := 2 // rId1 reserved for styles.xml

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

	writeParagraph := func(style, text string, bold bool) {
		body.WriteString("<w:p>")
		if style != "" {
			body.WriteString(`<w:pPr><w:pStyle w:val="` + style + `"/></w:pPr>`)
		}
		body.WriteString("<w:r>")
		if bold {
			body.WriteString("<w:rPr><w:b/></w:rPr>")
		}
		body.WriteString(`<w:t xml:space="preserve">` + xmlEscape(text) + `</w:t></w:r></w:p>`)
	}

	writeCodeBox := func(header, content string) {
		if header != "" {
			body.WriteString(`<w:p><w:pPr><w:shd w:val="clear" w:color="auto" w:fill="EFF6FF"/></w:pPr><w:r><w:rPr><w:b/><w:color w:val="1E3A8A"/><w:sz w:val="18"/></w:rPr><w:t xml:space="preserve">` + xmlEscape(header) + `</w:t></w:r></w:p>`)
		}
		lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
		for _, ln := range lines {
			body.WriteString(`<w:p><w:pPr><w:spacing w:before="0" w:after="0" w:line="220" w:lineRule="auto"/><w:shd w:val="clear" w:color="auto" w:fill="F1F5F9"/></w:pPr><w:r><w:rPr><w:rFonts w:ascii="Consolas" w:hAnsi="Consolas" w:cs="Consolas"/><w:sz w:val="16"/></w:rPr><w:t xml:space="preserve">` + xmlEscape(ln) + `</w:t></w:r></w:p>`)
		}
		body.WriteString(`<w:p><w:pPr><w:spacing w:before="60" w:after="60"/></w:pPr></w:p>`)
	}

	for _, blk := range doc.Blocks {
		switch blk.Kind {
		case BlockHeading:
			lvl := blk.Level
			if lvl < 1 {
				lvl = 1
			}
			if lvl > 3 {
				lvl = 3
			}
			writeParagraph(fmt.Sprintf("Heading%d", lvl), blk.Text, true)
		case BlockParagraph:
			writeParagraph("", blk.Text, false)
		case BlockBullet:
			writeParagraph("", "• "+blk.Text, false)
		case BlockCode:
			writeCodeBox(blk.Lang, blk.Text)
		case BlockTable:
			body.WriteString(`<w:tbl><w:tblPr><w:tblBorders><w:top w:val="single" w:sz="4" w:color="CBD5E1"/><w:left w:val="single" w:sz="4" w:color="CBD5E1"/><w:bottom w:val="single" w:sz="4" w:color="CBD5E1"/><w:right w:val="single" w:sz="4" w:color="CBD5E1"/><w:insideH w:val="single" w:sz="4" w:color="CBD5E1"/><w:insideV w:val="single" w:sz="4" w:color="CBD5E1"/></w:tblBorders></w:tblPr>`)
			for rIdx, row := range blk.Rows {
				body.WriteString("<w:tr>")
				for _, cell := range row {
					body.WriteString("<w:tc><w:p><w:r>")
					if rIdx == 0 {
						body.WriteString("<w:rPr><w:b/></w:rPr>")
					}
					body.WriteString(`<w:t xml:space="preserve">` + xmlEscape(cell) + `</w:t></w:r></w:p></w:tc>`)
				}
				body.WriteString("</w:tr>")
			}
			body.WriteString("</w:tbl>")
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
			writeParagraph("", capLine, false)
			if img.VisionSummary != "" {
				writeParagraph("", "视觉摘要："+img.VisionSummary, false)
			}
		}
	}

	if len(doc.Warnings) > 0 {
		writeParagraph("Heading2", "装配告警", true)
		for _, w := range doc.Warnings {
			writeParagraph("", "• "+w, false)
		}
	}

	documentXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<w:body>` + body.String() + `<w:sectPr><w:pgSz w:w="11906" w:h="16838"/><w:pgMar w:top="1080" w:right="1080" w:bottom="1080" w:left="1080"/></w:sectPr></w:body></w:document>`

	var rels strings.Builder
	rels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`)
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
		`</Types>`)

	rootRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>` +
		`</Relationships>`

	stylesXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:rPr><w:sz w:val="21"/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/><w:pPr><w:spacing w:before="200" w:after="100"/></w:pPr><w:rPr><w:b/><w:sz w:val="36"/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Heading2"><w:name w:val="heading 2"/><w:pPr><w:spacing w:before="160" w:after="80"/></w:pPr><w:rPr><w:b/><w:sz w:val="28"/></w:rPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="Heading3"><w:name w:val="heading 3"/><w:pPr><w:spacing w:before="120" w:after="60"/></w:pPr><w:rPr><w:b/><w:sz w:val="24"/></w:rPr></w:style>` +
		`</w:styles>`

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
