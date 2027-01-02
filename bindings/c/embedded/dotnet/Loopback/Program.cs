using TailShare.Embedded;

var work = Directory.CreateTempSubdirectory("tailshare-");
try
{
    string a = Path.Combine(work.FullName, "a");
    string b = Path.Combine(work.FullName, "b");
    string alice;
    using (var bootstrap = new Engine(new { profile = a }))
        alice = bootstrap.Status().GetProperty("pin").GetString()!;
    using var rx = new Engine(new
    {
        profile = b, listen = "127.0.0.1:0",
        peers = new[] { new { id = "alice", pin = alice, address = "127.0.0.1:0" } }
    });
    if (rx.Capabilities().GetProperty("data").GetProperty("features").GetInt32() != 2)
        throw new Exception("feature mismatch");
    rx.ResourceUpdate("eco");
    try { rx.SyncStatus(); throw new Exception("sync enabled"); }
    catch (EngineException e) when (e.Code == "rejected") { }
    var remote = rx.Status();
    using var tx = new Engine(new
    {
        profile = a,
        peers = new[] { new { id = "bob", pin = remote.GetProperty("pin"), address = remote.GetProperty("address") } }
    });
    var job = tx.SendText("bob", "привет");
    var offer = rx.Poll(5000) ?? throw new Exception("no offer");
    if (offer.GetProperty("type").GetString() != "offer" || offer.GetProperty("peer").GetString() != "alice")
        throw new Exception("unexpected offer");
    rx.Accept(offer.GetProperty("id").GetString()!);
    if (rx.Poll(5000)?.GetProperty("type").GetString() != "accepted" ||
        rx.Poll(5000)?.GetProperty("text").GetString() != "привет" ||
        tx.Poll(5000)?.GetProperty("id").GetString() != job)
        throw new Exception("transfer failed");
    Console.WriteLine("verified pinned text exchange");
}
finally { work.Delete(true); }
