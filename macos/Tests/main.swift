import Foundation

func decode(_ json: String) -> Message {
    return try! JSONDecoder().decode(Message.self, from: Data(json.utf8))
}
let ready = decode(#"{"type":"ready","self":"phone","ip":"","qr":"png","fp":"abcd"}"#)
precondition(ready.node == "phone")
let peers = decode(#"{"type":"peers","peers":[{"id":"test","name":"Demo","trusted":false,"online":true,"fp":""}]}"#)
precondition(peers.peers?.first?.usable == false)
let payload = "test\n{\"cmd\":\"quit\"}\r\nПривет!"
let data = try Command("text", id: "p", fp: "abcd", value: payload).line()
precondition(data.filter { $0 == 10 }.count == 1)
precondition((try? Command("decode", value: String(repeating: "x", count: 512 << 10)).line()) == nil)
let object = try JSONSerialization.jsonObject(with: data) as! [String:String]
precondition(object["value"] == payload && object["cmd"] == "text")
var inbox = Inbox()
let offer = decode(#"{"type":"offer","id":"a","peer":"p","kind":"link","value":"hidden"}"#)
inbox.update(offer)
inbox.update(offer)
precondition(inbox.pending.count == 1 && inbox.pending[0].value == nil)
inbox.update(decode(#"{"type":"expired","id":"a"}"#))
precondition(inbox.pending.isEmpty)
inbox.update(offer)
inbox.update(decode(#"{"type":"progress","id":"a","done":3,"total":12}"#))
precondition(inbox.pending.first?.accepted == true)
inbox.update(decode(#"{"type":"failed","id":"a"}"#))
precondition(inbox.pending.isEmpty && inbox.history.isEmpty)
inbox.update(decode(#"{"type":"started","id":"x","outgoing":true,"peer":"demo","kind":"file"}"#))
precondition(inbox.outgoing.count == 1 && inbox.progress == nil)
inbox.update(decode(#"{"type":"progress","id":"x","outgoing":true,"done":5,"total":10}"#))
precondition(inbox.progress == 0.5)
inbox.update(decode(#"{"type":"progress","id":"y","kind":"batch","peer":"n1","count":3,"outgoing":true,"done":5,"total":1099511627776,"speed":120,"eta":121}"#))
precondition(inbox.outgoing.count == 2 && inbox.outgoing.last?.label.contains("3 шт.") == true)
precondition(inbox.outgoing.last?.details.contains("2:01") == true)
inbox.update(decode(#"{"type":"finished","id":"y","outgoing":true,"message":"Interrupted"}"#))
precondition(inbox.outgoing.count == 1 && inbox.progress == 0.5)
inbox.update(decode(#"{"type":"finished","id":"x","outgoing":true}"#))
precondition(inbox.outgoing.isEmpty && inbox.progress == nil)
let files = try Command("files", id: "n1", paths: ["file a", "file b"]).line()
let batch = try JSONSerialization.jsonObject(with: files) as! [String: Any]
precondition((batch["paths"] as? [String]) == ["file a", "file b"])
precondition(limits(quotaMiB: "1048576", rateKiB: "0")?.quota == 1 << 40)
precondition(limits(quotaMiB: "0", rateKiB: "0") == nil)
precondition(limits(quotaMiB: "1", rateKiB: "63") == nil)
for prefix in ["https", "http", "steam", "zoommtg", "spotify", "tg", "discord"] {
    precondition(linkURL(prefix + "://example.org/a?b=c") != nil)
}
for link in ["https://host/<bad>", "file:///etc/passwd", "intent://settings", "steam:open", "tg://",
             "https://u@host", "http://host/\\bad", "https://host/\npath", "https://host/\u{202e}",
             "mailto:joe", "tg://example:bad", "https://host/" + String(repeating: "x", count: 16384)] {
    precondition(linkURL(link) == nil)
}
for i in 1...20 {
    inbox.update(decode("{\"type\":\"received\",\"id\":\"\(i)\",\"peer\":\"p\",\"kind\":\"text\",\"value\":\"выдано\"}"))
}
precondition(inbox.history.count == 16 && inbox.history.first?.id == "20" && inbox.history.first?.value == "выдано")
if CommandLine.arguments.count == 2 {
    let client = PipeClient()
    let started = DispatchSemaphore(value: 0)
    let stopped = DispatchSemaphore(value: 0)
    try client.launch(executable: URL(fileURLWithPath: CommandLine.arguments[1])) { m in
        if let m {
            precondition(m.type == "interfaces" && m.ips != nil)
            started.signal()
        } else { stopped.signal() }
    }
    precondition(started.wait(timeout: .now()+5) == .success)
    client.send(Command("interfaces"))
    precondition(started.wait(timeout: .now()+5) == .success)
    client.stop()
    precondition(stopped.wait(timeout: .now()+5) == .success)
}
print("PASS: TailShare Swift model and framing")
