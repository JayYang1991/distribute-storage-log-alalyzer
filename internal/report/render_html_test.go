package report

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestRenderHTML_XSSEscapingAndEmbeddedAssets(t *testing.T) {
	png := makeWidePNG(t, 20, 10)
	doc := Hydrate(HydrateInput{
		Title:      `<script>alert("title")</script>`,
		JobID:      "job-xss",
		SkeletonMD: "# Report <img src=x onerror=alert(1)>\n\n{{evidence:ev-1}}\n\n{{image:img_001}}",
		Evidence: []model.DiagnosisEvidence{
			{ID: "ev-1", File: "a.log", LineStart: 1, LineEnd: 1, Content: "<script>evil()</script>", Verified: true},
		},
		MediaItems: []model.ChatMediaItem{
			{ImageID: "img_001", MimeType: "image/png", ContextText: `<b>cap</b>`},
		},
		LoadImage: func(model.ChatMediaItem) ([]byte, error) { return png, nil },
	})
	htmlOut := RenderHTML(doc)
	if strings.Contains(htmlOut, "<script>") || strings.Contains(htmlOut, "<img src=x") {
		t.Fatalf("HTML output contains unescaped script/img tag:\n%s", htmlOut)
	}
	if !strings.Contains(htmlOut, "&lt;img src=x onerror=alert(1)&gt;") || !strings.Contains(htmlOut, "&lt;script&gt;evil()&lt;/script&gt;") {
		t.Fatalf("expected escaped payloads in HTML output:\n%s", htmlOut)
	}
	if !strings.Contains(htmlOut, "data:image/png;base64,") {
		t.Fatalf("expected inline base64 PNG in HTML report")
	}
	if !strings.Contains(htmlOut, `<details class="evidence" open>`) {
		t.Fatalf("expected collapsible evidence details block in HTML report")
	}
}
