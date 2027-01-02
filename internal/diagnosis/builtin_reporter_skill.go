package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"

	"dist-log-analyzer/internal/model"
)

// BuiltinWordReportSkillID identifies the standard built-in Word report generation skill
// automatically injected into remote reporter tasks.
const BuiltinWordReportSkillID = "builtin-word-report-renderer"

const builtinWordReportSkillMD = `---
name: builtin-word-report-renderer
description: 使用标准化 Python 脚本 (python-docx) 将 Markdown 报告骨架与 inputs/report_context.json 确定性渲染为企业级 Word (.docx) 诊断报告。
---

# 标准化 Word 诊断报告渲染技能

本技能实现**分析叙述与排版渲染分离**，避免每次手写大量 python-docx 代码导致耗时高、版式漂移或抄错日志。

## 标准工作流

1. 读取 ` + "`../inputs/report_context.json`" + `，了解：
   - 故障标题（` + "`title`" + `）、任务 ID（` + "`job_id`" + `）、根因组件（` + "`root_cause_component`" + `）、结论摘要（` + "`root_summary`" + `）与各成员阶段报告（` + "`member_reports`" + `）
   - 已校验证据清单（` + "`evidence`" + `，含 ` + "`id`" + `、` + "`file`" + `、` + "`line_start`" + `、` + "`line_end`" + `、` + "`sha256_short`" + `、` + "`content`" + `）
   - 群聊截图索引（` + "`media_items`" + `，含 ` + "`image_id`" + `、` + "`rel_path`" + `、` + "`vision_summary`" + `）
   - 报告模板（` + "`report_template`" + `）、写作要求（` + "`writer_instructions`" + `）、输出基名（` + "`base_filename`" + `）
2. 撰写 Markdown 报告草稿 ` + "`report.md`" + `：
   - **不要手抄原始日志行**，引用日志证据时单独成行写 ` + "`{{evidence:<evidence_id>}}`" + `
   - **引用群聊截图时**单独成行写 ` + "`{{image:<image_id>}}`" + `
   - 如需统计图表，可用 Python 生成 PNG 后单独成行用 ` + "`![图表说明](path/to/chart.png)`" + ` 引用
3. 调用标准化渲染脚本生成 Word 文档：
   ` + "```bash" + `
   python3 "$TASK_SKILLS/builtin-word-report-renderer/scripts/render_report.py" \
     --context ../inputs/report_context.json \
     --markdown report.md \
     --output ../outputs/<base_filename>.docx
   ` + "```" + `
   - 可选参数：` + "`--template /path/to/company_template.docx`" + `（套用企业母版）、` + "`--archive-dir /inputs`" + `（显式指定只读归档挂载目录）
4. 调用 ` + "`submit_analysis_artifact`" + ` 上传产物（` + "`source_path: \"outputs/<base_filename>.docx\"`" + `，` + "`file_type: \"report\"`" + `，` + "`description`" + ` 简述报告内容）。
5. 若宿主机缺少 ` + "`python-docx`" + `，脚本会返回明确提示；请在最终 JSON 的 ` + "`result.report`" + ` 中保留完整 Markdown 骨架正文，平台会自动使用内置渲染器兜底生成 Word 文档。
`

const builtinWordReportRenderPy = `#!/usr/bin/env python3
"""Deterministic Markdown + report_context.json -> corporate-grade Word (.docx) renderer.

Requires: python-docx (pip install python-docx)
"""

import argparse
import datetime
import json
import os
import re
import sys
from pathlib import Path

try:
    import docx
    from docx.enum.table import WD_TABLE_ALIGNMENT
    from docx.enum.text import WD_ALIGN_PARAGRAPH
    from docx.oxml import OxmlElement, parse_xml
    from docx.oxml.ns import nsdecls, qn
    from docx.shared import Inches, Pt, RGBColor
except ImportError:
    sys.stderr.write(
        "ERROR: python-docx is not installed. Install it via 'pip install python-docx' "
        "or return the Markdown skeleton in result.report for Manager built-in fallback.\n"
    )
    sys.exit(2)

EAST_ASIA_FONT = "Microsoft YaHei"
LATIN_FONT = "Calibri"
MONO_FONT = "Consolas"
PRIMARY_HEX = "1E3A8A"
ACCENT_HEX = "3B82F6"
LIGHT_BG_HEX = "F1F5F9"
HEADER_BG_HEX = "EFF6FF"
ZEBRA_HEX = "F8FAFC"
BORDER_HEX = "CBD5E1"
TEXT_MUTED = RGBColor(0x47, 0x55, 0x69)
TEXT_PRIMARY = RGBColor(0x1E, 0x29, 0x3B)
TEXT_NAVY = RGBColor(0x1E, 0x3A, 0x8A)

PLACEHOLDER_RE = re.compile(r"^\s*\{\{\s*(evidence|image)\s*:\s*([^{}\s]+)\s*\}\}\s*$")
IMAGE_MD_RE = re.compile(r"^\s*!\[([^\]]*)\]\(([^)]+)\)\s*$")
HEADING_RE = re.compile(r"^(#{1,6})\s+(.*)$")
BULLET_RE = re.compile(r"^(\s*)[-*+]\s+(.*)$")
ORDERED_RE = re.compile(r"^(\s*)(\d+)[.)]\s+(.*)$")
QUOTE_RE = re.compile(r"^>\s?(.*)$")
HR_RE = re.compile(r"^([-*_]\s*){3,}$")
INLINE_RE = re.compile(
    r"(\*\*[^*\n]+\*\*|\x60[^\x60\n]+\x60|\[[^\]\n]+\]\([^)\n]+\)|\*[^*\n]+\*)"
)


def set_run_font(run, latin=LATIN_FONT, east_asia=EAST_ASIA_FONT, size_pt=None, bold=None, italic=None, color=None):
    run.font.name = latin
    rPr = run._r.get_or_add_rPr()
    rFonts = rPr.find(qn("w:rFonts"))
    if rFonts is None:
        rFonts = OxmlElement("w:rFonts")
        rPr.insert(0, rFonts)
    rFonts.set(qn("w:ascii"), latin)
    rFonts.set(qn("w:hAnsi"), latin)
    rFonts.set(qn("w:cs"), latin)
    rFonts.set(qn("w:eastAsia"), east_asia)
    if size_pt is not None:
        run.font.size = Pt(size_pt)
    if bold is not None:
        run.bold = bold
    if italic is not None:
        run.italic = italic
    if color is not None:
        run.font.color.rgb = color


def set_paragraph_shading(paragraph, fill_hex):
    pPr = paragraph._p.get_or_add_pPr()
    shd = parse_xml(f'<w:shd {nsdecls("w")} w:val="clear" w:color="auto" w:fill="{fill_hex}"/>')
    pPr.append(shd)


def set_paragraph_border(paragraph, side, color_hex, sz="12", space="6"):
    pPr = paragraph._p.get_or_add_pPr()
    pBdr = pPr.find(qn("w:pBdr"))
    if pBdr is None:
        pBdr = OxmlElement("w:pBdr")
        pPr.append(pBdr)
    edge = OxmlElement(f"w:{side}")
    edge.set(qn("w:val"), "single")
    edge.set(qn("w:sz"), str(sz))
    edge.set(qn("w:space"), str(space))
    edge.set(qn("w:color"), color_hex)
    pBdr.append(edge)


def set_cell_shading(cell, fill_hex):
    tcPr = cell._tc.get_or_add_tcPr()
    shd = parse_xml(f'<w:shd {nsdecls("w")} w:val="clear" w:color="auto" w:fill="{fill_hex}"/>')
    tcPr.append(shd)


def set_cell_margins(cell, top=80, bottom=80, left=120, right=120):
    tcPr = cell._tc.get_or_add_tcPr()
    tcMar = OxmlElement("w:tcMar")
    for side, val in (("top", top), ("bottom", bottom), ("left", left), ("right", right)):
        node = OxmlElement(f"w:{side}")
        node.set(qn("w:w"), str(val))
        node.set(qn("w:type"), "dxa")
        tcMar.append(node)
    tcPr.append(tcMar)


def set_table_borders(table, color_hex=BORDER_HEX, sz="4"):
    tblPr = table._tbl.tblPr
    borders = parse_xml(
        f'<w:tblBorders {nsdecls("w")}>'
        f'<w:top w:val="single" w:sz="{sz}" w:space="0" w:color="{color_hex}"/>'
        f'<w:left w:val="single" w:sz="{sz}" w:space="0" w:color="{color_hex}"/>'
        f'<w:bottom w:val="single" w:sz="{sz}" w:space="0" w:color="{color_hex}"/>'
        f'<w:right w:val="single" w:sz="{sz}" w:space="0" w:color="{color_hex}"/>'
        f'<w:insideH w:val="single" w:sz="{sz}" w:space="0" w:color="{color_hex}"/>'
        f'<w:insideV w:val="single" w:sz="{sz}" w:space="0" w:color="{color_hex}"/>'
        f'</w:tblBorders>'
    )
    tblPr.append(borders)


def configure_styles(document):
    normal = document.styles["Normal"]
    normal.font.name = LATIN_FONT
    normal.font.size = Pt(10.5)
    normal.font.color.rgb = TEXT_PRIMARY
    rPr = normal.element.get_or_add_rPr()
    rFonts = rPr.find(qn("w:rFonts"))
    if rFonts is None:
        rFonts = OxmlElement("w:rFonts")
        rPr.insert(0, rFonts)
    for attr in ("w:ascii", "w:hAnsi", "w:cs"):
        rFonts.set(qn(attr), LATIN_FONT)
    rFonts.set(qn("w:eastAsia"), EAST_ASIA_FONT)
    normal.paragraph_format.line_spacing = 1.25
    normal.paragraph_format.space_after = Pt(5)

    for lvl, sz, before, after in ((1, 18, 14, 6), (2, 14, 12, 5), (3, 12, 9, 4), (4, 11, 7, 3)):
        st_name = f"Heading {lvl}"
        if st_name not in document.styles:
            continue
        st = document.styles[st_name]
        st.font.name = LATIN_FONT
        st.font.size = Pt(sz)
        st.font.bold = True
        st.font.color.rgb = TEXT_NAVY if lvl <= 2 else TEXT_PRIMARY
        srPr = st.element.get_or_add_rPr()
        srFonts = srPr.find(qn("w:rFonts"))
        if srFonts is None:
            srFonts = OxmlElement("w:rFonts")
            srPr.insert(0, srFonts)
        for attr in ("w:ascii", "w:hAnsi", "w:cs"):
            srFonts.set(qn(attr), LATIN_FONT)
        srFonts.set(qn("w:eastAsia"), EAST_ASIA_FONT)
        st.paragraph_format.space_before = Pt(before)
        st.paragraph_format.space_after = Pt(after)


def add_page_number_footer(document):
    section = document.sections[0]
    footer = section.footer
    p = footer.paragraphs[0]
    p.alignment = WD_ALIGN_PARAGRAPH.CENTER
    r1 = p.add_run("第 ")
    set_run_font(r1, size_pt=9, color=TEXT_MUTED)
    fld = OxmlElement("w:fldSimple")
    fld.set(qn("w:instr"), "PAGE")
    p._p.append(fld)
    r2 = p.add_run(" 页")
    set_run_font(r2, size_pt=9, color=TEXT_MUTED)


def write_inline_markdown(paragraph, text, force_bold=False, base_color=None, size_pt=None):
    pos = 0
    for m in INLINE_RE.finditer(text):
        if m.start() > pos:
            r = paragraph.add_run(text[pos:m.start()])
            set_run_font(r, size_pt=size_pt, bold=force_bold, color=base_color)
        token = m.group(0)
        if token.startswith("**") and token.endswith("**"):
            r = paragraph.add_run(token[2:-2])
            set_run_font(r, size_pt=size_pt, bold=True, color=base_color)
        elif token.startswith("\x60") and token.endswith("\x60"):
            r = paragraph.add_run(token[1:-1])
            set_run_font(r, latin=MONO_FONT, east_asia=EAST_ASIA_FONT, size_pt=9.5 if size_pt is None else size_pt, bold=force_bold, color=RGBColor(0x0F, 0x17, 0x2A))
            shd = parse_xml(f'<w:shd {nsdecls("w")} w:val="clear" w:color="auto" w:fill="F1F5F9"/>')
            r._r.get_or_add_rPr().append(shd)
        elif token.startswith("[") and "](" in token and token.endswith(")"):
            sep = token.index("](")
            label = token[1:sep]
            url = token[sep + 2:-1]
            r = paragraph.add_run(f"{label} ({url})" if url and url != label else label)
            set_run_font(r, size_pt=size_pt, bold=force_bold, color=RGBColor(0x1D, 0x4E, 0xD8))
        elif token.startswith("*") and token.endswith("*"):
            r = paragraph.add_run(token[1:-1])
            set_run_font(r, size_pt=size_pt, bold=force_bold, italic=True, color=base_color)
        pos = m.end()
    if pos < len(text):
        r = paragraph.add_run(text[pos:])
        set_run_font(r, size_pt=size_pt, bold=force_bold, color=base_color)


def add_title_banner(document, ctx):
    title = (ctx.get("title") or "分布式存储系统诊断报告").strip()
    p_title = document.add_paragraph()
    p_title.paragraph_format.space_before = Pt(4)
    p_title.paragraph_format.space_after = Pt(4)
    r_title = p_title.add_run(title)
    set_run_font(r_title, size_pt=22, bold=True, color=TEXT_NAVY)

    meta_parts = []
    if ctx.get("job_id"):
        meta_parts.append(f"任务 ID：{ctx['job_id']}")
    if ctx.get("root_cause_component"):
        meta_parts.append(f"根因组件：{ctx['root_cause_component']}")
    meta_parts.append("生成时间：" + datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%d %H:%M UTC"))
    p_meta = document.add_paragraph()
    p_meta.paragraph_format.space_after = Pt(6)
    set_paragraph_border(p_meta, "bottom", PRIMARY_HEX, sz="12", space="6")
    r_meta = p_meta.add_run("  |  ".join(meta_parts))
    set_run_font(r_meta, size_pt=9.5, color=TEXT_MUTED)

    if ctx.get("symptom"):
        p_sym = document.add_paragraph()
        p_sym.paragraph_format.space_before = Pt(4)
        p_sym.paragraph_format.space_after = Pt(8)
        set_paragraph_shading(p_sym, HEADER_BG_HEX)
        set_paragraph_border(p_sym, "left", ACCENT_HEX, sz="18", space="8")
        r_lbl = p_sym.add_run("故障现象：")
        set_run_font(r_lbl, size_pt=10, bold=True, color=TEXT_NAVY)
        r_val = p_sym.add_run(str(ctx["symptom"]).strip())
        set_run_font(r_val, size_pt=10, color=TEXT_PRIMARY)


def add_code_box(document, header, content):
    if header:
        ph = document.add_paragraph()
        ph.paragraph_format.space_before = Pt(5)
        ph.paragraph_format.space_after = Pt(0)
        set_paragraph_shading(ph, HEADER_BG_HEX)
        set_paragraph_border(ph, "left", PRIMARY_HEX, sz="12", space="6")
        rh = ph.add_run(header)
        set_run_font(rh, size_pt=9, bold=True, color=TEXT_NAVY)
    lines = str(content or "").replace("\r\n", "\n").split("\n")
    if len(lines) > 120:
        lines = lines[:120] + [f"... (truncated {len(lines) - 120} lines)"]
    for idx, ln in enumerate(lines):
        pl = document.add_paragraph()
        pl.paragraph_format.space_before = Pt(0)
        pl.paragraph_format.space_after = Pt(4 if idx == len(lines) - 1 else 0)
        pl.paragraph_format.line_spacing = 1.05
        set_paragraph_shading(pl, LIGHT_BG_HEX)
        set_paragraph_border(pl, "left", BORDER_HEX, sz="8", space="6")
        rl = pl.add_run(ln)
        set_run_font(rl, latin=MONO_FONT, east_asia=EAST_ASIA_FONT, size_pt=8.5, color=RGBColor(0x0F, 0x17, 0x2A))


def add_styled_table(document, rows):
    if not rows:
        return
    num_cols = max(len(r) for r in rows)
    table = document.add_table(rows=len(rows), cols=num_cols)
    table.alignment = WD_TABLE_ALIGNMENT.CENTER
    table.autofit = False
    set_table_borders(table)
    col_width = Inches(6.5 / max(num_cols, 1))
    for r_idx, row in enumerate(rows):
        tr = table.rows[r_idx]
        if r_idx == 0:
            trPr = tr._tr.get_or_add_trPr()
            trPr.append(OxmlElement("w:tblHeader"))
        for c_idx in range(num_cols):
            cell = tr.cells[c_idx]
            cell.width = col_width
            set_cell_margins(cell)
            txt = row[c_idx] if c_idx < len(row) else ""
            p = cell.paragraphs[0]
            p.paragraph_format.space_before = Pt(0)
            p.paragraph_format.space_after = Pt(0)
            if r_idx == 0:
                set_cell_shading(cell, PRIMARY_HEX)
                write_inline_markdown(p, txt, force_bold=True, base_color=RGBColor(0xFF, 0xFF, 0xFF), size_pt=9.5)
            else:
                if r_idx % 2 == 0:
                    set_cell_shading(cell, ZEBRA_HEX)
                write_inline_markdown(p, txt, force_bold=False, base_color=TEXT_PRIMARY, size_pt=9.5)
    sp = document.add_paragraph()
    sp.paragraph_format.space_before = Pt(0)
    sp.paragraph_format.space_after = Pt(4)


def resolve_archive_file(rel_path, archive_dirs):
    if not rel_path:
        return None
    norm = os.path.normpath(rel_path).replace("\\", "/")
    if norm.startswith("/") or norm.startswith("..") or "/../" in norm:
        return None
    for root in archive_dirs:
        if not root:
            continue
        root_abs = os.path.abspath(root)
        cand = os.path.abspath(os.path.join(root_abs, norm))
        if (cand == root_abs or cand.startswith(root_abs + os.sep)) and os.path.isfile(cand):
            return cand
    return None


def add_image_block(document, img_path, caption="", vision_summary=""):
    try:
        p = document.add_paragraph()
        p.alignment = WD_ALIGN_PARAGRAPH.CENTER
        p.paragraph_format.space_before = Pt(6)
        p.paragraph_format.space_after = Pt(2)
        p.add_run().add_picture(img_path, width=Inches(6.0))
    except Exception as exc:
        pw = document.add_paragraph()
        rw = pw.add_run(f"[图片嵌入失败: {os.path.basename(img_path)} - {exc}]")
        set_run_font(rw, size_pt=9, italic=True, color=TEXT_MUTED)
        return
    if caption:
        pc = document.add_paragraph()
        pc.alignment = WD_ALIGN_PARAGRAPH.CENTER
        pc.paragraph_format.space_after = Pt(2 if vision_summary else 6)
        rc = pc.add_run(caption)
        set_run_font(rc, size_pt=9, italic=True, color=TEXT_MUTED)
    if vision_summary:
        pv = document.add_paragraph()
        pv.paragraph_format.space_after = Pt(6)
        rv = pv.add_run(f"视觉摘要：{vision_summary}")
        set_run_font(rv, size_pt=9, color=TEXT_MUTED)


def parse_table_row(line):
    s = line.strip()
    if s.startswith("|"):
        s = s[1:]
    if s.endswith("|"):
        s = s[:-1]
    return [c.strip() for c in s.split("|")]


def is_table_sep(line):
    s = line.strip().strip("|")
    return all(set(part.strip()).issubset({":", "-", " "}) for part in s.split("|"))


def render_markdown(document, md_text, ctx, archive_dirs, md_dir):
    ev_map = {str(e.get("id")): e for e in (ctx.get("evidence") or []) if e.get("id")}
    media_map = {str(m.get("image_id")): m for m in (ctx.get("media_items") or []) if m.get("image_id")}

    lines = md_text.replace("\r\n", "\n").split("\n")
    in_code = False
    code_lang = ""
    code_buf = []
    table_rows = []

    def flush_table():
        nonlocal table_rows
        if table_rows:
            add_styled_table(document, table_rows)
            table_rows = []

    for raw_line in lines:
        trimmed = raw_line.strip()
        if trimmed.startswith("` + "```" + `"):
            flush_table()
            if not in_code:
                in_code = True
                code_lang = trimmed[3:].strip()
                code_buf = []
            else:
                add_code_box(document, code_lang, "\n".join(code_buf))
                in_code = False
                code_lang = ""
                code_buf = []
            continue
        if in_code:
            code_buf.append(raw_line)
            continue
        if not trimmed:
            flush_table()
            continue
        if trimmed.startswith("|") and trimmed.endswith("|") and trimmed.count("|") >= 2:
            if not is_table_sep(trimmed):
                table_rows.append(parse_table_row(trimmed))
            continue
        flush_table()

        pm = PLACEHOLDER_RE.match(raw_line)
        if pm:
            kind, ref_id = pm.group(1), pm.group(2)
            if kind == "evidence":
                ev = ev_map.get(ref_id)
                if ev:
                    hdr = f"证据 {ref_id} · {ev.get('file', '')}:{ev.get('line_start', 0)}-{ev.get('line_end', 0)}"
                    if ev.get("sha256_short"):
                        hdr += f" · sha256:{ev['sha256_short']}"
                    add_code_box(document, hdr, ev.get("content", ""))
                else:
                    pw = document.add_paragraph()
                    rw = pw.add_run(f"[未找到已校验证据: {ref_id}]")
                    set_run_font(rw, size_pt=9, italic=True, color=TEXT_MUTED)
            else:
                m = media_map.get(ref_id)
                img_path = resolve_archive_file(m.get("rel_path", ""), archive_dirs) if m else None
                if img_path:
                    cap = (m.get("context_text") or m.get("original_name") or ref_id).strip()
                    if m.get("sender_name"):
                        cap += f" · 发送人：{m['sender_name']}"
                    add_image_block(document, img_path, f"{ref_id} {cap}", (m.get("vision_summary") or "").strip())
                else:
                    pw = document.add_paragraph()
                    rw = pw.add_run(f"[未找到群聊截图原图: {ref_id}]")
                    set_run_font(rw, size_pt=9, italic=True, color=TEXT_MUTED)
            continue

        im = IMAGE_MD_RE.match(raw_line)
        if im:
            alt, target = im.group(1).strip(), im.group(2).strip()
            img_path = target if os.path.isfile(target) else os.path.join(md_dir, target)
            if os.path.isfile(img_path):
                add_image_block(document, img_path, alt)
            else:
                pw = document.add_paragraph()
                write_inline_markdown(pw, f"[图片不存在: {alt or target}]", base_color=TEXT_MUTED, size_pt=9)
            continue

        if HR_RE.match(trimmed):
            ph = document.add_paragraph()
            ph.paragraph_format.space_before = Pt(4)
            ph.paragraph_format.space_after = Pt(6)
            set_paragraph_border(ph, "bottom", BORDER_HEX, sz="6", space="1")
            continue

        hm = HEADING_RE.match(trimmed)
        if hm:
            lvl = min(len(hm.group(1)), 4)
            document.add_heading(hm.group(2).strip(), level=lvl)
            continue

        qm = QUOTE_RE.match(trimmed)
        if qm:
            pq = document.add_paragraph()
            pq.paragraph_format.left_indent = Inches(0.25)
            pq.paragraph_format.space_before = Pt(2)
            pq.paragraph_format.space_after = Pt(4)
            set_paragraph_shading(pq, ZEBRA_HEX)
            set_paragraph_border(pq, "left", ACCENT_HEX, sz="12", space="6")
            write_inline_markdown(pq, qm.group(1).strip(), base_color=TEXT_MUTED)
            continue

        bm = BULLET_RE.match(raw_line)
        if bm:
            depth = min(len(bm.group(1).replace("\t", "  ")) // 2, 2)
            pb = document.add_paragraph()
            pb.paragraph_format.left_indent = Inches(0.25 + depth * 0.25)
            pb.paragraph_format.first_line_indent = Inches(-0.15)
            pb.paragraph_format.space_after = Pt(2)
            bullet_char = "• " if depth == 0 else ("◦ " if depth == 1 else "▪ ")
            rb = pb.add_run(bullet_char)
            set_run_font(rb, bold=True, color=TEXT_NAVY)
            write_inline_markdown(pb, bm.group(2).strip())
            continue

        om = ORDERED_RE.match(raw_line)
        if om:
            depth = min(len(om.group(1).replace("\t", "  ")) // 2, 2)
            po = document.add_paragraph()
            po.paragraph_format.left_indent = Inches(0.28 + depth * 0.25)
            po.paragraph_format.first_line_indent = Inches(-0.18)
            po.paragraph_format.space_after = Pt(2)
            rn = po.add_run(f"{om.group(2)}. ")
            set_run_font(rn, bold=True, color=TEXT_NAVY)
            write_inline_markdown(po, om.group(3).strip())
            continue

        p = document.add_paragraph()
        write_inline_markdown(p, trimmed)

    if in_code and code_buf:
        add_code_box(document, code_lang, "\n".join(code_buf))
    flush_table()


def main():
    parser = argparse.ArgumentParser(description="Render diagnostic report DOCX from Markdown and report_context.json")
    parser.add_argument("--context", required=True, help="Path to inputs/report_context.json")
    parser.add_argument("--markdown", required=True, help="Path to Markdown report skeleton")
    parser.add_argument("--output", required=True, help="Destination .docx path")
    parser.add_argument("--template", default="", help="Optional corporate .docx template")
    parser.add_argument("--archive-dir", default="", help="Optional read-only archive root directory")
    args = parser.parse_args()

    ctx = json.loads(Path(args.context).read_text(encoding="utf-8"))
    md_text = Path(args.markdown).read_text(encoding="utf-8")
    md_dir = os.path.dirname(os.path.abspath(args.markdown))
    ctx_dir = os.path.dirname(os.path.abspath(args.context))

    archive_dirs = [args.archive_dir, "/inputs", ctx_dir]
    if args.template and os.path.isfile(args.template):
        document = docx.Document(args.template)
    else:
        document = docx.Document()
        section = document.sections[0]
        section.top_margin = Inches(0.75)
        section.bottom_margin = Inches(0.75)
        section.left_margin = Inches(0.75)
        section.right_margin = Inches(0.75)

    configure_styles(document)
    add_page_number_footer(document)
    add_title_banner(document, ctx)
    render_markdown(document, md_text, ctx, archive_dirs, md_dir)

    out_path = os.path.abspath(args.output)
    os.makedirs(os.path.dirname(out_path), exist_ok=True)
    document.save(out_path)
    print(f"OK: wrote {out_path} ({os.path.getsize(out_path)} bytes)")


if __name__ == "__main__":
    main()
`

// BuiltinWordReportSkill returns the standardized built-in skill injected into remote reporter tasks.
func BuiltinWordReportSkill() model.DiagnosisSkill {
	files := map[string]string{
		"scripts/render_report.py": builtinWordReportRenderPy,
	}
	h := sha256.New()
	_, _ = h.Write([]byte(builtinWordReportSkillMD))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(builtinWordReportRenderPy))
	return model.DiagnosisSkill{
		ID:            BuiltinWordReportSkillID,
		Name:          "标准化 Word 报告渲染器 (python-docx)",
		Description:   "通过标准化 render_report.py 脚本将 Markdown 骨架与 inputs/report_context.json 确定性渲染为专业 Word (.docx) 报告。",
		Content:       builtinWordReportSkillMD,
		Files:         files,
		Version:       1,
		ContentSHA256: hex.EncodeToString(h.Sum(nil)),
		Status:        "published",
		AlwaysApply:   true,
		Compatibility: "remote",
		Tags:          []string{"report", "docx", "builtin"},
		RequiresBins:  []string{"python3"},
	}
}
