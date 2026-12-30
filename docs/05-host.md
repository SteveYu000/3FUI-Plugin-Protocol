# 05　桌面宿主如何接入

本章面向维护桌面程序的人。普通插件请读 [第 3 章](03-plugin-api.md)。宿主通道和插件通道使用同一种 JSON-RPC 外壳，但参与者、可调用的方法及部分同名方法的参数不同。[host_demo.py](../tools/host_demo.py) 给出了可执行的内存面板参考实现。

## 宿主连接

桌面应用启动 `hub -root STORE serve`。STORE 是这份应用独立管理的存储。用绝对路径定位可执行文件与存储路径。每个存储同时只允许一个服务写入。桌面端持续读取 stdout，按 id 分派响应，把真实控件访问安排到 UI 线程。等待插件结果时，UI 线程和标准流收包循环都不能阻塞。默认调用时限是 12 秒，停止宽限期 4 秒。若有需要，在 serve 前设置 `-timeout 12s -grace 4s`。

下表的“应用”指 VB / GPUI 或其他桌面程序，“服务”指 hub，均不代表第三方插件。

| 方向与方法 | 入参 | 成功结果 |
|---|---|---|
| 应用 → 服务 `initialize` 请求 | `{"protocol":"0.4"}` | protocol、platform、capabilities、packages、rejected |
| 应用 → 服务 `host/ready` 请求 | `{}`。先建立控件和回调分派 | 启动常驻插件，返回各插件当前状态数组。某个插件启动失败时其余项仍可工作 |
| 应用 → 服务 `host/snapshot` 通知 | surfaceId、revision、三项字符串字段组成的 fields，可选 origin | 更新快照。若需要错误反馈，也可作为带 ID 的请求，成功为 null |
| 应用 → 服务 `host/closed` 通知 | surfaceId | 清除对应快照和待投递的变化。也可发请求，成功为 null。插件不会收到该通知 |
| 应用 → 服务 `action/invoke` 请求 | pluginId、action、surfaceId、revision、values.metric | 经校验的预览结果与运行信息，见下一节 |
| 服务 → 应用 `host/parameters/get` 请求 | pluginId、generation、surfaceId、字段名数组 fields | revision 和 fields 字典。应当读取控件当前值 |
| 服务 → 应用 `host/parameters/set` 请求 | pluginId、generation、surfaceId、expectedRevision、values | 变化时先发布实际快照，再返回 revision。冲突时返回错误，不能覆盖用户输入 |
| 服务 → 应用 `host/ui` 通知 | pluginId、generation、surfaceId、动作 id、properties、可选 expectedRevision | 核对授权及有效版本后刷新本动作的实例 |
| 服务 → 应用 `session/starting` 通知 | pluginId、generation、pid | 为新实例登记路由。该通知本身不保证握手成功 |
| 服务 → 应用 `session/ended` 通知 | pluginId、generation、reason，可选 pid | 仅移除对应实例、清除旧覆盖。不要误清新一代会话 |
| 应用 → 服务 `host/status` 请求 | `{}` | 运行状态数组 |
| 应用 → 服务 `plugin/start`、`plugin/stop`、`plugin/restart` 请求 | pluginId | 单插件状态对象。oneshot 的 start / restart 解除暂停并返回 idle，下一次点击再启进程 |
| 应用 → 服务 `group/restart` 请求 | pluginId、完整的 confirmMembers 字符串数组 | 重建实例的状态数组。仅限共享运行器，见第 6 章 |
| 应用 → 服务 `shutdown` 请求，随后 `exit` 通知 | `{}` | 先等待 shutdown 的 null 确认，再通知退出。管道结束也会触发清理 |

`packages[]` 的 `manifest` 是服务解析并补过默认值的清单，`digest` 是小写的 64 位十六进制内容摘要，`policy` 是**实际策略对象**，可能被本地覆盖。`rejected` 为 `null` 或包含 pluginId、reason 的对象数组。以下是策略对象的两种写法。

```json
{"mode":"shared"}
{"mode":"grouped","group":"studio"}
```

### 状态和实例标识

状态对象包括 pluginId、group、state、generation、mode、isolation。`mode` 是激活方式，`isolation` 与上文 policy 的对象结构一致。`group` 是服务实际分组键。每当服务仍持有实例时，还会返回 pid、calls、subscribed，包括某些正在停止或隔离的实例。

**calls 是本代累计进入的动作数。** 它在调用发给插件之前就递增，成功和失败都不会扣减。`calls=3` 可能是三次都已完成。`calls=0` 也不能排除有模块后台任务。generation 属于单插件实例，PID 可能被多个模块共享或被系统复用。它们都不能单独代表运行器代际。

| state | 当前含义 | 宿主应如何处理 |
|---|---|---|
| `idle` | 没有活动实例，例如 lazy 尚未唤醒、oneshot 已结束或实例已丢失 | 可按激活条件启动 |
| `starting` | 分配进程或模块，尚未完成握手 | 不能根据 starting 通知宣称已运行 |
| `running` | 握手成功 | 可处理已授权工作，忙闲需另行判断 |
| `stopping` | 正在等待合作停止、退出或卸载 | 不重复启动 |
| `paused` | 手动停止，或曾隔离的实例已丢失而暂停标志仍在 | 用户主动 start / restart 可恢复 |
| `blocked` | 尝试启动时，最近一分钟仍累计至少三次计入的失败 | 显式 start / restart 清空失败记录。窗口期过后，下一次启动尝试会重新计算，状态不会按定时器自动刷新 |
| `quarantined` | 逻辑会话已失效，但共享模块仍可能占用线程、路由和资源 | 清理界面覆盖，不再向其投递。处理方式见第 6 章 |

### session/ended 为什么可能来两次

`reason` 是非空字符串。当前 0.4 可观察到以下值。宿主对新原因也应按该实例已失效处理。

| 原因 | 触发场景 |
|---|---|
| `stop`、`restart`、`idle`、`completed` | 主动停止、重启、空闲回收、一次性动作结束 |
| `timeout`、`group-restart`、`host-exit` | 动作超时后停止、组恢复、整个宿主退出 |
| `quarantined` | 共享模块失去响应或无法确认已卸载。此通知可以没有 pid |
| `process-exit`、`module-exit`、`failed` | 进程退出、运行器报告意外卸载、失败清理 |
| `module-rejected`、`handshake-rejected`、`lost during initialization` | 模块加载被拒、握手被拒或初始化中失联 |

同一代进入隔离时会收到 `session/ended(reason="quarantined")`，进程真正回收时可能再次通知，原因也可能是此前的 stop。在 CLR 和 JVM 测试中都见到了这个次序。清理要按 `(pluginId, generation)` 幂等执行。旧通知不得清掉新实例。同理，模块加载失败可能在 starting 通知之前结束。

## 怎样验证桌面通道

[host.schema.json](../schema/host.schema.json) 覆盖 17 个方法。`x-methods` 标明发起端为 desktop 或 hub，按请求 ID 选对应的成功结果，错误使用 failure。`packages[].manifest` 先查桌面视图。随包工具在启用 `--schema` 后还会对 0.4 清单应用 [manifest.schema.json](../schema/manifest.schema.json)。原有的 [plugin.schema.json](../schema/plugin.schema.json) 只处理插件侧消息。

[桌面会话](../host/01-desktop-write.jsonl) 来自内存面板、0.4 服务和 Rust 回填示例，PID 和摘要已替换。方向串中的 D 为桌面程序发出，S 为服务发出。按下列命令离线检查，用自己的会话时同时更换路径和方向串。`--schema` 需安装 jsonschema 4.x，省略后仍会核对方向、请求配对和预览快照。

```powershell
$roles = (Get-Content -Raw host/index.json | ConvertFrom-Json).'01-desktop-write'.roles
python -B tools/check.py --schema --host-session host/01-desktop-write.jsonl --roles $roles
```

| 操作 | 桌面会话行号 | [插件会话 03](../cases/03-write.jsonl) 行号 |
|---|---|---|
| 点击回填 | 7 | 7 |
| 反向读值和答复 | 10、11 | 9、10 |
| 写入，发布新快照，返回版本 | 12、13、14 | 11、12。插件看不到桌面内部的第 13 行 |
| 确认原动作，预览 28 | 16 | 14 |
| 下次预览 24.5 | 22 | 20 |

两条会话分别记录同一场景。行号用于定位，不能把两个通道的 ID 配成一对。真实程序中 UI 通知数量和先后还会受事件合并影响。

R4 检查器会跟踪会话代际、授权字段、每次打开的面板、各版已观察文本和写入确认。带 ID 的快照或关闭请求收到成功响应后才更新记录。拒绝旧快照的错误可合法出现在完整会话中。仅凭一条 `applied` 标记不能通过检查，必须有匹配的写入确认。同值写入允许沿用版本。

[写入途中关闭](../host/02-close-during-write.jsonl)时，桌面可能已经修改了控件。检查器允许保留迟到的确认作为历史记录，但不让它重建状态。[按次退出](../host/03-restart-oneshot.jsonl)时，`session/ended(reason="completed")` 可以早于该动作的桌面回复。已经发出的带版本按钮通知也可能晚于下一版快照到达，桌面按当前版本决定是否显示。离线检查不能证明插件内部的写入来自哪条线程。

## 同一次点击，两条连接上的数据不同

桌面端先把当前面板快照发给服务。一个 surfaceId 最多保留一个最新版本，当前服务最多保留 128 个面板。关闭面板必须发 host/closed。重复发布同版本同值可接受，旧版本或同版本不同值会被拒绝。VB 版为每个面板分配标识，GPUI 示例使用 `gpui.main`。实现新宿主时避免复用已关闭面板的标识。

R4 只允许 `host/snapshot` 建立面板。关闭后，已经排队的变化、原面板的在途回调和预览均不能用来重建它。即使桌面后来复用同一标识和版本，服务也会区分前后两次打开。服务收到点击时就记下本次打开的面板。排队期间若关闭重开，原点击直接返回 `-32009`，不会派发给新面板。面板生命周期标识仅在服务内部使用。插件通道仍然没有关闭通知。

两种面板状态消息按接收顺序处理。即使 32 个普通调用名额都被占用，关闭与快照仍生效。带 ID 的无效更新会返回错误，原有状态不动。通知仍没有成功或失败答复。桌面须继续处理回调和迟到消息。

```json
{"jsonrpc":"2.0","method":"host/snapshot","params":{"surfaceId":"A","revision":1,"fields":{"video.quality.mode":"crf","video.quality.rate":"crf","video.quality.value":"28"}}}
{"jsonrpc":"2.0","id":"ui-7","method":"action/invoke","params":{"pluginId":"dev.example.quality.rust.write","action":"applySample","surfaceId":"A","revision":1,"values":{"metric":"xpsnr"}}}
```

服务在另一条连接上向插件发送 action/invoke，补充 fields、snapshotId、invocationId，并使用自己的 RPC ID。插件只交付 `result.intent`。服务根据登记的身份和原始快照构造桌面侧结果。下方是桌面侧 result 的示意值。

```json
{
  "pluginId": "dev.example.quality.rust.write",
  "generation": 1,
  "pid": 4200,
  "number": 1,
  "action": "applySample",
  "implementation": "Rust",
  "revision": 1,
  "finalRevision": 2,
  "applied": true,
  "intent": {
    "kind": "job.review",
    "provider": "ab-av1.sample/1",
    "args": { "metric": "xpsnr", "crf": 28 },
    "snapshotId": "s-dev.example.quality.rust.write:1:1"
  }
}
```

- revision 来自点击时的快照，finalRevision 是服务接受动作结果时的面板版本。显示前仍要和当前控件版本及本次动作绑定的选项比较。下拉框的指标变化不会递增质量字段的 revision。即使 `applied=true`，从 XPSNR 切到了 VMAF 也要丢弃旧预览。已提交的质量值照常保留。
- `applied` 只表示服务记录到该实例最近一次确认的写入，其面板与版本匹配最终快照。服务在发出动作前清空记录，随后依据面板和写后版本判定。它没有把写入绑定到 invocationId，因此并发的后台写入也可能算进去。同值写入也可以为 true。不能用它证明用户触发了该写入或文本已变化。
- 返回错误时可能根本没有 applied 字段。若写入已确认，后续动作失败不会回滚。宿主应把“输入框是否已改变”和“预览是否成功”分开提示。
- 调用号 number 是实例内的动作序号。不能用它替代 generation、snapshotId 或 UI 状态版本。

## 控件更新必须回到面板线程

1. 用实际连接绑定插件身份。校验 pluginId、generation、surfaceId、动作或字段授权以及控件是否仍存活。
2. 先读控件最新值。仅允许 CRF 模式下对已获授权的质量值执行写入。版本不匹配就拒绝。
3. 在同一次 UI 调度中比较和修改，再次读取实际控件。变化时更新本地 revision，发布带 `origin=pluginId` 的新快照，再返回写入确认。服务不会把本次变更回送给来源插件。面板重新加载时不得倒退版本。R4 检查写后版本、实际数值、CRF 上下文和已提供的来源。仅有成功回包、却没有对应的已发布版本时，服务拒绝确认。
4. 取消挂载后解除事件订阅，忽略迟到的 UI 更新与预览。服务断连时清除无效会话，禁用无法执行的动作并给出原因。

### 回调错误和部分成功

| 发生位置 | 0.4 结果 |
|---|---|
| 服务先发现字段未授权、值不符合写入语法、超过 63、模式不支持 | `-32003` |
| 服务先发现会话失效、面板不存在、版本不匹配，或答复版本无效 | `-32009` |
| 已到达桌面，实际控件又变化或拒绝写入 | VB 与 GPUI 试验适配器将回调错误映射为 `-32003`。自建内存面板对过期版本返回 `-32009`。服务转交回调返回的错误 |
| 写入已确认，但插件把 24.5 当作原点击 28 的预览值 | 原动作被拒，`-32003`。此前的写入仍生效 |

**建议的界面处理**　按实际控件变化记录插件名、面板、写前文本、写后文本和版本。即便预览失败，也分别显示“Rust 回填示例已将质量值从 28 改为 24.5”和“预览未生成，返回值与点击时的质量值不一致”。若结果不明，先读取再报告。文字相同则显示“已确认，数值未变化”。

只有用户明确选择撤销、面板仍存在且文本和版本都等于写后记录时，宿主才可把旧值作为一次新编辑恢复，产生新版本并通知其他观察者。条件失效时提示已被后续编辑覆盖，不能强行还原。这是建议的交互，两个试验窗口尚未提供统一撤销功能。

## 布局的实现边界

| 情形 | 当前试验行为 | 插件可依赖的约定 |
|---|---|---|
| 同一目标、同一方向 | 两边先按 order 升序排序。VB 经 Ext 注册，比较注册插件和扩展标识时忽略大小写。GPUI 使用带插件 ID 的位置标识排序并区分大小写 | 需要先后关系时给出不同 order。同组内以 content 顺序为准 |
| 方向不受支持 | 两边按声明顺序选择第一个受支持的方向，无可用方向就跳过 | fallback 只表达方向偏好 |
| 支持右侧但空间不足 | VB 按可用宽度和行高换行，同方向后续项跟随移到下方。GPUI 按原生 flex 容器布局 | 不承诺跨宿主相同换行点、像素宽度或固定坐标 |
| 同动作挂载多处 | 更新在当前面板、本插件内按动作 ID 生效 | 独立状态必须用不同动作 ID。设置页的同一字段与参数行联动 |

**位置身份**　R4 的 WinForms 适配器把两个 ID 的 UTF-8 字节分别转为大写十六进制，再用点号连接。Ext 对注册标识忽略大小写，转换后仍能区分 `Foo` 和 `foo`，也不会混淆 ID 中的点号。某一插件的控件注册抛出异常时，适配器撤销它已完成的注册并继续处理下一个插件。这个内部标识不进入消息或用户选项。等 order 时的实际显示次序可能与旧适配器不同，明确的优先顺序仍用 order。

**候选统一规则**　四个方向均按靠近锚点优先，左右竞争同一宽度预算。分隔、溢出、动态文案与折行规则见 [第 7 章](07-decisions.md)。现有两个窗口仍使用上表中的本地实现。

## 设置由桌面端保存

桌面适配器拥有 `portable/data/<pluginId>/options.json`，从本地枚举字段 ID 映射到选项 ID。插件不需要直接读写文件。这里保存下拉框的选择，不保存宿主质量值、授权、按钮文字或实例编号。

```json
{"pluginId":"dev.example.quality.rust.live","values":{"criterion":"xpsnr"}}
```

- 启动时先按清单 default 初始化。只恢复匹配该插件 ID 的已知字段和有效选项。不可解析的内容退回默认值并记本地诊断。用户变更选择时桌面程序保存，写盘失败时内存中的值可能仍然有效。
- VB 版同一插件的设置单选框和当前已打开的各个参数面板共享选择，修改任一处会通知其余已绑定控件。新面板也会使用当前选择。每个面板的质量值、surfaceId、revision 仍然独立。
- GPUI 目前有一个主面板，设置与行内选择共享同一插件字段。两份桌面程序各有自己的 portable 目录，彼此不实时同步。
- 改用新字段 ID 不会自动迁移旧键。插件收到的仍是 `values.metric`。若只改动作参数名就会破坏提供者绑定。

## 安装与升级命令

所有命令都把 `-root STORE` 放在动词之前。变更安装记录、版本或策略前退出对应应用。设置里的单独停止不会释放整个存储锁。

| 命令 | 用途 |
|---|---|
| `hub -root STORE pack DIR FILE.3fuipkg` | 校验并创建包，不覆盖已有文件 |
| `hub -root STORE inspect FILE.3fuipkg` | 在暂存区检查清单、当前平台入口、权限和 digest，不执行插件 |
| `hub -root STORE install FILE.3fuipkg` | 新装或换版后默认停用。相同内容重复安装保留状态 |
| `hub -root STORE enable ID DIGEST` | 核对并批准检查过的内容，启用前和服务加载时重新校验 |
| `hub -root STORE list` | 查看当前 ID、版本、摘要、启用状态和有效策略 |
| `hub -root STORE policy ID grouped GROUP` | 设置运行器分组。auto、dedicated、shared 不带组名 |
| `hub -root STORE disable ID` | 停用当前安装，再次使用时可重新批准 |
| `hub -root STORE rollback ID` | 当前版和上一个留存版本互换，回滚后重新批准 |
| `hub -root STORE remove ID` | 只删除已停用且验证通过的包和上一版，保留用户设置 |

应用旁的 `portable/installed.json` 存放登记信息。程序文件在 `packages/<digest>/`，设置独立放在 `data/<pluginId>/options.json`。Windows 自包含程序在很长的可执行路径下可能无法正常启动，建议使用短目录。

内容 digest 不等于 ZIP 文件哈希。将常规文件按相对路径升序排列，路径以 / 分隔。对每个文件依次拼接路径的 UTF-8 字节、单个零字节、文件 SHA-256 的小写十六进制文本和 LF。最后计算拼接字节的 SHA-256，输出小写十六进制。该摘要用于核对内容，不能证明发布者身份。

现有官方及 Ext 的 `*.3fui.dll` 仍走 VB 版原加载器。旧 0.3 独立样本由试验服务按单次会话兼容，不允许主动调用 0.4 宿主 API。R4 的完整清单与插件会话检查面向 0.4。桌面通道对 0.3 清单只检查外层视图，并继续核对请求配对和原始预览。
