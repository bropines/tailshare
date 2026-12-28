//! Keep Windows' popup tracking, keyboard navigation and dismissal. Only the
//! painting changes. No caller-supplied pointers are stored in the menu.
use super::{TrayAction, TrayState};
use crate::locale::tr;

struct Row {
    label: String,
    action: Option<TrayAction>,
}

fn rows(state: TrayState) -> Vec<Row> {
    use TrayAction::*;
    let mut items = vec![Row {
        label: format!("TailShare · {}", state.activity.label()),
        action: None,
    }];
    let mut add = |label: &str, action| {
        items.push(Row {
            label: label.to_owned(),
            action,
        })
    };
    add("", None);
    add(tr("&Открыть TailShare", "&Open TailShare"), Some(Show));
    add(tr("&Входящие", "&Inbox"), Some(Inbox));
    add(tr("&Настройки", "&Settings"), Some(Settings));
    add("", None);
    add(
        tr("Открыть в &браузере", "Open in &browser"),
        state.tailscale.then_some(WebOpen),
    );
    if state.web {
        add(
            tr("Остановить веб-&интерфейс", "Stop &web UI"),
            Some(WebStop),
        );
    }
    add("", None);
    add(tr("В&ыйти", "E&xit"), Some(Exit));
    items
}

fn mnemonic(items: &[Row], key: char) -> Option<usize> {
    items.iter().position(|row| {
        row.action.is_some()
            && row
                .label
                .split_once('&')
                .and_then(|(_, tail)| tail.chars().next())
                .is_some_and(|c| c.to_lowercase().eq(key.to_lowercase()))
    })
}

fn px(dpi: u32, dip: i32) -> i32 {
    (dip * dpi as i32 + 48) / 96
}

#[derive(Clone, Copy)]
struct Colors {
    background: u32,
    text: u32,
    muted: u32,
    selected: u32,
    divider: u32,
}

fn colors(dark: bool) -> Colors {
    // All values are grayscale COLORREFs.
    if dark {
        Colors {
            background: 0x181818,
            text: 0xfafafa,
            muted: 0xb4b4b4,
            selected: 0x393939,
            divider: 0x414141,
        }
    } else {
        Colors {
            background: 0xfafafa,
            text: 0x181818,
            muted: 0x646464,
            selected: 0xe6e6e6,
            divider: 0xdddddd,
        }
    }
}

#[cfg(windows)]
pub(super) use native::{handle, popup};

#[cfg(windows)]
mod native {
    use super::*;
    use std::{
        cell::RefCell,
        mem::{size_of, zeroed},
        ptr::{null, null_mut},
        sync::atomic::Ordering,
    };
    use windows_sys::Win32::{
        Foundation::{HWND, LPARAM, LRESULT, POINT, RECT, WPARAM},
        Graphics::Gdi::*,
        UI::{
            Accessibility::{HCF_HIGHCONTRASTON, HIGHCONTRASTW},
            Controls::{DRAWITEMSTRUCT, MEASUREITEMSTRUCT, ODS_NOACCEL, ODS_SELECTED, ODT_MENU},
            HiDpi::{GetDpiForMonitor, SystemParametersInfoForDpi, MDT_EFFECTIVE_DPI},
            Shell::{Shell_NotifyIconGetRect, NOTIFYICONIDENTIFIER},
            WindowsAndMessaging::*,
        },
    };

    // Only owned fonts and brushes use this wrapper, never stock objects.
    struct Gdi(HGDIOBJ);
    impl Gdi {
        fn owned(handle: HGDIOBJ) -> Option<Self> {
            (!handle.is_null()).then(|| Self(handle))
        }
    }
    impl Drop for Gdi {
        fn drop(&mut self) {
            unsafe {
                DeleteObject(self.0);
            }
        }
    }

    struct Paint {
        dpi: u32,
        colors: Colors,
        background: Gdi,
        font: Gdi,
        bold: Gdi,
        width: u32,
        height: u32,
    }

    impl Paint {
        unsafe fn new(at: POINT, items: &[Row], dark: bool) -> Option<Self> {
            // Respect Windows accessibility settings, also falling back to
            // a native menu on any setup failure.
            let mut hc: HIGHCONTRASTW = zeroed();
            hc.cbSize = size_of::<HIGHCONTRASTW>() as u32;
            if SystemParametersInfoW(
                SPI_GETHIGHCONTRAST,
                hc.cbSize,
                (&mut hc as *mut HIGHCONTRASTW).cast(),
                0,
            ) == 0
                || hc.dwFlags & HCF_HIGHCONTRASTON != 0
            {
                return None;
            }
            let monitor = MonitorFromPoint(at, MONITOR_DEFAULTTONEAREST);
            let (mut dpi, mut y) = (0, 0);
            if GetDpiForMonitor(monitor, MDT_EFFECTIVE_DPI, &mut dpi, &mut y) < 0 || dpi == 0 {
                return None;
            }
            let mut metrics: NONCLIENTMETRICSW = zeroed();
            metrics.cbSize = size_of::<NONCLIENTMETRICSW>() as u32;
            if SystemParametersInfoForDpi(
                SPI_GETNONCLIENTMETRICS,
                metrics.cbSize,
                (&mut metrics as *mut NONCLIENTMETRICSW).cast(),
                0,
                dpi,
            ) == 0
            {
                return None;
            }
            let mut face = metrics.lfMenuFont;
            let font = Gdi::owned(CreateFontIndirectW(&face))?;
            face.lfWeight = face.lfWeight.max(FW_SEMIBOLD as i32);
            let bold = Gdi::owned(CreateFontIndirectW(&face))?;
            let colors = colors(dark);
            let background = Gdi::owned(CreateSolidBrush(colors.background))?;
            let dc = GetDC(null_mut());
            if dc.is_null() {
                return None;
            }
            let old = SelectObject(dc, bold.0);
            let (mut width, mut height) = (px(dpi, 208), px(dpi, 34));
            for row in items {
                if row.label.is_empty() {
                    continue;
                }
                let mut bounds: RECT = zeroed();
                let text = super::super::native::wide::<128>(&row.label);
                DrawTextW(
                    dc,
                    text.as_ptr(),
                    -1,
                    &mut bounds,
                    DT_CALCRECT | DT_SINGLELINE,
                );
                width = width.max(bounds.right + px(dpi, 40));
                height = height.max(bounds.bottom + px(dpi, 12));
            }
            SelectObject(dc, old);
            ReleaseDC(null_mut(), dc);
            Some(Self {
                dpi,
                colors,
                background,
                font,
                bold,
                width: width as u32,
                height: height as u32,
            })
        }

        unsafe fn draw(&self, item: &DRAWITEMSTRUCT, row: &Row) {
            let dc = item.hDC;
            let saved = SaveDC(dc);
            if saved == 0 {
                return;
            }
            let p = |v| px(self.dpi, v);
            let mut r = item.rcItem;
            FillRect(dc, &r, self.background.0);
            let c = self.colors;
            let brush = GetStockObject(DC_BRUSH);
            if row.label.is_empty() {
                r.left += p(10);
                r.right -= p(10);
                r.top = (r.top + r.bottom) / 2;
                r.bottom = r.top + p(1);
                SetDCBrushColor(dc, c.divider);
                FillRect(dc, &r, brush);
            } else {
                if row.action.is_some() && item.itemState & ODS_SELECTED != 0 {
                    SelectObject(dc, brush);
                    SelectObject(dc, GetStockObject(NULL_PEN));
                    SetDCBrushColor(dc, c.selected);
                    RoundRect(
                        dc,
                        r.left + p(4),
                        r.top + p(1),
                        r.right - p(4),
                        r.bottom - p(1),
                        p(8),
                        p(8),
                    );
                }
                SelectObject(
                    dc,
                    if row.action == Some(TrayAction::Show) {
                        self.bold.0
                    } else {
                        self.font.0
                    },
                );
                SetBkMode(dc, TRANSPARENT as i32);
                SetTextColor(
                    dc,
                    if row.action.is_none() {
                        c.muted
                    } else {
                        c.text
                    },
                );
                r.left += p(16);
                r.right -= p(12);
                let mut format = DT_SINGLELINE | DT_VCENTER | DT_END_ELLIPSIS;
                if item.itemState & ODS_NOACCEL != 0 {
                    format |= DT_HIDEPREFIX;
                }
                let text = super::super::native::wide::<128>(&row.label);
                DrawTextW(dc, text.as_ptr(), -1, &mut r, format);
            }
            RestoreDC(dc, saved);
        }
    }

    struct Menu {
        handle: HMENU,
        paint: Option<Paint>,
        items: Vec<Row>,
    }
    impl Drop for Menu {
        fn drop(&mut self) {
            // USER32 borrows the background brush until DestroyMenu.
            unsafe {
                DestroyMenu(self.handle);
            }
        }
    }

    impl Menu {
        unsafe fn new(items: Vec<Row>, at: POINT, dark: bool) -> Option<Self> {
            let handle = CreatePopupMenu();
            if handle.is_null() {
                return None;
            }
            let mut menu = Self {
                handle,
                paint: None,
                items,
            };
            if let Some(paint) = Paint::new(at, &menu.items, dark) {
                let info = MENUINFO {
                    cbSize: size_of::<MENUINFO>() as u32,
                    fMask: MIM_STYLE | MIM_BACKGROUND,
                    dwStyle: MNS_NOCHECK,
                    hbrBack: paint.background.0,
                    ..zeroed()
                };
                if SetMenuInfo(handle, &info) != 0 {
                    menu.paint = Some(paint);
                }
            }
            for (i, row) in menu.items.iter().enumerate() {
                // Keep names available to assistive technology even for owner-drawn rows.
                let mut text = super::super::native::wide::<128>(&row.label);
                let mut entry = MENUITEMINFOW {
                    cbSize: size_of::<MENUITEMINFOW>() as u32,
                    fMask: MIIM_ID | MIIM_FTYPE | MIIM_STATE | MIIM_STRING,
                    wID: i as u32 + 1,
                    fType: if menu.paint.is_some() {
                        MFT_OWNERDRAW
                    } else {
                        MFT_STRING
                    },
                    fState: if row.action.is_none() {
                        MFS_DISABLED
                    } else if row.action == Some(TrayAction::Show) {
                        MFS_DEFAULT
                    } else {
                        MFS_ENABLED
                    },
                    dwTypeData: text.as_mut_ptr(),
                    ..zeroed()
                };
                // Mark separators as such so arrow keys skip them even with custom painting.
                if row.label.is_empty() {
                    entry.fType |= MFT_SEPARATOR;
                    entry.fMask &= !MIIM_STRING;
                }
                if InsertMenuItemW(handle, i as u32, 1, &entry) == 0 {
                    return None;
                }
            }
            Some(menu)
        }
    }

    #[test]
    fn popup_owns_its_brush_and_restores_the_dc() {
        unsafe {
            for dark in [false, true] {
                let menu =
                    Menu::new(rows(TrayState::default()), POINT { x: 0, y: 0 }, dark).unwrap();
                let handle = menu.handle;
                assert_eq!(GetMenuItemCount(handle), menu.items.len() as i32);
                for (i, row) in menu.items.iter().enumerate() {
                    let mut entry = MENUITEMINFOW {
                        cbSize: size_of::<MENUITEMINFOW>() as u32,
                        fMask: MIIM_FTYPE | MIIM_STATE,
                        ..zeroed()
                    };
                    assert_ne!(GetMenuItemInfoW(handle, i as u32, 1, &mut entry), 0);
                    assert_eq!(entry.fType & MFT_SEPARATOR != 0, row.label.is_empty());
                    assert_eq!(entry.fState & MFS_DISABLED != 0, row.action.is_none());
                }
                // Windows controls its own palette in high contrast mode.
                if let Some(paint) = &menu.paint {
                    let screen = GetDC(null_mut());
                    let dc = CreateCompatibleDC(screen);
                    let bitmap = Gdi::owned(CreateCompatibleBitmap(
                        screen,
                        paint.width as i32,
                        paint.height as i32,
                    ))
                    .unwrap();
                    ReleaseDC(null_mut(), screen);
                    let old = SelectObject(dc, bitmap.0);
                    let original_font = GetCurrentObject(dc, OBJ_FONT as u32);
                    let original_brush = GetCurrentObject(dc, OBJ_BRUSH as u32);
                    let draw = DRAWITEMSTRUCT {
                        hDC: dc,
                        hwndItem: handle,
                        CtlType: ODT_MENU,
                        itemState: ODS_SELECTED,
                        rcItem: RECT {
                            left: 0,
                            top: 0,
                            right: paint.width as i32,
                            bottom: paint.height as i32,
                        },
                        ..zeroed()
                    };
                    let x = px(paint.dpi, 9);
                    let y = paint.height as i32 / 2;
                    paint.draw(&draw, &menu.items[2]);
                    let selected = GetPixel(dc, x, y);
                    paint.draw(&draw, &menu.items[0]);
                    let disabled = GetPixel(dc, x, y);
                    paint.draw(&draw, &menu.items[1]);
                    let divider = GetPixel(dc, paint.width as i32 / 2, y);
                    let restored_font = GetCurrentObject(dc, OBJ_FONT as u32);
                    let restored_brush = GetCurrentObject(dc, OBJ_BRUSH as u32);
                    SelectObject(dc, old);
                    DeleteDC(dc);
                    assert_eq!(original_font, restored_font);
                    assert_eq!(original_brush, restored_brush);
                    assert_eq!(selected, paint.colors.selected);
                    assert_eq!(disabled, paint.colors.background);
                    assert_eq!(divider, paint.colors.divider);
                }
                drop(menu);
                assert_eq!(IsMenu(handle), 0);
            }
        }
    }

    // Only the shell thread services these callbacks. Never store or dereference
    // an itemData pointer from an incoming menu notification.
    thread_local! { static ACTIVE: RefCell<Option<Menu>> = const { RefCell::new(None) }; }

    pub(in crate::shell) unsafe fn handle(msg: u32, w: WPARAM, l: LPARAM) -> Option<LRESULT> {
        ACTIVE.with(|active| {
            let slot = active.try_borrow().ok()?;
            let menu = slot.as_ref()?;
            let paint = menu.paint.as_ref()?;
            let row = |id: u32| menu.items.get(id.checked_sub(1)? as usize);
            match msg {
                WM_MEASUREITEM if w == 0 && l != 0 => {
                    let m = &mut *(l as *mut MEASUREITEMSTRUCT);
                    if m.CtlType != ODT_MENU {
                        return None;
                    }
                    m.itemHeight = if row(m.itemID)?.label.is_empty() {
                        px(paint.dpi, 9) as u32
                    } else {
                        paint.height
                    };
                    m.itemWidth = paint.width;
                    Some(1)
                }
                WM_DRAWITEM if w == 0 && l != 0 => {
                    let d = &*(l as *const DRAWITEMSTRUCT);
                    if d.CtlType != ODT_MENU || d.hwndItem != menu.handle {
                        return None;
                    }
                    paint.draw(d, row(d.itemID)?);
                    Some(1)
                }
                WM_MENUCHAR if l as HMENU == menu.handle => {
                    let i = mnemonic(&menu.items, char::from_u32(w as u32 & 0xffff)?)?;
                    Some(((MNC_EXECUTE << 16) | i as u32) as LRESULT)
                }
                _ => None,
            }
        })
    }

    pub(in crate::shell) fn popup(hwnd: HWND, w: WPARAM, state: TrayState) -> Option<TrayAction> {
        unsafe {
            let mut at = POINT {
                x: w as i16 as i32,
                y: (w >> 16) as i16 as i32,
            };
            if at.x == -1 && at.y == -1 {
                // A keyboard invocation should follow the icon, not the mouse.
                let id = NOTIFYICONIDENTIFIER {
                    cbSize: size_of::<NOTIFYICONIDENTIFIER>() as u32,
                    hWnd: hwnd,
                    uID: 1,
                    ..zeroed()
                };
                let mut rect = zeroed();
                if Shell_NotifyIconGetRect(&id, &mut rect) >= 0 {
                    at.x = (rect.left + rect.right) / 2;
                    at.y = (rect.top + rect.bottom) / 2;
                } else {
                    GetCursorPos(&mut at);
                }
            }
            let dark = super::super::DARK.load(Ordering::Acquire);
            let Some(menu) = Menu::new(rows(state), at, dark) else {
                return Some(TrayAction::Show);
            };
            let handle = menu.handle;
            ACTIVE.set(Some(menu));
            SetForegroundWindow(hwnd);
            let selected = TrackPopupMenu(
                handle,
                TPM_RETURNCMD | TPM_RIGHTBUTTON,
                at.x,
                at.y,
                0,
                hwnd,
                null(),
            );
            PostMessageW(hwnd, WM_NULL, 0, 0);
            let menu = ACTIVE.take()?;
            menu.items.get(selected.checked_sub(1)? as usize)?.action
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn disabled_items_cannot_be_triggered_by_keyboard() {
        for tailscale in [false, true] {
            for web in [false, true] {
                let items = rows(TrayState {
                    tailscale,
                    web,
                    ..Default::default()
                });
                let actions: Vec<_> = items.iter().filter_map(|row| row.action).collect();
                assert_eq!(actions.contains(&TrayAction::WebOpen), tailscale);
                assert_eq!(actions.contains(&TrayAction::WebStop), web);
                assert_eq!(actions.last(), Some(&TrayAction::Exit));
                assert_eq!(items.iter().filter(|row| row.label.is_empty()).count(), 3);
                for (i, row) in items.iter().enumerate() {
                    if let Some((_, tail)) = row.label.split_once('&') {
                        let key = tail.chars().next().unwrap();
                        let expected = row.action.map(|_| i);
                        assert_eq!(
                            mnemonic(&items, key.to_uppercase().next().unwrap()),
                            expected
                        );
                        assert_eq!(
                            mnemonic(&items, key.to_lowercase().next().unwrap()),
                            expected
                        );
                    } else {
                        assert!(row.action.is_none());
                    }
                }
            }
        }
        let russian = [Row {
            label: "&Открыть".into(),
            action: Some(TrayAction::Show),
        }];
        assert_eq!(mnemonic(&russian, 'о'), Some(0));
        assert_eq!(mnemonic(&russian, 'o'), None);
    }

    #[test]
    fn menu_contrast_and_scaling() {
        let luminance = |gray: u32| (((gray & 255) as f32 / 255. + 0.055) / 1.055).powf(2.4) + 0.05;
        for dark in [true, false] {
            let c = colors(dark);
            assert_eq!(c.background < c.text, dark);
            assert_ne!(c.divider, c.background);
            assert_ne!(c.selected, c.background);
            for (fg, bg) in [
                (c.text, c.background),
                (c.text, c.selected),
                (c.muted, c.background),
            ] {
                assert!(luminance(fg.max(bg)) / luminance(fg.min(bg)) >= 4.5);
            }
        }
        for (dpi, height) in [(96, 34), (120, 43), (144, 51), (192, 68), (288, 102)] {
            assert_eq!(px(dpi, 34), height);
            assert!(px(dpi, 1) >= 1);
            assert!(px(dpi, 9) < height);
        }
    }
}
