using System.Text.Json;
using System.Text.Json.Serialization;
using FFmpegFreeUI.Ext.PluginSdk;
using Anchors = FFmpegFreeUI.Ext.PluginSdk.ExtFFmpegFreeUIUiAnchors;

namespace SharedProtocol;

internal sealed record Option(string Id, string Label);
internal sealed record Field(string Id, string Type, string Label, string Default, Option[] Choices);
[JsonUnmappedMemberHandling(JsonUnmappedMemberHandling.Disallow)]
internal sealed record Source(string? Field, string? Host);
[JsonUnmappedMemberHandling(JsonUnmappedMemberHandling.Disallow)]
internal sealed record Inputs(Source Metric, Source Crf);
internal sealed record CommandDef(string Id, string Label, string[] Needs, string Provider, Inputs Inputs);
[JsonUnmappedMemberHandling(JsonUnmappedMemberHandling.Disallow)]
internal sealed record Condition(string Field, string Eq);
[JsonUnmappedMemberHandling(JsonUnmappedMemberHandling.Disallow)]
internal sealed record Filter(Condition[] All);
[JsonUnmappedMemberHandling(JsonUnmappedMemberHandling.Disallow)]
internal sealed record Reference(string? Field, string? Action);
internal sealed record Placement(string Id, string Target, string Position, Reference[] Content,
    string[]? Fallback = null, int Order = 100, Filter? VisibleWhen = null);
[JsonUnmappedMemberHandling(JsonUnmappedMemberHandling.Disallow)]
internal sealed record Permissions(string[] ReadFields, string[] ReviewJobs, string[]? WriteFields, string[]? UpdateActions, string[]? Events);
internal sealed record Manifest(string Id, string Name, string[] Protocols, JsonElement Entry, string[] Requires,
    Permissions Permissions, Field[] Fields, CommandDef[] Actions, Placement[] Placements);
internal sealed record HostField(string Id, string Type, string[]? Values);
internal sealed record FieldType(string Type, string[] Presentations);
internal sealed record Provider(string Id, string Intent, string Requires, JsonElement Args);
internal sealed record Target(string Id, string Label, string Scope, string[] Positions, string Presentation);
internal sealed record Catalog(string Protocol, string[] Capabilities, HostField[] HostFields,
    FieldType[] FieldTypes, Provider[] Providers, Target[] Targets);
internal sealed record Resolved(Placement Placement, Target Target, string Edge, string? Anchor);
internal sealed record State(string PluginId, Dictionary<string, string> Values);

internal sealed class Bindings
{
    public const string SettingsId = "settings.plugin";
    public const string ProviderId = "ab-av1.sample/1";
    public static readonly string[] HostKeys = ["video.quality.mode", "video.quality.rate", "video.quality.value"];
    public static readonly string[] Capabilities = ["ui.parameters/1", "ui.settings/1", "fields.enum/1", "jobs.review/1", "lifecycle/1", "events/1", "parameters.read/1", "parameters.write/1", "ui.update/1"];
    static readonly string Root = Path.Combine(AppContext.BaseDirectory, "portable");
    string StatePath => Path.Combine(Root, "data", Plugin.Id, "options.json");
    static readonly JsonSerializerOptions Json = new() { PropertyNamingPolicy = JsonNamingPolicy.CamelCase, WriteIndented = true, DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull };
    static bool IdOk(string id) => id is { Length: > 0 and <= 80 } && char.IsAsciiLetter(id[0]) &&
        id.All(c => char.IsAsciiLetterOrDigit(c) || "._-".Contains(c));
    static bool Supports(Target target, string[] capabilities)
    {
        string? scope = target.Id switch
        {
            "params.video.quality.value" or "params.video.quality.rate" or "params.video.quality.mode" => "quality",
            "params.decoder.threads" => "decoder",
            "params.trim.range" => "trim",
            SettingsId => "settings",
            _ => null
        };
        return scope != null && target.Scope == scope &&
            target.Presentation == (scope == "settings" ? "radio" : "select") &&
            capabilities.Contains(scope == "settings" ? "ui.settings/1" : "ui.parameters/1");
    }
    internal readonly Catalog Live;
    internal readonly Manifest Plugin;
    internal readonly Dictionary<string, Field> Fields;
    internal readonly Dictionary<string, CommandDef> Actions;
    internal readonly List<Resolved> Items = [];
    readonly Dictionary<string, string> values = new(StringComparer.Ordinal);
    public event Action? Updated;
    public string this[string field] => values[field];

    public void Set(string key, string value)
    {
        if (!Fields[key].Choices.Any(c => c.Id == value) || values[key] == value) return;
        values[key] = value;
        try { Save(StatePath, new State(Plugin.Id, values)); }
        catch (Exception e) { Wire.Log("state.error", e.Message); }
        Wire.Log("changed", new { field = key, value });
        Updated?.Invoke();
    }
    static void Save<T>(string path, T data)
    {
        Directory.CreateDirectory(Path.GetDirectoryName(path)!);
        string temp = path + ".new";
        File.WriteAllText(temp, JsonSerializer.Serialize(data, Json));
        File.Move(temp, path, true);
    }
    internal static ExtParameterPosition Direction(string edge) => edge switch
    {
        "left" => ExtParameterPosition.Left,
        "right" => ExtParameterPosition.Right,
        "above" => ExtParameterPosition.Above,
        "below" => ExtParameterPosition.Below,
        _ => ExtParameterPosition.None
    };
    static string? Anchor(IExtFFmpegFreeUIHost host, string id, string edge)
    {
        string? Find(string page, string name)
        {
            var controls = host.ParameterPanel.AvailableControls.Where(c => c.PageId == page && c.ControlName == name).ToArray();
            return controls.Length == 1 ? controls[0].AnchorId : null;
        }
        return id switch
        {
            "params.video.quality.mode" => Anchors.ParametersVideoQualityMode,
            "params.video.quality.rate" => Anchors.ParametersVideoQualityParameterName,
            "params.video.quality.value" => Anchors.ParametersVideoQualityValue,
            "params.decoder.threads" => Find("decoder", "MTB_CPU解码线程数"),
            "params.trim.range" => Find("trim", edge == "above" ? "MTB_入点" : "MTB_出点"),
            _ => null
        };
    }
    static Catalog Discover(IExtFFmpegFreeUIHost host, IExtParameterInsertionRegistry slots)
    {
        var contract = JsonSerializer.Deserialize<Catalog>(File.ReadAllText(Path.Combine(Root, "catalog.json")), Json)
            ?? throw new InvalidDataException("缺少能力目录");
        if (contract.Protocol != "0.4") throw new InvalidDataException("目录版本不兼容");
        var targets = new List<Target>();
        var features = contract.Capabilities.Intersect(Capabilities).ToArray();
        foreach (var target in contract.Targets)
        {
            if (!Supports(target, features)) continue;
            var valid = target.Positions.Where(edge =>
            {
                if (target.Id == SettingsId) return edge == "body";
                var name = Anchor(host, target.Id, edge);
                var direction = Direction(edge);
                return name != null && direction != ExtParameterPosition.None && slots.GetPositions(name).HasFlag(direction);
            }).ToArray();
            if (valid.Length > 0) targets.Add(target with { Positions = valid });
        }
        var live = contract with
        {
            Capabilities = features,
            HostFields = contract.HostFields.Where(f => HostKeys.Contains(f.Id)).ToArray(),
            Providers = contract.Providers.Where(p => p.Id == ProviderId && p.Intent == "job.review" &&
                p.Requires == "jobs.review/1" && features.Contains(p.Requires)).ToArray(),
            FieldTypes = contract.FieldTypes.Where(t => t.Type == "enum" && features.Contains("fields.enum/1")).ToArray(),
            Targets = targets.ToArray()
        };
        try { Save(Path.Combine(Root, "available.json"), live); }
        catch (Exception e) { Wire.Log("export.error", e.Message); }
        return live;
    }
    public static List<Bindings> Load(IExtFFmpegFreeUIHost host, IExtParameterInsertionRegistry slots, Wire wire)
    {
        var live = Discover(host, slots);
        var response = wire.Call("initialize", new { protocol = live.Protocol }, seconds: 15).GetAwaiter().GetResult();
        if (response.GetProperty("protocol").GetString() != live.Protocol) throw new InvalidDataException("代理协议不匹配");
        if (response.TryGetProperty("rejected", out var bad) && bad.ValueKind == JsonValueKind.Array)
            Wire.Log("blocked", bad);
        var result = new List<Bindings>();
        foreach (var package in response.GetProperty("packages").EnumerateArray())
        {
            try
            {
                var p = package.GetProperty("manifest").Deserialize<Manifest>(Json)
                    ?? throw new InvalidDataException("插件清单为空");
                result.Add(new Bindings(host, p, live));
            }
            catch (Exception e) { Wire.Log("skip", e.Message); }
        }
        return result;
    }
    Bindings(IExtFFmpegFreeUIHost host, Manifest m, Catalog live)
    {
        Live = live; Plugin = m;
        if (!IdOk(m.Id) || string.IsNullOrWhiteSpace(m.Name) || (!m.Protocols.Contains(live.Protocol) && !m.Protocols.Contains("0.3")) ||
           m.Requires.Except(live.Capabilities).Any() ||
           m.Permissions.ReadFields.Except(live.HostFields.Select(x => x.Id)).Any() ||
           m.Permissions.ReviewJobs.Except(live.Providers.Select(x => x.Id)).Any())
            throw new InvalidDataException("入口、协议版本或能力不匹配");
        Fields = m.Fields.ToDictionary(f => f.Id, StringComparer.Ordinal);
        Actions = m.Actions.ToDictionary(a => a.Id, StringComparer.Ordinal);
        foreach (var f in m.Fields)
        {
            if (!IdOk(f.Id) || string.IsNullOrWhiteSpace(f.Label) || f.Type != "enum" || !live.FieldTypes.Any(t => t.Type == f.Type) || f.Choices.Length is 0 or > 24 ||
               f.Choices.Any(c => !IdOk(c.Id) || string.IsNullOrWhiteSpace(c.Label)) || !f.Choices.Any(c => c.Id == f.Default) || f.Choices.Select(c => c.Id).Distinct().Count() != f.Choices.Length ||
               f.Choices.Select(c => c.Label).Distinct().Count() != f.Choices.Length)
                throw new InvalidDataException("选项或默认值无效 " + f.Id);
            values[f.Id] = f.Default;
        }
        foreach (var a in m.Actions)
        {
            var service = live.Providers.SingleOrDefault(p => p.Id == a.Provider) ?? throw new InvalidDataException("未知的样本服务");
            var allowed = service.Args.GetProperty("metric").GetProperty("values").EnumerateArray().Select(x => x.GetString()).ToArray();
            if (!IdOk(a.Id) || string.IsNullOrWhiteSpace(a.Label) || service.Args.GetProperty("crf").GetProperty("field").GetString() != HostKeys[2] ||
                a.Needs.Except(live.Capabilities).Any() || !a.Needs.Contains("jobs.review/1") ||
                a.Provider != ProviderId || !m.Permissions.ReviewJobs.Contains(a.Provider) ||
                a.Inputs.Crf.Host != HostKeys[2] || a.Inputs.Crf.Field != null ||
                a.Inputs.Metric.Host != null || a.Inputs.Metric.Field is not string id ||
                !Fields.TryGetValue(id, out var field) || field.Choices.Any(x => !allowed.Contains(x.Id) || x.Id is not ("vmaf" or "xpsnr")) ||
                HostKeys.Except(m.Permissions.ReadFields).Any())
                throw new InvalidDataException("不支持的动作绑定 " + a.Id);
        }
        if (m.Placements.Length > 32 || m.Placements.Select(x => x.Id).Distinct().Count() != m.Placements.Length)
            throw new InvalidDataException("位置 ID 重复或位置过多");
        foreach (var p in m.Placements.OrderBy(p => p.Order).ThenBy(p => p.Id, StringComparer.Ordinal))
        {
            if (!IdOk(p.Id) || p.Content.Length is 0 or > 4 || p.Content.Distinct().Count() != p.Content.Length ||
               p.Content.Any(r => (r.Field == null) == (r.Action == null) ||
                    (r.Field != null ? !Fields.ContainsKey(r.Field) : !Actions.ContainsKey(r.Action!))) ||
               (p.VisibleWhen?.All.Any(t => !m.Permissions.ReadFields.Contains(t.Field)) ?? false))
                throw new InvalidDataException("位置中存在未定义或越权的引用 " + p.Id);
            var target = live.Targets.SingleOrDefault(t => t.Id == p.Target);
            var edge = new[] { p.Position }.Concat(p.Fallback ?? []).FirstOrDefault(x => target?.Positions.Contains(x) == true);
            if (target == null || edge == null || (p.Content.Any(r => r.Field != null) &&
                !live.FieldTypes.Any(t => t.Presentations.Contains(target.Presentation))) || (target.Scope != "quality" &&
                (p.VisibleWhen != null || p.Content.Any(r => r.Action != null))))
            {
                Wire.Log("skip", new { p.Id, p.Target, reason = "位置不可用或上下文不匹配" });
                continue;
            }
            Items.Add(new Resolved(p, target, edge, Anchor(host, p.Target, edge)));
        }
        if (File.Exists(StatePath))
        {
            try
            {
                var state = JsonSerializer.Deserialize<State>(File.ReadAllText(StatePath), Json);
                if (state?.PluginId == m.Id && state.Values != null)
                    foreach (var pair in state.Values)
                        if (Fields.TryGetValue(pair.Key, out var field) && field.Choices.Any(c => c.Id == pair.Value))
                            values[pair.Key] = pair.Value;
            }
            catch (Exception e) { Wire.Log("state.error", e.Message); }
        }
        Wire.Log("load", new { m.Id, protocol = m.Protocols[0], values, placements = Items.Select(x => new { id = x.Placement.Id, target = x.Target.Id, position = x.Edge }) });
    }
}
