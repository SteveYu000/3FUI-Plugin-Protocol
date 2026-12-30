"""把单文件样本与声明打成 .3fuipkg。只收录命令行明确给出的文件，不安装、不执行。"""

import argparse
import copy
import json
import sys
from pathlib import Path
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

from contracts import ROOT, check_manifest, load, need


def pack(manifest, dest, win=None, linux=None, module=None):
    data = copy.deepcopy(load(manifest, manifest=True))
    warnings = check_manifest(data, load(ROOT / "protocol" / "catalog.json"))
    for message in warnings:
        print("WARN", message)
    entry = data["entry"]
    files = {}
    if entry["type"] == "process":
        need(module is None and (win or linux), "entry", "独立程序需要 --win 或 --linux，可同时提供")
        targets = {}
        for rid, path in [("win-x64", win), ("linux-x64", linux)]:
            if path is None:
                continue
            need(rid in entry["programs"], "entry.programs", "清单没有 " + rid)
            target = entry["programs"][rid]
            targets[rid] = target
            need(target not in files, target, "平台入口路径不能冲突")
            files[target] = path
        entry["programs"] = targets
    else:
        need(module and not (win or linux), "entry", "托管模块只使用 --module")
        files[entry["module"]] = module
    need(dest.suffix.lower() == ".3fuipkg", "out", "使用 .3fuipkg 后缀")
    need(
        all(name.split("/")[0].casefold() != "plugin.json" for name in files),
        "entry",
        "入口不能占用 plugin.json",
    )
    for name in files:
        need(
            not any(other.casefold().startswith(name.casefold() + "/") for other in files),
            name,
            "文件名不能同时作为目录",
        )
    need(len({name.casefold() for name in files}) == len(files), "entry", "大小写路径冲突")
    raw = (json.dumps(data, ensure_ascii=False, indent=2) + "\n").encode("utf-8")
    need(len(raw) <= 1048576, "plugin.json", "清单过大")
    total = len(raw)
    for name, path in files.items():
        need(path.is_file() and not path.is_symlink(), str(path), "请输入普通文件")
        size = path.stat().st_size
        total += size
        need(0 < size <= 256 * 1024**2 and total <= 512 * 1024**2, name, "文件为空或超过大小限制")
        with path.open("rb") as stream:
            magic = stream.read(4)
        if (win and path == win) or (module and name.endswith(".dll")):
            need(magic.startswith(b"MZ"), name, "请检查 Windows 或 .NET 文件")
        if module and name.endswith(".jar"):
            need(magic.startswith(b"PK"), name, "请检查 JAR 文件")
        if linux and path == linux:
            need(magic == b"\x7fELF", name, "Linux 入口必须为 ELF")
    dest.parent.mkdir(parents=True, exist_ok=True)
    # x 模式拒绝覆盖现有文件。单文件示例不隐式收录目录内的其他数据。
    with dest.open("xb") as stream:
        try:
            with ZipFile(stream, "w", compression=ZIP_DEFLATED) as archive:
                archive.writestr("plugin.json", raw)
                for name, path in files.items():
                    info = ZipInfo(name)
                    info.create_system = 3
                    info.compress_type = ZIP_DEFLATED
                    info.external_attr = (0o100755 if entry["type"] == "process" else 0o100644) << 16
                    with archive.open(info, "w") as out, path.open("rb") as src:
                        while chunk := src.read(1024 * 1024):
                            out.write(chunk)
        except (OSError, ValueError, RuntimeError, KeyboardInterrupt):
            stream.close()
            dest.unlink()
            raise
    print(f"OK {dest.name} | {data['id']} | {', '.join(files)}")


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("manifest", type=Path)
    p.add_argument("dest", type=Path)
    for flag in ["win", "linux", "module"]:
        p.add_argument("--" + flag, type=Path)
    try:
        pack(**vars(p.parse_args()))
    except (ValueError, TypeError, KeyError, AttributeError, OSError) as exc:
        print("FAIL", exc, file=sys.stderr)
        sys.exit(1)
