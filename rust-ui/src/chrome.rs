//! Extend both client surfaces to the top of the window. Only the controls
//! are painted here. Windows handles window movement, sizing and Snap.
use crate::style::palette;
use eframe::egui::*;
use std::cell::Cell;
use windows_sys::Win32::{
    Foundation::{HWND, LPARAM, LRESULT, POINT, WPARAM},
    Graphics::Gdi::{InvalidateRect, ScreenToClient},
    UI::{
        Input::KeyboardAndMouse::{TrackMouseEvent, TME_LEAVE, TME_NONCLIENT, TRACKMOUSEEVENT},
        Shell::{DefSubclassProc, RemoveWindowSubclass, SetWindowSubclass},
        WindowsAndMessaging::*,
    },
};

const BUTTON: f32 = 46.;
const HEIGHT: f32 = 32.;
const HEADER: f32 = 56.;
const SUBCLASS: usize = 0x5453;
thread_local! {
    // One root window on the UI thread, no borrowed egui state across callbacks.
    static SCALE:Cell<f32>=const{Cell::new(1.)};
    static HOVER:Cell<u32>=const{Cell::new(0)};
    static PRESSED:Cell<u32>=const{Cell::new(0)};
    static NATIVE:Cell<bool>=const{Cell::new(false)};
}

pub fn install(cc: &eframe::CreationContext<'_>) {
    let hwnd = crate::material::window(cc) as HWND;
    if !hwnd.is_null() {
        NATIVE.set(unsafe { SetWindowSubclass(hwnd, Some(proc), SUBCLASS, 0) } != 0);
    }
    if !NATIVE.get() {
        cc.egui_ctx
            .send_viewport_cmd(ViewportCommand::Decorations(true));
    }
}

fn hit(x: f32, y: f32, w: f32, h: f32, maximized: bool) -> u32 {
    if !maximized {
        let left = x < 6.;
        let right = x >= w - 6.;
        if y < 5. {
            return if left {
                HTTOPLEFT
            } else if right {
                HTTOPRIGHT
            } else {
                HTTOP
            };
        }
        if y >= h - 6. {
            return if left {
                HTBOTTOMLEFT
            } else if right {
                HTBOTTOMRIGHT
            } else {
                HTBOTTOM
            };
        }
        if left {
            return HTLEFT;
        }
        if right {
            return HTRIGHT;
        }
    }
    if y < HEIGHT && x >= w - BUTTON * 3. {
        if x >= w - BUTTON {
            HTCLOSE
        } else if x >= w - BUTTON * 2. {
            HTMAXBUTTON
        } else {
            HTMINBUTTON
        }
    } else if y < HEADER {
        HTCAPTION
    } else {
        HTCLIENT
    }
}

unsafe extern "system" fn proc(
    hwnd: HWND,
    msg: u32,
    w: WPARAM,
    l: LPARAM,
    id: usize,
    _: usize,
) -> LRESULT {
    match msg {
        WM_NCHITTEST => {
            let mut pt = POINT {
                x: l as i16 as i32,
                y: (l >> 16) as i16 as i32,
            };
            let mut rect = std::mem::zeroed();
            if ScreenToClient(hwnd, &mut pt) != 0 && GetClientRect(hwnd, &mut rect) != 0 {
                let p = SCALE.get();
                return hit(
                    pt.x as f32 / p,
                    pt.y as f32 / p,
                    rect.right as f32 / p,
                    rect.bottom as f32 / p,
                    IsZoomed(hwnd) != 0,
                ) as LRESULT;
            }
        }
        WM_NCMOUSEMOVE if matches!(w as u32, HTMAXBUTTON | HTCLOSE | HTMINBUTTON) => {
            if HOVER.replace(w as u32) != w as u32 {
                let mut track = TRACKMOUSEEVENT {
                    cbSize: std::mem::size_of::<TRACKMOUSEEVENT>() as u32,
                    dwFlags: TME_NONCLIENT | TME_LEAVE,
                    hwndTrack: hwnd,
                    dwHoverTime: 0,
                };
                TrackMouseEvent(&mut track);
                InvalidateRect(hwnd, std::ptr::null(), 0);
            }
            return 0;
        }
        WM_NCMOUSELEAVE | WM_NCMOUSEMOVE | WM_CANCELMODE | WM_MOUSEMOVE => {
            if HOVER.replace(0) != 0 || PRESSED.get() != 0 {
                PRESSED.set(0);
                InvalidateRect(hwnd, std::ptr::null(), 0);
            }
        }
        WM_NCLBUTTONDOWN if matches!(w as u32, HTMAXBUTTON | HTCLOSE | HTMINBUTTON) => {
            PRESSED.set(w as u32);
            InvalidateRect(hwnd, std::ptr::null(), 0);
            return 0;
        }
        WM_NCLBUTTONUP if matches!(w as u32, HTMAXBUTTON | HTCLOSE | HTMINBUTTON) => {
            if PRESSED.replace(0) == w as u32 {
                match w as u32 {
                    HTCLOSE => {
                        PostMessageW(hwnd, WM_CLOSE, 0, 0);
                    }
                    HTMINBUTTON => {
                        ShowWindow(hwnd, SW_MINIMIZE);
                    }
                    _ => {
                        ShowWindow(
                            hwnd,
                            if IsZoomed(hwnd) != 0 {
                                SW_RESTORE
                            } else {
                                SW_MAXIMIZE
                            },
                        );
                    }
                }
            }
            InvalidateRect(hwnd, std::ptr::null(), 0);
            return 0;
        }
        WM_NCDESTROY => {
            RemoveWindowSubclass(hwnd, Some(proc), id);
            NATIVE.set(false);
        }
        _ => {}
    }
    DefSubclassProc(hwnd, msg, w, l)
}

pub fn header(ctx: &Context, title: &str, background: Color32, tray: bool) {
    SCALE.set(ctx.pixels_per_point());
    let c = palette(ctx);
    TopBottomPanel::top("caption")
        .exact_height(HEADER)
        .resizable(false)
        .show_separator_line(false)
        .frame(Frame::NONE.fill(background))
        .show(ctx, |ui| {
            let r = ui.max_rect();
            ui.painter().text(
                r.left_center() + vec2(24., 5.),
                Align2::LEFT_CENTER,
                title,
                TextStyle::Heading.resolve(ui.style()),
                c.text,
            );
            if !NATIVE.get() {
                return;
            }
            let maximized = ctx.input(|i| i.viewport().maximized.unwrap_or(false));
            for (i, glyph) in [
                "\u{e8bb}",
                if maximized { "\u{e923}" } else { "\u{e922}" },
                "\u{e921}",
            ]
            .iter()
            .enumerate()
            {
                let rect = Rect::from_min_size(
                    r.right_top() - vec2(BUTTON * (i + 1) as f32, 0.),
                    vec2(BUTTON, HEIGHT),
                );
                let response = ui.interact(rect, ui.id().with(i), Sense::click());
                let code = [HTCLOSE, HTMAXBUTTON, HTMINBUTTON][i];
                let hover = HOVER.get() == code || response.hovered();
                let pressed = PRESSED.get() == code || response.is_pointer_button_down_on();
                if hover || pressed {
                    let bg = if i == 0 {
                        Color32::from_rgb(196, 43, 28)
                    } else {
                        c.text.gamma_multiply(if pressed { 0.14 } else { 0.08 })
                    };
                    ui.painter().rect_filled(rect, 0, bg);
                }
                ui.painter().text(
                    rect.center(),
                    Align2::CENTER_CENTER,
                    *glyph,
                    FontId::proportional(11.),
                    if i == 0 && hover {
                        Color32::WHITE
                    } else {
                        c.text
                    },
                );
                if response.clicked() {
                    ctx.send_viewport_cmd(match i {
                        0 if tray => ViewportCommand::Visible(false),
                        0 => ViewportCommand::Close,
                        1 => ViewportCommand::Maximized(!maximized),
                        _ => ViewportCommand::Minimized(true),
                    });
                }
            }
        });
}

#[test]
fn hit_targets() {
    for zoom in [false, true] {
        assert_eq!(hit(30., 25., 1000., 700., zoom), HTCAPTION);
        assert_eq!(hit(930., 16., 1000., 700., zoom), HTMAXBUTTON);
        assert_eq!(hit(880., 16., 1000., 700., zoom), HTMINBUTTON);
        assert_eq!(hit(980., 16., 1000., 700., zoom), HTCLOSE);
        assert_eq!(hit(400., 80., 1000., 700., zoom), HTCLIENT);
        assert_eq!(
            hit(1., 699., 1000., 700., zoom),
            if zoom { HTCLIENT } else { HTBOTTOMLEFT }
        );
    }
}
