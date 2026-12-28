#![cfg_attr(windows, windows_subsystem = "windows")]
mod appearance;
mod bridge;
mod material;
mod setup;
mod shell;
mod style;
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
fn amount(n: u64) -> String {
    let mut value = n as f64;
    for suffix in ["Б", "КиБ", "МиБ", "ГиБ", "ТиБ"] {
        if value < 1024. || suffix == "ТиБ" {
            return if suffix == "Б" {
                format!("{n} Б")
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
        "text" => "Текст",
        "link" => "Ссылка",
        "image" => "Фото",
        "batch" => "Набор",
        "file" => "Файл",
        _ => "Передача",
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
    fn message(&self, peer: &Value) -> Result<Value, String> {
        if !yes(peer, "trusted") || s(peer, "fp").len() != 64 || s(peer, "id").is_empty() {
            return Err("Выберите доверенное устройство".into());
        }
        if self.empty()
            || self.text.contains('\0')
            || self.text.len() > if self.link { 16384 } else { 65536 }
        {
            return Err("Проверьте длину текста или ссылки".into());
        }
        if self.paths.len() > 32 {
            return Err("Выберите до 32 объектов".into());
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
    fn add(&mut self, paths: Vec<PathBuf>) -> Result<(), String> {
        let paths: Vec<_> = paths
            .into_iter()
            .map(|p| {
                p.into_os_string()
                    .into_string()
                    .map_err(|_| "Недопустимый путь")
            })
            .collect::<Result<_, _>>()?;
        if self.paths.len() + paths.len() > 32 {
            return Err("Не более 32 файлов и папок".into());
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
    title: String,
    details: String,
    command: Value,
    clear: bool,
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
    peers: Vec<Value>,
    status: String,
    error: bool,
    draft: Draft,
    pending: Option<(String, Draft)>,
    serial: u64,
    confirm: Option<Decision>,
    active: Vec<Value>,
    history: VecDeque<Value>,
    exit: bool,
    hidden: bool,
    web: bool,
}
impl App {
    fn new(cc: &eframe::CreationContext<'_>) -> Self {
        setup(&cc.egui_ctx);
        let bridge = bridge::Bridge::start(cc.egui_ctx.clone());
        let status = bridge
            .as_ref()
            .err()
            .cloned()
            .unwrap_or_else(|| "Подключаемся…".into());
        let tray = shell::Tray::for_window(cc).ok();
        let mut a = Self {
            material: material::Material::new(cc),
            appearance: appearance::Appearance::new(&cc.egui_ctx),
            tray,
            setup: Default::default(),
            tab: 0,
            me: String::new(),
            network: String::new(),
            selected: String::new(),
            peers: vec![],
            status,
            error: bridge.is_err(),
            bridge: bridge.ok(),
            draft: Default::default(),
            pending: None,
            serial: 0,
            confirm: None,
            active: vec![],
            history: VecDeque::new(),
            exit: false,
            hidden: false,
            web: false,
        };
        if a.bridge.is_some() {
            a.send(json!({"cmd":"connect"}));
        }
        a
    }
    fn warn(&mut self, text: impl Into<String>) {
        self.error = true;
        self.status = text.into()
    }
    fn send(&mut self, m: Value) -> bool {
        if let Some(b) = &self.bridge {
            match b.send(m) {
                Ok(()) => return true,
                Err(e) => self.warn(e),
            }
        }
        false
    }
    fn reset(&mut self) {
        self.peers.clear();
        self.selected.clear();
        self.me.clear();
        self.network.clear();
        self.confirm = None;
        self.pending = None;
        self.active.clear();
        self.history.clear();
    }
    fn reveal(&mut self, ctx: &Context) {
        self.hidden = false;
        ctx.send_viewport_cmd(ViewportCommand::Visible(true));
        ctx.send_viewport_cmd(ViewportCommand::Minimized(false));
        ctx.send_viewport_cmd(ViewportCommand::Focus);
    }
    fn shell_request(&mut self, ctx: &Context, v: &Value) {
        self.reveal(ctx);
        let paths: Vec<String> = serde_json::from_value(v["paths"].clone()).unwrap_or_default();
        let value = s(v, "value");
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
            self.status = "Проверьте содержимое и выберите получателя".into();
            self.error = false;
        } else if !accepted {
            self.warn("Завершите или очистите текущий черновик, затем повторите выбор")
        }
        self.send(json!({"cmd":"previewed","id":v["id"],"accepted":accepted}));
    }
    fn event(&mut self, ctx: &Context, mut v: Value) {
        self.setup.update(ctx, &v);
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
            "web" => self.web = yes(&v, "running"),
            "shell" => self.shell_request(ctx, &v),
            "ready" => {
                self.me = s(&v, "self").into();
                self.network = if s(&v, "ip").is_empty() {
                    "Tailscale".into()
                } else {
                    format!("LAN  ·  {}", s(&v, "ip"))
                };
                self.status = "Подключено".into();
                self.error = false;
            }
            "peers" => {
                let old = self.peer().cloned();
                self.peers = v["peers"].as_array().cloned().unwrap_or_default();
                if old.as_ref().map(|p| &p["fp"]) != self.peer().map(|p| &p["fp"]) {
                    self.selected.clear();
                    self.confirm = None;
                }
            }
            "disconnected" => {
                self.reset();
                self.status = "Соединение закрыто".into();
            }
            "backend-exit" => {
                self.reset();
                self.bridge = None;
                self.warn(s(&v, "message"));
            }
            "error" => {
                self.warn(s(&v, "message"));
                if self.me.is_empty() && self.draft.empty() {
                    self.tab = 3;
                }
            }
            "status" => {
                self.error = false;
                self.status = s(&v, "message").into()
            }
            "offer" | "started" | "progress" => {
                if s(&v, "type") == "offer" {
                    if let Some(t) = &self.tray {
                        t.notify("TailShare", "Входящий запрос на передачу")
                    }
                }
                if let Some(i) = self.active.iter().position(|a| a["id"] == v["id"]) {
                    if v["peer"].is_null() {
                        v["peer"] = self.active[i]["peer"].clone()
                    }
                    self.active[i] = v;
                } else {
                    self.active.push(v)
                }
            }
            "received" | "finished" | "cancelled" | "failed" | "expired" => {
                self.active.retain(|a| a["id"] != v["id"]);
                if s(&v, "type") == "received" {
                    self.history.push_front(v);
                    self.history.truncate(16);
                    self.error = false;
                    self.status = "Получено. Откройте «Входящие»".into()
                } else if s(&v, "type") == "failed" {
                    self.warn("Не удалось принять данные")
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
            title: title.into(),
            details,
            command,
            clear,
        })
    }
    fn dialog(&mut self, ctx: &Context) {
        let Some(ref d) = self.confirm else { return };
        let mut decision = None;
        let r = egui::Modal::new(Id::new("confirm")).show(ctx, |ui| {
            ui.set_width(460.);
            ui.heading(&d.title);
            ScrollArea::vertical().max_height(280.).show(ui, |ui| {
                ui.add(Label::new(&d.details).wrap());
            });
            ui.add_space(8.);
            ui.separator();
            ui.columns(2, |cols| {
                let action = if d.clear {
                    "Отправить"
                } else {
                    "Подтвердить"
                };
                if cols[0]
                    .with_layout(Layout::top_down_justified(Align::Center), |ui| {
                        primary(ui, action)
                    })
                    .inner
                    .clicked()
                {
                    decision = Some(true)
                }
                if cols[1]
                    .add_sized([cols[1].available_width(), 32.], Button::new("Отменить"))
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
            if ok && d.clear {
                self.serial += 1;
                let id = format!("00000000-0000-4000-8000-{:012x}", self.serial);
                d.command["request"] = json!(id);
                if self.send(d.command) {
                    self.pending = Some((id, self.draft.clone()));
                }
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
                ui.horizontal(|ui| {
                    ui.add_space(8.);
                    logo(ui);
                });
                ui.add_space(8.);
                ui.spacing_mut().item_spacing.y = 4.;
                for (i, (glyph, title)) in [
                    ("\u{e724}", "Отправить"),
                    ("\u{e896}", "Входящие"),
                    ("\u{e8fa}", "Сопряжение"),
                    ("\u{e713}", "Настройки"),
                ]
                .iter()
                .enumerate()
                {
                    let text = if i == 1 && !self.history.is_empty() {
                        format!("{title}   {}", self.history.len())
                    } else {
                        title.to_string()
                    };
                    if nav(ui, glyph, &text, self.tab == i).clicked() {
                        self.tab = i;
                        if i == 1 && self.status.contains("Откройте «Входящие»") {
                            self.status = "Получено".into()
                        }
                    }
                }
                ui.add_space(8.);
                ui.separator();
                ui.horizontal(|ui| {
                    ui.add_space(6.);
                    ui.label(
                        RichText::new(format!("Устройства   {}", self.peers.len()))
                            .small()
                            .color(c.muted),
                    );
                    ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                        if ui
                            .add(Button::new("\u{e72c}").frame(false))
                            .on_hover_text("Обновить")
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
                                RichText::new("Устройства появятся здесь после подключения.")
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
                                                "Требуется сопряжение"
                                            } else if yes(p, "online") {
                                                "В сети"
                                            } else {
                                                "Сопряжено"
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
                                    self.status = format!("Выбрано устройство · {name}");
                                }
                                self.tab = if yes(p, "trusted") { 0 } else { 2 }
                            }
                        }
                    });
                ui.add_space(list_gap);
                if ui
                    .add_sized(
                        [ui.available_width(), add_height],
                        Button::new("\u{e710}   Добавить устройство"),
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
                            .add_sized([width, actions_height], Button::new("\u{e74b}   В трей"))
                            .clicked()
                    {
                        self.hidden = true;
                        ctx.send_viewport_cmd(ViewportCommand::Visible(false));
                    }
                    if ui
                        .add_sized(
                            [ui.available_width(), actions_height],
                            Button::new("\u{e7e8}   Выход"),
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
            ui.label(RichText::new("Получатель").color(c.muted));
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
                ui.label("Выберите устройство слева");
            }
        });
        ui.add_space(9.);
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal(|ui| {
                section(ui, "\u{e723}", "Вложения");
                ui.label(RichText::new(format!("{} / 32", self.draft.paths.len())).color(c.muted));
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if ui.button("\u{e8b7}   Папка").clicked() {
                        self.choose(true)
                    }
                    if ui.button("\u{e710}   Добавить файлы").clicked() {
                        self.choose(false)
                    }
                });
            });
            if self.draft.paths.is_empty() {
                if drop_target(ui).clicked() {
                    self.choose(false)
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
                                    .on_hover_text("Убрать из списка")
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
                section(ui, "\u{e8bd}", "Сообщение");
                ui.add_space(6.);
                toggle(ui, &mut self.draft.link, "Как ссылку");
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                if yes(&peer, "trusted") && ui.button("\u{e77f}   Фото из буфера…").clicked() {
                    self.ask(
                        "Отправить фото из буфера?",
                        format!("Получатель · {name}\n{}\nБудет отправлено изображение из буфера на момент подтверждения, отдельно от черновика.", s(&peer, "id")),
                        json!({"cmd":"host-image","id":peer["id"],"fp":peer["fp"],"accepted":true}),
                        false,
                    );
                }
                });
            });
            let input = ui.add(TextEdit::multiline(&mut self.draft.text)
                .desired_rows(if ui.ctx().screen_rect().height() < 610. { 3 } else { 5 }).desired_width(f32::INFINITY)
                .hint_text(if self.draft.link {"Вставьте ссылку…"} else {"Текст или подпись к файлам…"})
                .margin(12));
            if input.has_focus() {
                let bottom = input.rect.shrink(2.);
                ui.painter().line_segment([bottom.left_bottom(),bottom.right_bottom()],Stroke::new(2_f32,c.accent));
            }
            ui.horizontal(|ui| {
                ui.label(RichText::new(format!("{} / {} КиБ", amount(self.draft.text.len() as u64), if self.draft.link { 16 } else { 64 })).color(c.muted).small());
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if self.pending.is_some() {
                        ui.label("В очереди");
                        if ui.button("Отменить все…").clicked() {
                            self.ask("Прервать все отправки?", "Остановятся активные и ожидающие отправки.".into(), json!({"cmd":"cancel"}), false)
                        }
                    } else if ui
                        .add_enabled_ui(!self.draft.empty() && yes(&peer, "trusted"), |ui| {
                            primary(ui,"\u{e724}   Отправить…")
                        })
                        .inner
                        .on_disabled_hover_text(if !yes(&peer,"trusted"){
                            "Выберите сопряжённое устройство"
                        } else {
                            "Добавьте файл или сообщение"
                        }).clicked() {
                        match self.draft.message(&peer) {
                            Ok(msg) => {
                                let details = format!("Получатель · {}\n{}\n\n{}\n{}\n\nПапки отправляются целиком, включая скрытые файлы.", name, s(&peer, "id"), self.draft.paths.join("\n"), self.draft.text);
                                self.ask("Проверить отправку", details, msg, true)
                            }
                            Err(e) => self.warn(e),
                        }
                    }
                    if ui.add_enabled(!self.draft.empty(),Button::new("Очистить")).clicked() {
                        self.draft = Default::default()
                    }
                });
            });
        });
    }
    #[cfg(windows)]
    fn choose(&mut self, folder: bool) {
        let pick = rfd::FileDialog::new();
        let paths = if folder {
            pick.pick_folder().map(|p| vec![p])
        } else {
            pick.pick_files()
        };
        if let Some(paths) = paths {
            if let Err(e) = self.draft.add(paths) {
                self.warn(e)
            }
        }
    }
    #[cfg(not(windows))]
    fn choose(&mut self, _: bool) {}
    fn activity(&mut self, ui: &mut Ui, inbox: bool) {
        let c = palette(ui.ctx());
        let list = if inbox {
            self.history.iter().cloned().collect::<Vec<_>>()
        } else {
            self.active.clone()
        };
        if inbox {
            ui.horizontal(|ui| {
                ui.label("Недавно полученные");
                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                    if ui.button("\u{e8b7}   Папка входящих").clicked() {
                        self.send(json!({"cmd":"inbox"}));
                    }
                });
            });
            if list.is_empty() {
                ui.label(
                    RichText::new("Здесь появятся принятые файлы и сообщения.").color(c.muted),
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
                                "Отправка"
                            } else if ty == "offer" {
                                "Запрос"
                            } else if inbox {
                                "Получено"
                            } else {
                                "Приём"
                            },
                        );
                        ui.strong(title(&v));
                        ui.label(RichText::new(format!("{}  ·  {}", s(&v, "peer"), amount(n))).color(c.muted));
                    });
                    if ty == "offer" {
                        ui.horizontal(|ui| {
                            if primary(ui, "\u{e73e}   Принять").clicked() {
                                self.send(json!({"cmd":"accept","id":id}));
                            }
                            if ui.button("Отклонить").clicked() {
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
                                if ui.button("Копировать").clicked() {
                                    ui.ctx().copy_text(value.to_owned())
                                }
                                if s(&v, "kind") == "link" {
                                    if ui.button("Открыть…").clicked() {
                                        self.ask("Открыть ссылку?", value.to_string(), json!({"cmd":"open-link","id":id,"accepted":true}), false)
                                    }
                                    #[cfg(windows)]
                                    if ui.button("Назначить приложение…").clicked() {
                                        if let Some(path) = rfd::FileDialog::new().add_filter("Программа", &["exe"]).pick_file() {
                                            self.ask(
                                                "Назначить приложение для этой схемы?",
                                                format!("{}\n\nТолько в TailShare. Выбирайте доверенную программу.\n{}", value, path.display()),
                                                json!({"cmd":"handler","id":id,"value":path,"accepted":true}),
                                                false,
                                            )
                                        }
                                    }
                                    if ui.button("По умолчанию").clicked() {
                                        self.ask("Вернуть приложение Windows?", value.into(), json!({"cmd":"handler","id":id,"accepted":true}), false);
                                    }
                                }
                            });
                        } else {
                            #[cfg(windows)]
                            if ui.button("Сохранить копию…").clicked() {
                                let name = if s(&v, "kind") == "batch" { "TailShare" } else { s(&v, "name") };
                                if let Some(path) = rfd::FileDialog::new().set_file_name(name).save_file() {
                                    self.send(json!({"cmd":"save","id":id,"value":path}));
                                }
                            }
                        }
                    } else {
                        let speed = v["speed"].as_u64().unwrap_or_default();
                        let ratio=(done as f64 / n.max(1) as f64).clamp(0.,1.) as f32;
                        ui.horizontal(|ui| {
                            if ty=="started" {
                                ui.label("Ожидаем подтверждения");
                            } else {
                                ui.strong(format!("{} %",if done<n {(ratio*100.).floor().min(99.) as u32}else{100}));
                                ui.label(format!("{} из {}  ·  {}/с",amount(done),amount(n),amount(speed)));
                            }
                            ui.with_layout(Layout::right_to_left(Align::Center),|ui|{
                                if ui.button("Остановить").clicked() {
                                    self.send(json!({"cmd":"cancel","id":id,"outgoing":outgoing}));
                                }
                            });
                        });
                        if ty!="started" {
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
            "pin" => ("Доверять устройству?", format!("{}\n\nСверьте отпечаток с экраном второго устройства.\n{}", id, s(&cmd, "fp"))),
            "unpin" => ("Отозвать доверие?", format!("{id}\nСоединение перезапустится, активные передачи прервутся.")),
            "connect" => (
                "Переключить сеть?",
                format!(
                    "{}\n\nАктивные передачи прервутся. В локальной сети включатся обнаружение и приём запросов. Используйте только доверенную сеть.",
                    if s(&cmd, "ip").is_empty() { "Tailscale" } else { s(&cmd, "ip") }
                ),
            ),
            "settings" => ("Применить ограничения?", "Сеанс перезапустится. Активные передачи и очередь остановятся.".into()),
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
        let files = ctx.input(|i| i.raw.dropped_files.clone());
        if !files.is_empty() && self.confirm.is_none() {
            let paths: Option<Vec<_>> = files.into_iter().map(|f| f.path).collect();
            if let Some(paths) = paths {
                self.tab = 0;
                if let Err(e) = self.draft.add(paths) {
                    self.warn(e)
                }
            } else {
                self.warn("Нужны локальные файлы")
            }
        }
        if shell::appearance_changed() {
            self.appearance.refresh(ctx);
            self.material.invalidate();
        }
        let activity = self.tray_activity();
        if let Some(tray) = &mut self.tray {
            tray.update(shell::TrayState {
                activity,
                web: self.web,
                tailscale: self.network == "Tailscale",
            });
        }
        self.material.sync(ctx);
        self.sidebar(ctx);
        let c = palette(ctx);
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
                    ui.add(Label::new(&self.status).truncate())
                        .on_hover_text(&self.status);
                });
            });
        let surface = Frame::new()
            .fill(self.material.background(c.bg, true))
            .inner_margin(Margin::symmetric(24, 14));
        CentralPanel::default().frame(surface).show(ctx, |ui| {
            let scroll=ScrollArea::vertical().id_salt(("page", self.tab)).auto_shrink([false,false]);
            scroll.show(ui, |ui| {
                ui.add_space(12.);
                ui.heading(["Отправить", "Входящие", "Сопряжение", "Настройки"][self.tab]);
                ui.add_space(8.);
                self.activity(ui, false);
                if self.tab == 3 {
                    self.appearance.settings(ui);
                    self.material.settings(ui);
                    card(ui).show(ui, |ui| {
                        ui.set_width(ui.available_width());
                        ui.horizontal_wrapped(|ui| {
                            section(ui,"\u{e774}","Веб-интерфейс");
                            ui.colored_label(if self.web { c.accent } else { c.muted }, if self.web { "Работает" } else { "Выключен" });
                            if ui.add_enabled(self.network == "Tailscale", Button::new("Открыть в браузере")).clicked() {
                                self.send(json!({"cmd":"web-open"}));
                            }
                            if self.web && ui.button("Остановить").clicked() {
                                self.send(json!({"cmd":"web-stop"}));
                            }
                        });
                        ui.label(RichText::new("Только для Tailscale на этом компьютере. Браузер покажет новые сообщения и ссылки. Не передавайте адрес страницы другим людям.").small().color(c.muted));
                    });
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
                    _ => self.setup.network(ui),
                };
                if let Some(cmd) = cmd {
                    self.configure(cmd)
                }
            });
        });
        self.dialog(ctx);
    }
}
fn main() -> eframe::Result {
    #[cfg(windows)]
    if !std::env::args_os()
        .skip(1)
        .eq([std::ffi::OsString::from("--host-stdio")])
    {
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
            .set_description("Откройте tailshare.exe из полного комплекта TailShare.")
            .show();
        return Ok(());
    }
    let opts = eframe::NativeOptions {
        viewport: ViewportBuilder::default()
            .with_inner_size([1080., 710.])
            .with_min_inner_size([946., 600.])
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
