#![cfg_attr(windows, windows_subsystem = "windows")]
mod appearance;
mod bridge;
#[cfg(windows)]
mod chrome;
mod direct;
mod drive;
mod locale;
mod material;
mod mcp;
#[cfg(any(windows, test))]
mod picker;
#[cfg(any(windows, test))]
mod quickdrop;
mod review;
mod setup;
mod shell;
#[cfg(windows)]
mod start_menu;
#[cfg(windows)]
mod startup;
mod style;
#[cfg(windows)]
mod toast;
mod tools;
#[cfg(windows)]
fn portable() -> Option<&'static std::path::Path> {
    static ROOT: std::sync::OnceLock<Option<PathBuf>> = std::sync::OnceLock::new();
    ROOT.get_or_init(|| {
        let exe = std::env::current_exe().ok()?;
        if exe
            .with_file_name("TailShare.portable")
            .try_exists()
            .unwrap_or(true)
        {
            Some(exe.with_file_name("Data"))
        } else {
            None
        }
    })
    .as_deref()
}
use crate::locale::{local_format, tr, Status};
use eframe::egui::{self, *};
use serde_json::{json, Value};
use std::collections::VecDeque;
use std::path::PathBuf;
use style::*;

fn s<'a>(v: &'a Value, k: &str) -> &'a str {
    v[k].as_str().unwrap_or_default()
}
fn yes(v: &Value, k: &str) -> bool {
    v[k] == true
}
fn recipient_id<'a>(peers: &'a [Value], target: &str) -> Option<&'a str> {
    if target.is_empty() {
        return None;
    }
    peers
        .iter()
        .find(|p| yes(p, "trusted") && s(p, "target") == target && !s(p, "fp").is_empty())
        .map(|p| s(p, "id"))
}
fn transfer_percent(active: &[Value]) -> Option<u8> {
    transfer_percent_iter(active.iter())
}
fn transfer_percent_iter<'a>(active: impl Iterator<Item = &'a Value>) -> Option<u8> {
    let (mut done, mut total) = (0u128, 0u128);
    for v in active.filter(|v| s(v, "type") == "progress") {
        let n = v["total"].as_u64()?;
        if n == 0 {
            return None;
        }
        total += u128::from(n);
        done += u128::from(v["done"].as_u64()?.min(n));
    }
    (total > 0).then(|| (done * 100 / total) as u8)
}

fn amount(n: u64) -> String {
    let mut value = n as f64;
    let suffixes = if locale::russian() {
        ["Б", "КиБ", "МиБ", "ГиБ", "ТиБ"]
    } else {
        ["B", "KiB", "MiB", "GiB", "TiB"]
    };
    for (i, suffix) in suffixes.into_iter().enumerate() {
        if value < 1024. || i + 1 == suffixes.len() {
            return if i == 0 {
                format!("{n} {suffix}")
            } else {
                format!("{value:.1} {suffix}")
            };
        }
        value /= 1024.;
    }
    unreachable!()
}
fn title(v: &Value) -> String {
    let t = match s(v, "kind") {
        "text" => tr("Текст", "Text"),
        "link" => tr("Ссылка", "Link"),
        "image" => tr("Фото", "Image"),
        "batch" => tr("Набор", "Bundle"),
        "file" => tr("Файл", "File"),
        _ => tr("Передача", "Transfer"),
    };
    let name = s(v, "name");
    if name.is_empty() || s(v, "kind") == "batch" {
        t.to_owned()
    } else {
        format!("{t}  ·  {name}")
    }
}
#[derive(Default, Clone, PartialEq)]
struct Draft {
    paths: Vec<String>,
    text: String,
    link: bool,
}
impl Draft {
    fn empty(&self) -> bool {
        self.paths.is_empty() && self.text.is_empty()
    }
    fn message(&self, peer: &Value) -> Result<Value, Status> {
        if !yes(peer, "trusted") || s(peer, "fp").len() != 64 || s(peer, "id").is_empty() {
            return Err(Status::new(
                "Выберите доверенное устройство",
                "Select a trusted device",
            ));
        }
        if self.empty()
            || self.text.contains('\0')
            || self.text.len() > if self.link { 16384 } else { 65536 }
        {
            return Err(Status::new(
                "Проверьте длину текста или ссылки",
                "Check the text or link length",
            ));
        }
        if self.paths.len() > 32 {
            return Err(Status::new(
                "Выберите до 32 объектов",
                "Select up to 32 items",
            ));
        }
        let mut msg = json!({"id":peer["id"],"fp":peer["fp"]});
        if self.paths.is_empty() {
            msg["cmd"] = json!(if self.link { "send" } else { "text" });
            msg["value"] = json!(self.text);
        } else {
            msg["paths"] = json!(self.paths);
            if self.text.is_empty() {
                msg["cmd"] = json!("selection")
            } else {
                msg["cmd"] = json!("bundle");
                msg["parts"] = json!([{"kind":if self.link{"link"}else{"text"},"value":self.text}]);
            }
        }
        Ok(msg)
    }
    fn add(&mut self, paths: Vec<PathBuf>) -> Result<(), Status> {
        let paths: Vec<_> = paths
            .into_iter()
            .map(|p| {
                p.into_os_string()
                    .into_string()
                    .map_err(|_| Status::new("Недопустимый путь", "Invalid path"))
            })
            .collect::<Result<_, _>>()?;
        if self.paths.len() + paths.len() > 32 {
            return Err(Status::new(
                "Не более 32 файлов и папок",
                "Choose up to 32 files and folders",
            ));
        }
        for p in paths {
            if !self.paths.contains(&p) {
                self.paths.push(p)
            }
        }
        Ok(())
    }
}
struct Decision {
    review: Option<review::Review>,
    title: String,
    details: String,
    command: Value,
    clear: bool,
}
impl Decision {
    fn pick_recipient(draft: &Draft) -> Self {
        Self {
            title: tr("Отправить", "Send").into(),
            review: Some(review::Review::picker(draft)),
            details: String::new(),
            command: Value::Null,
            clear: true,
        }
    }
}

struct App {
    material: material::Material,
    appearance: appearance::Appearance,
    bridge: Option<bridge::Bridge>,
    tray: Option<shell::Tray>,
    setup: setup::Setup,
    tab: usize,
    me: String,
    network: String,
    selected: String,
    direct: direct::Direct,
    drive: drive::Drive,
    tools: tools::Tools,
    peers: Vec<Value>,
    status: Status,
    error: bool,
    draft: Draft,
    pending: Option<(String, Draft)>,
    serial: u64,
    confirm: Option<Decision>,
    active: Vec<Value>,
    partials: Vec<Value>,
    resumable: Vec<Value>,
    history: VecDeque<Value>,
    exit: bool,
    #[cfg(windows)]
    startup: startup::Startup,
    #[cfg(windows)]
    quick_drop: quickdrop::QuickDrop,
    start_hidden: bool,
    hidden: bool,
    web: bool,
    mcp: mcp::Access,
}
impl App {
    fn new(cc: &eframe::CreationContext<'_>) -> Self {
        setup(&cc.egui_ctx);
        #[cfg(windows)]
        chrome::install(cc);
        let bridge = bridge::Bridge::start(cc.egui_ctx.clone());
        let status = bridge
            .as_ref()
            .err()
            .cloned()
            .unwrap_or_else(|| Status::new("Подключаемся…", "Connecting…"));
        let tray = shell::Tray::for_window(cc).ok();
        let mut a = Self {
            material: material::Material::new(cc),
            appearance: appearance::Appearance::new(&cc.egui_ctx),
            #[cfg(windows)]
            startup: Default::default(),
            #[cfg(windows)]
            quick_drop: quickdrop::QuickDrop::new(),
            start_hidden: tray.is_some()
                && std::env::args_os().nth(2).is_some_and(|a| a == "--tray"),
            tray,
            setup: Default::default(),
            tab: 0,
            me: String::new(),
            network: String::new(),
            selected: String::new(),
            direct: Default::default(),
            drive: drive::Drive::new(),
            tools: Default::default(),
            peers: vec![],
            status,
            error: bridge.is_err(),
            bridge: bridge.ok(),
            draft: Default::default(),
            pending: None,
            serial: 0,
            confirm: None,
            active: vec![],
            partials: vec![],
            resumable: vec![],
            history: VecDeque::new(),
            exit: false,
            hidden: false,
            web: false,
            mcp: Default::default(),
        };
        if a.bridge.is_some() {
            a.send(json!({"cmd":"connect","ip":"resume"}));
        }
        a
    }
    fn warn(&mut self, text: Status) {
        self.error = true;
        self.status = text
    }
    fn send(&mut self, m: Value) -> bool {
        if self.tools.blocks(s(&m, "cmd")) {
            self.warn(Status::new(
                "Сначала остановите инструмент",
                "Stop the tool first",
            ));
            return false;
        }
        if let Some(b) = &self.bridge {
            match b.send(m) {
                Ok(()) => return true,
                Err(e) => self.warn(e),
            }
        }
        false
    }
    fn reset(&mut self) {
        self.mcp = Default::default();
        self.peers.clear();
        self.direct = Default::default();
        self.tools = Default::default();
        self.drive.reset();
        self.selected.clear();
        self.me.clear();
        self.network.clear();
        self.confirm = None;
        self.pending = None;
        self.active.clear();
        self.partials.clear();
        self.resumable.clear();
        self.history.clear();
    }
    fn reveal(&mut self, ctx: &Context) {
        self.hidden = false;
        ctx.send_viewport_cmd(ViewportCommand::Visible(true));
        ctx.send_viewport_cmd(ViewportCommand::Minimized(false));
        ctx.send_viewport_cmd(ViewportCommand::Focus);
    }
    fn shell_request(&mut self, ctx: &Context, v: &Value) {
        let paths: Vec<String> = serde_json::from_value(v["paths"].clone()).unwrap_or_default();
        let value = s(v, "value");
        let target = s(v, "target");
        if !target.is_empty() && target != "pair" {
            let accepted =
                !paths.is_empty() && value.is_empty() && self.queue_direct(target, paths);
            self.send(json!({"cmd":"previewed","id":v["id"],"accepted":accepted}));
            return;
        }
        self.reveal(ctx);
        let offered = !paths.is_empty() || !value.is_empty();
        let accepted = !offered || self.draft.empty() && self.confirm.is_none();
        if accepted && offered {
            self.selected.clear();
            self.tab = 0;
            self.draft = Draft {
                paths,
                text: value.to_owned(),
                link: s(v, "kind") == "link",
            };
            self.status = Status::new(
                "Проверьте содержимое и выберите получателя",
                "Review the contents and choose a recipient",
            );
            self.error = false;

            if target == "pair" {
                self.tab = 2;
            } else if !self.draft.paths.is_empty() {
                self.confirm = Some(Decision::pick_recipient(&self.draft));
            }
        } else if !accepted {
            self.warn(Status::new(
                "Завершите или очистите текущий черновик, затем повторите выбор",
                "Finish or clear the current draft, then select the items again",
            ))
        }
        self.send(json!({"cmd":"previewed","id":v["id"],"accepted":accepted}));
    }
    fn event(&mut self, ctx: &Context, mut v: Value) {
        #[cfg(windows)]
        if matches!(s(&v, "type"), "ready" | "disconnected" | "backend-exit") {
            picker::invalidate(ctx);
        }
        self.setup.update(ctx, &v);
        if s(&v, "type") != "progress" {
            self.direct_event(&v);
        }
        if matches!(s(&v, "type"), "error" | "started")
            && self
                .pending
                .as_ref()
                .is_some_and(|(id, _)| id == s(&v, "request"))
        {
            let (_, old) = self.pending.take().unwrap();
            if s(&v, "type") == "started" && old == self.draft {
                self.draft = Draft::default();
            }
        }
        match s(&v, "type") {
            "auto-state" => {
                self.network = if s(&v, "ip").is_empty() {
                    "Tailscale".into()
                } else {
                    "Tailscale + LAN".into()
                };
            }
            "partials" => self.partials = v["items"].as_array().cloned().unwrap_or_default(),
            "resumable" => self.resumable = v["items"].as_array().cloned().unwrap_or_default(),
            "mcp" if !self.me.is_empty() => {
                if !yes(&v, "enabled") || !s(&v, "error").is_empty() {
                    self.expire_mcp(None);
                }
                self.mcp.receive(&v);
            }
            "mcp-confirm" => self.mcp_prompt(ctx, &v),
            "mcp-expired" => self.expire_mcp(Some(s(&v, "id"))),
            "web" => self.web = yes(&v, "running"),
            "shell" => self.shell_request(ctx, &v),
            "drive" => {
                self.drive.event(ctx, v);
                self.stop_stale_drive();
            }
            "tool" => self.tools.event(ctx, &v),
            "ready" => {
                self.tools = tools::Tools::new(v["tools"].take());
                if self
                    .confirm
                    .as_ref()
                    .is_some_and(|d| matches!(s(&d.command, "cmd"), "tool" | "mcp-enable"))
                {
                    self.confirm = None;
                }
                self.drive.reset();
                self.me = s(&v, "self").into();
                self.expire_mcp(None);
                self.mcp.set_session(s(&v, "mcpSession"));
                if self.mcp.enabled {
                    self.send(json!({"cmd":"mcp-status"}));
                }
                self.network = if s(&v, "ip") == "auto:" {
                    "Tailscale".into()
                } else if s(&v, "ip").starts_with("auto:") {
                    "Tailscale + LAN".into()
                } else if s(&v, "ip").is_empty() {
                    "Tailscale".into()
                } else {
                    format!("LAN  ·  {}", s(&v, "ip"))
                };
                self.status = Status::new("Подключено", "Connected");
                self.error = false;
            }
            "peers" => {
                let old = self.peer().cloned();
                self.peers = v["peers"].as_array().cloned().unwrap_or_default();
                if old.as_ref().map(|p| &p["fp"]) != self.peer().map(|p| &p["fp"]) {
                    self.selected.clear();
                    if self
                        .confirm
                        .as_ref()
                        .is_some_and(|d| s(&d.command, "cmd") != "mcp-decision")
                    {
                        self.confirm = None;
                    }
                }
                self.drive.validate(&self.peers);
                self.stop_stale_drive();
                self.direct_ready();
            }
            "disconnected" => {
                self.reset();
                self.status = Status::new("Соединение закрыто", "Connection closed");
            }
            "backend-exit" => {
                self.reset();
                self.bridge = None;
                self.warn(Status::event(&v));
            }
            "error" => {
                self.warn(Status::event(&v));
                if self.me.is_empty() && self.draft.empty() {
                    self.tab = 3;
                }
            }
            "status" => {
                self.error = false;
                self.status = Status::event(&v)
            }
            "offer" | "started" | "hashing" | "progress" => {
                if s(&v, "type") == "offer" {
                    if let Some(t) = &self.tray {
                        t.notify(
                            "TailShare",
                            tr("Входящий запрос на передачу", "Incoming transfer request"),
                        )
                    }
                }
                if let Some(i) = self.active.iter().position(|a| a["id"] == v["id"]) {
                    if v["peer"].is_null() {
                        v["peer"] = self.active[i]["peer"].clone()
                    }
                    self.active[i] = v.clone();
                } else {
                    self.active.push(v.clone())
                }
                if s(&v, "type") == "progress" {
                    self.direct_event(&v);
                }
            }
            "received" | "finished" | "cancelled" | "failed" | "expired" => {
                self.active.retain(|a| a["id"] != v["id"]);
                if s(&v, "type") == "received" {
                    self.history.push_front(v);
                    self.history.truncate(16);
                    self.error = false;
                    self.status =
                        Status::new("Получено. Откройте «Входящие»", "Received. Open Inbox")
                } else if s(&v, "type") == "failed" {
                    self.warn(Status::new(
                        "Не удалось принять данные",
                        "Could not receive the transfer",
                    ))
                }
            }
            _ => {}
        }
    }
    fn peer(&self) -> Option<&Value> {
        self.peers.iter().find(|p| s(p, "id") == self.selected)
    }
    fn ask(&mut self, title: &str, details: String, command: Value, clear: bool) {
        self.confirm = Some(Decision {
            review: None,
            title: title.into(),
            details,
            command,
            clear,
        })
    }
    fn review_send(&mut self, peer: &Value) {
        match self.draft.message(peer) {
            Ok(command) => {
                self.confirm = Some(Decision {
                    title: tr("Проверить отправку", "Review transfer").into(),
                    review: Some(review::Review::new(s(peer, "name"), &self.draft)),
                    details: String::new(),
                    command,
                    clear: true,
                });
            }
            Err(err) => self.warn(err),
        }
    }
    fn dialog(&mut self, ctx: &Context) {
        let Some(ref mut d) = self.confirm else {
            return;
        };
        let mut decision = None;
        let c = palette(ctx);
        let frame = Frame::popup(&ctx.style())
            .fill(c.panel)
            .stroke(Stroke::new(1.0_f32, c.border))
            .corner_radius(10)
            .inner_margin(Margin::symmetric(24, 21));
        let mcp = matches!(s(&d.command, "cmd"), "mcp-decision" | "mcp-enable");
        // Never reuse an earlier dialog's active button for an incoming action.
        let modal = if mcp {
            Id::new(("mcp", s(&d.command, "id"), yes(&d.command, "pick")))
        } else {
            Id::new("confirm")
        };
        let r = egui::Modal::new(modal).frame(frame).show(ctx, |ui| {
            ui.set_width((ctx.screen_rect().width() - 88.).clamp(230., 432.));
            ui.label(RichText::new(&d.title).size(20.).strong());
            ui.add_space(12.);
            ScrollArea::vertical()
                .id_salt(&d.title)
                .max_height((ctx.screen_rect().height() - 200.).clamp(80., 340.))
                .show(ui, |ui| {
                    if let Some(review) = &d.review {
                        if review.picker {
                            review.choose(ui, &self.peers, &self.draft, &mut d.command);
                        }
                        review.show(ui, s(&d.command, "id"));
                    } else {
                        ui.add(Label::new(&d.details).wrap());
                    }
                });
            ui.add_space(13.);
            ui.separator();
            ui.add_space(10.);
            ui.columns(2, |cols| {
                let action = if yes(&d.command, "pick") {
                    tr("Выбрать файл…", "Choose file…")
                } else if d.clear {
                    tr("Отправить", "Send")
                } else {
                    tr("Подтвердить", "Confirm")
                };
                let approve = cols[0]
                    .with_layout(Layout::top_down_justified(Align::Center), |ui| {
                        ui.add_enabled_ui(!d.command.is_null(), |ui| primary(ui, action))
                            .inner
                    })
                    .inner;
                let approved = if mcp {
                    approve.clicked_by(PointerButton::Primary)
                } else {
                    approve.clicked()
                };
                if approved {
                    decision = Some(true)
                }
                if cols[1]
                    .add_sized(
                        [cols[1].available_width(), 32.],
                        Button::new(tr("Отменить", "Cancel")),
                    )
                    .clicked()
                {
                    decision = Some(false)
                }
            });
        });
        if r.should_close() {
            decision = Some(false)
        }
        if let Some(ok) = decision {
            let mut d = self.confirm.take().unwrap();
            if d.command["cmd"] == "mcp-decision" {
                self.decide_mcp(ctx, d, ok);
            } else if ok && d.clear {
                self.serial += 1;
                let id = format!("00000000-0000-4000-8000-{:012x}", self.serial);
                d.command["request"] = json!(id);
                if self.send(d.command) {
                    self.pending = Some((id, self.draft.clone()));
                }
            } else if ok && d.command["cmd"] == "tool" {
                self.run_tool(d.command);
            } else if ok && s(&d.command, "cmd").starts_with("drive-") {
                self.drive_send(d.command);
            } else if ok {
                self.send(d.command);
            }
        }
    }
    fn tray_activity(&self) -> shell::Activity {
        if self.me.is_empty() {
            shell::Activity::Offline
        } else if self.active.iter().any(|a| s(a, "type") == "offer") {
            shell::Activity::Request
        } else if !self.active.is_empty() || self.pending.is_some() {
            shell::Activity::Transfer
        } else {
            shell::Activity::Ready
        }
    }
    fn sidebar(&mut self, ctx: &Context) {
        let c = palette(ctx);
        SidePanel::left("devices")
            .exact_width((ctx.screen_rect().width() * 0.235).clamp(222., 280.))
            .resizable(false)
            .frame(
                Frame::new()
                    .fill(self.material.background(c.panel, false))
                    .inner_margin(Margin::symmetric(12, 14)),
            )
            .show(ctx, |ui| {
                if self.tools.exclusive() {
                    ui.disable();
                }
                ui.horizontal(|ui| {
                    ui.add_space(8.);
                    logo(ui);
                });
                ui.add_space(8.);
                ui.spacing_mut().item_spacing.y = 4.;
                for (i, (glyph, title)) in [
                    ("\u{e724}", tr("Отправить", "Send")),
                    ("\u{e896}", tr("Входящие", "Inbox")),
                    ("\u{e8fa}", tr("Сопряжение", "Pairing")),
                    ("\u{e713}", tr("Настройки", "Settings")),
                    ("\u{e8b7}", "Drive"),
                ]
                .iter()
                .enumerate()
                {
                    if i == drive::TAB && !self.drive.enabled {
                        continue;
                    }
                    let text = if i == 1 && !self.history.is_empty() {
                        format!("{title}   {}", self.history.len())
                    } else {
                        title.to_string()
                    };
                    if nav(ui, glyph, &text, self.tab == i).clicked() {
                        self.tab = i;
                        if i == 1 && self.status.ru == "Получено. Откройте «Входящие»"
                        {
                            self.status = Status::new("Получено", "Received")
                        }
                    }
                }
                ui.add_space(8.);
                ui.separator();
                ui.horizontal(|ui| {
                    ui.add_space(6.);
                    ui.label(
                        RichText::new(local_format!(
                            "Устройства   {}",
                            "Devices   {}",
                            self.peers.len()
                        ))
                        .small()
                        .color(c.muted),
                    );
                    ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                        if ui
                            .add(Button::new("\u{e72c}").frame(false))
                            .on_hover_text(tr("Обновить", "Refresh"))
                            .clicked()
                        {
                            self.send(json!({"cmd":"peers"}));
                        }
                    });
                });
                let list_gap = 14.;
                let add_height = 36.;
                let actions_height = 32.;
                let footer =
                    list_gap + add_height + actions_height + 2. * ui.spacing().item_spacing.y;
                ScrollArea::vertical()
                    .id_salt("peers")
                    .max_height((ui.available_height() - footer).max(0.))
                    .auto_shrink([false, false])
                    .show(ui, |ui| {
                        if self.peers.is_empty() {
                            ui.add_space(16.);
                            ui.label(
                                RichText::new(tr(
                                    "Устройства появятся здесь после подключения.",
                                    "Devices will appear here when connected.",
                                ))
                                .color(c.muted),
                            );
                        }
                        for p in &self.peers {
                            let id = s(p, "id");
                            let chosen = self.selected == id;
                            let name = if s(p, "name").is_empty() {
                                id
                            } else {
                                s(p, "name")
                            };
                            let f = Frame::new()
                                .fill(if chosen {
                                    c.selected
                                } else {
                                    Color32::TRANSPARENT
                                })
                                .inner_margin(8)
                                .corner_radius(4)
                                .show(ui, |ui| {
                                    ui.set_width(ui.available_width());
                                    ui.horizontal(|ui| {
                                        device(ui, name, yes(p, "online"));
                                        ui.vertical(|ui| {
                                            ui.add(
                                                Label::new(RichText::new(name).strong()).truncate(),
                                            );
                                            let desc = if !yes(p, "trusted") {
                                                tr("Требуется сопряжение", "Pairing required")
                                            } else if yes(p, "online") {
                                                if s(p, "route").is_empty() {
                                                    tr("В сети", "Online")
                                                } else {
                                                    s(p, "route")
                                                }
                                            } else {
                                                tr("Сопряжено", "Paired")
                                            };
                                            ui.add(
                                                Label::new(RichText::new(desc).small().color(
                                                    if chosen { c.accent } else { c.muted },
                                                ))
                                                .truncate(),
                                            );
                                        });
                                    });
                                });
                            let r = ui
                                .interact(f.response.rect, Id::new(("device", id)), Sense::click())
                                .on_hover_text(id);
                            if r.hovered() {
                                ui.painter().rect_stroke(
                                    r.rect,
                                    4,
                                    Stroke::new(1.0_f32, c.muted),
                                    StrokeKind::Inside,
                                );
                            }
                            focus_ring(ui, &r);
                            if chosen {
                                ui.painter().rect_stroke(
                                    r.rect,
                                    4,
                                    Stroke::new(1_f32, c.accent),
                                    StrokeKind::Inside,
                                );
                            }
                            if r.clicked() {
                                self.selected = id.into();
                                if !self.error {
                                    self.status = Status::new(
                                        format!("Выбрано устройство · {name}"),
                                        format!("Selected device · {name}"),
                                    );
                                }
                                if !yes(p, "trusted") {
                                    self.tab = 2;
                                } else if self.tab != drive::TAB {
                                    self.tab = 0;
                                }
                            }
                        }
                    });
                ui.add_space(list_gap);
                if ui
                    .add_sized(
                        [ui.available_width(), add_height],
                        Button::new(tr(
                            "\u{e710}   Добавить устройство",
                            "\u{e710}   Add device",
                        )),
                    )
                    .clicked()
                {
                    self.tab = 2
                }
                ui.horizontal(|ui| {
                    let width = (ui.available_width() - ui.spacing().item_spacing.x) / 2.;
                    ui.spacing_mut().button_padding.x = 7.;
                    if self.tray.is_some()
                        && ui
                            .add_sized(
                                [width, actions_height],
                                Button::new(tr("\u{e74b}   В трей", "\u{e74b}   Hide")),
                            )
                            .clicked()
                    {
                        self.hidden = true;
                        ctx.send_viewport_cmd(ViewportCommand::Visible(false));
                    }
                    if ui
                        .add_sized(
                            [ui.available_width(), actions_height],
                            Button::new(tr("\u{e7e8}   Выход", "\u{e7e8}   Exit")),
                        )
                        .clicked()
                    {
                        self.exit = true;
                        ctx.send_viewport_cmd(ViewportCommand::Close);
                    }
                });
            });
    }
    fn compose(&mut self, ui: &mut Ui) {
        let c = palette(ui.ctx());
        let peer = self.peer().cloned().unwrap_or(Value::Null);
        let name = s(&peer, "name");
        ui.horizontal(|ui| {
            ui.label(RichText::new(tr("Получатель", "Recipient")).color(c.muted));
            if yes(&peer, "trusted") {
                ui.add(
                    Label::new(
                        RichText::new(if name.is_empty() {
                            s(&peer, "id")
                        } else {
                            name
                        })
                        .strong(),
                    )
                    .truncate(),
                )
                .on_hover_text(s(&peer, "id"));
            } else {
                ui.label(tr(
                    "Выберите устройство слева",
                    "Choose a device on the left",
                ));
            }
        });
        ui.add_space(9.);
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal(|ui| {
                section(ui, "\u{e723}", tr("Вложения", "Attachments"));
                ui.label(RichText::new(format!("{} / 32", self.draft.paths.len())).color(c.muted));
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if ui
                        .button(tr("\u{e8b7}   Папка", "\u{e8b7}   Folder"))
                        .clicked()
                    {
                        self.choose(ui.ctx(), true)
                    }
                    if ui
                        .button(tr("\u{e710}   Добавить файлы", "\u{e710}   Add files"))
                        .clicked()
                    {
                        self.choose(ui.ctx(), false)
                    }
                });
            });
            if self.draft.paths.is_empty() {
                if drop_target(ui).clicked() {
                    self.choose(ui.ctx(), false)
                }
            } else {
                let mut remove = None;
                ScrollArea::vertical()
                    .id_salt("files")
                    .max_height(146.)
                    .show(ui, |ui| {
                        for (i, p) in self.draft.paths.iter().enumerate() {
                            ui.horizontal(|ui| {
                                if ui
                                    .add(Button::new("\u{e711}").frame(false))
                                    .on_hover_text(tr("Убрать из списка", "Remove from list"))
                                    .clicked()
                                {
                                    remove = Some(i)
                                }
                                ui.add(Label::new(p).truncate()).on_hover_text(p);
                            });
                        }
                    });
                if let Some(i) = remove {
                    self.draft.paths.remove(i);
                }
            }
        });
        ui.add_space(4.);
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal(|ui| {
                section(ui, "\u{e8bd}", tr("Сообщение","Message"));
                ui.add_space(6.);
                toggle(ui, &mut self.draft.link, tr("Как ссылку","Send as link"));
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                if yes(&peer, "trusted") && ui.button(tr("\u{e77f}   Фото из буфера…","\u{e77f}   Clipboard image…")).clicked() {
                    self.ask(
                        tr("Отправить фото из буфера?","Send the clipboard image?"),
                        local_format!("Получатель · {name}\n{}\nБудет отправлено изображение из буфера на момент подтверждения, отдельно от черновика.","Recipient · {name}\n{}\nThe clipboard image at the time you confirm will be sent separately from the draft.", s(&peer, "id")),
                        json!({"cmd":"host-image","id":peer["id"],"fp":peer["fp"],"accepted":true}),
                        false,
                    );
                }
                });
            });
            let input = ui.add(TextEdit::multiline(&mut self.draft.text)
                .desired_rows(if ui.ctx().screen_rect().height() < 610. { 3 } else { 5 }).desired_width(f32::INFINITY)
                .hint_text(if self.draft.link {tr("Вставьте ссылку…","Paste a link…")} else {tr("Текст или подпись к файлам…","Text or a caption for your files…")})
                .margin(12));
            if input.has_focus() {
                let bottom = input.rect.shrink(2.);
                ui.painter().line_segment([bottom.left_bottom(),bottom.right_bottom()],Stroke::new(2_f32,c.accent));
            }
            ui.horizontal(|ui| {
                ui.label(RichText::new(local_format!("{} / {} КиБ","{} / {} KiB", amount(self.draft.text.len() as u64), if self.draft.link { 16 } else { 64 })).color(c.muted).small());
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if self.pending.is_some() {
                        ui.label(tr("В очереди","Queued"));
                        if ui.button(tr("Отменить все…","Cancel all…")).clicked() {
                            self.ask(tr("Прервать все отправки?","Cancel all outgoing transfers?"), tr("Остановятся активные и ожидающие отправки. У подключённых получателей с Partial v2 удалятся загруженные части.","Active and queued outgoing transfers will stop. Connected Partial v2 peers will be asked to discard partial data.").into(), json!({"cmd":"discard-all","accepted":true}), false)
                        }
                    } else if ui
                        .add_enabled_ui(!self.draft.empty() && yes(&peer, "trusted"), |ui| {
                            primary(ui,tr("\u{e724}   Отправить…","\u{e724}   Send…"))
                        })
                        .inner
                        .on_disabled_hover_text(if !yes(&peer,"trusted"){
                            tr("Выберите сопряжённое устройство","Select a paired device")
                        } else {
                            tr("Добавьте файл или сообщение","Add a file or a message")
                        }).clicked() {
                        self.review_send(&peer);
                    }
                    if ui.add_enabled(!self.draft.empty(),Button::new(tr("Очистить","Clear"))).clicked() {

                        self.draft = Default::default()
                    }
                });
            });
        });
    }
    #[cfg(windows)]
    fn choose(&mut self, ctx: &Context, folder: bool) {
        let selected = self.selected.clone();
        let draft = self.draft.clone();
        picker::open(
            ctx,
            move || {
                let pick = rfd::FileDialog::new();
                if folder {
                    pick.pick_folder().map(|p| vec![p])
                } else {
                    pick.pick_files()
                }
            },
            move |app, paths| {
                if selected == app.selected && draft == app.draft {
                    if let Err(e) = app.draft.add(paths) {
                        app.warn(e)
                    }
                }
            },
        );
    }
    #[cfg(not(windows))]
    fn choose(&mut self, _: &Context, _: bool) {}
    fn activity(&mut self, ui: &mut Ui, inbox: bool) {
        let c = palette(ui.ctx());
        let list = if inbox {
            self.history.iter().cloned().collect::<Vec<_>>()
        } else {
            self.active.clone()
        };
        if !inbox {
            for job in self.resumable.clone() {
                let id = s(&job, "id");
                ui.push_id(id, |ui| {
                    card(ui).show(ui, |ui| {
                        ui.set_width(ui.available_width());
                        ui.horizontal_wrapped(|ui| {
                            ui.strong(s(&job, "name"));
                            ui.label(s(&job, "peer"));
                            if ui.button(tr("Продолжить…", "Resume…")).clicked() {
                                self.ask(tr("Повторить отправку?", "Send again?"),
                                    format!("{}\n{}\n{}",s(&job,"name"), s(&job,"peer"), tr("Получатель снова подтвердит приём. Содержимое папок будет перечитано.", "The recipient must accept again. Folders will be scanned again.")),
                                    json!({"cmd":"resume","id":id}),false);
                            }
                            if ui.button(tr("Убрать", "Dismiss")).clicked() {
                                self.send(json!({"cmd":"dismiss","id":id}));
                            }
                        });
                    });
                });
            }
        }
        if inbox {
            ui.horizontal_wrapped(|ui| {
                ui.strong(tr("Незавершённые загрузки", "Partial downloads"));
                if ui.button(tr("Обновить", "Refresh")).clicked() {
                    self.send(json!({"cmd":"partials"}));
                }
            });
            if !self.partials.is_empty() {
                ui.label(tr(
                    "Для докачки повторите отправку с исходного устройства.",
                    "Send the same selection again from the original device to resume.",
                ));
            }
            for item in self.partials.clone() {
                let key = s(&item, "id");
                ui.push_id(key, |ui| {
                    card(ui).show(ui, |ui| {
                        ui.set_width(ui.available_width());
                        ui.horizontal_wrapped(|ui| {
                            ui.strong(s(&item, "name"));
                            ui.label(format!(
                                "{} / {}",
                                amount(item["done"].as_u64().unwrap_or(0)),
                                amount(item["total"].as_u64().unwrap_or(0))
                            ));
                            if ui.button(tr("Удалить…", "Delete…")).clicked() {
                                self.ask(
                                    tr("Удалить загруженную часть?", "Delete partial download?"),
                                    s(&item, "name").to_owned(),
                                    json!({"cmd":"discard-partial","id":key,"accepted":true}),
                                    false,
                                );
                            }
                        });
                    });
                });
            }
            ui.add_space(12.);
            ui.horizontal(|ui| {
                ui.label(tr("Недавно полученные", "Recently received"));
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if ui
                        .button(tr("\u{e8b7}   Папка входящих", "\u{e8b7}   Inbox folder"))
                        .clicked()
                    {
                        self.send(json!({"cmd":"inbox"}));
                    }
                });
            });
            if list.is_empty() {
                ui.label(
                    RichText::new(tr(
                        "Здесь появятся принятые файлы и сообщения.",
                        "Received files and messages will appear here.",
                    ))
                    .color(c.muted),
                );
            }
        }
        for v in list {
            let id = s(&v, "id");
            let ty = s(&v, "type");
            let outgoing = yes(&v, "outgoing");
            ui.push_id(id, |ui| {
                card(ui).show(ui, |ui| {
                    ui.set_width(ui.available_width());
                    let n = v["total"].as_u64().unwrap_or_default();
                    let done = v["done"].as_u64().unwrap_or_default();
                    ui.horizontal_wrapped(|ui| {
                        ui.colored_label(
                            c.accent,
                            if outgoing {
                                tr("Отправка","Sending")
                            } else if ty == "offer" {
                                tr("Запрос","Request")
                            } else if inbox {
                                tr("Получено","Received")
                            } else {
                                tr("Приём","Receiving")
                            },
                        );
                        ui.strong(title(&v));
                        ui.label(RichText::new(format!("{}  ·  {}", s(&v, "peer"), amount(n))).color(c.muted));
                    });
                    if ty == "offer" {
                        ui.horizontal(|ui| {
                            if primary(ui, tr("\u{e73e}   Принять","\u{e73e}   Accept")).clicked() {
                                self.send(json!({"cmd":"accept","id":id}));
                            }
                            if ui.button(tr("Отклонить","Decline")).clicked() {
                                self.send(json!({"cmd":"reject","id":id}));
                            }
                        });
                    } else if inbox {
                        if !s(&v, "value").is_empty() {
                            let value = s(&v, "value");
                            ScrollArea::vertical().max_height(136.).show(ui, |ui| {
                                ui.add(Label::new(value).wrap());
                            });
                            ui.horizontal_wrapped(|ui| {
                                if ui.button(tr("Копировать","Copy")).clicked() {
                                    ui.ctx().copy_text(value.to_owned())
                                }
                                if s(&v, "kind") == "link" {
                                    if ui.button(tr("Открыть…","Open…")).clicked() {
                                        self.ask(tr("Открыть ссылку?","Open link?"), value.to_string(), json!({"cmd":"open-link","id":id,"accepted":true}), false)
                                    }
                                    #[cfg(windows)]
                                    if ui.button(tr("Назначить приложение…","Choose app…")).clicked() {
                                        let (id, value) = (id.to_owned(), value.to_owned());
                                        picker::open(ui.ctx(), || rfd::FileDialog::new().add_filter(tr("Программа","Application"), &["exe"]).pick_file(), move |app, path| {
                                            app.ask(
                                                tr("Назначить приложение для этой схемы?","Set an app for this link scheme?"),
                                                local_format!("{}\n\nТолько в TailShare. Выбирайте доверенную программу.\n{}","{}\n\nApplies only to TailShare. Choose an app you trust.\n{}", value, path.display()),
                                                json!({"cmd":"handler","id":id,"value":path,"accepted":true}),
                                                false,
                                            )
                                        });
                                    }
                                    if ui.button(tr("По умолчанию","Use default")).clicked() {
                                        self.ask(tr("Вернуть приложение Windows?","Use the Windows default app?"), value.into(), json!({"cmd":"handler","id":id,"accepted":true}), false);
                                    }
                                }
                            });
                        } else {
                            #[cfg(windows)]
                            if ui.button(tr("Сохранить копию…","Save a copy…")).clicked() {
                                let name = if s(&v, "kind") == "batch" { "TailShare" } else { s(&v, "name") };
                                let (id, name) = (id.to_owned(), name.to_owned());
                                picker::open(ui.ctx(), move || rfd::FileDialog::new().set_file_name(name).save_file(), move |app, path| {
                                    app.send(json!({"cmd":"save","id":id,"value":path}));
                                });
                            }
                        }
                    } else {
                        let speed = v["speed"].as_u64().unwrap_or_default();
                        let ratio=(done as f64 / n.max(1) as f64).clamp(0.,1.) as f32;
                        ui.horizontal(|ui| {
                            if ty=="hashing" {
                                ui.label(tr("Подготовка SHA-256 и ожидание подтверждения","Preparing SHA-256 and waiting for approval"));
                            } else if ty=="started" {
                                ui.label(tr("Ожидаем подтверждения","Waiting for approval"));
                            } else {
                                if !s(&v,"route").is_empty(){ui.label(s(&v,"route"));}
 ui.strong(format!("{} %",if done<n {(ratio*100.).floor().min(99.) as u32}else{100}));
                                ui.label(local_format!("{} из {}  ·  {}/с","{} of {}  ·  {}/s",amount(done),amount(n),amount(speed)));
                            }
                            ui.with_layout(Layout::right_to_left(Align::Center),|ui|{
                                if matches!(s(&v,"kind"),"file"|"image"|"batch") {
                                    if ui.button(tr("Отменить…","Cancel…")).clicked() {
                                        self.ask(tr("Отменить передачу?", "Cancel transfer?"),
                                            tr("Удаление загруженной части на другом устройстве требует подключения и поддержки Partial v2.", "Removing a partial on another device requires a connection and Partial v2 support.").into(),
                                            json!({"cmd":"discard","accepted":true,"id":id,"outgoing":outgoing}),false);
                                    }
                                    if ui.button(tr("Пауза","Pause")).clicked() {
                                        self.send(json!({"cmd":"pause","id":id,"outgoing":outgoing}));
                                    }
                                } else if ui.button(tr("Остановить","Stop")).clicked() {
                                    self.send(json!({"cmd":"cancel","id":id,"outgoing":outgoing}));
                                }
                            });
                        });
                        if ty!="started" && ty!="hashing" {
                            ui.visuals_mut().extreme_bg_color=c.card.lerp_to_gamma(c.text,0.16);
                            ui.add(ProgressBar::new(ratio).desired_height(5.).fill(c.accent));
                        }
                    }
                });
            });
        }
    }
    fn configure(&mut self, cmd: Value) {
        let id = s(&cmd, "id");
        let (title, details) = match s(&cmd, "cmd") {
            "pin" => (tr("Доверять устройству?","Trust this device?"), local_format!("{}\n\nСверьте отпечаток с экраном второго устройства.\n{}","{}\n\nCompare this fingerprint with the one on the other device.\n{}", id, s(&cmd, "fp"))),
            "unpin" => (tr("Отозвать доверие?","Revoke trust?"), local_format!("{id}\nСоединение перезапустится, активные передачи прервутся.","{id}\nThe connection will restart and active transfers will stop.")),
            "connect" => (
                tr("Переключить сеть?","Switch networks?"),
                local_format!(
                    "{}\n\nАктивные передачи прервутся. В режиме Авто TailShare запомнит выбранную сеть Windows и будет показывать в ней имя и отпечаток профиля TailShare. Используйте только доверенную сеть.","{}\n\nActive transfers will stop. Auto remembers this Windows network and shares your name and TailShare fingerprint on it. Only use a trusted network.",
                    if s(&cmd, "ip").is_empty() { "Tailscale" } else { s(&cmd, "ip") }
                ),
            ),
            "settings" => (tr("Применить ограничения?","Apply transfer limits?"), tr("Сеанс перезапустится. Активные передачи и очередь остановятся.","The session will restart. Active and queued transfers will stop.").into()),
            _ => {
                self.send(cmd);
                return;
            }
        };
        self.ask(title, details, cmd, false);
    }
}
impl eframe::App for App {
    fn clear_color(&self, _: &Visuals) -> [f32; 4] {
        [0.; 4]
    }
    fn update(&mut self, ctx: &Context, _: &mut eframe::Frame) {
        if std::mem::take(&mut self.start_hidden) {
            ctx.send_viewport_cmd(ViewportCommand::Visible(false));
            self.hidden = true;
        }
        for _ in 0..64 {
            match self.bridge.as_ref().and_then(bridge::Bridge::poll) {
                Some(v) => self.event(ctx, v),
                None => break,
            }
        }
        while let Some(action) = self.tray.as_ref().and_then(shell::Tray::poll) {
            match action {
                shell::TrayAction::WebOpen => {
                    self.send(json!({"cmd":"web-open"}));
                }
                shell::TrayAction::WebStop => {
                    self.send(json!({"cmd":"web-stop"}));
                }
                shell::TrayAction::Show => self.reveal(ctx),
                shell::TrayAction::Inbox | shell::TrayAction::Settings => {
                    self.reveal(ctx);
                    if self.confirm.is_none() {
                        self.tab = if action == shell::TrayAction::Inbox {
                            1
                        } else {
                            3
                        };
                    }
                }
                shell::TrayAction::Exit => {
                    self.exit = true;
                    ctx.send_viewport_cmd(ViewportCommand::Close);
                }
            }
        }
        if ctx.input(|i| i.viewport().close_requested()) && !self.exit && self.tray.is_some() {
            ctx.send_viewport_cmd(ViewportCommand::CancelClose);
            ctx.send_viewport_cmd(ViewportCommand::Visible(false));
            self.hidden = true;
        }
        #[cfg(windows)]
        self.quick_drop_update(ctx);
        let files = ctx.input(|i| i.raw.dropped_files.clone());
        if !files.is_empty() && self.confirm.is_none() {
            let paths: Option<Vec<_>> = files.into_iter().map(|f| f.path).collect();
            if let Some(paths) = paths {
                self.tab = 0;
                if let Err(e) = self.draft.add(paths) {
                    self.warn(e)
                }
            } else {
                self.warn(Status::new("Нужны локальные файлы", "Choose local files"))
            }
        }
        if shell::appearance_changed() {
            self.appearance.refresh(ctx);
            self.material.invalidate();
        }
        shell::set_dark(ctx.style().visuals.dark_mode);
        let activity = self.tray_activity();
        if let Some(tray) = &mut self.tray {
            tray.update(shell::TrayState {
                russian: locale::russian(),
                activity,
                percent: transfer_percent(&self.active),
                web: self.web,
                tailscale: self.network.starts_with("Tailscale"),
            });
        }
        self.material.sync(ctx);
        self.sidebar(ctx);
        if self.tools.exclusive() {
            self.tab = tools::TAB;
        }
        let c = palette(ctx);
        let title = [
            tr("Отправить", "Send"),
            tr("Входящие", "Inbox"),
            tr("Сопряжение", "Pairing"),
            tr("Настройки", "Settings"),
            "Drive",
            tr("Инструменты", "Tools"),
        ][self.tab];
        #[cfg(windows)]
        chrome::header(
            ctx,
            title,
            self.material.background(c.bg, true),
            self.tray.is_some(),
        );
        TopBottomPanel::bottom("status")
            .frame(
                Frame::new()
                    .fill(self.material.background(c.panel, false))
                    .inner_margin(Margin::symmetric(22, 10)),
            )
            .show(ctx, |ui| {
                ui.horizontal(|ui| {
                    if !self.network.is_empty() {
                        ui.add(
                            Label::new(RichText::new(&self.network).small().color(c.muted))
                                .truncate(),
                        )
                        .on_hover_text(&self.me);
                        ui.separator();
                    }
                    ui.colored_label(if self.error { c.danger } else { c.accent }, "●");
                    ui.add(Label::new(self.status.text()).truncate())
                        .on_hover_text(self.status.text());
                });
            });
        let surface = Frame::new()
            .fill(self.material.background(c.bg, true))
            .inner_margin(Margin::symmetric(24, 14));
        CentralPanel::default().frame(surface).show(ctx, |ui| {
            let scroll=ScrollArea::vertical().id_salt(("page", self.tab)).auto_shrink([false,false]);
            scroll.show(ui, |ui| {
                #[cfg(not(windows))]
                {
                    ui.add_space(12.);
                    ui.heading(title);
                    ui.add_space(8.);
                }
                self.activity(ui, false);
                if self.tab == 3 {
                    #[cfg(windows)]
                    card(ui).show(ui,|ui|{self.startup.settings(ui);self.quick_drop.settings(ui);});
                    if cfg!(windows) { self.tools_settings(ui); self.drive_settings(ui); }
                    self.appearance.settings(ui);
                    self.material.settings(ui);
                    card(ui).show(ui, |ui| {
                        ui.set_width(ui.available_width());
                        ui.horizontal_wrapped(|ui| {
                            section(ui,"\u{e774}",tr("Веб-интерфейс","Web UI"));
                            ui.colored_label(if self.web { c.accent } else { c.muted }, if self.web { tr("Работает","Running") } else { tr("Выключен","Off") });
                            if ui.add_enabled(self.network.starts_with("Tailscale"), Button::new(tr("Открыть в браузере","Open in browser"))).clicked() {
                                self.send(json!({"cmd":"web-open"}));
                            }
                            if self.web && ui.button(tr("Остановить","Stop")).clicked() {
                                self.send(json!({"cmd":"web-stop"}));
                            }
                        });
                        ui.label(RichText::new(tr("Только для Tailscale на этом компьютере. Браузер покажет новые сообщения и ссылки. Не передавайте адрес страницы другим людям.","Only on this PC in Tailscale mode. The browser shows new messages and links. Keep the page address private.")).small().color(c.muted));
                    });
                    self.mcp_settings(ui);
                }

                let cmd = match self.tab {
                    0 => {
                        self.compose(ui);
                        None
                    }
                    1 => {
                        self.activity(ui, true);
                        None
                    }
                    2 => self.setup.pairing(ui),
                    drive::TAB => { self.drive_screen(ui); None }
                    tools::TAB => { self.tools_screen(ui); None }
                    _ => self.setup.network(ui, self.drive.enabled),
                };
                if let Some(cmd) = cmd {
                    self.configure(cmd)
                }
            });
        });
        self.dialog(ctx);
        #[cfg(windows)]
        picker::update(ctx, self);
    }
}
fn main() -> eframe::Result {
    locale::Language::load().activate();
    #[cfg(windows)]
    if !bridge::hosted() {
        // Only the Go host may own the tray session and Explorer endpoint.
        use std::os::windows::{fs::MetadataExt, process::CommandExt};
        if let Ok(exe) = std::env::current_exe() {
            let host = exe.with_file_name("tailshare.exe");
            if host
                .symlink_metadata()
                .is_ok_and(|m| m.is_file() && m.file_attributes() & 0x400 == 0)
                && !host.as_os_str().eq_ignore_ascii_case(exe.as_os_str())
                && std::process::Command::new(host)
                    .creation_flags(0x08000000)
                    .spawn()
                    .is_ok()
            {
                return Ok(());
            }
        }
        let _ = rfd::MessageDialog::new()
            .set_title("TailShare")
            .set_description(tr(
                "Откройте tailshare.exe из полного комплекта TailShare.",
                "Open tailshare.exe from the complete TailShare package.",
            ))
            .show();
        return Ok(());
    }
    let opts = eframe::NativeOptions {
        viewport: ViewportBuilder::default()
            .with_inner_size([1080., 710.])
            .with_min_inner_size([946., 600.])
            .with_decorations(!cfg!(windows))
            .with_transparent(cfg!(windows))
            .with_icon(shell::app_icon()),
        persist_window: false,
        ..Default::default()
    };
    eframe::run_native("TailShare", opts, Box::new(|cc| Ok(Box::new(App::new(cc)))))
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn progress_is_weighted_by_bytes() {
        let mut active = vec![json!({"type":"started"})];
        assert_eq!(transfer_percent(&active), None);
        active.push(json!({"type":"progress","done":5,"total":10}));
        active.push(json!({"type":"progress","done":3,"total":30}));
        assert_eq!(transfer_percent(&active), Some(20));
        active.push(json!({"type":"progress","done":0,"total":0}));
        assert_eq!(transfer_percent(&active), None);
    }
    #[test]
    fn menu_target_needs_current_trust() {
        let peers = [
            json!({"trusted":true,"id":"a","target":"first","fp":"key"}),
            json!({"trusted":false,"id":"b","target":"second","fp":"key"}),
        ];
        assert_eq!(recipient_id(&peers, "first"), Some("a"));
        for target in ["", "second", "expired"] {
            assert_eq!(recipient_id(&peers, target), None);
        }
    }
    #[test]
    fn draft_consent_and_shapes() {
        let peer = json!({"trusted":true,"id":"peer","fp":"a".repeat(64)});
        let mut draft = Draft::default();
        assert!(draft.message(&peer).is_err());
        draft.text = "https://example.org/".into();
        assert!(draft.message(&Value::Null).is_err());
        assert_eq!(draft.message(&peer).unwrap()["cmd"], "text");
        draft.link = true;
        assert_eq!(draft.message(&peer).unwrap()["cmd"], "send");
        draft.paths.push("C:\\test.txt".into());
        let m = draft.message(&peer).unwrap();
        assert_eq!(m["cmd"], "bundle");
        assert_eq!(m["parts"][0]["kind"], "link");
        draft.text.clear();
        assert_eq!(draft.message(&peer).unwrap()["cmd"], "selection");
    }
}
