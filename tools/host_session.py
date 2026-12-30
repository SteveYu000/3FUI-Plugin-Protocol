"""检查 0.4 桌面通道中的一条完整会话。D 是桌面程序，S 是协议服务。"""

import re
from decimal import Decimal

from contracts import DECIMAL, JOB, KEYS, MODE, RATE, ROOT, Q, load, need, subset
from session import observe_fields, revision


class Panel:
    """同一个 surfaceId 重新打开时分配新对象，在途请求仍指向旧对象。"""

    def __init__(self):
        self.latest = -1
        self.fields = {}
        self.origins = {}

    def observe(self, rev, fields, at):
        need(revision(rev), at, "无效面板版本")
        observe_fields(self.fields.setdefault(rev, {}), fields, at)

    def publish(self, params, at):
        rev, fields = params["revision"], params["fields"]
        need(set(fields) == set(KEYS), at, "需要三项质量字段")
        need(revision(rev) and rev >= self.latest, at, "面板版本倒退")
        self.observe(rev, fields, at)
        self.origins.setdefault(rev, params.get("origin"))
        self.latest = rev

    def confirm(self, params, rev, at):
        expected = params["expectedRevision"]
        need(
            revision(rev) and rev >= expected and rev in self.origins,
            at,
            "写入确认版本未发布或倒退",
        )
        requested = params["values"][Q]
        actual = self.fields[rev][Q]
        if rev == expected:
            need(actual == requested, at, "同一版本不能确认不同的写入文本")
        else:
            need(self.origins[rev] in (None, params["pluginId"]), at, "写后快照来源不符")
            need(
                self.fields[rev][MODE] == self.fields[rev][RATE] == "crf",
                at,
                "写后快照不再使用 CRF",
            )
            need(
                re.fullmatch(DECIMAL, actual) and Decimal(actual) == Decimal(requested),
                at,
                "实际写入值与请求不符",
            )


def check_callback(method, params, panel, packages, active, at):
    plugin = params["pluginId"]
    need(plugin in packages, at, "未知插件回调")
    need(
        revision(params["generation"]) and active.get(plugin) == params["generation"],
        at,
        "回调实例代际无效",
    )
    need(panel is not None, at, "回调指向未打开或已关闭的面板")
    grants = packages[plugin]["permissions"]
    if method == "host/ui":
        need(params["id"] in grants.get("updateActions", []), at, "未授权的按钮")
        if "expectedRevision" in params:
            # 带旧版本的通知可能早已发出。桌面会丢弃它，不能把它当成参数写入。
            need(
                revision(params["expectedRevision"])
                and params["expectedRevision"] in panel.origins,
                at,
                "按钮引用了未发布的版本",
            )
    elif method == "host/parameters/get":
        need(subset(params["fields"], grants["readFields"], at + ".fields"), at, "读取字段不能为空")
    else:
        need(Q in grants.get("writeFields", []) and Q in grants["readFields"], at, "未授权质量写入")
        raw = params["values"].get(Q)
        need(
            set(params["values"]) == {Q}
            and isinstance(raw, str)
            and re.fullmatch(DECIMAL, raw)
            and Decimal(raw) <= 63,
            at + ".values",
            "不合法的 CRF 写入",
        )
        need(revision(params["expectedRevision"]), at, "无效的写入目标版本")


def check_host_session(rows, roles, schema=None):
    methods = load(ROOT / "schema/host.schema.json")["x-methods"]
    need(len(rows) == len(roles), "roles", "消息数与方向不符")
    pending = {}
    opened = False
    stopped = False
    exited = False
    packages = {}
    panels = {}
    active = {}
    last_started = {}
    completed = {}
    writes = {}

    def apply_state(method, params, at):
        key = params["surfaceId"]
        if method == "host/closed":
            panels.pop(key, None)
        else:
            panels.setdefault(key, Panel()).publish(params, at)

    for line, (sender, frame) in enumerate(zip(roles, rows), 1):
        at = f"桌面第 {line} 行"
        need(sender in ("D", "S") and not exited, at, "方向错误或 exit 后又收到消息")
        need(
            isinstance(frame, dict) and frame.get("jsonrpc") == "2.0", at, "需要 JSON-RPC 2.0 对象"
        )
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
                need(
                    not opened and line == 1 and params.get("protocol") == "0.4",
                    at,
                    "需要 0.4 握手",
                )
            elif method == "exit":
                need(stopped, at, "缺少 shutdown 确认")
                exited = True
            else:
                need(opened and not stopped, at, "需要已握手的宿主通道")
            surface = params.get("surfaceId")
            if surface is not None:
                need(
                    isinstance(surface, str) and 0 < len(surface.encode()) <= 128,
                    at + ".surfaceId",
                    "面板标识错误",
                )
            panel = panels.get(surface)
            if method in ("host/snapshot", "host/closed"):
                # 带 ID 的请求可能被拒绝，只有成功才能改变面板状态。
                if rid is None:
                    apply_state(method, params, at)
            elif method in ("session/starting", "session/ended"):
                plugin, gen = params["pluginId"], params["generation"]
                need(plugin in packages and revision(gen) and gen > 0, at, "未知插件或无效代际")
                if method == "session/starting":
                    need(gen > last_started.get(plugin, 0), at, "实例代际未递增")
                    last_started[plugin] = gen
                    active[plugin] = gen
                    completed.pop(plugin, None)
                elif active.get(plugin) == gen:
                    del active[plugin]
                    # oneshot 在交付最终预览前会先完成退出。仍可接收旧调用的结果。
                    if params["reason"] == "completed":
                        completed[plugin] = (gen, line)
            elif method in ("host/parameters/get", "host/parameters/set", "host/ui"):
                check_callback(method, params, panel, packages, active, at)
            if rid is not None:
                key = (sender, rid)
                need(key not in pending, at, "同一方向重复使用在途请求 ID")
                # 捕获发起时的数据。写入成功后不覆盖原动作所引用的快照。
                pending[key] = method, params, panel, panel.latest if panel else None, line
            continue
        key = ("S" if sender == "D" else "D", rid)
        need(key in pending, at, "找不到另一端发起的请求")
        method, params, panel, original, start = pending.pop(key)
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
                if (
                    method in ("plugin/start", "plugin/restart", "group/restart")
                    and state["mode"] == "oneshot"
                ):
                    need(
                        state["state"] == "idle" and "pid" not in state,
                        at,
                        "按次插件重启后应等待点击",
                    )
        elif method == "action/invoke":
            plugin, gen = params["pluginId"], result["generation"]
            need(plugin in packages, at, "预览指向未知插件")
            need(revision(gen) and gen > 0, at, "预览实例代际无效")
            manifest = packages[plugin]
            if "0.4" in manifest["protocols"]:
                action = next((a for a in manifest["actions"] if a["id"] == params["action"]), None)
                need(
                    action
                    and action["provider"] == JOB
                    and JOB in manifest["permissions"]["reviewJobs"],
                    at,
                    "未声明的预览动作或提供者",
                )
                binding = action["inputs"]["metric"]["field"]
                options = {
                    o["id"] for f in manifest["fields"] if f["id"] == binding for o in f["choices"]
                }
                need(params["values"]["metric"] in options, at, "未声明的指标")
            ended_gen, end = completed.get(plugin, (None, 0))
            need(
                active.get(plugin) == gen or (ended_gen == gen and end > start),
                at,
                "预览实例代际无效",
            )
            need(
                panel is not None and panel is panels.get(params["surfaceId"]), at, "预览面板已关闭"
            )
            need(original == params["revision"], at, "缺少本次点击快照")
            clicked = panel.fields[original]
            need(
                clicked[MODE] == clicked[RATE] == "crf" and re.fullmatch(DECIMAL, clicked[Q]),
                at,
                "预览输入无效",
            )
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
                and intent["args"]["crf"] == float(clicked[Q]),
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
            need(after == panel.latest, at, "finalRevision 与当前面板不符")
            if result["applied"]:
                write = writes.get((plugin, gen))
                need(
                    write and write[0] is panel and write[1] == after and write[2] > start,
                    at,
                    "applied 缺少本次调用期间的匹配写入确认",
                )
                del writes[plugin, gen]
        elif method == "host/parameters/get":
            rev = result["revision"]
            need(
                set(result["fields"]) == set(params["fields"])
                and revision(rev)
                and rev >= original,
                at,
                "回读结果不完整或版本倒退",
            )
            panel.observe(rev, result["fields"], at + ".result")
        elif method == "host/parameters/set":
            rev = result["revision"]
            # 正在编辑的面板可能先变化。允许桌面明确拒绝这种旧请求。
            need(params["expectedRevision"] == original, at, "写入目标版本已过期")
            fields = panel.fields[original]
            need(fields[MODE] == fields[RATE] == "crf", at, "只能在 CRF 模式下写入")
            panel.confirm(params, rev, at)
            plugin, gen = params["pluginId"], params["generation"]
            if panel is panels.get(params["surfaceId"]) and active.get(plugin) == gen:
                writes[plugin, gen] = panel, rev, line
        elif method in ("shutdown", "host/snapshot", "host/closed"):
            need(result is None, at, "需要 null 确认")
            if method == "shutdown":
                stopped = True
            else:
                apply_state(method, params, at)
    need(opened and exited and not pending, "桌面通道", "缺少握手、exit 或仍有在途请求")
