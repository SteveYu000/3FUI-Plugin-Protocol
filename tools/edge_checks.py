"""审阅意见的可执行对照。只读样本，所有临时改动只在内存中。"""

from copy import deepcopy
from functools import partial

from contracts import ROOT, Q, check_manifest, load, need
from host_session import check_host_session
from session import read_session, session


def edge_checks(manifests, catalog, transactions, schema, rejected):
    # 分开验证工具与纯 JSON Schema，防止前者先报错而掩盖后者漏检。
    for kind, key, location, bad in [
        ("linux-dot", "minimal", ("entry", "programs", "linux-x64"), "linux-x64/sample."),
        ("win-dot", "minimal", ("entry", "programs", "win-x64"), "dir./sample.exe"),
        ("dll-dot", "dotnet", ("entry", "module"), "dir./sample.dll"),
        ("jar-dot", "java", ("entry", "module"), "dir./sample.jar"),
        ("version-dot", "minimal", ("version",), "1.0.0-rc."),
        ("reserved", "minimal", ("entry", "programs", "win-x64"), "x/nul.exe"),
    ]:
        m = deepcopy(manifests[key])
        current = m
        for item in location[:-1]:
            current = current[item]
        current[location[-1]] = bad
        rejected("validator-" + kind, ".".join(location), partial(check_manifest, m, catalog))
        if schema:
            rejected("schema-" + kind, "manifest", partial(schema, "manifest", m, kind))

    for raw in ("+28", "-5", "1e2", "28.", "100000", "000028", "28.0000000", "２８", "28\n", 28):
        rows, roles, m = deepcopy(transactions["01-minimal"])
        rows[2]["params"]["fields"][Q] = raw
        rejected(f"decimal-{raw!r}", "第 3 行", partial(session, rows, roles, m))

    for raw in ("00028", "28.000000", "64", "99999.999999"):
        rows, roles, m = deepcopy(transactions["01-minimal"])
        rows[2]["params"]["fields"][Q] = raw
        rows[3]["result"]["intent"]["args"]["crf"] = float(raw)
        session(rows, roles, m, schema)
    print("PASS leading zeros, precision and preview range")

    rows, roles, m = deepcopy(transactions["03-write"])
    # 假设一个外部宿主把 24.50 显示为 24.5，新版本首次观测才确立实际文本。
    rows[10]["params"]["values"][Q] = "24.50"
    session(rows, roles, m, schema)
    print("PASS set 24.50, first observation 24.5")
    bad = deepcopy(rows)
    bad[14]["params"]["fields"][Q] = "25"
    rejected("wrong-read-after-set", "回读值", partial(session, bad, roles, m))
    bad = deepcopy(rows)
    bad[17]["result"]["fields"][Q] = "24.50"
    rejected("conflicting-observations", "同一版本", partial(session, bad, roles, m))

    for key in ("invocationId", "snapshotId"):
        rows, roles, m = deepcopy(transactions["03-write"])
        rows[14]["params"][key] = rows[6]["params"][key]
        rejected("duplicate-" + key, key, partial(session, rows, roles, m, schema))

    rows, roles, m = deepcopy(transactions["03-write"])
    rows[10]["params"]["expectedRevision"] = 0
    rejected("stale-success", "expectedRevision", partial(session, rows, roles, m, schema))
    rows, roles, m = deepcopy(transactions["05-refused"])
    rows[10]["params"]["expectedRevision"] = 0
    session(rows, roles, m, schema)
    print("PASS stale write rejected by service")

    for name in ("07-stop-read", "08-stop-write"):
        rows, roles, m = deepcopy(transactions[name])
        # 即使主动请求没有回包，宿主在途请求也必须在 shutdown 确认前得到错误。
        session(rows[:-2] + rows[-1:], roles[:-2] + roles[-1:], m, schema)
        rows[-4], rows[-3] = rows[-3], rows[-4]
        rejected("early-ack-" + name, "先结束", partial(session, rows, roles, m))

    index = load(ROOT / "host/index.json")
    for name, meta in index.items():
        need(name.isascii() and name.replace("-", "").isalnum(), name, "非法名称")
        rows = read_session(ROOT / "host" / (name + ".jsonl"))
        need(len(rows) == meta["frames"], name, "帧数不匹配")
        check_host_session(rows, meta["roles"], schema)
        print(f"PASS {name} | {len(rows)} desktop frames")

    name = "01-desktop-write"
    rows = read_session(ROOT / "host" / (name + ".jsonl"))
    roles = index[name]["roles"]
    for label, line, reason, edit in [
        ("policy-type", 2, "policy", lambda f: f["result"]["packages"][0].update(policy="auto")),
        ("new-crf", 16, "原快照", lambda f: f["result"]["intent"]["args"].update(crf=24.5)),
        ("callback-id", 14, "另一端", lambda f: f.update(id="missing")),
        ("calls-vs-applied", 16, "applied", lambda f: f["result"].update(applied=False)),
        ("read-text", 11, "同一版本", lambda f: f["result"]["fields"].update({Q: "27"})),
        ("unknown-ack", 14, "确认版本", lambda f: f["result"].update(revision=99)),
        ("old-ack", 14, "同一版本", lambda f: f["result"].update(revision=1)),
        ("set-generation", 12, "代际", lambda f: f["params"].update(generation=9)),
        ("set-plugin", 12, "未知插件", lambda f: f["params"].update(pluginId="dev.other")),
        (
            "write-grant",
            2,
            "未授权质量写入",
            lambda f: f["result"]["packages"][0]["manifest"]["permissions"].pop("writeFields"),
        ),
        ("no-confirmation", 22, "applied", lambda f: f["result"].update(applied=True)),
        ("read-bytes", 11, "256 字节", lambda f: f["result"]["fields"].update({Q: "汉" * 86})),
        ("wrong-text", 13, "实际写入值", lambda f: f["params"]["fields"].update({Q: "25"})),
        ("stale-set", 12, "目标版本", lambda f: f["params"].update(expectedRevision=0)),
        ("wrong-final", 16, "finalRevision", lambda f: f["result"].update(finalRevision=99)),
        ("action-generation", 16, "代际", lambda f: f["result"].update(generation=8)),
        ("ui-grant", 8, "未授权的按钮", lambda f: f["params"].update(id="applySample")),
        ("wrong-origin", 13, "来源不符", lambda f: f["params"].update(origin="dev.other")),
        (
            "changed-mode",
            13,
            "不再使用 CRF",
            lambda f: f["params"]["fields"].update({"video.quality.mode": "vbr"}),
        ),
    ]:
        bad = deepcopy(rows)
        edit(bad[line - 1])
        rejected("host-" + label, reason, partial(check_host_session, bad, roles))
    normalized = deepcopy(rows)
    normalized[11]["params"]["values"][Q] = "24.50"
    check_host_session(normalized, roles, schema)
    # 第二次调用期间写入同一文本，无需重新发布相同快照。
    same = deepcopy(rows[11])
    same["params"]["expectedRevision"] = 2
    same_rows = deepcopy(rows[:20] + [same, rows[13]] + rows[20:])
    same_rows[23]["result"]["applied"] = True
    check_host_session(same_rows, roles[:20] + "SD" + roles[20:], schema)
    print("PASS desktop formatting and same-value confirmation")

    closed = rows[24]
    for name, extra, directions, reason in [
        ("late-ui", [closed, rows[14]], "DS", "已关闭"),
        ("late-result", [closed], "D", "预览面板已关闭"),
        ("reopened", [closed, rows[12]], "DD", "预览面板已关闭"),
    ]:
        bad = rows[:15] + extra + rows[15:]
        rejected(
            "host-" + name,
            reason,
            partial(check_host_session, bad, roles[:15] + directions + roles[15:], schema),
        )
    name = "03-restart-oneshot"
    restart = read_session(ROOT / "host" / (name + ".jsonl"))
    restart[7]["result"][0].update(
        state="running", generation=1, pid=4200, calls=0, subscribed=False
    )
    rejected(
        "host-early-oneshot",
        "按次插件重启后",
        partial(check_host_session, restart, index[name]["roles"], schema),
    )

    # 已关闭面板的迟到确认可以作为历史事实存在，不能重新打开面板。
    name = "02-close-during-write"
    late = read_session(ROOT / "host" / (name + ".jsonl"))
    late[16] = rows[15]
    rejected(
        "host-closed-ack",
        "预览面板已关闭",
        partial(check_host_session, late, index[name]["roles"], schema),
    )
    if schema:
        # 同名 action/invoke 不能串用桌面与插件的消息结构。
        rejected(
            "host-wrong-channel",
            "invokeRequest",
            partial(schema, "host", transactions["01-minimal"][0][2], "desktop", "invokeRequest"),
        )
        wrong = deepcopy(rows[1])
        wrong["result"]["packages"][0]["policy"] = "auto"
        rejected(
            "host-schema-policy",
            "initializeResult",
            partial(schema, "host", wrong, "desktop", "initializeResult"),
        )
        denied = deepcopy(rows[13])
        del denied["result"]
        denied["error"] = {"code": -32003, "message": "禁止写入质量值"}
        schema("host", denied, "desktop", "failure")
