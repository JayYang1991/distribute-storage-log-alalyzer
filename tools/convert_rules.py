#!/usr/bin/env python3
# -*- coding: utf-8 -*-

"""
分布式系统日志分析系统 - 故障匹配特征规则与误报过滤转换工具
支持将类似 testdata/test_diagnose_and_noise_rules.json 的诊断与消噪配置提取并转换为可直接在 Web 界面导入的 CSV / JSON 规则库文件。

用法示例:
    # 1. 基础转换（默认同时导出诊断规则与误报规则）
    python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -o testdata/rules.csv

    # 2. 仅转换误报与假告警过滤规则
    python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -t noise -o testdata/noise_rules.csv

    # 3. 指定组件分类与输出格式为 JSON
    python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -s INDEX --format json
"""

import argparse
import csv
import json
import os
import re
import sys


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
    """根据规则 ID 或名称自动推断所属组件分类"""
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


def infer_storage_type_from_filter(filter_pattern: str, default_type: str = "") -> str:
    r"""从初筛正则 (如 \[(WARN|ERR|ERROR|WARNING)\].*\[INDEX\]) 中智能提取组件分类"""
    if default_type:
        return default_type
    if not filter_pattern:
        return "ALL"

    matches = re.findall(r"\\?\[([A-Za-z0-9_]+)\\?\]", filter_pattern)
    for tag in matches:
        upper = tag.upper()
        if upper not in ("WARN", "WARNING", "ERR", "ERROR", "INFO", "FATAL", "DEBUG"):
            return upper

    lower = filter_pattern.lower()
    if "index" in lower:
        return "INDEX"
    if "block" in lower:
        return "BLOCK"
    if "cache" in lower:
        return "CACHE"
    if "ceph" in lower or "osd" in lower:
        return "Ceph"
    if "hdfs" in lower:
        return "HDFS"
    if "minio" in lower or "s3" in lower:
        return "MinIO"
    if "gluster" in lower:
        return "GlusterFS"
    return "ALL"


def extract_noise_reason(pattern: str, storage_type: str = "") -> str:
    """智能提炼误报/假告警免检原因"""
    clean_pat = pattern.strip()
    match = re.match(r"^([a-zA-Z0-9_]{3,})", clean_pat)
    func_name = match.group(1) if match else ""

    prefix = f"[{storage_type}] " if storage_type and storage_type != "ALL" else ""
    if func_name:
        return f"{prefix}过滤已知良性误报与抑制打印日志: {func_name}"
    return f"{prefix}未匹配日志排除模式 (假告警/误报过滤)"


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

    return "请根据诊断结论排查对应组件与节点链路状态"


def parse_rules_file(
    file_path: str,
    target_type: str = "all",
    default_storage_type: str = "",
    default_file_pattern: str = "*",
    noise_match_type: str = "regex"
):
    """解析输入的规则 JSON 文件，提取诊断规则与误报过滤规则"""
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

    # 1. 提取诊断规则列表
    rules_raw = []
    settings_raw = {}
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

        if "settings" in data and isinstance(data["settings"], dict):
            settings_raw = data["settings"]
        elif "config" in data and isinstance(data["config"], dict):
            settings_raw = data["config"]
        elif "unmatched_log_exclude_patterns" in data:
            settings_raw = data

    converted_diagnose = []
    if target_type != "noise" and rules_raw:
        for idx, r in enumerate(rules_raw, start=1):
            rule_id = str(r.get("id") or f"rule_{idx}").strip()
            rule_name = str(r.get("name") or rule_id).strip()
            storage_type = str(r.get("storage_type") or infer_storage_type(rule_id, rule_name, default_storage_type)).strip()
            severity = normalize_severity(r.get("severity") or r.get("level") or "CRITICAL")
            file_path_pattern = str(r.get("file_path_pattern") or r.get("file_pattern") or default_file_pattern).strip()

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

            mapping_str = ""
            if mappings:
                mapping_str = json.dumps(mappings, ensure_ascii=False)

            for p_idx, raw_pattern in enumerate(patterns, start=1):
                pattern = raw_pattern
                if ignore_case and not pattern.startswith("(?i)"):
                    pattern = "(?i)" + pattern

                is_regex = bool(r.get("is_regex", True))
                if not is_regex and re.search(r"[\(\)\[\]\\\|\.\*\+\?\^]", pattern):
                    is_regex = True

                curr_name = rule_name
                if len(patterns) > 1:
                    curr_name = f"{rule_name} (模式 {p_idx})"

                if not curr_name.strip():
                    console_print(f"⚠️ 警告: 第 {idx} 条规则缺少名称！", file=sys.stderr)

                if not pattern.strip():
                    console_print(f"⚠️ 警告: 规则【{curr_name}】缺少匹配特征，已跳过", file=sys.stderr)
                    continue

                if is_regex:
                    try:
                        re.compile(pattern)
                    except re.error as re_err:
                        console_print(f"⚠️ 警告: 规则【{curr_name}】正则表达式可能不合法: {re_err}", file=sys.stderr)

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

                converted_diagnose.append({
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

    # 2. 提取误报与假告警过滤规则
    converted_noise = []
    exclude_patterns = settings_raw.get("unmatched_log_exclude_patterns") or []
    if target_type != "diagnose" and isinstance(exclude_patterns, list) and exclude_patterns:
        filter_pattern = str(settings_raw.get("unmatched_log_filter_pattern") or "")
        noise_storage_type = infer_storage_type_from_filter(filter_pattern, default_storage_type)
        m_type = noise_match_type or "regex"

        for idx, pat in enumerate(exclude_patterns, start=1):
            p = str(pat).strip()
            if not p:
                continue

            if m_type == "regex":
                try:
                    re.compile(p)
                except re.error as re_err:
                    console_print(f"⚠️ 警告: 误报模式 [{idx}] 正则语法可能不合法: {p} ({re_err})", file=sys.stderr)

            reason = extract_noise_reason(p, noise_storage_type)
            converted_noise.append({
                "pattern": p,
                "match_type": m_type,
                "file_path_pattern": default_file_pattern,
                "storage_type": noise_storage_type,
                "reason": reason,
                "enabled": True
            })

    return converted_diagnose, converted_noise


def export_diagnose_to_csv(rules, output_file: str, with_bom: bool = True):
    """导出诊断规则为标准 CSV"""
    headers = ["name", "storage_type", "severity", "pattern", "is_regex", "file_path_pattern", "description", "suggestion", "enabled", "value_mapping", "layer", "role"]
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


def export_noise_to_csv(rules, output_file: str, with_bom: bool = True):
    """导出误报白名单规则为标准 CSV (符合 AINoiseRule 规范)"""
    headers = ["pattern", "match_type", "file_path_pattern", "storage_type", "reason", "enabled"]
    os.makedirs(os.path.dirname(os.path.abspath(output_file)), exist_ok=True)
    encoding = "utf-8-sig" if with_bom else "utf-8"
    with open(output_file, "w", encoding=encoding, newline="") as f:
        writer = csv.DictWriter(f, fieldnames=headers, quoting=csv.QUOTE_MINIMAL)
        writer.writeheader()
        for rule in rules:
            row = dict(rule)
            row["enabled"] = "true" if row["enabled"] else "false"
            writer.writerow(row)


def export_to_json(data, output_file: str):
    """导出规则为 JSON 格式"""
    os.makedirs(os.path.dirname(os.path.abspath(output_file)), exist_ok=True)
    with open(output_file, "w", encoding="utf-8") as f:
        json.dump(data, f, ensure_ascii=False, indent=2)


def main():
    parser = TimestampArgumentParser(
        description="分布式系统日志分析系统 - 故障特征规则与误报过滤转换工具",
        formatter_class=argparse.RawDescriptionHelpFormatter,
        epilog="""
使用示例:
  1. 基础转换（默认同时导出诊断规则与误报规则）:
     python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -o testdata/rules.csv

  2. 仅转换误报过滤规则:
     python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -t noise -o testdata/noise_rules.csv

  3. 指定组件分类与输出格式为 JSON:
     python3 tools/convert_rules.py -i testdata/test_diagnose_and_noise_rules.json -s INDEX --format json
        """
    )
    parser.add_argument("-i", "--input", required=True, help="输入规则 JSON 文件路径")
    parser.add_argument("-o", "--output", default="", help="输出目标文件路径 (默认输出为同名 .csv 文件)")
    parser.add_argument("-on", "--noise-output", default="", help="误报过滤规则输出路径 (默认: <输出名>_noise.<format>)")
    parser.add_argument("-t", "--type", choices=["all", "diagnose", "noise"], default="all", help="转换类型: all(全部), diagnose(仅诊断规则), noise(仅误报过滤规则)")
    parser.add_argument("-s", "--storage-type", default="", help="默认适用的组件类型 (如 BLOCK, INDEX, Generic，留空则自动推断)")
    parser.add_argument("-f", "--file-pattern", default="*", help="默认适用的日志文件匹配路径通配符 (默认: *)")
    parser.add_argument("--noise-match-type", default="regex", help="误报过滤规则匹配模式 (默认: regex)")
    parser.add_argument("--format", choices=["csv", "json"], default="csv", help="导出格式: csv 或 json")
    parser.add_argument("--no-bom", action="store_true", help="不添加 UTF-8 BOM 头")
    parser.add_argument("-v", "--verbose", action="store_true", help="打印详细转换日志")

    args = parser.parse_args()

    input_path = os.path.abspath(args.input)
    if not os.path.exists(input_path):
        console_print(f"❌ 错误: 输入文件不存在: {input_path}", file=sys.stderr)
        sys.exit(1)

    output_path = args.output
    if not output_path:
        base, _ = os.path.splitext(input_path)
        output_path = f"{base}.{args.format}"
    output_path = os.path.abspath(output_path)

    try:
        diagnose_rules, noise_rules = parse_rules_file(
            input_path,
            target_type=args.type,
            default_storage_type=args.storage_type,
            default_file_pattern=args.file_pattern,
            noise_match_type=args.noise_match_type
        )
    except Exception as e:
        console_print(f"❌ 解析规则失败: {e}", file=sys.stderr)
        sys.exit(1)

    has_diag = bool(diagnose_rules)
    has_noise = bool(noise_rules)

    if not has_diag and not has_noise:
        console_print(f"❌ 未能从 {input_path} 中解析出有效的内容 (目标模式: {args.type})", file=sys.stderr)
        sys.exit(1)

    # 计算输出路径
    diag_out = output_path
    noise_out = os.path.abspath(args.noise_output) if args.noise_output else ""
    if not noise_out:
        if has_diag and has_noise:
            base, ext = os.path.splitext(output_path)
            noise_out = f"{base}_noise{ext}"
        else:
            noise_out = output_path

    # 导出诊断规则
    if has_diag:
        if args.format == "csv":
            export_diagnose_to_csv(diagnose_rules, diag_out, with_bom=not args.no_bom)
        else:
            export_to_json(diagnose_rules, diag_out)
        console_print(f"✔ [诊断规则] 转换成功: 共 {len(diagnose_rules)} 条，已写入: {diag_out}")

    # 导出误报白名单规则
    if has_noise:
        if args.format == "csv":
            export_noise_to_csv(noise_rules, noise_out, with_bom=not args.no_bom)
        else:
            export_to_json(noise_rules, noise_out)
        console_print(f"✔ [误报白名单规则] 转换成功: 共 {len(noise_rules)} 条，已写入: {noise_out}")

    # 打印概览
    console_print("\n📊 规则转换统计总览:")
    if has_diag:
        console_print(f"  • 故障诊断规则 (Diagnose Rules): {len(diagnose_rules)} 条 -> {diag_out}")
    if has_noise:
        console_print(f"  • 误报过滤白名单 (Noise Rules):   {len(noise_rules)} 条 -> {noise_out}")
        console_print(f"    - 适用组件分类: {noise_rules[0]['storage_type']}")
        console_print(f"    - 匹配模式类型: {noise_rules[0]['match_type']}")

    if has_noise:
        console_print("\n🔍 误报过滤规则样例预览 (前 2 条):")
        for i, r in enumerate(noise_rules[:2], 1):
            console_print(f"  [{i}] {r['reason']} (组件: {r['storage_type']})")
            console_print(f"      Pattern: {r['pattern']}")

    console_print("\n💡 平台导入使用指引:")
    if has_diag:
        console_print(f"  1. 诊断特征规则: 打开 Web 界面 -> 【规则管理】 -> 点击右上角【导入规则】选择 {diag_out}")
    if has_noise:
        console_print(f"  2. 误报过滤规则: 打开 Web 界面 -> 【误报与假告警过滤日志库】 -> 点击【批量导入规则】选择 {noise_out}")
    console_print()


if __name__ == "__main__":
    main()
