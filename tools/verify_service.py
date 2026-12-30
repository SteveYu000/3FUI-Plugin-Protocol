"""在临时存储中检查已编译的 0.4 hub 和明确指定的可信 R4 示例包。"""

import argparse
import json
import subprocess
import sys
import tempfile
from pathlib import Path

from host_demo import Panel
from host_session import check_host_session
from replay import receive, require


def install(hub, store, package, managed):
    def run(*args):
        data = subprocess.check_output(
            [hub, "-root", store, *args],
            timeout=30,
            creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0),
        )
        return json.loads(data)

    info = run("inspect", package)
    if managed:
        require(
            info["id"] in ("dev.example.quality.dotnet.minimal", "dev.example.quality.java.minimal")
            and info["entry"]["type"] == "managed"
            and info["activation"]["mode"] == "oneshot",
            "请指定随包 DLL 或 JAR 的示例安装包",
        )
    else:
        require(info["id"] == "dev.example.quality.rust.write", "请指定 Rust 回填示例安装包")
    installed = run("install", package)
    require(
        info["digest"] == installed["digest"] and not installed["enabled"],
        "新装包摘要或初始状态不符",
    )
    run("enable", info["id"], info["digest"])
    if managed:
        run("policy", info["id"], "shared")


class TestPanel(Panel):
    """控制消息次序，无需等待特定时间或操作真实控件。"""

    def publish(self, origin=None):
        super().publish(origin)
        if not origin:
            return
        if self.case == "close-request":
            self.call("host/closed", surfaceId="demo")
        elif self.case == "close-notify":
            self.send(method="host/closed", params={"surfaceId": "demo"})
        elif self.case == "queued-reopen":
            # 首个动作仍在等 set 答复，后面 31 个动作在同一个插件上排队。
            for number in range(1, 32):
                self.queue_click(number, "openSample")
            self.send(id="full", method="host/status", params={})
            self.send(method="host/closed", params={"surfaceId": "demo"})
            super().publish()  # 新面板复用旧标识、版本和文本。
        elif self.case == "user-edit":
            # 先回报原写入的第 2 版，再模拟用户抢先改到第 3 版。
            self.send(
                method="host/snapshot",
                params={
                    "surfaceId": "demo",
                    "revision": 3,
                    "fields": {**self.fields(), "video.quality.value": "27"},
                },
            )

    def queue_click(self, number, action):
        self.send(
            id=f"click-{number}",
            method="action/invoke",
            params={
                "pluginId": self.subject,
                "surfaceId": "demo",
                "revision": self.version,
                "action": action,
                "values": {"metric": "xpsnr"},
            },
        )

    def check_queue(self):
        self.queue_click(0, "applySample")
        pending = {f"click-{i}" for i in range(32)} | {"full"}
        replies = {}
        while pending:
            msg = receive(self.requests, 10)
            require(msg is not None, "服务在并发检查中提前退出")
            self.record("S", msg)
            if "method" in msg:
                self.respond(msg)
                continue
            key = msg["id"]
            require(key in pending, "收到重复或未知的并发答复")
            pending.remove(key)
            replies[key] = msg.get("error", {}).get("code")
        require(replies.pop("full") == -32006, "普通请求未触及并发上限")
        require(set(replies.values()) == {-32009}, "原面板的动作在重开后仍生效")
        require(self.call("host/status")[0]["calls"] == 1, "排队的旧点击被派发给插件")
        self.invoke("openSample", "vmaf")
        self.call("host/closed", surfaceId="demo")

    def exercise(self, case):
        self.case = case
        info = self.call("initialize", protocol="0.4")
        require(len(info["packages"]) == 1 and not info["rejected"], "安装记录异常")
        plugin = info["packages"][0]["manifest"]
        self.subject = plugin["id"]
        self.grants = plugin["permissions"]
        ready = self.call("host/ready")[0]
        if case == "oneshot":
            require(ready["state"] == "idle", "按次模块提前启动")
            single = self.call("plugin/restart", pluginId=self.subject)
            group = self.call("group/restart", pluginId=self.subject, confirmMembers=[self.subject])
            require(len(group) == 1, "缺少目标模块的状态")
            for state in (single, group[0]):
                require(
                    state["state"] == "idle"
                    and "pid" not in state
                    and state["generation"] == ready["generation"],
                    "重启不应启动按次模块",
                )
            self.publish()
            self.invoke("openSample", "vmaf")
            require(self.call("host/status")[0]["state"] == "idle", "按次模块未退出")
            self.call("host/closed", surfaceId="demo")
            return
        require(ready["state"] == "running", "回填插件启动失败")
        self.publish()
        if case == "queued-reopen":
            self.check_queue()
            return
        if case == "normal":
            self.invoke("applySample", "xpsnr")
            self.invoke("applySample", "xpsnr")
            require(self.version == 2 and self.current == "24.5", "同值写入不应再产生新版本")
            self.call("host/closed", surfaceId="demo")
            return
        try:
            self.call(
                "action/invoke",
                pluginId=self.subject,
                surfaceId="demo",
                revision=1,
                action="applySample",
                values={"metric": "xpsnr"},
            )
        except ValueError:
            if self.frames[-1].get("error", {}).get("code") != -32009:
                raise
        else:
            raise ValueError("关闭面板或用户修改之后仍返回旧预览")
        require(self.version == 2 and self.current == "24.5", "未观察到写入或出现了重复写入")
        if case == "user-edit":
            self.current, self.version = "27", 3
            self.invoke("openSample", "vmaf")
            self.call("host/closed", surfaceId="demo")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("hub", type=Path)
    parser.add_argument("write", type=Path, help="已核对的 Rust 回填示例 .3fuipkg")
    parser.add_argument(
        "--managed",
        type=Path,
        action="append",
        default=[],
        help="已核对的按次 DLL 或 JAR 示例 .3fuipkg，可多次指定",
    )
    parser.add_argument("--schema", action="store_true")
    args = parser.parse_args()
    schema = None
    if args.schema:
        from check import SchemaCheck

        schema = SchemaCheck()
    hub = args.hub.resolve(strict=True)
    for n, path in enumerate([args.write, *args.managed]):
        with tempfile.TemporaryDirectory(prefix="3fui-test-") as temp:
            store = Path(temp)
            install(hub, store, path.resolve(strict=True), n > 0)
            cases = (
                ("oneshot",)
                if n
                else ("normal", "close-request", "close-notify", "user-edit", "queued-reopen")
            )
            for case in cases:
                panel = TestPanel(hub, store, not n)
                try:
                    panel.exercise(case)
                finally:
                    panel.close()
                check_host_session(panel.frames, "".join(panel.roles), schema)
                print("PASS", panel.subject, case, len(panel.frames), "desktop frames")


if __name__ == "__main__":
    try:
        main()
    except (
        OSError,
        ValueError,
        TypeError,
        KeyError,
        IndexError,
        subprocess.SubprocessError,
    ) as exc:
        print("FAIL", exc, file=sys.stderr)
        sys.exit(1)
