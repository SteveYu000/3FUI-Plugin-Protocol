using System.Text.Json;
using FFmpegFreeUI.Ext.PluginSdk;
using SharedProtocol;

static void Check(bool ok, string label)
{
    if (!ok) throw new InvalidOperationException(label);
    Console.WriteLine("PASS " + label);
}

static Resolved Item(string id) => new(
    new Placement(id, "params.video.quality.value", "right", [new Reference(null, "openSample")]),
    new Target("params.video.quality.value", "质量值", "quality", ["right"], "select"),
    "right", ExtFFmpegFreeUIUiAnchors.ParametersVideoQualityValue);

var registry = new TestRegistry();
void Register(string plugin, params string[] placements) =>
    Adapter.RegisterPlacements(registry, plugin, placements.Select(Item), (_, _) => throw new InvalidOperationException());

Register("org.a", "b.x");
Register("org.a.b", "x");
Register("dev.example", "Foo", "foo");
Check(registry.Keys.Count == 4, "dotted names and case-sensitive placement IDs");
var existing = registry.Keys.ToArray();
try
{
    Register("partial", "one", "two", "two");
    throw new InvalidOperationException("failed registration was accepted");
}
catch (ArgumentException) { }
Check(registry.Keys.SetEquals(existing), "rollback only the failed plugin");
Register("next", "one");
Check(registry.Keys.Count == 5, "registration continues");

static bool Show(bool applied, long final, long current, string selected, string resultMetric = "xpsnr")
{
    var result = JsonSerializer.SerializeToElement(new
    {
        pluginId = "demo", action = "demoAction", revision = 1, finalRevision = final, applied,
        intent = new { args = new { metric = resultMetric } }
    });
    return Mount.MatchesClick(result, "demo", "demoAction", 1, current, "xpsnr", selected);
}

Check(Show(false, 1, 1, "xpsnr"), "read-only preview");
Check(Show(true, 2, 2, "xpsnr"), "edited preview");
Check(Show(true, 1, 1, "xpsnr"), "same-value edit");
Check(!Show(true, 2, 2, "vmaf") && !Show(false, 1, 1, "vmaf"), "metric changed during action");
Check(!Show(true, 2, 3, "xpsnr") && !Show(false, 2, 2, "xpsnr"), "stale panel");
Check(!Show(true, 2, 2, "xpsnr", "vmaf"), "response metric differs");

sealed class TestRegistry : IExtParameterInsertionRegistry
{
    public readonly HashSet<string> Keys = new(StringComparer.OrdinalIgnoreCase);
    public ExtParameterPosition GetPositions(string anchorId) => ExtParameterPosition.Right;
    public IDisposable RegisterControl(ExtPluginUiExtension extension, ExtParameterPosition position, int preferredWidth)
    {
        if (!Keys.Add(extension.Id)) throw new ArgumentException("duplicate");
        return new Registration(() => Keys.Remove(extension.Id));
    }

    sealed class Registration(Action remove) : IDisposable
    {
        public void Dispose() => remove();
    }
}
