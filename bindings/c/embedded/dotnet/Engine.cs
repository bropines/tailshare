using System.Runtime.InteropServices;
using System.Text.Json;

[assembly: DefaultDllImportSearchPaths(DllImportSearchPath.AssemblyDirectory | DllImportSearchPath.SafeDirectories)]

namespace TailShare.Embedded;

public sealed class EngineException(string code) : Exception(code)
{
    public string Code { get; } = code;
}

/// <summary>Embedded TailShare v1. Dispose each instance. Use a single event poller.</summary>
public sealed class Engine : IDisposable
{
    private const string Library = "tailshare_engine";
    private long handle;

    [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
    private static extern uint ts_engine_version();

    [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
    private static extern int ts_engine_open(byte[] config, nuint count, out ulong handle);

    [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
    private static extern int ts_engine_call(ulong handle, byte[] request, nuint count,
        [Out] byte[] reply, nuint capacity);

    [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
    private static extern int ts_engine_close(ulong handle);

    private static void Check(int status)
    {
        if (status != 0)
            throw new EngineException(status switch
            {
                1 => "invalid", 2 => "closed", 3 => "init", 4 => "busy", _ => "abi"
            });
    }

    public Engine(object config)
    {
        if (ts_engine_version() != 1)
            throw new EngineException("unsupported");
        byte[] data = JsonSerializer.SerializeToUtf8Bytes(config);
        Check(ts_engine_open(data, (nuint)data.Length, out ulong id));
        handle = unchecked((long)id);
    }

    public void Dispose()
    {
        ulong id = unchecked((ulong)Interlocked.Exchange(ref handle, 0));
        if (id != 0) Check(ts_engine_close(id));
    }

    public JsonElement Call(object request)
    {
        ulong id = unchecked((ulong)Interlocked.Read(ref handle));
        if (id == 0) throw new EngineException("closed");
        byte[] input = JsonSerializer.SerializeToUtf8Bytes(request);
        byte[] reply = new byte[1048577];
        Check(ts_engine_call(id, input, (nuint)input.Length, reply, (nuint)reply.Length));
        var data = JsonSerializer.Deserialize<JsonElement>(reply.AsSpan(0, Array.IndexOf(reply, (byte)0)));
        string code = data.GetProperty("code").GetString()!;
        if (code != "ok") throw new EngineException(code);
        return data;
    }

    public JsonElement Status() => Call(new { op = "status" });

    public JsonElement? Poll(int timeoutMs = 1000)
    {
        try { return Call(new { op = "poll", timeout_ms = timeoutMs }).GetProperty("event"); }
        catch (EngineException e) when (e.Code == "timeout") { return null; }
    }

    public string SendFile(string peer, string path) =>
        Call(new { op = "send", peer, path, kind = "file" }).GetProperty("id").GetString()!;

    public string SendText(string peer, string text, bool link = false) =>
        Call(new { op = "send", peer, text, kind = link ? "link" : "text" }).GetProperty("id").GetString()!;

    public void Accept(string id) => Call(new { op = "accept", id });
    public void Reject(string id) => Call(new { op = "reject", id });
    public void Cancel(string id, bool discard = false) =>
        Call(new { op = discard ? "discard" : "cancel", id });
}
