//! Safe owner of a pinned TailShare engine. Link libtailshare_engine v1.
//! Incoming offers always require an explicit local decision.
use serde_json::{json, Value};
use std::ffi::{c_char, c_int};
use std::fmt;
use std::path::Path;
use std::sync::Mutex;

#[link(name = "tailshare_engine")]
extern "C" {
    fn ts_engine_version() -> u32;
    fn ts_engine_open(json: *const c_char, len: usize, handle: *mut u64) -> c_int;
    fn ts_engine_call(
        handle: u64,
        json: *const c_char,
        len: usize,
        reply: *mut c_char,
        capacity: usize,
    ) -> c_int;
    fn ts_engine_close(handle: u64) -> c_int;
}

#[derive(Debug)]
pub struct Error(pub String);
impl fmt::Display for Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}
impl std::error::Error for Error {}
type Result<T> = std::result::Result<T, Error>;

fn check(status: c_int) -> Result<()> {
    match status {
        0 => Ok(()),
        1 => Err(Error("invalid".into())),
        2 => Err(Error("closed".into())),
        3 => Err(Error("init".into())),
        4 => Err(Error("busy".into())),
        _ => Err(Error("abi".into())),
    }
}
fn invalid() -> Error {
    Error("invalid".into())
}
fn id(reply: Value) -> Result<String> {
    reply["id"].as_str().map(str::to_owned).ok_or_else(invalid)
}

#[derive(Default)]
pub struct Item {
    pub path: String,
    pub name: String,
    pub mime: String,
    pub dir: bool,
}
impl Item {
    fn json(&self) -> Value {
        json!({"path": self.path, "name": self.name, "mime": self.mime, "dir": self.dir})
    }
}
pub struct Part {
    pub kind: String,
    pub value: String,
}
impl Part {
    fn json(&self) -> Value {
        json!({"kind": self.kind, "value": self.value})
    }
}

// Only a single scrubbed allocation is retained across all engines. Do not
// serialize ABI calls: a poll can be waiting on another call's result.
static REPLY: Mutex<Option<Vec<u8>>> = Mutex::new(None);

/// One native engine. Calls may overlap through shared references. Drop
/// releases the handle. Use only one polling consumer.
pub struct Engine(u64);
impl Engine {
    pub fn open(config: &Value) -> Result<Self> {
        // SAFETY: ABI v1 has no retained pointers and only borrows data for this call.
        if unsafe { ts_engine_version() } != 1 {
            return Err(Error("unsupported".into()));
        }
        let data = serde_json::to_vec(config).map_err(|_| invalid())?;
        let mut h = 0;
        check(unsafe { ts_engine_open(data.as_ptr().cast(), data.len(), &mut h) })?;
        Ok(Self(h))
    }
    /// Retains data even on non-ok operation codes. Always inspect the code.
    pub fn call_raw(&self, request: &Value) -> Result<Value> {
        let data = serde_json::to_vec(request).map_err(|_| invalid())?;
        let cached = REPLY.lock().unwrap().take();
        let mut out = cached.unwrap_or_else(|| vec![0u8; 1048577]);
        // SAFETY: out is separate, mutable, and sized for the maximum ABI reply.
        let status = unsafe {
            ts_engine_call(
                self.0,
                data.as_ptr().cast(),
                data.len(),
                out.as_mut_ptr().cast(),
                out.len(),
            )
        };
        let end = out.iter().position(|&b| b == 0).unwrap_or(out.len());
        let reply = check(status).and_then(|_| {
            if end == out.len() {
                return Err(invalid());
            }
            serde_json::from_slice(&out[..end]).map_err(|_| invalid())
        });
        out[..end].fill(0);
        *REPLY.lock().unwrap() = Some(out);
        reply
    }
    /// Generic v1 JSON operation. An error contains a stable code only.
    pub fn call(&self, request: &Value) -> Result<Value> {
        let reply = self.call_raw(request)?;
        match reply["code"].as_str() {
            Some("ok") => Ok(reply),
            Some(code) => Err(Error(code.into())),
            None => Err(invalid()),
        }
    }
    pub fn status(&self) -> Result<Value> {
        self.call(&json!({"op":"status"}))
    }
    pub fn send_file(&self, peer: &str, path: &Path) -> Result<String> {
        let path = path.to_str().ok_or_else(invalid)?;
        id(self.call(&json!({"op":"send","peer":peer,"kind":"file","path":path}))?)
    }
    pub fn send_text(&self, peer: &str, text: &str, link: bool) -> Result<String> {
        let kind = if link { "link" } else { "text" };
        id(self.call(&json!({"op":"send","peer":peer,"kind":kind,"text":text}))?)
    }
    pub fn accept(&self, id: &str) -> Result<()> {
        self.call(&json!({"op":"accept","id":id})).map(|_| ())
    }
    pub fn reject(&self, id: &str) -> Result<()> {
        self.call(&json!({"op":"reject","id":id})).map(|_| ())
    }
    pub fn cancel(&self, id: &str, discard: bool) -> Result<()> {
        let op = if discard { "discard" } else { "cancel" };
        self.call(&json!({"op":op,"id":id})).map(|_| ())
    }
    pub fn poll(&self, timeout_ms: u32) -> Result<Option<Value>> {
        match self.call(&json!({"op":"poll","timeout_ms":timeout_ms})) {
            Ok(mut r) => Ok(Some(r["event"].take())),
            Err(Error(code)) if code == "timeout" => Ok(None),
            Err(e) => Err(e),
        }
    }
    // BEGIN generated by generate.py
    pub fn capabilities(&self) -> Result<Value> {
        self.call(&json!({"op": "capabilities"}))
    }
    pub fn network_status(&self) -> Result<Value> {
        self.call(&json!({"op": "network_status"}))
    }
    pub fn network_peers(&self, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "network_peers", "offset": offset}))
    }
    pub fn network_login(&self, hostname: &str, control_url: &str, allow_custom_control: bool) -> Result<Value> {
        self.call(&json!({"op": "network_login", "hostname": hostname, "control_url": control_url, "allow_custom_control": allow_custom_control}))
    }
    pub fn activity(&self) -> Result<Value> {
        self.call(&json!({"op": "activity"}))
    }
    pub fn storage(&self) -> Result<Value> {
        self.call(&json!({"op": "storage"}))
    }
    pub fn resources(&self) -> Result<Value> {
        self.call(&json!({"op": "resources"}))
    }
    pub fn resource_update(&self, preset: &str) -> Result<Value> {
        self.call(&json!({"op": "resource_update", "preset": preset}))
    }
    pub fn resource_thermal(&self, name: &str) -> Result<Value> {
        self.call(&json!({"op": "resource_thermal", "name": name}))
    }
    pub fn resource_pressure(&self, name: &str, allow: bool) -> Result<Value> {
        self.call(&json!({"op": "resource_pressure", "name": name, "allow": allow}))
    }
    pub fn resource_trim(&self) -> Result<Value> {
        self.call(&json!({"op": "resource_trim"}))
    }
    pub fn peer_capabilities(&self, peer: &str) -> Result<Value> {
        self.call(&json!({"op": "peer_capabilities", "peer": peer}))
    }
    pub fn doctor(&self, peer: &str, samples: i64) -> Result<Value> {
        self.call(&json!({"op": "doctor", "peer": peer, "samples": samples}))
    }
    pub fn probe(&self, peer: &str) -> Result<Value> {
        self.call(&json!({"op": "probe", "peer": peer}))
    }
    pub fn check_delivery(&self, peer: &str, id: &str) -> Result<Value> {
        self.call(&json!({"op": "check_delivery", "peer": peer, "id": id}))
    }
    pub fn partials(&self, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "partials", "offset": offset}))
    }
    pub fn partial_clear(&self) -> Result<Value> {
        self.call(&json!({"op": "partial_clear"}))
    }
    pub fn partial_discard(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "partial_discard", "id": id}))
    }
    pub fn outbox_list(&self, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "outbox_list", "offset": offset}))
    }
    pub fn outbox_next(&self) -> Result<Value> {
        self.call(&json!({"op": "outbox_next"}))
    }
    pub fn outbox_enqueue(&self, peer: &str, path: &str, name: &str, priority: i64, due: i64) -> Result<Value> {
        self.call(&json!({"op": "outbox_enqueue", "peer": peer, "path": path, "name": name, "priority": priority, "due": due}))
    }
    pub fn outbox_pause(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "outbox_pause", "id": id}))
    }
    pub fn outbox_remove(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "outbox_remove", "id": id}))
    }
    pub fn outbox_reconcile(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "outbox_reconcile", "id": id}))
    }
    pub fn outbox_run(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "outbox_run", "id": id}))
    }
    pub fn outbox_retry(&self, id: &str, due: i64) -> Result<Value> {
        self.call(&json!({"op": "outbox_retry", "id": id, "due": due}))
    }
    pub fn batch_items(&self, id: &str, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "batch_items", "id": id, "offset": offset}))
    }
    pub fn accept_selection(&self, id: &str, indices: &[u32]) -> Result<Value> {
        self.call(&json!({"op": "accept_selection", "id": id, "indices": indices}))
    }
    pub fn accept_basis(&self, id: &str, path: &str) -> Result<Value> {
        self.call(&json!({"op": "accept_basis", "id": id, "path": path}))
    }
    pub fn send_batch(&self, peer: &str, items: &[Item], selectable: bool) -> Result<Value> {
        self.call(&json!({"op": "send_batch", "peer": peer, "items": items.iter().map(|row| row.json()).collect::<Vec<_>>(), "selectable": selectable}))
    }
    pub fn send_bundle(&self, peer: &str, items: &[Item], parts: &[Part]) -> Result<Value> {
        self.call(&json!({"op": "send_bundle", "peer": peer, "items": items.iter().map(|row| row.json()).collect::<Vec<_>>(), "parts": parts.iter().map(|row| row.json()).collect::<Vec<_>>()}))
    }
    pub fn send_wifi(&self, peer: &str, text: &str) -> Result<Value> {
        self.call(&json!({"op": "send_wifi", "peer": peer, "text": text}))
    }
    pub fn send_stream(&self, peer: &str, path: &str, name: &str, mime: &str) -> Result<Value> {
        self.call(&json!({"op": "send_stream", "peer": peer, "path": path, "name": name, "mime": mime}))
    }
    pub fn stream_read(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "stream_read", "id": id}))
    }
    pub fn send_snapshot(&self, peer: &str, path: &str, name: &str, mime: &str, version: &str) -> Result<Value> {
        self.call(&json!({"op": "send_snapshot", "peer": peer, "path": path, "name": name, "mime": mime, "version": version}))
    }
    pub fn send_prehashed(&self, peer: &str, path: &str, name: &str, mime: &str) -> Result<Value> {
        self.call(&json!({"op": "send_prehashed", "peer": peer, "path": path, "name": name, "mime": mime}))
    }
    pub fn routes(&self, peer: &str) -> Result<Value> {
        self.call(&json!({"op": "routes", "peer": peer}))
    }
    pub fn route_update(&self, peer: &str, name: &str, available: bool, metered: bool) -> Result<Value> {
        self.call(&json!({"op": "route_update", "peer": peer, "name": name, "available": available, "metered": metered}))
    }
    pub fn extension_list(&self) -> Result<Value> {
        self.call(&json!({"op": "extension_list"}))
    }
    pub fn extension_revoke(&self) -> Result<Value> {
        self.call(&json!({"op": "extension_revoke"}))
    }
    pub fn extension_pending(&self) -> Result<Value> {
        self.call(&json!({"op": "extension_pending"}))
    }
    pub fn extension_reply(&self, id: &str, text: &str, allow: bool) -> Result<Value> {
        self.call(&json!({"op": "extension_reply", "id": id, "text": text, "allow": allow}))
    }
    pub fn extension_publish(&self, name: &str, text: &str) -> Result<Value> {
        self.call(&json!({"op": "extension_publish", "name": name, "text": text}))
    }
    pub fn extension_call(&self, name: &str, text: &str, allow: bool) -> Result<Value> {
        self.call(&json!({"op": "extension_call", "name": name, "text": text, "allow": allow}))
    }
    pub fn drive_catalog(&self, peer: &str, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_catalog", "peer": peer, "offset": offset}))
    }
    pub fn drive_catalog_with_timeout(&self, peer: &str, offset: i64, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_catalog", "peer": peer, "offset": offset, "timeout_ms": timeout_ms}))
    }
    pub fn drive_cas_stats(&self, peer: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_stats", "peer": peer}))
    }
    pub fn drive_cas_stats_with_timeout(&self, peer: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_stats", "peer": peer, "timeout_ms": timeout_ms}))
    }
    pub fn drive_cas_verify(&self, peer: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_verify", "peer": peer}))
    }
    pub fn drive_cas_verify_with_timeout(&self, peer: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_verify", "peer": peer, "timeout_ms": timeout_ms}))
    }
    pub fn drive_cas_clear(&self, peer: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_clear", "peer": peer}))
    }
    pub fn drive_cas_clear_with_timeout(&self, peer: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_clear", "peer": peer, "timeout_ms": timeout_ms}))
    }
    pub fn drive_cas_prime(&self, peer: &str, path: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_prime", "peer": peer, "path": path}))
    }
    pub fn drive_cas_prime_with_timeout(&self, peer: &str, path: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_prime", "peer": peer, "path": path, "timeout_ms": timeout_ms}))
    }
    pub fn drive_cas_export(&self, peer: &str, id: &str, path: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_export", "peer": peer, "id": id, "path": path}))
    }
    pub fn drive_cas_export_with_timeout(&self, peer: &str, id: &str, path: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_export", "peer": peer, "id": id, "path": path, "timeout_ms": timeout_ms}))
    }
    pub fn drive_cas_fetch(&self, peer: &str, id: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_fetch", "peer": peer, "id": id}))
    }
    pub fn drive_cas_fetch_with_timeout(&self, peer: &str, id: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_fetch", "peer": peer, "id": id, "timeout_ms": timeout_ms}))
    }
    pub fn drive_cas_read(&self, peer: &str, id: &str, offset: i64, length: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_read", "peer": peer, "id": id, "offset": offset, "length": length}))
    }
    pub fn drive_cas_read_with_timeout(&self, peer: &str, id: &str, offset: i64, length: i64, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_cas_read", "peer": peer, "id": id, "offset": offset, "length": length, "timeout_ms": timeout_ms}))
    }
    pub fn drive_read(&self, peer: &str, id: &str, offset: i64, length: i64, offline: bool) -> Result<Value> {
        self.call(&json!({"op": "drive_read", "peer": peer, "id": id, "offset": offset, "length": length, "offline": offline}))
    }
    pub fn drive_read_with_timeout(&self, peer: &str, id: &str, offset: i64, length: i64, offline: bool, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_read", "peer": peer, "id": id, "offset": offset, "length": length, "offline": offline, "timeout_ms": timeout_ms}))
    }
    pub fn drive_fetch(&self, peer: &str, id: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_fetch", "peer": peer, "id": id}))
    }
    pub fn drive_fetch_with_timeout(&self, peer: &str, id: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_fetch", "peer": peer, "id": id, "timeout_ms": timeout_ms}))
    }
    pub fn drive_repair(&self, peer: &str, id: &str, path: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_repair", "peer": peer, "id": id, "path": path}))
    }
    pub fn drive_repair_with_timeout(&self, peer: &str, id: &str, path: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_repair", "peer": peer, "id": id, "path": path, "timeout_ms": timeout_ms}))
    }
    pub fn drive_set_limit(&self, quota: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_set_limit", "quota": quota}))
    }
    pub fn drive_set_limit_with_timeout(&self, quota: i64, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_set_limit", "quota": quota, "timeout_ms": timeout_ms}))
    }
    pub fn drive_purge_revoked(&self, peer: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_purge_revoked", "peer": peer}))
    }
    pub fn drive_purge_revoked_with_timeout(&self, peer: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_purge_revoked", "peer": peer, "timeout_ms": timeout_ms}))
    }
    pub fn drive_publish(&self, peer: &str, path: &str, ttl_seconds: i64, times: bool) -> Result<Value> {
        self.call(&json!({"op": "drive_publish", "peer": peer, "path": path, "ttl_seconds": ttl_seconds, "times": times}))
    }
    pub fn drive_stop(&self) -> Result<Value> {
        self.call(&json!({"op": "drive_stop"}))
    }
    pub fn drive_grant(&self, peer: &str, share: &str, path: &str, quota: i64, ttl_seconds: i64, resume: bool) -> Result<Value> {
        self.call(&json!({"op": "drive_grant", "peer": peer, "share": share, "path": path, "quota": quota, "ttl_seconds": ttl_seconds, "resume": resume}))
    }
    pub fn drive_revoke(&self) -> Result<Value> {
        self.call(&json!({"op": "drive_revoke"}))
    }
    pub fn drive_write(&self, peer: &str, share: &str, name: &str, path: &str, previous: &str, resume: bool) -> Result<Value> {
        self.call(&json!({"op": "drive_write", "peer": peer, "share": share, "name": name, "path": path, "previous": previous, "resume": resume}))
    }
    pub fn drive_write_with_timeout(&self, peer: &str, share: &str, name: &str, path: &str, previous: &str, resume: bool, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_write", "peer": peer, "share": share, "name": name, "path": path, "previous": previous, "resume": resume, "timeout_ms": timeout_ms}))
    }
    pub fn drive_write_raw(&self, peer: &str, share: &str, name: &str, path: &str, previous: &str, resume: bool, timeout_ms: i64) -> Result<Value> {
        self.call_raw(&json!({"op": "drive_write", "peer": peer, "share": share, "name": name, "path": path, "previous": previous, "resume": resume, "timeout_ms": timeout_ms}))
    }
    pub fn drive_discard(&self, peer: &str, share: &str, name: &str, path: &str, previous: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_discard", "peer": peer, "share": share, "name": name, "path": path, "previous": previous}))
    }
    pub fn drive_discard_with_timeout(&self, peer: &str, share: &str, name: &str, path: &str, previous: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_discard", "peer": peer, "share": share, "name": name, "path": path, "previous": previous, "timeout_ms": timeout_ms}))
    }
    pub fn drive_pin(&self, peer: &str, id: &str, name: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_pin", "peer": peer, "id": id, "name": name}))
    }
    pub fn drive_pin_with_timeout(&self, peer: &str, id: &str, name: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_pin", "peer": peer, "id": id, "name": name, "timeout_ms": timeout_ms}))
    }
    pub fn drive_pins(&self, peer: &str, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_pins", "peer": peer, "offset": offset}))
    }
    pub fn drive_pins_with_timeout(&self, peer: &str, offset: i64, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_pins", "peer": peer, "offset": offset, "timeout_ms": timeout_ms}))
    }
    pub fn drive_clear(&self, peer: &str) -> Result<Value> {
        self.call(&json!({"op": "drive_clear", "peer": peer}))
    }
    pub fn drive_clear_with_timeout(&self, peer: &str, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_clear", "peer": peer, "timeout_ms": timeout_ms}))
    }
    pub fn drive_usage(&self) -> Result<Value> {
        self.call(&json!({"op": "drive_usage"}))
    }
    pub fn drive_usage_with_timeout(&self, timeout_ms: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_usage", "timeout_ms": timeout_ms}))
    }
    pub fn drive_prompt(&self, id: &str, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "drive_prompt", "id": id, "offset": offset}))
    }
    pub fn drive_decide(&self, id: &str, allow: bool) -> Result<Value> {
        self.call(&json!({"op": "drive_decide", "id": id, "allow": allow}))
    }
    pub fn sync_run(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "sync_run", "id": id}))
    }
    pub fn sync_pause(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "sync_pause", "id": id}))
    }
    pub fn sync_resume(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "sync_resume", "id": id}))
    }
    pub fn sync_retry(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "sync_retry", "id": id}))
    }
    pub fn sync_arm(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "sync_arm", "id": id}))
    }
    pub fn sync_backups(&self, id: &str, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "sync_backups", "id": id, "offset": offset}))
    }
    pub fn sync_delete(&self, id: &str, name: &str) -> Result<Value> {
        self.call(&json!({"op": "sync_delete", "id": id, "name": name}))
    }
    pub fn sync_status(&self) -> Result<Value> {
        self.call(&json!({"op": "sync_status"}))
    }
    pub fn sync_partials(&self, id: &str, offset: i64) -> Result<Value> {
        self.call(&json!({"op": "sync_partials", "id": id, "offset": offset}))
    }
    pub fn sync_clear(&self, id: &str) -> Result<Value> {
        self.call(&json!({"op": "sync_clear", "id": id}))
    }
    // END generated by generate.py
}
impl Drop for Engine {
    fn drop(&mut self) {
        // SAFETY: this is the unique owner of the handle, after all borrows ended.
        unsafe {
            ts_engine_close(self.0);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn exchange() -> Result<()> {
        let dir = std::env::temp_dir().join(format!("ts-rust-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        {
            let a = json!({"profile":dir.join("a")});
            let sender_pin = Engine::open(&a)?.status()?["pin"].clone();
            let rx = Engine::open(
                &json!({"profile":dir.join("b"),"listen":"127.0.0.1:0","peers":[{"id":"a","pin":sender_pin,"address":"127.0.0.1:0"}]}),
            )?;
            assert_eq!(rx.capabilities()?["data"]["features"], 2);
            rx.resource_update("eco")?;
            assert_eq!(rx.drive_catalog_with_timeout("a", 0, -1).unwrap_err().0, "invalid");
            assert_eq!(rx.drive_write_raw("a", "Docs", "notes", "/fake", "", true, 1000)?["code"], "rejected");
            assert_eq!(rx.sync_status().unwrap_err().0, "rejected");
            let remote = rx.status()?;
            let tx = Engine::open(
                &json!({"profile":dir.join("a"),"peers":[{"id":"b","pin":remote["pin"],"address":remote["address"]}]}),
            )?;
            assert_eq!(
                tx.send_text("wrong", "hello", false).unwrap_err().0,
                "untrusted"
            );
            let job = tx.send_text("b", "hello 🌏", false)?;
            let offer = rx.poll(5000)?.unwrap();
            assert_eq!(offer["type"], "offer");
            assert_eq!(offer["peer"], "a");
            rx.accept(offer["id"].as_str().unwrap())?;
            assert_eq!(rx.poll(5000)?.unwrap()["type"], "accepted");
            assert_eq!(rx.poll(5000)?.unwrap()["text"], "hello 🌏");
            let sent = tx.poll(5000)?.unwrap();
            assert_eq!(sent["id"], job);
            assert_eq!(sent["type"], "sent");
        }
        std::fs::remove_dir_all(&dir).unwrap();
        Ok(())
    }
}
