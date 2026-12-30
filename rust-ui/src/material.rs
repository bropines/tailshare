//! Per-window composition. Never lower the opacity of text, QR images or controls.
use crate::locale::tr;
use eframe::egui::{self, Color32, Ui};
pub use os::{read_colors, read_language, save_colors, save_language};
#[cfg(windows)]
pub use os::{read_drive, read_quick_drop, save_drive, save_quick_drop, window};
use std::time::{Duration, Instant};
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
#[repr(u8)]
enum Mode {
    Solid,
    Blur = 2,
    Acrylic,
    Mica,
}
const MODES: [Mode; 4] = [Mode::Solid, Mode::Blur, Mode::Acrylic, Mode::Mica];
impl Mode {
    fn label(self) -> &'static str {
        match self {
            Self::Solid => tr("Сплошной", "Solid"),
            Self::Blur => tr("Размытие", "Blur"),
            Self::Acrylic => tr("Акрил", "Acrylic"),
            Self::Mica => "Mica",
        }
    }
}
#[derive(Clone, Copy, PartialEq, Eq)]
struct Options {
    mode: Mode,
    percent: u8,
}
impl Options {
    fn decode(n: u32) -> Self {
        // Value 1 was unblurred glass. Keep all other persisted IDs stable.
        let mode = match n & 255 {
            1 | 3 => Mode::Acrylic,
            2 => Mode::Blur,
            4 => Mode::Mica,
            _ => Mode::Solid,
        };
        let percent = (n >> 8) as u8;
        Self {
            mode,
            percent: if (5..=75).contains(&percent) {
                percent
            } else {
                45
            },
        }
    }
    fn encode(self) -> u32 {
        self.mode as u32 | ((self.percent as u32) << 8)
    }
}
pub struct Material {
    window: isize,
    choice: Options,
    actual: Mode,
    previous: Option<(Mode, bool, bool)>,
    check: Instant,
    allowed: bool,
    saved: bool,
}
impl Material {
    pub fn new(cc: &eframe::CreationContext<'_>) -> Self {
        Self {
            window: os::window(cc),
            choice: Options::decode(os::read()),
            actual: Mode::Solid,
            previous: None,
            check: Instant::now(),
            allowed: false,
            saved: true,
        }
    }
    pub fn invalidate(&mut self) {
        self.check = Instant::now();
    }
    pub fn sync(&mut self, ctx: &egui::Context) {
        let now = Instant::now();
        if self.choice.mode != Mode::Solid && (self.previous.is_none() || now >= self.check) {
            self.allowed = os::allowed();
            self.check = now + Duration::from_secs(2);
        }
        let dark = ctx.style().visuals.dark_mode;
        let state = (self.choice.mode, self.allowed, dark);
        if self.previous != Some(state) {
            let wanted = if self.allowed {
                self.choice.mode
            } else {
                Mode::Solid
            };
            self.actual = os::apply(self.window, wanted, dark);
            self.previous = Some(state);
        }
    }
    pub fn background(&self, color: Color32, content: bool) -> Color32 {
        if self.actual == Mode::Solid {
            return color;
        }
        let percent = if content {
            self.choice.percent * 2 / 3
        } else {
            self.choice.percent
        };
        Color32::from_rgba_unmultiplied(
            color.r(),
            color.g(),
            color.b(),
            (255 * (100 - percent as u16) / 100) as u8,
        )
    }
    pub fn settings(&mut self, ui: &mut Ui) {
        self.controls(ui, os::save)
    }
    fn controls(&mut self, ui: &mut Ui, save: impl FnOnce(u32) -> bool) {
        let old = self.choice;
        let mut commit = false;
        crate::style::card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal_wrapped(|ui| {
                crate::style::section(ui, "\u{e7f4}", tr("Фон окна", "Backdrop"));
                for mode in MODES {
                    if crate::style::option(ui, mode.label(), self.choice.mode == mode).clicked() {
                        self.choice.mode = mode;
                    }
                }
            });
            if self.choice.mode != Mode::Solid {
                ui.horizontal(|ui| {
                    ui.label(tr("Прозрачность", "Transparency"));
                    let p = crate::style::palette(ui.ctx());
                    ui.spacing_mut().slider_width = 192.;
                    ui.spacing_mut().slider_rail_height = 4.;
                    ui.spacing_mut().interact_size.y = 22.;
                    ui.visuals_mut().widgets.inactive.bg_fill = p.muted.gamma_multiply(0.55);
                    ui.visuals_mut().selection.bg_fill = p.accent;
                    let r = ui.add(
                        egui::Slider::new(&mut self.choice.percent, 5..=75)
                            .trailing_fill(true)
                            .suffix(" %"),
                    );
                    commit = r.drag_stopped() || (r.changed() && !r.dragged());
                });
                if old.mode == self.choice.mode && self.actual != self.choice.mode {
                    ui.small(if !self.allowed {
                        tr(
                            "Эффекты прозрачности отключены в Windows.",
                            "Transparency effects are off in Windows.",
                        )
                    } else if self.actual == Mode::Acrylic {
                        tr(
                            "На этой системе вместо Mica используется акрил.",
                            "Acrylic is used when Mica is unavailable.",
                        )
                    } else {
                        tr(
                            "Эффект недоступен. Включён сплошной фон.",
                            "Effect unavailable. Using a solid background.",
                        )
                    });
                }
            }
            if !self.saved {
                ui.small(tr(
                    "Не удалось сохранить оформление.",
                    "Could not save appearance settings.",
                ));
            }
        });
        if old != self.choice || commit {
            if old.mode != self.choice.mode {
                self.previous = None;
            }
            if old.mode != self.choice.mode || commit {
                self.saved = save(self.choice.encode());
            }
            ui.ctx().request_repaint();
        }
    }
}

#[cfg(windows)]
mod os {
    use super::*;
    use raw_window_handle::{HasWindowHandle, RawWindowHandle};
    use windows_sys::{
        core::{s, w, PCWSTR},
        Win32::{
            Foundation::HWND,
            Graphics::{
                Dwm::*,
                Gdi::{CreateRectRgn, DeleteObject},
            },
            System::{LibraryLoader::*, Registry::*},
            UI::{
                Accessibility::{HCF_HIGHCONTRASTON, HIGHCONTRASTW},
                WindowsAndMessaging::*,
            },
        },
    };
    const KEY: PCWSTR = w!("Software\\TailShare\\Appearance");
    pub fn window(cc: &eframe::CreationContext<'_>) -> isize {
        if let Ok(handle) = cc.window_handle() {
            if let RawWindowHandle::Win32(win) = handle.as_raw() {
                return win.hwnd.get();
            }
        }
        0
    }
    fn dword(key: PCWSTR, name: PCWSTR) -> Option<u32> {
        let mut n = 0u32;
        let status = unsafe {
            RegGetValueW(
                HKEY_CURRENT_USER,
                key,
                name,
                RRF_RT_REG_DWORD,
                std::ptr::null_mut(),
                (&mut n as *mut u32).cast(),
                &mut 4u32,
            )
        };
        (status == 0).then_some(n)
    }
    pub fn read() -> u32 {
        load("WindowMaterial").unwrap_or(0)
    }
    pub fn read_drive() -> bool {
        load("Drive") == Some(1)
    }
    pub fn save_drive(enabled: bool) -> bool {
        write("Drive", u32::from(enabled))
    }
    pub fn read_quick_drop() -> bool {
        load("QuickDrop") == Some(1)
    }
    pub fn save_quick_drop(enabled: bool) -> bool {
        write("QuickDrop", u32::from(enabled))
    }
    pub fn read_language() -> u32 {
        load("Language").unwrap_or(0)
    }
    pub fn save_language(n: u32) -> bool {
        write("Language", n)
    }
    pub fn read_colors() -> u32 {
        load("ThemeAccent").unwrap_or(0)
    }
    pub fn save_colors(n: u32) -> bool {
        write("ThemeAccent", n)
    }
    pub fn save(n: u32) -> bool {
        write("WindowMaterial", n)
    }
    fn load(name: &str) -> Option<u32> {
        if let Some(dir) = crate::portable() {
            return std::fs::read_to_string(dir.join(name)).ok()?.parse().ok();
        }
        let wide: Vec<_> = name.encode_utf16().chain([0]).collect();
        dword(KEY, wide.as_ptr())
    }
    fn write(name: &str, n: u32) -> bool {
        if let Some(dir) = crate::portable() {
            use std::{fs, io::Write};
            let temp = dir.join(format!(".{name}.{}.tmp", std::process::id()));
            let Ok(mut f) = fs::File::create_new(&temp) else {
                return false;
            };
            let wrote = write!(f, "{n}").is_ok();
            drop(f);
            if wrote && fs::rename(&temp, dir.join(name)).is_ok() {
                return true;
            }
            let _ = fs::remove_file(temp);
            return false;
        }
        let wide: Vec<_> = name.encode_utf16().chain([0]).collect();
        let name = wide.as_ptr();
        unsafe {
            RegSetKeyValueW(
                HKEY_CURRENT_USER,
                KEY,
                name,
                REG_DWORD,
                (&n as *const u32).cast(),
                4,
            ) == 0
        }
    }
    pub fn allowed() -> bool {
        let mut hc: HIGHCONTRASTW = unsafe { std::mem::zeroed() };
        hc.cbSize = std::mem::size_of_val(&hc) as u32;
        let ok = unsafe {
            SystemParametersInfoW(
                SPI_GETHIGHCONTRAST,
                hc.cbSize,
                (&mut hc as *mut HIGHCONTRASTW).cast(),
                0,
            )
        };
        ok != 0
            && hc.dwFlags & HCF_HIGHCONTRASTON == 0
            && dword(
                w!("Software\\Microsoft\\Windows\\CurrentVersion\\Themes\\Personalize"),
                w!("EnableTransparency"),
            ) != Some(0)
    }
    fn attr(hwnd: HWND, id: i32, value: i32) -> bool {
        unsafe { DwmSetWindowAttribute(hwnd, id as u32, (&value as *const i32).cast(), 4) >= 0 }
    }
    // Win10 compatibility path, optional and resolved only in the loaded system DLL.
    // Like Glossa, leave the gradient flag off to avoid an opaque black blur.
    fn accent(hwnd: HWND, state: u32, dark: bool) -> bool {
        #[repr(C)]
        struct Payload {
            key: u32,
            data: *mut u32,
            len: usize,
        }
        type Set = unsafe extern "system" fn(HWND, *mut Payload) -> i32;
        let mut policy = [
            state,
            0,
            if state != 4 {
                0
            } else if dark {
                0x30202020
            } else {
                0x30f3f3f3
            },
            0,
        ];
        let mut data = Payload {
            key: 19,
            data: policy.as_mut_ptr(),
            len: std::mem::size_of_val(&policy),
        };
        unsafe {
            let dll = GetModuleHandleW(w!("user32.dll"));
            if dll.is_null() {
                return false;
            }
            let Some(f) = GetProcAddress(dll, s!("SetWindowCompositionAttribute")) else {
                return false;
            };
            let set: Set = std::mem::transmute(f);
            set(hwnd, &mut data) != 0
        }
    }
    // Enable per-pixel alpha on the existing WGL surface. Avoid requiring
    // WGL_ARB_pixel_format transparency at startup on older adapters.
    fn alpha(hwnd: HWND, on: bool) -> bool {
        unsafe {
            let region = if on {
                CreateRectRgn(0, 0, -1, -1)
            } else {
                std::ptr::null_mut()
            };
            if on && region.is_null() {
                return false;
            }
            let bb = DWM_BLURBEHIND {
                dwFlags: DWM_BB_ENABLE | if on { DWM_BB_BLURREGION } else { 0 },
                fEnable: on as i32,
                hRgnBlur: region,
                fTransitionOnMaximized: 0,
            };
            let ok = DwmEnableBlurBehindWindow(hwnd, &bb) >= 0;
            if on {
                DeleteObject(region);
            }
            ok
        }
    }
    pub fn apply(window: isize, mode: Mode, dark: bool) -> Mode {
        let hwnd = window as HWND;
        if hwnd.is_null() {
            return Mode::Solid;
        }
        attr(hwnd, DWMWA_USE_IMMERSIVE_DARK_MODE, dark as i32);
        attr(hwnd, DWMWA_WINDOW_CORNER_PREFERENCE, DWMWCP_ROUND);
        accent(hwnd, 0, dark);
        attr(hwnd, DWMWA_SYSTEMBACKDROP_TYPE, 1);
        if mode == Mode::Solid || !alpha(hwnd, true) {
            alpha(hwnd, false);
            return Mode::Solid;
        }
        match mode {
            Mode::Mica if attr(hwnd, DWMWA_SYSTEMBACKDROP_TYPE, 2) => Mode::Mica,
            Mode::Acrylic if attr(hwnd, DWMWA_SYSTEMBACKDROP_TYPE, 3) => Mode::Acrylic,
            Mode::Acrylic | Mode::Mica if accent(hwnd, 4, dark) => Mode::Acrylic,
            Mode::Blur if accent(hwnd, 3, dark) => Mode::Blur,
            _ => {
                alpha(hwnd, false);
                Mode::Solid
            }
        }
    }
}

#[cfg(not(windows))]
mod os {
    use super::*;
    pub fn window(_: &eframe::CreationContext<'_>) -> isize {
        0
    }
    pub fn read() -> u32 {
        0
    }
    pub fn read_language() -> u32 {
        0
    }
    pub fn save_language(_: u32) -> bool {
        false
    }
    pub fn read_colors() -> u32 {
        0
    }
    pub fn save_colors(_: u32) -> bool {
        false
    }
    pub fn save(_: u32) -> bool {
        false
    }
    pub fn allowed() -> bool {
        false
    }
    pub fn apply(_: isize, _: Mode, _: bool) -> Mode {
        Mode::Solid
    }
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn drag_updates_only_the_background_and_saves_on_release() {
        use egui::{pos2, Event, Modifiers, PointerButton, RawInput};
        let ctx = egui::Context::default();
        crate::style::setup(&ctx);
        let mut m = Material {
            window: 0,
            choice: Options {
                mode: Mode::Acrylic,
                percent: 45,
            },
            actual: Mode::Acrylic,
            previous: None,
            check: Instant::now(),
            allowed: true,
            saved: true,
        };
        let mut writes = vec![];
        let mut frame = |events| {
            let _ = ctx.run(
                RawInput {
                    events,
                    ..Default::default()
                },
                |ctx| {
                    egui::CentralPanel::default()
                        .frame(egui::Frame::NONE)
                        .show(ctx, |ui| {
                            m.controls(ui, |n| {
                                writes.push(n);
                                true
                            });
                        });
                },
            );
        };
        let a = pos2(224., 71.);
        let b = pos2(272., 71.);
        frame(vec![]);
        frame(vec![
            Event::PointerMoved(a),
            Event::PointerButton {
                pos: a,
                button: PointerButton::Primary,
                pressed: true,
                modifiers: Modifiers::NONE,
            },
        ]);
        frame(vec![Event::PointerMoved(b)]);
        frame(vec![Event::PointerButton {
            pos: b,
            button: PointerButton::Primary,
            pressed: false,
            modifiers: Modifiers::NONE,
        }]);
        assert!(
            m.choice.percent > 45,
            "percent={}, saves={writes:?}",
            m.choice.percent
        );
        assert_eq!(writes.last(), Some(&m.choice.encode()));
        assert!(m.background(Color32::WHITE, false).a() < 255);
        m.actual = Mode::Solid;
        assert_eq!(m.background(Color32::WHITE, false), Color32::WHITE);
    }

    #[test]
    fn legacy_glass_uses_acrylic_without_losing_strength() {
        let options = Options::decode(1 | (60 << 8));
        assert_eq!(options.mode, Mode::Acrylic);
        assert_eq!(options.encode(), 3 | (60 << 8));
    }

    #[test]
    fn options_are_bounded() {
        for mode in MODES {
            for percent in [5, 45, 75] {
                let o = Options { mode, percent };
                assert!(Options::decode(o.encode()) == o);
            }
        }
        assert_eq!(Options::decode(u32::MAX).mode, Mode::Solid);
        assert_eq!(Options::decode(0).percent, 45);
    }
}
