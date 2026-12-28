//! Windows notification area. The shell thread owns all Win32 resources.
//! Only typed actions are forwarded to the GUI thread.
use eframe::egui;

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum TrayAction {
    Show,
    WebOpen,
    WebStop,
    Exit,
}

/// Native window icon. Also used for the tray without a temporary .ico file.
pub fn app_icon() -> egui::IconData {
    let mut rgba = Vec::with_capacity(32 * 32 * 4);
    for y in 0_i32..32 {
        for x in 0_i32..32 {
            let dx = (7 - x).max(x - 24).max(0);
            let dy = (7 - y).max(y - 24).max(0);
            let (a, b) = if y < 16 { (x, y) } else { (31 - x, 31 - y) };
            let arrow = (6..=24).contains(&a) && (9..=11).contains(&b)
                || (18..=25).contains(&a)
                    && (4..=15).contains(&b)
                    && ((13..=16).contains(&(a - b)) || (33..=36).contains(&(a + b)));
            let color = if dx * dx + dy * dy > 49 {
                [0, 0, 0, 0]
            } else if !arrow {
                [6, 115, 104, 255]
            } else if y < 16 {
                [255, 255, 255, 255]
            } else {
                [103, 226, 201, 255]
            };
            rgba.extend_from_slice(&color);
        }
    }
    egui::IconData {
        rgba,
        width: 32,
        height: 32,
    }
}

#[cfg(not(windows))]
pub struct Tray;

#[cfg(not(windows))]
impl Tray {
    pub fn for_window(_: &eframe::CreationContext<'_>) -> Result<Self, String> {
        Err("Трей доступен в Windows".into())
    }
    pub fn new(_: egui::Context) -> Result<Self, String> {
        Err("Трей доступен в Windows".into())
    }
    pub fn poll(&self) -> Option<TrayAction> {
        None
    }
    pub fn notify(&self, _title: &str, _message: &str) {}
}

#[cfg(windows)]
pub use native::{refresh_hidden, wake_window, Tray};

#[cfg(not(windows))]
pub fn refresh_hidden() {}

#[cfg(not(windows))]
pub fn wake_window() {}

#[cfg(windows)]
mod native {
    use super::{app_icon, egui, TrayAction};
    use std::{
        cell::Cell,
        mem::{size_of, zeroed},
        ptr::{null, null_mut},
        sync::mpsc::{self, Receiver, SyncSender},
        thread::{self, JoinHandle},
    };
    use windows_sys::{
        core::w,
        Win32::{
            Foundation::{HWND, LPARAM, LRESULT, POINT, WPARAM},
            System::LibraryLoader::GetModuleHandleW,
            UI::{Shell::*, WindowsAndMessaging::*},
        },
    };

    use std::sync::atomic::{AtomicUsize, Ordering};
    static MAIN_WINDOW: AtomicUsize = AtomicUsize::new(0);

    fn main_window() -> Option<HWND> {
        let hwnd = MAIN_WINDOW.load(Ordering::Acquire) as HWND;
        if hwnd.is_null() {
            return None;
        }
        let mut pid = 0;
        unsafe {
            GetWindowThreadProcessId(hwnd, &mut pid);
        }
        (pid == std::process::id()).then_some(hwnd)
    }

    /// Keep processing queued events (including notifications) while hidden.
    /// Winit's standard invalidation doesn't deliver paints to hidden windows.
    pub fn refresh_hidden() {
        let Some(hwnd) = main_window() else { return };
        unsafe {
            if IsWindowVisible(hwnd) == 0 || IsIconic(hwnd) != 0 {
                PostMessageW(hwnd, WM_PAINT, 0, 0);
            }
        }
    }

    /// Hidden windows cannot rely on eframe redraws to resume polling.
    /// Avoid blocking the caller (a tray or IPC worker) on the UI thread.
    pub fn wake_window() {
        let Some(hwnd) = main_window() else { return };
        unsafe {
            if IsIconic(hwnd) != 0 {
                ShowWindowAsync(hwnd, SW_RESTORE);
            } else if IsWindowVisible(hwnd) == 0 {
                ShowWindowAsync(hwnd, SW_SHOW);
            }
        }
    }

    const SHELL_EVENT: u32 = WM_APP + 10;
    const ACTION: u32 = WM_APP + 11;
    const RESTORE: u32 = WM_APP + 12;
    const NOTIFY: u32 = WM_APP + 13;
    const STOP: u32 = WM_APP + 14;
    const KEY_SELECT: u32 = NIN_SELECT | 1;
    thread_local! {static TASKBAR: Cell<u32> = const { Cell::new(0) };}

    struct Notice {
        title: [u16; 64],
        message: [u16; 256],
    }
    fn wide<const N: usize>(text: &str) -> [u16; N] {
        let mut out = [0; N];
        let mut pos = 0;
        for c in text.chars().take_while(|c| *c != '\0') {
            if pos + c.len_utf16() >= N {
                break;
            }
            pos += c.encode_utf16(&mut out[pos..]).len();
        }
        out
    }

    pub struct Tray {
        hwnd: usize,
        actions: Receiver<TrayAction>,
        notices: SyncSender<Notice>,
        worker: Option<JoinHandle<()>>,
    }
    impl Tray {
        pub fn for_window(cc: &eframe::CreationContext<'_>) -> Result<Self, String> {
            use raw_window_handle::{HasWindowHandle, RawWindowHandle};
            let handle = cc.window_handle().map_err(|e| e.to_string())?;
            let RawWindowHandle::Win32(win) = handle.as_raw() else {
                return Err("Не удалось определить окно TailShare".into());
            };
            let tray = Self::new(cc.egui_ctx.clone())?;
            MAIN_WINDOW.store(win.hwnd.get() as usize, Ordering::Release);
            Ok(tray)
        }
        pub fn new(ctx: egui::Context) -> Result<Self, String> {
            let (ready, rx) = mpsc::sync_channel(1);
            let (sender, actions) = mpsc::sync_channel(8);
            let (notices, incoming) = mpsc::sync_channel(2);
            let worker = thread::Builder::new()
                .name("tailshare-tray".into())
                .spawn(move || {
                    let shell = match ShellWindow::open() {
                        Ok(shell) => shell,
                        Err(error) => {
                            let _ = ready.send(Err(error));
                            return;
                        }
                    };
                    if ready.send(Ok(shell.hwnd as usize)).is_err() {
                        return;
                    }
                    shell.run(ctx, sender, incoming);
                })
                .map_err(|e| e.to_string())?;
            let hwnd = rx.recv().map_err(|e| e.to_string())??;
            Ok(Self {
                hwnd,
                actions,
                notices,
                worker: Some(worker),
            })
        }
        pub fn poll(&self) -> Option<TrayAction> {
            self.actions.try_recv().ok()
        }

        /// Supply generic UI strings only. Keep clipboard data, filenames
        /// and peer details out of the system notification history.
        pub fn notify(&self, title: &str, message: &str) {
            let notice = Notice {
                title: wide(title),
                message: wide(message),
            };
            if self.notices.try_send(notice).is_ok() {
                // No pointers cross the window message boundary.
                unsafe {
                    PostMessageW(self.hwnd as HWND, NOTIFY, 0, 0);
                }
            }
        }
    }
    impl Drop for Tray {
        fn drop(&mut self) {
            MAIN_WINDOW.store(0, Ordering::Release);
            if let Some(worker) = self.worker.take() {
                // Close any active popup, then release the icon on its own thread.
                if !worker.is_finished() {
                    unsafe {
                        PostMessageW(self.hwnd as HWND, WM_CANCELMODE, 0, 0);
                        if PostMessageW(self.hwnd as HWND, STOP, 0, 0) == 0 {
                            return;
                        }
                    }
                }
                let _ = worker.join();
            }
        }
    }

    // Shell callbacks and TaskbarCreated may be sent synchronously. Forward
    // them to the owning message loop to avoid re-entrant mutation of state.
    unsafe extern "system" fn wnd_proc(hwnd: HWND, msg: u32, w: WPARAM, l: LPARAM) -> LRESULT {
        match msg {
            SHELL_EVENT => {
                PostMessageW(hwnd, ACTION, w, l);
                0
            }
            m if m != 0 && m == TASKBAR.get() => {
                PostMessageW(hwnd, RESTORE, 0, 0);
                0
            }
            STOP => {
                EndMenu();
                PostQuitMessage(0);
                0
            }
            // The main window owns app shutdown. A broadcast WM_CLOSE
            // must not remove the only way to restore a hidden main window.
            WM_CLOSE => 0,
            WM_DESTROY => {
                PostQuitMessage(0);
                0
            }
            _ => DefWindowProcW(hwnd, msg, w, l),
        }
    }

    struct ShellWindow {
        hwnd: HWND,
        icon: HICON,
    }
    impl ShellWindow {
        fn open() -> Result<Self, String> {
            // The thread creates an invisible top-level window rather than
            // HWND_MESSAGE so it also receives Explorer restart broadcasts.
            unsafe {
                let instance = GetModuleHandleW(null());
                let class = WNDCLASSW {
                    hInstance: instance,
                    lpfnWndProc: Some(wnd_proc),
                    lpszClassName: w!("TailShareRustTray"),
                    ..zeroed()
                };
                if RegisterClassW(&class) == 0 {
                    return Err("Не удалось создать класс окна трея".into());
                }
                TASKBAR.set(RegisterWindowMessageW(w!("TaskbarCreated")));
                let hwnd = CreateWindowExW(
                    WS_EX_TOOLWINDOW,
                    class.lpszClassName,
                    w!("TailShare"),
                    WS_POPUP,
                    0,
                    0,
                    0,
                    0,
                    null_mut(),
                    null_mut(),
                    instance,
                    null(),
                );
                let mut shell = Self {
                    hwnd,
                    icon: null_mut(),
                };
                if hwnd.is_null() {
                    return Err("Не удалось создать окно трея".into());
                }
                let mut pixels = app_icon().rgba;
                for pixel in pixels.chunks_exact_mut(4) {
                    pixel.swap(0, 2);
                }
                shell.icon = CreateIcon(
                    instance,
                    32,
                    32,
                    1,
                    32,
                    [0_u8; 128].as_ptr(),
                    pixels.as_ptr(),
                );
                if shell.icon.is_null() || !shell.install() {
                    return Err("Не удалось добавить значок в трей".into());
                }
                Ok(shell)
            }
        }
        fn data(&self) -> NOTIFYICONDATAW {
            NOTIFYICONDATAW {
                cbSize: size_of::<NOTIFYICONDATAW>() as u32,
                hWnd: self.hwnd,
                uID: 1,
                ..unsafe { zeroed() }
            }
        }
        fn install(&self) -> bool {
            let mut data = self.data();
            data.uFlags = NIF_MESSAGE | NIF_TIP | NIF_ICON | NIF_SHOWTIP;
            data.uCallbackMessage = SHELL_EVENT;
            data.szTip = wide("TailShare");
            data.hIcon = self.icon;
            unsafe {
                if Shell_NotifyIconW(NIM_ADD, &data) == 0 {
                    return false;
                }
                data.Anonymous.uVersion = NOTIFYICON_VERSION_4;
                Shell_NotifyIconW(NIM_SETVERSION, &data) != 0
            }
        }
        fn popup(&self, w: WPARAM) -> Option<TrayAction> {
            unsafe {
                let menu = CreatePopupMenu();
                if menu.is_null() {
                    return Some(TrayAction::Show);
                }
                AppendMenuW(menu, MF_STRING, 1, w!("Открыть TailShare"));
                AppendMenuW(menu, MF_STRING, 3, w!("Открыть в браузере"));
                AppendMenuW(menu, MF_STRING, 4, w!("Остановить веб-интерфейс"));
                AppendMenuW(menu, MF_SEPARATOR, 0, null());
                AppendMenuW(menu, MF_STRING, 2, w!("Выйти"));
                SetMenuDefaultItem(menu, 1, 0);
                let mut at = POINT {
                    x: w as i16 as i32,
                    y: (w >> 16) as i16 as i32,
                };
                if at.x == -1 && at.y == -1 {
                    GetCursorPos(&mut at);
                }
                SetForegroundWindow(self.hwnd);
                let selected = TrackPopupMenu(
                    menu,
                    TPM_RETURNCMD | TPM_NONOTIFY | TPM_RIGHTBUTTON,
                    at.x,
                    at.y,
                    0,
                    self.hwnd,
                    null(),
                );
                PostMessageW(self.hwnd, WM_NULL, 0, 0);
                DestroyMenu(menu);
                match selected {
                    1 => Some(TrayAction::Show),
                    2 => Some(TrayAction::Exit),
                    3 => Some(TrayAction::WebOpen),
                    4 => Some(TrayAction::WebStop),
                    _ => None,
                }
            }
        }
        fn run(
            &self,
            ctx: egui::Context,
            actions: SyncSender<TrayAction>,
            notices: Receiver<Notice>,
        ) {
            let mut msg: MSG = unsafe { zeroed() };
            while unsafe { GetMessageW(&mut msg, null_mut(), 0, 0) } > 0 {
                let action = match msg.message {
                    ACTION => match msg.lParam as u32 & 0xffff {
                        NIN_SELECT | KEY_SELECT | NIN_BALLOONUSERCLICK => Some(TrayAction::Show),
                        WM_CONTEXTMENU => self.popup(msg.wParam),
                        _ => None,
                    },
                    RESTORE => {
                        if self.install() {
                            None
                        } else {
                            Some(TrayAction::Show)
                        }
                    }
                    NOTIFY => {
                        if let Ok(notice) = notices.try_recv() {
                            let mut data = self.data();
                            data.uFlags = NIF_INFO | NIF_REALTIME;
                            data.dwInfoFlags = NIIF_INFO | NIIF_RESPECT_QUIET_TIME | NIIF_NOSOUND;
                            data.szInfoTitle = notice.title;
                            data.szInfo = notice.message;
                            unsafe {
                                Shell_NotifyIconW(NIM_MODIFY, &data);
                            }
                        }
                        None
                    }
                    _ => {
                        unsafe {
                            DispatchMessageW(&msg);
                        }
                        None
                    }
                };
                if let Some(a) = action {
                    if actions.try_send(a).is_ok() {
                        if matches!(a, TrayAction::WebOpen | TrayAction::WebStop) {
                            refresh_hidden()
                        } else {
                            wake_window();
                        }
                        ctx.request_repaint();
                    }
                }
            }
        }
    }
    impl Drop for ShellWindow {
        fn drop(&mut self) {
            unsafe {
                if !self.hwnd.is_null() {
                    Shell_NotifyIconW(NIM_DELETE, &self.data());
                    DestroyWindow(self.hwnd);
                }
                if !self.icon.is_null() {
                    DestroyIcon(self.icon);
                }
                UnregisterClassW(w!("TailShareRustTray"), GetModuleHandleW(null()));
            }
        }
    }

    #[cfg(test)]
    mod tests {
        use super::*;
        #[test]
        #[ignore = "requires an interactive Windows Explorer session"]
        fn tray_lifecycle_and_callbacks() {
            for _ in 0..2 {
                let tray = Tray::new(egui::Context::default()).unwrap();
                for event in [NIN_SELECT, KEY_SELECT, NIN_BALLOONUSERCLICK] {
                    let callback = ((1_u32 << 16) | event) as LPARAM;
                    assert_ne!(
                        unsafe { PostMessageW(tray.hwnd as HWND, SHELL_EVENT, 0, callback) },
                        0
                    );
                    assert_eq!(
                        tray.actions.recv_timeout(std::time::Duration::from_secs(3)),
                        Ok(TrayAction::Show)
                    );
                }
                let hwnd = tray.hwnd as HWND;
                drop(tray);
                assert_eq!(unsafe { IsWindow(hwnd) }, 0);
            }
        }

        #[test]
        fn strings_terminate_and_keep_surrogate_pairs() {
            assert_eq!(wide::<3>("A🌱"), [65, 0, 0]);
            assert_eq!(wide::<4>("A🌱B"), [65, 0xD83C, 0xDF31, 0]);
            assert_eq!(wide::<4>("a\0b"), [97, 0, 0, 0]);
        }
    }
}
