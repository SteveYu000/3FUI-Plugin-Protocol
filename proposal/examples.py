"""第 7 章的候选规则演算。仅操作内存中的示例，不是 0.4 服务实现。"""

from dataclasses import dataclass, replace


@dataclass(frozen=True)
class Placement:
    order: int
    plugin: str
    placement: str
    side: str
    width: int

    @property
    def key(self):
        return self.order, self.plugin.encode("utf-8"), self.placement.encode("utf-8")


def choose(side, fallback, supported):
    return next((key for key in [side, *fallback] if key in supported), None)


def arrange(groups, budget):
    """宽度含组间间距。返回阅读顺序，折行列表尚未按单行可用宽度分行。"""
    rows = {k: [] for k in ("left", "right", "above", "below", "wrap")}
    full = set()
    for item in sorted(groups, key=lambda g: g.key):
        side = item.side
        if side in ("left", "right"):
            if side in full or item.width > budget:
                full.add(side)
                side = "wrap"
            else:
                budget -= item.width
        rows[side].append(item.placement)
    rows["left"].reverse()
    rows["above"].reverse()
    return rows


@dataclass(frozen=True)
class ActiveEdit:
    # 由宿主按真实操作建立。路由含当前连接、插件和代际，不能由插件自报。
    route: tuple
    invocation: str
    panel: str
    revision: int
    kind: str
    needs: frozenset
    writes: frozenset
    grants: frozenset
    user_requested: bool = True


def reserve(edit, route, invocation, panel, expected, current, fields, used):
    """只演算授权判定。真实服务还要以组锁串行化检查和占用，桌面仍须在 UI 线程复核。"""
    if edit is None or not edit.user_requested or edit.kind != "edit":
        return False
    if (route, invocation, panel) != (edit.route, edit.invocation, edit.panel):
        return False
    if "parameters.write/1" not in edit.needs or expected != edit.revision or current != expected:
        return False
    if not fields or not fields <= edit.writes & edit.grants:
        return False
    key = (route, invocation)
    if key in used:
        return False
    used.add(key)
    return True


@dataclass(frozen=True)
class Plan:
    runner: str
    epoch: int
    affected: tuple  # (pluginId,generation) 元组，排序后保存
    active_calls: int = 0
    jobs: int = 0


def ordinary_restart(plan, current, confirm, *, expired=False, used=False):
    """普通整组恢复。只展示提交条件，示例没有启动或终止进程。"""
    if expired or used or plan != current or tuple(sorted(confirm)) != current.affected:
        return -32042
    if current.active_calls or current.jobs:
        return -32043
    return 0


def reclaim(plan, quarantined, *, loading=False, unknown=False):
    return (
        len(plan.affected) == 1
        and plan.affected[0] in quarantined
        and not loading
        and not unknown
        and plan.active_calls == 0
        and plan.jobs == 0
    )


def expect(title, actual, expected):
    if actual != expected:
        raise ValueError(f"{title} | expected {expected!r}, received {actual!r}")
    print("PASS", title)


def layout_examples():
    groups = [
        Placement(100, "dev." + i.lower(), i, s, 80) for i, s in zip("ABCD", ["left", "right"] * 2)
    ]
    for width, left, right, wrap in [
        (320, "CA", "BD", ""),
        (160, "A", "B", "CD"),
        (80, "A", "", "BCD"),
    ]:
        rows = arrange(reversed(groups), width)
        expect(
            f"width {width}",
            tuple("".join(rows[k]) for k in ("left", "right", "wrap")),
            (left, right, wrap),
        )
    uneven = [replace(x, width=w) for x, w in zip(groups, [110, 70, 10, 90])]
    result = arrange(uneven[:3], 90)
    expect("no overtaking", (result["right"], result["wrap"]), (["B"], ["A", "C"]))
    expect("supported direction", choose("left", ["above"], {"left", "above"}), "left")
    expect("fallback when unsupported", choose("left", ["above"], {"above"}), "above")
    pair = [replace(x, side="above") for x in groups[:2]]
    expect("above visual order", arrange(pair, 0)["above"], ["B", "A"])
    pair = [replace(x, side="below") for x in groups[:2]]
    expect("below visual order", arrange(pair, 0)["below"], ["A", "B"])
    pair = [Placement(100, "dev.a", k, "right", 10) for k in ["alpha", "Zulu"]]
    expect("byte order", arrange(pair, 20)["right"], ["Zulu", "alpha"])


def write_examples():
    fields = frozenset({"video.quality.value"})
    route = ("local-1", "dev.a", 1)
    edit = ActiveEdit(
        route, "call-7", "A", 1, "edit", frozenset({"parameters.write/1"}), fields, fields
    )
    params = {
        "route": route,
        "invocation": "call-7",
        "panel": "A",
        "expected": 1,
        "current": 1,
        "fields": fields,
    }
    for title, record, delta in [
        ("event without an edit", None, {}),
        ("no user action", replace(edit, user_requested=False), {}),
        ("read-only action", replace(edit, kind="review"), {}),
        ("missing needs", replace(edit, needs=frozenset()), {}),
        ("no grant", replace(edit, grants=frozenset()), {}),
        ("no action permission", replace(edit, writes=frozenset()), {}),
        ("other panel", edit, {"panel": "B"}),
        ("other invocation", edit, {"invocation": "call-8"}),
        ("old generation", edit, {"route": ("local-1", "dev.a", 0)}),
        ("field outside scope", edit, {"fields": {"video.quality.mode"}}),
        ("changed revision", edit, {"current": 2}),
    ]:
        expect(title, reserve(record, used=set(), **{**params, **delta}), False)
    used = set()
    expect("first write", reserve(edit, used=used, **params), True)
    expect("replay", reserve(edit, used=used, **params), False)


def recovery_examples():
    a = ("A", 1)
    b = ("B", 2)
    group = Plan("run-1", 9, (a, b))
    expect("valid plan", ordinary_restart(group, group, [b, a]), 0)
    expect("missing member", ordinary_restart(group, group, [a]), -32042)
    expect("duplicate member", ordinary_restart(group, group, [a, b, b]), -32042)
    expect("expired plan", ordinary_restart(group, group, [a, b], expired=True), -32042)
    expect("changed epoch", ordinary_restart(group, replace(group, epoch=11), [a, b]), -32042)
    expect("different runner", ordinary_restart(group, replace(group, runner="run-2"), [a, b]), -32042)
    busy = replace(group, active_calls=1)
    expect("busy group", ordinary_restart(busy, busy, [a, b]), -32043)
    expect("healthy sibling", reclaim(group, {a}), False)
    sole = replace(group, affected=(a,))
    expect("only quarantined A", reclaim(sole, {a}), True)
    expect("new sibling loading", reclaim(sole, {a}, loading=True), False)
    expect("unknown work", reclaim(sole, {a}, unknown=True), False)


if __name__ == "__main__":
    layout_examples()
    write_examples()
    recovery_examples()
