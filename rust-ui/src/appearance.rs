//! Window preferences stay on this PC. Never send them through the transfer host.
use crate::{material, style};
use eframe::egui::{self, vec2, Color32, RichText, Stroke, ThemePreference, Ui};

const SWATCHES: [(&str, u32); 8] = [
    ("Синий", 0x0067c0),
    ("Индиго", 0x5154cb),
    ("Фиолетовый", 0x8b39bd),
    ("Розовый", 0xc22779),
    ("Красный", 0xc43e31),
    ("Янтарный", 0xeb8b05),
    ("Зелёный", 0x278141),
    ("Бирюзовый", 0x00796b),
];

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
struct Choice {
    theme: ThemePreference,
    custom: bool,
    rgb: [u8; 3],
}

fn rgb(n: u32) -> [u8; 3] {
    let [_, r, g, b] = n.to_be_bytes();
    [r, g, b]
}

impl Choice {
    // One registry update persists the last custom color even in system mode.
    fn decode(n: u32) -> Self {
        let [flags, ..] = n.to_be_bytes();
        if !(8..=13).contains(&flags) {
            return Self {
                theme: ThemePreference::System,
                custom: false,
                rgb: rgb(SWATCHES[0].1),
            };
        }
        Self {
            theme: match (flags >> 1) & 3 {
                1 => ThemePreference::Light,
                2 => ThemePreference::Dark,
                _ => ThemePreference::System,
            },
            custom: flags & 1 != 0,
            rgb: rgb(n),
        }
    }
    fn encode(self) -> u32 {
        let theme = match self.theme {
            ThemePreference::System => 0,
            ThemePreference::Light => 2,
            ThemePreference::Dark => 4,
        };
        let [r, g, b] = self.rgb;
        u32::from_be_bytes([8 | theme | self.custom as u8, r, g, b])
    }
    fn apply(self, ctx: &egui::Context) {
        ctx.set_theme(self.theme);
        style::apply_colors(
            ctx,
            self.custom
                .then_some(Color32::from_rgb(self.rgb[0], self.rgb[1], self.rgb[2])),
        );
        ctx.request_repaint();
    }
}

pub struct Appearance {
    choice: Choice,
    hex: String,
    saved: bool,
    dragging_color: bool,
}

fn hex(rgb: [u8; 3]) -> String {
    format!("#{:02X}{:02X}{:02X}", rgb[0], rgb[1], rgb[2])
}

fn parse_hex(value: &str) -> Option<[u8; 3]> {
    let value = value.trim();
    let value = value.strip_prefix('#').unwrap_or(value);
    if value.len() != 6 || !value.bytes().all(|b| b.is_ascii_hexdigit()) {
        return None;
    }
    u32::from_str_radix(value, 16).ok().map(rgb)
}

impl Appearance {
    pub fn new(ctx: &egui::Context) -> Self {
        let choice = Choice::decode(material::read_colors());
        choice.apply(ctx);
        Self {
            choice,
            hex: hex(choice.rgb),
            saved: true,
            dragging_color: false,
        }
    }
    pub fn refresh(&self, ctx: &egui::Context) {
        if !self.choice.custom {
            self.choice.apply(ctx);
        }
    }

    pub fn settings(&mut self, ui: &mut Ui) {
        self.controls(ui, material::save_colors);
    }
    fn controls(&mut self, ui: &mut Ui, store: impl FnOnce(u32) -> bool) {
        let previous = self.choice;
        let p = style::palette(ui.ctx());
        style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal_wrapped(|ui| {
                style::section(ui, "\u{e793}", "Тема окна");
                ui.add_space(29.);
                for (choice, label) in [
                    (ThemePreference::System, "Как в Windows"),
                    (ThemePreference::Light, "Светлая"),
                    (ThemePreference::Dark, "Тёмная"),
                ] {
                    if style::option(ui, label, self.choice.theme == choice).clicked() {
                        self.choice.theme = choice;
                    }
                }
            });
            ui.separator();
            ui.horizontal_wrapped(|ui| {
                style::section(ui, "\u{e790}", "Цвет акцента");
                ui.add_space(6.);
                if style::option(ui, "Системный", !self.choice.custom).clicked() {
                    self.choice.custom = false;
                }
                if style::option(ui, "Свой цвет", self.choice.custom).clicked() {
                    self.choice.custom = true;
                }
            });
            ui.horizontal_wrapped(|ui| {
                for (name, value) in SWATCHES {
                    let swatch = rgb(value);
                    let selected = self.choice.custom && swatch == self.choice.rgb;
                    let (rect, r) = ui.allocate_exact_size(vec2(32., 32.), egui::Sense::click());
                    r.widget_info(|| {
                        egui::WidgetInfo::selected(
                            egui::WidgetType::RadioButton,
                            true,
                            selected,
                            name,
                        )
                    });
                    let fill = Color32::from_rgb(swatch[0], swatch[1], swatch[2]);
                    ui.painter().rect_filled(rect.shrink(2.), 5, fill);
                    if selected || r.hovered() || r.has_focus() {
                        ui.painter().rect_stroke(
                            rect,
                            6,
                            Stroke::new(
                                if selected || r.has_focus() {
                                    2_f32
                                } else {
                                    1_f32
                                },
                                p.text,
                            ),
                            egui::StrokeKind::Inside,
                        );
                    }
                    if selected {
                        let c = rect.center();
                        ui.painter().add(egui::Shape::line(
                            vec![c + vec2(-6., 0.), c + vec2(-2., 4.), c + vec2(6., -5.)],
                            Stroke::new(2_f32, style::on_color(fill)),
                        ));
                    }
                    if r.on_hover_text(name).clicked() {
                        self.choice.custom = true;
                        self.choice.rgb = swatch;
                        self.hex = hex(swatch);
                    }
                }
                ui.separator();
                if ui
                    .color_edit_button_srgb(&mut self.choice.rgb)
                    .on_hover_text("Выбрать другой цвет")
                    .changed()
                {
                    self.choice.custom = true;
                    self.dragging_color = ui.input(|i| i.pointer.any_down());
                }
                let edit = ui.add(
                    egui::TextEdit::singleline(&mut self.hex)
                        .desired_width(80.)
                        .margin(egui::Margin::symmetric(8, 6))
                        .font(egui::TextStyle::Monospace)
                        .char_limit(7),
                );
                let parsed = parse_hex(&self.hex);
                if edit.changed() {
                    if let Some(new) = parsed {
                        self.choice.custom = true;
                        self.choice.rgb = new;
                    }
                }
                if parsed.is_none() {
                    ui.colored_label(p.danger, "Формат #RRGGBB");
                }
            });
            ui.label(
                RichText::new("Оттенок подстраивается под тему, чтобы текст оставался читаемым.")
                    .small()
                    .color(p.muted),
            );
            if !self.saved {
                ui.colored_label(p.danger, "Не удалось сохранить тему и цвет.");
            }
        });
        if self.choice != previous {
            if self.choice.rgb != previous.rgb && parse_hex(&self.hex) != Some(self.choice.rgb) {
                self.hex = hex(self.choice.rgb);
            }
            self.choice.apply(ui.ctx());
        }
        // Preview the picker while dragging. Commit once on release.
        let released = self.dragging_color && !ui.input(|i| i.pointer.any_down());
        if released {
            self.dragging_color = false;
        }
        if released || (!self.dragging_color && self.choice != previous) {
            self.saved = store(self.choice.encode());
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn clicking_a_swatch_applies_and_persists_both_palettes() {
        use egui::{pos2, Event, Modifiers, PointerButton};
        let ctx = egui::Context::default();
        style::setup(&ctx);
        let mut a = Appearance {
            choice: Choice::decode(0),
            saved: true,
            hex: hex(rgb(SWATCHES[0].1)),
            dragging_color: false,
        };
        let mut writes = vec![];
        let mut render = |events| {
            let _ = ctx.run(
                egui::RawInput {
                    screen_rect: Some(egui::Rect::from_min_size(
                        egui::Pos2::ZERO,
                        vec2(620., 510.),
                    )),
                    events,
                    ..Default::default()
                },
                |ctx| {
                    egui::CentralPanel::default()
                        .frame(egui::Frame::NONE)
                        .show(ctx, |ui| {
                            a.controls(ui, |value| {
                                writes.push(value);
                                true
                            });
                            assert!(ui.min_rect().width() <= 621.);
                        });
                },
            );
        };
        let point = pos2(112., 128.);
        render(vec![]);
        for pressed in [true, false] {
            render(vec![
                Event::PointerMoved(point),
                Event::PointerButton {
                    pos: point,
                    button: PointerButton::Primary,
                    pressed,
                    modifiers: Modifiers::NONE,
                },
            ]);
        }
        assert_eq!(writes.len(), 1);
        assert!(a.choice.custom);
        assert_eq!(a.choice.rgb, rgb(SWATCHES[2].1));
        assert_eq!(Choice::decode(writes[0]), a.choice);
        let old = style::palette(&ctx).accent;
        a.refresh(&ctx);
        assert_eq!(style::palette(&ctx).accent, old);
        ctx.set_theme(ThemePreference::Light);
        let light = style::palette(&ctx).accent;
        ctx.set_theme(ThemePreference::Dark);
        assert_ne!(style::palette(&ctx).accent, light);
    }
    #[test]
    fn color_registry_roundtrip() {
        for theme in [
            ThemePreference::System,
            ThemePreference::Light,
            ThemePreference::Dark,
        ] {
            for custom in [true, false] {
                for rgb in [[0; 3], [255; 3], [1, 128, 255]] {
                    let c = Choice { theme, custom, rgb };
                    assert_eq!(Choice::decode(c.encode()), c);
                }
            }
        }
        assert_eq!(Choice::decode(u32::MAX), Choice::decode(0));
    }
    #[test]
    fn color_input_validates_exactly_six_digits() {
        assert_eq!(parse_hex("#3f00Dd"), Some([63, 0, 221]));
        assert_eq!(parse_hex("abcdef"), Some([171, 205, 239]));
        for value in [
            "#", "000", "0000000", "00FFFFGG", "ff\n000", "+00123", "00Ж",
        ] {
            assert!(parse_hex(value).is_none());
        }
    }
}
