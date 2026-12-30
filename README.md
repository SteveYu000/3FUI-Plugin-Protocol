# 3FUI 可移植插件协议

[协议总览](PROTOCOL.md) · [三页图解](00-先读图解.pdf) · [Rust 快速入门](docs/01-quickstart.md) · [下载当前仓库 ZIP](https://github.com/SteveYu000/3FUI-Plugin-Protocol/archive/refs/heads/main.zip)

**通信协议 0.4 · 第 4 版审阅稿（R4）**

插件用清单声明控件位置、动作和权限，3FUI 负责绘制界面。用户操作后，插件通过标准输入输出收发 UTF-8 JSON-RPC 消息。同一份插件可以接入 VB / WinForms 和 Rust / GPUI 两种试验宿主。

以样本编码插件为例，宿主在质量值输入框右侧添加指标下拉框和按钮。用户选择 XPSNR 并点击按钮，插件收到质量值和指标，再返回本次快照的预览。当前示例不执行视频编码。

## 从哪里开始

| 目标 | 阅读入口 |
|---|---|
| 先了解方案 | [协议总览与 R4 修正](PROTOCOL.md) · [三页图解](00-先读图解.pdf) |
| 写第一个插件 | [01 快速入门](docs/01-quickstart.md) · [02 清单与布局](docs/02-manifest.md) · [03 插件 API](docs/03-plugin-api.md) |
| 编译、打包与回放 | [04 示例与验证](docs/04-examples.md) · [Rust](examples/rust) · [Go](examples/go) · [VB.NET](examples/vbnet) · [Java](examples/java) |
| 接入新宿主或维护运行器 | [05 桌面宿主](docs/05-host.md) · [06 运行器与故障处理](docs/06-runtime.md) |
| 构建修正版服务与 WinForms 适配器 | [参考实现与回归步骤](reference/README.md) · [真实服务检查工具](tools/verify_service.py) |
| 评审下一版设计 | [07 设计提案](docs/07-decisions.md) · [候选规则演算](proposal/examples.py) |

**离线阅读**　下载 ZIP 并解压，使用浏览器打开 `01-开发手册.html`。手册内可切换布局示意、逐条展开通信消息并对照源码。

## 不安装 3FUI 也能验证

在仓库根目录使用 Python 3.10 或更高版本运行以下命令。默认检查只用标准库，不会安装或启动插件。

```sh
python -B tools/check.py
```

如需按 JSON Schema 校验每个方法，在已安装 `jsonschema` 4.x 的 Python 环境中运行 `python -B tools/check.py --schema`。实际回放 Rust 插件的编译命令和预期输出见 [快速入门](docs/01-quickstart.md)。

- [能力目录](protocol/catalog.json)列出宿主字段、控件位置和预览提供者。
- [结构定义](schema)分别描述清单、能力目录、通用消息、插件通道和桌面通道。
- [插件会话](cases)和[桌面会话](host)各有独立的消息方向索引，便于逐帧核对请求与回复。

## 版本与反馈

R4 修正了面板关闭后迟到的写入确认、并发满额时的状态通知、WinForms 位置标识冲突、指标变化后的旧预览、按次插件整组重启和会话检查。**清单与握手仍使用 `0.4`**。已有试验包要更新 hub 和 WinForms 适配器，下载文档不会改变旧程序的行为。

第 1 至 6 章描述 R4 实现。第 7 章的编辑意图、布局、整组恢复计划和初始同步仍为提案。仓库提供可独立构建的 hub 和使用 Ext 2.7 的适配器。连接真实窗口或使用共享模块还需配套桌面程序或托管运行器。

欢迎在 [Issues](https://github.com/SteveYu000/3FUI-Plugin-Protocol/issues) 反馈。请注明章节或用例行号、触发条件与期望行为，提交前请移除个人路径、媒体信息和敏感配置。
