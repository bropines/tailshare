import Foundation
let engine = try TailShare(config: ["profile": CommandLine.arguments[1]])
let status = try engine.status()
let caps = try engine.capabilities()
precondition(caps["data"] != nil)
let activity = try engine.activity()
precondition(activity["code"] as? String == "ok")
precondition((status["pin"] as? String)?.count == 64)
engine.close()
do {
    _ = try engine.call(["op":"status"])
    fatalError("stale handle")
} catch TailShareError.abi(2) {}
print("Swift embedded PASS")
