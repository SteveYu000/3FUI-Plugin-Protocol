"""检查 3FUI 0.4 清单，或一次检查包内全部示例与成对会话。"""

import argparse
import sys
from copy import deepcopy
from functools import partial
from pathlib import Path

from contracts import ROOT, Problem, check_manifest, load, need
from edge_checks import edge_checks
from host_session import check_host_session
from session import read_session, session


class SchemaCheck:
    """显式加 --schema 时读取本地 JSON Schema，不从网络加载。"""

    def __init__(self):
        try:
            from jsonschema import Draft202012Validator
        except ImportError as exc:
            raise Problem("请在虚拟环境安装 jsonschema 4.x，或移除 --schema 使用标准库检查") from exc
        self.checks = {}
        for kind in ("catalog", "manifest", "plugin", "host", "rpc"):
            spec = load(ROOT / "schema" / (kind + ".schema.json"))
            Draft202012Validator.check_schema(spec)
            self.checks[kind, None] = Draft202012Validator(spec)
            if kind in ("plugin", "host"):
                for key in spec["$defs"]:
                    self.checks[kind, key] = Draft202012Validator(
                        {"$defs": spec["$defs"], "$ref": "#/$defs/" + key}
                    )

    def __call__(self, kind, value, where, key=None):
        issue = next(self.checks[kind, key].iter_errors(value), None)
        if issue:
            raise Problem(f"{where} {key or kind} {issue.json_path} | {issue.message}")


def negative_tests(manifests, catalog, transactions, schema):
    """从通过的基准只改一处。校验拒绝原因，避免把其他异常当作通过。"""

    def rejected(label, expected, operation):
        try:
            operation()
        except Problem as exc:
            need(expected in str(exc), label, f"检查结果偏差 {exc}")
            print(f"PASS reject {label} | {exc}")
            return
        raise Problem(label + " 应被拒绝")

    edge_checks(manifests, catalog, transactions, schema, rejected)
    for label, expected, key, edit in [
        ("typo", "writeFieldz", "minimal", lambda m: m["permissions"].update(writeFieldz=[])),
        (
            "no-mode",
            "video.quality.mode",
            "minimal",
            lambda m: m["permissions"]["readFields"].remove("video.quality.mode"),
        ),
        (
            "no-rate",
            "video.quality.rate",
            "minimal",
            lambda m: m["permissions"]["readFields"].remove("video.quality.rate"),
        ),
        ("needs", "jobs.review/1", "minimal", lambda m: m["actions"][0].update(needs=[])),
        (
            "missing-field",
            "metric.field",
            "minimal",
            lambda m: m["actions"][0]["inputs"]["metric"].update(field="missing"),
        ),
        (
            "no-write-read",
            "写入前",
            "write",
            lambda m: m["permissions"]["readFields"].remove("video.quality.value"),
        ),
    ]:
        m = deepcopy(manifests[key])
        # 移除显示条件，单独验证提供者本身的读取要求。
        for pos in m["placements"]:
            pos.pop("visibleWhen", None)
        edit(m)
        rejected(label, expected, partial(check_manifest, m, catalog))

    for label, expected, case, line, edit in [
        (
            "new-value-after-write",
            "点击快照",
            "03-write",
            14,
            lambda f: f["result"]["intent"]["args"].update(crf=24.5),
        ),
        (
            "snapshot-id",
            "snapshotId",
            "01-minimal",
            4,
            lambda f: f["result"]["intent"].update(snapshotId="wrong"),
        ),
        (
            "string-crf",
            "点击快照",
            "01-minimal",
            4,
            lambda f: f["result"]["intent"]["args"].update(crf="28"),
        ),
        (
            "undeclared-action",
            "actions",
            "02-live",
            4,
            lambda f: f["result"]["actions"].append("applySample"),
        ),
        (
            "grants-required",
            "readFields",
            "01-minimal",
            1,
            lambda f: f["params"]["grants"].pop("readFields"),
        ),
        (
            "missing-grant",
            "writeFields",
            "02-live",
            1,
            lambda f: f["params"]["grants"].update(writeFields=["video.quality.value"]),
        ),
        (
            "wrong-input-key",
            "values.metric",
            "01-minimal",
            3,
            lambda f: f["params"].update(values={"criterion": "xpsnr"}),
        ),
        (
            "write-range",
            "0 到 63",
            "03-write",
            11,
            lambda f: f["params"]["values"].update({"video.quality.value": "64"}),
        ),
        ("unchanged-revision", "同一版本", "03-write", 12, lambda f: f["result"].update(revision=1)),
        (
            "different-read",
            "同一版本",
            "02-live",
            10,
            lambda f: f["result"]["fields"].update({"video.quality.value": "27"}),
        ),
        (
            "overlong-field",
            "256 字节",
            "02-live",
            5,
            lambda f: f["params"]["fields"].update({"video.quality.rate": "汉" * 86}),
        ),
        ("bad-enabled", "布尔", "02-live", 6, lambda f: f["params"]["properties"].update(enabled=1)),
        ("response-id", "反方向", "02-live", 10, lambda f: f.update(id="other")),
        ("oversize-id", "编号", "01-minimal", 1, lambda f: f.update(id="汉" * 171)),
    ]:
        rows, roles, manifest = deepcopy(transactions[case])
        edit(rows[line - 1])
        rejected(label, expected, partial(session, rows, roles, manifest))
    if schema:
        rejected(
            "empty-call",
            "invokeRequest",
            lambda: schema(
                "plugin",
                {"jsonrpc": "2.0", "method": "action/invoke", "id": "x", "params": {}},
                "request",
                "invokeRequest",
            ),
        )
        rejected(
            "wrong-result",
            "invokeResult",
            lambda: schema(
                "plugin",
                {"jsonrpc": "2.0", "id": "x", "result": {"revision": 2}},
                "response",
                "invokeResult",
            ),
        )


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("files", type=Path, nargs="*", help="待检查的 plugin.json，省略时检查随包资料")
    p.add_argument("--catalog", type=Path, default=ROOT / "protocol" / "catalog.json")
    p.add_argument("--session", type=Path, help="只检查一份完整的插件会话。请同时给出清单和 --roles")
    p.add_argument("--roles", help="插件通道用 H/P，桌面通道用 D/S。每行一个方向标记")
    p.add_argument("--host-session", type=Path, help="检查桌面完整会话。D 表示桌面发出，S 表示服务发出")
    p.add_argument("--schema", action="store_true", help="叠加 Draft 2020-12 结构检查，需要 jsonschema")
    args = p.parse_args()
    if args.host_session is not None:
        if args.files or args.session or not args.roles or set(args.roles) - {"D", "S"}:
            p.error("--host-session 只接受桌面会话路径及 --roles 方向串（只含 D 和 S），可加 --schema")
        rows = read_session(args.host_session)
        check_host_session(rows, args.roles, SchemaCheck() if args.schema else None)
        print(f"PASS {args.host_session.name} | {len(rows)} desktop frames")
        return
    if (args.session is not None or args.roles is not None) and (
        len(args.files) != 1 or not args.session or not args.roles or set(args.roles) - {"H", "P"}
    ):
        p.error("会话检查需要一份清单、--session 路径及 --roles 方向串（只含 H 和 P）")
    schema = SchemaCheck() if args.schema else None
    catalog = load(args.catalog)
    if schema:
        schema("catalog", catalog, "catalog")
    manifests = {}
    for file in args.files or sorted((ROOT / "examples" / "manifests").glob("*.json")):
        try:
            m = load(file, manifest=True)
            warnings = check_manifest(m, catalog)
            if schema:
                schema("manifest", m, file.name)
        except (ValueError, TypeError, AttributeError, KeyError) as exc:
            raise Problem(f"{file.name} | {exc}") from exc
        manifests[file.stem] = m
        print(f"PASS {file.name} | {m['id']}")
        for warning in warnings:
            print("WARN", warning)
    if args.session:
        rows = read_session(args.session)
        session(rows, args.roles, manifests[args.files[0].stem], schema)
        print(f"PASS {args.session.name} | {len(rows)} frames")
    elif not args.files:
        index = load(ROOT / "cases" / "index.json")
        sessions = {}
        for name, entry in index.items():
            need(name.isascii() and name.replace("-", "").isalnum(), name, "非法名称")
            rows = read_session(ROOT / "cases" / (name + ".jsonl"))
            need(len(rows) == entry["frames"], name, "帧数不匹配")
            args_case = (rows, entry["roles"], manifests[entry["profile"]])
            try:
                session(*args_case, schema)
            except (ValueError, TypeError, AttributeError, KeyError) as exc:
                raise Problem(f"{name} | {exc}") from exc
            sessions[name] = args_case
            print(f"PASS {name} | {len(rows)} frames")
        negative_tests(manifests, catalog, sessions, schema)
    print("PASS checks + schemas" if schema else "PASS standard-library checks (no JSON Schema engine)")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, TypeError, AttributeError, KeyError, RecursionError) as exc:
        print(f"FAIL {exc}", file=sys.stderr)
        sys.exit(1)
