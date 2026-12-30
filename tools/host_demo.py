"""可选的本地宿主示例。只连接用户明确指定的、只启用一个可信样本的测试存储。"""

import argparse
import json
import queue
import subprocess
import sys
import threading
import time
from pathlib import Path

from contracts import MODE, RATE, Q
from replay import read_frames, receive, require


class Panel:
    def __init__(self, hub, store, permit_write):
        self.permit_write = permit_write
        self.roles = []
        self.frames = []
        self.current = "28"
        self.version = 1
        self.sequence = 0
        self.requests = queue.Queue(maxsize=128)
        self.active = {}
        self.subject = None
        self.process = subprocess.Popen(
            [str(hub), "-root", str(store), "serve"],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0),
        )
        threading.Thread(
            target=read_frames, args=(self.process.stdout, self.requests), daemon=True
        ).start()

    def fields(self):
        return {MODE: "crf", RATE: "crf", Q: self.current}

    def send(self, **message):
        frame = {"jsonrpc": "2.0", **message}
        raw = json.dumps(frame, ensure_ascii=False).encode("utf-8")
        self.record("D", frame)
        self.process.stdin.write(raw + b"\n")
        self.process.stdin.flush()

    def record(self, role, frame):
        # 短会话只在内存中记录，未把桌面数据写入文件。
        self.roles.append(role)
        self.frames.append(frame)

    def publish(self, origin=None):
        p = {"surfaceId": "demo", "revision": self.version, "fields": self.fields()}
        if origin:
            p["origin"] = origin
        self.send(method="host/snapshot", params=p)

    def respond(self, m):
        method = m.get("method")
        p = m["params"]
        plugin, generation = p["pluginId"], p["generation"]
        if method == "session/starting":
            self.active[plugin] = generation
            return
        if method == "session/ended":
            if self.active.get(plugin) == generation:
                del self.active[plugin]
            return
        valid = (
            plugin == self.subject
            and self.active.get(plugin) == generation
            and p["surfaceId"] == "demo"
        )
        if method == "host/ui":
            if (
                valid
                and p["id"] in self.grants.get("updateActions", [])
                and p.get("expectedRevision", self.version) == self.version
            ):
                print("UI", p["id"], p["properties"])
            return

        def deny(code, message):
            self.send(id=m["id"], error={"code": code, "message": message})

        if not valid:
            return deny(-32009, "stale session or panel")
        if method == "host/parameters/get":
            if not set(p["fields"]) <= set(self.grants["readFields"]):
                return deny(-32003, "denied")
            result = {"revision": self.version, "fields": {k: self.fields()[k] for k in p["fields"]}}
        elif method == "host/parameters/set":
            if not (
                self.permit_write
                and Q in self.grants.get("writeFields", [])
                and p["values"] == {Q: "24.5"}
            ):
                return deny(-32003, "this mock only permits the explicit 24.5 demo")
            if p["expectedRevision"] != self.version:
                return deny(-32009, "stale revision")
            if self.current != "24.5":
                self.current = "24.5"
                self.version += 1
                self.publish(plugin)
            result = {"revision": self.version}
        else:
            return deny(-32601, "unknown host request")
        self.send(id=m["id"], result=result)

    def call(self, method, **params):
        self.sequence += 1
        key = f"panel-{self.sequence}"
        self.send(id=key, method=method, params=params)
        deadline = time.monotonic() + 30
        while True:
            m = receive(self.requests, max(0, deadline - time.monotonic()))
            require(m is not None, "服务提前退出")
            self.record("S", m)
            if m.get("id") == key and "method" not in m:
                if "error" in m:
                    raise ValueError(f"{method} | {m['error']}")
                return m["result"]
            self.respond(m)

    def invoke(self, action, metric):
        before = self.current
        answer = self.call(
            "action/invoke",
            pluginId=self.subject,
            action=action,
            surfaceId="demo",
            revision=self.version,
            values={"metric": metric},
        )
        args = answer["intent"]["args"]
        require(
            answer["pluginId"] == self.subject
            and args["metric"] == metric
            and args["crf"] == float(before),
            "预览参数不等于原快照",
        )
        require(answer["finalRevision"] == self.version, "最终版本不一致")
        require(answer["applied"] is (action == "applySample"), "预览与写入确认不一致")
        print(
            action,
            metric,
            "snapshot",
            before,
            "now",
            self.current,
            "generation",
            answer["generation"],
            "pid",
            answer["pid"],
            "applied",
            answer["applied"],
        )
        return answer

    def run(self):
        info = self.call("initialize", protocol="0.4")
        require(
            len(info.get("packages") or []) == 1 and not info.get("rejected"),
            "请在专用测试存储中仅启用一份样本",
        )
        manifest = info["packages"][0]["manifest"]
        self.subject = manifest["id"]
        self.grants = manifest["permissions"]
        if self.permit_write:
            require(
                "applySample" in [cmd["id"] for cmd in manifest["actions"]]
                and Q in self.grants.get("writeFields", []),
                "需要具备质量写入权限的 write 版",
            )
        self.call("host/ready")
        self.publish()
        self.invoke("openSample", "vmaf")
        if self.permit_write:
            outcome = self.invoke("applySample", "xpsnr")
            require(self.current == "24.5" and outcome["applied"], "写入结果未确认")
        self.invoke("openSample", "xpsnr")
        self.send(method="host/closed", params={"surfaceId": "demo"})

    def close(self):
        try:
            if self.process.poll() is None:
                self.call("shutdown")
                self.send(method="exit", params={})
                self.process.stdin.close()
            require(self.process.wait(timeout=10) == 0, "服务异常退出")
        finally:
            if self.process.poll() is None:
                self.process.kill()
                self.process.wait()
            if not self.process.stdin.closed:
                self.process.stdin.close()
            self.process.stdout.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("hub", type=Path)
    parser.add_argument("store", type=Path)
    parser.add_argument(
        "--write", action="store_true", help="仅用于样本的内存面板，将质量值从 28 回填到 24.5"
    )
    parser.add_argument(
        "--schema", action="store_true", help="另用 jsonschema 校验真实宿主通道的每条消息"
    )
    args = parser.parse_args()
    from host_session import check_host_session

    schema = None
    if args.schema:
        from check import SchemaCheck

        schema = SchemaCheck()
    panel = Panel(args.hub.resolve(strict=True), args.store.resolve(strict=True), args.write)
    try:
        panel.run()
    finally:
        panel.close()
    check_host_session(panel.frames, "".join(panel.roles), schema)
    print("PASS host demo", len(panel.frames), "desktop frames")


if __name__ == "__main__":
    try:
        main()
    except (KeyError, TypeError, ValueError, OSError, subprocess.SubprocessError) as exc:
        print("FAIL", exc, file=sys.stderr)
        sys.exit(1)
