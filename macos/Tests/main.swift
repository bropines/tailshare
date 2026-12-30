import Foundation

func decode(_ json: String) -> Message {
    return try! JSONDecoder().decode(Message.self, from: Data(json.utf8))
}

func testLanguage() {
    let suite = "io.github.bropines.tailshare.tests." + UUID().uuidString
    let defaults = UserDefaults(suiteName: suite)!
    defer { defaults.removePersistentDomain(forName: suite) }
    precondition(Language.read(from: defaults) == .system)
    for choice in Language.allCases {
        choice.save(to: defaults)
        precondition(Language.read(from: defaults) == choice)
    }
    precondition(Language.system.resolved("ru-RU") == .ru)
    precondition(Language.system.resolved("RU_BY") == .ru)
    precondition(Language.system.resolved("fr-FR") == .en)
    precondition(Language.system.resolved(nil) == .en)
    precondition(Language.en.resolved("ru") == .en && Language.ru.resolved("en") == .ru)
    Language.current = .ru
    let paired = decode(#"{"type":"status","message":"Готово","messageEn":"Ready"}"#)
    let received = decode(#"{"type":"received","id":"1","peer":"Desk","kind":"text","value":"Отправить"}"#)
    let file = Transfer(decode(#"{"type":"offer","id":"f","peer":"Desk","kind":"file","name":"Фото.mov","total":1000000}"#))!
    let result = SendResult(Transfer(received)!, message: "rejected")
    let liveNotice = paired.notice
    let sizeRU = byteLabel(1_000_000)
    precondition(liveNotice.text == "Готово" && result.label == "Текст")
    precondition(result.error == "Получатель отклонил запрос")
    precondition(file.details.contains("Видео"))
    Language.current = .en
    precondition(liveNotice.text == "Ready" && paired.message == "Готово")
    precondition(result.label == "Text" && result.error == "The recipient declined the request")
    precondition(file.label == "Фото.mov" && file.details.contains("Video"))
    precondition(byteLabel(1_000_000) != sizeRU)
    precondition(Transfer(received)?.value == "Отправить")
    precondition(MenuStatus(Inbox(), connected: true).title == "Ready to share")
    precondition(decode(#"{"type":"status","message":"Файл сохранён"}"#).notice.text == "File saved")
    precondition(decode(#"{"type":"error","message":"busy"}"#).notice.text == "Device busy. Try again later.")
    let conflict = decode(#"{"type":"error","message":"pin conflict, unpin first","messageEn":"pin conflict, unpin first"}"#)
    precondition(conflict.notice.text.contains("Revoke"))
    precondition(SharedDraft(.text, bytes: Data("Поделиться".utf8))!.preview == "Поделиться")
    Language.current = .ru
    precondition(conflict.notice.text.contains("отзовите"))
}
testLanguage()
print("PASS: language preferences, EN/RU live updates and unchanged payloads")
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
    // Foundation can abbreviate /private/var back to /var on macOS.
    guard let physical = realpath(fm.temporaryDirectory.path, nil) else { fatalError("temporary path") }
    defer { free(physical) }
    let root = URL(fileURLWithPath: String(cString: physical)).appendingPathComponent(UUID().uuidString)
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
precondition(MenuStatus(inbox, connected: false).title == "Нет подключения")
precondition(MenuStatus(inbox, connected: true).title == "Готов к обмену")
let offer = decode(#"{"type":"offer","id":"a","peer":"p","kind":"link","value":"hidden"}"#)
inbox.update(offer)
inbox.update(offer)
precondition(inbox.pending.count == 1 && inbox.pending[0].value == nil)
precondition(inbox.awaitingConsent == 1 && inbox.activeCount == 0)
precondition(MenuStatus(inbox, connected: true).title == "Ждут ответа · 1")
inbox.update(decode(#"{"type":"expired","id":"a"}"#))
precondition(inbox.pending.isEmpty)
inbox.update(offer)
inbox.update(decode(#"{"type":"progress","id":"a","done":3,"total":12}"#))
precondition(inbox.pending.first?.accepted == true)
precondition(inbox.awaitingConsent == 0 && inbox.activeCount == 1)
precondition(MenuStatus(inbox, connected: true).title == "Активные передачи · 1")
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
precondition(MenuStatus(jobs, connected: true).title == "Проверка передачи")
var concurrentInbox = jobs
concurrentInbox.update(offer)
precondition(MenuStatus(concurrentInbox, connected: true).title == "Ждут ответа · 1")
precondition(MenuStatus(concurrentInbox, connected: false).title == "Нет подключения")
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
precondition(limits(quotaMiB: "1048576", rateKiB: "0", streams: 0, eco: false)?.quota == 1 << 40)
precondition(limits(quotaMiB: "0", rateKiB: "0", streams: 0, eco: false) == nil)
precondition(limits(quotaMiB: "1", rateKiB: "63", streams: 0, eco: false) == nil)
precondition(ready.streams == nil && ready.eco == nil)
let configured = decode(#"{"type":"ready","streams":32,"eco":true}"#)
precondition(configured.streams == 32 && configured.eco == true)
for n in [-1, 33] {
    precondition(limits(quotaMiB: "1", rateKiB: "0", streams: n, eco: false) == nil)
}
for (n, enabled) in [(0, false), (32, true)] {
    let settings = limits(quotaMiB: "1", rateKiB: "0", streams: n, eco: enabled)!
    let payload = try JSONSerialization.jsonObject(with: settings.line()) as! [String: Any]
    precondition(payload["streams"] as? Int == n && payload["eco"] as? Bool == enabled)
}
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

func testShareStore() throws {
    let fm = FileManager.default
    let root = fm.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    try fm.createDirectory(at: root, withIntermediateDirectories: false)
    defer { try? fm.removeItem(at: root) }
    let store = ShareStore(root: root)
    let now = Date()
    let item = SharedDraft(.file, bytes: Data([0,1,2]), name: "photo.jpg", created: now)!
    try store.save(item)
    let copy = store.read(item.id, now: now.addingTimeInterval(1))
    precondition(copy?.name == "photo.jpg" && copy?.bytes == item.bytes)
    precondition(store.read(item.id, now: now.addingTimeInterval(3601)) == nil)
    try store.remove(item.id)
    precondition(store.read(item.id) == nil)
    for name in ["", ".", "..", ".env", "/tmp/file", "../file", "a:b", "a\\b", "a\u{202E}txt"] {
        precondition(SharedDraft(.file, bytes: Data(), name: name) == nil)
    }
    precondition(SharedDraft(.link, bytes: Data("file:///etc/hosts".utf8)) == nil)
    precondition(SharedDraft(.link, bytes: Data("https://user@example.com/".utf8)) == nil)
    precondition(SharedDraft(.link, bytes: Data("https://example.com/".utf8)) != nil)
    precondition(SharedDraft(.text, bytes: Data(repeating: 65, count: 65537)) == nil)
    precondition(SharedDraft(.file, bytes: Data(count: SharedDraft.maxBytes + 1), name: "x") == nil)
    let link = root.appendingPathComponent(item.id.uuidString + ".tsdraft")
    let target = root.appendingPathComponent("target")
    try PropertyListEncoder().encode(item).write(to: target)
    try fm.createSymbolicLink(at: link, withDestinationURL: target)
    precondition(store.read(item.id) == nil)
    try store.remove(item.id)
    precondition(fm.fileExists(atPath: target.path))
    for _ in 1...4 {
        try store.save(SharedDraft(.text, bytes: Data("test".utf8))!)
    }
    precondition((try? store.save(item)) == nil)
    let orphan = root.appendingPathComponent(UUID().uuidString + ".writing")
    try Data("unfinished".utf8).write(to: orphan)
    let expired = try store.available(now: Date().addingTimeInterval(4000))
    precondition(expired.isEmpty && !fm.fileExists(atPath: orphan.path))
    let malformed = root.appendingPathComponent(UUID().uuidString + ".tsdraft")
    try Data("invalid".utf8).write(to: malformed)
    let malformedID = UUID(uuidString: malformed.deletingPathExtension().lastPathComponent)!
    precondition(store.read(malformedID) == nil)
}
try testShareStore()
print("PASS: App Group draft validation and storage")

func testSubmissions() throws {
    let source = SharedDraft(.file, bytes: Data("test".utf8), name: "test.txt")!
    var submissions = ShareSubmissions()
    let command = try submissions.prepare(source, for: target)
    let request = command.request!
    let encoded = try JSONSerialization.jsonObject(with: command.line()) as! [String: Any]
    precondition(encoded["request"] as? String == request.uuidString)
    precondition(FileManager.default.fileExists(atPath: command.value!))
    precondition((try? submissions.prepare(source, for: target)) == nil)
    let error = decode("{\"type\":\"error\",\"request\":\"\(request.uuidString)\"}")
    precondition(submissions.abort(error.request!))
    precondition(!FileManager.default.fileExists(atPath: command.value!))
    let retry = try submissions.prepare(source, for: target)
    precondition(request != retry.request && submissions.finish(request) == nil)
    precondition(submissions.contains(source.id))
    precondition(submissions.finish(retry.request!) == source.id)
    precondition(!FileManager.default.fileExists(atPath: retry.value!))
    let cancelled = try submissions.prepare(source, for: target)
    submissions.reset()
    precondition(!submissions.contains(source.id) && !FileManager.default.fileExists(atPath: cancelled.value!))
    let text = SharedDraft(.text, bytes: Data("Hi".utf8))!
    let message = try submissions.prepare(text, for: target)
    precondition(message.cmd == "text" && message.value == "Hi")
    let link = SharedDraft(.link, bytes: Data("https://example.org/".utf8))!
    let url = try submissions.prepare(link, for: target)
    precondition(url.cmd == "send" && url.value == "https://example.org/")
    submissions.reset()
}
try testSubmissions()
print("PASS: submission correlation, retry, private staging and cleanup")

let pausedFile = decode(#"{"type":"partials","items":[{"id":"test","name":"video.mov","done":4294967296,"total":10737418240}]}"#)
precondition(pausedFile.items?.first?.done == 4294967296)
let discardRequest = try! Command("discard-partial", id: "test", accepted: true).line()
precondition(String(decoding: discardRequest, as: UTF8.self).contains(#""accepted":true"#))

func testDrive() throws {
    let fp = String(repeating: "a", count: 64)
    let device = Peer(id: "phone", name: "Phone", trusted: true, online: true, fp: fp)
    let list = Command("drive-list", id: device.id, fp: fp)
    let result = decode(#"{"type":"drive","action":"list","peer":"phone","items":[{"name":"docs","id":"","dir":true},{"name":"docs/file","id":"abc","size":4294967296}]}"#)
    var drive = Drive()
    precondition(drive.idle && Drive.matches(list, device))
    drive.sent(list)
    drive.receive(result)
    drive.validate([device])
    precondition(drive.files.count == 2 && drive.files[1].size == 4294967296)
    precondition(drive.request("drive-pin", file: drive.files[0]) == nil)
    let file = drive.files[1]
    for action in ["drive-pin", "drive-get", "drive-preview"] {
        let cmd = drive.request(action, file: file, path: action == "drive-get" ? "/dest" : nil)!
        precondition(cmd.id == "phone" && cmd.fp == fp && cmd.value == "abc")
    }
    precondition(drive.request("drive-pin", file: file)?.paths == ["docs/file"])
    precondition(drive.request("drive-remove", file: file) == nil)
    precondition(drive.request("drive-thumbnail", file: file) == nil) // 4 GiB
    drive.sent(drive.request("drive-preview", file: file)!)
    drive.receive(decode(#"{"type":"drive","action":"preview","peer":"phone","value":"hello"}"#))
    precondition(drive.preview == "hello")
    drive.validate([Peer(id: "phone", name: "Phone", trusted: true, online: true, fp: String(repeating: "b", count: 64))])
    precondition(drive.preview == nil && drive.files.isEmpty)
    drive.sent(list)
    drive.validate([])
    drive.validate([device])
    drive.receive(result)
    precondition(drive.files.isEmpty && drive.idle)
    drive.sent(Command("drive-share", id: "phone", fp: fp, value: "/folder"))
    drive.receive(decode(#"{"type":"drive","action":"stop"}"#))
    precondition(drive.idle && !drive.needsStop)
    drive.sent(Command("drive-share", id: "phone", fp: fp, value: "/folder"))
    drive.validate([])
    drive.receive(decode(#"{"type":"drive","action":"share","peer":"phone"}"#))
    precondition(drive.needsStop)
    drive.receive(decode(#"{"type":"drive","action":"stop"}"#))
    drive.sent(Command("drive-share", id: "phone", fp: fp, value: "/folder"))
    drive.receive(decode(#"{"type":"drive","action":"share","peer":"phone"}"#))
    precondition(!drive.idle && drive.share?.value == "/folder")
    drive.sent(Command("drive-pins"))
    drive.sent(Command("drive-stop"))
    drive.receive(decode(#"{"type":"drive","action":"stop"}"#))
    precondition(drive.share == nil && drive.pending?.cmd == "drive-pins")
    drive.receive(decode(#"{"type":"drive","action":"pins","items":[{"name":"saved","id":"snapshot"}]}"#))
    drive.validate([])
    let saved = drive.files[0]
    let get = drive.request("drive-get", file: saved, path: "/dest")!
    let payload = try JSONSerialization.jsonObject(with: get.line()) as! [String: Any]
    precondition(payload["fp"] == nil && payload["id"] == nil && payload["value"] as? String == "snapshot")
    precondition(payload["paths"] as? [String] == ["/dest"])
    precondition(drive.request("drive-pin", file: saved) == nil)
    let offline = drive.request("drive-preview", file: saved)!
    precondition(offline.id == nil && offline.fp == nil && offline.value == saved.id)
    drive.sent(offline)
    drive.receive(decode(#"{"type":"drive","action":"preview","peer":"","value":"offline"}"#))
    precondition(drive.preview == "offline")
    drive.sent(get)
    drive.sent(Command("drive-cancel"))
    drive.receive(decode(#"{"type":"drive","action":"cancel"}"#))
    precondition(drive.idle)
    drive.sent(Command("drive-clear"))
    drive.receive(decode(#"{"type":"drive","action":"clear"}"#))
    precondition(drive.source == nil && drive.files.isEmpty)

    let mount = Command("drive-mount", id: device.id, fp: fp)
    let secret = "http://127.0.0.1:56789/" + String(repeating: "A", count: 43) + "/"
    func mounted(_ url: String, peer: String = "phone") -> Message {
        decode(#"{"type":"drive","action":"mount","peer":"\#(peer)","value":"\#(url)"}"#)
    }
    let stopped = decode(#"{"type":"drive","action":"unmount","peer":"phone"}"#)
    drive.sent(mount)
    drive.receive(mounted(secret))
    precondition(!drive.idle && drive.status == nil && drive.revealedURL == nil)
    drive.revealFinder(true)
    precondition(drive.revealedURL == secret)
    drive.revealFinder(false)
    precondition(drive.revealedURL == nil)
    drive.sent(list)
    drive.sent(Command("drive-unmount"))
    drive.revealFinder(true)
    precondition(drive.revealedURL == nil && drive.stopping)
    drive.receive(stopped)
    precondition(drive.pending?.cmd == "drive-list" && drive.mount == nil)
    drive.receive(result)
    for bad in [mounted(secret + "?query"), mounted(secret, peer: "other"),
                mounted(secret.replacingOccurrences(of: "127.0.0.1", with: "localhost")),
                mounted("http://127.0.0.1:123/short/")] {
        drive.sent(mount)
        drive.receive(bad)
        drive.revealFinder(true)
        precondition(drive.needsUnmount && drive.revealedURL == nil)
        drive.receive(stopped)
    }
    drive.sent(mount)
    drive.receive(mounted(secret))
    drive.revealFinder(true)
    drive.validate([])
    precondition(drive.needsUnmount && drive.revealedURL == nil)
    drive.receive(stopped)
    drive.sent(mount)
    drive.receive(mounted(secret))
    drive.revealFinder(true)
    drive.receive(stopped)
    precondition(drive.idle && drive.revealedURL == nil)

    let images = decode(#"{"type":"drive","action":"list","peer":"phone","items":[{"name":"picture","id":"img","size":16777216}]}"#)
    let png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
    func thumbnail(_ data: String, _ peer: String) -> Message {
        decode(#"{"type":"drive","action":"thumbnail","peer":"\#(peer)","value":"\#(data)"}"#)
    }
    drive.sent(list)
    drive.receive(images)
    let remote = drive.request("drive-thumbnail", file: drive.files[0])!
    precondition(remote.id == device.id && remote.fp == fp && remote.value == "img")
    drive.sent(remote)
    drive.receive(thumbnail(png, device.id))
    precondition(drive.thumbnail == Data(base64Encoded: png))
    drive.sent(remote)
    drive.receive(thumbnail(png, "other"))
    precondition(drive.thumbnail == nil)
    drive.sent(Command("drive-pins"))
    drive.receive(decode(#"{"type":"drive","action":"pins","items":[{"name":"saved","id":"img"},{"name":"keep","id":"keep"}]}"#))
    let pinned = drive.files[0]
    let image = drive.request("drive-thumbnail", file: pinned)!
    precondition(image.id == nil && image.fp == nil && image.paths == nil)
    var tooWide = Data(base64Encoded: png)!
    tooWide[18] = 2
    for bad in ["invalid", tooWide.base64EncodedString()] {
        drive.sent(image)
        drive.receive(thumbnail(bad, ""))
        precondition(drive.thumbnail == nil && drive.status != nil)
    }
    drive.sent(image)
    drive.receive(thumbnail(png, ""))
    precondition(drive.thumbnail != nil)
    let remove = drive.request("drive-remove", file: pinned)!
    precondition(remove.value == "img" && remove.id == nil && remove.fp == nil && remove.paths == nil)
    drive.sent(remove)
    drive.receive(decode(#"{"type":"drive","action":"error","value":"busy"}"#))
    precondition(drive.files.count == 2)
    drive.sent(remove)
    drive.receive(decode(#"{"type":"drive","action":"remove"}"#))
    precondition(drive.files.map(\.id) == ["keep"] && drive.thumbnail == nil)
    precondition(drive.request("drive-remove", file: pinned) == nil)

    let ready = decode(#"{"type":"ready","ram":512,"disk":65536,"prefetch":true}"#)
    func settings(_ ram: String, _ disk: String) -> Command? {
        limits(quotaMiB: "1", rateKiB: "0", streams: 0, eco: false, ram: ram, disk: disk, prefetch: ready.prefetch!)
    }
    let settingsLine = try settings(String(ready.ram!), String(ready.disk!))!.line()
    let encoded = try JSONSerialization.jsonObject(with: settingsLine) as! [String: Any]
    precondition(encoded["ram"] as? Int == 512 && encoded["disk"] as? Int == 65536 && encoded["prefetch"] as? Bool == true)
    precondition(settings("0", "0") != nil)
    precondition(settings("513", "0") == nil && settings("0", "65537") == nil)
    precondition(settings("-1", "0") == nil && settings("0", "-1") == nil)
}
try testDrive()
print("PASS: Drive trust, Finder, text and image previews, sharing, offline saves, removal and cache settings")

func testTools() throws {
    let ready = decode(#"""
    {"type":"ready","quic":true,"prehash":true,"tools":[
      {"id":"sync","title":"Exchange","ru":"Обмен","group":"Sync","groupRu":"Синхронизация",
       "help":"Review folders","helpRu":"Проверьте папки","confirm":true,"exclusive":true,
       "fields":[{"type":"peer","key":"peer","label":"Device","ru":"Устройство"},
       {"type":"file","key":"file","label":"File","ru":"Файл","optional":true},
       {"type":"folder","key":"dir","label":"Folder","ru":"Папка"},
       {"type":"number","key":"count","label":"Count","ru":"Число","default":"1"},
       {"type":"bool","key":"check","label":"Check","ru":"Проверка","default":"true"},
       {"type":"text","key":"label","label":"Label","ru":"Метка","default":"Two words"},
       {"type":"ip","key":"local","label":"IP","ru":"IP","default":"10.0.0.1"}]},
      {"id":"info","title":"Info","ru":"Сведения","group":"Status","groupRu":"Статус","help":"Read","helpRu":"Чтение"}
    ]}
    """#)
    var tools = Tools()
    tools.catalog = ready.tools!
    let fp = String(repeating: "e", count: 64)
    let peer = Peer(id: "phone", name: "Phone", trusted: true, online: false, fp: fp)
    precondition(tools.request(peers: [peer], idle: true) == nil)
    tools.select("sync")
    precondition(tools.values["count"] == "1" && tools.values["check"] == "true")
    tools.values["peer"] = peer.id
    tools.values["dir"] = "/Users/Test/Two words"
    precondition(tools.request(peers: [], idle: true) == nil)
    precondition(tools.request(peers: [peer], idle: false) == nil)
    for (field, invalid) in [("count","1.5"),("local","8.8.8.8"),("check","1"),("dir","../a"),("label","a\nb")] {
        let saved = tools.values[field]
        tools.values[field] = invalid
        precondition(tools.request(peers: [peer], idle: true) == nil)
        tools.values[field] = saved
    }
    let request = tools.request(peers: [peer], idle: true)!
    let payload = try JSONSerialization.jsonObject(with: request.line()) as! [String: Any]
    precondition(payload["accepted"] as? Bool == true && payload["cmd"] as? String == "tool")
    precondition(payload["fp"] as? String == fp && payload["value"] as? String == "sync")
    precondition(payload["options"] as? [String:String] == tools.values)
    tools.submitted()
    tools.select("info")
    precondition(tools.exclusive && tools.request(peers: [peer], idle: true) == nil)
    tools.receive(decode(#"{"type":"tool","id":"info","action":"done","value":"stale"}"#))
    precondition(tools.output.isEmpty && tools.exclusive)
    tools.receive(decode(#"{"type":"tool","id":"sync","action":"started"}"#))
    let text = String(repeating: "я", count: 100_000)
    tools.receive(decode(#"{"type":"tool","id":"sync","action":"output","value":"\#(text)"}"#))
    precondition(tools.output.utf8.count <= 128 << 10 && tools.output.hasPrefix("…"))
    tools.receive(decode(#"{"type":"tool","id":"sync","action":"done","value":"ok"}"#))
    precondition(!tools.exclusive && tools.running == nil && tools.output.hasSuffix("ok\n"))
    tools.select("info")
    precondition(tools.output.isEmpty && tools.values.isEmpty)
    precondition(tools.request(peers: [], idle: false)?.options == [:])
    tools.submitted()
    tools.receive(decode(#"{"type":"tool","id":"info","action":"error","value":"busy"}"#))
    precondition(tools.running == nil && tools.output.contains("busy"))
    let command = limits(quotaMiB: "32", rateKiB: "0", streams: 0, eco: false, quic: ready.quic!, prehash: ready.prehash!)!
    let settings = try JSONSerialization.jsonObject(with: command.line()) as! [String: Any]
    precondition(settings["quic"] as? Bool == true && settings["prehash"] as? Bool == true)
}
try testTools()
print("PASS: native tool schema, private IPv4, pin, idle checks, bounded output and transport settings")

func testToolsProtocol() throws {
    precondition(!decode(#"{"type":"ready","quicAvailable":false,"quic":true}"#).allowsQUIC)
    precondition(!decode(#"{"type":"ready","quicAvailable":true,"ip":"192.168.1.1"}"#).allowsQUIC)
    precondition(decode(#"{"type":"ready","quicAvailable":true,"ip":"auto:192.168.1.1"}"#).allowsQUIC)
    precondition(decode(#"{"type":"ready","ip":""}"#).allowsQUIC)
    let ready = decode(#"""
    {"type":"ready","tools":[
      {"id":"relay-receive","group":"Offline relay","groupRu":"Ретранслятор",
       "title":"Receive encrypted file","ru":"Получить с сервера","help":"Verify","helpRu":"Проверьте",
       "fields":[{"key":"url","type":"text","label":"Origin","ru":"Адрес"},
                 {"key":"token","type":"file","label":"Token","ru":"Токен"},
                 {"key":"identity","type":"file","label":"Identity","ru":"Ключ"},
                 {"key":"id","type":"text","label":"Object ID","ru":"ID"},
                 {"key":"sha256","type":"text","label":"Expected SHA-256","ru":"SHA-256 от отправителя"},
                 {"key":"folder","type":"folder","label":"Private folder","ru":"Личная папка"},
                 {"key":"name","type":"text","label":"New filename","ru":"Имя"},
                 {"key":"limit","type":"number","label":"Limit","ru":"Лимит","default":"1024"}],
        "confirm":true,"exclusive":false}]}
    """#)
    var tools = Tools()
    tools.catalog = ready.tools!
    tools.select("relay-receive")
    precondition(tools.selected?.inputs.count == 8)
    tools.values.merge(["url":"https://example.org/", "token":"/private/token", "identity":"/private/key",
                        "sha256":String(repeating:"aB",count:32), "id":"abc", "folder":"/private/inbox", "name":"pic.png"]) { _, new in new }
    let valid = tools.values
    for (field, invalid) in [("limit","0"),("limit","1048577"),("id"," "),("id",String(repeating:"я", count:2049)),
                             ("sha256",""),("sha256","ab"),("sha256",String(repeating:"g",count:64)),
                             ("name","../file"),("name","file."),("url","https://user@example.org"),
                             ("url","http://example.org"),("url","https://example.org/path")] {
        tools.values[field] = invalid
        precondition(tools.request(peers: [], idle: true) == nil)
        tools.values = valid
    }
    let cmd = tools.request(peers: [], idle: true)!
    precondition(cmd.fp == nil && cmd.options == valid)
    let original = Language.current
    defer { Language.current = original }
    for language in [Language.ru, .en, .system] {
        Language.current = language
        let request = tools.request(peers: [], idle: true)!
        let payload = try JSONSerialization.jsonObject(with: request.line()) as! [String:Any]
        precondition(payload["lang"] as? String == Language.effective.rawValue)
        precondition(request.lang == "en" || request.lang == "ru")
        precondition(payload["options"] as? [String:String] == valid)
    }
    precondition(Command("tool-cancel").lang == nil)
    tools.submitted()
    tools.cancelRequested()
    tools.receive(decode(#"{"type":"tool","id":"relay-receive","action":"started","value":""}"#))
    precondition(tools.stopping && tools.running != nil)
    tools.receive(decode(#"{"type":"tool","id":"relay-receive","action":"error","value":"context canceled"}"#))
    precondition(!tools.stopping && tools.running == nil && tools.status?.en == "Stopped")
    tools.submitted()
    let prefix = String(repeating: "A", count: 32768)
    tools.receive(decode(#"{"type":"tool","id":"relay-receive","action":"output","value":"\#(prefix)"}"#))
    tools.receive(decode(#"{"type":"tool","id":"relay-receive","action":"output","value":"конец\n"}"#))
    precondition(tools.output == prefix + "конец\n")
    tools.cancelRequested()
    tools.receive(decode(#"{"type":"tool","id":"relay-receive","action":"error","value":"busy"}"#))
    precondition(tools.running == nil && !tools.stopping && tools.status?.en == "Failed" && tools.output.hasSuffix("busy\n"))
}
try testToolsProtocol()
print("PASS: 8 relay fields, EN/RU tool commands, cancellation, output fragments and QUIC availability")

func testGuestQR() {
    var tools = Tools()
    tools.catalog = decode(#"{"type":"ready","tools":[{"id":"guest","group":"Nearby","groupRu":"Рядом","title":"Guest","ru":"Гость","help":"Verify","helpRu":"Проверьте","fields":[]}]}"#).tools!
    tools.select("guest")
    let qr = decode(#"{"type":"tool","id":"guest","action":"output","value":"","qr":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="}"#)
    let link = decode(#"{"type":"tool","id":"guest","action":"output","value":"https://example.org/#secret"}"#)
    for action in ["done", "error", "cancel"] {
        tools.submitted()
        tools.receive(qr)
        tools.receive(link)
        precondition(tools.guestQR == Data(base64Encoded: qr.qr!) && tools.output.contains("#secret"))
        if action == "cancel" {
            tools.cancelRequested()
            tools.receive(qr)
            tools.receive(link)
            precondition(tools.guestQR == nil && tools.output.isEmpty)
            tools.receive(decode(#"{"type":"tool","id":"guest","action":"error","value":"context canceled"}"#))
        } else {
            tools.receive(decode(#"{"type":"tool","id":"guest","action":"\#(action)","value":"https://example.org/#secret"}"#))
        }
        tools.receive(qr)
        precondition(tools.guestQR == nil && tools.output.isEmpty && tools.running == nil)
    }
    tools.select("")
    precondition(tools.guestQR == nil && tools.output.isEmpty)
}
testGuestQR()
print("PASS: transient guest QR, cancellation and URL cleanup")


func testMCPDiagnostics() throws {
    var state = MCPDiagnostics()
    precondition(!state.enabled && state.config.isEmpty)
    state.receive(decode(#"{"type":"mcp","enabled":true,"config":"fixture"}"#))
    precondition(state.enabled && state.config == "fixture")
    state.receive(decode(#"{"type":"ready"}"#))
    precondition(state.enabled && state.config == "fixture")
    state.receive(decode(#"{"type":"mcp","enabled":false,"config":"stale","error":"cleanup"}"#))
    precondition(!state.enabled && state.config.isEmpty && state.failure != nil)
    state.receive(decode(#"{"type":"ready","mcpSession":"wrong"}"#))
    precondition(state.session == nil)
    state.receive(decode(#"{"type":"ready","mcpSession":"0123456789abcdef0123456789abcdef"}"#))
    let nonce = state.session!
    state.receive(decode(#"{"type":"ready"}"#))
    precondition(state.session == nil)
    let line = try Command("mcp-enable", value: nonce, accepted: true).line()
    let cmd = try JSONSerialization.jsonObject(with: line) as! [String: Any]
    precondition(cmd["accepted"] as? Bool == true && cmd["cmd"] as? String == "mcp-enable" && cmd["value"] as? String == nonce)
}
try testMCPDiagnostics()
print("PASS: MCP status, configuration lifetime and explicit opt-in")

func testMCPControls() throws {
    let nonce = String(repeating: "a", count: 32)
    let id = String(repeating: "b", count: 32)
    let fp = String(repeating: "c", count: 64)
    let ready = Message(mcpSession: nonce, type: "ready")
    let expired = Message(type: "mcp-expired", id: id)
    let off = Message(enabled: false, type: "mcp")
    let payload = "👩‍💻 **data** [url](https://example.org)\n\nРазрешить?"
    func prompt(_ action: String) -> Message {
        Message(type: "mcp-confirm", action: action, id: id, peer: "Mac",
                value: action == "file" ? "" : payload, fp: fp)
    }
    for grant in MCPGrant.allCases {
        var state = MCPDiagnostics()
        precondition(state.enable() == nil)
        state.receive(ready)
        precondition(state.enable()?.options == [:])
        state.select(grant, true)
        let request = state.enable()!
        let json = try JSONSerialization.jsonObject(with: request.line()) as! [String: Any]
        let options = [grant.rawValue: "1"]
        precondition(json["options"] as? [String:String] == options)
        precondition(request.accepted == true && request.value == nonce)
        precondition(state.review(prompt("text"))?.accepted == false)
        state.receive(Message(options: options, enabled: true, type: "mcp"))
        state.select(grant, false)
        precondition(state.grants == [grant] && state.enable() == nil)
        precondition(state.review(prompt("unknown"))?.accepted == false)
        for action in MCPAction.allCases {
            let item = prompt(action.rawValue)
            if action.grant != grant {
                precondition(state.review(item)?.accepted == false && state.pending == nil)
                continue
            }
            var invalid = item
            invalid.fp = "bad"
            precondition(state.review(invalid)?.accepted == false && state.pending == nil)
            precondition(state.review(item) == nil)
            let first = state.pending!
            precondition(first.action == action && first.peer == "Mac" && first.content == item.value)
            precondition(state.review(item)?.accepted == false && state.pending == first)
            state.receive(expired)
            precondition(state.pending == nil)
            precondition(state.review(item) == nil)
            precondition(state.decide(first, allow: true) == nil)
            let second = state.pending!
            let decision = state.decide(second, allow: true, file: "/picked/a b")!
            precondition(decision.cmd == "mcp-decision" && decision.id == id && decision.accepted == true)
            precondition(decision.value == (action == .file ? "/picked/a b" : nil))
            precondition(state.decide(second, allow: true) == nil)
            precondition(state.review(item) == nil)
            let refusal = state.decide(state.pending!, allow: false, file: "/ignored")!
            precondition(refusal.accepted == false && refusal.value == nil)
            if action == .file {
                for path in [nil, "relative", "/bad\0path"] {
                    precondition(state.review(item) == nil)
                    let choice = state.decide(state.pending!, allow: true, file: path)!
                    precondition(choice.accepted == false && choice.value == nil)
                }
            }
        }
        let item = prompt(MCPAction.allCases.first { $0.grant == grant }!.rawValue)
        precondition(state.review(item) == nil)
        let old = state.pending!
        state.receive(ready)
        precondition(state.pending == nil && state.decide(old, allow: true) == nil)
        state.receive(Message(options: options, enabled: true, type: "mcp"))
        precondition(state.review(item) == nil)
        state.receive(off)
        precondition(state.grants.isEmpty && state.pending == nil && !state.enabled)
    }
}
try testMCPControls()
print("PASS: per-session MCP grants, eight actions, file choice, refusal, expiry and stale decisions")
