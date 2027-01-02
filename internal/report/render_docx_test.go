package report

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestRenderDOCX_ValidZipXMLAndImageRels(t *testing.T) {
	png := makeWidePNG(t, 800, 400)
	doc := Hydrate(HydrateInput{
		Title: "DOCX Test",
		JobID: "job-docx",
		SkeletonMD: `# 标题
## 摘要
- 列表项 <&>

| A | B |
|---|---|
| 1 | 2 |

{{evidence:ev-1}}

{{image:img_001}}

{{image:img_missing}}
`,
		Evidence: []model.DiagnosisEvidence{
			{ID: "ev-1", File: "osd.log", LineStart: 3, LineEnd: 4, SHA256: "1234567890abcdef", Content: "ERR <timeout> & retry", Verified: true},
		},
		MediaItems: []model.ChatMediaItem{
			{ImageID: "img_001", MimeType: "image/png", ContextText: "截图说明", SenderName: "Bob"},
		},
		LoadImage: func(model.ChatMediaItem) ([]byte, error) { return png, nil },
	})

	raw, err := RenderDOCX(doc)
	if err != nil {
		t.Fatalf("RenderDOCX failed: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("invalid docx zip: %v", err)
	}

	entries := make(map[string][]byte)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		entries[f.Name] = b
		if strings.HasSuffix(f.Name, ".xml") || strings.HasSuffix(f.Name, ".rels") {
			dec := xml.NewDecoder(bytes.NewReader(b))
			for {
				if _, err := dec.Token(); err != nil {
					if err == io.EOF {
						break
					}
					t.Fatalf("malformed XML in %s: %v\n%s", f.Name, err, string(b))
				}
			}
		}
	}

	for _, req := range []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml", "word/_rels/document.xml.rels", "word/styles.xml", "word/footer1.xml", "word/media/image1.png"} {
		if _, ok := entries[req]; !ok {
			t.Fatalf("missing required docx entry %q", req)
		}
	}
	if !strings.Contains(string(entries["word/_rels/document.xml.rels"]), `Target="media/image1.png"`) {
		t.Fatalf("missing media rel in document.xml.rels")
	}
	if !strings.Contains(string(entries["word/_rels/document.xml.rels"]), `Target="footer1.xml"`) {
		t.Fatalf("missing footer rel in document.xml.rels")
	}
	if !strings.Contains(string(entries["word/document.xml"]), `装配告警`) {
		t.Fatalf("expected warnings section in document.xml")
	}
	if !strings.Contains(string(entries["word/document.xml"]), `ERR &lt;timeout&gt; &amp; retry`) {
		t.Fatalf("expected XML-escaped log evidence in document.xml")
	}
}

func TestRenderDOCX_FormattingHardening(t *testing.T) {
	doc := Hydrate(HydrateInput{
		Title: "存储集群根因报告",
		JobID: "task-docx-fmt",
		SkeletonMD: `#### 四级小节
正文包含 **加粗结论**、*斜体备注*、` + "`osd.log`" + ` 和 [控制台](https://example.com)。

> 这是一条关键引用提示

---

- 外层要点
  - 内层要点
1. 第一步处置
2. 第二步复核

| 组件 | **状态** | 说明 |
| --- | --- | --- |
| OSD | 异常 | 触发 ` + "`slow_op`" + ` |
| MON | 正常 | 稳定 |
| MDS | 正常 | 稳定 |
`,
	})
	raw, err := RenderDOCX(doc)
	if err != nil {
		t.Fatalf("RenderDOCX failed: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("invalid docx zip: %v", err)
	}
	entries := make(map[string]string)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		entries[f.Name] = string(b)
		if strings.HasSuffix(f.Name, ".xml") || strings.HasSuffix(f.Name, ".rels") {
			dec := xml.NewDecoder(bytes.NewReader(b))
			for {
				if _, err := dec.Token(); err != nil {
					if err == io.EOF {
						break
					}
					t.Fatalf("malformed XML in %s: %v\n%s", f.Name, err, string(b))
				}
			}
		}
	}

	docXML := entries["word/document.xml"]
	stylesXML := entries["word/styles.xml"]
	footerXML := entries["word/footer1.xml"]

	// 1. Title & job ID header block rendered.
	if !strings.Contains(docXML, "存储集群根因报告") || !strings.Contains(docXML, "task-docx-fmt") {
		t.Fatalf("expected doc.Title and JobID in document.xml")
	}
	// 2. Inline Markdown parsed with zero raw markdown markers leaked.
	for _, leaked := range []string{"**加粗结论**", "*斜体备注*", "`osd.log`", "`slow_op`", "**状态**"} {
		if strings.Contains(docXML, leaked) {
			t.Fatalf("raw markdown %q leaked into document.xml", leaked)
		}
	}
	for _, want := range []string{"加粗结论", "斜体备注", "osd.log", "控制台 (https://example.com)", "<w:b/>", "<w:i/>", "Heading4", "1. ", "2. ", "◦ "} {
		if !strings.Contains(docXML, want) {
			t.Fatalf("expected %q in document.xml", want)
		}
	}
	// 3. Styled table attributes present.
	for _, tblAttr := range []string{`w:tblW w:w="9746"`, `w:tblLayout w:type="fixed"`, `<w:tblGrid>`, `<w:tblCellMar>`, `<w:tblHeader/>`, `w:fill="1E3A8A"`, `w:fill="F8FAFC"`} {
		if !strings.Contains(docXML, tblAttr) {
			t.Fatalf("expected table attribute %q in document.xml", tblAttr)
		}
	}
	// 4. Blockquote border & HR border present.
	if !strings.Contains(docXML, `w:color="3B82F6"`) || !strings.Contains(docXML, `w:color="CBD5E1"`) {
		t.Fatalf("expected blockquote and HR borders in document.xml")
	}
	// 5. East Asian font & Heading4 style & PAGE footer present.
	if !strings.Contains(stylesXML, `w:eastAsia="Microsoft YaHei"`) || !strings.Contains(stylesXML, `w:styleId="Heading4"`) {
		t.Fatalf("expected Microsoft YaHei and Heading4 in styles.xml")
	}
	if !strings.Contains(footerXML, `w:instr="PAGE"`) {
		t.Fatalf("expected PAGE field in word/footer1.xml")
	}
}
