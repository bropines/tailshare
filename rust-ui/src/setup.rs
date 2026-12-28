//! Pairing and network forms. Only backend events establish a session or trust.
use crate::style;
use base64::{engine::general_purpose::STANDARD, Engine};
use eframe::egui::{self, RichText, TextEdit, Ui};
use serde_json::{json, Value};
use std::net::Ipv4Addr;

#[derive(Default)]
pub struct Setup {
    local: String,
    fingerprint: String,
    qr: Option<egui::TextureHandle>,
    ip: String,
    ips: Vec<String>,
    peers: Vec<Value>,
    id: String,
    fp: String,
    limits: [String; 3],
    saved: [u64; 3],
}

fn qr_texture(ctx: &egui::Context, encoded: &str) -> Option<egui::TextureHandle> {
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
                self.ips = event["ips"]
                    .as_array()
                    .into_iter()
                    .flatten()
                    .filter_map(Value::as_str)
                    .filter(|ip| private(ip))
                    .map(str::to_owned)
                    .collect()
            }
            "disconnected" | "ready" => {
                *self = Self {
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
            return Err("Подключитесь к сети.");
        }
        if self.ip.is_empty() {
            if id.is_empty()
                || id.len() > 128
                || !id
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'_' | b'-'))
            {
                return Err("Укажите ID узла Tailscale.");
            }
        } else if !id.strip_prefix("lan:").is_some_and(private) {
            return Err("Укажите ID вида lan:192.168.1.5.");
        }
        if fp.len() != 64 || !fp.bytes().all(|b| b.is_ascii_hexdigit()) {
            return Err("Нужны все 64 шестнадцатеричных символа отпечатка.");
        }
        if id == self.local || fp == self.fingerprint {
            return Err("Это ваше устройство.");
        }
        for p in &self.peers {
            if p["id"] == id && p["fp"] == fp {
                return Err("Устройство уже добавлено.");
            }
            if p["id"] == id || p["fp"] == fp {
                return Err(
                    "ID или отпечаток уже связан с другим устройством. Проверьте оба значения.",
                );
            }
        }
        Ok(json!({"cmd":"pin","id":id,"fp":fp}))
    }

    pub fn pairing(&mut self, ui: &mut Ui) -> Option<Value> {
        if self.local.is_empty() {
            ui.label(
                "Для сопряжения подключитесь к Tailscale или локальной сети в разделе «Настройки».",
            );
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
                    ui.horizontal(|ui| style::section(ui, "\u{e770}", "Это устройство"));
                    ui.label("Отсканируйте QR-код на втором устройстве.");
                    ui.horizontal(|ui| {
                        if ui.button("Копировать ID").clicked() {
                            ui.ctx().copy_text(self.local.clone());
                        }
                        if ui.button("Копировать SHA-256").clicked() {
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
                style::section(ui, "\u{e710}", "Добавить устройство");
                #[cfg(windows)]
                if ui.button("Открыть QR из файла").clicked() {
                    if let Some(path) = rfd::FileDialog::new()
                        .add_filter("QR-код", &["png", "jpg", "jpeg"])
                        .pick_file()
                    {
                        self.id.clear();
                        self.fp.clear();
                        if let Some(path) = path.to_str() {
                            cmd = Some(json!({"cmd":"decode-image","value":path}));
                        }
                    }
                }
            });
            ui.colored_label(
                style::palette(ui.ctx()).muted,
                "Сверьте ID и отпечаток. Добавьте устройства друг у друга.",
            );
            let hint = if self.ip.is_empty() {
                "ID узла Tailscale"
            } else {
                "ID устройства, например lan:192.168.1.5"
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
                    .hint_text("Отпечаток SHA-256")
                    .desired_width(f32::INFINITY),
            );
            let pin = self.pin();
            ui.horizontal(|ui| {
                if ui
                    .add_enabled_ui(pin.is_ok(), |ui| style::primary(ui, "Добавить"))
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
                style::section(ui, "\u{e72e}", "Доверенные устройства в этой сети");
                if ui.button("Обновить").clicked() {
                    cmd = Some(json!({"cmd":"peers"}));
                }
            });
            if self.peers.is_empty() {
                ui.colored_label(
                    style::palette(ui.ctx()).muted,
                    "Нет доверенных устройств в списке.",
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
                                RichText::new("Отозвать").color(style::palette(ui.ctx()).danger),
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
        Some(json!({"cmd":"settings","quota":quota,"rate":rate,"streams":streams}))
    }

    pub fn network(&mut self, ui: &mut Ui) -> Option<Value> {
        let mut cmd = None;
        let connected = !self.local.is_empty();
        style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal(|ui| {
                style::section(ui, "\u{e839}", "Подключение");
                if ui.button("Обновить адреса").clicked() {
                    cmd = Some(json!({"cmd":"interfaces"}));
                }
            });
            let current = if !connected {
                "Нет подключения"
            } else if self.ip.is_empty() {
                "Tailscale"
            } else {
                &self.ip
            };
            ui.colored_label(
                style::palette(ui.ctx()).accent,
                format!("Сейчас · {current}"),
            );
            ui.label("Включайте LAN только в доверенной сети.");
            ui.horizontal_wrapped(|ui| {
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
                    "Нет локальных адресов. Обновите список после подключения.",
                );
            }
            ui.colored_label(
                style::palette(ui.ctx()).muted,
                "Смена сети или лимитов прервёт текущие передачи.",
            );
        });
        if connected {
            style::card(ui).show(ui, |ui| {
                ui.set_width(ui.available_width());
                ui.horizontal(|ui| style::section(ui, "\u{e9d9}", "Лимиты передачи"));
                let units = self.units();
                let labels = [
                    if units[0] == 1 {
                        "Квота, байт"
                    } else {
                        "Квота, МиБ"
                    },
                    if units[1] == 1 {
                        "Скорость, байт/с"
                    } else {
                        "Скорость, КиБ/с"
                    },
                    "Потоки",
                ];
                egui::Grid::new("limits")
                    .spacing([18., 10.])
                    .show(ui, |ui| {
                        for (i, hint) in [
                            "От 1 МиБ до 8 ТиБ",
                            "0 без ограничений",
                            "0 автоматически, до 32",
                        ]
                        .iter()
                        .enumerate()
                        {
                            ui.label(labels[i]);
                            ui.add(TextEdit::singleline(&mut self.limits[i]).desired_width(138.));
                            ui.colored_label(style::palette(ui.ctx()).muted, *hint);
                            ui.end_row();
                        }
                    });
                let settings = self.settings();
                if settings.is_none() {
                    ui.colored_label(
                        style::palette(ui.ctx()).danger,
                        "Проверьте целые числа и диапазоны. Скорость от 64 КиБ/с до 1 ТиБ/с или 0.",
                    );
                }
                let [quota, rate, streams] = self.saved;
                let changed = settings.as_ref().is_some_and(|s| {
                    s["quota"] != quota || s["rate"] != rate || s["streams"] != streams
                });
                if ui
                    .add_enabled_ui(changed, |ui| style::primary(ui, "Сохранить лимиты"))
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
    fn settings_bounds_and_roundtrip() {
        let ctx = egui::Context::default();
        let mut form = ready(&ctx);
        assert_eq!(
            form.settings().unwrap(),
            json!({"cmd":"settings","quota":8388609,"rate":65537,"streams":12})
        );
        form.update(
            &ctx,
            &json!({"type":"ready","self":"self","quota":8u64<<30,"rate":0}),
        );
        assert_eq!(form.limits, ["8192", "0", "0"]);
        form.limits = ["8388608", "1073741824", "32"].map(str::to_string);
        assert_eq!(
            form.settings().unwrap(),
            json!({"cmd":"settings","quota":8u64<<40,"rate":1u64<<40,"streams":32})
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
                            form.network(ui)
                        };
                        assert!(cmd.is_none());
                        assert!(ui.min_rect().width() <= 621., "{}", ui.min_rect().width());
                    });
                },
            );
        }
    }
}
