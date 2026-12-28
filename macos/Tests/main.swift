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
// A mixed send uses one NDJSON frame, never two independent requests.
let target = Peer(id: "desk", name: "Desktop", trusted: true, online: true, fp: String(repeating: "ab", count: 32))
func testFinderSelection() throws {
    let fm = FileManager.default
    let root = fm.temporaryDirectory.resolvingSymlinksInPath().appendingPathComponent(UUID().uuidString)
    let dir = root.appendingPathComponent("Album")
    let file = root.appendingPathComponent("Документ 1.txt")
    try fm.createDirectory(at: dir, withIntermediateDirectories: true)
    defer { try? fm.removeItem(at: root) }
    try Data("example".utf8).write(to: file)
    let link = root.appendingPathComponent("alias")
    try fm.createSymbolicLink(at: link, withDestinationURL: file)
    precondition(FinderSelection([]) == nil)
    precondition(FinderSelection([file, file]) == nil)
    precondition(FinderSelection([file, link]) == nil)
    precondition(FinderSelection([URL(string:"file://remote.invalid/path")!]) == nil)
    precondition(FinderSelection([URL(string:"https://example.org/")!]) == nil)
    precondition(FinderSelection([URL(fileURLWithPath:"/")]) == nil)
    precondition(FinderSelection(Array(repeating:file,count:4097)) == nil)
    // A symlink in a parent must fail even if the leaf has the same inode.
    let nested = dir.appendingPathComponent("nested.txt")
    try Data("photo".utf8).write(to: nested)
    let beforeSwap = FinderSelection([nested])!
    let original = root.appendingPathComponent("Original")
    try fm.moveItem(at: dir, to: original)
    try fm.createSymbolicLink(at: dir, withDestinationURL: original)
    precondition(FinderSelection([nested]) == nil)
    precondition(beforeSwap.command(for: target) == nil)
    try fm.removeItem(at: dir)
    try fm.moveItem(at: original, to: dir)

    // Force deterministic timestamps even on filesystems with coarse precision.
    let timestamp = Date(timeIntervalSince1970: 1600000000)
    try fm.setAttributes([.modificationDate: timestamp], ofItemAtPath: file.path)
    let beforeGrowth = FinderSelection([file])!
    let handle = try FileHandle(forWritingTo: file)
    try handle.write(contentsOf: Data("longer content".utf8))
    try handle.synchronize()
    try fm.setAttributes([.modificationDate: timestamp], ofItemAtPath: file.path)
    precondition(beforeGrowth.command(for: target) == nil)
    let beforeOverwrite = FinderSelection([file])!
    try handle.seek(toOffset: 0)
    try handle.write(contentsOf: Data("short".utf8))
    try handle.close()
    try fm.setAttributes([.modificationDate: timestamp.addingTimeInterval(10)], ofItemAtPath: file.path)
    precondition(beforeOverwrite.command(for: target) == nil)
    let selection = FinderSelection([file, dir])!
    precondition(selection.folders == Set([dir.path]))
    precondition(selection.command(for: peers.peers!.first!) == nil)
    let cmd = selection.command(for: target)!
    precondition(cmd.cmd == "selection" && cmd.id == target.id && cmd.fp == target.fp)
    precondition(cmd.paths == [file.path, dir.path] && cmd.parts == nil && cmd.value == nil)
    try fm.moveItem(at: file, to: root.appendingPathComponent("old"))
    precondition(selection.command(for: target) == nil)
    try Data("replaced".utf8).write(to: file)
    precondition(selection.command(for: target) == nil)
}
try testFinderSelection()

let attachment = DraftPart(payload, asLink: false)!
let mixedPaths = ["/tmp/Документ 1.txt", "/tmp/A.jpg"]
let mixed = try attachment.bundle(to: target, paths: mixedPaths)!.line()
precondition(mixed.filter { $0 == 10 }.count == 1)
let frame = try JSONSerialization.jsonObject(with: mixed) as! [String:Any]
precondition(frame["cmd"] as? String == "bundle" && frame["id"] as? String == target.id)
precondition(frame["fp"] as? String == target.fp && frame["value"] == nil)
precondition(frame["paths"] as? [String] == mixedPaths)
precondition(frame["parts"] as? [[String:String]] == [["kind":"text","value":payload]])
let urlPart = DraftPart("https://example.org/a", asLink: true)!
precondition(attachment.filename == "001-text.txt" && urlPart.filename == "001-link.txt")
let folderBundle = urlPart.bundle(to: target, paths: ["/tmp/Album"])
precondition(folderBundle?.parts?.first?.kind == "link" && folderBundle?.paths?.count == 1)
precondition(Command("file", value: "/tmp/image").parts == nil)
precondition(attachment.bundle(to: peers.peers!.first!, paths: mixedPaths) == nil)
precondition(attachment.bundle(to: target, paths: []) == nil)
precondition(attachment.bundle(to: target, paths: ["relative"]) == nil)
precondition(attachment.bundle(to: target, paths: Array(repeating: "/tmp/a", count: 4096)) == nil)
precondition(attachment.bundle(to: target, paths: ["/" + String(repeating: "x", count: 512 << 10)]) == nil)
precondition(DraftPart("", asLink: false) == nil)
precondition(DraftPart("a\0b", asLink: false) == nil)
precondition(DraftPart("file:///etc/hosts", asLink: true) == nil)
precondition(DraftPart(String(repeating: "я", count: 32768), asLink: false) != nil)
precondition(DraftPart(String(repeating: "я", count: 32769), asLink: false) == nil)
for (name, category) in [("people.VCF","Контакты"), ("event.ics","Календарь"),
                         ("music.m4a","Аудио"), ("film.MOV","Видео"),
                         ("route.gpx","Геоданные"), ("todo.md","Заметка")] {
    let file = Transfer(Message(type:"offer", id:"test", peer:"desk", kind:"file", name:name))!
    precondition(file.details.contains(category) && file.label == name && file.value == nil)
}
precondition(fileCategory("calendar.ics.app") == nil)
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
precondition(inbox.results.map(\.id) == ["x", "y"])
precondition(inbox.results[0].error == nil && inbox.results[0].peer == "demo")
precondition(inbox.results[1].error != nil)

// All bytes acknowledged is still an active job. Don't keep displaying stale ETA or speed.
var jobs = Inbox()
jobs.update(decode(#"{"type":"started","id":"a","outgoing":true,"peer":"desk","kind":"file","name":"video.mov"}"#))
jobs.update(decode(#"{"type":"progress","id":"a","outgoing":true,"done":10737572561,"total":10737572561,"speed":30000000,"eta":1}"#))
precondition(jobs.verifying && jobs.results.isEmpty && jobs.progress == 1)
let waiting = jobs.outgoing[0]
precondition(waiting.verifying && waiting.label == "video.mov" && waiting.peer == "desk")
precondition(!waiting.details.contains("осталось") && !waiting.details.contains("/с"))
jobs.update(decode(#"{"type":"started","id":"b","outgoing":true,"peer":"phone","kind":"link"}"#))
jobs.update(decode(#"{"type":"finished","id":"b","outgoing":true,"message":""}"#))
precondition(jobs.verifying && jobs.results.count == 1 && jobs.results[0].error == nil)
jobs.update(decode(#"{"type":"finished","id":"a","outgoing":true,"message":"rejected"}"#))
jobs.update(decode(#"{"type":"finished","id":"a","outgoing":true,"message":""}"#))
precondition(!jobs.verifying && jobs.results.map(\.id) == ["a","b"])
precondition(jobs.results[0].label == "video.mov" && jobs.results[0].error == "Получатель отклонил запрос")

jobs.update(decode(#"{"type":"offer","id":"t","kind":"batch","peer":"phone","total":10}"#))
jobs.update(decode(#"{"type":"progress","id":"t","done":0}"#))
precondition(!jobs.verifying && jobs.pending[0].fraction == 0)
jobs.update(decode(#"{"type":"progress","id":"t","done":10}"#))
precondition(jobs.verifying && jobs.history.isEmpty)
jobs.update(decode(#"{"type":"failed","id":"t"}"#))
precondition(!jobs.verifying && jobs.history.isEmpty)
jobs.update(decode(#"{"type":"offer","id":"zero","kind":"file","peer":"phone","total":0}"#))
jobs.update(decode(#"{"type":"progress","id":"zero","done":0}"#))
precondition(!jobs.verifying && jobs.pending[0].fraction == nil)
jobs.update(decode(#"{"type":"received","id":"zero","kind":"file","peer":"phone","total":0}"#))
precondition(jobs.history.count == 1 && jobs.pending.isEmpty)
for i in 1...20 {
    let id = String(i)
    jobs.update(Message(type: "started", id: id, peer: "p", kind: "text", outgoing: true))
    jobs.update(Message(type: "finished", id: id, message: "/sensitive/path", outgoing: true))
}
precondition(jobs.results.count == 16 && jobs.results.first?.id == "20")
precondition(jobs.results.first?.error == "Доставка не подтверждена")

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
