# 04　示例、回放和故障对照

## 选一个起点

| 目标 | 清单 | 源码入口 | 运行方式 |
|---|---|---|---|
| 只完成一次预览 | [minimal](../examples/manifests/minimal.json) | [Rust 最小版](../examples/rust/src/bin/minimal.rs) | 单次进程 |
| 订阅事件，反向核对参数 | [live](../examples/manifests/live.json) | [Rust 只读入口](../examples/rust/src/bin/live.rs) 和 [状态机](../examples/rust/src/interactive.rs) | 常驻进程 |
| 允许用户明确回填 24.5 | [write](../examples/manifests/write.json) | [Rust 回填入口](../examples/rust/src/bin/write.rs) 和同一个状态机 | 常驻进程 |
| 用 Go 做同样的最小预览 | [go](../examples/manifests/go.json) | [Go 标准库实现](../examples/go/main.go) | 单次进程 |
| 用 VB.NET 做最小预览 | [vb](../examples/manifests/vb.json) | [VB.NET 实现](../examples/vbnet/Program.vb) | 自包含 EXE |
| 用 DLL 或 JAR 做预览 | [dotnet](../examples/manifests/dotnet.json) 或 [java](../examples/manifests/java.json) | [同一 VB.NET 类](../examples/vbnet/Program.vb) 或 [Java 类](../examples/java/Worker.java) | 见 [第 6 章](06-runtime.md) |

这些示例的 ID 各不相同。先只启用一个，避免多个同名按钮。独立程序和托管模块使用相同的动作输入和预览结果。只有 live 和 write 示例订阅事件及改变按钮文本。所有程序都只处理预览，只有 write 能改动质量值。

## 不连接桌面宿主的完整回放

从解压后的根目录执行，以下命令使用 PowerShell。默认 Rust 输出在项目的 target 目录。若 Python 编码不是 UTF-8，可以先设置 `$env:PYTHONUTF8 = '1'`。

```powershell
python -B tools/check.py
cargo build --release --locked --manifest-path examples/rust/Cargo.toml --bins
$bin = 'examples/rust/target/release'
python -B tools/replay.py minimal "$bin/minimal.exe"
python -B tools/replay.py live "$bin/live.exe"
python -B tools/replay.py write "$bin/write.exe"
```

默认检查仅用 Python 标准库，覆盖常见清单错误、会话交互和 67 个故意构造的反例。输出中的 `PASS reject` 表示工具按预期拒绝了特定错误，最后一行 `PASS` 表示检查通过。若需要完整的 JSON Schema 验证，可在虚拟环境安装 `jsonschema` 4.x，再运行 `python -B tools/check.py --schema`。这会先检查五份结构文件自身，再叠加逐方法回包核验和另外 10 个反例，共 77 个。默认检查不能替代完整结构校验，二者都不代替宿主授权或实际渲染。

只检查自己的清单时给出文件路径，例如 `python -B tools/check.py --schema my-plugin/plugin.json`。要对照某个实际宿主的位置，可以追加 `--catalog PATH/portable/available.json`。WARN 提示方向回退或位置跳过，FAIL 会给出字段路径。0.4 原有 hub 的错误文字不会因本包更新而改变。

## 八个插件会话和四个桌面会话

每个 JSONL 文件都按一行一帧存放，方向不写入消息体。[索引](../cases/index.json) 给出逐行的 roles，其中 H 代表宿主发出，P 代表插件发出。回放工具把示例的插件端请求 ID 映射到实际编号，允许实现名称、PID 和错误文案不同。示例编号不是固定常量。

| 会话 | 帧数 | 看哪几行 |
|---|---:|---|
| [01 最小预览](../cases/01-minimal.jsonl) | 7 | 3、4 直接往返，不再读取 |
| [02 常驻只读](../cases/02-live.jsonl) | 15 | 2、3 订阅，7 收到点击，9、10 反向读取，12 返回预览 |
| [03 回填成功](../cases/03-write.jsonl) | 23 | 11、12 写入确认，14 仍返回 28，20 返回 24.5 |
| [04 用户中途改为 27](../cases/04-changed.jsonl) | 23 | 10 发现新版本，12 拒绝旧点击，20 新点击读到 27 |
| [05 写入被拒绝](../cases/05-refused.jsonl) | 17 | 12 返回过期错误，13 恢复按钮，14 回复原动作，没有再次写入 |
| [06 写入同值](../cases/06-same-value.jsonl) | 25 | 19、20 第二次写入 24.5，版本仍为 2 |
| [07 读取中停止](../cases/07-stop-read.jsonl) | 14 | 10 请求停止，11 结束原点击，12 确认停止，13 迟到的读取应被忽略 |
| [08 写入中停止](../cases/08-stop-write.jsonl) | 16 | 12 请求停止，13 告知写入结果未知，14 确认停止，15 迟到的确认不会触发重试 |

只回放一个用例时把第一个参数改为用例名，例如 `python -B tools/replay.py 05-refused "$bin/write.exe"`。01、02 和 03 分别是最小、常驻、回填的顺利路径。04 至 06 用于复查冲突与边界。07、08 是模拟的提前停止次序。回放工具会比较本示例的交互顺序与按钮文字。其他实现可以有不同的合法时序，改变行为时请同时调整用例。

桌面通道使用独立的 [D/S 方向表](../host/index.json)，记录内存面板和真实服务的往返。**两侧行号和请求 ID 不通用**。检查命令在 [第 5 章](05-host.md)。

| 桌面会话 | 帧数 | 要核对的结果 |
|---|---:|---|
| [01 正常回填](../host/01-desktop-write.jsonl) | 29 | 第 13 行先发布新快照，第 16 行按原点击预览 |
| [02 写入期间关闭](../host/02-close-during-write.jsonl) | 21 | 第 15 行关闭已确认，第 16 行迟到的写入确认不能恢复面板，第 17 行返回过期 |
| [03 按次模块重启](../host/03-restart-oneshot.jsonl) | 20 | 第 6、8 行均为空闲。第 12 行先正常退出，第 13 行仍能交付本次预览 |
| [04 拒绝旧快照](../host/04-stale-snapshot.jsonl) | 22 | 第 9 行拒绝第 1 版，第 16 行仍成功预览第 2 版的 27 |

[服务联调工具](../tools/verify_service.py)用全新的临时存储运行已核对的示例。它会实际启动程序，与默认的只读检查分开。构建与用法见[参考实现](../reference/README.md)。

## 怎么检查自己的插件

只改了插件 ID、显示名称或清单授权，动作和交互顺序仍与示例相同时，用 `--manifest` 把自己的 ID 和权限放入模拟握手。下面让最小程序按自己的清单接受回放。之后可将两个路径换成自己构建的程序和清单。

```powershell
python -B tools/replay.py minimal "$bin/minimal.exe" --manifest examples/manifests/minimal.json
```

如果已改变交互顺序，先用 `check.py` 离线检查一段完整的会话。下例核对 **一份清单、一份两端消息按时间合并的 JSONL、一串方向标记**。检查器只读文件，不会启动任何程序。

```powershell
python -B tools/check.py examples/manifests/minimal.json --session cases/01-minimal.jsonl --roles HPHPHPH
```

- 将路径换成自己的文件。H 是宿主发出，P 是插件发出。每行对应一个字母，通知和答复也算一行。不要把日志时间戳、H、P 或日志外壳写进 JSONL。
- 保留从 initialize 到 exit 的一次完整、正常关闭的**插件通道**会话。即便其中一次点击失败，仍要保留它的错误响应。异常断开的连接或多实例混排不适用于这个检查。
- 检查器会核对方向、请求配对、权限、版本、原点击快照及清理顺序。加 `--schema` 后还检查每个方法的字段和类型。它以随包示例的交互方式为准，例如要求握手的动作列表与清单一致，并检查同一面板版本对应的字段值。通过检查并不保证所有并发和异常情形都已覆盖。

**试着找一次错误**　将 [03-write.jsonl](../cases/03-write.jsonl) 复制为 `out/my-write.jsonl`，只把第 14 行的 `"crf":28` 改成 `"crf":24.5`。用 [write 清单](../examples/manifests/write.json)和[索引](../cases/index.json)里 03-write 的方向串检查副本，应看到 `第 14 行.result.intent.args.crf`，原因是点击时的质量值为 28。不要改动原始样本。

```powershell
$roles = (Get-Content -Raw cases/index.json | ConvertFrom-Json).'03-write'.roles
python -B tools/check.py examples/manifests/write.json --session out/my-write.jsonl --roles $roles
```

[边界检查](../tools/edge_checks.py)还对照了路径末尾点、保留设备名、前导零、写入后文本格式、迟到回包和两条通道的同名请求。可单独更改副本验证诊断。结构文件只负责一帧的格式，跨帧语义须由检查器或服务处理。

## 最容易踩的坑

| 做法 | 当前 0.4 行为 | 正确处理 |
|---|---|---|
| events、updateActions 或 writeFields 缺失就拒绝解析 | 真实只读握手可能省略空列表 | 缺省按 []。只读版不要报告或执行写操作 |
| 响应只带 `{"revision":2}` 或 null | 作为原动作的成功结果会被拒绝 | 先确认 set，再给原动作返回 intent |
| 28 写成 24.5 后，旧动作返回数字 24.5 | 服务报 `-32003`，但输入框已变为 24.5 | 返回原始数字 28 和旧 snapshotId，下一次动作使用新值 |
| 返回 `"crf":"28"` | 类型不匹配 | 将输入文本解析为数字 |
| 把 `criterion` 当作消息里的 values 键 | 取不到指标 | 按 `values.metric` 读值 |
| 删除显示条件后取消 mode 或 rate 读取权 | 服务拒绝打包 | 预览提供者仍要求三项读取权 |

## 其他语言的最小程序

Go 示例使用 Go 1.22 或更高版本，只依赖标准库。Windows 可按以下步骤构建，Linux 去掉 .exe 后缀并使用 --linux。

```powershell
New-Item -ItemType Directory -Force out | Out-Null
go -C examples/go build -o ../../out/go-sample.exe .
python -B tools/replay.py minimal out/go-sample.exe --manifest examples/manifests/go.json
python -B tools/pack.py examples/manifests/go.json out/go.3fuipkg --win out/go-sample.exe
```

VB.NET 示例使用 .NET 10 目标框架。下面生成 Windows x64 单文件，需要可用的 .NET SDK 及对应运行时包。

```powershell
dotnet publish examples/vbnet/Sample.vbproj -c Release -r win-x64 --self-contained true -o out/vb
python -B tools/replay.py minimal out/vb/sample.exe --manifest examples/manifests/vb.json
python -B tools/pack.py examples/manifests/vb.json out/vb.3fuipkg --win out/vb/sample.exe
```

## 连接真实服务

```powershell
python -B tools/pack.py examples/manifests/live.json out/live.3fuipkg --win "$bin/live.exe"
python -B tools/pack.py examples/manifests/write.json out/write.3fuipkg --win "$bin/write.exe"
```

按 [第 1 章](01-quickstart.md) 的流程为每个包分别建一个测试存储，核对并启用对应 ID。使用 `python -B tools/host_demo.py $hub $store` 运行预览。只有在明确选用 write 版的专用存储才追加 `--write`。该演示只修改内存中的模拟面板，期望看到下方这组核心值。工具会执行所选存储中的插件，请先核对可信来源。

```text
openSample  vmaf    snapshot 28    now 28    applied False
applySample xpsnr   snapshot 28    now 24.5  applied True
openSample  xpsnr   snapshot 24.5  now 24.5  applied False
```

需要核对桌面侧消息时可在 `host_demo.py` 命令末尾加 `--schema`。默认模式也会检查会话方向与配对。脚本不保存会话日志，hub 自身会写本地诊断记录。

回放核对插件如何回答。连接 hub 检查真实安装、进程、授权和消息校验。最后还要在两边的实际界面确认按钮位置、切换指标、用户修改值和关闭窗口。三种检查各有用途。
