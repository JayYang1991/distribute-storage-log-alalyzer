package report

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func makeWidePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		img.Set(0, y, color.RGBA{R: 30, G: 120, B: 220, A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestHydrate_PlaceholdersValidationTruncationAndResize(t *testing.T) {
	widePNG := makeWidePNG(t, 1600, 800)
	longLog := strings.Repeat("2026-12-31 15:00:00 ERROR disk timeout\n", 10)
	maxLines := 3
	maxEv := 1
	skeleton := `# 故障分析报告

## 结论
发现 OSD 心跳超时。

{{evidence:ev-1}}

{{evidence:ev-2}}

{{evidence:ev-unknown}}

{{evidence:ev-unverified}}

{{evidence:ev-1}}

{{image:img_001}}

{{image:img_missing}}

| 组件 | 结论 |
| --- | --- |
| OSD | 异常 |
`
	doc := Hydrate(HydrateInput{
		Title:      "OSD 超时故障",
		JobID:      "job-1",
		SkeletonMD: skeleton,
		Policy: &model.ReportDeliveryPolicy{
			MaxEvidenceBlocks:   maxEv,
			MaxLinesPerEvidence: maxLines,
		},
		Evidence: []model.DiagnosisEvidence{
			{ID: "ev-1", File: "osd.log", LineStart: 10, LineEnd: 19, SHA256: "abcdef0123456789", Content: longLog, Verified: true},
			{ID: "ev-2", File: "mdc.log", LineStart: 1, LineEnd: 2, Content: "mdc line", Verified: true},
			{ID: "ev-unverified", File: "x.log", LineStart: 1, LineEnd: 1, Content: "unverified", Verified: false},
		},
		MediaItems: []model.ChatMediaItem{
			{ImageID: "img_001", RelPath: "_chat_context/images/img_001.png", MimeType: "image/png", SenderName: "Alice", ContextText: "监控截图", VisionSummary: "延迟飙升"},
		},
		LoadImage: func(item model.ChatMediaItem) ([]byte, error) {
			return widePNG, nil
		},
		ImageURL: func(item model.ChatMediaItem) string {
			return "/api/archives/arc-1/download-file?path=" + item.RelPath
		},
	})

	if len(doc.Warnings) != 5 {
		t.Fatalf("expected 5 warnings (ev-2 cap, ev-unknown, ev-unverified, ev-1 dup, img_missing), got %d: %v", len(doc.Warnings), doc.Warnings)
	}
	// Actually let's assert key warning fragments explicitly:
	joinedWarn := strings.Join(doc.Warnings, "\n")
	for _, want := range []string{"ev-2", "ev-unknown", "ev-unverified", "ev-1", "img_missing"} {
		if !strings.Contains(joinedWarn, want) {
			t.Fatalf("expected warning mentioning %q, got:\n%s", want, joinedWarn)
		}
	}

	var foundEv *HydratedEvidence
	var foundImg *HydratedImage
	for _, blk := range doc.Blocks {
		if blk.Kind == BlockEvidence {
			foundEv = blk.Evidence
		}
		if blk.Kind == BlockImage {
			foundImg = blk.Image
		}
	}
	if foundEv == nil || foundEv.ID != "ev-1" || foundEv.TruncatedLines != 7 || foundEv.SHA256Short != "abcdef012345" {
		t.Fatalf("unexpected hydrated evidence: %+v", foundEv)
	}
	if foundImg == nil || foundImg.Width != MaxReportImageWidth || foundImg.Height != 640 {
		t.Fatalf("expected image resized to 1280x640, got %+v", foundImg)
	}

	md := RenderMarkdown(doc)
	if !strings.Contains(md, "... (truncated 7 lines)") || !strings.Contains(md, "## 装配告警") || !strings.Contains(md, "![监控截图]") {
		t.Fatalf("unexpected markdown output:\n%s", md)
	}
}
