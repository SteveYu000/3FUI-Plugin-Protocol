using System.Text;
using System.Text.Json;
using FFmpegFreeUI.Ext.PluginSdk;
using Anchors = FFmpegFreeUI.Ext.PluginSdk.ExtFFmpegFreeUIUiAnchors;

namespace SharedProtocol;

// The adapter is the only component that knows WinForms and Ext.
public sealed class Adapter : IExtFFmpegFreeUIPlugin
{
    public string Id => "lab.protocol.winforms";
    public string DisplayName => "通用插件协议试验";
    public void Initialize(IExtFFmpegFreeUIHost host)
    {
        UiBridge? bridge = null;
        try
        {
            if (host.ParameterInsertions is not { } slots || host.ControlFactory is not { } ui)
                throw new NotSupportedException("需要 Ext 2.7 参数行能力");
            if (!File.Exists(Path.Combine(Wire.Folder, "hub.exe"))) return;
            bridge = new();
            var plugins = new List<Bindings>();
            foreach (var b in Bindings.Load(host, slots, bridge.Wire))
            {
                try
                {
                    RegisterPlacements(slots, b.Plugin.Id, b.Items, (ctx, item) => new Mount(ui, ctx, b, item, bridge));
                    plugins.Add(b);
                }
                catch (Exception e)
                {
                    Wire.Log("skip", new { pluginId = b.Plugin.Id, reason = e.Message });
                    host.Log(ExtPluginLogLevel.Error, $"无法注册 {b.Plugin.Id} 的参数控件。", e);
                }
            }
            if (plugins.Count > 0)
                host.PluginSettings.RegisterPage(new ExtPluginSettingsPageExtension(_ => Settings(ui, plugins, bridge)));
            bridge.Start();
        }
        catch (Exception e)
        {
            bridge?.Dispose();
            Wire.Log("error", e.ToString());
            host.Log(ExtPluginLogLevel.Error, e.Message, e);
        }
    }

    // Ext 比较注册 ID 时忽略大小写。分别编码，避免点号边界和大小写碰撞。
    internal static string ExtensionId(string plugin, string placement) =>
        Convert.ToHexString(Encoding.UTF8.GetBytes(plugin)) + "." + Convert.ToHexString(Encoding.UTF8.GetBytes(placement));

    internal static void RegisterPlacements(IExtParameterInsertionRegistry slots, string plugin,
        IEnumerable<Resolved> items, Func<IExtPluginUiContext, Resolved, Mount> create)
    {
        var registered = new Stack<IDisposable>();
        try
        {
            foreach (var item in items)
            {
                if (item.Anchor == null) continue;
                var p = item.Placement;
                var mounts = new Dictionary<string, Mount>();
                var extension = new ExtPluginUiExtension(ExtensionId(plugin, p.Id), item.Anchor, ctx =>
                {
                    var mount = create(ctx, item);
                    mounts.Add(ctx.SurfaceId, mount);
                    return mount.View;
                })
                {
                    Order = p.Order,
                    Cleanup = ctx => { if (mounts.Remove(ctx.SurfaceId, out var mount)) mount.Dispose(); }
                };
                registered.Push(slots.RegisterControl(extension, Bindings.Direction(item.Edge),
                    p.Content.Length * 110 + (p.Content.Length - 1) * 8));
            }
        }
        catch
        {
            // Ext 作用域跟踪成功注册的句柄。失败时只撤销本插件已完成的注册。
            foreach (var handle in registered)
            {
                try { handle.Dispose(); }
                catch (Exception cleanup) { Wire.Log("cleanup.error", new { plugin, cleanup.Message }); }
            }
            throw;
        }
    }

    static Control Settings(IExtPluginControlFactory ui, List<Bindings> plugins, UiBridge bridge)
    {
        var page = ui.CreatePage();
        foreach (var b in plugins)
        {
            var items = b.Items.Where(item => item.Target.Id == Bindings.SettingsId);
            var section = ui.CreateSection(b.Plugin.Name);
            foreach (var r in items)
                foreach (var item in r.Placement.Content)
                {
                    var field = b.Fields[item.Field!];
                    section.AddLabel(ui.CreateLabel(field.Label));
                    var choices = ui.CreateHorizontalLayout(new() { Spacing = 8, Wrap = true });
                    foreach (var opt in field.Choices)
                    {
                        var btn = ui.CreateButton(opt.Label);
                        void Sync()
                        {
                            if (btn.Control.IsDisposed) return;
                            bool selected = b[field.Id] == opt.Id;
                            btn.Text = (selected ? "●  " : "○  ") + opt.Label;
                            btn.Tone = selected ? ExtControlTone.Primary : ExtControlTone.Default;
                        }
                        btn.Click += (_, _) => b.Set(field.Id, opt.Id);
                        b.Updated += Sync;
                        btn.Control.Disposed += (_, _) => b.Updated -= Sync;
                        Sync();
                        choices.Add(btn, 0, new() { Width = 130, Height = 32 });
                    }
                    section.AddLayout(choices);
                }
            var tools = ui.CreateHorizontalLayout(new() { Spacing = 8, Wrap = true });
            foreach (var (caption, verb) in new[] { ("重启此插件", "restart"), ("停止", "stop"), ("启动", "start") })
            {
                var ctl = ui.CreateButton(caption);
                ctl.Click += async (_, _) =>
                {
                    ctl.Enabled = false;
                    try
                    {
                        var result = await bridge.Wire.Call("plugin/" + verb, new { pluginId = b.Plugin.Id });
                        Wire.Log("control", result);
                        if (!ctl.Control.IsDisposed) ctl.Text = caption + " ✓";
                    }
                    catch (Exception e)
                    {
                        if (!ctl.Control.IsDisposed) MessageBox.Show(ctl.Control.FindForm(), e.Message, b.Plugin.Name);
                    }
                    finally { if (!ctl.Control.IsDisposed) ctl.Enabled = true; }
                };
                tools.Add(ctl, 0, new() { Width = 130, Height = 32 });
            }
            section.AddLayout(tools);
            page.AddSection(section);
            Wire.Log("settings", new { b.Plugin.Id });
        }
        return page.Control;
    }
}

internal sealed class Mount : IDisposable
{
    readonly Bindings bindings;
    readonly Resolved resolved;
    readonly IExtPluginUiContext context;
    readonly IExtBoxLayout row;
    readonly CancellationTokenSource lifetime = new();
    readonly List<Action> unbind = new();
    readonly List<Action> synchronize = new();
    readonly HashSet<Control> listening = new();
    readonly UiBridge bridge;
    readonly UiBridge.Surface? state;
    internal string Id => bindings.Plugin.Id;
    internal Permissions Permissions => bindings.Plugin.Permissions;
    readonly Dictionary<string, (IExtButton button, string label, bool enabled)> buttons = new();
    bool disposed, busy, syncing;
    internal Control View => row.Control;

    internal Mount(IExtPluginControlFactory ui, IExtPluginUiContext ctx, Bindings b, Resolved placement, UiBridge bridge)
    {
        this.bridge = bridge;
        bindings = b;
        context = ctx;
        resolved = placement;
        var group = placement.Placement;
        row = ui.CreateHorizontalLayout(new() { Spacing = 8 });
        View.Name = "protocol_" + group.Id;
        foreach (var item in group.Content)
        {
            IExtControl view;
            if (item.Field is string id)
            {
                var options = b.Fields[id].Choices;
                var menu = ui.CreateComboBox(options.Select(o => o.Label).ToArray());
                synchronize.Add(() =>
                {
                    int index = Array.FindIndex(options, o => o.Id == b[id]);
                    if (menu.SelectedIndex != index) menu.SelectedIndex = index;
                });
                menu.SelectedIndexChanged += (_, _) =>
                {
                    int next = menu.SelectedIndex;
                    if (!disposed && !syncing && next >= 0 && next < options.Length) b.Set(id, options[next].Id);
                };
                view = menu;
            }
            else
            {
                var command = b.Actions[item.Action!];
                var button = ui.CreateButton(command.Label, new() { Tone = ExtControlTone.Primary });
                buttons.Add(command.Id, (button, command.Label, true));
                button.Click += async (_, _) => await InvokeAsync(command, button);
                view = button;
            }
            view.Control.Name = "protocol_" + (item.Field ?? item.Action);
            row.Add(view, 1);
        }
        b.Updated += Sync;
        if (placement.Target.Scope == "quality") state = bridge.Add(ctx.SurfaceId, this);
        ctx.StateRestored += Changed;
        ctx.AnchorControl.VisibleChanged += Changed;
        View.HandleCreated += Changed;
        Sync();
        Wire.Log("mount", new { ctx.SurfaceId, group.Id, group.Target, placement.Edge });
    }
    void Sync()
    {
        if (disposed || View.IsDisposed) return;
        syncing = true;
        try { foreach (var apply in synchronize) apply(); }
        finally { syncing = false; }
        Changed(this, EventArgs.Empty);
    }

    void Watch(Control? ctl)
    {
        if (ctl == null || !listening.Add(ctl)) return;
        ctl.TextChanged += Changed;
        unbind.Add(() => ctl.TextChanged -= Changed);
        var evt = System.ComponentModel.TypeDescriptor.GetEvents(ctl)["SelectedIndexChanged"];
        if (evt?.EventType == typeof(EventHandler))
        {
            EventHandler handler = Changed;
            evt.AddEventHandler(ctl, handler);
            unbind.Add(() => evt.RemoveEventHandler(ctl, handler));
        }
    }
    Dictionary<string, string> ReadFields()
    {
        if (resolved.Target.Scope != "quality") return new();
        var Fields = Bindings.HostKeys;
        var quality = context.GetAnchorControl(Anchors.ParametersVideoQualityValue);
        var mode = context.GetAnchorControl(Anchors.ParametersVideoQualityMode);
        var rate = context.GetAnchorControl(Anchors.ParametersVideoQualityParameterName);
        Watch(quality);
        Watch(mode);
        Watch(rate);
        static string TextOf(Control? c) => c is not null && ExtPluginControlAccess.TryGetValue(c, out var v)
            ? v?.ToString()?.Trim() ?? "" : "";
        string[] modes = ["none", "crf", "vbr", "cqp", "cbr", "tpe"];
        var choice = mode is not null && ExtPluginControlAccess.TryGetProperty(mode, "SelectedIndex", out var index)
            && index is int ix && ix >= 0 && ix < modes.Length ? modes[ix] : "none";
        var fields = new Dictionary<string, string>
        {
            [Fields[0]] = choice,
            [Fields[1]] = TextOf(rate).TrimStart('-').ToLowerInvariant(),
            [Fields[2]] = TextOf(quality)
        };
        return fields;
    }
    bool VisibleFor(Dictionary<string, string> fields) =>
        resolved.Placement.VisibleWhen?.All.All(c => fields.GetValueOrDefault(c.Field) == c.Eq) ?? true;

    void Changed(object? sender, EventArgs e)
    {
        if (disposed || View.IsDisposed) return;
        var data = ReadFields();
        bool show = VisibleFor(data);
        if (row.Visible != show) row.Visible = show;
        if (state != null) bridge.Publish(context.SurfaceId, state, data);
    }
    internal void Apply(string text)
    {
        var ctl = context.GetAnchorControl(Anchors.ParametersVideoQualityValue);
        if (ctl == null || !ExtPluginControlAccess.TrySetValue(ctl, text))
            throw new InvalidOperationException("无法修改质量值");
    }
    internal void Refresh() => Changed(null, EventArgs.Empty);
    internal void Reset(bool offline)
    {
        foreach (var key in buttons.Keys.ToArray())
        {
            var (button, label, _) = buttons[key];
            if (button.Control.IsDisposed) continue;
            buttons[key] = (button, label, !offline);
            button.Text = label;
            button.Enabled = !busy && !offline;
        }
    }
    internal void Update(string id, JsonElement props)
    {
        if (!buttons.TryGetValue(id, out var b) || b.button.Control.IsDisposed) return;
        if (props.TryGetProperty("text", out var t)) b.button.Text = t.GetString()!;
        if (props.TryGetProperty("enabled", out var e)) b.enabled = e.GetBoolean();
        b.button.Enabled = b.enabled && !busy;
        buttons[id] = b;
    }
    internal static bool MatchesClick(JsonElement result, string plugin, string action, long clickedRevision,
        long currentRevision, string clickedMetric, string currentMetric) =>
        result.GetProperty("pluginId").GetString() == plugin &&
        result.GetProperty("action").GetString() == action &&
        result.GetProperty("revision").GetInt64() == clickedRevision &&
        result.GetProperty("finalRevision").GetInt64() == currentRevision &&
        (clickedRevision == currentRevision || result.GetProperty("applied").GetBoolean()) &&
        clickedMetric == currentMetric &&
        result.GetProperty("intent").GetProperty("args").GetProperty("metric").GetString() == clickedMetric;

    async Task InvokeAsync(CommandDef item, IExtButton button)
    {
        if (disposed || busy || state == null) return;
        Refresh();
        var fields = state.Fields;
        if (!VisibleFor(fields) || fields[Bindings.HostKeys[0]] != "crf" || fields[Bindings.HostKeys[1]] != "crf") return;
        long revision = state.Revision;
        var picks = new Dictionary<string, string> { ["metric"] = bindings[item.Inputs.Metric.Field!] };
        var surfaceId = context.SurfaceId;
        var token = lifetime.Token;
        busy = true;
        foreach (var b in buttons.Values) b.button.Enabled = false;
        try
        {
            var result = await bridge.Wire.Call("action/invoke", new { pluginId = Id, action = item.Id, surfaceId, revision, values = picks }, token);
            if (disposed || View.IsDisposed || !View.Visible || token.IsCancellationRequested) return;
            Refresh();
            bool applied = result.GetProperty("applied").GetBoolean();
            var value = result.GetProperty("intent").GetProperty("args");
            // 本地枚举选项变化不会递增质量面板的版本。写入成功也须核对指标。
            bool valid = MatchesClick(result, Id, item.Id, revision, state.Revision,
                picks["metric"], bindings[item.Inputs.Metric.Field!]);
            Wire.Log(valid ? "review" : "stale", new { surfaceId, revision, result });
            var detail = applied ? $"质量值已回填为 {state.Fields[Bindings.HostKeys[2]]}，未启动编码或入队。" : "已读取当前质量值，仅预览，未启动编码或入队。";
            MessageBox.Show(View.FindForm(), valid
                ? $"{result.GetProperty("implementation")}     ·     CRF  {value.GetProperty("crf")}     ·     {value.GetProperty("metric")}\n\n{detail}"
                : applied
                    ? "已确认回填。参数或评测指标已变化，预览已取消，请重新点击。"
                    : "参数或评测指标已变化，预览已取消，请重新点击。",
                item.Label + " · 请求预览", MessageBoxButtons.OK, MessageBoxIcon.Information);
        }
        catch (Exception ex) when (!disposed)
        {
            Wire.Log("error", ex.Message);
            if (!View.IsDisposed) MessageBox.Show(View.FindForm(), ex.Message, "无法预览", MessageBoxButtons.OK, MessageBoxIcon.Warning);
        }
        catch (Exception) when (disposed) { }
        finally
        {
            busy = false;
            if (!disposed && !View.IsDisposed) foreach (var b in buttons.Values) b.button.Enabled = b.enabled;
        }
    }
    public void Dispose()
    {
        if (disposed) return;
        disposed = true;
        if (state != null) bridge.Remove(context.SurfaceId, this);
        bindings.Updated -= Sync;
        context.StateRestored -= Changed;
        context.AnchorControl.VisibleChanged -= Changed;
        View.HandleCreated -= Changed;
        foreach (var remove in unbind) remove();
        lifetime.Cancel();
        lifetime.Dispose();
    }
}
