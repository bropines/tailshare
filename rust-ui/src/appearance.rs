//! Window preferences stay on this PC. Never send them through the transfer host.
use crate::locale::tr;
use crate::{material, style};
use eframe::egui::{self, vec2, Color32, RichText, Stroke, ThemePreference, Ui};

fn swatches() -> [(&'static str, u32); 8] {
    [
        (tr("Синий", "Blue"), 0x0067c0),
        (tr("Индиго", "Indigo"), 0x5154cb),
        (tr("Фиолетовый", "Purple"), 0x8b39bd),
        (tr("Розовый", "Pink"), 0xc22779),
        (tr("Красный", "Red"), 0xc43e31),
        (tr("Янтарный", "Amber"), 0xeb8b05),
        (tr("Зелёный", "Green"), 0x278141),
        (tr("Бирюзовый", "Teal"), 0x00796b),
    ]
}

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
                rgb: rgb(swatches()[0].1),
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
    language: crate::locale::Language,
    language_saved: bool,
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
            language: crate::locale::Language::load(),
            language_saved: true,
            hex: hex(choice.rgb),
            saved: true,
            dragging_color: false,
        }
    }
    pub fn refresh(&self, ctx: &egui::Context) {
        self.language.activate();
        if !self.choice.custom {
            self.choice.apply(ctx);
        }
    }

    pub fn settings(&mut self, ui: &mut Ui) {
        self.controls(ui, material::save_colors);
        use crate::locale::Language;
        crate::style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal_wrapped(|ui| {
                style::section(ui, "\u{e774}", tr("Язык", "Language"));
                for (choice, label) in [
                    (Language::System, tr("Системный", "System")),
                    (Language::English, "English"),
                    (Language::Russian, "Русский"),
                ] {
                    if style::option(ui, label, self.language == choice).clicked() {
                        self.language = choice;
                        self.language_saved = self.language.commit();
                        ui.ctx().request_repaint();
                    }
                }
            });
            if !self.language_saved {
                ui.colored_label(
                    style::palette(ui.ctx()).danger,
                    tr(
                        "Не удалось сохранить язык.",
                        "Could not save your language preference.",
                    ),
                );
            }
        });
    }
    fn controls(&mut self, ui: &mut Ui, store: impl FnOnce(u32) -> bool) {
        let previous = self.choice;
        let p = style::palette(ui.ctx());
        style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal_wrapped(|ui| {
                style::section(ui, "\u{e793}", tr("Тема окна", "Theme"));
                ui.add_space(29.);
                for (choice, label) in [
                    (ThemePreference::System, tr("Как в Windows", "System")),
                    (ThemePreference::Light, tr("Светлая", "Light")),
                    (ThemePreference::Dark, tr("Тёмная", "Dark")),
                ] {
                    if style::option(ui, label, self.choice.theme == choice).clicked() {
                        self.choice.theme = choice;
                    }
                }
            });
            ui.separator();
            ui.horizontal_wrapped(|ui| {
                style::section(ui, "\u{e790}", tr("Цвет акцента", "Accent color"));
                ui.add_space(6.);
                if style::option(ui, tr("Системный", "System"), !self.choice.custom).clicked()
                {
                    self.choice.custom = false;
                }
                if style::option(ui, tr("Свой цвет", "Custom"), self.choice.custom).clicked()
                {
                    self.choice.custom = true;
                }
            });
            ui.horizontal_wrapped(|ui| {
                for (name, value) in swatches() {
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
                if color_picker(ui, &mut self.choice.rgb) {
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
                    ui.colored_label(p.danger, tr("Формат #RRGGBB", "Use #RRGGBB"));
                }
            });
            ui.label(
                RichText::new(tr(
                    "Оттенок подстраивается под тему, чтобы текст оставался читаемым.",
                    "The shade adapts to your theme to keep text readable.",
                ))
                .small()
                .color(p.muted),
            );
            if !self.saved {
                ui.colored_label(
                    p.danger,
                    tr(
                        "Не удалось сохранить тему и цвет.",
                        "Could not save the theme and accent color.",
                    ),
                );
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

// egui's built-in color picker hardcodes English captions and tooltips.
// Keep the hue even when brightness or saturation temporarily reaches zero.
fn color_picker(ui: &mut Ui, rgb: &mut [u8; 3]) -> bool {
    use egui::{ecolor::HsvaGamma, pos2, PopupCloseBehavior, Sense};
    let original = *rgb;
    let color = Color32::from_rgb(rgb[0], rgb[1], rgb[2]);
    let button = ui
        .add(egui::Button::new("").fill(color).min_size(vec2(34., 30.)))
        .on_hover_text(tr("Выбрать другой цвет", "Choose another color"));
    let id = button.id.with("picker");
    if button.clicked() {
        ui.memory_mut(|m| m.toggle_popup(id));
    }
    egui::popup_below_widget(
        ui,
        id,
        &button,
        PopupCloseBehavior::CloseOnClickOutside,
        |ui| {
            ui.set_width(232.);
            ui.style_mut().explanation_tooltips = false;
            let mut hsv = ui
                .data(|d| d.get_temp::<HsvaGamma>(id))
                .filter(|&v| Color32::from(v) == color)
                .unwrap_or_else(|| color.into());
            let mut changed = false;
            for hue in [false, true] {
                let (rect, response) = ui.allocate_exact_size(
                    vec2(232., if hue { 20. } else { 130. }),
                    Sense::click_and_drag(),
                );
                if let Some(pos) = response.interact_pointer_pos() {
                    let x = ((pos.x - rect.left()) / rect.width()).clamp(0., 1.);
                    if hue {
                        hsv.h = x;
                    } else {
                        hsv.s = x;
                        hsv.v = ((rect.bottom() - pos.y) / rect.height()).clamp(0., 1.);
                    }
                    changed = true;
                }
                response.on_hover_text(if hue {
                    tr("Оттенок", "Hue")
                } else {
                    tr("Насыщенность и яркость", "Saturation and brightness")
                });
                // Sample the color space in a small grid so the gradient under
                // the cursor matches the selected color in both themes.
                let (cols, rows) = if hue { (48, 1) } else { (24, 16) };
                let mut mesh = egui::Mesh::default();
                for y in 0..=rows {
                    for x in 0..=cols {
                        let u = x as f32 / cols as f32;
                        let v = y as f32 / rows as f32;
                        let sample = if hue {
                            HsvaGamma {
                                h: u,
                                s: 1.,
                                v: 1.,
                                a: 1.,
                            }
                        } else {
                            HsvaGamma {
                                s: u,
                                v: 1. - v,
                                ..hsv
                            }
                        };
                        mesh.colored_vertex(rect.lerp_inside(egui::vec2(u, v)), sample.into());
                        if x > 0 && y > 0 {
                            let i = y * (cols + 1) + x;
                            mesh.add_triangle(i - cols - 2, i - cols - 1, i);
                            mesh.add_triangle(i - cols - 2, i, i - 1);
                        }
                    }
                }
                ui.painter().add(mesh);
                let point = if hue {
                    pos2(rect.left() + rect.width() * hsv.h, rect.center().y)
                } else {
                    rect.lerp_inside(vec2(hsv.s, 1. - hsv.v))
                };
                ui.painter()
                    .circle_stroke(point, 5., Stroke::new(4_f32, Color32::BLACK));
                ui.painter()
                    .circle_stroke(point, 5., Stroke::new(2_f32, Color32::WHITE));
            }
            if changed {
                let [r, g, b, _] = Color32::from(hsv).to_array();
                *rgb = [r, g, b];
                ui.data_mut(|d| d.insert_temp(id, hsv));
            }
            for (channel, label) in rgb.iter_mut().zip([
                tr("Красный", "Red"),
                tr("Зелёный", "Green"),
                tr("Синий", "Blue"),
            ]) {
                ui.add(egui::Slider::new(channel, 0..=255).text(label));
            }
        },
    );
    original != *rgb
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
            language: crate::locale::Language::System,
            language_saved: true,
            choice: Choice::decode(0),
            saved: true,
            hex: hex(rgb(swatches()[0].1)),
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
        assert_eq!(a.choice.rgb, rgb(swatches()[2].1));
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
    fn picker_preview_does_not_change_the_color_until_clicked() {
        use egui::{pos2, Event, Modifiers, PointerButton};
        let ctx = egui::Context::default();
        style::setup(&ctx);
        let mut color = [0, 0, 255];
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
                            color_picker(ui, &mut color);
                        });
                },
            );
            color
        };
        let click = |point, pressed| {
            vec![
                Event::PointerMoved(point),
                Event::PointerButton {
                    pos: point,
                    button: PointerButton::Primary,
                    pressed,
                    modifiers: Modifiers::NONE,
                },
            ]
        };
        render(vec![]);
        for pressed in [true, false] {
            render(click(pos2(13., 14.), pressed));
        }
        assert_eq!(render(vec![]), [0, 0, 255]);
        for pressed in [true, false] {
            render(click(pos2(122., 101.), pressed));
        }
        let [r, g, b] = render(vec![]);
        assert_eq!(r, g);
        assert!(r > 0 && r < b && b < 255);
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
