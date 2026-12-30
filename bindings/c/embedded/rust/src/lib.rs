//! Safe owner of a pinned TailShare engine. Link libtailshare_engine v1.
//! Incoming offers always require an explicit local decision.
use serde_json::{json, Value};
use std::ffi::{c_char, c_int};
use std::fmt;
use std::path::Path;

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
    /// Generic v1 JSON operation. An error contains a stable code only.
    pub fn call(&self, request: &Value) -> Result<Value> {
        let data = serde_json::to_vec(request).map_err(|_| invalid())?;
        let mut out = vec![0u8; 1048577];
        // SAFETY: out is separate, mutable, and sized for the maximum ABI reply.
        check(unsafe {
            ts_engine_call(
                self.0,
                data.as_ptr().cast(),
                data.len(),
                out.as_mut_ptr().cast(),
                out.len(),
            )
        })?;
        let end = out.iter().position(|&b| b == 0).ok_or_else(invalid)?;
        let reply: Value = serde_json::from_slice(&out[..end]).map_err(|_| invalid())?;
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
