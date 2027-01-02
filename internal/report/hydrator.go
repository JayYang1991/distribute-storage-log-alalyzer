package report

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"regexp"
	"strconv"
	"strings"

	"dist-log-analyzer/internal/model"
)

const (
	MaxReportImageWidth = 1280
	// Block kinds inside a hydrated Document.
	BlockHeading     = "heading"
	BlockParagraph   = "paragraph"
	BlockBullet      = "bullet"
	BlockOrderedItem = "ordered_item"
	BlockQuote       = "quote"
	BlockHR          = "hr"
	BlockCode        = "code"
	BlockTable       = "table"
	BlockEvidence    = "evidence"
	BlockImage       = "image"
)

var (
	placeholderRe = regexp.MustCompile(`\{\{\s*(evidence|image)\s*:\s*([^{}\s]+)\s*\}\}`)
	headingRe     = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	bulletRe      = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	orderedRe     = regexp.MustCompile(`^(\s*)(\d+)[.)]\s+(.*)$`)
	quoteRe       = regexp.MustCompile(`^>\s?(.*)$`)
	hrRe          = regexp.MustCompile(`^([-*_]\s*){3,}$`)
)

// HydratedEvidence holds a verified verbatim evidence snippet ready for rendering.
type HydratedEvidence struct {
	ID             string
	File           string
	LineStart      int64
	LineEnd        int64
	SHA256Short    string
	Content        string
	TruncatedLines int
}

// HydratedImage holds an embedded chat screenshot (resized if > MaxReportImageWidth).
type HydratedImage struct {
	ImageID       string
	Caption       string
	MimeType      string
	Ext           string // png | jpg
	Data          []byte
	Width         int
	Height        int
	DownloadURL   string
	SenderName    string
	VisionSummary string
}

// Block represents one structural block in a hydrated report document.
type Block struct {
	Kind     string
	Level    int // heading level 1..6, or list nesting depth 0..2
	OrderNum int // item number for BlockOrderedItem
	Text     string
	Lang     string
	Rows     [][]string
	Evidence *HydratedEvidence
	Image    *HydratedImage
}

// Document is the intermediate hydrated report representation shared across md/html/docx renderers.
type Document struct {
	Title    string
	JobID    string
	Blocks   []Block
	Warnings []string
	// ReferencedImageIDs lists distinct image_ids actually embedded in order of appearance.
	ReferencedImageIDs []string
}

// HydrateInput supplies all inputs for deterministic report assembly.
type HydrateInput struct {
	Title      string
	JobID      string
	SkeletonMD string
	Policy     *model.ReportDeliveryPolicy
	Evidence   []model.DiagnosisEvidence
	MediaItems []model.ChatMediaItem
	LoadImage  func(item model.ChatMediaItem) ([]byte, error)
	ImageURL   func(item model.ChatMediaItem) string
}

// Hydrate parses the reporter Markdown skeleton, expands {{evidence:<id>}} and
// {{image:<image_id>}} placeholders deterministically, enforces limits, resizes
// wide images (> 1280px), and records any invalid/dropped references in Warnings.
func Hydrate(in HydrateInput) *Document {
	doc := &Document{
		Title: strings.TrimSpace(in.Title),
		JobID: strings.TrimSpace(in.JobID),
	}
	if doc.Title == "" {
		if doc.JobID != "" {
			doc.Title = "诊断报告 " + doc.JobID
		} else {
			doc.Title = "诊断报告"
		}
	}

	evMap := make(map[string]model.DiagnosisEvidence, len(in.Evidence))
	for _, ev := range in.Evidence {
		if ev.ID != "" && ev.Verified {
			evMap[ev.ID] = ev
		}
	}
	mediaMap := make(map[string]model.ChatMediaItem, len(in.MediaItems))
	for _, m := range in.MediaItems {
		if m.ImageID != "" {
			mediaMap[m.ImageID] = m
		}
	}

	includeEv := in.Policy.EffectiveIncludeEvidence()
	maxEv := in.Policy.EffectiveMaxEvidenceBlocks()
	maxLines := in.Policy.EffectiveMaxLinesPerEvidence()
	includeImg := in.Policy.EffectiveIncludeChatImages()
	maxImg := in.Policy.EffectiveMaxImages()

	evCount := 0
	imgCount := 0
	seenImg := make(map[string]bool)
	seenEv := make(map[string]bool)
	seenRefImgID := make(map[string]bool)

	resolveEvidence := func(id string) *Block {
		if !includeEv {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("策略已关闭日志证据内嵌，已移除引用 {{evidence:%s}}", id))
			return nil
		}
		ev, ok := evMap[id]
		if !ok {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("无效或未校验的证据引用 {{evidence:%s}}，已移除", id))
			return nil
		}
		if seenEv[id] {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("重复证据引用 {{evidence:%s}}，已忽略重复项", id))
			return nil
		}
		if evCount >= maxEv {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("证据数量已达上限 (%d)，已略过 {{evidence:%s}}", maxEv, id))
			return nil
		}
		seenEv[id] = true
		evCount++
		content, trunc := truncateEvidenceLines(ev.Content, maxLines)
		shaShort := strings.TrimSpace(ev.SHA256)
		if len(shaShort) > 12 {
			shaShort = shaShort[:12]
		}
		return &Block{
			Kind: BlockEvidence,
			Evidence: &HydratedEvidence{
				ID:             ev.ID,
				File:           ev.File,
				LineStart:      ev.LineStart,
				LineEnd:        ev.LineEnd,
				SHA256Short:    shaShort,
				Content:        content,
				TruncatedLines: trunc,
			},
		}
	}

	resolveImage := func(id string) *Block {
		if !includeImg {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("策略已关闭群聊截图内嵌，已移除引用 {{image:%s}}", id))
			return nil
		}
		item, ok := mediaMap[id]
		if !ok {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("未找到群聊截图 {{image:%s}}，已移除", id))
			return nil
		}
		if seenImg[id] {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("重复图片引用 {{image:%s}}，已忽略重复项", id))
			return nil
		}
		if imgCount >= maxImg {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("图片数量已达上限 (%d)，已略过 {{image:%s}}", maxImg, id))
			return nil
		}
		if in.LoadImage == nil {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("未配置图片读取器，已略过 {{image:%s}}", id))
			return nil
		}
		raw, err := in.LoadImage(item)
		if err != nil || len(raw) == 0 {
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("读取群聊截图 {{image:%s}} 失败: %v", id, err))
			return nil
		}
		imgBytes, mime, ext, w, h := normalizeAndResizeImage(raw, item.MimeType, MaxReportImageWidth)
		dlURL := ""
		if in.ImageURL != nil {
			dlURL = in.ImageURL(item)
		}
		caption := strings.TrimSpace(item.ContextText)
		if caption == "" {
			caption = item.OriginalName
		}
		if caption == "" {
			caption = item.ImageID
		}
		seenImg[id] = true
		imgCount++
		if !seenRefImgID[id] {
			seenRefImgID[id] = true
			doc.ReferencedImageIDs = append(doc.ReferencedImageIDs, id)
		}
		return &Block{
			Kind: BlockImage,
			Image: &HydratedImage{
				ImageID:       item.ImageID,
				Caption:       caption,
				MimeType:      mime,
				Ext:           ext,
				Data:          imgBytes,
				Width:         w,
				Height:        h,
				DownloadURL:   dlURL,
				SenderName:    strings.TrimSpace(item.SenderName),
				VisionSummary: strings.TrimSpace(item.VisionSummary),
			},
		}
	}

	lines := strings.Split(strings.ReplaceAll(in.SkeletonMD, "\r\n", "\n"), "\n")
	inCode := false
	codeLang := ""
	var codeBuf []string
	var tableRows [][]string
	flushTable := func() {
		if len(tableRows) > 0 {
			doc.Blocks = append(doc.Blocks, Block{Kind: BlockTable, Rows: tableRows})
			tableRows = nil
		}
	}

	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") {
			flushTable()
			if !inCode {
				inCode = true
				codeLang = strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
				codeBuf = nil
			} else {
				doc.Blocks = append(doc.Blocks, Block{
					Kind: BlockCode,
					Lang: codeLang,
					Text: strings.Join(codeBuf, "\n"),
				})
				inCode = false
				codeLang = ""
				codeBuf = nil
			}
			continue
		}
		if inCode {
			codeBuf = append(codeBuf, rawLine)
			continue
		}
		if trimmed == "" {
			flushTable()
			continue
		}
		if strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && strings.Count(trimmed, "|") >= 2 {
			// Skip markdown table separator rows like |---|---|.
			if isMarkdownTableSep(trimmed) {
				continue
			}
			cells := parseMarkdownTableRow(trimmed)
			tableRows = append(tableRows, cells)
			continue
		}
		flushTable()

		// Expand placeholders appearing anywhere in the line; standalone placeholders become blocks.
		matches := placeholderRe.FindAllStringSubmatchIndex(rawLine, -1)
		if len(matches) > 0 {
			cursor := 0
			for _, m := range matches {
				before := strings.TrimSpace(rawLine[cursor:m[0]])
				if before != "" {
					appendTextBlock(doc, before)
				}
				kind := rawLine[m[2]:m[3]]
				id := rawLine[m[4]:m[5]]
				if kind == "evidence" {
					if blk := resolveEvidence(id); blk != nil {
						doc.Blocks = append(doc.Blocks, *blk)
					}
				} else {
					if blk := resolveImage(id); blk != nil {
						doc.Blocks = append(doc.Blocks, *blk)
					}
				}
				cursor = m[1]
			}
			after := strings.TrimSpace(rawLine[cursor:])
			if after != "" {
				appendTextBlock(doc, after)
			}
			continue
		}

		appendTextBlock(doc, rawLine)
	}
	if inCode && len(codeBuf) > 0 {
		doc.Blocks = append(doc.Blocks, Block{Kind: BlockCode, Lang: codeLang, Text: strings.Join(codeBuf, "\n")})
	}
	flushTable()
	return doc
}

func listIndentDepth(ws string) int {
	spaces := len(strings.ReplaceAll(ws, "\t", "  "))
	depth := spaces / 2
	if depth > 2 {
		depth = 2
	}
	return depth
}

func appendTextBlock(doc *Document, rawLine string) {
	trimmed := strings.TrimSpace(rawLine)
	if trimmed == "" {
		return
	}
	if hrRe.MatchString(trimmed) {
		doc.Blocks = append(doc.Blocks, Block{Kind: BlockHR})
		return
	}
	if hm := headingRe.FindStringSubmatch(trimmed); len(hm) == 3 {
		doc.Blocks = append(doc.Blocks, Block{
			Kind:  BlockHeading,
			Level: len(hm[1]),
			Text:  strings.TrimSpace(hm[2]),
		})
		return
	}
	if qm := quoteRe.FindStringSubmatch(trimmed); len(qm) == 2 {
		doc.Blocks = append(doc.Blocks, Block{
			Kind: BlockQuote,
			Text: strings.TrimSpace(qm[1]),
		})
		return
	}
	if bm := bulletRe.FindStringSubmatch(rawLine); len(bm) == 3 {
		doc.Blocks = append(doc.Blocks, Block{
			Kind:  BlockBullet,
			Level: listIndentDepth(bm[1]),
			Text:  strings.TrimSpace(bm[2]),
		})
		return
	}
	if om := orderedRe.FindStringSubmatch(rawLine); len(om) == 4 {
		num, _ := strconv.Atoi(om[2])
		if num <= 0 {
			num = 1
		}
		doc.Blocks = append(doc.Blocks, Block{
			Kind:     BlockOrderedItem,
			Level:    listIndentDepth(om[1]),
			OrderNum: num,
			Text:     strings.TrimSpace(om[3]),
		})
		return
	}
	doc.Blocks = append(doc.Blocks, Block{
		Kind: BlockParagraph,
		Text: trimmed,
	})
}

func isMarkdownTableSep(line string) bool {
	s := strings.Trim(line, "|")
	for _, part := range strings.Split(s, "|") {
		p := strings.TrimSpace(part)
		p = strings.Trim(p, ":-")
		if p != "" {
			return false
		}
	}
	return true
}

func parseMarkdownTableRow(line string) []string {
	s := strings.TrimPrefix(strings.TrimSuffix(line, "|"), "|")
	parts := strings.Split(s, "|")
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.TrimSpace(p)
	}
	return out
}

func truncateEvidenceLines(content string, maxLines int) (string, int) {
	if maxLines <= 0 {
		maxLines = model.DefaultReportMaxLinesPerEvidence
	}
	norm := strings.ReplaceAll(strings.TrimRight(content, "\r\n"), "\r\n", "\n")
	if norm == "" {
		return "", 0
	}
	lines := strings.Split(norm, "\n")
	if len(lines) <= maxLines {
		return norm, 0
	}
	trunc := len(lines) - maxLines
	return strings.Join(lines[:maxLines], "\n"), trunc
}

// normalizeAndResizeImage decodes PNG/JPEG images when possible, scales down images
// wider than maxWidth using pure Go bilinear resampling (CGO_ENABLED=0 safe), and
// returns normalized bytes, MIME type, file extension, width, and height.
func normalizeAndResizeImage(raw []byte, hintMime string, maxWidth int) ([]byte, string, string, int, int) {
	mime := strings.ToLower(strings.TrimSpace(hintMime))
	ext := "png"
	if strings.Contains(mime, "jpeg") || strings.Contains(mime, "jpg") {
		ext = "jpg"
		mime = "image/jpeg"
	} else if mime == "" || strings.Contains(mime, "png") {
		mime = "image/png"
		ext = "png"
	}
	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return raw, mime, ext, 0, 0
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if format == "jpeg" {
		mime = "image/jpeg"
		ext = "jpg"
	} else if format == "png" {
		mime = "image/png"
		ext = "png"
	}
	if w <= maxWidth || maxWidth <= 0 || w <= 0 || h <= 0 {
		return raw, mime, ext, w, h
	}
	newW := maxWidth
	newH := int(float64(h) * float64(maxWidth) / float64(w))
	if newH < 1 {
		newH = 1
	}
	dst := resizeBilinear(img, newW, newH)
	var out bytes.Buffer
	if ext == "jpg" {
		if e := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 85}); e == nil {
			return out.Bytes(), "image/jpeg", "jpg", newW, newH
		}
	} else {
		if e := png.Encode(&out, dst); e == nil {
			return out.Bytes(), "image/png", "png", newW, newH
		}
	}
	return raw, mime, ext, w, h
}

func resizeBilinear(src image.Image, dstW, dstH int) *image.NRGBA {
	sb := src.Bounds()
	srcW := sb.Dx()
	srcH := sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	xRatio := float64(srcW) / float64(dstW)
	yRatio := float64(srcH) / float64(dstH)

	for y := 0; y < dstH; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y1 >= srcH {
			y1 = srcH - 1
		}
		fy := sy - float64(y0)
		for x := 0; x < dstW; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := x0 + 1
			if x1 >= srcW {
				x1 = srcW - 1
			}
			fx := sx - float64(x0)

			c00 := color.NRGBAModel.Convert(src.At(sb.Min.X+x0, sb.Min.Y+y0)).(color.NRGBA)
			c10 := color.NRGBAModel.Convert(src.At(sb.Min.X+x1, sb.Min.Y+y0)).(color.NRGBA)
			c01 := color.NRGBAModel.Convert(src.At(sb.Min.X+x0, sb.Min.Y+y1)).(color.NRGBA)
			c11 := color.NRGBAModel.Convert(src.At(sb.Min.X+x1, sb.Min.Y+y1)).(color.NRGBA)

			lerp := func(v00, v10, v01, v11 uint8) uint8 {
				top := float64(v00)*(1-fx) + float64(v10)*fx
				bot := float64(v01)*(1-fx) + float64(v11)*fx
				v := top*(1-fy) + bot*fy
				if v < 0 {
					return 0
				}
				if v > 255 {
					return 255
				}
				return uint8(v + 0.5)
			}
			dst.SetNRGBA(x, y, color.NRGBA{
				R: lerp(c00.R, c10.R, c01.R, c11.R),
				G: lerp(c00.G, c10.G, c01.G, c11.G),
				B: lerp(c00.B, c10.B, c01.B, c11.B),
				A: lerp(c00.A, c10.A, c01.A, c11.A),
			})
		}
	}
	return dst
}
