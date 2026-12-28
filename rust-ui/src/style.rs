//! Shared colors, typography and vector artwork. All measurements are in
//! logical points so eframe can follow per-monitor scaling.
use crate::locale::tr;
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
    p.selected = p.panel.lerp_to_gamma(p.accent, 0.13);
    p.hover = p.panel.lerp_to_gamma(p.text, 0.056);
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
    install_fonts(ctx);
    #[cfg(test)]
    apply_colors(ctx, None);
}

// WCAG relative luminance, in linear sRGB. Keeping fills opaque also
// prevents wallpaper and Acrylic from changing the contrast of labels.
fn luminance(color: Color32) -> f32 {
    let c = egui::Rgba::from(color);
    c.r() * 0.2126 + c.g() * 0.7152 + c.b() * 0.0722
}

fn contrast(a: Color32, b: Color32) -> f32 {
    let (a, b) = (luminance(a), luminance(b));
    (a.max(b) + 0.05) / (a.min(b) + 0.05)
}

pub fn on_color(bg: Color32) -> Color32 {
    if contrast(bg, Color32::WHITE) > contrast(bg, Color32::BLACK) {
        Color32::WHITE
    } else {
        Color32::BLACK
    }
}

fn readable(color: Color32, dark: bool) -> Color32 {
    let edge = if dark { Color32::WHITE } else { Color32::BLACK };
    // Reserve room for the active row tint, not just the canvas.
    let surface = Color32::from_gray(if dark { 63 } else { 211 });
    (0..=100)
        .map(|i| color.lerp_to_gamma(edge, i as f32 / 100.))
        .find(|c| contrast(*c, surface) >= 4.5)
        .unwrap_or(edge)
}

pub fn apply_colors(ctx: &egui::Context, custom: Option<Color32>) {
    for theme in [egui::Theme::Dark, egui::Theme::Light] {
        let dark = theme == egui::Theme::Dark;
        let mut p = colors(dark);
        if let Some(color) = custom {
            p.accent = color;
        } else {
            #[cfg(windows)]
            system_accent(&mut p, dark);
        }
        p.accent = readable(p.accent, dark);
        p.link = p.accent;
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
        v.selection.bg_fill = p
            .card
            .lerp_to_gamma(p.accent, if dark { 0.28 } else { 0.19 });
        v.selection.stroke = Stroke::new(1.5_f32, p.accent);
        v.text_cursor.stroke = Stroke::new(1.5_f32, p.accent);
        v.interact_cursor = Some(CursorIcon::PointingHand);
        let control = Color32::from_gray(if dark { 57 } else { 253 });
        let hover = Color32::from_gray(if dark { 65 } else { 243 });
        let pressed = Color32::from_gray(if dark { 48 } else { 236 });
        let edge = Color32::from_gray(if dark { 71 } else { 212 });
        for (state, fill, outline, fg) in [
            (&mut v.widgets.noninteractive, p.card, p.border, p.text),
            (&mut v.widgets.inactive, control, edge, p.text),
            (&mut v.widgets.hovered, hover, edge, p.text),
            (&mut v.widgets.active, pressed, p.accent, p.muted),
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
            style.spacing.button_padding = vec2(12., 5.);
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

pub fn section(ui: &mut Ui, glyph: &str, label: &str) {
    let p = palette(ui.ctx());
    ui.label(egui::RichText::new(glyph).size(16.).color(p.link));
    ui.label(egui::RichText::new(label).font(FontId::new(14., semibold())));
}

pub fn focus_ring(ui: &Ui, r: &Response) {
    if r.has_focus() && r.enabled() {
        let c = palette(ui.ctx());
        ui.painter().rect_stroke(
            r.rect.expand(2.),
            6,
            Stroke::new(2_f32, c.text),
            StrokeKind::Inside,
        );
    }
}

pub fn option(ui: &mut Ui, label: &str, selected: bool) -> Response {
    let p = palette(ui.ctx());
    let mut button = Button::new(label).corner_radius(4);
    if selected {
        button = button.fill(p.selected).stroke(Stroke::new(1_f32, p.accent));
    }
    let r = ui.add(button);
    if selected {
        let center = r.rect.center_bottom() - vec2(0., 1.);
        ui.painter()
            .rect_filled(Rect::from_center_size(center, vec2(18., 3.)), 2, p.accent);
    }
    focus_ring(ui, &r);
    r
}

pub fn primary(ui: &mut Ui, label: &str) -> Response {
    let p = palette(ui.ctx());
    if !ui.is_enabled() {
        return ui.add(Button::new(label).min_size(vec2(90., 32.)));
    }
    let ink = on_color(p.accent);
    let response = ui
        .scope(|ui| {
            let widgets = &mut ui.visuals_mut().widgets;
            for (state, mix) in [
                (&mut widgets.inactive, 0.0),
                (&mut widgets.hovered, 0.07),
                (&mut widgets.active, 0.14),
            ] {
                let fill = p.accent.lerp_to_gamma(ink, mix);
                state.bg_fill = fill;
                state.weak_bg_fill = fill;
                state.bg_stroke = Stroke::NONE;
                state.fg_stroke.color = ink;
            }
            ui.add(
                Button::new(egui::RichText::new(label).font(FontId::new(14., semibold())))
                    .min_size(vec2(90., 32.)),
            )
        })
        .inner;
    focus_ring(ui, &response);
    response
}

pub fn toggle(ui: &mut Ui, value: &mut bool, label: &str) -> Response {
    let p = palette(ui.ctx());
    let font = FontId::proportional(14.);
    let text = ui.painter().layout_no_wrap(label.to_string(), font, p.text);
    let (rect, mut r) = ui.allocate_exact_size(vec2(48. + text.size().x, 32.), Sense::click());
    if r.clicked() {
        *value = !*value;
        r.mark_changed();
    }
    r.widget_info(|| {
        egui::WidgetInfo::selected(egui::WidgetType::Checkbox, ui.is_enabled(), *value, label)
    });
    let track = Rect::from_center_size(rect.left_center() + vec2(20., 0.), vec2(40., 20.));
    let t = ui.ctx().animate_bool_with_time(r.id, *value, 0.12);
    let fill = if *value {
        p.accent
    } else if r.hovered() {
        p.hover
    } else {
        p.card
    };
    ui.painter().rect(
        track,
        10,
        fill,
        Stroke::new(1_f32, if *value { p.accent } else { p.muted }),
        StrokeKind::Inside,
    );
    let thumb = track.left_center() + vec2(10. + 20. * t, 0.);
    ui.painter().circle_filled(
        thumb,
        if r.hovered() { 7. } else { 6. },
        if *value { on_color(fill) } else { p.muted },
    );
    ui.painter().galley(
        rect.left_center() + vec2(48., -text.size().y / 2.),
        text,
        p.text,
    );
    focus_ring(ui, &r);
    r
}

/// This area is also a keyboard-operable file picker.
pub fn drop_target(ui: &mut Ui) -> Response {
    let p = palette(ui.ctx());
    let (rect, r) = ui.allocate_exact_size(vec2(ui.available_width(), 94.), Sense::click());
    let dragging = ui.input(|i| !i.raw.hovered_files.is_empty());
    let highlight = r.hovered() || dragging || r.has_focus();
    let fill = if highlight { p.selected } else { p.bg };
    let stroke = Stroke::new(
        if highlight { 1.5_f32 } else { 1_f32 },
        if highlight { p.accent } else { p.border },
    );
    ui.painter().rect(rect, 6, fill, stroke, StrokeKind::Inside);
    ui.painter().text(
        rect.center() - vec2(0., 15.),
        Align2::CENTER_CENTER,
        "\u{e898}",
        FontId::proportional(24.),
        p.accent,
    );
    let label = if dragging {
        tr("Отпустите, чтобы добавить", "Drop to add")
    } else {
        tr(
            "Перетащите файлы и папки или нажмите для выбора",
            "Drop files and folders here or click to browse",
        )
    };
    ui.painter().text(
        rect.center() + vec2(0., 17.),
        Align2::CENTER_CENTER,
        label,
        FontId::proportional(14.),
        p.muted,
    );
    r.widget_info(|| egui::WidgetInfo::labeled(egui::WidgetType::Button, true, label));
    focus_ring(ui, &r);
    r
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
        (colors.card, colors.text)
    } else {
        (colors.card, colors.muted)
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
        tr("В сети", "Online")
    } else {
        tr("Не в сети", "Offline")
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn custom_accents_keep_controls_readable() {
        for dark in [true, false] {
            for r in (0..=255).step_by(17) {
                for g in (0..=255).step_by(17) {
                    for b in (0..=255).step_by(17) {
                        let accent = readable(Color32::from_rgb(r, g, b), dark);
                        let ink = on_color(accent);
                        let p = colors(dark);
                        for surface in [p.card, p.panel, p.panel.lerp_to_gamma(accent, 0.13)] {
                            assert!(
                                contrast(accent, surface) >= 4.5,
                                "{accent:?} on {surface:?}"
                            );
                        }
                        for t in [0., 0.07, 0.14] {
                            let fill = accent.lerp_to_gamma(ink, t);
                            assert!(contrast(fill, ink) >= 4.5, "{ink:?} on {fill:?}");
                        }
                    }
                }
            }
        }
    }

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
    r.widget_info(|| {
        egui::WidgetInfo::selected(
            egui::WidgetType::SelectableLabel,
            ui.is_enabled(),
            active,
            label,
        )
    });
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
        if active { p.accent } else { p.text },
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
