# 0.4 R4 参考实现

本目录维护试验用 hub、WinForms 适配器及其回归测试。插件开发者可以只读[协议](../PROTOCOL.md)，编写进程插件无需引入这些工程。不要把服务端实现链接到插件里。这里只提供源码。GPUI 桌面程序和可选的 CLR / JVM 运行器沿用配套 0.4 试验包。

## 服务与回归

在协议仓库根目录执行。Go 1.22 或更高版本，使用标准库。支持 Windows x64 和 Linux x64。已有 Go 工具链即可构建普通进程插件所需的服务。

```powershell
New-Item -ItemType Directory -Path out -Force | Out-Null
go -C reference/broker vet ./...
go -C reference/broker test -count=1 ./...
go -C reference/broker build -trimpath -buildvcs=false -o ../../out/hub.exe .
```

```sh
mkdir -p out
go -C reference/broker vet ./...
go -C reference/broker test -count=1 ./...
go -C reference/broker build -trimpath -buildvcs=false -o ../../out/hub .
```

- [双向 RPC](broker/rpc.go) 让面板关闭、快照按序处理，普通并发名额满时仍能更新状态。
- [回调](broker/callbacks.go) 和 [事件](broker/lifecycle.go) 按本次打开的面板、版本和插件实例核对状态。内部生命周期编号不进入协议。
- [组恢复](broker/hub.go) 只为按次模块解除暂停，下一次点击才启动。
- [回归](broker/revision_test.go) 在本地模拟迟到确认、排队期间面板重开、同值与归一化文本、其他来源写入、空闲组恢复和并发名额耗尽。原有测试还会启动自带夹具子进程并检查清理。

## 真实服务联调

按[第 4 章](../docs/04-examples.md)构建 Rust 回填示例并打包。只将自己构建或已核对的服务和示例交给[联调工具](../tools/verify_service.py)。它会在全新临时目录检查、安装、核对摘要并启用指定的示例，验证同值回填、关闭、用户修改及旧结果处理。满载测试会在一次写入等待确认时再排队 31 个点击，复用面板标识和版本重开，检查旧动作全部被拒且新点击成功。退出时清理本次存储。默认的 `tools/check.py` 只读资料。

```powershell
python -B tools/verify_service.py out/hub.exe out/write.3fuipkg
```

测试共享按次模块时，先按[第 6 章](../docs/06-runtime.md)生成两个安装包，确保 `out/hub.exe` 同级已有试验包里的 `dotnet` 与 `jvm` 目录，并设置 JAVA_HOME。可以只传其中一个 `--managed`。已安装 jsonschema 4.x 时可加 `--schema`。

```powershell
python -B tools/verify_service.py out/hub.exe out/write.3fuipkg --managed out/dotnet.3fuipkg --managed out/java.3fuipkg --schema
```

## WinForms 适配器

使用 Windows、.NET 10 或更高 SDK 和 Ext SDK 2.7 源码。默认在协议仓库旁查找 `FFmpegFreeUI-API-Extended-Edition/FFmpegFreeUI.Ext.PluginSdk`。其他布局可用 `-p:ExtSdkDir=绝对路径` 指定包含 SDK 工程的目录。

```powershell
dotnet build reference/winforms/ProtocolHost.csproj -c Release
dotnet run --project reference/winforms.tests/ProtocolHost.Checks.csproj -c Release
```

[注册与预览检查](winforms.tests/Program.cs)使用大小写不敏感的注册表核对点号、大小写、局部失败清理和后续注册。另检查回填后指标变化、面板版本和回复指标。这组测试不创建桌面窗口。

需要连接真实桌面时，先关闭试验副本，将 `reference/winforms/bin/Release/net10.0-windows10.0.17763.0/ProtocolHost.3fui.dll` 放入试验副本的 `winforms/Plugin`。保留宿主配套的 Ext DLL。把新 hub 分别部署到试验副本的 `tools`、`winforms/portable`、`gpui/portable`，两个 portable 目录都要有 [catalog.json](../protocol/catalog.json)。不要覆盖用户的安装登记、包目录或选项。原试验包的校验清单对应旧二进制，替换后请使用匹配 R4 的整包运行整包验收。

适配器使用[原工程的许可](winforms/LICENSE.txt)。正式 3FUI、LakeUI、GPUI 和其他组件各自适用原有条款。
