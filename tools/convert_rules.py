#!/usr/bin/env python3
# -*- coding: utf-8 -*-

"""
分布式存储日志分析系统 - 故障匹配特征规则转换工具
支持将类似 testdata/test_diagnose_rules.json 的诊断配置提取并转换为可直接在 Web 界面导入的 CSV / JSON 规则库文件。

用法示例:
    python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json -o testdata/rules.csv
    python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json -s BLOCK
    python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json --format json
"""

import argparse
import csv
import json
import os
import re
import sys


def normalize_severity(sev: str) -> str:
    """标准化严重级别为系统内置枚举 (FATAL, CRITICAL, WARNING, INFO)"""
    if not sev:
        return "CRITICAL"
    s = sev.strip().upper()
    if s in ("FATAL", "PANIC", "EMERGENCY"):
        return "FATAL"
    if s in ("ERROR", "ERR", "CRITICAL"):
        return "CRITICAL"
    if s in ("WARN", "WARNING"):
        return "WARNING"
    if s in ("INFO", "NOTICE", "DEBUG"):
        return "INFO"
    return "CRITICAL"


def infer_storage_type(rule_id: str, rule_name: str, default_type: str = "") -> str:
    """根据规则 ID 或名称自动推断所属存储组件分类"""
    if default_type:
        return default_type

    combined = f"{rule_id} {rule_name}".lower()
    if combined.startswith("block_") or "block" in combined:
        return "BLOCK"
    if "ceph" in combined or "osd" in combined or "mon" in combined or "pg" in combined:
        return "Ceph"
    if "hdfs" in combined or "datanode" in combined or "namenode" in combined:
        return "HDFS"
    if "minio" in combined or "s3" in combined or "bucket" in combined:
        return "MinIO"
    if "gluster" in combined or "brick" in combined:
        return "GlusterFS"
    if "cache" in combined:
        return "CACHE"
    if "index" in combined:
        return "INDEX"
    if "kernel" in combined or "os" in combined or "oom" in combined:
        return "Linux"
    return "Generic"


def convert_conclusion_placeholders(conclusion: str, mappings: dict) -> str:
    """
    将 JSON 规则 conclusion 中的变量占位符转换为分析系统支持的标准占位符:
    1. {var_raw} -> ${var} (原始捕获文本)
    2. {var} (若 var 存在于 mappings 字典中) -> ${map:var} (映射转换后的自然语言文本)
    3. {var} (若 var 不存在于 mappings 中) -> ${var} (原始捕获文本)
    """
    if not conclusion:
        return ""

    mapping_keys = set(mappings.keys()) if mappings else set()

    def replacer(match):
        content = match.group(1)
        if content.endswith("_raw"):
            var = content[:-4]
            return f"${{{var}}}"
        elif content in mapping_keys:
            return f"${{map:{content}}}"
        else:
            return f"${{{content}}}"

    # 使用原子替换，避免先替换 _raw 产生 ${var} 后又被二次替换成 $${map:var}
    return re.sub(r"(?<!\$)\{([a-zA-Z0-9_]+)\}", replacer, conclusion)


def extract_suggestion(conclusion: str, explicit_suggestion: str = "", mappings: dict = None) -> str:
    """如果未提供明确建议，尝试从结论或 mappings 中提取运维指导，或生成默认建议"""
    if explicit_suggestion and explicit_suggestion.strip():
        return explicit_suggestion.strip()

    sources = [conclusion or ""]
    if mappings:
        for sub in mappings.values():
            if isinstance(sub, dict):
                sources.extend(str(v) for v in sub.values())
            else:
                sources.append(str(sub))

    pattern = r"(需[要]?沿IO流[^\s，。]+|需[要]?[^，。]+继续往下分析|不需要继续往下分析|需[要]?[^，。]+分析|排查[^，。]+|检查[^，。]+)"
    for src in sources:
        match = re.search(pattern, src)
        if match:
            return match.group(1)

    return "请根据诊断结论排查对应存储组件与 I/O 链路状态"


def parse_rules_file(file_path: str, default_storage_type: str = "", default_file_pattern: str = "*"):
    """解析输入的规则 JSON 文件"""
    encodings = ["utf-8-sig", "utf-8", "gb18030", "gbk"]
    data = None
    for enc in encodings:
        try:
            with open(file_path, "r", encoding=enc) as f:
                data = json.load(f)
                break
        except Exception:
            continue

    if data is None:
        raise ValueError(f"无法解析文件 {file_path}，请确认其为有效的 JSON 格式")

    # 提取规则列表
    rules_raw = []
    if isinstance(data, list):
        rules_raw = data
    elif isinstance(data, dict):
        if "rules" in data and isinstance(data["rules"], list):
            rules_raw = data["rules"]
        elif "data" in data and isinstance(data["data"], list):
            rules_raw = data["data"]
        elif "items" in data and isinstance(data["items"], list):
            rules_raw = data["items"]
        else:
            for v in data.values():
                if isinstance(v, list) and len(v) > 0 and isinstance(v[0], dict) and ("pattern" in v[0] or "patterns" in v[0]):
                    rules_raw = v
                    break

    if not rules_raw:
        raise ValueError(f"未能从 {file_path} 中找到包含规则的列表 (rules/data/items)")

    converted_rules = []
    for idx, r in enumerate(rules_raw, start=1):
        rule_id = str(r.get("id") or f"rule_{idx}").strip()
        rule_name = str(r.get("name") or rule_id).strip()
        storage_type = str(r.get("storage_type") or infer_storage_type(rule_id, rule_name, default_storage_type)).strip()
        severity = normalize_severity(r.get("severity") or r.get("level") or "CRITICAL")
        file_path_pattern = str(r.get("file_path_pattern") or r.get("file_pattern") or default_file_pattern).strip()

        # 提取匹配特征 (支持 patterns 数组或单个 pattern 字段)
        patterns = []
        if "patterns" in r and isinstance(r["patterns"], list):
            patterns = [str(p) for p in r["patterns"] if str(p).strip()]
        elif "pattern" in r and str(r["pattern"]).strip():
            patterns = [str(r["pattern"]).strip()]

        if not patterns:
            continue

        options = r.get("options") or {}
        ignore_case = bool(options.get("ignore_case", False))

        mappings = r.get("mappings") or r.get("value_mapping") or {}
        conclusion = str(r.get("conclusion") or r.get("description") or "").strip()
        description = convert_conclusion_placeholders(conclusion, mappings)
        suggestion = extract_suggestion(conclusion, str(r.get("suggestion") or ""), mappings=mappings)

        # 序列化 mappings 字典为 JSON 字符串
        mapping_str = ""
        if mappings:
            mapping_str = json.dumps(mappings, ensure_ascii=False)

        # 每个 pattern 生成一条规则，多条时附带序号
        for p_idx, raw_pattern in enumerate(patterns, start=1):
            pattern = raw_pattern
            if ignore_case and not pattern.startswith("(?i)"):
                pattern = "(?i)" + pattern

            # 自动检测是否正则
            is_regex = bool(r.get("is_regex", True))
            if not is_regex and re.search(r"[\(\)\[\]\\\|\.\*\+\?\^]", pattern):
                is_regex = True

            curr_name = rule_name
            if len(patterns) > 1:
                curr_name = f"{rule_name} (模式 {p_idx})"

            if not curr_name.strip():
                print(f"⚠️ 警告: 第 {idx} 条规则缺少名称！", file=sys.stderr)

            if not pattern.strip():
                print(f"⚠️ 警告: 规则【{curr_name}】缺少匹配特征，已跳过", file=sys.stderr)
                continue

            # 校验正则表达式语法合法性
            if is_regex:
                try:
                    re.compile(pattern)
                except re.error as re_err:
                    print(f"⚠️ 警告: 规则【{curr_name}】正则表达式可能不合法: {re_err} (导入系统时将被严格校验拦截)", file=sys.stderr)

            # 智能推断架构分层 (Layer 1~5: 1物理硬件层, 2系统内核层, 3持久化层, 4服务层, 5计算业务层) 与角色 (origin / symptom)
            layer = int(r.get("layer", 0)) if str(r.get("layer", "")).isdigit() else 0
            role = str(r.get("role", "")).strip().lower()
            if layer <= 0 or not role:
                comb = f"{curr_name} {pattern} {storage_type} {description}".lower()
                if any(k in comb for k in ["buffer i/o", "medium error", "bad sector", "smart", "disk", "drive timeout", "nic ", "掉盘", "硬件"]):
                    inferred_layer, inferred_role = 1, "origin"
                elif any(k in comb for k in ["scsi", "out of memory", "oom", "kernel", "hung_task"]):
                    inferred_layer, inferred_role = 2, "origin"
                elif any(k in comb for k in ["task blocked", "read-only", "remounted", "mount", "client"]):
                    inferred_layer, inferred_role = 5, "symptom"
                elif any(k in comb for k in ["qos", "token", "concur", "throttle", "限流", "vaai", "timeout", "超时"]):
                    inferred_layer, inferred_role = 4, "symptom"
                else:
                    inferred_layer, inferred_role = 3, "origin"

                if layer <= 0:
                    layer = inferred_layer
                if not role:
                    role = inferred_role

            converted_rules.append({
                "name": curr_name,
                "storage_type": storage_type,
                "severity": severity,
                "pattern": pattern,
                "is_regex": is_regex,
                "file_path_pattern": file_path_pattern,
                "description": description,
                "suggestion": suggestion,
                "enabled": bool(r.get("enabled", True)),
                "value_mapping": mapping_str,
                "layer": layer,
                "role": role
            })

    return converted_rules


def export_to_csv(rules, output_file: str, with_bom: bool = True):
    """导出规则列表为符合系统导入规范的标准 RFC 4180 CSV 文件"""
    headers = [
        "name",
        "storage_type",
        "severity",
        "pattern",
        "is_regex",
        "file_path_pattern",
        "description",
        "suggestion",
        "enabled",
        "value_mapping",
        "layer",
        "role"
    ]

    os.makedirs(os.path.dirname(os.path.abspath(output_file)), exist_ok=True)

    encoding = "utf-8-sig" if with_bom else "utf-8"
    with open(output_file, "w", encoding=encoding, newline="") as f:
        writer = csv.DictWriter(f, fieldnames=headers, quoting=csv.QUOTE_MINIMAL)
        writer.writeheader()
        for rule in rules:
            row = dict(rule)
            row["is_regex"] = "true" if row["is_regex"] else "false"
            row["enabled"] = "true" if row["enabled"] else "false"
            writer.writerow(row)


def export_to_json(rules, output_file: str):
    """导出规则列表为标准 JSON 格式"""
    os.makedirs(os.path.dirname(os.path.abspath(output_file)), exist_ok=True)
    with open(output_file, "w", encoding="utf-8") as f:
        json.dump(rules, f, ensure_ascii=False, indent=2)


def main():
    parser = argparse.ArgumentParser(
        description="分布式系统日志分析系统 - 故障特征规则转换导出工具",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog="""
使用示例:
  1. 将 testdata/test_diagnose_rules.json 转换为 CSV 文件 (默认):
     python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json -o testdata/rules.csv

  2. 指定组件分类为 BLOCK 并导出:
     python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json -s BLOCK

  3. 转换为平台可直接导入的 JSON 格式:
     python3 tools/convert_rules.py -i testdata/test_diagnose_rules.json -o testdata/rules.json --format json
        """
    )
    parser.add_argument("-i", "--input", required=True, help="输入诊断规则 JSON 文件路径 (如 testdata/test_diagnose_rules.json)")
    parser.add_argument("-o", "--output", default="", help="输出目标文件路径 (默认输出为同名 .csv 文件)")
    parser.add_argument("-s", "--storage-type", default="", help="默认适用的存储组件类型 (如 BLOCK, Ceph, Generic，留空则自动推断)")
    parser.add_argument("-f", "--file-pattern", default="*", help="默认适用的日志文件匹配路径通配符 (默认: *)")
    parser.add_argument("--format", choices=["csv", "json"], default="csv", help="导出格式: csv (默认，方便表格查阅与导入) 或 json")
    parser.add_argument("--no-bom", action="store_true", help="不添加 UTF-8 BOM 头 (默认添加 BOM 以保证在 Windows Excel 中中文不乱码)")
    parser.add_argument("-v", "--verbose", action="store_true", help="打印详细转换日志与样例")

    args = parser.parse_args()

    input_path = os.path.abspath(args.input)
    if not os.path.exists(input_path):
        print(f"❌ 错误: 输入文件不存在: {input_path}", file=sys.stderr)
        sys.exit(1)

    output_path = args.output
    if not output_path:
        base, _ = os.path.splitext(input_path)
        output_path = f"{base}.{args.format}"
    output_path = os.path.abspath(output_path)

    print(f"🚀 开始解析规则文件: {input_path}")
    try:
        rules = parse_rules_file(input_path, default_storage_type=args.storage_type, default_file_pattern=args.file_pattern)
    except Exception as e:
        print(f"❌ 解析规则失败: {e}", file=sys.stderr)
        sys.exit(1)

    if not rules:
        print("⚠️ 警告: 未能转换出任何有效规则！", file=sys.stderr)
        sys.exit(1)

    print(f"✔ 成功解析提取出 {len(rules)} 条规则")

    if args.format == "csv":
        export_to_csv(rules, output_path, with_bom=not args.no_bom)
        print(f"✔ 已生成 Web 匹配特征库可导入的 CSV 文件: {output_path}")
    else:
        export_to_json(rules, output_path)
        print(f"✔ 已生成 Web 匹配特征库可导入的 JSON 文件: {output_path}")

    # 输出规则概览统计
    component_counts = {}
    sev_counts = {}
    for r in rules:
        c = r["storage_type"]
        component_counts[c] = component_counts.get(c, 0) + 1
        s = r["severity"]
        sev_counts[s] = sev_counts.get(s, 0) + 1

    print("\n📊 转换规则统计概览:")
    print(f"  • 组件分类: {', '.join(f'{k}: {v}条' for k, v in component_counts.items())}")
    print(f"  • 严重级别: {', '.join(f'{k}: {v}条' for k, v in sev_counts.items())}")

    if args.verbose or len(rules) <= 5:
        print("\n🔍 转换样例预览 (前 2 条):")
        for i, r in enumerate(rules[:2], 1):
            print(f"  [{i}] {r['name']} ({r['severity']} | {r['storage_type']})")
            print(f"      Pattern:     {r['pattern']}")
            print(f"      Description: {r['description']}")
            print(f"      Suggestion:  {r['suggestion']}")
            if r["value_mapping"]:
                print(f"      Mapping:     {r['value_mapping'][:80]}...")

    print("\n💡 导入方式说明:")
    print(f"  1. 打开系统 Web 界面 -> 导航至【规则管理】页面")
    print(f"  2. 点击右上角【导入规则 (CSV / JSON)】按钮")
    print(f"  3. 选择刚刚生成的文件: {output_path}")
    print(f"  4. 系统将自动去重合并并立即生效于后续的归档日志故障诊断！\n")


if __name__ == "__main__":
    main()
