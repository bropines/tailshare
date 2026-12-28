//! Native Win32 tray menu. Windows owns layout, focus, shortcuts and drawing.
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

#[cfg(windows)]
pub(super) use native::popup;

#[cfg(windows)]
mod native {
    use super::*;
    use std::{
        mem::{size_of, zeroed},
        ptr::null,
        sync::atomic::Ordering,
    };
    use windows_sys::{
        core::{s, w},
        Win32::{
            Foundation::{HWND, POINT, WPARAM},
            System::LibraryLoader::*,
            UI::{
                Accessibility::{HCF_HIGHCONTRASTON, HIGHCONTRASTW},
                Shell::{Shell_NotifyIconGetRect, NOTIFYICONIDENTIFIER},
                WindowsAndMessaging::*,
            },
        },
    };

    // These UxTheme exports are optional and process-wide. Ordinal 135
    // had a different signature before Windows 10 1903. Only opt in while
    // tracking this popup, restoring the application's previous mode on exit.
    struct Theme {
        set: unsafe extern "system" fn(i32) -> i32,
        flush: unsafe extern "system" fn(),
        previous: i32,
    }
    impl Theme {
        unsafe fn enter(dark: bool) -> Option<Self> {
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
            let nt = GetModuleHandleW(w!("ntdll.dll"));
            let ux = GetModuleHandleW(w!("uxtheme.dll"));
            if nt.is_null() || ux.is_null() {
                return None;
            }
            let version: unsafe extern "system" fn(*mut u32, *mut u32, *mut u32) =
                std::mem::transmute(GetProcAddress(nt, s!("RtlGetNtVersionNumbers"))?);
            let (mut major, mut minor, mut build) = (0, 0, 0);
            version(&mut major, &mut minor, &mut build);
            if major != 10 || (build & 0xffff) < 18362 {
                return None;
            }
            let set: unsafe extern "system" fn(i32) -> i32 =
                std::mem::transmute(GetProcAddress(ux, 135usize as _)?);
            let flush: unsafe extern "system" fn() =
                std::mem::transmute(GetProcAddress(ux, 136usize as _)?);
            let previous = set(if dark { 2 } else { 3 });
            flush();
            Some(Self {
                set,
                flush,
                previous,
            })
        }
    }
    impl Drop for Theme {
        fn drop(&mut self) {
            unsafe {
                (self.set)(self.previous);
                (self.flush)()
            }
        }
    }
    struct Menu {
        handle: HMENU,
        items: Vec<Row>,
    }
    impl Drop for Menu {
        fn drop(&mut self) {
            unsafe {
                DestroyMenu(self.handle);
            }
        }
    }
    impl Menu {
        unsafe fn new(items: Vec<Row>) -> Option<Self> {
            let handle = CreatePopupMenu();
            if handle.is_null() {
                return None;
            }
            let menu = Self { handle, items };
            for (i, row) in menu.items.iter().enumerate() {
                let id = i + 1;
                let label: Vec<_> = row.label.encode_utf16().chain([0]).collect();
                let flags = if row.label.is_empty() {
                    MF_SEPARATOR
                } else if row.action.is_none() {
                    MF_GRAYED
                } else {
                    MF_STRING
                };
                if AppendMenuW(handle, flags, id, label.as_ptr()) == 0 {
                    return None;
                }
                if row.action == Some(TrayAction::Show) {
                    SetMenuDefaultItem(handle, id as u32, 0);
                }
            }
            Some(menu)
        }
    }
    #[test]
    fn standard_items_and_default_action() {
        unsafe {
            let m = Menu::new(rows(TrayState::default())).unwrap();
            assert_eq!(GetMenuItemCount(m.handle), m.items.len() as i32);
            assert_eq!(GetMenuDefaultItem(m.handle, 0, 0), 3);
            for (i, row) in m.items.iter().enumerate() {
                let flags = GetMenuState(m.handle, i as u32, MF_BYPOSITION);
                assert_eq!(flags & MF_OWNERDRAW, 0);
                assert_eq!(flags & MF_SEPARATOR != 0, row.label.is_empty());
                if !row.label.is_empty() {
                    assert_eq!(flags & MF_GRAYED != 0, row.action.is_none());
                }
            }
        }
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
            let _theme = Theme::enter(dark);
            let Some(menu) = Menu::new(rows(state)) else {
                return Some(TrayAction::Show);
            };
            let handle = menu.handle;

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
            }
        }
    }
}
