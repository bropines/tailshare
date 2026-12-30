//! Pairing and network forms. Only backend events establish a session or trust.
use crate::locale::{local_format, tr};
use crate::style;
use base64::{engine::general_purpose::STANDARD, Engine};
use eframe::egui::{self, RichText, TextEdit, Ui};
use serde_json::{json, Value};
use std::net::Ipv4Addr;

#[derive(Default, Copy, Clone, PartialEq)]
struct Cache {
    ram: u64,
    disk: u64,
    prefetch: bool,
}

#[derive(Default)]
pub struct Setup {
    local: String,
    fingerprint: String,
    qr: Option<egui::TextureHandle>,
    ip: String,
    ips: Vec<String>,
    automatic: Vec<String>,
    peers: Vec<Value>,
    id: String,
    fp: String,
    limits: [String; 3],
    saved: [u64; 3],
    eco: bool,
    saved_eco: bool,
    compression: bool,
    saved_compression: bool,
    quic_available: bool,
    quic: bool,
    prehash: bool,
    saved_transport: (bool, bool),
    cache: Cache,
    saved_cache: Cache,
}

pub(super) fn qr_texture(ctx: &egui::Context, encoded: &str) -> Option<egui::TextureHandle> {
    // Only the backend's own fixed-size PNG goes through the renderer.
    if encoded.len() > 256 * 1024 {
        return None;
    }
    let bytes = STANDARD.decode(encoded).ok()?;
    let reader =
        image::ImageReader::with_format(std::io::Cursor::new(&bytes), image::ImageFormat::Png);
    if reader.into_dimensions().ok()? != (320, 320) {
        return None;
    }
    let rgba = image::load_from_memory_with_format(&bytes, image::ImageFormat::Png)
        .ok()?
        .into_rgba8();
    Some(ctx.load_texture(
        "pairing",
        egui::ColorImage::from_rgba_unmultiplied([320, 320], &rgba),
        egui::TextureOptions::NEAREST,
    ))
}

fn private(ip: &str) -> bool {
    ip.parse::<Ipv4Addr>().is_ok_and(|addr| addr.is_private())
}

fn unit(bytes: u64, default: u64) -> u64 {
    // Preserve exact limits set by another client, even fractional MiB/KiB.
    if bytes.is_multiple_of(default) {
        default
    } else {
        1
    }
}

impl Setup {
    pub fn update(&mut self, ctx: &egui::Context, event: &Value) {
        let field = |key: &str| event[key].as_str().unwrap_or_default();
        match field("type") {
            "interfaces" => {
                self.automatic = event["auto"]
                    .as_array()
                    .into_iter()
                    .flatten()
                    .filter_map(Value::as_str)
                    .filter(|ip| private(ip))
                    .map(str::to_owned)
                    .collect();
                self.ips = event["ips"]
                    .as_array()
                    .into_iter()
                    .flatten()
                    .filter_map(Value::as_str)
                    .filter(|ip| private(ip))
                    .map(str::to_owned)
                    .collect()
            }
            "auto-state" if self.ip.starts_with("auto:") => {
                self.ip = format!("auto:{}", field("ip"));
            }
            "disconnected" | "ready" => {
                *self = Self {
                    automatic: std::mem::take(&mut self.automatic),
                    ips: std::mem::take(&mut self.ips),
                    ..Self::default()
                };
                if field("type") == "disconnected" {
                    return;
                }
                self.local = field("self").into();
                self.fingerprint = field("fp").into();
                self.ip = field("ip").into();
                self.qr = qr_texture(ctx, field("qr"));
                self.eco = event["eco"] == true;
                self.saved_eco = self.eco;
                self.compression = event["compression"] == true;
                self.saved_compression = self.compression;
                self.quic_available = self.tailscale() && event["quicAvailable"] != false;
                self.quic = self.quic_available && event["quic"] == true;
                self.prehash = event["prehash"] == true;
                self.saved_transport = (self.quic, self.prehash);
                self.cache = Cache {
                    ram: event["ram"].as_u64().unwrap_or_default(),
                    disk: event["disk"].as_u64().unwrap_or_default(),
                    prefetch: event["prefetch"] == true,
                };
                self.saved_cache = self.cache;
                self.saved =
                    ["quota", "rate", "streams"].map(|k| event[k].as_u64().unwrap_or_default());
                let units = self.units();
                self.limits = std::array::from_fn(|i| (self.saved[i] / units[i]).to_string());
            }
            "peers" if !self.local.is_empty() => {
                self.peers = event["peers"]
                    .as_array()
                    .into_iter()
                    .flatten()
                    .filter(|p| p["trusted"] == true)
                    .cloned()
                    .collect();
            }
            "pair" if !self.local.is_empty() => {
                self.id = field("id").into();
                self.fp = field("fp").into();
            }
            _ => {}
        }
    }

    fn pin(&self) -> Result<Value, &'static str> {
        let id = self.id.trim();
        let fp = self.fp.trim().to_ascii_lowercase();
        if self.local.is_empty() {
            return Err(tr("Подключитесь к сети.", "Connect to a network."));
        }
        if self.ip.is_empty() || self.ip.starts_with("auto:") {
            if id.is_empty()
                || id.len() > 128
                || !id
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-'))
            {
                return Err(tr(
                    "Укажите ID узла Tailscale.",
                    "Enter the Tailscale node ID.",
                ));
            }
        } else if !id.strip_prefix("lan:").is_some_and(private) {
            return Err(tr(
                "Укажите ID вида lan:192.168.1.5.",
                "Enter an ID such as lan:192.168.1.5.",
            ));
        }
        if fp.len() != 64 || !fp.bytes().all(|b| b.is_ascii_hexdigit()) {
            return Err(tr(
                "Нужны все 64 шестнадцатеричных символа отпечатка.",
                "Enter all 64 hexadecimal digits of the fingerprint.",
            ));
        }
        if id == self.local || fp == self.fingerprint {
            return Err(tr("Это ваше устройство.", "This is your own device."));
        }
        for p in &self.peers {
            if p["id"] == id && p["fp"] == fp {
                return Err(tr(
                    "Устройство уже добавлено.",
                    "This device has already been added.",
                ));
            }
            if p["id"] == id || p["fp"] == fp {
                return Err(tr(
                    "ID или отпечаток уже связан с другим устройством. Проверьте оба значения.",
                    "The ID or fingerprint is already linked to another device. Check both values.",
                ));
            }
        }
        Ok(json!({"cmd":"pin","id":id,"fp":fp}))
    }

    pub fn pairing(&mut self, ui: &mut Ui) -> Option<Value> {
        if self.local.is_empty() {
            ui.label(tr(
                "Для сопряжения подключитесь к Tailscale или локальной сети в разделе «Настройки».",
                "To pair devices, connect to Tailscale or a local network in Settings.",
            ));
            return None;
        }
        let mut cmd = None;
        style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal_top(|ui| {
                if let Some(texture) = &self.qr {
                    ui.image((texture.id(), egui::Vec2::splat(192.)));
                }
                ui.vertical(|ui| {
                    ui.horizontal(|ui| {
                        style::section(ui, "\u{e770}", tr("Это устройство", "This device"))
                    });
                    ui.label(tr(
                        "Отсканируйте QR-код на втором устройстве.",
                        "Scan this QR code on the other device.",
                    ));
                    ui.horizontal(|ui| {
                        if ui.button(tr("Копировать ID", "Copy ID")).clicked() {
                            ui.ctx().copy_text(self.local.clone());
                        }
                        if ui
                            .button(tr("Копировать SHA-256", "Copy SHA-256"))
                            .clicked()
                        {
                            ui.ctx().copy_text(self.fingerprint.clone());
                        }
                    });
                    ui.add(egui::Label::new(RichText::new(&self.local).monospace()).wrap());
                    ui.add(
                        egui::Label::new(
                            RichText::new(&self.fingerprint)
                                .monospace()
                                .color(style::palette(ui.ctx()).accent),
                        )
                        .wrap(),
                    );
                });
            });
        });
        style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal(|ui| {
                style::section(ui, "\u{e710}", tr("Добавить устройство", "Add device"));
                #[cfg(windows)]
                if ui
                    .button(tr("Открыть QR из файла", "Open QR code from file"))
                    .clicked()
                {
                    crate::picker::open(
                        ui.ctx(),
                        || {
                            rfd::FileDialog::new()
                                .add_filter(tr("QR-код", "QR code"), &["png", "jpg", "jpeg"])
                                .pick_file()
                        },
                        |app, path| {
                            app.setup.id.clear();
                            app.setup.fp.clear();
                            if let Some(path) = path.to_str() {
                                app.configure(json!({"cmd":"decode-image","value":path}));
                            }
                        },
                    );
                }
            });
            ui.colored_label(
                style::palette(ui.ctx()).muted,
                tr(
                    "Сверьте ID и отпечаток. Добавьте устройства друг у друга.",
                    "Verify the ID and fingerprint. Add each device on the other one.",
                ),
            );
            let hint = if self.ip.is_empty() || self.ip.starts_with("auto:") {
                tr("ID узла Tailscale", "Tailscale node ID")
            } else {
                tr(
                    "ID устройства, например lan:192.168.1.5",
                    "Device ID, for example lan:192.168.1.5",
                )
            };
            ui.add(
                TextEdit::singleline(&mut self.id)
                    .margin(egui::Margin::symmetric(10, 7))
                    .hint_text(hint)
                    .desired_width(f32::INFINITY),
            );
            ui.add(
                TextEdit::singleline(&mut self.fp)
                    .margin(egui::Margin::symmetric(10, 7))
                    .font(egui::TextStyle::Monospace)
                    .hint_text(tr("Отпечаток SHA-256", "SHA-256 fingerprint"))
                    .desired_width(f32::INFINITY),
            );
            let pin = self.pin();
            ui.horizontal(|ui| {
                if ui
                    .add_enabled_ui(pin.is_ok(), |ui| style::primary(ui, tr("Добавить", "Add")))
                    .inner
                    .clicked()
                {
                    cmd = pin.as_ref().ok().cloned();
                }
                if let Err(message) = pin {
                    if !self.fp.is_empty() || !self.id.is_empty() {
                        ui.add(egui::Label::new(message).wrap());
                    }
                }
            });
        });
        style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal(|ui| {
                style::section(
                    ui,
                    "\u{e72e}",
                    tr(
                        "Доверенные устройства в этой сети",
                        "Trusted devices on this network",
                    ),
                );
                if ui.button(tr("Обновить", "Refresh")).clicked() {
                    cmd = Some(json!({"cmd":"peers"}));
                }
            });
            if self.peers.is_empty() {
                ui.colored_label(
                    style::palette(ui.ctx()).muted,
                    tr(
                        "Нет доверенных устройств в списке.",
                        "No trusted devices yet.",
                    ),
                );
            }
            for p in &self.peers {
                let Some(id) = p["id"].as_str() else { continue };
                let name = p["name"].as_str().unwrap_or(id);
                ui.separator();
                ui.push_id(id, |ui| {
                    ui.horizontal(|ui| {
                        style::device(ui, name, p["online"] == true);
                        ui.vertical(|ui| {
                            ui.set_width(ui.available_width() - 140.);
                            ui.add(egui::Label::new(name).truncate());
                            ui.add(egui::Label::new(RichText::new(id).monospace()).wrap());
                        });
                        if ui
                            .button(
                                RichText::new(tr("Отозвать", "Revoke"))
                                    .color(style::palette(ui.ctx()).danger),
                            )
                            .clicked()
                        {
                            cmd = Some(json!({"cmd":"unpin","id":id}));
                        }
                    });
                    ui.monospace(p["fp"].as_str().unwrap_or_default());
                });
            }
        });
        cmd
    }

    fn units(&self) -> [u64; 3] {
        [
            unit(self.saved[0], 1 << 20),
            unit(self.saved[1], 1 << 10),
            1,
        ]
    }

    fn tailscale(&self) -> bool {
        self.ip.is_empty() || self.ip.starts_with("auto:")
    }

    fn settings(&self) -> Option<Value> {
        let units = self.units();
        let parse = |i: usize| {
            self.limits[i]
                .trim()
                .parse::<u64>()
                .ok()?
                .checked_mul(units[i])
        };
        let (quota, rate, streams) = (parse(0)?, parse(1)?, parse(2)?);
        if self.local.is_empty()
            || !(1 << 20..=8 << 40).contains(&quota)
            || (rate != 0 && !(64 << 10..=1 << 40).contains(&rate))
            || streams > 32
        {
            return None;
        }
        let mut settings = json!({"cmd":"settings","quota":quota,"rate":rate,"streams":streams,"eco":self.eco,"compression":self.compression,"quic":self.quic && self.tailscale(),"prehash":self.prehash, "ram": self.cache.ram, "disk": self.cache.disk, "prefetch": self.cache.prefetch});
        if !self.quic_available {
            settings.as_object_mut()?.remove("quic");
        }
        Some(settings)
    }

    pub fn disk_enabled(&self) -> bool {
        self.saved_cache.disk > 0
    }

    pub fn network(&mut self, ui: &mut Ui, drive: bool) -> Option<Value> {
        let mut cmd = None;
        let connected = !self.local.is_empty();
        style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal(|ui| {
                style::section(ui, "\u{e839}", tr("Подключение", "Connection"));
                if ui
                    .button(tr("Обновить адреса", "Refresh addresses"))
                    .clicked()
                {
                    cmd = Some(json!({"cmd":"interfaces"}));
                }
            });
            let auto_label = local_format!(
                "Авто · Tailscale + LAN · {}",
                "Auto · Tailscale + LAN · {}",
                self.ip.trim_start_matches("auto:")
            );
            let current = if !connected {
                tr("Нет подключения", "Not connected")
            } else if self.ip == "auto:" {
                tr("Авто · Tailscale · LAN недоступна", "Auto · Tailscale · LAN unavailable")
            } else if self.ip.starts_with("auto:") {
                &auto_label
            } else if self.ip.is_empty() {
                "Tailscale"
            } else {
                &self.ip
            };
            ui.colored_label(
                style::palette(ui.ctx()).accent,
                local_format!("Сейчас · {current}", "Current · {current}"),
            );
            ui.label(tr(
                "Авто предпочитает LAN для сопряжённых устройств и сохраняет Tailscale. Выбирайте только доверенную сеть.",
                "Auto prefers LAN for paired devices and keeps Tailscale available. Choose only a trusted network.",
            ));
            ui.horizontal_wrapped(|ui| {
                for ip in &self.automatic {
                    let addr = format!("auto:{ip}");
                    let label = local_format!("Авто · {ip}", "Auto · {ip}");
                    if style::option(ui, &label, self.ip == addr).clicked() {
                        cmd = Some(json!({"cmd":"connect","ip":addr}));
                    }
                }
                if style::option(ui, "Tailscale", connected && self.ip.is_empty()).clicked() {
                    cmd = Some(json!({"cmd":"connect","ip":""}));
                }
                for ip in &self.ips {
                    if style::option(ui, &format!("LAN · {ip}"), self.ip == *ip).clicked() {
                        cmd = Some(json!({"cmd":"connect","ip":ip}));
                    }
                }
            });
            if self.ips.is_empty() {
                ui.colored_label(
                    style::palette(ui.ctx()).muted,
                    tr(
                        "Нет локальных адресов. Обновите список после подключения.",
                        "No local addresses. Refresh the list after connecting.",
                    ),
                );
            }
            ui.colored_label(
                style::palette(ui.ctx()).muted,
                tr(
                    "Смена сети или лимитов прервёт текущие передачи.",
                    "Changing networks or limits interrupts active transfers.",
                ),
            );
        });
        if connected {
            style::card(ui).show(ui, |ui| {
                ui.set_width(ui.available_width());
                ui.horizontal(|ui| style::section(ui, "\u{e9d9}", tr("Лимиты передачи","Transfer limits")));
                let units = self.units();
                let labels = [
                    if units[0] == 1 {
                        tr("Квота, байт","Quota, bytes")
                    } else {
                        tr("Квота, МиБ","Quota, MiB")
                    },
                    if units[1] == 1 {
                        tr("Скорость, байт/с","Speed, bytes/s")
                    } else {
                        tr("Скорость, КиБ/с","Speed, KiB/s")
                    },
                    tr("Потоки","Streams"),
                ];
                egui::Grid::new("limits")
                    .spacing([18., 10.])
                    .show(ui, |ui| {
                        for (i, hint) in [
                            tr("От 1 МиБ до 8 ТиБ","1 MiB to 8 TiB"),
                            tr("0 без ограничений","0 for unlimited"),
                            tr("0 автоматически, до 32","0 for automatic, up to 32"),
                        ]
                        .iter()
                        .enumerate()
                        {
                            ui.label(labels[i]);
                            ui.add_sized([168., 32.], TextEdit::singleline(&mut self.limits[i]).id(egui::Id::new(("limit",i))).desired_width(150.).margin(egui::Margin::symmetric(8, 6)));
                            ui.colored_label(style::palette(ui.ctx()).muted, *hint);
                            ui.end_row();
                        }
                    });
                ui.add_enabled_ui(!self.eco,|ui|{ui.checkbox(&mut self.compression,tr("Сжатие блоков на обоих устройствах","Block compression (enable on both devices)"));});
                if self.quic_available {
                    ui.checkbox(&mut self.quic, tr("QUIC для Tailscale", "QUIC for Tailscale"));
                }
                ui.checkbox(&mut self.prehash, tr("Вычислять SHA-256 до отправки файла", "Calculate SHA-256 before sending a file"));
                ui.checkbox(&mut self.eco, tr("Энергосбережение", "Eco mode"));
                ui.colored_label(style::palette(ui.ctx()).muted, tr(
                    "До двух потоков, без дополнительного сжатия.",
                    "Up to two streams, with optional compression disabled.",
                ));
                if drive {
                    ui.separator();
                    ui.horizontal(|ui| style::section(ui, "\u{e8b7}", tr("Кеш Drive", "Drive cache")));
                    ui.horizontal_wrapped(|ui| {
                        ui.label(tr("ОЗУ, МиБ", "RAM, MiB"));
                        ui.add(egui::DragValue::new(&mut self.cache.ram).range(0..=512));
                        ui.label(tr("Диск, МиБ", "Disk, MiB"));
                        ui.add(egui::DragValue::new(&mut self.cache.disk).range(0..=65536));
                    });
                    ui.checkbox(&mut self.cache.prefetch, tr("Читать блоки заранее", "Prefetch blocks"));
                    ui.colored_label(style::palette(ui.ctx()).muted, tr(
                        "0 отключает кеш. Для закрепления нужен дисковый кеш.",
                        "0 disables caching. Pinning requires a disk cache.",
                    ));
                } else {
                    self.cache = self.saved_cache;
                }
                let settings = self.settings();
                if settings.is_none() {
                    ui.colored_label(
                        style::palette(ui.ctx()).danger,
                        tr("Проверьте целые числа и диапазоны. Скорость от 64 КиБ/с до 1 ТиБ/с или 0.","Check integer values and ranges. Speed must be 64 KiB/s to 1 TiB/s, or 0."),
                    );
                }
                let [quota, rate, streams] = self.saved;
                let changed = settings.as_ref().is_some_and(|s| {
                    s["quota"] != quota || s["rate"] != rate || s["streams"] != streams || self.eco != self.saved_eco || self.compression != self.saved_compression || self.cache != self.saved_cache || self.saved_transport != (self.quic, self.prehash)
                });
                if ui
                    .add_enabled_ui(changed, |ui| style::primary(ui, tr("Сохранить лимиты","Save limits")))
                    .inner
                    .clicked()
                {
                    cmd = settings;
                }
            });
        }
        cmd
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    fn ready(ctx: &egui::Context) -> Setup {
        let mut form = Setup::default();
        form.update(ctx,&json!({"type":"ready","self":"self","ip":"","fp":"1".repeat(64),"quota":8388609,"rate":65537,"streams":12}));
        form
    }

    #[test]
    fn pairing_requires_distinct_id_and_complete_unique_key() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        form.update(
            &ctx,
            &json!({"type":"pair","id":"other","fp":"A".repeat(64)}),
        );
        assert_eq!(
            form.pin().unwrap(),
            json!({"cmd":"pin","id":"other","fp":"a".repeat(64)})
        );
        assert!(form.peers.is_empty());
        form.id = "self".into();
        assert!(form.pin().is_err());
        form.id = "other".into();
        form.fp = form.fingerprint.clone();
        assert!(form.pin().is_err());
        form.fp = "a".repeat(63);
        assert!(form.pin().is_err());
        form.update(&ctx,&json!({"type":"peers","peers":[{"id":"other","trusted":true,"fp":"b".repeat(64)},{"id":"untrusted","trusted":false}]}));
        assert_eq!(form.peers.len(), 1);
        form.fp.push('a');
        assert!(form.pin().is_err());
        form.id = "another".into();
        form.fp = "b".repeat(64);
        assert!(form.pin().is_err());
    }

    #[test]
    fn reconnect_clears_session_and_revalidates_lan() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        form.update(
            &ctx,
            &json!({"type":"interfaces","ips":["10.1.2.3","100.64.1.1","127.0.0.1"]}),
        );
        form.update(&ctx, &json!({"type":"disconnected"}));
        form.update(
            &ctx,
            &json!({"type":"pair","id":"stale","fp":"a".repeat(64)}),
        );
        assert!(form.id.is_empty() && form.settings().is_none());
        assert_eq!(form.ips, ["10.1.2.3"]);
        form.update(
            &ctx,
            &json!({"type":"ready","self":"lan:10.1.2.3","ip":"10.1.2.3","fp":"1".repeat(64)}),
        );
        form.fp = "a".repeat(64);
        for id in ["peer", "lan:10.1.2.3", "lan:127.0.0.1", "lan:11.0.0.1"] {
            form.id = id.into();
            assert!(form.pin().is_err());
        }
        form.id = "lan:10.1.2.4".into();
        assert!(form.pin().is_ok());
    }

    #[test]
    fn auto_keeps_tailnet_pairing_during_lan_loss() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        form.update(
            &ctx,
            &json!({"type":"interfaces","auto":["192.168.10.1","127.0.0.1"]}),
        );
        form.update(
            &ctx,
            &json!({"type":"ready","self":"self","ip":"auto:","fp":"1".repeat(64)}),
        );
        assert_eq!(form.automatic, ["192.168.10.1"]);
        form.id = "phone".into();
        form.fp = "a".repeat(64);
        for ip in ["192.168.10.1", "", "192.168.10.2"] {
            form.update(&ctx, &json!({"type":"auto-state","ip":ip}));
            assert_eq!(form.ip, format!("auto:{ip}"));
            assert!(form.pin().is_ok());
        }
    }

    #[test]
    fn eco_roundtrip() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        assert!(!form.eco && !form.saved_eco);
        form.eco = true;
        let mut updated = form.settings().unwrap();
        assert_eq!(updated["eco"], true);
        updated["type"] = json!("ready");
        updated["self"] = json!("self");
        form.update(&ctx, &updated);
        assert!(form.eco && form.saved_eco);
        form.eco = false;
        assert_eq!(form.settings().unwrap()["eco"], false);
    }

    #[test]
    fn transport_options_are_profile_specific() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        for (ip, eligible) in [
            ("", true),
            ("auto:192.168.1.1", true),
            ("192.168.1.1", false),
        ] {
            form.update(&ctx,&json!({"type":"ready","self":"this","quota":8388608,"ip":ip,"quic":true,"prehash":true}));
            assert_eq!(form.quic_available, eligible);
            assert_eq!(
                form.settings().unwrap()["quic"].as_bool(),
                eligible.then_some(true)
            );
            assert_eq!(form.settings().unwrap()["prehash"], true);
        }
    }

    #[test]
    fn quic_capability_is_optional() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        for available in [false, true] {
            form.update(&ctx,&json!({"type":"ready","self":"this","quota":8388608,"ip":"","quic":true,"quicAvailable":available}));
            assert_eq!(form.quic_available, available);
            assert_eq!(
                form.settings().unwrap()["quic"].as_bool(),
                available.then_some(true)
            );
        }
    }

    #[test]
    fn drive_cache_defaults_and_roundtrip() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        assert!(!form.disk_enabled());
        form.cache = Cache {
            ram: 512,
            disk: 65536,
            prefetch: true,
        };
        assert!(!form.disk_enabled());
        let mut cmd = form.settings().unwrap();
        cmd["type"] = json!("ready");
        cmd["self"] = json!("this");
        form.update(&ctx, &cmd);
        assert!(form.disk_enabled());
        assert_eq!(form.settings().unwrap()["disk"], 65536);
        assert_eq!(form.settings().unwrap()["ram"], 512);
        assert_eq!(form.settings().unwrap()["prefetch"], true);
    }

    #[test]
    fn settings_bounds_and_roundtrip() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        assert_eq!(
            form.settings().unwrap(),
            json!({"cmd":"settings","quota":8388609,"rate":65537,"streams":12,"eco":false,"compression":false,"quic":false,"prehash":false,"ram":0,"disk":0,"prefetch":false})
        );
        form.update(
            &ctx,
            &json!({"type":"ready","self":"self","quota":8u64<<30,"rate":0}),
        );
        assert_eq!(form.limits, ["8192", "0", "0"]);
        form.limits = ["8388608", "1073741824", "32"].map(str::to_string);
        assert_eq!(
            form.settings().unwrap(),
            json!({"cmd":"settings","quota":8u64<<40,"rate":1u64<<40,"streams":32,"eco":false,"compression":false,"quic":false,"prehash":false,"ram":0,"disk":0,"prefetch":false})
        );
        for limits in [
            ["0", "0", "0"],
            ["1", "63", "1"],
            ["1", "64", "33"],
            ["1", "-1", "1"],
            ["18446744073709551615", "0", "0"],
        ] {
            form.limits = limits.map(str::to_string);
            assert!(form.settings().is_none());
        }
    }

    #[test]
    fn limit_fields_align_at_minimum_width() {
        let ctx = egui::Context::default();
        style::setup(&ctx);
        let mut form = ready(&ctx);
        for _ in 0..3 {
            let _ = ctx.run(egui::RawInput::default(), |ctx| {
                egui::CentralPanel::default().show(ctx, |ui| {
                    ui.set_width(620.);
                    form.network(ui, false);
                });
            });
        }
        let fields =
            [0usize, 1, 2].map(|i| ctx.read_response(egui::Id::new(("limit", i))).unwrap().rect);
        for rect in fields {
            assert!(rect.width() >= 145., "{rect:?}");
            assert_eq!(rect.x_range(), fields[0].x_range());
        }
    }

    #[test]
    fn passive_render_at_minimum_width() {
        let ctx = egui::Context::default();
        style::setup(&ctx);
        let mut form = ready(&ctx);
        let mut png = std::io::Cursor::new(Vec::new());
        image::GrayImage::new(320, 320)
            .write_to(&mut png, image::ImageFormat::Png)
            .unwrap();
        form.qr = Some(qr_texture(&ctx, &STANDARD.encode(png.into_inner())).unwrap());
        form.update(&ctx,&json!({"type":"peers","peers":[{"name":"Телефон","id":"a".repeat(128),"trusted":true,"fp":"2".repeat(64)}]}));
        for pairing in [true, false] {
            let _ = ctx.run(
                egui::RawInput {
                    screen_rect: Some(egui::Rect::from_min_size(
                        egui::Pos2::ZERO,
                        egui::vec2(636., 510.),
                    )),
                    ..Default::default()
                },
                |ctx| {
                    egui::CentralPanel::default().show(ctx, |ui| {
                        ui.set_width(620.);
                        let cmd = if pairing {
                            form.pairing(ui)
                        } else {
                            form.network(ui, false)
                        };
                        assert!(cmd.is_none());
                        assert!(ui.min_rect().width() <= 621., "{}", ui.min_rect().width());
                    });
                },
            );
        }
    }
}
