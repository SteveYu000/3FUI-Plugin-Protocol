using System.Collections.Concurrent;
using System.Diagnostics;
using System.Text;
using System.Text.Json;
using System.Threading.Channels;

namespace SharedProtocol;

// This file has no WinForms or SDK dependency. The CLI tests link it directly.
internal sealed class Wire : IDisposable
{
    readonly Process process;
    readonly ConcurrentDictionary<string, TaskCompletionSource<JsonElement>> pending = new();
    readonly Channel<string> queue = Channel.CreateBounded<string>(new BoundedChannelOptions(256) { SingleReader = true });
    readonly Action<Action> post;
    readonly Func<string, JsonElement, object?> handler;
    readonly Task input;
    int next, disposed, broken;
    static readonly object FileLock = new();
    public static readonly string Folder = Path.Combine(AppContext.BaseDirectory, "portable");
    public static void Log(string kind, object data)
    {
        try
        {
            lock (FileLock)
            {
                string path = Path.Combine(AppContext.BaseDirectory, "protocol.jsonl");
                if (File.Exists(path) && new FileInfo(path).Length >= 2 * 1024 * 1024) File.Move(path, path + ".1", true);
                File.AppendAllText(path, JsonSerializer.Serialize(new { kind, data }) + "\n");
            }
        }
        catch (IOException) { }
        catch (UnauthorizedAccessException) { }
    }
    public Wire(string root, Action<Action> post, Func<string, JsonElement, object?> handler, string? executable = null)
    {
        this.post = post;
        this.handler = handler;
        var start = new ProcessStartInfo(executable ?? Path.Combine(root, OperatingSystem.IsWindows() ? "hub.exe" : "hub"))
        {
            WorkingDirectory = root,
            UseShellExecute = false,
            CreateNoWindow = true,
            RedirectStandardInput = true,
            RedirectStandardOutput = true,
            RedirectStandardError = true,
            StandardInputEncoding = new UTF8Encoding(false),
            StandardOutputEncoding = Encoding.UTF8,
            StandardErrorEncoding = Encoding.UTF8
        };
        start.ArgumentList.Add("-root");
        start.ArgumentList.Add(root);
        start.ArgumentList.Add("serve");
        process = Process.Start(start) ?? throw new IOException("无法启动协议服务");
        process.ErrorDataReceived += (_, e) => { if (e.Data != null) Log("hub", e.Data); };
        process.BeginErrorReadLine();
        input = Task.Run(WriteLoop);
        _ = Task.Run(ReadLoop);
    }
    void Disconnect(Exception e)
    {
        if (Interlocked.Exchange(ref broken, 1) != 0) return;
        queue.Writer.TryComplete();
        foreach (var kv in pending) kv.Value.TrySetException(e);
        if (disposed == 0)
        {
            Log("offline", e.Message);
            try { post(() => handler("broker/disconnected", default)); } catch (InvalidOperationException) { }
        }
    }
    async Task WriteLoop()
    {
        try
        {
            await foreach (var line in queue.Reader.ReadAllAsync()) await process.StandardInput.WriteLineAsync(line);
        }
        catch (Exception e) { Disconnect(e); }
        finally { try { process.StandardInput.Close(); } catch (Exception) { } }
    }
    async Task ReadLoop()
    {
        try
        {
            while (await process.StandardOutput.ReadLineAsync() is string line)
            {
                if (line.Length > 1_048_576) throw new InvalidDataException("帧过大");
                var frame = JsonSerializer.Deserialize<JsonElement>(line);
                if (frame.GetProperty("jsonrpc").GetString() != "2.0") throw new InvalidDataException("RPC 版本错误");
                string? key = frame.TryGetProperty("id", out var id) ? id.GetString() : null;
                if (frame.TryGetProperty("method", out var method))
                {
                    var name = method.GetString()!;
                    var args = frame.GetProperty("params");
                    post(() => Dispatch(key, name, args));
                }
                else if (key != null && pending.TryRemove(key, out var ready))
                {
                    if (frame.TryGetProperty("error", out var error))
                        ready.TrySetException(new IOException(error.GetProperty("message").GetString()));
                    else if (frame.TryGetProperty("result", out var result)) ready.TrySetResult(result);
                    else ready.TrySetException(new InvalidDataException("响应缺少 result"));
                }
            }
            Disconnect(new EndOfStreamException("协议服务已退出"));
        }
        catch (Exception e) { Disconnect(e); }
    }
    void Dispatch(string? id, string method, JsonElement args)
    {
        if (disposed != 0 || broken != 0) return;
        try
        {
            var result = handler(method, args);
            if (id != null) Send(new { jsonrpc = "2.0", id, result });
        }
        catch (Exception e)
        {
            Log("reject", new { method, e.Message });
            if (id != null) try { Send(new { jsonrpc = "2.0", id, error = new { code = -32003, message = e.Message } }); } catch (IOException) { }
        }
    }
    void Send(object packet)
    {
        if (broken != 0 || !queue.Writer.TryWrite(JsonSerializer.Serialize(packet)))
            throw new IOException("协议服务离线或请求过多");
    }
    public void Notify(string method, object data) => Send(new { jsonrpc = "2.0", method, @params = data });
    public async Task<JsonElement> Call(string method, object data, CancellationToken token = default, int seconds = 30)
    {
        var id = "ui-" + Interlocked.Increment(ref next);
        TaskCompletionSource<JsonElement> reply = new(TaskCreationOptions.RunContinuationsAsynchronously);
        pending[id] = reply;
        try
        {
            Send(new { jsonrpc = "2.0", id, method, @params = data });
            return await reply.Task.WaitAsync(TimeSpan.FromSeconds(seconds), token).ConfigureAwait(false);
        }
        finally { pending.TryRemove(id, out _); }
    }
    public void Dispose()
    {
        if (Interlocked.Exchange(ref disposed, 1) != 0) return;
        try
        {
            if (!process.HasExited)
            {
                Call("shutdown", new { }, seconds: 10).GetAwaiter().GetResult();
                Notify("exit", new { });
            }
        }
        catch (Exception e) { Log("shutdown", e.Message); }
        queue.Writer.TryComplete();
        try
        {
            if (!process.WaitForExit(2500)) { process.Kill(true); process.WaitForExit(1500); }
            input.Wait(500);
        }
        catch (InvalidOperationException) { }
        catch (System.ComponentModel.Win32Exception e) { Log("shutdown", e.Message); }
        process.Dispose();
    }
}
