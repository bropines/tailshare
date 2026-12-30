//! Drive is opt-in. The local preference never starts or restores a share.
use super::*;

pub const TAB: usize = 4;
#[derive(Default)]
pub struct Drive {
    pub enabled: bool,
    pending: Option<Value>,
    share: Option<Value>,
    mount: Option<Value>,
    listing: Option<Listing>,
    status: Option<Status>,
    failed: bool,
}
#[derive(Default)]
struct Listing {
    source: Value,
    items: Vec<Value>,
    filter: String,
    selected: Option<usize>,
    preview: Option<String>,
    thumbnail: Option<TextureHandle>,
}

fn thumbnail(ctx: &Context, value: &str) -> Option<TextureHandle> {
    use base64::{engine::general_purpose::STANDARD, Engine};
    if value.len() > 768 * 1024 {
        return None;
    }
    let bytes = STANDARD.decode(value).ok()?;
    let reader =
        image::ImageReader::with_format(std::io::Cursor::new(&bytes), image::ImageFormat::Png);
    let (w, h) = reader.into_dimensions().ok()?;
    if !(1..=320).contains(&w) || !(1..=320).contains(&h) {
        return None;
    }
    let rgba = image::load_from_memory_with_format(&bytes, image::ImageFormat::Png)
        .ok()?
        .into_rgba8();
    Some(ctx.load_texture(
        "drive-thumbnail",
        ColorImage::from_rgba_unmultiplied([w as usize, h as usize], &rgba),
        TextureOptions::LINEAR,
    ))
}

fn paired(p: &Value) -> bool {
    yes(p, "trusted") && !s(p, "id").is_empty() && !s(p, "fp").is_empty()
}
fn matches_peer(cmd: &Value, p: &Value) -> bool {
    paired(p) && cmd["id"] == p["id"] && cmd["fp"] == p["fp"]
}
fn remote(cmd: &str, p: &Value) -> Value {
    json!({"cmd":cmd,"id":p["id"],"fp":p["fp"]})
}

impl Drive {
    pub fn new() -> Self {
        Self {
            #[cfg(windows)]
            enabled: material::read_drive(),
            ..Default::default()
        }
    }
    pub fn reset(&mut self) {
        *self = Self {
            enabled: self.enabled,
            ..Default::default()
        };
    }
    pub(super) fn idle(&self) -> bool {
        self.pending.is_none() && self.share.is_none() && self.mount.is_none()
    }

    pub fn validate(&mut self, peers: &[Value]) {
        let stale =
            |cmd: &Value| cmd["id"].is_string() && !peers.iter().any(|p| matches_peer(cmd, p));
        if self.listing.as_ref().is_some_and(|l| stale(&l.source)) {
            self.listing = None;
        }
        for session in [&mut self.mount, &mut self.share].into_iter().flatten() {
            if stale(session) {
                session["stale"] = json!(true);
                session["value"] = Value::Null;
            }
        }
        // Keep the request busy until it finishes, but discard stale remote data.
        if let Some(cmd) = self.pending.as_mut().filter(|cmd| stale(cmd)) {
            cmd["stale"] = json!(true);
        }
    }
    fn cleanup(&self) -> impl Iterator<Item = &'static str> + '_ {
        [(&self.mount, "drive-unmount"), (&self.share, "drive-stop")]
            .into_iter()
            .filter_map(|(state, cmd)| {
                let active = state.as_ref()?;
                (yes(active, "stale") && !yes(active, "stopping")).then_some(cmd)
            })
    }
    fn sent(&mut self, cmd: Value) {
        match s(&cmd, "cmd") {
            "drive-cancel" => return,
            "drive-stop" | "drive-unmount" => {
                let session = if cmd["cmd"] == "drive-stop" {
                    &mut self.share
                } else {
                    &mut self.mount
                };
                if let Some(active) = session {
                    active["stopping"] = json!(true);
                }
                return;
            }
            "drive-list" | "drive-pins" => self.listing = None,
            "drive-preview" | "drive-thumbnail" => {
                if let Some(l) = &mut self.listing {
                    l.preview = None;
                    l.thumbnail = None;
                }
            }
            _ => {}
        }
        self.pending = Some(cmd);
        self.failed = false;
        self.status = None;
    }
    pub fn event(&mut self, ctx: &Context, mut v: Value) {
        let action = s(&v, "action").to_owned();
        if action == "unmount" {
            if self
                .pending
                .as_ref()
                .is_some_and(|p| p["cmd"] == "drive-mount")
            {
                self.pending = None;
            }
            self.mount = None;
            let problem = s(&v, "value");
            self.failed = !problem.is_empty();
            self.status = Some(if self.failed {
                Status::new(
                    format!("Сеанс завершён. Проверьте регистрацию папки в Windows · {problem}"),
                    format!("Session ended. Check the Windows folder registration · {problem}"),
                )
            } else {
                Status::new("Папка отключена", "Folder disconnected")
            });
            return;
        }
        if action == "stop" {
            if self
                .pending
                .as_ref()
                .is_some_and(|p| p["cmd"] == "drive-share")
            {
                self.pending = None;
            }
            self.share = None;
            self.status = Some(Status::new("Доступ закрыт", "Sharing stopped"));
            self.failed = false;
            return;
        }
        if action == "error" {
            let value = s(&v, "value");
            self.pending = None;
            self.failed = true;
            self.status = Some(Status::new(
                format!("Не удалось выполнить операцию · {value}"),
                format!("Operation failed · {value}"),
            ));
            return;
        }
        let Some(mut cmd) = self.pending.take() else {
            return;
        };
        if action != "cancel" && s(&cmd, "cmd").strip_prefix("drive-") != Some(&action) {
            self.pending = Some(cmd);
            return;
        }
        if action == "mount" || action == "share" {
            // Keep a tombstone until the helper confirms shutdown. A late
            // mount or share must never expose an unverified path.
            if yes(&cmd, "stale") || !cmd["id"].is_string() || cmd["id"] != v["peer"] {
                cmd["stale"] = json!(true);
                cmd["value"] = Value::Null;
            } else if action == "mount" {
                cmd["value"] = v["value"].take();
            }
            if action == "mount" {
                self.mount = Some(cmd);
            } else {
                self.share = Some(cmd);
            }
            return;
        }
        if yes(&cmd, "stale")
            || (!s(&v, "peer").is_empty() && cmd["id"].is_string() && v["peer"] != cmd["id"])
        {
            self.failed = true;
            self.status = Some(Status::new(
                "Устройство изменилось. Обновите список.",
                "Device changed. Refresh the list.",
            ));
            return;
        }
        self.failed = false;
        let value = s(&v, "value");
        self.status = Some(match action.as_str() {
            "list" | "pins" => {
                let items = match v["items"].take() {
                    Value::Array(items) => items,
                    _ => vec![],
                };
                self.listing = Some(Listing {
                    source: cmd,
                    items,
                    ..Default::default()
                });
                return;
            }
            "thumbnail" => {
                if let Some(l) = &mut self.listing {
                    l.thumbnail = thumbnail(ctx, value);
                    if l.thumbnail.is_some() {
                        return;
                    }
                }
                self.failed = true;
                Status::new("Не удалось показать миниатюру", "Invalid image preview")
            }
            "remove" => {
                self.listing = None;
                Status::new("Локальная копия удалена", "Offline copy removed")
            }
            "preview" => {
                if let Some(l) = &mut self.listing {
                    l.preview = Some(value.into());
                }
                return;
            }
            "get" => {
                let path = cmd["paths"][0].as_str().unwrap_or(value);
                Status::new(format!("Сохранено · {path}"), format!("Saved · {path}"))
            }
            "pin" => Status::new("Доступно без сети", "Available offline"),
            "clear" => {
                if self.listing.as_ref().is_some_and(|l| l.local()) {
                    self.listing = None;
                }
                Status::new("Кеш очищен", "Cache cleared")
            }
            "cancel" => Status::new("Операция отменена", "Operation cancelled"),
            _ => return,
        });
    }
}

impl App {
    pub(super) fn stop_stale_drive(&mut self) {
        let actions: Vec<_> = self.drive.cleanup().collect();
        for action in actions {
            self.drive_send(json!({"cmd":action}));
        }
    }

    pub fn drive_send(&mut self, cmd: Value) {
        if !self.drive.enabled
            || (cmd["id"].is_string() && !self.peers.iter().any(|p| matches_peer(&cmd, p)))
        {
            return;
        }
        if self.send(cmd.clone()) {
            self.drive.sent(cmd);
        }
    }

    pub fn drive_settings(&mut self, ui: &mut Ui) {
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            let idle = self.drive.idle();
            let changed = ui.add_enabled_ui(idle, |ui| {
                toggle(ui, &mut self.drive.enabled, tr("Показывать Drive","Show Drive"))
            }).inner.changed();
            if changed {
                self.drive.reset();
                #[cfg(windows)]
                if !material::save_drive(self.drive.enabled) {
                    self.warn(Status::new(
                        "Не удалось сохранить настройку Drive",
                        "Could not save Drive preference",
                    ));
                }
            }
            let hint = if idle {
                tr(
                    "Просматривайте файлы сопряжённых устройств. Для доступа к вашей папке нужно подтверждение.",
                    "Browse files on paired devices. Sharing your folder requires confirmation.",
                )
            } else {
                tr(
                    "Чтобы скрыть Drive, завершите операции, отключите папку и закройте доступ.",
                    "Finish operations, disconnect the folder and stop sharing before hiding Drive.",
                )
            };
            ui.colored_label(palette(ui.ctx()).muted, hint);
        });
    }

    pub fn drive_screen(&mut self, ui: &mut Ui) {
        if !self.drive.enabled {
            return;
        }
        let c = palette(ui.ctx());
        let peer = self.peer().filter(|p| paired(p)).cloned();
        let busy = self.drive.pending.is_some();
        let mut cmd = None;
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            if let Some(mount) = &self.drive.mount {
                let path=s(mount, "value");
                ui.horizontal_wrapped(|ui|{
                    ui.colored_label(c.accent,tr("● Проводник · 1 час","● Explorer · 1 hour"));
                    ui.label(s(mount,"id"));
                    #[cfg(windows)]
                    if ui.add_enabled(!path.is_empty(),Button::new(tr("Открыть папку","Open folder"))).clicked() && !open_folder(path) {
                        self.drive.failed=true;
                        self.drive.status=Some(Status::new("Не удалось открыть папку","Could not open folder"));
                    }
                    if ui.button(tr("Отключить","Disconnect")).clicked(){
                        cmd=Some(json!({"cmd":"drive-unmount"}));
                    }
                });
                ui.add(Label::new(path).wrap());
                ui.separator();
            }
            if let Some(share) = &self.drive.share {
                ui.horizontal_wrapped(|ui| {
                    ui.colored_label(c.accent, tr("● Чтение на 1 час", "● Read-only for 1 hour"));
                    ui.label(s(share, "id"));
                    if ui.button(tr("Закрыть доступ", "Stop sharing")).clicked() {
                        cmd = Some(json!({"cmd":"drive-stop"}));
                    }
                });
                ui.add(Label::new(s(share, "value")).wrap());
                ui.separator();
            }
            if let Some(p) = &peer {
                ui.horizontal(|ui| {
                    section(ui, "\u{e8b7}", tr("Устройство", "Device"));
                    ui.add(Label::new(format!("{}  ·  {}", s(p, "name"), s(p, "id"))).truncate())
                        .on_hover_text(s(p, "id"));
                });
            } else {
                ui.label(tr(
                    "Выберите сопряжённое устройство слева.",
                    "Select a paired device on the left.",
                ));
            }
            ui.add_enabled_ui(!busy, |ui| {
                ui.horizontal_wrapped(|ui| {
                    if let Some(p) = &peer {
                        if primary(ui, tr("Запросить список", "Browse files")).clicked()
                        {
                            cmd = Some(remote("drive-list", p));
                        }
                        if self.drive.mount.is_none() && ui.button(tr("Подключить в Проводнике…","Connect in Explorer…")).clicked(){
                            self.ask(tr("Подключить на час?","Connect for one hour?"),local_format!(
                                "{} · {}\n{}\n\nПапка откроется только для чтения. Проводник и антивирус могут загружать данные автоматически. Прочитанные файлы могут остаться на компьютере после отключения.",
                                "{} · {}\n{}\n\nThe folder is read-only. Explorer and antivirus software may download data automatically. Files you read may remain on this PC after disconnecting.",
                                s(p,"name"),s(p,"id"),s(p,"fp")),remote("drive-mount",p),false);
                        }
                        if self.drive.share.is_none()
                            && ui
                                .button(tr("Поделиться папкой…", "Share folder…"))
                                .clicked()
                        {
                            self.ask_share(ui.ctx(), p);
                        }
                    }
                    if ui
                        .add_enabled(
                            !self.me.is_empty(),
                            Button::new(tr("Закреплённые", "Pinned files")),
                        )
                        .clicked()
                    {
                        cmd = Some(json!({"cmd":"drive-pins"}));
                    }
                    if ui
                        .add_enabled(
                            !self.me.is_empty(),
                            Button::new(tr("Очистить кеш…", "Clear cache…")),
                        )
                        .clicked()
                    {
                        self.ask(
                            tr("Очистить кеш Drive?", "Clear Drive cache?"),
                            tr(
                                "Будут удалены и закреплённые копии на этом компьютере.",
                                "This also deletes pinned copies on this PC.",
                            )
                            .into(),
                            json!({"cmd":"drive-clear"}),
                            false,
                        );
                    }
                });
            });
            if let Some(pending) = &self.drive.pending {
                ui.horizontal_wrapped(|ui| {
                    ui.spinner();
                    let action = s(pending, "cmd");
                    ui.label(match action {
                        "drive-mount" => tr("Подключаем…", "Connecting…"),
                        "drive-share" => tr("Открываем доступ…", "Sharing…"),
                        "drive-get" => tr("Сохраняем…", "Saving…"),
                        "drive-pin" => tr("Закрепляем…", "Pinning…"),
                        "drive-clear" => tr("Очищаем кеш…", "Clearing cache…"),
                        _ => tr("Загрузка…", "Loading…"),
                    });
                    ui.label(s(pending, "id"));
                    if !matches!(action, "drive-clear" | "drive-remove") && ui.button(tr("Отменить", "Cancel")).clicked()
                    {
                        cmd = Some(if action == "drive-mount" {
                            json!({"cmd":"drive-unmount"})
                        } else if action == "drive-share" {
                            json!({"cmd":"drive-stop"})
                        } else {
                            json!({"cmd":"drive-cancel"})
                        });
                    }
                });
            }
            if let Some(msg) = &self.drive.status {
                ui.colored_label(
                    if self.drive.failed {
                        c.danger
                    } else {
                        c.accent
                    },
                    msg.text(),
                );
            }
        });
        if let Some(l) = &mut self.drive.listing {
            if l.local() || peer.as_ref().is_some_and(|p| matches_peer(&l.source, p)) {
                card(ui).show(ui, |ui| {
                    ui.set_width(ui.available_width());
                    ui.add_enabled_ui(!busy, |ui| {
                        if let Some(request) = l.show(ui, self.setup.disk_enabled()) {
                            cmd = Some(request);
                        }
                    });
                });
            }
        }
        if let Some(cmd) = cmd {
            if cmd["cmd"] == "drive-remove" {
                if let Some(item) = self
                    .drive
                    .listing
                    .as_ref()
                    .filter(|l| l.local())
                    .and_then(|l| l.selected.and_then(|i| l.items.get(i)))
                    .filter(|item| item["id"] == cmd["value"])
                {
                    self.ask(
                        tr("Удалить локальную копию?", "Remove this offline copy?"),
                        local_format!(
                            "{}\n{}\n\nОригинал на другом устройстве сохранится.",
                            "{}\n{}\n\nThe original on the other device will stay intact.",
                            s(item, "name"),
                            s(item, "id")
                        ),
                        cmd,
                        false,
                    );
                }
            } else {
                self.drive_send(cmd);
            }
        }
    }

    #[cfg(windows)]
    fn ask_share(&mut self, ctx: &Context, p: &Value) {
        let peer = p.clone();
        picker::open(
            ctx,
            || rfd::FileDialog::new().pick_folder(),
            move |app, path| {
                if app.drive.enabled
                    && app.drive.pending.is_none()
                    && app.drive.share.is_none()
                    && app.peer().is_some_and(|p| matches_peer(&peer, p))
                {
                    app.confirm_share(&peer, path);
                }
            },
        );
    }

    #[cfg(windows)]
    fn confirm_share(&mut self, p: &Value, path: PathBuf) {
        if !quickdrop::local_path(&path) || path.to_str().is_none() {
            self.warn(Status::new(
                "Выберите локальную папку без ссылок",
                "Choose a local folder without links",
            ));
            return;
        }
        let mut cmd = remote("drive-share", p);
        cmd["value"] = json!(path);
        self.ask(tr("Разрешить чтение на час?","Allow reading for one hour?"),local_format!(
            "{} · {}\n{}\n\n{}\n\nУстройство сможет читать и копировать все файлы, включая скрытые, во всех вложенных папках. Доступ можно закрыть раньше во вкладке Drive.",
            "{} · {}\n{}\n\n{}\n\nThe device can read and copy all files, including hidden files, in this folder and every subfolder. Stop sharing earlier in Drive.",
            s(p,"name"),s(p,"id"),s(p,"fp"),path.display()),cmd,false);
    }
    #[cfg(not(windows))]
    fn ask_share(&mut self, _: &Context, _: &Value) {}
}

#[cfg(windows)]
fn open_folder(path: &str) -> bool {
    use windows_sys::Win32::UI::Shell::ShellExecuteW;
    let dir = std::path::Path::new(path);
    if path.contains('\0') || !quickdrop::local_path(dir) || !dir.is_dir() {
        return false;
    }
    let wide: Vec<_> = path.encode_utf16().chain([0]).collect();
    unsafe {
        ShellExecuteW(
            std::ptr::null_mut(),
            windows_sys::w!("explore"),
            wide.as_ptr(),
            std::ptr::null(),
            std::ptr::null(),
            1,
        ) as isize
            > 32
    }
}

impl Listing {
    fn local(&self) -> bool {
        self.source["cmd"] == "drive-pins"
    }

    fn request(&self, action: &str, item: &Value) -> Value {
        let mut cmd = if self.local() {
            json!({"cmd":action})
        } else {
            remote(action, &self.source)
        };
        cmd["value"] = item["id"].clone();
        if action == "drive-pin" {
            cmd["paths"] = json!([item["name"]]);
        }
        cmd
    }

    fn show(&mut self, ui: &mut Ui, disk: bool) -> Option<Value> {
        let mut cmd = None;
        let c = palette(ui.ctx());
        ui.horizontal(|ui| {
            section(
                ui,
                "\u{e8b7}",
                if self.local() {
                    tr("Закреплённые", "Pinned files")
                } else {
                    tr("Файлы", "Files")
                },
            );
            ui.colored_label(c.muted, self.items.len().to_string());
            if ui.button(tr("Обновить", "Refresh")).clicked() {
                cmd = Some(self.source.clone());
            }
        });
        if self.items.is_empty() {
            ui.label(tr("Список пуст", "No files"));
            return cmd;
        }
        if ui
            .add(
                TextEdit::singleline(&mut self.filter)
                    .desired_width(f32::INFINITY)
                    .hint_text(tr("Поиск по имени или пути", "Search by name or path")),
            )
            .changed()
        {
            self.selected = None;
            self.preview = None;
            self.thumbnail = None;
        }
        let query = self.filter.trim().to_lowercase();
        let indices: Vec<_> = self
            .items
            .iter()
            .enumerate()
            .filter(|(_, item)| query.is_empty() || s(item, "name").to_lowercase().contains(&query))
            .map(|(i, _)| i)
            .collect();
        if indices.is_empty() {
            ui.label(tr("Ничего не найдено", "No matches"));
        }
        ScrollArea::vertical()
            .id_salt("drive-list")
            .max_height(246.)
            .show_rows(ui, 36., indices.len(), |ui, range| {
                for &i in &indices[range] {
                    let item = &self.items[i];
                    let dir = yes(item, "dir");
                    let name = s(item, "name");
                    ui.horizontal(|ui| {
                        let size = if dir {
                            tr("Папка", "Folder").into()
                        } else {
                            amount(item["size"].as_u64().unwrap_or_default())
                        };
                        let width = (ui.available_width() - 100.).max(60.);
                        let button = Button::new(name)
                            .truncate()
                            .selected(self.selected == Some(i))
                            .frame(self.selected == Some(i))
                            .min_size(vec2(width, 36.));
                        let row = ui
                            .allocate_ui_with_layout(
                                vec2(width, 36.),
                                Layout::left_to_right(Align::Center),
                                |ui| ui.add_enabled(!dir && !s(item, "id").is_empty(), button),
                            )
                            .inner;
                        if row.on_hover_text(name).clicked() {
                            self.selected = Some(i);
                            self.preview = None;
                            self.thumbnail = None;
                        }
                        ui.colored_label(c.muted, size);
                    });
                }
            });
        if let Some(item) = self.selected.and_then(|i| self.items.get(i)) {
            ui.separator();
            ui.add(Label::new(RichText::new(s(item, "name")).strong()).wrap());
            ui.horizontal_wrapped(|ui| {
                #[cfg(windows)]
                if primary(ui, tr("Сохранить как…", "Save as…")).clicked() {
                    // A remote name must never supply a directory, drive or alternate stream.
                    let leaf = s(item, "name").rsplit(['/', '\\']).next().unwrap_or("");
                    let leaf = leaf.to_owned();
                    let mut get = self.request("drive-get", item);
                    picker::open(
                        ui.ctx(),
                        move || {
                            let mut dialog = rfd::FileDialog::new()
                                .set_title(tr("Сохранить в новый файл", "Save to a new file"));
                            if !leaf.contains([':', '\0'])
                                && !matches!(leaf.as_str(), "" | "." | "..")
                            {
                                dialog = dialog.set_file_name(leaf);
                            }
                            dialog
                                .save_file()
                                .filter(|p| p.is_absolute() && p.to_str().is_some())
                        },
                        move |app, path| {
                            let Some(l) = &app.drive.listing else { return };
                            let Some(item) = l.selected.and_then(|i| l.items.get(i)) else {
                                return;
                            };
                            if app.drive.pending.is_none() && l.request("drive-get", item) == get {
                                get["paths"] = json!([path]);
                                app.drive_send(get);
                            }
                        },
                    );
                }
                if ui.button(tr("Просмотр текста", "Text preview")).clicked() {
                    cmd = Some(self.request("drive-preview", item));
                }
                if ui
                    .add_enabled(
                        item["size"].as_u64().unwrap_or_default() <= 16 << 20,
                        Button::new(tr("Миниатюра", "Image preview")),
                    )
                    .on_hover_text(tr(
                        "PNG или JPEG до 16 МиБ и 16 Мп",
                        "PNG or JPEG up to 16 MiB and 16 MP",
                    ))
                    .clicked()
                {
                    cmd = Some(self.request("drive-thumbnail", item));
                }
                if self.local() {
                    if ui.button(tr("Удалить копию…", "Remove copy…")).clicked() {
                        cmd = Some(self.request("drive-remove", item));
                    }
                } else {
                    if ui
                        .add_enabled(disk, Button::new(tr("Закрепить", "Pin offline")))
                        .on_disabled_hover_text(tr(
                            "Включите кеш на диске в настройках",
                            "Enable disk caching in Settings",
                        ))
                        .clicked()
                    {
                        cmd = Some(self.request("drive-pin", item));
                    }
                }
            });
            if let Some(image) = &self.thumbnail {
                ui.image((image.id(), image.size_vec2()));
            }
            if let Some(text) = &self.preview {
                ScrollArea::vertical()
                    .id_salt("drive-preview")
                    .max_height(180.)
                    .show(ui, |ui| {
                        ui.add(
                            Label::new(RichText::new(text).monospace())
                                .selectable(true)
                                .wrap(),
                        );
                    });
            }
        }
        cmd
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    fn list() -> Value {
        json!({"cmd":"drive-list","id":"phone","fp":"pin"})
    }
    fn incoming() -> Value {
        json!({"type":"drive","action":"list","peer":"phone","items":[{"id":"abc","name":"Documents/notes.txt","size":71}]})
    }

    #[test]
    fn listing_and_preview_follow_trusted_key() {
        let mut d = Drive::default();
        assert!(!d.enabled);
        d.sent(list());
        d.event(&Context::default(), incoming());
        let l = d.listing.as_ref().unwrap();
        let cmd = l.request("drive-preview", &l.items[0]);
        assert_eq!(
            cmd,
            json!({"cmd":"drive-preview","id":"phone","fp":"pin","value":"abc"})
        );
        d.sent(cmd);
        d.event(
            &Context::default(),
            json!({"action":"preview","peer":"phone","value":"hello"}),
        );
        assert_eq!(
            d.listing.as_ref().unwrap().preview.as_deref(),
            Some("hello")
        );
        d.validate(&[json!({"id":"phone","fp":"pin","trusted":true})]);
        assert!(d.listing.is_some());
        d.validate(&[json!({"id":"phone","fp":"changed","trusted":true})]);
        assert!(d.listing.is_none());
        d.sent(list());
        d.validate(&[]);
        d.event(&Context::default(), incoming());
        assert!(d.listing.is_none() && d.idle());
    }

    #[test]
    fn local_copies_do_not_request_remote_data() {
        let mut d = Drive::default();
        d.sent(json!({"cmd":"drive-pins"}));
        d.event(
            &Context::default(),
            json!({"action":"pins","items":[{"id":"snapshot","name":"notes.txt","size":71}]}),
        );
        d.validate(&[]);
        let l = d.listing.as_ref().unwrap();
        assert_eq!(
            l.request("drive-get", &l.items[0]),
            json!({"cmd":"drive-get","value":"snapshot"})
        );
        assert_eq!(
            l.request("drive-preview", &l.items[0]),
            json!({"cmd":"drive-preview","value":"snapshot"})
        );
        d.sent(json!({"cmd":"drive-clear"}));
        d.event(&Context::default(), json!({"action":"clear"}));
        assert!(d.listing.is_none());
    }

    #[test]
    fn thumbnail_and_pin_requests() {
        let ctx = Context::default();
        let mut d = Drive::default();
        d.sent(list());
        d.event(&ctx, incoming());
        let l = d.listing.as_ref().unwrap();
        assert_eq!(
            l.request("drive-pin", &l.items[0])["paths"],
            json!(["Documents/notes.txt"])
        );
        d.sent(json!({"cmd":"drive-pins"}));
        d.event(
            &ctx,
            json!({"action":"pins","items":[{"id":"snap","name":"pic.png"}]}),
        );
        let l = d.listing.as_ref().unwrap();
        let cmd = l.request("drive-thumbnail", &l.items[0]);
        assert_eq!(cmd, json!({"cmd":"drive-thumbnail","value":"snap"}));
        d.sent(cmd);
        d.event(&ctx,json!({"action":"thumbnail","value":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="}));
        let l = d.listing.as_ref().unwrap();
        assert_eq!(l.thumbnail.as_ref().unwrap().size(), [1, 1]);
        assert!(thumbnail(&ctx, "bad").is_none());
        let cmd = l.request("drive-remove", &l.items[0]);
        assert_eq!(cmd, json!({"cmd":"drive-remove","value":"snap"}));
        d.sent(cmd);
        d.event(&ctx, json!({"action":"remove"}));
        assert!(d.listing.is_none());
    }

    #[test]
    fn stale_drive_stops_and_never_reveals_paths() {
        for (kind, stop) in [("mount", "drive-unmount"), ("share", "drive-stop")] {
            for mode in ["active", "pending", "wrong"] {
                let mut d = Drive::default();
                let mut cmd = remote(&format!("drive-{kind}"), &list());
                cmd["value"] = json!("secret");
                d.sent(cmd);
                if mode == "pending" {
                    d.validate(&[]);
                }
                let id = if mode == "wrong" { "unknown" } else { "phone" };
                d.event(
                    &Context::default(),
                    json!({"action":kind,"peer":id,"value":"secret"}),
                );
                if mode == "active" {
                    assert!(d.cleanup().next().is_none());
                    d.validate(&[json!({"id":"phone","trusted":true,"fp":"new"})]);
                }
                assert_eq!(d.cleanup().collect::<Vec<_>>(), [stop]);
                let state = d.share.as_ref().or(d.mount.as_ref()).unwrap();
                assert!(s(state, "value").is_empty());
                d.sent(json!({"cmd":stop}));
                assert!(d.cleanup().next().is_none());
                d.event(&Context::default(), json!({"action":&stop[6..]}));
                assert!(d.idle());
            }
        }
    }

    #[test]
    fn mounting_requires_request_and_expires_independently() {
        let mut d = Drive::default();
        let response = json!({"action":"mount","peer":"phone","value":"folder"});
        d.event(&Context::default(), response.clone());
        assert!(d.idle());
        d.sent(remote("drive-mount", &list()));
        d.event(&Context::default(), response);
        assert_eq!(d.mount.as_ref().unwrap()["value"], "folder");
        assert!(!d.idle());
        d.sent(list());
        d.sent(json!({"cmd":"drive-unmount"}));
        d.event(&Context::default(), json!({"action":"unmount"}));
        assert!(d.mount.is_none() && d.pending.is_some());
        d.event(
            &Context::default(),
            json!({"action":"unmount","value":"cleanup failed"}),
        );
        assert!(d.failed && d.mount.is_none() && d.pending.is_some());
    }

    #[test]
    fn sharing_expires_independently_of_reads() {
        let mut d = Drive::default();
        d.sent(json!({"cmd":"drive-share","id":"phone","fp":"pin","value":"folder"}));
        d.sent(json!({"cmd":"drive-stop"}));
        d.event(&Context::default(), json!({"action":"cancel"}));
        assert!(d.idle());
        d.sent(json!({"cmd":"drive-share","id":"phone","fp":"pin","value":"folder"}));
        d.event(
            &Context::default(),
            json!({"action":"share","peer":"phone"}),
        );
        assert!(!d.idle());
        d.sent(list());
        d.event(&Context::default(), json!({"action":"stop"}));
        assert!(d.share.is_none() && !d.idle());
        d.sent(json!({"cmd":"drive-cancel"}));
        d.event(&Context::default(), json!({"action":"cancel"}));
        assert!(d.idle());
    }

    #[test]
    fn rendering_filtered_list_sends_nothing() {
        let ctx = Context::default();
        setup(&ctx);
        let mut l = Listing {
            source: list(),
            items: vec![json!({"name":"файл.txt","id":"abc"}); 1000],
            ..Default::default()
        };
        for filter in ["", "ФАЙЛ", "missing"] {
            l.filter = filter.into();
            let _ = ctx.run(Default::default(), |ctx| {
                CentralPanel::default().show(ctx, |ui| {
                    ui.set_width(420.);
                    assert!(l.show(ui, true).is_none());
                });
            });
        }
    }
}
