# 01　从零跑通第一个 Rust 插件

**目标**　选择 XPSNR，点击“样本编码”，看到 CRF 28 的预览。本章只用点击消息里的数据。本文第 1 至 6 章均可对照 0.4 试验服务。第 7 章的候选接口不能发给 0.4。此时无需事件订阅、主动读值、共享运行器或图形界面。

## 1. 先看这三个入口

| 文件 | 你要找什么 |
|---|---|
| [minimal.json](../examples/manifests/minimal.json) | `placements` 让宿主在质量值右侧画出下拉框和按钮 |
| [minimal.rs](../examples/rust/src/bin/minimal.rs) | 接受握手、处理点击、响应停止。标准输入输出与预览数据转换在 [lib.rs](../examples/rust/src/lib.rs) |
| [01-minimal.jsonl](../cases/01-minimal.jsonl) | 完整的 7 行消息。每行一个 JSON 对象 |

先解压到新的短路径，打开终端并进入包含 `PROTOCOL.md` 的目录。以下命令以 PowerShell 7 和 Windows x64 为例。准备 Rust stable、Cargo 和 Python 3.10 或以上。Python 工具默认只用标准库。首次 Cargo 构建需要下载 Serde 依赖，已有缓存即可离线构建。

## 2. 不装 3FUI 也能跑

```powershell
python -B tools/check.py examples/manifests/minimal.json
cargo build --locked --release --manifest-path examples/rust/Cargo.toml --bin minimal
python -B tools/replay.py minimal examples/rust/target/release/minimal.exe
```

应看到 `PASS 01-minimal   7 frames`。Linux x64 的完整命令见第 4 步。如果自定义了 `CARGO_TARGET_DIR`，请相应调整路径。Windows 也可以用 `py -3` 代替 `python`。

回放工具扮演 3FUI，只会启动命令行明确指定的程序。它按方向发消息、读取真实回答，核对指标、快照和停止行为。它不安装插件。请只对自己编译或已核对的程序运行。

## 3. 逐行看这次交互

| 行 | 发起方 | 做了什么 |
|---|---|---|
| 1、2 | 宿主发请求，插件回答 | 宿主给出版本、身份和授权。插件确认 0.4，声明 `openSample` |
| 3、4 | 宿主发请求，插件回答 | 宿主附上质量值和选中指标。插件返回预览意图与相同的 `snapshotId` |
| 5、6 | 宿主发请求，插件回答 | `shutdown` 请求正常停止，插件清理后回复 `result: null` |
| 7 | 宿主发通知 | `exit` 没有请求 ID，插件退出进程，不再回包 |

一次点击中最容易混淆的是值的类型和名字。下方为字段摘录，完整帧见 [第 3、4 行](../cases/01-minimal.jsonl)。

```json
{"fields":{"video.quality.value":"28"},"values":{"metric":"xpsnr"}}
```

```json
{"kind":"job.review","provider":"ab-av1.sample/1","args":{"metric":"xpsnr","crf":28},"snapshotId":"s-dev.example.quality.rust.minimal:1:1"}
```

接收的是文本 `"28"`，返回的是数字 `28`。下拉框的本地 ID 是 `criterion`，插件按输入参数名 `metric` 取值。快照 ID 由宿主分配，按原值传回，不能按示例自己生成。

## 4. 打成独立安装包

```powershell
python -B tools/pack.py examples/manifests/minimal.json out/minimal.3fuipkg --win examples/rust/target/release/minimal.exe
```

打开生成的 ZIP 容器，会看到根目录 `plugin.json` 与 `win-x64/sample.exe`。工具仅保留传入的平台，实际名称取自清单。只打 Linux 包时换成 `--linux` 和对应 ELF 路径。已分别编译两个平台时可同时提供两个参数。工具拒绝覆盖同名输出，重复打包请换一个新文件名。

在 Linux x64 机器上使用下列等效命令。可执行文件需保留执行权限。选用 `--linux` 只决定打包哪个入口，不能把 Windows 程序转换成 Linux 程序。

```sh
python3 -B tools/check.py examples/manifests/minimal.json
cargo build --locked --release --manifest-path examples/rust/Cargo.toml --bin minimal
python3 -B tools/replay.py minimal examples/rust/target/release/minimal
python3 -B tools/pack.py examples/manifests/minimal.json out/minimal-linux.3fuipkg --linux examples/rust/target/release/minimal
```

## 5. 可选的真实服务联调

只验证消息时，完成第 2 步就够了。联调进程插件可按[参考实现](../reference/README.md)构建 R4 hub，或者使用已更新到 R4 的 **0.4 试验包**。早期试验包里的服务仍是修正前的版本。这里的 hub 是独立的协议服务，负责核对授权、启动插件和转发消息。正式版 3FUI 原有的 DLL 插件目录无法直接使用这些安装包。

| 配套文件 | 解压后的入口 | 用途 |
|---|---|---|
| `3FUI-0.4-r4-windows-x64.zip` | `tools/hub.exe` | Windows 命令行、VB 与 GPUI 两套试验窗口 |
| `3FUI-0.4-r4-linux-x64.tar.gz` | `./hub` | Linux 命令行联调 |

下例使用 Windows 试验包，在当前目录下新建一份专用存储。将 `$kit` 换成实际解压目录，注意应以包含 tools 的那一级为准。

```powershell
$kit = 'D:\Lab\3FUI-0.4-r4-windows-x64'
$hub = Join-Path $kit 'tools\hub.exe'
$store = Join-Path $PWD 'out\store-mini'
$file = Join-Path $PWD 'out\minimal.3fuipkg'
& $hub -root $store inspect $file
& $hub -root $store install $file
```

核对来源、ID、入口和权限。清单里的 ID 应为 `dev.example.quality.rust.minimal`，没有质量写权限。把下面的 `DIGEST` 替换成 inspect 返回的完整 `digest`。

```powershell
& $hub -root $store enable dev.example.quality.rust.minimal DIGEST
python -B tools/host_demo.py $hub $store
```

看到 VMAF 和 XPSNR 的预览结果以及 `PASS host demo` 即可。这里的参数面板在内存中模拟，服务和插件是实际进程。请为每个样本使用不同存储。

## 6. 在真实窗口看到按钮

使用独立试验副本，先关闭程序。把 `$store` 改成 `$kit\winforms\portable` 或 `$kit\gpui\portable` 的实际路径。先用 `& $hub -root $store list` 查看启用的示例。若原来的 `org.example.ab-sample` 已启用，运行 `& $hub -root $store disable org.example.ab-sample`，防止两份示例重复占位。再针对这个新存储执行第 5 步的 inspect、install、enable。

- VB 版运行 `winforms/FFmpegFreeUI.exe`，进入参数面板的“视频参数 | 质量”，设为 CRF，参数名为 -crf，质量值填 28。
- GPUI 版运行 `gpui/Quality.cmd`，它会带入测试参数。两份程序分别维护各自的存储。

切换指标再点击。应当能分别预览 VMAF 与 XPSNR。如果回放通过但窗口没有按钮，先看实际目录 `portable/available.json`、`protocol.jsonl` 中的 skip 和 `portable/sessions.jsonl` 中的启动记录。

接下来可读 [清单与布局](02-manifest.md) 或直接运行 [常驻和回填示例](04-examples.md)。
