# 06　可选运行器、单插件重启与故障处理

**直接编译成独立程序的插件可以跳过本章。** Rust、Go 或其他语言只需实现标准流消息。为节省多个托管程序分别启动运行时的开销，可信的 .NET 和 Java 模块还可以选用各自的加载器。宿主界面进程、hub 和托管运行器是不同的进程。

## 选择执行策略

| isolation.mode | 进程安排 | 适用场景 |
|---|---|---|
| `auto` | 当前保守地给每个托管插件分配独立运行器。普通可执行程序始终独立 | 初次开发、未指定策略 |
| `dedicated` | 一插件一进程 | 需要强制回收单个插件、涉及重型原生依赖或外部编码器 |
| `shared` | 使用同一种运行时的共享进程，CLR 和 JVM 分开 | 来自可信来源、生命周期可控的小模块 |
| `grouped` | 运行时相同且 group 相同才共用进程 | 希望限制互相影响的范围。须指定 group，如 media |

实际策略可以由 `hub -root STORE policy` 覆盖，以 list 或 host/status 为准。进程划分不提供操作系统安全沙箱。不能仅凭权限清单放心加载未知 DLL 或 JAR。

## 托管入口

| 必需项 | .NET | Java |
|---|---|---|
| 清单 | [dotnet.json](../examples/manifests/dotnet.json) | [java.json](../examples/manifests/java.json) |
| 运行时与入口 | dotnet、sample.dll、Demo.Worker | jvm、sample.jar、demo.Worker |
| 类型 | 公开无参类，实现 IDisposable | 公开无参类，实现 AutoCloseable |
| 消息函数 | `string[] Receive(string frame)` | `String[] receive(String frame)` |
| 可选后台发送 | `void Connect(Action<string> send)` | `void connect(Consumer<String> send)` |
| 释放 | `Dispose()` | `close()` |

两者 entry.type 都是 managed，transport 为 stdio。运行器收到的是带路由信息的进程消息，传给模块的是一条原始 JSON-RPC 消息文本。方法返回零到多条消息，每个元素对应完整 JSON 文本，不能返回多个拼在一起的帧。没有消息时返回空数组。禁止自行写 stdout。

可选发送回调由运行器在进入消息循环前注入。后台线程可以用它主动发起请求，响应仍经 Receive 或 receive 返回。等待时不得阻塞当前模块的消息处理线程。停止前取消任务、断开回调、解除事件订阅。清理函数要能安全地重复调用。

## 构建示例

下列命令在审阅包根目录执行。编译成 DLL 的 VB.NET 和独立进程使用同一个 [Worker](../examples/vbnet/Program.vb)。

```powershell
dotnet build examples/vbnet/Sample.vbproj -c Release -p:OutputType=Library -o out/dotnet
python -B tools/pack.py examples/manifests/dotnet.json out/dotnet.3fuipkg --module out/dotnet/sample.dll
```

Java 示例使用 JDK 17 或以上版本和 Gson 2.13.2。编译时可直接引用配套 Windows 试验包中的 Gson。JAVA_HOME 必须指向 JDK 安装根目录，运行时也要让启动 3FUI 的进程继承此变量。

```powershell
$kit = 'D:\Lab\3FUI-0.4-r4-windows-x64'
$gson = Join-Path $kit 'tools\jvm\gson.jar'
New-Item -ItemType Directory -Force out/java | Out-Null
& "$env:JAVA_HOME\bin\javac.exe" --release 17 -encoding UTF-8 -cp $gson -d out/java examples/java/Worker.java
& "$env:JAVA_HOME\bin\jar.exe" --create --file out/sample.jar -C out/java .
python -B tools/pack.py examples/manifests/java.json out/java.3fuipkg --module out/sample.jar
```

按 [第 1 章](01-quickstart.md) 为每个包建立单独测试存储，核对 ID 和摘要。使用 [host_demo.py](../tools/host_demo.py) 联调模块。[replay.py](../tools/replay.py) 仅用于独立程序。实际服务需有对应 dotnet 或 jvm 目录。Windows 托管示例运行器依赖 .NET 10 或 Java 17+，VB 桌面程序还需 .NET 11 Windows Desktop Runtime。

**本包的两个托管示例默认独占且按次运行。** 如需复查共享重启，配套的 Windows 试验包已有同一运行时的一对常驻 A/B。先退出试验宿主，在该试验包根目录用 PowerShell 7.2+ 执行 `.\tools\Use-Sample.ps1 -Sample dotnet` 或 `.\tools\Use-Sample.ps1 -Sample java`。重新打开后分别预览一次，在插件设置里只重启 A，再各点一次。检查 A 的 generation 增加、内部计数回到 1，B 的 generation 保持不变且计数到 2。不要用同一个 ID 的两个版本模拟 A/B，它们会互相替换。

## 怎样单独重启 A

假设 A 与 B 确实共用同一进程。

1. 正常停止优先。服务停止向 A 投递新工作，发带 reason 和 graceMs 的 shutdown。A 取消自己启动的任务，结束并等待其子进程，释放资源，回复 null。服务再发 exit。
2. 运行器移除 A 的路由，释放 A 的实例和加载上下文。B 保持原有实例。新 A 取得新会话、重新握手和订阅。组内已没有其他模块时，空运行器也可能随之退出，不能依赖 PID 不变。
3. 如果模块抛出可捕获异常，运行器已经完成卸载，服务可以结束该路由并重新创建 A。若 A 卡死、无法确认卸载，服务将其标为 quarantined，停止投递，B 可继续工作。隔离不能保证立即释放 A 的线程、原生内存或子进程。
## 隔离后如何判断影响范围

0.4 的 `shared` 与 `grouped` 都支持 `group/restart`，前者按运行时共享，后者再区分组名。请使用 host/status 里的实际 group 键。例如 `dotnet:shared` 与 `jvm:shared` 属于两个组。独占进程和独立程序不支持该命令。

**当前失败响应**　当 A 已被隔离时，单独 restart 不会强杀共享进程，当前服务返回一般执行错误 `-32000`，没有专用受影响列表。查询 host/status，按 A 的 group 找到同组所有成员。注意区分以下三个集合。

| 集合 | 如何判断 | 用途 |
|---|---|---|
| 已启用且通过加载检查、登记在同组的成员 | host/status 中 group 相同，包含尚未唤醒和手动暂停的成员 | 0.4 的 `confirmMembers` 必须与这一集合完全相等，不能漏列、重列或多列。顺序不限 |
| 仍持有实例的成员 | 状态包含 pid，可能已经 quarantined | 这是当前进程可能真正影响的范围 |
| 仍有工作在执行的成员 | 0.4 的 calls 不能给出答案 | 需要桌面自己跟踪未完成的调用。插件未报告的后台工作仍然不可知 |

当前试验窗口只提供单插件操作。以下是桌面通道示例。实际执行前必须给出影响范围、核对成员并取得明确确认。只传正在运行的进程成员可能返回 `-32003`。

```json
{"jsonrpc":"2.0","id":"ui-group-1","method":"group/restart","params":{"pluginId":"org.example.dotnet-a","confirmMembers":["org.example.dotnet-a","org.example.dotnet-b"]}}
```

### 0.4 服务实际按什么顺序恢复

1. 先核对 confirmMembers，再按插件 ID 顺序取得所有目标的操作锁。已有动作可能让它等待。该过程没有锁定用户看到的 PID、任务或成员代际，弹窗期间开始的新工作可能已经改变情况。
2. 对每个仍有实例的健康成员先发 `shutdown(reason="group-restart")`。等各自的宽限期，成功后发 exit 并卸载。已隔离成员不能合作停止。宽限期按成员分别计算。
3. 如果共享进程仍存在，服务会强制结束该进程并等待退出。若仍无法退出，报告失败。没有其他路由的正常运行器本来就可能自行退出。
4. 对停止前仍有实例的成员以及请求所指定的目标，重置暂停与失败记录。R4 仅重新启动非 `oneshot` 成员。成功结果列出处理过的成员，包括恢复到 `idle` 的按次目标。中途某个成员启动失败会返回错误，之前的重建不会回滚，须重新查询 host/status。

| 操作前 | 成功后 |
|---|---|
| 隔离的 A | 重建实例，成功后 running，generation 增加 |
| 在线的 persistent B、已经唤醒的 lazy E | 两者都重建，调用计数从 0 开始，lazy 重新计时 |
| 尚未唤醒的 lazy C | 仍是 idle |
| 用户手动停止的 D | 仍是 paused |
| 被选为此次 group/restart 的按次目标 | 回到 idle，不启动进程、不分配新代际。下次有效点击才启动，见[按次重启会话](../host/03-restart-oneshot.jsonl) |
| 被选为此次 group/restart 的其他目标 | 即使原先没有实例，也会被尝试启动。未唤醒、已暂停行描述的是非目标成员 |
| 其他无实例成员，包括暂时 blocked 的成员 | 维持原状态，不因声明了 persistent 就必定拉起 |

**进程只剩隔离模块时**　隔离模块仍占路由，空运行器退出逻辑不会自动生效。本轮在 CLR 和 JVM 都观察到 B 停止后，A 仍处于隔离态且保留原 PID。未实现按“健康成员为零”自动回收。0.4 可以对受影响组明确确认后恢复，或在退出宿主时完成回收。不能把 session/ended 当成内存已释放的证据。

**确认窗口仍有竞态**　当前应用可以在确认后再次取状态，发现变化则中止。但读状态和执行命令之间还有时间差。与运行器实例绑定的确认、拒绝过期请求和无人受影响时的回收策略见 [第 7 章](07-decisions.md)。

宿主整体退出时仍要清理其拥有的运行器。共享进程的致命崩溃、进程级退出或严重内存问题可能影响同组全部插件。希望随时强制结束单个插件的场景应选择 dedicated。

早期 0.4 服务在整组重启时会立即拉起按次目标。R4 将它与单独 start 和 restart 的行为统一。完整的 confirmMembers 仍按登记成员核对，只有[第 7 章](07-decisions.md)讨论新的确认计划。

## 独立程序如何收尾

正常路径由插件自己管理子进程，服务等待确认和退出。异常退出、停止超时或插件漏关子进程时才需要兜底。Windows 使用 Job Object，Linux 使用进程组。插件应在完成握手后才启动子进程，不应依赖父进程退出后外部工作仍会继续。极早启动的子进程、主动脱离进程组的工具、服务被系统强杀及磁盘临时文件都不能保证完全回收。

最近一分钟内计入的失败累计达到三次时，服务会抑制后续自动启动。先检查本地 sessions.jsonl，再显式启动或重启。暂停与隔离含义不同，暂停可直接恢复，隔离表示旧模块仍未确认退出。

## 仅运行器维护者需要的内部约定

以下是试验版 hub 与托管运行器之间的实现细节，不属于普通插件公开接口。

- 服务为每个实例分配不透明 route。load 消息带 route、module、class、pluginId。运行器为实例创建独立队列和线程，以 loaded 返回同一路由，失败附 error。模块的身份不能由它自己的 JSON 字段指定。
- 双方用 `{"op":"frame","route":"R","frame":{"jsonrpc":"2.0","method":"exit"}}` 承载单个消息对象。外层不是普通插件需要输出的格式。当前每个模块的输入队列上限是 64 项，运行器会拒绝超过 1040000 个 UTF-8 字节的模块输出，以便为外层信封留出空间。
- unload 负责移除指定实例，unloaded 确认释放步骤结束。route-error 只针对该路由。quit 结束空运行器。运行器不能将 A 的迟到结果交给重新创建的 A。
- CLR 使用可回收 AssemblyLoadContext，JVM 使用 URLClassLoader。加载上下文的回收依赖插件释放引用。一次正常卸载不能证明没有内存泄漏。
