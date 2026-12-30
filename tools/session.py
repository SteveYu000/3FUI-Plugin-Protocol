"""0.4 示例的方向、配对和快照核验。cases/index.json 的 H 表示宿主，P 表示插件。"""

import re
from decimal import Decimal

from contracts import (
    DECIMAL,
    EVENT,
    JOB,
    MODE,
    RATE,
    ROOT,
    Problem,
    Q,
    decode,
    load,
    need,
    strings,
    subset,
)


def revision(value):
    return type(value) is int and 0 <= value < 2**53


def validate_frame_size(name, data):
    need(0 < len(data) <= 1048576, name, "单帧含换行最多 1 MiB")
    need(data.endswith(b"\n"), name, "帧尾需要 LF")


def read_session(path):
    lines = []
    with path.open("rb") as src:
        while data := src.readline(1048577):
            here = f"{path.name}:{len(lines) + 1}"
            validate_frame_size(here, data)
            try:
                lines.append(decode(data.decode("utf-8")))
            except (ValueError, UnicodeError, RecursionError) as exc:
                raise Problem(f"{here} | JSON 无法解析。{exc}") from exc
    return lines


def compare_intent(request, result, at):
    intent = result.get("intent", {}) if isinstance(result, dict) else {}
    args = intent.get("args", {})
    need(
        intent.get("kind") == "job.review" and intent.get("provider") == JOB,
        at + ".intent",
        f"需要 job.review 与 {JOB}",
    )
    need(
        intent.get("snapshotId") == request["snapshotId"],
        at + ".intent.snapshotId",
        "必须原样回传点击快照 ID",
    )
    need(
        args.get("metric") == request["values"]["metric"],
        at + ".intent.args.metric",
        "必须与点击时的指标一致",
    )
    crf = args.get("crf")
    need(
        type(crf) in (int, float) and crf == float(request["fields"][Q]),
        at + ".intent.args.crf",
        f"必须回传点击快照中的数字 {request['fields'][Q]}。写入确认后改用新值会导致动作失败，已写值不会自动撤销",
    )


def remember(snapshots, panel, rev, fields, at):
    """同一面板的同一版本只能对应一组字段。get 可能只读取其中一项。"""
    previous, known = snapshots.get(panel, (0, {}))
    need(revision(rev) and rev >= previous, at + ".revision", "面板版本无效或倒退")
    if rev > previous:
        known = {}
    observe_fields(known, fields, at)
    snapshots[panel] = (rev, known)


def observe_fields(known, fields, at):
    """两条通道共用同一版本的文本一致性和 UTF-8 字节上限。"""
    need(isinstance(fields, dict), at + ".fields", "应为字段字典")
    for key, value in fields.items():
        path = at + ".fields." + key
        need(
            isinstance(value, str) and len(value.encode("utf-8")) <= 256,
            path,
            "需要不超过 256 字节的字符串",
        )
        need(key not in known or known[key] == value, path, "同一版本对应了不同的字段值")
        known[key] = value


def session(rows, roles, manifest, schema=None):
    methods = load(ROOT / "schema/plugin.schema.json")["x-methods"]
    need(len(rows) == len(roles), "roles", "消息数与方向数不符")
    grants = {}
    status = "new"
    pending = {}
    snapshots = {}
    # set 的回复只有版本号。未观察到实际文本前，只保留该版应有的数值。
    confirmed = {}

    def observe(panel, rev, values, where):
        remember(snapshots, panel, rev, values, where)
        expected = confirmed.get(panel)
        if expected is None or rev < expected[0]:
            return
        if rev == expected[0]:
            if Q not in values:
                return
            raw = values[Q]
            need(
                re.fullmatch(DECIMAL, raw) and Decimal(raw) == expected[1],
                where,
                "回读值与写入确认不一致",
            )
        confirmed.pop(panel, None)

    subscribed = False
    active = None
    invocations = set()
    snapshot_ids = set()
    actions = {a["id"]: a for a in manifest["actions"]}
    fields = {f["id"]: f for f in manifest["fields"]}
    permissions = manifest["permissions"]
    for i, (sender, f) in enumerate(zip(roles, rows), 1):
        at = f"第 {i} 行"
        need(sender in ("H", "P") and status != "closed", at, "无效方向或 exit 后仍有消息")
        need(isinstance(f, dict) and f.get("jsonrpc") == "2.0", at, "不是 JSON-RPC 2.0 消息")
        if schema:
            schema("rpc", f, at)
        id_ = f.get("id")
        if "id" in f:
            need(
                revision(id_) or (isinstance(id_, str) and 0 < len(id_.encode()) <= 512),
                at + ".id",
                "编号长度或类型错误",
            )
        if "method" in f:
            method = f["method"]
            spec = methods.get(method, {})
            role = "notification" if id_ is None else "request"
            need(
                spec.get("from") == ("host" if sender == "H" else "plugin") and role in spec,
                at,
                "方法方向或消息种类无效",
            )
            need("error" not in f and "result" not in f, at, "请求中不能含 result/error")
            if schema:
                schema("plugin", f, at, spec[role])
            p = f.get("params", {})
            need(isinstance(p, dict), at, "params 必须是对象")
            if id_ is not None:
                key = (sender, id_)
                need(key not in pending, at, "同一方向的请求 ID 尚未完成")
                pending[key] = (method, p, snapshots.get(p.get("surfaceId")))
            if sender == "P":
                need("pluginId" not in p, at, "不能指定自己的 pluginId")
            if method == "initialize":
                need(
                    status == "new" and p["pluginId"] == manifest["id"] and p["protocol"] == "0.4",
                    at,
                    "握手身份或版本不符",
                )
                need(
                    set(manifest["requires"]) <= set(p["capabilities"]), at, "清单需要的能力未满足"
                )
                grants = p["grants"]
                need(
                    isinstance(grants, dict) and {"readFields", "reviewJobs"} <= set(grants),
                    at + ".grants",
                    "readFields 和 reviewJobs 必须显式给出",
                )
                for grant, values in grants.items():
                    subset(values, permissions.get(grant, []), at + ".grants." + grant)
                status = "starting"
            elif method in ("events/subscribe", "events/unsubscribe"):
                need(status in ("starting", "ready"), at, "不能在此阶段订阅")
                need(
                    subset(p["events"], grants.get("events", []), at + ".events"),
                    at,
                    "事件不能为空",
                )
            elif method == "shutdown":
                need(status in ("ready", "starting"), at, "重复或过早停止")
                status = "stopping"
            elif method == "exit":
                need(status == "stopped", at, "需要先收到 shutdown 的 null 确认")
                # 停止时放弃未返回的插件反向调用。所有宿主请求仍须结束。
                need(
                    not any(origin == "H" for origin, _ in pending),
                    at,
                    "停止时仍有未回复的宿主请求",
                )
                pending.clear()
                status = "closed"
            else:
                need(status == "ready", at, "当前未就绪")
                panel = p["surfaceId"]
                need(
                    isinstance(panel, str) and 0 < len(panel.encode("utf-8")) <= 128,
                    at,
                    "无效 surfaceId",
                )
                if method in ("action/invoke", EVENT):
                    rev = p["revision"]
                    observe(panel, rev, p["fields"], at)
                    need(
                        set(p["fields"]) <= set(grants.get("readFields", [])),
                        at + ".fields",
                        "包含未授权的读取项",
                    )
                    if method == EVENT:
                        need(subscribed, at, "先订阅再投递事件")
                    else:
                        need(
                            active is None and p["action"] in actions,
                            at,
                            "动作重入或未在清单中声明",
                        )
                        need(JOB in grants["reviewJobs"], at, "未授权样本服务")
                        need(
                            p["fields"][MODE] == "crf"
                            and p["fields"][RATE] == "crf"
                            and re.fullmatch(DECIMAL, p["fields"][Q]),
                            at,
                            "CRF 字段无效",
                        )
                        binding = actions[p["action"]]["inputs"]["metric"]["field"]
                        choices = {o["id"] for o in fields[binding]["choices"]}
                        need(
                            p["values"].get("metric") in choices,
                            at + ".values.metric",
                            "使用动作参数名 metric 和选项 ID",
                        )
                        for field, used in (
                            ("invocationId", invocations),
                            ("snapshotId", snapshot_ids),
                        ):
                            token = p.get(field)
                            need(
                                isinstance(token, str) and token and token not in used,
                                at + "." + field,
                                "同一实例内的点击标识必须非空且唯一",
                            )
                            used.add(token)
                        active = id_
                elif method == "parameters/get":
                    need(
                        subset(p["fields"], grants.get("readFields", []), at + ".fields"),
                        at + ".fields",
                        "至少读取一个字段",
                    )
                elif method == "parameters/set":
                    need(
                        isinstance(p["values"], dict) and set(p["values"]) == {Q},
                        at + ".values",
                        "只能写入质量值",
                    )
                    raw = p["values"][Q]
                    need(
                        Q in grants.get("writeFields", []) and Q in grants.get("readFields", []),
                        at,
                        "未授权质量写入",
                    )
                    need(
                        isinstance(raw, str)
                        and re.fullmatch(DECIMAL, raw)
                        and 0 <= float(raw) <= 63,
                        at + ".values",
                        "写值必须为 0 到 63 的十进制字符串",
                    )
                    need(revision(p["expectedRevision"]), at, "需要 expectedRevision")
                elif method == "ui/update":
                    need(p["id"] in grants.get("updateActions", []), at + ".id", "未授权修改此动作")
                    props = p["properties"]
                    need(
                        props and set(props) <= {"text", "enabled"}, at, "只能更新 text 和 enabled"
                    )
                    if "enabled" in props:
                        need(
                            isinstance(props["enabled"], bool),
                            at + ".properties.enabled",
                            "需要布尔值",
                        )
                    if "text" in props:
                        need(
                            isinstance(props["text"], str)
                            and 0 < len(props["text"]) <= 32
                            and not any(c in props["text"] for c in "\r\n\0"),
                            at,
                            "无效按钮文本",
                        )
        else:
            key = ("P" if sender == "H" else "H", id_)
            need(key in pending, at, "找不到反方向的原请求")
            method, p, original = pending.pop(key)
            if method in ("initialize", "action/invoke") and status == "stopping":
                need("error" in f, at, "停止时须以错误结束在途宿主请求")
            if method == "action/invoke":
                active = None
            need(("result" in f) != ("error" in f), at, "响应必须有且仅有 result 或 error")
            if "error" in f:
                if schema:
                    schema("plugin", f, at, "failure")
                need(
                    type(f["error"].get("code")) is int
                    and isinstance(f["error"].get("message"), str),
                    at,
                    "缺少错误码或文本",
                )
                continue
            if schema:
                schema("plugin", f, at, methods[method]["result"])
            if sender == "H" and status in ("stopping", "stopped"):
                # 校验迟到回包的配对与外形，禁止再把它用于执行中的动作。
                continue
            result = f["result"]
            if method == "initialize":
                declared = strings(result["actions"], at + ".actions")
                need(
                    result["protocol"] == "0.4" and declared == set(actions),
                    at + ".actions",
                    "随包用例应恰好报告本清单的动作",
                )
                status = "ready"
            elif method in ("events/subscribe", "events/unsubscribe"):
                need(result["events"] == p["events"], at, "返回的事件与请求不符")
                subscribed = method == "events/subscribe"
            elif method == "action/invoke":
                compare_intent(p, result, at + ".result")
            elif method in ("parameters/get", "parameters/set"):
                rev = result["revision"]
                panel = p["surfaceId"]
                if method == "parameters/get":
                    need(set(result["fields"]) == set(p["fields"]), at, "示例回读字段不匹配")
                    observe(panel, rev, result["fields"], at + ".result")
                else:
                    expected = p["expectedRevision"]
                    need(revision(rev) and rev >= expected, at, "写入确认的版本倒退")
                    if original is not None:
                        known_rev, before = original
                        need(expected >= known_rev, at, "过期的 expectedRevision 不能写入成功")
                        if expected == known_rev:
                            need(
                                all(before.get(k, "crf") == "crf" for k in (MODE, RATE)),
                                at,
                                "只能在 CRF 模式下写入",
                            )
                    previous, known = snapshots.get(panel, (0, {}))
                    raw = p["values"][Q]
                    if rev == p["expectedRevision"] == previous and Q in known:
                        need(known[Q] == raw, at, "同一版本不能确认不同的写入文本")
                    # 保留同版已实际收到的文本，只对新读到的文本做数值比较。
                    remember(snapshots, panel, rev, {}, at + ".result")
                    confirmed[panel] = (rev, Decimal(raw))
                    if previous == rev and Q in known:
                        observe(panel, rev, {Q: known[Q]}, at + ".result")
            elif method == "ui/update":
                need(result["accepted"] is True, at, "更新尚未确认")
            elif method == "shutdown":
                need(
                    not any(origin == "H" for origin, _ in pending),
                    at,
                    "应先结束原宿主请求，再确认 shutdown",
                )
                need(result is None, at, "shutdown 必须回复 null")
                status = "stopped"
    need(not pending and status == "closed", "会话", "存在未回复请求或缺少 exit")
