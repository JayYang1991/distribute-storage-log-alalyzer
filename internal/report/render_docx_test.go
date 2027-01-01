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

	for _, req := range []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml", "word/_rels/document.xml.rels", "word/styles.xml", "word/media/image1.png"} {
		if _, ok := entries[req]; !ok {
			t.Fatalf("missing required docx entry %q", req)
		}
	}
	if !strings.Contains(string(entries["word/_rels/document.xml.rels"]), `Target="media/image1.png"`) {
		t.Fatalf("missing media rel in document.xml.rels")
	}
	if !strings.Contains(string(entries["word/document.xml"]), `装配告警`) {
		t.Fatalf("expected warnings section in document.xml")
	}
	if !strings.Contains(string(entries["word/document.xml"]), `ERR &lt;timeout&gt; &amp; retry`) {
		t.Fatalf("expected XML-escaped log evidence in document.xml")
	}
}
