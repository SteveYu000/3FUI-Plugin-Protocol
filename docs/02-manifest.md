# 02　清单、权限和控件位置

清单说明插件需要哪些宿主能力、想访问哪些数据，以及控件放在哪里。最短路径是复制 [minimal.json](../examples/manifests/minimal.json)，先改自己的 ID、名称、入口和标签，再用 [check.py](../tools/check.py) 检查。

## 先分清四个名字

| 名字 | 含义 | 在哪一侧使用 |
|---|---|---|
| `params.video.quality.value` | 可以附加控件的位置 | 清单 `placements[].target` |
| `video.quality.value` | 宿主质量值字段 | 清单 `readFields`、点击快照和读写请求 |
| `criterion` | 插件自定义下拉框 ID，改名时同步修改引用 | 清单 `fields[].id`、布局和输入绑定 |
| `metric` | 样本服务的固定输入名 | 插件读 `params.values.metric`，返回 `intent.args.metric` |

```json
{
  "metric": { "field": "criterion" },
  "crf": { "host": "video.quality.value" }
}
```

这是 `actions[].inputs` 的内容。左侧为固定参数名，右侧为来源。`field` 引用本地字段，`host` 引用宿主字段。虽然都声明在 inputs 中，0.4 的宿主值仍放在 `params.fields` 字典里，不能从 `values.crf` 读取。

## 最小合法清单

下面各项都必须出现。按下列拼写声明成员。未定义的成员会导致服务拒绝整个包。请使用无 BOM 的 UTF-8，大小不超过 1 MiB，不得使用重复属性名或仅大小写不同的同名属性。

| 顶层成员 | 类型和约束 |
|---|---|
| `id` | 最长 80 字符的小写插件标识，如 `dev.example.quality.rust.minimal`。更换语言时沿用 ID 会替换同一个插件 |
| `name`、`version` | 非空名称、最长 64 字符的版本。建议 `1.0.0`。三个数字段和一个可选的 `-` 或 `+` 后缀。版本不能以点结束，`1.0.0-rc.` 无效 |
| `protocols` | 无重复字符串数组，包含 `"0.4"`。文档修订号 R4 不进入该字段 |
| `entry` | 进程或模块的入口，见下文 |
| `requires` | 必需能力名数组。内容来自 [能力目录](../protocol/catalog.json)。可为空数组，不能代替动作的 needs |
| `permissions` | 必须含 readFields、reviewJobs 两个数组。未使用时填空数组。其余权限可省略 |
| `fields` | 本地字段数组。当前支持 enum，每个 1 到 24 项，选项 ID 和标签分别唯一。default 必须是已有选项 ID |
| `actions` | 动作数组。每项含 id、label、needs、provider、inputs |
| `placements` | 最多 32 组。每组含 id、target、position、content。单组 1 到 4 个成员，每项只写一个 field 或 action，不能重复引用 |

字段、选项、动作和位置的本地 ID 使用 `^[A-Za-z][A-Za-z0-9_.-]{0,79}$`。同类 ID 在各自范围内唯一，区分大小写。位置身份由插件 ID 和位置 ID 两项共同确定。`org.a` 的 `b.x` 与 `org.a.b` 的 `x` 是两个位置，同一插件的 `Foo` 和 `foo` 也可并存。插件 ID 有独立规则，见 [清单结构](../schema/manifest.schema.json)。数组引用按大小写精确匹配。

## 预览提供者的必需条件

只要声明了 `ab-av1.sample/1` 的动作，下面这些条件就同时生效。**删除显示条件也不会减少必需读取项。**

| 位置 | 必须满足 | 缺少时怎样改 |
|---|---|---|
| `actions[i].provider` | `ab-av1.sample/1` | 试验服务只提供这一个预览提供者 |
| `actions[i].needs` | 包含 `jobs.review/1` | 即使已写在顶层 requires，也必须保留这里的声明 |
| `permissions.reviewJobs` | 包含 `ab-av1.sample/1` | 此项填提供者 ID，不能填能力名 |
| `permissions.readFields` | 同时包括 `video.quality.mode`、`video.quality.rate`、`video.quality.value` | 宿主需要判断 CRF 上下文，并向本次调用提供全部三项 |
| `inputs.metric.field` | 指向已声明的枚举，所有选项 ID 都必须属于 `vmaf`、`xpsnr` | 示例使用 `criterion`，名称可以改 |
| `inputs.crf.host` | 固定为 `video.quality.value` | 不要填位置 ID。inputs 只能有 metric 和 crf 两个键 |

`requires` 和 `needs` 都描述依赖，`permissions` 表示访问申请，握手里的 `grants` 才是本次会话获准的访问范围。看到 `parameters.write/1` 只说明服务支持写，不足以授权插件写入。

| 可选权限 | 有效值 | 约束 |
|---|---|---|
| `events` | `parameters.changed` | 还要发送订阅请求。冷启动触发另由 onEvents 决定 |
| `updateActions` | 清单中已有的动作 ID | 仅能改这些动作的文字、可用状态 |
| `writeFields` | 当前只有 `video.quality.value` | 必须同时授权读取。只有回填版使用 |

最小版直接读取点击快照，顶层 requires 只列 `fields.enum/1`、`ui.parameters/1`、`jobs.review/1`。常驻版还会主动调用 `parameters/get`，所以额外声明 `parameters.read/1`。**两个版本都要申请三项 readFields**。前者说明插件需要哪种接口，后者列出插件能看哪些数据。

**0.4 的写权限覆盖整个实例。** [write.json](../examples/manifests/write.json) 的 `applySample.needs` 列出了 `parameters.write/1`，说明这个动作依赖写接口。`openSample` 没有这项依赖，但 0.4 不检查“当前是哪一个按钮在写”。示例自行限定只有点“回填 24.5”才写。希望彻底禁止该示例写入，请选用 [live.json](../examples/manifests/live.json) 和对应的只读程序。按一次点击授权的设计见 [第 7 章](07-decisions.md)。

表中的三项可选权限在清单和 grants 中均可缺省。缺省按空数组处理，不能根据程序曾经获得过的授权补齐。试验工具给每种示例不同 ID，方便分别检查。日常插件应保持自己的 ID 稳定。

## 在哪里插入控件

```json
{
  "id": "qualityTools",
  "target": "params.video.quality.value",
  "position": "right",
  "fallback": ["below"],
  "order": 100,
  "visibleWhen": {
    "all": [
      { "field": "video.quality.mode", "eq": "crf" },
      { "field": "video.quality.rate", "eq": "crf" }
    ]
  },
  "content": [{ "field": "criterion" }, { "action": "openSample" }]
}
```

该位置先放指标下拉框，再放按钮。`visibleWhen.all` 全部条件都相等才显示。比较的是已授权字段的协议字符串，区分大小写。界面显示的 `-crf` 在消息中为 `crf`。省略 `visibleWhen` 或写 `{"all":[]}` 都恒真。非质量区域要求省略整个 visibleWhen，即使 all 为空也不能保留该对象。`order` 是有符号 32 位整数，默认 100。

| target | 候选位置 | 用途 |
|---|---|---|
| `params.video.quality.value` | right、left、below、above | 质量值输入框 |
| `params.video.quality.rate` | left、right | 质量参数名 |
| `params.video.quality.mode` | right、left | 控制方式 |
| `params.decoder.threads` | right、left、below、above | 解码线程数 |
| `params.trim.range` | above、below | 入点与出点区域 |
| `settings.plugin` | body | 设置页。复用同一字段会与行内选择联动 |

**先选方向，处理静态回退**　每个宿主根据本机实际能力判断 target，先试 position，再依次检查 fallback。候选项只改变同一个 target 的方向。目标不存在或没有任何可用方向时只跳过该组。非质量区域只能放字段，不能附加质量动作或 visibleWhen。实际能力以程序旁的 `portable/available.json` 为准。

**再按可用空间折行**　如果宿主支持 right，即使 `fallback` 为 `["above"]` 或完全省略，右边放不下时也不会重新选方向。VB 版会把同行放不下的组转入下方，GPUI 版使用原生 flex 布局。插件不要填像素坐标或依赖窗口缩窄后的位置。例如 VB 折到下方时，该组的逻辑位置仍是 right。`wrap` 指宿主布局行为，清单没有这个键。对比[现有差异](05-host.md)和[候选布局规则](07-decisions.md)。

**同一个动作出现多次**　`ui/update` 的定位范围为本插件、当前有效实例、面板、动作 ID。没有 placementId 这个选择器。同一面板上复用该动作的按钮会共同更新。想单独改变两处按钮时声明两个不同动作。不同面板的值和版本也要分开保存。

## 入口和生命周期

- `entry.type=process` 需要 `transport=stdio` 和 `programs` 平台映射。单平台可只交付实际构建的平台。Windows x64 使用 `win-x64` 和 .exe，Linux x64 使用 `linux-x64` 和 ELF，例如 `linux-x64/sample`。不使用 shell 拼接启动命令。
- `entry.type=managed` 使用 `runtime`、`module`、`class`，不再填写 programs。见 [第 6 章](06-runtime.md)。
- 可选 `isolation` 缺省为 `{"mode":"auto"}`。独立程序只接受 auto 或 dedicated。共享只适用于明确选择共享的托管模块。

| activation.mode | 第一次启动 | 停止时机 |
|---|---|---|
| `oneshot` | 用户执行动作 | 这次动作结束。不能配置非空 onEvents |
| `lazy` | 有效动作或声明的事件 | 空闲超时。未声明 activation 采用此模式 |
| `persistent` | 宿主就绪 | 手动停止、异常或应用退出 |

存在 activation 时 mode 必填。非空 `onActions` 限定哪些动作能冷启动，未提供或为空时任何已声明动作都可以。`onEvents` 必须是已申请事件的子集，不等于订阅。`idleTimeoutMs` 只用于 lazy，默认 300000，范围 250 到 86400000。手动停止后不会被事件或点击自动唤醒。

**persistent 和 onActions**　在第一次 host/ready 时，服务主动启动常驻实例，无需一次点击。实例正常运行时，onActions 也不限制哪些动作能用。异常退出后若仍允许重启、当前没有活动实例，点击才会经过 onActions 的冷启动筛选。它不能绕过 paused、blocked 或 quarantined。两个常驻示例已省略冗余的 onActions。事件唤醒另需非空 onEvents 和握手中的订阅，见 [第 3 章](03-plugin-api.md)。

## 包与安装

`.3fuipkg` 采用 ZIP，`plugin.json` 位于根目录。包内路径统一用 `/`，不超过 240 个 ASCII 字符。路径段允许字母、数字、加减号、下划线和非首尾的点。拒绝绝对路径、目录跳转、保留设备名、大小写重名、符号链接、特殊文件和声明了却未打包的入口。展开后每个文件最大 256 MiB，合计 512 MiB，最多 4096 项。例如 `dir./sample.exe`、`linux-x64/sample.` 和 `dir./sample.jar` 会被结构与工具同时拒绝。Linux 安装时设置选中程序的执行位。

`tools/pack.py` 用于随包单文件示例。带私有依赖的插件可以先组织好整个目录，再执行 `hub -root STORE pack DIR FILE.3fuipkg`。输出路径必须在输入目录之外。可用 `python -B tools/check.py path/to/plugin.json` 先查清单。若只拿到 `invalid action binding openSample`，优先核对本章的提供者条件表。

授权前核对来源、权限与内容摘要。程序以当前用户身份执行，协议授权只约束宿主提供的接口。摘要不能识别发布者，运行时也不提供系统沙箱。请只安装可信包。安装、切换版本及回滚命令见 [第 5 章](05-host.md)。
