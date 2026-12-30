import Foundation
import TailShareEngine

public enum TailShareError: Error {
    case abi(Int32)
    case invalidReply
    case rejected(String)
}

/// Pass only host-provisioned configuration. Run blocking calls off the UI thread.
public final class TailShare {
    private let handle: UInt64

    public init(config: [String: Any]) throws {
        guard ts_engine_version() == 1 else { throw TailShareError.invalidReply }
        guard JSONSerialization.isValidJSONObject(config) else { throw TailShareError.abi(1) }
        let bytes = try JSONSerialization.data(withJSONObject: config)
        var id: UInt64 = 0
        let status = bytes.withUnsafeBytes { p in
            ts_engine_open(p.bindMemory(to: CChar.self).baseAddress, p.count, &id)
        }
        guard status == 0 else { throw TailShareError.abi(status) }
        handle = id
    }

    /// The ABI rejects stale handles. Closing from another thread interrupts poll.
    public func close() { _ = ts_engine_close(handle) }
    deinit { close() }

    public func call(_ request: [String: Any]) throws -> [String: Any] {
        guard JSONSerialization.isValidJSONObject(request) else { throw TailShareError.abi(1) }
        let bytes = try JSONSerialization.data(withJSONObject: request)
        var out = [CChar](repeating: 0, count: Int(TS_ENGINE_REPLY_CAPACITY))
        let status = bytes.withUnsafeBytes { p in
            out.withUnsafeMutableBufferPointer { reply in
                ts_engine_call(handle, p.bindMemory(to: CChar.self).baseAddress, p.count, reply.baseAddress, reply.count)
            }
        }
        guard status == 0 else { throw TailShareError.abi(status) }
        guard let n = out.firstIndex(of: 0) else { throw TailShareError.invalidReply }
        let data = out.withUnsafeBytes { Data($0.prefix(n)) }
        guard let result = try JSONSerialization.jsonObject(with: data) as? [String: Any],
              let code = result["code"] as? String else { throw TailShareError.invalidReply }
        guard code == "ok" else { throw TailShareError.rejected(code) }
        return result
    }
}
