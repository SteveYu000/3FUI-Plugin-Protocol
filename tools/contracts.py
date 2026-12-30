"""3FUI 0.4 的跨字段检查。只读本地文件，不执行插件。"""

import json
import math
import re
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
Q = "video.quality.value"
MODE, RATE = "video.quality.mode", "video.quality.rate"
KEYS = (MODE, RATE, Q)
JOB = "ab-av1.sample/1"
EVENT = "parameters.changed"
ID = r"[A-Za-z][A-Za-z0-9._-]{0,79}"
DECIMAL = r"[0-9]{1,5}(?:\.[0-9]{1,6})?"


class Problem(ValueError):
    pass


def need(ok, path, message):
    if not ok:
        raise Problem(f"{path} | {message}")


def decode(data, *, manifest=False):
    def object_pairs(items):
        obj, seen = {}, set()
        for key, value in items:
            k = key.casefold() if manifest else key
            need(k not in seen, key, "重复的 JSON 成员")
            seen.add(k)
            obj[key] = value
        return obj

    def number(x):
        f = float(x)
        need(math.isfinite(f), "JSON", "非有限数值")
        return f

    return json.loads(data, object_pairs_hook=object_pairs, parse_constant=number, parse_float=number)


def load(path, *, manifest=False):
    with Path(path).open("rb") as source:
        b = source.read(1048577 if manifest else -1)
    if manifest:
        need(len(b) <= 1048576, "plugin.json", "清单不能超过 1 MiB")
    return decode(b.decode("utf-8"), manifest=manifest)


def known_keys(obj, allowed, at):
    need(isinstance(obj, dict), at, "需要对象")
    extra = sorted(set(obj) - set(allowed))
    need(not extra, at, f"未知成员 {extra}")


def strings(v, at):
    need(isinstance(v, list) and all(isinstance(k, str) and k for k in v), at, "需要字符串数组")
    need(len(set(v)) == len(v), at, "数组中有重复项")
    return set(v)


def subset(v, allowed, at):
    items = strings(v, at)
    missing = items - set(allowed)
    need(not missing, at, f"未知或未授权的项 {sorted(missing)}")
    return items


def names(rows, at):
    need(isinstance(rows, list), at, "需要数组")
    named = {}
    for i, item in enumerate(rows):
        need(isinstance(item, dict), f"{at}[{i}]", "需要对象")
        key = item.get("id")
        need(isinstance(key, str) and re.fullmatch(ID, key), f"{at}[{i}].id", "不是有效的本地 ID")
        need(key not in named, f"{at}[{i}].id", f"重复 ID {key}")
        if not at.startswith("placements"):
            need(
                isinstance(item.get("label"), str) and item["label"].strip(),
                f"{at}[{i}].label",
                "标题不能为空",
            )
        named[key] = item
    return named


def portable_path(value, at):
    need(isinstance(value, str) and 0 < len(value) <= 240, at, "路径长度应为 1 到 240")
    for part in value.split("/"):
        need(
            re.fullmatch(r"[a-zA-Z0-9_+-][a-zA-Z0-9_.+-]*", part) and not part.endswith("."),
            at,
            "必须是安全的包内相对路径，目录使用 /",
        )
        need(
            not re.match(r"(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)", part),
            at,
            "Windows 保留名称",
        )


def check_manifest(m, catalog):
    warnings = []
    need(isinstance(m, dict), "$", "清单必须是对象")
    required = {
        "id",
        "name",
        "version",
        "protocols",
        "entry",
        "requires",
        "permissions",
        "fields",
        "actions",
        "placements",
    }
    for key in sorted(required):
        need(key in m, key, "缺少必填字段")
    unknown = set(m) - required - {"activation", "isolation"}
    need(not unknown, "$", f"未知清单字段 {sorted(unknown)}")
    portable_path(m["id"], "id")
    need(
        len(m["id"]) <= 80 and re.fullmatch(r"[a-z][a-z0-9_-]*(\.[a-z0-9][a-z0-9_-]*)*", m["id"]),
        "id",
        "使用小写插件标识，最长 80",
    )
    need(isinstance(m["name"], str) and m["name"].strip(), "name", "插件名称不能为空")
    need(
        isinstance(m["version"], str)
        and len(m["version"]) <= 64
        and re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+([-+][a-zA-Z0-9.-]+)?", m["version"]),
        "version",
        "建议使用 1.0.0 形式",
    )
    portable_path(m["version"], "version")
    need(
        "0.4" in strings(m["protocols"], "protocols") and catalog["protocol"] == "0.4",
        "protocols",
        "需要 0.4",
    )
    features = catalog["capabilities"]
    subset(m["requires"], features, "requires")
    entry = m["entry"]
    need(
        isinstance(entry, dict) and entry.get("transport") == "stdio", "entry.transport", "只支持 stdio"
    )
    policy = m.get("isolation", {"mode": "auto"})
    need(
        isinstance(policy, dict) and policy.get("mode") in ("auto", "dedicated", "shared", "grouped"),
        "isolation.mode",
        "未知策略",
    )
    known_keys(policy, ("mode", "group"), "isolation")
    if policy["mode"] == "grouped":
        need(
            isinstance(policy.get("group"), str) and re.fullmatch(ID, policy["group"]),
            "isolation.group",
            "分组需要有效名称",
        )
    else:
        need("group" not in policy, "isolation.group", "只有 grouped 能指定组名")
    if entry.get("type") == "process":
        need(policy["mode"] in ("auto", "dedicated"), "isolation.mode", "独立进程不能合并运行")
        need(
            set(entry) == {"type", "transport", "programs"}
            and isinstance(entry.get("programs"), dict)
            and entry["programs"],
            "entry.programs",
            "请提供平台到程序的映射，勿混用托管字段",
        )
        for rid, path in entry["programs"].items():
            at = "entry.programs." + rid
            need(re.fullmatch(r"[a-z][a-z0-9]*-(x86|x64|arm|arm64|riscv64)", rid), at, "平台格式无效")
            portable_path(path, at)
            if rid.startswith("win-"):
                need(path.lower().endswith(".exe"), at, "Windows 入口需以 .exe 结尾")
    else:
        ext = {"dotnet": ".dll", "jvm": ".jar"}.get(entry.get("runtime"))
        need(entry.get("type") == "managed" and ext, "entry.runtime", "托管运行器为 dotnet 或 jvm")
        need(
            set(entry) == {"type", "transport", "runtime", "module", "class"},
            "entry",
            "托管入口字段不完整或混用",
        )
        portable_path(entry["module"], "entry.module")
        need(entry["module"].endswith(ext), "entry.module", f"入口应为 {ext}")
        need(
            re.fullmatch(r"[A-Za-z_][A-Za-z_0-9]*(\.[A-Za-z_][A-Za-z_0-9]*)*", entry["class"]),
            "entry.class",
            "类全名无效",
        )

    g = m["permissions"]
    need(isinstance(g, dict), "permissions", "需要授权对象")
    known_keys(g, ("readFields", "reviewJobs", "writeFields", "events", "updateActions"), "permissions")
    read = subset(g.get("readFields"), KEYS, "permissions.readFields")
    jobs = subset(g.get("reviewJobs"), [JOB], "permissions.reviewJobs")
    write = subset(g.get("writeFields", []), [Q], "permissions.writeFields")
    need(write <= read, "permissions.readFields", f"写入前还需申请读取 {Q}")
    events = subset(g.get("events", []), [EVENT], "permissions.events")
    fields = names(m["fields"], "fields")
    actions = names(m["actions"], "actions")
    subset(g.get("updateActions", []), actions, "permissions.updateActions")
    for i, f in enumerate(fields.values()):
        at = f"fields[{i}]"
        known_keys(f, ("id", "label", "type", "default", "choices"), at)
        need(f.get("type") == "enum", at + ".type", "当前仅支持 enum")
        choices = names(f.get("choices"), at + ".choices")
        for j, choice in enumerate(choices.values()):
            known_keys(choice, ("id", "label"), f"{at}.choices[{j}]")
        need(1 <= len(choices) <= 24, at + ".choices", "需要 1 到 24 项")
        need(
            len({c["label"] for c in choices.values()}) == len(choices),
            at + ".choices",
            "选项文本不能重复",
        )
        need(f.get("default") in choices, at + ".default", "找不到该选项 ID")
    for i, (action, cmd) in enumerate(actions.items()):
        at = f"actions[{i}]"
        known_keys(cmd, ("id", "label", "provider", "needs", "inputs"), at)
        need(cmd.get("provider") == JOB, at + ".provider", f"本试验仅支持 {JOB}")
        need(JOB in jobs, "permissions.reviewJobs", f"{action} 缺少 {JOB}")
        need(
            "jobs.review/1" in subset(cmd.get("needs"), features, at + ".needs"),
            at + ".needs",
            f"{action} 缺少 jobs.review/1，顶层 requires 不能替代",
        )
        for key in KEYS:
            need(
                key in read,
                "permissions.readFields",
                f"{action} 调用 {JOB} 必须读取 {key}，与 visibleWhen 无关",
            )
        args = cmd.get("inputs")
        need(
            isinstance(args, dict) and set(args) == {"metric", "crf"},
            at + ".inputs",
            "必须且只能绑定 metric、crf",
        )
        need(args["crf"] == {"host": Q}, at + ".inputs.crf.host", f"应绑定 {Q}")
        binding = args["metric"]
        need(
            isinstance(binding, dict) and set(binding) == {"field"} and binding["field"] in fields,
            at + ".inputs.metric.field",
            "需要已声明的枚举字段 ID",
        )
        f = fields[binding["field"]]
        for c in f["choices"]:
            need(
                c["id"] in ("vmaf", "xpsnr"),
                at + ".inputs.metric.field",
                f"{f['id']} 的选项 {c['id']} 超出 vmaf / xpsnr",
            )

    activation = m.get("activation", {"mode": "lazy"})
    need(
        isinstance(activation, dict) and activation.get("mode") in ("oneshot", "lazy", "persistent"),
        "activation.mode",
        "未知激活模式",
    )
    known_keys(activation, ("mode", "idleTimeoutMs", "onActions", "onEvents"), "activation")
    subset(activation.get("onActions", []), actions, "activation.onActions")
    triggers = subset(activation.get("onEvents", []), events, "activation.onEvents")
    if activation["mode"] == "lazy":
        ms = activation.get("idleTimeoutMs", 300000)
        need(
            type(ms) is int and 250 <= ms <= 86400000,
            "activation.idleTimeoutMs",
            "超出 250 到 86400000 ms",
        )
    else:
        need("idleTimeoutMs" not in activation, "activation.idleTimeoutMs", "只有 lazy 可以填写")
    need(
        activation["mode"] != "oneshot" or not triggers, "activation.onEvents", "不能用事件唤醒 oneshot"
    )
    targets = {t["id"]: t for t in catalog["targets"]}
    placements = names(m["placements"], "placements")
    need(len(placements) <= 32, "placements", "最多 32 组")
    for i, part in enumerate(placements.values()):
        at = f"placements[{i}]"
        known_keys(
            part, ("id", "target", "position", "fallback", "order", "visibleWhen", "content"), at
        )
        content = part.get("content")
        need(
            isinstance(content, list) and 1 <= len(content) <= 4, at + ".content", "需要 1 到 4 个成员"
        )
        refs = set()
        for j, item in enumerate(content):
            sub = f"{at}.content[{j}]"
            need(
                isinstance(item, dict)
                and len(item) == 1
                and (
                    ("field" in item and item["field"] in fields)
                    or ("action" in item and item["action"] in actions)
                ),
                sub,
                "字段或动作未声明",
            )
            pair = next(iter(item.items()))
            need(pair not in refs, sub, "同组中不能重复引用")
            refs.add(pair)
        order = part.get("order", 100)
        need(type(order) is int and -(2**31) <= order < 2**31, at + ".order", "需要 32 位有符号整数")
        conditions = part.get("visibleWhen", {"all": []})
        need(
            isinstance(conditions, dict) and isinstance(conditions.get("all"), list),
            at + ".visibleWhen",
            "需要 all 数组",
        )
        known_keys(conditions, ("all",), at + ".visibleWhen")
        for n, cond in enumerate(conditions["all"]):
            known_keys(cond, ("field", "eq"), f"{at}.visibleWhen.all[{n}]")
            need(
                isinstance(cond, dict)
                and cond.get("field") in read
                and isinstance(cond.get("eq"), str),
                at + ".visibleWhen.all",
                "只可判断已授权读取的字段，并使用字符串比较",
            )
        need(
            all(isinstance(part.get(k), str) and part[k] for k in ("target", "position")),
            at,
            "缺少 target 或 position",
        )
        need(re.fullmatch(ID, part["target"]), at + ".target", "使用位置 ID")
        strings(part.get("fallback", []), at + ".fallback")
        edges = [part["position"], *part.get("fallback", [])]
        target = targets.get(part["target"])
        if not target:
            warnings.append(f"{at}.target | {part['target']} 在当前目录中不可用，本组会跳过")
        elif target["scope"] != "quality" and (
            "visibleWhen" in part or any("action" in v for v in content)
        ):
            warnings.append(f"{at} | 非质量区域仅可放字段且不能附加显示条件，本组会跳过")
        else:
            placement = next((k for k in edges if k in target["positions"]), None)
            if not placement:
                warnings.append(f"{at}.position | 没有支持的候选方向，本组会跳过")
            elif placement != edges[0]:
                warnings.append(f"{at}.position | 按候选顺序改用 {placement}")
    return warnings
