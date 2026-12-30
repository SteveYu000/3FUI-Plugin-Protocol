"""检查 0.4 桌面通道中的一条完整会话。D 是桌面程序，S 是协议服务。"""

import re

from contracts import DECIMAL, JOB, KEYS, ROOT, Q, load, need
from session import remember, revision


def check_host_session(rows, roles, schema=None):
    methods = load(ROOT / "schema/host.schema.json")["x-methods"]
    need(len(rows) == len(roles), "roles", "消息数与方向不符")
    pending = {}
    opened = False
    stopped = False
    exited = False
    packages = {}
    snapshots = {}
    for line, (sender, frame) in enumerate(zip(roles, rows), 1):
        at = f"桌面第 {line} 行"
        need(sender in ("D", "S") and not exited, at, "方向错误或 exit 后又收到消息")
        need(isinstance(frame, dict) and frame.get("jsonrpc") == "2.0", at, "需要 JSON-RPC 2.0 对象")
        if schema:
            schema("rpc", frame, at)
        rid = frame.get("id")
        if "id" in frame:
            need(
                revision(rid) or (isinstance(rid, str) and 0 < len(rid.encode("utf-8")) <= 512),
                at + ".id",
                "请求 ID 错误",
            )
        if "method" in frame:
            method = frame["method"]
            kind = "request" if rid is not None else "notification"
            entry = methods.get(method, {})
            need(
                entry.get("from") == ("desktop" if sender == "D" else "hub") and kind in entry,
                at,
                "方法、方向或请求种类不符",
            )
            need(not ({"result", "error"} & set(frame)), at, "请求或通知不能包含答复")
            if schema:
                schema("host", frame, at, entry[kind])
            params = frame.get("params", {})
            need(isinstance(params, dict), at, "params 必须是对象")
            if method == "initialize":
                need(not opened and line == 1 and params.get("protocol") == "0.4", at, "需要 0.4 握手")
            elif method == "exit":
                need(stopped, at, "缺少 shutdown 确认")
                exited = True
            else:
                need(opened and not stopped, at, "需要已握手的宿主通道")
            panel = params.get("surfaceId")
            if panel is not None:
                need(
                    isinstance(panel, str) and 0 < len(panel.encode()) <= 128,
                    at + ".surfaceId",
                    "面板标识错误",
                )
            if method == "host/snapshot":
                need(set(params["fields"]) == set(KEYS), at, "需要三项质量字段")
                remember(snapshots, panel, params["revision"], params["fields"], at)
            elif method == "host/closed":
                snapshots.pop(panel, None)
            elif method == "host/parameters/set":
                raw = params["values"].get(Q)
                need(
                    set(params["values"]) == {Q}
                    and isinstance(raw, str)
                    and re.fullmatch(DECIMAL, raw)
                    and float(raw) <= 63,
                    at + ".values",
                    "不合法的 CRF 写入",
                )
            if rid is not None:
                key = (sender, rid)
                need(key not in pending, at, "同一方向重复使用在途请求 ID")
                # 捕获发起时的数据。写入成功后不覆盖原动作所引用的快照。
                pending[key] = method, params, snapshots.get(panel)
            continue
        key = ("S" if sender == "D" else "D", rid)
        need(key in pending, at, "找不到另一端发起的请求")
        method, params, original = pending.pop(key)
        need(("result" in frame) != ("error" in frame), at, "响应应有且仅有一个 result 或 error")
        if "error" in frame:
            if schema:
                schema("host", frame, at, "failure")
            need(
                type(frame["error"].get("code")) is int
                and isinstance(frame["error"].get("message"), str),
                at,
                "缺少错误码或文本",
            )
            continue
        if schema:
            schema("host", frame, at, methods[method]["result"])
        result = frame["result"]
        if method == "initialize":
            need(result.get("protocol") == "0.4", at, "握手版本不一致")
            for package in result["packages"]:
                manifest = package["manifest"]
                need(isinstance(package.get("policy"), dict), at + ".policy", "实际策略是对象")
                need(manifest["id"] not in packages, at, "插件 ID 重复")
                packages[manifest["id"]] = manifest
                if schema and "0.4" in manifest["protocols"]:
                    schema("manifest", manifest, at + ".manifest")
            opened = True
        elif method in (
            "host/status",
            "host/ready",
            "group/restart",
            "plugin/start",
            "plugin/stop",
            "plugin/restart",
        ):
            states = [result] if method.startswith("plugin/") else result
            need(isinstance(states, list), at, "状态列表类型错误")
            if method.startswith("plugin/"):
                need(result["pluginId"] == params["pluginId"], at, "控制响应属于另一插件")
            for state in states:
                need(
                    isinstance(state.get("isolation"), dict),
                    at + ".isolation",
                    "状态中的隔离策略是对象",
                )
                need(state["pluginId"] in packages, at, "状态指向未知安装")
        elif method == "action/invoke":
            need(original is not None and original[0] == params["revision"], at, "缺少本次点击快照")
            need(
                all(result[k] == params[k] for k in ("pluginId", "action", "revision")),
                at,
                "预览不属于原动作",
            )
            intent = result["intent"]
            need(
                intent.get("kind") == "job.review" and intent.get("provider") == JOB,
                at,
                "未知预览提供者",
            )
            need(
                intent["args"]["metric"] == params["values"]["metric"]
                and type(intent["args"]["crf"]) in (float, int)
                and intent["args"]["crf"] == float(original[1][Q]),
                at,
                "桌面预览未保留原快照",
            )
            before, after = result["revision"], result["finalRevision"]
            need(
                type(result.get("applied")) is bool
                and revision(after)
                and after >= before
                and (after == before or result["applied"]),
                at,
                "applied 与最终版本冲突",
            )
        elif method == "host/parameters/get":
            need(
                set(result["fields"]) == set(params["fields"]) and revision(result["revision"]),
                at,
                "回读结果不完整",
            )
        elif method == "host/parameters/set":
            need(
                revision(result.get("revision")) and result["revision"] >= params["expectedRevision"],
                at,
                "写入确认版本错误",
            )
        elif method in ("shutdown", "host/snapshot", "host/closed"):
            need(result is None, at, "需要 null 确认")
            if method == "shutdown":
                stopped = True
    need(opened and exited and not pending, "桌面通道", "缺少握手、exit 或仍有在途请求")
