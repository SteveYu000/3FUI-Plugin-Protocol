"""本地标准流回放。只启动命令行明确指定的可执行文件，不调用桌面程序。"""

import argparse
import copy
import json
import queue
import subprocess
import sys
import threading
from pathlib import Path

from contracts import ROOT, check_manifest, decode, load
from session import read_session, session

CASES = ROOT / "cases"
LIMIT = 1 << 20


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def read_frames(stream, inbox):
    try:
        while True:
            raw = stream.readline(LIMIT + 1)
            if not raw:
                inbox.put(None)
                return
            require(len(raw) <= LIMIT and raw.endswith(b"\n"), "行太长或缺少换行")
            frame = decode(raw.decode("utf-8"))
            require(isinstance(frame, dict), "每行必须是一个 JSON 对象")
            inbox.put(frame)
    except (OSError, ValueError, RecursionError) as exc:
        inbox.put(exc)


def receive(inbox, seconds):
    try:
        value = inbox.get(timeout=seconds)
    except queue.Empty:
        raise ValueError("等待输出超时。每一条 JSON 写完后是否换行并刷新了 stdout？") from None
    if isinstance(value, Exception):
        raise value
    return value


def compare(expected, actual, id_map):
    require(isinstance(actual, dict), "程序提前退出，或输出不是对象")
    if "id" in expected and "method" in expected:
        new = actual.get("id")
        require(
            (isinstance(new, str) and 0 < len(new.encode("utf-8")) <= 512)
            or (type(new) is int and 0 <= new < 2**53),
            "插件请求 ID 不合法",
        )
        require(new not in id_map.values(), "插件的未完成请求不能共用 ID")
        id_map[expected["id"]] = new
        expected["id"] = new
    result = expected.get("result")
    if isinstance(result, dict) and "implementation" in result:
        # 名称和 PID 由本次启动的程序决定。
        result.pop("implementation")
        if isinstance(actual.get("result"), dict):
            actual["result"].pop("implementation", None)
    if "error" in expected and "error" in actual:
        require(
            isinstance(actual["error"], dict) and isinstance(actual["error"].get("message"), str),
            "错误必须说明原因",
        )
        expected["error"]["message"] = actual["error"]["message"]
    # 本工具核对随包示例的顺序和内容，不是所有合法实现的唯一时序。
    require(
        json.dumps(expected, sort_keys=True) == json.dumps(actual, sort_keys=True)
        or (actual == expected and not has_boolean_number_confusion(expected, actual)),
        f"预期 {expected!r}，收到 {actual!r}",
    )


def has_boolean_number_confusion(left, right):
    # Python 的 False == 0 与 JSON 的类型规则不同。28 和 28.0 则允许等值。
    if isinstance(left, dict):
        return any(has_boolean_number_confusion(v, right[k]) for k, v in left.items())
    if isinstance(left, list):
        return any(has_boolean_number_confusion(a, b) for a, b in zip(left, right))
    return isinstance(left, bool) != isinstance(right, bool)


def replay(name, case, executable, timeout, custom=None):
    frames = read_session(CASES / (name + ".jsonl"))
    require(len(frames) == case["frames"] == len(case["roles"]), "会话行数与方向不一致")
    # 自定义清单只替换宿主握手的身份和授权。快照等不透明 ID 无需解析。
    if custom is not None:
        hello = frames[0]["params"]
        hello["pluginId"] = custom["id"]
        hello["grants"] = custom["permissions"]
        session(frames, case["roles"], custom)
    inbox = queue.Queue(maxsize=128)
    id_map = {}
    proc = subprocess.Popen(
        [str(executable)],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        cwd=executable.parent,
        creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0),
    )
    thread = threading.Thread(target=read_frames, args=(proc.stdout, inbox), daemon=True)
    thread.start()
    index = 0
    try:
        for index, (role, source) in enumerate(zip(case["roles"], frames), start=1):
            frame = copy.deepcopy(source)
            if role == "H":
                if "method" not in frame:
                    frame["id"] = id_map.pop(frame["id"])
                raw = (
                    json.dumps(frame, ensure_ascii=False, separators=(",", ":")).encode("utf-8") + b"\n"
                )
                proc.stdin.write(raw)
                proc.stdin.flush()
            else:
                require(role == "P", "未知方向")
                compare(frame, receive(inbox, timeout), id_map)
        proc.stdin.close()
        require(proc.wait(timeout=timeout) == 0, "程序退出码非零")
        require(receive(inbox, timeout) is None, "exit 后仍有未匹配的输出")
        print(f"PASS {name}   {len(frames)} frames")
    except Exception as exc:
        raise ValueError(f"{name} 第 {index} 行 | {exc}") from exc
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait()
        if not proc.stdin.closed:
            proc.stdin.close()
        proc.stdout.close()


def main():
    cases = json.loads((CASES / "index.json").read_text("utf-8"))
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("profile", choices=["minimal", "live", "write", *cases])
    parser.add_argument("executable", type=Path, help="自己编译的受信任的独立程序路径")
    parser.add_argument("--timeout", type=float, default=12.0)
    parser.add_argument(
        "--manifest", type=Path, help="使用自己的清单 ID 和授权。选用与之匹配的示例动作和时序"
    )
    args = parser.parse_args()
    exe = args.executable.resolve(strict=True)
    manifest = None
    if args.manifest:
        manifest = load(args.manifest, manifest=True)
        check_manifest(manifest, load(ROOT / "protocol" / "catalog.json"))
        require(manifest["entry"]["type"] == "process", "回放工具只启动独立进程")
    for name, case in cases.items():
        if args.profile in (name, case["profile"]):
            replay(name, case, exe, args.timeout, manifest)


if __name__ == "__main__":
    try:
        main()
    except (
        ValueError,
        TypeError,
        KeyError,
        AttributeError,
        OSError,
        subprocess.SubprocessError,
    ) as exc:
        print(f"FAIL {exc}", file=sys.stderr)
        sys.exit(1)
