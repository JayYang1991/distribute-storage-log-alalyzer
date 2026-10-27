#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
perf_flamegraph.py - Linux perf 文件调用栈解析与火焰图生成脚本

支持输入:
1. perf script 导出的多行调用栈文本
2. Brendan Gregg 折叠栈文本 (func1;func2 100)

支持输出:
1. 标准 Flame Graph JSON 数据结构 (供前端或分析系统读取)
2. 独立自包含交互式 HTML 火焰图文件 (双击即可浏览器打开查看，支持缩放下钻与搜索)

用法示例:
    python3 tools/perf_flamegraph.py perf.script -o flamegraph.json
    python3 tools/perf_flamegraph.py perf.script --html -o flamegraph.html
    python3 tools/perf_flamegraph.py folded.txt -o flamegraph.html
"""

import sys
import os
import re
import json
import argparse
from typing import Dict, List, Any, Optional

PERF_HEADER_RE = re.compile(
    r"^(\S.*?)\s+(\d+(?:/\d+)?)\s+(?:\[\d+\]\s+)?(?:\d+\.\d+:\s+)?(?:\d+\s+)?([a-zA-Z0-9_\-:]+):?"
)
ADDR_MODULE_RE = re.compile(r"^(?:0x)?[0-9a-fA-F]+\s+(\S.*?)(?:\s+\((.*?)\))?$")


def console_print(*values, **options):
    from datetime import datetime, timezone
    import builtins
    separator = options.pop("sep", " ")
    text = separator.join(str(value) for value in values)
    for line in text.split("\n"):
        builtins.print(f"[{datetime.now(timezone.utc).isoformat(timespec='milliseconds')}] {line}", **options)


class TimestampArgumentParser(argparse.ArgumentParser):
    def _print_message(self, message, file=None):
        if message:
            import sys
            console_print(message.rstrip("\n"), file=file or sys.stderr)


def clean_symbol(sym: str) -> str:
    sym = sym.strip()
    if "+0x" in sym:
        sym = sym.split("+0x")[0].strip()
    if sym.endswith("()"):
        sym = sym[:-2].strip()
    return sym


def parse_perf_stack_line(line: str) -> Dict[str, str]:
    m = ADDR_MODULE_RE.match(line)
    if m:
        name = clean_symbol(m.group(1))
        mod = m.group(2).strip() if m.group(2) else ""
        return {"name": name, "module": mod}

    parts = line.split()
    if not parts:
        return {"name": "", "module": ""}

    start_idx = 0
    first = parts[0]
    if first.startswith("0x") or (len(first) >= 4 and all(c in "0123456789abcdefABCDEF" for c in first)):
        start_idx = 1 if len(parts) > 1 else 0

    sym = parts[start_idx]
    mod = ""
    for p in parts[start_idx + 1:]:
        if p.startswith("(") or p.startswith("["):
            mod = p.strip("()[]")
            break

    return {"name": clean_symbol(sym), "module": mod}


def parse_perf_file(filepath: str) -> Dict[str, Any]:
    with open(filepath, "r", encoding="utf-8", errors="replace") as f:
        lines = f.readlines()

    # 嗅探折叠栈还是多行脚本
    is_collapsed = False
    for line in lines[:30]:
        s = line.strip()
        if not s or s.startswith("#"):
            continue
        if ";" in s and not s.startswith(" "):
            is_collapsed = True
            break

    stacks: List[Dict[str, Any]] = []

    if is_collapsed:
        for line in lines:
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            parts = line.rsplit(None, 1)
            if len(parts) == 2 and parts[1].isdigit():
                stack_str, count_str = parts[0], parts[1]
                count = int(count_str)
            else:
                stack_str = line
                count = 1
            funcs = [clean_symbol(p) for p in stack_str.split(";") if clean_symbol(p)]
            if funcs:
                stacks.append({"frames": [{"name": fn, "module": ""} for fn in funcs], "count": count})
    else:
        current_comm = "all"
        current_frames: List[Dict[str, str]] = []

        def flush_block():
            nonlocal current_frames
            if not current_frames:
                return
            # perf script 输出是 leaf-first，需要逆序为 root-to-leaf
            rev = [{"name": current_comm or "all", "module": "process"}]
            for f in reversed(current_frames):
                if f["name"] and f["name"] != "[unknown]":
                    rev.append(f)
            if len(rev) > 1:
                stacks.append({"frames": rev, "count": 1})
            current_frames = []

        for line in lines:
            line_str = line.rstrip("\r\n")
            trimmed = line_str.strip()
            if not trimmed or trimmed.startswith("#"):
                if not trimmed:
                    flush_block()
                continue

            header_match = PERF_HEADER_RE.match(trimmed)
            if header_match and not line_str.startswith(" ") and not line_str.startswith("\t"):
                flush_block()
                current_comm = clean_symbol(header_match.group(1))
                continue

            frame = parse_perf_stack_line(trimmed)
            if frame["name"]:
                current_frames.append(frame)

        flush_block()

    if not stacks:
        raise ValueError(f"未能从文件 '{filepath}' 中提取到有效的 perf 调用栈数据")

    # 构建前缀树 Trie
    root_trie = {
        "name": "all",
        "value": 0,
        "self": 0,
        "module": "",
        "children_map": {},
        "children": [],
    }

    total_samples = 0
    max_depth = 0
    hot_funcs: Dict[str, Dict[str, Any]] = {}
    processes = set()

    for s in stacks:
        cnt = s["count"]
        total_samples += cnt
        root_trie["value"] += cnt
        frames = s["frames"]
        if len(frames) > max_depth:
            max_depth = len(frames)
        if frames:
            processes.add(frames[0]["name"])

        visited = set()
        curr = root_trie
        for i, f in enumerate(frames):
            name = f["name"]
            mod = f.get("module", "")
            if name not in curr["children_map"]:
                node = {
                    "name": name,
                    "value": 0,
                    "self": 0,
                    "module": mod,
                    "children_map": {},
                    "children": [],
                }
                curr["children_map"][name] = node
                curr["children"].append(node)
            child = curr["children_map"][name]
            child["value"] += cnt
            if not child["module"] and mod:
                child["module"] = mod

            if i == len(frames) - 1:
                child["self"] += cnt

            if name not in hot_funcs:
                hot_funcs[name] = {"name": name, "module": mod, "self_samples": 0, "total_samples": 0}
            if not hot_funcs[name]["module"] and mod:
                hot_funcs[name]["module"] = mod
            if name not in visited:
                hot_funcs[name]["total_samples"] += cnt
                visited.add(name)
            if i == len(frames) - 1:
                hot_funcs[name]["self_samples"] += cnt

            curr = child

    def convert_node(t: Dict[str, Any]) -> Dict[str, Any]:
        node = {
            "name": t["name"],
            "value": t["value"],
            "self": t["self"],
            "module": t.get("module", ""),
            "percent": round(t["value"] * 100.0 / total_samples, 2) if total_samples > 0 else 0,
            "self_percent": round(t["self"] * 100.0 / total_samples, 2) if total_samples > 0 else 0,
            "children": [],
        }
        sorted_children = sorted(t["children"], key=lambda c: c["value"], reverse=True)
        for ch in sorted_children:
            node["children"].append(convert_node(ch))
        return node

    root_node = convert_node(root_trie)

    # 提取 Top 20 热点函数
    hot_list = list(hot_funcs.values())
    for hf in hot_list:
        hf["self_percent"] = round(hf["self_samples"] * 100.0 / total_samples, 2)
        hf["total_percent"] = round(hf["total_samples"] * 100.0 / total_samples, 2)

    hot_list.sort(key=lambda x: (x["self_samples"], x["total_samples"]), reverse=True)
    top_20 = hot_list[:20]

    return {
        "title": "Linux perf 性能分析与调用栈火焰图",
        "description": f"总采样样本: {total_samples} | 栈深度: {max_depth} | 进程数: {len(processes)}",
        "view_mode": "flamegraph",
        "total_points": total_samples,
        "flamegraph": {
            "root": root_node,
            "total_samples": total_samples,
            "max_depth": max_depth,
            "event_name": "cpu-clock / cycles",
            "top_functions": top_20,
            "processes": sorted(list(processes)),
        },
    }


def generate_html_flamegraph(data: Dict[str, Any]) -> str:
    """生成自包含、零外部依赖的交互式 HTML 火焰图"""
    json_data = json.dumps(data, ensure_ascii=False)
    return f"""<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>{data.get('title', 'Linux perf 火焰图')}</title>
<style>
  body {{
    margin: 0;
    padding: 16px;
    background: #0b0f19;
    color: #e2e8f0;
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Helvetica Neue", Arial, sans-serif;
  }}
  .header {{
    display: flex;
    justify-content: space-between;
    align-items: center;
    border-bottom: 1px solid #1e293b;
    padding-bottom: 12px;
    margin-bottom: 12px;
  }}
  .title {{
    font-size: 18px;
    font-weight: 700;
    color: #f8fafc;
    display: flex;
    align-items: center;
    gap: 8px;
  }}
  .badge {{
    background: #1e293b;
    color: #38bdf8;
    padding: 3px 8px;
    border-radius: 4px;
    font-size: 12px;
  }}
  .toolbar {{
    display: flex;
    gap: 10px;
    align-items: center;
    margin-bottom: 12px;
    flex-wrap: wrap;
  }}
  input[type="text"] {{
    background: #1e293b;
    border: 1px solid #334155;
    color: #fff;
    padding: 6px 12px;
    border-radius: 4px;
    font-size: 13px;
    outline: none;
    width: 240px;
  }}
  button {{
    background: #334155;
    border: 1px solid #475569;
    color: #f8fafc;
    padding: 6px 14px;
    border-radius: 4px;
    cursor: pointer;
    font-size: 13px;
  }}
  button:hover {{
    background: #475569;
  }}
  #flame-container {{
    position: relative;
    background: #020617;
    border: 1px solid #1e293b;
    border-radius: 6px;
    overflow-x: auto;
    padding: 10px;
    min-height: 500px;
  }}
  .flame-row {{
    display: flex;
    height: 20px;
    margin-bottom: 1px;
    position: relative;
  }}
  .flame-block {{
    position: absolute;
    height: 19px;
    box-sizing: border-box;
    border-radius: 2px;
    cursor: pointer;
    overflow: hidden;
    white-space: nowrap;
    text-overflow: ellipsis;
    font-size: 11px;
    line-height: 19px;
    padding: 0 4px;
    color: #fff;
    transition: opacity 0.15s;
    user-select: none;
  }}
  .flame-block:hover {{
    outline: 1px solid #fff;
    z-index: 10;
  }}
  .flame-block.highlight {{
    outline: 2px solid #ec4899 !important;
    background-color: #db2777 !important;
    z-index: 5;
  }}
  #tooltip {{
    position: fixed;
    display: none;
    background: rgba(15, 23, 42, 0.95);
    border: 1px solid #38bdf8;
    color: #fff;
    padding: 8px 12px;
    border-radius: 6px;
    font-size: 12px;
    pointer-events: none;
    z-index: 1000;
    box-shadow: 0 4px 20px rgba(0,0,0,0.5);
    max-width: 400px;
    word-break: break-all;
  }}
  .hot-table {{
    margin-top: 16px;
    width: 100%;
    border-collapse: collapse;
    font-size: 12px;
  }}
  .hot-table th, .hot-table td {{
    border: 1px solid #1e293b;
    padding: 6px 10px;
    text-align: left;
  }}
  .hot-table th {{
    background: #0f172a;
    color: #94a3b8;
  }}
</style>
</head>
<body>
  <div class="header">
    <div class="title">🔥 Linux perf 调用栈性能火焰图 <span class="badge" id="desc-badge"></span></div>
    <div>
      <button onclick="resetZoom()">↩ 重置缩放</button>
      <button onclick="toggleDirection()">🔄 切换火焰/冰柱模式</button>
    </div>
  </div>

  <div class="toolbar">
    <input type="text" id="search-input" placeholder="🔍 搜索函数符号 (如 vfs_read, malloc)..." oninput="onSearch(this.value)">
    <span id="search-count" style="font-size: 12px; color: #94a3b8;"></span>
  </div>

  <div id="flame-container"></div>
  <div id="tooltip"></div>

  <h3 style="margin-top: 24px; font-size: 15px; color: #f1f5f9;">📊 Top 20 性能热点函数排行榜</h3>
  <table class="hot-table" id="hot-table">
    <thead>
      <tr>
        <th>排名</th>
        <th>函数名称</th>
        <th>所属模块</th>
        <th>自身采样 (Self)</th>
        <th>自身占比 (%)</th>
        <th>总采样 (Total)</th>
        <th>总占比 (%)</th>
      </tr>
    </thead>
    <tbody id="hot-tbody"></tbody>
  </table>

  <script>
    const chartData = {json_data};
    const flameData = chartData.flamegraph;
    document.getElementById("desc-badge").innerText = `总采样: ${{flameData.total_samples}} | 最大深度: ${{flameData.max_depth}}`;

    let currentRoot = flameData.root;
    let isIcicle = false; // false: 火焰图 (底向上); true: 冰柱图 (顶向下)
    let searchKw = "";

    function stringToColor(str) {{
      let hash = 0;
      for (let i = 0; i < str.length; i++) {{
        hash = str.charCodeAt(i) + ((hash << 5) - hash);
      }}
      const h = Math.abs(hash % 50) + 10; // 10~60 暖色调 (红、橙、黄)
      const s = 75 + (Math.abs(hash) % 20);
      const l = 45 + (Math.abs(hash >> 2) % 15);
      return `hsl(${{h}}, ${{s}}%, ${{l}}%)`;
    }}

    function renderFlame() {{
      const container = document.getElementById("flame-container");
      container.innerHTML = "";
      const containerWidth = container.clientWidth - 20;

      // 展平当前根节点的层级数组
      const levels = [];
      function traverse(node, depth, leftPct, widthPct) {{
        if (widthPct < 0.05) return; // 过于微小忽略绘制
        if (!levels[depth]) levels[depth] = [];
        levels[depth].push({{ node, leftPct, widthPct }});

        let childLeft = leftPct;
        if (node.children && node.children.length > 0 && node.value > 0) {{
          for (const ch of node.children) {{
            const chWidth = (ch.value / node.value) * widthPct;
            traverse(ch, depth + 1, childLeft, chWidth);
            childLeft += chWidth;
          }}
        }}
      }}

      traverse(currentRoot, 0, 0, 100);

      const maxD = levels.length;
      container.style.height = `${{maxD * 22 + 20}}px`;

      for (let d = 0; d < maxD; d++) {{
        const rowItems = levels[d] || [];
        const yIdx = isIcicle ? d : (maxD - 1 - d);
        const topPx = yIdx * 21;

        for (const item of rowItems) {{
          const el = document.createElement("div");
          el.className = "flame-block";
          el.style.left = `${{item.leftPct}}%`;
          el.style.width = `${{Math.max(item.widthPct, 0.1)}}%`;
          el.style.top = `${{topPx}}px`;
          el.style.backgroundColor = stringToColor(item.node.name);
          el.innerText = item.node.name;

          if (searchKw && item.node.name.toLowerCase().includes(searchKw.toLowerCase())) {{
            el.classList.add("highlight");
          }}

          el.onclick = (e) => {{
            e.stopPropagation();
            currentRoot = item.node;
            renderFlame();
          }};

          el.onmouseenter = (e) => showTooltip(e, item.node);
          el.onmousemove = (e) => moveTooltip(e);
          el.onmouseleave = hideTooltip;

          container.appendChild(el);
        }}
      }}
    }}

    const tooltip = document.getElementById("tooltip");
    function showTooltip(e, node) {{
      tooltip.style.display = "block";
      tooltip.innerHTML = `
        <div style="font-weight:700; color:#38bdf8; font-size:13px; margin-bottom:4px;">${{node.name}}</div>
        ${{node.module ? `<div style="color:#94a3b8; margin-bottom:4px;">模块: ${{node.module}}</div>` : ''}}
        <div>总采样: <strong>${{node.value.toLocaleString()}}</strong> (${{node.percent}}%)</div>
        <div>自身耗时: <strong>${{node.self.toLocaleString()}}</strong> (${{node.self_percent}}%)</div>
        <div style="color:#64748b; margin-top:4px; font-size:11px;">💡 点击可下钻放大此调用栈</div>
      `;
      moveTooltip(e);
    }}
    function moveTooltip(e) {{
      tooltip.style.left = `${{e.clientX + 12}}px`;
      tooltip.style.top = `${{e.clientY + 12}}px`;
    }}
    function hideTooltip() {{
      tooltip.style.display = "none";
    }}

    function resetZoom() {{
      currentRoot = flameData.root;
      renderFlame();
    }}

    function toggleDirection() {{
      isIcicle = !isIcicle;
      renderFlame();
    }}

    function onSearch(kw) {{
      searchKw = kw.trim();
      let matchedSamples = 0;
      let matchedCount = 0;
      if (searchKw) {{
        function countMatched(n) {{
          if (n.name.toLowerCase().includes(searchKw.toLowerCase())) {{
            matchedCount++;
            matchedSamples += n.self;
          }}
          if (n.children) n.children.forEach(countMatched);
        }}
        countMatched(flameData.root);
        const pct = ((matchedSamples / flameData.total_samples) * 100).toFixed(2);
        document.getElementById("search-count").innerText = `命中 ${{matchedCount}} 个节点，累计自身采样: ${{matchedSamples}} (${{pct}}%)`;
      }} else {{
        document.getElementById("search-count").innerText = "";
      }}
      renderFlame();
    }}

    // 渲染热点函数表
    const tbody = document.getElementById("hot-tbody");
    (flameData.top_functions || []).forEach((fn, idx) => {{
      const tr = document.createElement("tr");
      tr.innerHTML = `
        <td>${{idx + 1}}</td>
        <td style="font-family:monospace; color:#38bdf8; cursor:pointer;" onclick="document.getElementById('search-input').value='${{fn.name}}'; onSearch('${{fn.name}}')">${{fn.name}}</td>
        <td style="color:#94a3b8;">${{fn.module || '-'}}</td>
        <td><strong>${{fn.self_samples.toLocaleString()}}</strong></td>
        <td><span style="color:#f59e0b;">${{fn.self_percent}}%</span></td>
        <td>${{fn.total_samples.toLocaleString()}}</td>
        <td>${{fn.total_percent}}%</td>
      `;
      tbody.appendChild(tr);
    }});

    window.addEventListener("resize", renderFlame);
    renderFlame();
  </script>
</body>
</html>
"""


def main():
    parser = TimestampArgumentParser(description="Linux perf 采样与调用栈火焰图解析生成工具")
    parser.add_argument("input", help="perf script 文本或折叠栈文件路径")
    parser.add_argument("-o", "--output", help="输出文件路径 (默认为标准输出或根据格式自动命名)")
    parser.add_argument("--html", action="store_true", help="输出独立自包含交互式 HTML 火焰图文件")

    args = parser.parse_args()

    if not os.path.exists(args.input):
        console_print(f"错误: 输入文件 '{args.input}' 不存在", file=sys.stderr)
        sys.exit(1)

    try:
        data = parse_perf_file(args.input)
    except Exception as e:
        console_print(f"解析失败: {e}", file=sys.stderr)
        sys.exit(2)

    if args.html:
        html_content = generate_html_flamegraph(data)
        out_path = args.output or "flamegraph.html"
        with open(out_path, "w", encoding="utf-8") as f:
            f.write(html_content)
        console_print(f"✅ 成功生成交互式 HTML 火焰图: {out_path}")
    else:
        out_json = json.dumps(data, ensure_ascii=False, indent=2)
        if args.output:
            with open(args.output, "w", encoding="utf-8") as f:
                f.write(out_json)
            console_print(f"✅ 成功导出 Flame Graph JSON 数据: {args.output}")
        else:
            print(out_json)


if __name__ == "__main__":
    main()
