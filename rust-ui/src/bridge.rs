//! Use the hosting backend or start an adjacent one. No shell, PATH lookup, or implicit connect.
use crate::locale::Status;
use eframe::egui;
use serde_json::{json, Value};
use std::io::{BufRead, BufReader, Read, Write};
use std::process::{Child, Command, Stdio};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::mpsc::{self, Receiver, SyncSender, TrySendError};
use std::sync::Arc;
use std::thread;
use std::time::Duration;

const COMMAND_LIMIT: usize = 512 << 10;
const EVENT_LIMIT: u64 = 1 << 20;
fn stopped_error() -> Status {
    Status::new(
        "Процесс TailShare остановлен",
        "The TailShare process has stopped",
    )
}
fn start_error() -> Status {
    Status::new(
        "Не удалось запустить локальный процесс TailShare",
        "Could not start the local TailShare process",
    )
}

/// Only intermediate byte counts may be dropped under backpressure.
/// An initial zero-byte progress event can acknowledge an accepted offer.
fn enqueue(events: &SyncSender<Value>, event: Value, ctx: &egui::Context) -> bool {
    let Some(kind) = event["type"].as_str() else {
        return false;
    };
    let intermediate = kind == "progress"
        && matches!((event["done"].as_u64(), event["total"].as_u64()),
                    (Some(done), Some(total)) if done > 0 && done < total);
    if kind == "shell" {
        crate::shell::wake_window();
    }
    match events.try_send(event) {
        Ok(()) => {}
        Err(TrySendError::Disconnected(_)) => return false,
        Err(TrySendError::Full(event)) => {
            // A hidden window may have stopped polling just as we filled
            // the queue. Wake it before waiting for a free slot.
            crate::shell::refresh_hidden();
            if intermediate {
                return true;
            }
            if events.send(event).is_err() {
                return false;
            }
        }
    }
    ctx.request_repaint();
    crate::shell::refresh_hidden();
    true
}

pub struct Bridge {
    child: Option<Child>,
    commands: Option<SyncSender<Vec<u8>>>,
    events: Option<Receiver<Value>>,
    stopped: Arc<AtomicBool>,
    eof: Receiver<()>,
}

pub fn hosted() -> bool {
    std::env::args_os().skip(1).eq(["--host-stdio"])
        || std::env::args_os().skip(1).eq(["--host-stdio", "--tray"])
}

impl Bridge {
    pub fn start(ctx: egui::Context) -> Result<Self, Status> {
        // In hosted mode the Go parent owns the backend and both pipe ends.
        // Never start another backend or send diagnostics to stdout.
        if hosted() {
            return Self::attach(ctx, None, std::io::stdout(), std::io::stdin());
        }
        let exe = std::env::current_exe().map_err(|_| start_error())?;
        let backend = exe.with_file_name(format!("tailshare{}", std::env::consts::EXE_SUFFIX));
        let meta = backend.symlink_metadata().map_err(|_| {
            Status::new(
                "Рядом с интерфейсом нет исполняемого файла TailShare",
                "TailShare executable missing from the app folder",
            )
        })?;
        if !meta.is_file() || backend.as_os_str().eq_ignore_ascii_case(exe.as_os_str()) {
            return Err(start_error());
        }
        let mut cmd = Command::new(&backend);
        #[cfg(windows)]
        {
            use std::os::windows::{fs::MetadataExt, process::CommandExt};
            if meta.file_attributes() & 0x400 != 0 {
                // FILE_ATTRIBUTE_REPARSE_POINT
                return Err(start_error());
            }
            cmd.creation_flags(0x0800_0000); // CREATE_NO_WINDOW
        }
        let mut child = cmd
            .arg("stdio")
            .current_dir(backend.parent().ok_or_else(start_error)?)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .map_err(|_| start_error())?;
        let input = child.stdin.take().expect("piped stdin");
        let output = child.stdout.take().expect("piped stdout");
        Self::attach(ctx, Some(child), input, output)
    }

    fn attach(
        ctx: egui::Context,
        child: Option<Child>,
        mut input: impl Write + Send + 'static,
        output: impl Read + Send + 'static,
    ) -> Result<Self, Status> {
        let (commands, requests) = mpsc::sync_channel::<Vec<u8>>(16);
        let (updates, events) = mpsc::sync_channel(64);
        let (ended, eof) = mpsc::sync_channel(1);
        let stopped = Arc::new(AtomicBool::new(false));
        // Construct before starting workers so a thread creation failure also reaps the child.
        let bridge = Self {
            child,
            commands: Some(commands),
            events: Some(events),
            stopped: stopped.clone(),
            eof,
        };
        let closing = stopped.clone();
        thread::Builder::new()
            .name("tailshare-commands".into())
            .spawn(move || {
                while let Ok(frame) = requests.recv() {
                    if closing.load(Ordering::Acquire)
                        || input.write_all(&frame).and_then(|_| input.flush()).is_err()
                    {
                        break;
                    }
                }
                // Dropping stdin signals EOF and cancels outstanding sends in the backend.
            })
            .map_err(|_| start_error())?;

        thread::Builder::new()
            .name("tailshare-events".into())
            .spawn(move || {
                let mut reader = BufReader::new(output);
                let mut line = Vec::new();
                // The UI never waits for I/O. Backpressure preserves consent and completion events.
                loop {
                    line.clear();
                    if reader
                        .by_ref()
                        .take(EVENT_LIMIT)
                        .read_until(b'\n', &mut line)
                        .is_err()
                        || line.last() != Some(&b'\n')
                    {
                        break;
                    }
                    let Ok(event) = serde_json::from_slice::<Value>(&line) else {
                        break;
                    };
                    if !enqueue(&updates, event, &ctx) {
                        break;
                    }
                }
                let _ = ended.send(());
                if !stopped.swap(true, Ordering::AcqRel) {
                    enqueue(
                        &updates,
                        json!({"type":"backend-exit","message":"Процесс TailShare остановлен","messageEn":"The TailShare process has stopped"}),
                        &ctx,
                    );
                }
            })
            .map_err(|_| start_error())?;
        Ok(bridge)
    }

    pub fn send(&self, msg: Value) -> Result<(), Status> {
        if self.stopped.load(Ordering::Acquire) {
            return Err(stopped_error());
        }
        if !msg["cmd"].is_string() {
            return Err(Status::new("Неизвестная команда", "Unknown command"));
        }
        let mut frame = serde_json::to_vec(&msg).map_err(|_| {
            Status::new("Ошибка кодирования команды", "Could not encode the command")
        })?;
        frame.push(b'\n');
        if frame.len() > COMMAND_LIMIT {
            return Err(Status::new(
                "Команда превышает 512 КиБ",
                "Command exceeds 512 KiB",
            ));
        }
        self.commands
            .as_ref()
            .ok_or_else(stopped_error)?
            .try_send(frame)
            .map_err(|e| match e {
                TrySendError::Full(_) => {
                    Status::new("Очередь команд заполнена", "Command queue is full")
                }
                TrySendError::Disconnected(_) => stopped_error(),
            })
    }

    pub fn poll(&self) -> Option<Value> {
        self.events.as_ref()?.try_recv().ok()
    }
}

impl Drop for Bridge {
    fn drop(&mut self) {
        self.stopped.store(true, Ordering::Release);
        self.commands.take();
        self.events.take(); // unblock a reader waiting for queue capacity
                            // The parent observes EOF when the hosted UI exits. Waiting for the
                            // parent to close its event pipe here could deadlock shutdown.
        let Some(child) = self.child.as_mut() else {
            return;
        };
        let _ = self.eof.recv_timeout(Duration::from_secs(2));
        if !matches!(child.try_wait(), Ok(Some(_))) {
            let _ = child.kill();
            let _ = child.wait();
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn slow_consumer_keeps_consent_and_completion() {
        let (tx, rx) = mpsc::sync_channel(1);
        let (signal, dropped) = mpsc::channel();
        let writer = thread::spawn(move || {
            let ctx = egui::Context::default();
            assert!(enqueue(&tx, json!({"type":"offer"}), &ctx));
            for done in 1..100 {
                assert!(enqueue(
                    &tx,
                    json!({"type":"progress","done":done,"total":100}),
                    &ctx
                ));
            }
            signal.send(()).unwrap();
            for done in [0, 100] {
                assert!(enqueue(
                    &tx,
                    json!({"type":"progress","done":done,"total":100}),
                    &ctx
                ));
            }
            assert!(enqueue(&tx, json!({"type":"received"}), &ctx));
        });
        let timeout = Duration::from_secs(3);
        dropped.recv_timeout(timeout).unwrap();
        assert_eq!(rx.recv_timeout(timeout).unwrap()["type"], "offer");
        assert_eq!(rx.recv_timeout(timeout).unwrap()["done"], 0);
        assert_eq!(rx.recv_timeout(timeout).unwrap()["done"], 100);
        assert_eq!(rx.recv_timeout(timeout).unwrap()["type"], "received");
        writer.join().unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn host_round_trip() {
        use std::os::unix::net::UnixStream;
        let (ui, mut host) = UnixStream::pair().unwrap();
        host.set_read_timeout(Some(Duration::from_secs(3))).unwrap();
        let bridge =
            Bridge::attach(egui::Context::default(), None, ui.try_clone().unwrap(), ui).unwrap();
        let events = bridge.events.as_ref().unwrap();
        host.write_all(b"{\"type\":\"interfaces\",\"ips\":[]}\n")
            .unwrap();
        assert_eq!(
            events.recv_timeout(Duration::from_secs(3)).unwrap()["type"],
            "interfaces"
        );
        bridge.send(json!({"cmd":"peers"})).unwrap();
        let mut line = String::new();
        BufReader::new(&host).read_line(&mut line).unwrap();
        assert_eq!(line, "{\"cmd\":\"peers\"}\n");
        drop(host);
        assert_eq!(
            events.recv_timeout(Duration::from_secs(3)).unwrap()["type"],
            "backend-exit"
        );
    }

    #[test]
    #[ignore = "requires an isolated directory without a backend"]
    fn missing_backend() {
        assert!(Bridge::start(egui::Context::default()).is_err());
    }

    #[cfg(target_os = "linux")]
    #[test]
    #[ignore = "requires adjacent tailshare stdio backend"]
    fn drop_reaps_backend() {
        let bridge = Bridge::start(egui::Context::default()).unwrap();
        let pid = bridge.child.as_ref().unwrap().id();
        let event = bridge
            .events
            .as_ref()
            .unwrap()
            .recv_timeout(Duration::from_secs(5))
            .unwrap();
        assert_eq!(event["type"], "interfaces");
        drop(bridge);
        assert!(!std::path::Path::new(&format!("/proc/{pid}")).exists());
    }

    // Copy the real Go backend next to the test executable in an isolated directory.
    #[test]
    #[ignore = "requires adjacent tailshare stdio backend"]
    fn stdio_interfaces_and_exit() {
        let mut bridge = Bridge::start(egui::Context::default()).unwrap();
        let events = bridge.events.as_ref().unwrap();
        let recv = || events.recv_timeout(Duration::from_secs(5)).unwrap();
        let initial = recv();
        assert_eq!(initial["type"], "interfaces");
        assert!(initial["ips"].is_array());
        assert!(bridge
            .send(json!({"cmd":"text", "value":"x".repeat(COMMAND_LIMIT)}))
            .is_err());
        bridge.send(json!({"cmd":"interfaces"})).unwrap();
        assert_eq!(recv()["type"], "interfaces");
        bridge.send(json!({"cmd":"quit"})).unwrap();
        assert_eq!(recv()["type"], "backend-exit");
        assert!(bridge.child.as_mut().unwrap().wait().unwrap().success());
        assert!(bridge.send(json!({"cmd":"interfaces"})).is_err());
        assert!(bridge.poll().is_none());
    }
}
