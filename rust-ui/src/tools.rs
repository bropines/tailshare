//! Native forms supplied by the local backend. Never interpret output as commands.
use super::*;

pub const TAB: usize = 5;
const OUTPUT_LIMIT: usize = 128 * 1024;

#[derive(Default)]
pub(super) struct Tools {
    catalog: Vec<Value>,
    selected: usize,
    values: Vec<String>,
    pin: String,
    running: bool,
    cancelling: bool,
    state: Option<Status>,
    failed: bool,
    output: String,
    guest_qr: Option<TextureHandle>,
    truncated: bool,
}

fn localized<'a>(item: &'a Value, en: &str, ru: &str) -> &'a str {
    if locale::russian() && !s(item, ru).is_empty() {
        s(item, ru)
    } else {
        s(item, en)
    }
}

fn fields(tool: &Value) -> &[Value] {
    tool["fields"]
        .as_array()
        .map(Vec::as_slice)
        .unwrap_or_default()
}

fn paired(peers: &[Value]) -> impl Iterator<Item = &Value> {
    peers.iter().filter(|p| {
        yes(p, "trusted")
            && !s(p, "id").is_empty()
            && !s(p, "id").starts_with('@')
            && lower_hex(s(p, "fp"), 64)
    })
}

fn lower_hex(value: &str, length: usize) -> bool {
    value.len() == length
        && value
            .bytes()
            .all(|b| b.is_ascii_digit() || matches!(b, b'a'..=b'f'))
}

fn validate_value(tool: &str, field: &Value, value: &str) -> Result<(), &'static str> {
    if value.is_empty() && yes(field, "optional") {
        return Ok(());
    }
    if value.trim().is_empty() {
        return Err(tr("Обязательное поле", "Required field"));
    }
    if value.len() > 4096 || value.contains(['\0', '\n', '\r']) {
        return Err(tr(
            "Одна строка до 4096 байт",
            "Use one line up to 4096 bytes",
        ));
    }
    let key = s(field, "key");
    if field["type"] == "number" {
        let max = match key {
            "limit" => 1 << 20,
            "index" => 10,
            "count" => 100,
            _ => (1u64 << 40) - 1,
        };
        if !value.bytes().all(|b| b.is_ascii_digit())
            || !value.parse::<u64>().is_ok_and(|n| (1..=max).contains(&n))
        {
            return Err(match key {
                "limit" => tr("От 1 до 1 048 576 МиБ", "1 to 1,048,576 MiB"),
                "count" => tr("От 1 до 100", "1 to 100"),
                "index" => tr("От 1 до 10", "1 to 10"),
                _ => tr(
                    "Введите положительное целое число",
                    "Enter a positive whole number",
                ),
            });
        }
    }
    if tool.starts_with("relay-") && key == "url" {
        let origin = value.strip_suffix('/').unwrap_or(value);
        if !origin
            .get(..8)
            .is_some_and(|p| p.eq_ignore_ascii_case("https://"))
            || origin.len() <= 8
            || origin[8..].contains(['/', '?', '#', '@', '\\'])
            || origin.contains(char::is_whitespace)
        {
            return Err(tr(
                "Адрес HTTPS без пути и параметров",
                "Enter an HTTPS origin without a path or query",
            ));
        }
    }
    if tool == "relay-receive" {
        if key == "id" && !lower_hex(value, 32) {
            return Err(tr(
                "Нужно 32 символа 0–9, a–f",
                "Use 32 characters from 0–9 and a–f",
            ));
        }
        if key == "sha256" && (value.len() != 64 || !value.bytes().all(|b| b.is_ascii_hexdigit())) {
            return Err(tr(
                "Введите 64 шестнадцатеричных символа SHA-256",
                "Enter 64 hexadecimal SHA-256 characters",
            ));
        }
        if key == "name"
            && (value.trim() != value
                || value.ends_with('.')
                || value.contains(['/', '\\', ':', '<', '>', '"', '|', '?', '*']))
        {
            return Err(tr(
                "Укажите новое имя файла без пути",
                "Enter a new filename without a path",
            ));
        }
    }
    Ok(())
}

fn peer_label(p: &Value) -> String {
    let name = s(p, "name");
    let id = s(p, "id");
    let offline = if yes(p, "online") {
        ""
    } else {
        tr(" · Не в сети", " · Offline")
    };
    format!("{name} · {id}{offline}")
}

fn warning() -> &'static str {
    tr("На время работы приём передач приостановится. Завершите передачи, ответьте на запросы и остановите Drive.",
       "Receiving pauses while this tool runs. Finish transfers, respond to offers and stop Drive first.")
}

impl Tools {
    pub fn new(input: Value) -> Self {
        let mut tools = Self::default();
        if let Value::Array(mut catalog) = input {
            catalog.retain(|t| !s(t, "id").is_empty() && !s(t, "title").is_empty());
            catalog.sort_by(|a, b| s(a, "group").cmp(s(b, "group")));
            tools.catalog = catalog;
            tools.select(0);
        }
        tools
    }
    fn select(&mut self, idx: usize) {
        self.selected = idx;
        self.pin.clear();
        self.guest_qr = None;
        self.output.clear();
        self.truncated = false;
        self.state = None;
        self.values.clear();
        if let Some(t) = self.catalog.get(idx) {
            for field in fields(t) {
                let default = s(field, "default");
                self.values.push(match s(field, "type") {
                    "bool" => (default == "true").to_string(),
                    "peer" => String::new(),
                    _ => default.into(),
                });
            }
        }
    }

    pub fn exclusive(&self) -> bool {
        self.running && yes(&self.catalog[self.selected], "exclusive")
    }

    pub(super) fn blocks(&self, cmd: &str) -> bool {
        self.running
            && !matches!(cmd, "tool-cancel" | "mcp-disable")
            && (self.exclusive()
                || matches!(cmd, "connect" | "settings" | "pin" | "unpin" | "tool"))
    }

    fn prepare(&self, peers: &[Value], idle: bool) -> Option<(Value, String)> {
        let tool = self.catalog.get(self.selected)?;
        if self.running || (yes(tool, "exclusive") && !idle) {
            return None;
        }
        let lang = if locale::russian() { "ru" } else { "en" };
        let mut command =
            json!({"cmd":"tool","lang":lang,"value":tool["id"],"options":{},"accepted":true});
        let mut details = localized(tool, "help", "helpRu").to_owned();
        if yes(tool, "exclusive") {
            details.push_str("\n\n");
            details.push_str(warning());
        }
        for (f, value) in fields(tool).iter().zip(&self.values) {
            let key = s(f, "key");
            if key.is_empty() || command["options"].get(key).is_some() {
                return None;
            }
            validate_value(s(tool, "id"), f, value).ok()?;
            if value.is_empty() {
                continue;
            }
            let display = match s(f, "type") {
                "peer" => {
                    if command["fp"].is_string() {
                        return None;
                    }
                    let peer =
                        paired(peers).find(|p| s(p, "id") == value && s(p, "fp") == self.pin)?;
                    command["fp"] = json!(self.pin);
                    format!("{}\n{}", peer_label(peer), self.pin)
                }
                "bool" if value == "true" => tr("Да", "Yes").into(),
                "bool" if value == "false" => tr("Нет", "No").into(),
                "ip" if value
                    .parse::<std::net::Ipv4Addr>()
                    .is_ok_and(|ip| ip.is_private()) =>
                {
                    value.clone()
                }
                "number" => value.clone(),
                "file" | "folder" if std::path::Path::new(value).is_absolute() => value.clone(),
                "text" => value.clone(),
                _ => return None,
            };
            command["options"][key] = json!(value);
            details.push_str(&format!("\n\n{}\n{display}", localized(f, "label", "ru")));
        }
        Some((command, details))
    }

    fn start(&mut self) {
        self.guest_qr = None;
        self.output.clear();
        self.truncated = false;
        self.failed = false;
        self.cancelling = false;
        self.running = true;
        self.state = Some(Status::new("Запуск…", "Starting…"));
    }

    pub fn event(&mut self, ctx: &Context, event: &Value) {
        if !self.running || self.catalog[self.selected]["id"] != event["id"] {
            return;
        }
        let guest = event["id"] == "guest";
        if guest && event["action"] == "output" && event["qr"].is_string() {
            self.guest_qr = setup::qr_texture(ctx, s(event, "qr"));
        }
        let value = s(event, "value");
        if !value.is_empty() {
            // Output is a byte stream split into UTF-8 chunks by toolWriter.
            if event["action"] != "output"
                && !self.output.is_empty()
                && !self.output.ends_with('\n')
            {
                self.output.push('\n');
            }
            self.output.push_str(value);
            if self.output.len() > OUTPUT_LIMIT {
                let mut cut = self.output.len() - OUTPUT_LIMIT;
                while !self.output.is_char_boundary(cut) {
                    cut += 1;
                }
                self.output.drain(..cut);
                self.truncated = true;
            }
        }
        match s(event, "action") {
            "started" if !self.cancelling => {
                self.state = Some(Status::new("Выполняется", "Running"))
            }
            "error" | "done" => {
                if guest {
                    self.guest_qr = None;
                    self.output.clear();
                    self.truncated = false;
                    if event["action"] == "error" && !value.contains("://") {
                        self.output.push_str(value);
                    }
                }
                self.running = false;
                let cancelled =
                    self.cancelling && event["action"] == "error" && value == "context canceled";
                self.cancelling = false;
                self.failed = event["action"] == "error" && !cancelled;
                self.state = Some(if cancelled {
                    Status::new("Отменено", "Cancelled")
                } else if self.failed {
                    Status::new("Ошибка", "Failed")
                } else {
                    Status::new("Завершено", "Finished")
                });
            }
            _ => {}
        }
    }

    fn form(&mut self, ui: &mut Ui, peers: &[Value], idle: bool) -> bool {
        let c = palette(ui.ctx());
        let mut next = self.selected;
        ui.add_enabled_ui(!self.running, |ui| {
            ComboBox::from_id_salt("tool-selection")
                .width(ui.available_width())
                .selected_text(localized(&self.catalog[self.selected], "title", "ru"))
                .show_ui(ui, |ui| {
                    let mut group = None;
                    for (i, t) in self.catalog.iter().enumerate() {
                        let name = localized(t, "group", "groupRu");
                        if group != Some(name) {
                            if group.is_some() {
                                ui.separator();
                            }
                            ui.strong(name);
                            group = Some(name);
                        }
                        ui.selectable_value(&mut next, i, localized(t, "title", "ru"));
                    }
                });
            if next != self.selected {
                self.select(next);
            }
        });
        let tool = &self.catalog[self.selected];
        ui.add(Label::new(localized(tool, "help", "helpRu")).wrap());
        if yes(tool, "exclusive") {
            ui.colored_label(
                if idle || self.running {
                    c.muted
                } else {
                    c.danger
                },
                warning(),
            );
        }
        ui.add_enabled_ui(!self.running, |ui| {
            for (field, val) in fields(tool).iter().zip(&mut self.values) {
                let kind = s(field, "type");
                let label = localized(field, "label", "ru");
                ui.push_id((self.selected, s(field, "key")), |ui| {
                    ui.add_space(4.);
                    if kind == "bool" {
                        let mut checked = val == "true";
                        if ui.checkbox(&mut checked, label).changed() {
                            *val = checked.to_string();
                        }
                        return;
                    }
                    ui.horizontal_wrapped(|ui| {
                        ui.strong(label);
                        if yes(field, "optional") {
                            ui.weak(tr("Необязательно", "Optional"));
                        }
                    });
                    match kind {
                        "peer" => {
                            let current =
                                paired(peers).find(|p| s(p, "id") == val && s(p, "fp") == self.pin);
                            let name = current.map(peer_label).unwrap_or_else(|| {
                                tr("Выберите устройство", "Choose a device").into()
                            });
                            ComboBox::from_id_salt("recipient")
                                .width(ui.available_width())
                                .selected_text(name)
                                .show_ui(ui, |ui| {
                                    if yes(field, "optional")
                                        && ui
                                            .selectable_label(
                                                val.is_empty(),
                                                tr("Без устройства", "No device"),
                                            )
                                            .clicked()
                                    {
                                        val.clear();
                                        self.pin.clear();
                                    }
                                    for p in paired(peers) {
                                        if ui
                                            .selectable_label(
                                                s(p, "id") == val && s(p, "fp") == self.pin,
                                                peer_label(p),
                                            )
                                            .clicked()
                                        {
                                            *val = s(p, "id").into();
                                            self.pin = s(p, "fp").into();
                                        }
                                    }
                                });
                            if current.is_some() {
                                ui.add(
                                    Label::new(RichText::new(&self.pin).small().monospace()).wrap(),
                                );
                            }
                        }
                        "file" | "folder" => {
                            ui.horizontal_wrapped(|ui| {
                                #[cfg(windows)]
                                if ui.button(tr("Выбрать…", "Choose…")).clicked() {
                                    let file = kind == "file";
                                    let selected = self.selected;
                                    let key = s(field, "key").to_owned();
                                    picker::open(
                                        ui.ctx(),
                                        move || {
                                            let dialog = rfd::FileDialog::new();
                                            if file {
                                                dialog.pick_file()
                                            } else {
                                                dialog.pick_folder()
                                            }
                                        },
                                        move |app, path| {
                                            let tools = &mut app.tools;
                                            if tools.running || selected != tools.selected {
                                                return;
                                            }
                                            if let Some(i) =
                                                tools.catalog.get(selected).and_then(|t| {
                                                    fields(t)
                                                        .iter()
                                                        .position(|f| s(f, "key") == key)
                                                })
                                            {
                                                tools.values[i] =
                                                    path.to_str().unwrap_or_default().into();
                                            }
                                        },
                                    );
                                }
                                if !val.is_empty() && ui.button(tr("Сбросить", "Clear")).clicked()
                                {
                                    val.clear();
                                }
                            });
                            if !val.is_empty() {
                                ui.add(Label::new(val.as_str()).wrap());
                            }
                        }
                        _ => {
                            let hint = match kind {
                                "ip" => tr("Частный IPv4", "Private IPv4"),
                                "number" => tr("Целое число", "Whole number"),
                                _ => "",
                            };
                            ui.add(
                                TextEdit::singleline(val)
                                    .hint_text(hint)
                                    .desired_width(f32::INFINITY),
                            );
                            if !val.is_empty() {
                                if let Err(message) = validate_value(s(tool, "id"), field, val) {
                                    ui.colored_label(c.danger, message);
                                }
                            }
                        }
                    }
                });
            }
        });
        if self.running {
            return false;
        }
        let valid = self.prepare(peers, idle).is_some();
        let label = if yes(tool, "confirm") || yes(tool, "exclusive") {
            tr("Проверить и запустить…", "Review and run…")
        } else {
            tr("Запустить", "Run")
        };
        ui.add_space(8.);
        let run = ui
            .add_enabled_ui(valid, |ui| primary(ui, label))
            .inner
            .clicked();
        if !valid && (idle || !yes(tool, "exclusive")) {
            ui.colored_label(
                c.muted,
                tr(
                    "Заполните обязательные поля и проверьте значения.",
                    "Fill in required fields and check the values.",
                ),
            );
        }
        run
    }
}

impl App {
    fn tools_idle(&self) -> bool {
        self.active.is_empty() && self.pending.is_none() && self.direct.idle() && self.drive.idle()
    }
    pub fn run_tool(&mut self, command: Value) {
        if self
            .tools
            .prepare(&self.peers, self.tools_idle())
            .is_none_or(|(new, _)| new != command)
        {
            self.warn(Status::new(
                "Проверьте устройство и активные передачи",
                "Check the device and active transfers",
            ));
            return;
        }
        if self.send(command) {
            self.tools.start();
            self.tab = TAB;
        }
    }

    pub fn tools_settings(&mut self, ui: &mut Ui) {
        if self.tools.catalog.is_empty() {
            return;
        }
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal_wrapped(|ui| {
                section(ui, "\u{e90f}", tr("Инструменты", "Tools"));
                if self.tools.running {
                    ui.spinner();
                }
                if ui.button(tr("Открыть…", "Open…")).clicked() {
                    self.tab = TAB;
                }
            });
        });
    }

    pub fn tools_screen(&mut self, ui: &mut Ui) {
        if !self.tools.exclusive()
            && ui
                .button(tr("Назад к настройкам", "Back to settings"))
                .clicked()
        {
            self.tab = 3;
            return;
        }
        if self.tools.catalog.is_empty() {
            self.tab = 3;
            return;
        }
        let idle = self.tools_idle();
        let run = !self.tools.running
            && card(ui)
                .show(ui, |ui| {
                    ui.set_width(ui.available_width());
                    self.tools.form(ui, &self.peers, idle)
                })
                .inner;
        if run {
            if let Some((command, details)) = self.tools.prepare(&self.peers, idle) {
                let tool = &self.tools.catalog[self.tools.selected];
                if yes(tool, "confirm") || yes(tool, "exclusive") {
                    let title = localized(tool, "title", "ru").to_owned();
                    self.ask(&title, details, command, false);
                } else {
                    self.run_tool(command);
                }
            }
        }
        if self.tools.state.is_none() {
            return;
        }
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.strong(localized(
                &self.tools.catalog[self.tools.selected],
                "title",
                "ru",
            ));
            ui.horizontal_wrapped(|ui| {
                let c = palette(ui.ctx());
                if self.tools.running {
                    ui.spinner();
                }
                if let Some(status) = &self.tools.state {
                    ui.colored_label(
                        if self.tools.failed {
                            c.danger
                        } else {
                            c.accent
                        },
                        status.text(),
                    );
                }
                if self.tools.running
                    && !self.tools.cancelling
                    && ui.button(tr("Остановить", "Stop")).clicked()
                    && self.send(json!({"cmd":"tool-cancel"}))
                {
                    self.tools.cancelling = true;
                    self.tools.state = Some(Status::new("Останавливаем…", "Stopping…"));
                }
                if !self.tools.output.is_empty() {
                    if ui.button(tr("Копировать", "Copy")).clicked() {
                        ui.ctx().copy_text(self.tools.output.clone());
                    }
                    if ui.button(tr("Очистить", "Clear")).clicked() {
                        self.tools.guest_qr=None;
                        self.tools.output.clear();
                        self.tools.truncated = false;
                    }
                }
            });
            if let Some(texture)=&self.tools.guest_qr {
                ui.label(tr("Показывайте код только получателю. Сверьте отпечаток сертификата перед загрузкой.",
                    "Only show the code to the recipient. Verify the certificate fingerprint before downloading."));
                ui.vertical_centered(|ui| {
                    ui.image((texture.id(), Vec2::splat(ui.available_width().min(320.))));
                });
            }
            if self.tools.truncated {
                ui.weak(tr("Показан конец вывода", "Showing the end of the output"));
            }
            ScrollArea::vertical()
                .id_salt("tool-output")
                .stick_to_bottom(true)
                .max_height(280.)
                .show(ui, |ui| {
                    ui.add(
                        Label::new(RichText::new(&self.tools.output).monospace())
                            .wrap()
                            .selectable(true),
                    );
                });
        });
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    fn catalog() -> Value {
        json!([{
            "id":"sync","title":"Exchange","ru":"Обмен","group":"Sync","groupRu":"Синхронизация",
            "help":"Review","helpRu":"Проверить","exclusive":true,"confirm":true,
            "fields":[
                {"key":"peer","type":"peer","label":"Device","ru":"Устройство"},
                {"key":"count","type":"number","default":"3","label":"Count","ru":"Количество"},
                {"key":"listen","type":"ip","label":"Address","ru":"Адрес","optional":true},
                {"key":"all","type":"bool","label":"All","ru":"Все"},
                {"key":"note","type":"text","optional":true},
                {"key":"file","type":"file","optional":true},
                {"key":"folder","type":"folder","optional":true}
            ]
        },{"id":"status","group":"Tools","title":"Status"}])
    }
    fn peers() -> Vec<Value> {
        vec![json!({"trusted":true,"id":"pc","fp":"a".repeat(64),"online":false})]
    }
    fn populated() -> Tools {
        let mut tools = Tools::new(catalog());
        tools.values[0] = "pc".into();
        tools.pin = "a".repeat(64);
        tools
    }
    #[test]
    fn exclusive_revalidates_current_pairing_and_options() {
        let mut tools = populated();
        let mut devices = peers();
        assert!(tools.prepare(&devices, false).is_none());
        let (cmd, details) = tools.prepare(&devices, true).unwrap();
        assert!(details.contains(&"a".repeat(64)) && details.contains(warning()));
        assert_eq!(
            cmd,
            json!({"cmd":"tool","lang":tr("ru","en"),"value":"sync","fp":"a".repeat(64),"accepted":true,
                    "options":{"peer":"pc","count":"3","all":"false"}})
        );
        tools.values[2] = "8.8.8.8".into();
        assert!(tools.prepare(&devices, true).is_none());
        tools.values[2] = "192.168.1.1".into();
        tools.values[1] = "2.5".into();
        assert!(tools.prepare(&devices, true).is_none());
        tools.values[1] = "100".into();
        assert!(tools.prepare(&devices, true).is_some());
        devices[0]["fp"] = json!("new");
        assert!(tools.prepare(&devices, true).is_none());
        devices[0]["trusted"] = json!(false);
        assert!(tools.prepare(&devices, true).is_none());
        tools.select(1);
        assert_eq!(
            tools.prepare(&[], false).unwrap().0,
            json!({"cmd":"tool","lang":tr("ru","en"),"value":"status","options":{},"accepted":true})
        );
    }
    #[test]
    fn output_is_bounded_and_scoped() {
        let mut tools = populated();
        tools.start();
        assert!(tools.exclusive());
        tools.event(
            &Context::default(),
            &json!({"action":"output","id":"other","value":"ignored"}),
        );
        assert!(tools.output.is_empty());
        tools.event(
            &Context::default(),
            &json!({"action":"output","id":"sync","value":"Ж".repeat(OUTPUT_LIMIT)+"!"}),
        );
        assert!(
            tools.truncated && tools.output.len() <= OUTPUT_LIMIT && tools.output.ends_with('!')
        );
        tools.event(
            &Context::default(),
            &json!({"action":"error","id":"sync","value":"error"}),
        );
        assert!(tools.failed && !tools.exclusive() && !tools.running);
        tools.start();
        assert!(!tools.truncated && tools.output.is_empty());
        tools.event(
            &Context::default(),
            &json!({"action":"done","id":"sync","value":"complete"}),
        );
        assert!(!tools.failed && !tools.running);
        tools.select(1);
        assert!(tools.output.is_empty() && tools.pin.is_empty());
    }
    #[test]
    fn cancellation_waits_for_terminal_event_and_preserves_chunks() {
        let mut tools = populated();
        tools.start();
        tools.event(
            &Context::default(),
            &json!({"action":"output","id":"sync","value":"{\"pa"}),
        );
        tools.event(
            &Context::default(),
            &json!({"action":"output","id":"sync","value":"th\":1}"}),
        );
        assert_eq!(tools.output, r#"{"path":1}"#);
        tools.cancelling = true;
        tools.event(
            &Context::default(),
            &json!({"action":"started","id":"sync"}),
        );
        assert!(tools.blocks("connect") && !tools.blocks("tool-cancel"));
        tools.event(
            &Context::default(),
            &json!({"action":"error","id":"sync","value":"context canceled"}),
        );
        assert!(!tools.running && !tools.failed && !tools.cancelling);
        tools.start();
        tools.cancelling = true;
        tools.event(
            &Context::default(),
            &json!({"action":"error","id":"sync","value":"bad token"}),
        );
        assert!(!tools.running && tools.failed && tools.output == "bad token");
    }

    #[test]
    fn relay_eight_fields_scroll_and_validate() {
        let mut tools = Tools::new(
            json!([{"id":"relay-receive","title":"Receive encrypted file","group":"Offline relay",
            "fields":[{"key":"url","type":"text","label":"Trusted HTTPS origin"},
            {"key":"token","type":"file","label":"Download token file"},
            {"key":"identity","type":"file","label":"Private key file"},
            {"key":"id","type":"text","label":"Object ID"},
            {"key":"sha256","type":"text","label":"Expected SHA-256"},
            {"key":"folder","type":"folder","label":"Private folder"},
            {"key":"name","type":"text","label":"New filename"},
            {"key":"limit","type":"number","label":"Maximum MiB","default":"1024"}]}]),
        );
        let base = std::env::temp_dir();
        tools.values[0] = "https://relay.example".into();
        tools.values[1] = base.join("token").display().to_string();
        tools.values[2] = base.join("identity").display().to_string();
        tools.values[3] = "a".repeat(32);
        tools.values[4] = "aB01".repeat(16);
        tools.values[5] = base.display().to_string();
        tools.values[6] = "new.txt".into();
        let cmd = tools.prepare(&[], true).unwrap().0;
        assert_eq!(cmd["options"].as_object().unwrap().len(), 8);
        assert_eq!(cmd["options"]["sha256"], "aB01".repeat(16));
        assert!(cmd.get("fp").is_none());
        let ctx = Context::default();
        setup(&ctx);
        let mut height = 0.;
        let mut end_visible = false;
        for i in 0..3 {
            let input = RawInput {
                screen_rect: Some(Rect::from_min_size(Pos2::ZERO, vec2(440., 320.))),
                ..Default::default()
            };
            let _ = ctx.run(input, |ctx| {
                CentralPanel::default().show(ctx, |ui| {
                    let scroll = ScrollArea::vertical()
                        .id_salt(("page", TAB))
                        .vertical_scroll_offset(height)
                        .show(ui, |ui| {
                            assert!(!tools.form(ui, &[], true));
                            end_visible = ui.min_rect().bottom() <= ui.clip_rect().bottom() + 1.;
                        });
                    height = scroll.content_size.y - scroll.inner_rect.height();
                });
            });
            assert!(height > 0.);
            if i == 0 {
                assert!(!end_visible);
            }
        }
        assert!(end_visible);
        for (i, bad) in [
            (0, "http://relay.example"),
            (0, "https://relay.example/private"),
            (3, "abc"),
            (4, "abcd"),
            (
                4,
                "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz",
            ),
            (6, "../name"),
            (6, "x:new"),
            (7, "0"),
            (7, "1048577"),
        ] {
            let original = std::mem::replace(&mut tools.values[i], bad.into());
            assert!(tools.prepare(&[], true).is_none());
            tools.values[i] = original;
        }
    }

    #[test]
    fn guest_qr_and_link_are_ephemeral() {
        use base64::{engine::general_purpose::STANDARD, Engine};
        let ctx = Context::default();
        let mut png = std::io::Cursor::new(Vec::new());
        image::GrayImage::new(320, 320)
            .write_to(&mut png, image::ImageFormat::Png)
            .unwrap();
        let qr = STANDARD.encode(png.into_inner());
        let mut tools = Tools::new(json!([{"id":"guest","title":"Guest"}]));
        for action in ["done", "error"] {
            tools.start();
            tools.event(
                &ctx,
                &json!({"action":"output","id":"guest","value":"","qr":qr}),
            );
            tools.event(
                &ctx,
                &json!({"action":"output","id":"guest","value":"https://host/#secret"}),
            );
            assert!(tools.guest_qr.is_some() && tools.output.contains("secret"));
            tools.event(
                &ctx,
                &json!({"action":action,"id":"guest","value":"expired"}),
            );
            assert!(tools.guest_qr.is_none() && !tools.output.contains("secret"));
        }
    }

    #[test]
    fn passive_render_never_runs() {
        let ctx = Context::default();
        setup(&ctx);
        let mut tools = populated();
        for index in [0, 1] {
            let _ = ctx.run(Default::default(), |ctx| {
                CentralPanel::default().show(ctx, |ui| {
                    ui.set_width(420.);
                    assert!(!tools.form(ui, &peers(), true));
                    assert!(!tools.running);
                });
            });
            tools.select(index + 1);
        }
    }
}
