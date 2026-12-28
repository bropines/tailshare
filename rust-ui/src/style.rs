//! Shared colors, typography and vector artwork. All measurements are in
//! logical points so eframe can follow per-monitor scaling.
use eframe::egui::{
    self, vec2, Align2, Button, Color32, CursorIcon, FontDefinitions, FontFamily, FontId, Frame,
    Margin, Rect, Response, Sense, Shape, Stroke, StrokeKind, TextStyle, Ui,
};

// Fluent Light / Dark metrics and neutral colors shared with Glossa.
// https://github.com/bropines/glossa/blob/04ed6bf/crates/glossa-core/src/theme.rs
#[derive(Clone, Copy)]
pub struct Palette {
    pub bg: Color32,
    pub panel: Color32,
    pub card: Color32,
    pub text: Color32,
    pub muted: Color32,
    pub accent: Color32,
    pub border: Color32,
    pub danger: Color32,
    pub selected: Color32,
    pub hover: Color32,
    pub link: Color32,
}
pub fn palette(ctx: &egui::Context) -> Palette {
    let mut p = colors(ctx.theme() == egui::Theme::Dark);
    let visuals = ctx.style();
    p.accent = visuals.visuals.selection.stroke.color;
    p.link = visuals.visuals.hyperlink_color;
    p
}
fn colors(dark: bool) -> Palette {
    let gray = Color32::from_gray;
    let rgb = Color32::from_rgb;
    if dark {
        Palette {
            bg: gray(40),
            panel: gray(32),
            card: gray(45),
            text: gray(255),
            muted: gray(204),
            accent: rgb(76, 194, 255),
            border: gray(60),
            danger: rgb(255, 153, 164),
            selected: gray(56),
            hover: gray(50),
            link: rgb(153, 235, 255),
        }
    } else {
        Palette {
            bg: gray(249),
            panel: gray(243),
            card: gray(255),
            text: gray(26),
            muted: gray(92),
            accent: rgb(0, 103, 192),
            border: gray(229),
            danger: rgb(196, 43, 28),
            selected: gray(228),
            hover: gray(235),
            link: rgb(0, 62, 146),
        }
    }
}

#[cfg(windows)]
fn system_accent(p: &mut Palette, dark: bool) {
    use windows_sys::w;
    use windows_sys::Win32::System::Registry::*;
    let mut data = [0u8; 32];
    let mut len = data.len() as u32;
    let result = unsafe {
        RegGetValueW(
            HKEY_CURRENT_USER,
            w!("Software\\Microsoft\\Windows\\CurrentVersion\\Explorer\\Accent"),
            w!("AccentPalette"),
            RRF_RT_REG_BINARY,
            std::ptr::null_mut(),
            data.as_mut_ptr().cast(),
            &mut len,
        )
    };
    if result == 0 && len >= 28 {
        let shade = |i: usize| Color32::from_rgb(data[i * 4], data[i * 4 + 1], data[i * 4 + 2]);
        p.accent = shade(if dark { 1 } else { 4 });
        p.link = shade(if dark { 0 } else { 5 });
    }
}
fn semibold() -> FontFamily {
    FontFamily::Name("TailShare Semibold".into())
}

fn install_fonts(ctx: &egui::Context) {
    // Use the system faces in place. Keep egui's built-in fallback stack for
    // missing glyphs, older Windows installations and non-Windows previews.
    let mut fonts = FontDefinitions::default();
    let mut headings = Vec::new();
    #[cfg(windows)]
    if let Some(dir) = std::env::var_os("WINDIR") {
        let dir = std::path::PathBuf::from(dir).join("Fonts");
        let load = |file: &str| std::fs::read(dir.join(file)).ok();
        if let Some(bytes) = load("SegoeIcons.ttf").or_else(|| load("segmdl2.ttf")) {
            fonts.font_data.insert(
                "System Icons".into(),
                egui::FontData::from_owned(bytes).into(),
            );
            fonts
                .families
                .get_mut(&FontFamily::Proportional)
                .unwrap()
                .push("System Icons".into());
        }
        if let Some(bytes) = load("SegUIVar.ttf").or_else(|| load("segoeui.ttf")) {
            fonts
                .font_data
                .insert("Segoe".into(), egui::FontData::from_owned(bytes).into());
            fonts
                .families
                .entry(FontFamily::Proportional)
                .or_default()
                .insert(0, "Segoe".into());
        }
        if let Some(bytes) = load("seguisb.ttf") {
            fonts.font_data.insert(
                "Segoe Semibold".into(),
                egui::FontData::from_owned(bytes).into(),
            );
            headings.push("Segoe Semibold".to_owned());
        }
    }
    headings.extend(fonts.families[&FontFamily::Proportional].iter().cloned());
    fonts.families.insert(semibold(), headings);
    ctx.set_fonts(fonts);
}

pub fn setup(ctx: &egui::Context) {
    ctx.set_theme(egui::ThemePreference::System);
    install_fonts(ctx);
    for theme in [egui::Theme::Dark, egui::Theme::Light] {
        let dark = theme == egui::Theme::Dark;
        #[allow(unused_mut)]
        let mut p = colors(dark);
        #[cfg(windows)]
        system_accent(&mut p, dark);
        let mut v = theme.default_visuals();
        v.panel_fill = p.bg;
        v.window_fill = p.card;
        v.window_stroke = Stroke::new(1.0_f32, p.border);
        v.window_corner_radius = 8.into();
        v.menu_corner_radius = 8.into();
        v.window_highlight_topmost = false;
        v.faint_bg_color = p.hover;
        v.extreme_bg_color = if dark {
            Color32::from_gray(31)
        } else {
            Color32::WHITE
        };
        v.code_bg_color = v.extreme_bg_color;
        v.hyperlink_color = p.link;
        v.error_fg_color = p.danger;
        if dark {
            v.warn_fg_color = Color32::from_rgb(255, 204, 121);
        }
        v.selection.bg_fill = p.accent.gamma_multiply(if dark { 0.42 } else { 0.24 });
        v.selection.stroke = Stroke::new(1.5_f32, p.accent);
        v.text_cursor.stroke = Stroke::new(1.5_f32, p.accent);
        v.interact_cursor = Some(CursorIcon::PointingHand);
        let control = Color32::from_gray(if dark { 45 } else { 251 });
        let hover = Color32::from_gray(if dark { 50 } else { 246 });
        let pressed = Color32::from_gray(if dark { 39 } else { 245 });
        for (state, fill, outline, fg) in [
            (&mut v.widgets.noninteractive, p.card, p.border, p.text),
            (&mut v.widgets.inactive, control, p.border, p.text),
            (&mut v.widgets.hovered, hover, p.border, p.text),
            (&mut v.widgets.active, pressed, p.border, p.muted),
            (&mut v.widgets.open, pressed, p.border, p.text),
        ] {
            state.bg_fill = fill;
            state.weak_bg_fill = fill;
            state.bg_stroke = Stroke::new(1.0_f32, outline);
            state.fg_stroke = Stroke::new(1.5_f32, fg);
            state.corner_radius = 4.into();
            state.expansion = 0.;
        }
        ctx.style_mut_of(theme, |style| {
            style.visuals = v;
            style.animation_time = 0.12;
            style.spacing.item_spacing = vec2(8., 8.);
            style.spacing.window_margin = Margin::same(16);
            style.spacing.button_padding = vec2(10., 5.);
            style.spacing.interact_size = vec2(36., 32.);
            style.spacing.icon_spacing = 6.;
            style.spacing.scroll.bar_width = 7.;
            style.text_styles.extend([
                (TextStyle::Small, FontId::proportional(12.)),
                (TextStyle::Body, FontId::proportional(14.)),
                (TextStyle::Button, FontId::proportional(14.)),
                (TextStyle::Heading, FontId::new(24., semibold())),
                (TextStyle::Monospace, FontId::monospace(14.)),
            ]);
        });
    }
}
pub fn card(ui: &Ui) -> Frame {
    let p = palette(ui.ctx());
    Frame::new()
        .fill(p.card)
        .stroke(Stroke::new(1.0_f32, p.border))
        .corner_radius(8)
        .inner_margin(Margin::symmetric(16, 14))
}

pub fn primary(ui: &mut Ui, label: &str) -> Response {
    ui.scope(|ui| {
        let p = palette(ui.ctx());
        let ink = if ui.visuals().dark_mode {
            Color32::BLACK
        } else {
            Color32::WHITE
        };
        let widgets = &mut ui.visuals_mut().widgets;
        for (state, fill) in [
            (&mut widgets.inactive, p.accent),
            (&mut widgets.hovered, p.accent.gamma_multiply(0.90)),
            (&mut widgets.active, p.accent.gamma_multiply(0.8)),
        ] {
            state.bg_fill = fill;
            state.weak_bg_fill = fill;
            state.bg_stroke = Stroke::NONE;
            state.fg_stroke.color = ink;
        }
        ui.add(Button::new(label).min_size(vec2(0., 32.)))
    })
    .inner
}

pub fn logo(ui: &mut Ui) {
    let (rect, _) = ui.allocate_exact_size(vec2(154., 38.), Sense::hover());
    if !ui.is_rect_visible(rect) {
        return;
    }
    let colors = palette(ui.ctx());
    let p = ui.painter();
    let c = rect.left_center() + vec2(18., 0.);
    let mark = Rect::from_center_size(c, vec2(36., 36.));
    p.rect_filled(mark, 10, Color32::from_rgb(6, 115, 104));
    for (direction, color) in [
        (1., Color32::WHITE),
        (-1., Color32::from_rgb(103, 226, 201)),
    ] {
        let point = |x, y| c + vec2(x, y) * direction;
        let stroke = Stroke::new(2.6_f32, color);
        p.line_segment([point(-9., -5.), point(9., -5.)], stroke);
        p.add(Shape::line(
            vec![point(4., -10.), point(9., -5.), point(4., 0.)],
            stroke,
        ));
    }
    p.text(
        c + vec2(30., -1.),
        Align2::LEFT_CENTER,
        "TailShare",
        FontId::new(22., semibold()),
        colors.text,
    );
}

// Device names provide a visual hint only. Trust and routing always use the ID.
pub fn device(ui: &mut Ui, name: &str, online: bool) {
    let (rect, response) = ui.allocate_exact_size(vec2(36., 36.), Sense::hover());
    if !ui.is_rect_visible(rect) {
        return;
    }
    let n = name.to_lowercase();
    let any = |words: &[&str]| words.iter().any(|w| n.contains(w));
    let colors = palette(ui.ctx());
    let p = ui.painter();
    let c = rect.center();
    let (bg, fg) = if online {
        (Color32::TRANSPARENT, colors.text)
    } else {
        (Color32::TRANSPARENT, colors.muted)
    };
    p.rect_filled(rect, 10, bg);
    let pen = Stroke::new(1.65_f32, fg);
    let line = |x1, y1, x2, y2| {
        p.line_segment([c + vec2(x1, y1), c + vec2(x2, y2)], pen);
    };
    let frame = |w, h, dy, r: u8| {
        p.rect_stroke(
            Rect::from_center_size(c + vec2(0., dy), vec2(w, h)),
            r,
            pen,
            StrokeKind::Middle,
        );
    };
    if any(&["ipad", "tablet", "планшет", "galaxy tab", "galaxy-tab"]) {
        frame(15., 20., 0., 3);
        line(-2., 7., 2., 7.);
    } else if any(&[
        "phone",
        "android",
        "pixel",
        "poco",
        "xiaomi",
        "galaxy",
        "redmi",
        "телефон",
        "oneplus",
    ]) {
        frame(11.5, 20., 0., 3);
        line(-1.7, -7.3, 1.7, -7.3);
        line(-1.8, 7.3, 1.8, 7.3);
    } else if any(&["book", "laptop", "ноут", "thinkpad"]) {
        frame(17., 12., -1., 2);
        line(-11., 7.5, 11., 7.5);
    } else {
        frame(19., 13., -2., 2);
        line(0., 4.5, 0., 8.);
        line(-5., 8., 5., 8.);
    }
    let dot = rect.right_bottom() - vec2(3.5, 3.5);
    p.circle_filled(dot, 5.5, colors.panel);
    if online {
        p.circle_filled(dot, 3.7, Color32::from_rgb(16, 160, 98));
    } else {
        p.circle_stroke(dot, 2.9, Stroke::new(1.4_f32, colors.muted));
    }
    response.on_hover_text(if online {
        "В сети"
    } else {
        "Не в сети"
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn russian_controls_at_multiple_scales() {
        let ctx = egui::Context::default();
        setup(&ctx);
        for scale in [1.0_f32, 1.25, 1.5, 2.0] {
            ctx.set_pixels_per_point(scale);
            let output = ctx.run(egui::RawInput::default(), |ctx| {
                egui::CentralPanel::default().show(ctx, |ui| {
                    for font in ui.style().text_styles.values() {
                        assert!(
                            ui.fonts(|f| f.has_glyphs(font, "Ёжик в тумане. Файлы отправлены!"))
                        );
                    }
                    ui.set_width(210.);
                    logo(ui);
                    for name in ["Pixel", "Tablet", "MacBook Air", "PC"] {
                        ui.horizontal(|ui| {
                            device(ui, name, name != "PC");
                            ui.label(name);
                        });
                    }
                    card(ui).show(ui, |ui| {
                        let response = primary(ui, "Отправить");
                        assert!((60.0..176.0).contains(&response.rect.width()));
                        assert!(response.rect.height() >= 32.);
                    });
                });
            });
            assert!(!ctx
                .tessellate(output.shapes, output.pixels_per_point)
                .is_empty());
        }
    }
}

pub fn nav(ui: &mut Ui, glyph: &str, label: &str, active: bool) -> Response {
    let p = palette(ui.ctx());
    let (rect, r) = ui.allocate_exact_size(vec2(ui.available_width(), 36.), Sense::click());
    let paint = ui.painter();
    if active || r.hovered() || r.has_focus() {
        paint.rect_filled(rect, 4, if active { p.selected } else { p.hover });
    }
    if active {
        paint.rect_filled(
            Rect::from_center_size(rect.left_center() + vec2(2., 0.), vec2(3., 16.)),
            2,
            p.accent,
        );
    }
    if r.has_focus() {
        paint.rect_stroke(rect, 4, Stroke::new(1.0_f32, p.text), StrokeKind::Inside);
    }
    paint.text(
        rect.left_center() + vec2(21., 0.),
        Align2::CENTER_CENTER,
        glyph,
        FontId::proportional(16.),
        p.text,
    );
    paint.text(
        rect.left_center() + vec2(44., 0.),
        Align2::LEFT_CENTER,
        label,
        if active {
            FontId::new(14., semibold())
        } else {
            FontId::proportional(14.)
        },
        p.text,
    );
    r
}
