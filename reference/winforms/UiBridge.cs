using System.Globalization;
using System.Text.Json;
using FFmpegFreeUI.Ext.PluginSdk;

namespace SharedProtocol;

// One dispatcher and one revision counter per real surface. Never block this
// dispatcher on an action: a plugin may call back before that action replies.
internal sealed class UiBridge : IDisposable
{
    readonly Control dispatcher = new();
    readonly Dictionary<string, long> generations = new();
    readonly Dictionary<string, Surface> surfaces = new();
    bool disposed;
    internal readonly Wire Wire;
    internal sealed class Surface
    {
        internal long Revision;
        internal Dictionary<string, string> Fields = new();
        internal string? Origin;
        internal List<Mount> Mounts = [];
    }
    public UiBridge()
    {
        _ = dispatcher.Handle;
        Wire = new Wire(Wire.Folder, a => { if (!disposed) dispatcher.BeginInvoke(a); }, Receive);
        Application.ApplicationExit += OnExit;
        AppDomain.CurrentDomain.ProcessExit += OnExit;
    }
    void OnExit(object? sender, EventArgs args) => Dispose();
    public void Dispose()
    {
        if (disposed) return;
        disposed = true;
        Application.ApplicationExit -= OnExit;
        AppDomain.CurrentDomain.ProcessExit -= OnExit;
        Wire.Dispose();
        if (!dispatcher.InvokeRequired) dispatcher.Dispose();
    }
    internal async void Start()
    {
        try { Wire.Log("ready", await Wire.Call("host/ready", new { })); }
        catch (Exception e) { Wire.Log("error", e.Message); }
    }
    internal Surface Add(string id, Mount m)
    {
        if (!surfaces.TryGetValue(id, out var s)) surfaces[id] = s = new();
        s.Mounts.Add(m);
        return s;
    }
    internal void Remove(string id, Mount m)
    {
        if (!surfaces.TryGetValue(id, out var s)) return;
        s.Mounts.Remove(m);
        if (s.Mounts.Count != 0) return;
        surfaces.Remove(id);
        if (!disposed) try { Wire.Notify("host/closed", new { surfaceId = id }); } catch (IOException) { }
    }
    internal void Publish(string id, Surface s, Dictionary<string, string> fields)
    {
        if (disposed || fields.Count == 0 || fields.All(kv => s.Fields.GetValueOrDefault(kv.Key) == kv.Value)) return;
        s.Fields = fields;
        s.Revision++;
        try
        {
            Wire.Notify("host/snapshot", new { surfaceId = id, revision = s.Revision, fields, origin = s.Origin });
            Wire.Log("snapshot", new { surfaceId = id, revision = s.Revision, origin = s.Origin });
        }
        catch (IOException e) { Wire.Log("offline", e.Message); }
    }
    object? Receive(string method, JsonElement args)
    {
        if (disposed) throw new InvalidOperationException("窗口已关闭");
        if (method == "broker/disconnected")
        {
            generations.Clear();
            foreach (var m in surfaces.Values.SelectMany(x => x.Mounts)) m.Reset(true);
            return null;
        }
        string plugin = args.GetProperty("pluginId").GetString()!;
        long gen = args.GetProperty("generation").GetInt64();
        if (method == "session/starting" || method == "session/ended")
        {
            if (method == "session/starting") generations[plugin] = gen;
            else if (generations.GetValueOrDefault(plugin) == gen) generations.Remove(plugin);
            else return null;
            foreach (var m in surfaces.Values.SelectMany(x => x.Mounts).Where(x => x.Id == plugin)) m.Reset(false);
            Wire.Log(method, args);
            return null;
        }
        if (!generations.TryGetValue(plugin, out var expected) || expected != gen)
            throw new InvalidOperationException("插件会话已结束");
        string surface = args.GetProperty("surfaceId").GetString()!;
        var s = surfaces[surface];
        var mounts = s.Mounts.Where(x => x.Id == plugin && !x.View.IsDisposed).ToArray();
        if (mounts.Length == 0) throw new InvalidOperationException("插件界面已卸载");
        var mount = mounts[0];
        var permissions = mount.Permissions;
        mount.Refresh();
        if (args.TryGetProperty("expectedRevision", out var r) && r.GetInt64() != s.Revision)
            throw new InvalidOperationException("参数已变化");
        switch (method)
        {
            case "host/parameters/get":
                var keys = args.GetProperty("fields").EnumerateArray().Select(e => e.GetString()!).ToArray();
                if (keys.Except(permissions.ReadFields).Any()) throw new InvalidDataException("未授权字段");
                Wire.Log("get", new { plugin, gen, surface, s.Revision });
                return new { revision = s.Revision, fields = keys.ToDictionary(k => k, k => s.Fields[k]) };
            case "host/parameters/set":
                var key = Bindings.HostKeys[2];
                var values = args.GetProperty("values");
                var text = values.GetProperty(key).GetString()!;
                if (!args.TryGetProperty("expectedRevision", out _) || permissions.WriteFields?.Contains(key) != true ||
                    values.EnumerateObject().Count() != 1 || s.Fields[Bindings.HostKeys[0]] != "crf" ||
                    s.Fields[Bindings.HostKeys[1]] != "crf" ||
                    !decimal.TryParse(text, NumberStyles.AllowDecimalPoint, CultureInfo.InvariantCulture, out var num) ||
                    num < 0 || num > 63) throw new InvalidDataException("禁止写入质量值");
                s.Origin = plugin;
                try
                {
                    mount.Apply(text);
                    mount.Refresh();
                    if (s.Fields[key] != text) throw new InvalidOperationException("控件未接受此值");
                }
                finally { s.Origin = null; }
                Wire.Log("set", new { plugin, gen, surface, s.Revision });
                return new { revision = s.Revision };
            case "host/ui":
                string id = args.GetProperty("id").GetString()!;
                if (permissions.UpdateActions?.Contains(id) != true) throw new InvalidDataException("未授权按钮");
                foreach (var m in mounts) m.Update(id, args.GetProperty("properties"));
                Wire.Log("ui", new { plugin, gen, surface, id });
                return null;
            default: throw new NotSupportedException(method);
        }
    }
}
