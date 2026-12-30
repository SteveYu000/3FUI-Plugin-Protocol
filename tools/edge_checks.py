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

    for name in ("07-stop-read", "08-stop-write"):
        rows, roles, m = deepcopy(transactions[name])
        # 即使主动请求没有回包，宿主在途请求也必须在 shutdown 确认前得到错误。
        session(rows[:-2] + rows[-1:], roles[:-2] + roles[-1:], m, schema)
        rows[-4], rows[-3] = rows[-3], rows[-4]
        rejected("early-ack-" + name, "先结束", partial(session, rows, roles, m))

    name = "01-desktop-write"
    meta = load(ROOT / "host/index.json")[name]
    rows = read_session(ROOT / "host" / (name + ".jsonl"))
    roles = meta["roles"]
    need(len(rows) == meta["frames"], name, "帧数不匹配")
    check_host_session(rows, roles, schema)
    print(f"PASS {name} | {len(rows)} desktop frames")
    for label, line, reason, edit in [
        ("policy-type", 2, "policy", lambda f: f["result"]["packages"][0].update(policy="auto")),
        ("new-crf", 16, "原快照", lambda f: f["result"]["intent"]["args"].update(crf=24.5)),
        ("callback-id", 14, "另一端", lambda f: f.update(id="missing")),
        ("calls-vs-applied", 16, "applied", lambda f: f["result"].update(applied=False)),
    ]:
        bad = deepcopy(rows)
        edit(bad[line - 1])
        rejected("host-" + label, reason, partial(check_host_session, bad, roles))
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
