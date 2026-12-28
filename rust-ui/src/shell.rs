//! Windows notification area. The shell thread owns all Win32 resources.
//! Only typed actions are forwarded to the GUI thread.
use crate::locale::tr;
use eframe::egui;

#[cfg_attr(not(windows), allow(dead_code))]
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum TrayAction {
    Show,
    Inbox,
    Settings,
    WebOpen,
    WebStop,
    Exit,
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Activity {
    #[default]
    Offline,
    Ready,
    Transfer,
    Request,
}
#[cfg(windows)]
impl Activity {
    pub fn label(self) -> &'static str {
        match self {
            Self::Offline => tr("Нет подключения", "Not connected"),
            Self::Ready => tr("Готов к обмену", "Ready to share"),
            Self::Transfer => tr("Идёт передача", "Transfer in progress"),
            Self::Request => tr("Запрос на приём", "Incoming request"),
        }
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct TrayState {
    pub russian: bool,
    pub activity: Activity,
    pub web: bool,
    pub tailscale: bool,
}

/// Supersample the same pair of arrows as the sidebar at the target size.
/// Keep file, network and device names out of Explorer's icon cache.
fn icon(size: u32, activity: Activity) -> egui::IconData {
    let mut rgba = Vec::with_capacity((size * size * 4) as usize);
    for y in 0..size {
        for x in 0..size {
            let mut sum = [0_u32; 3];
            let mut coverage = 0;
            for dy in 0..4 {
                for dx in 0..4 {
                    let sample = |i: u32, d: u32| ((i * 4 + d) as f32 + 0.5) * 8. / size as f32;
                    let (u, v) = (sample(x, dx), sample(y, dy));
                    let distance = (u - 25.).hypot(v - 25.);
                    let shade = match activity {
                        Activity::Request => Some([255, 187, 37]),
                        Activity::Transfer => Some([54, 216, 135]),
                        Activity::Offline => Some([174, 181, 189]),
                        Activity::Ready => None,
                    };
                    let color = if let Some(badge) = shade.filter(|_| distance < 7.) {
                        if distance < 5.2 {
                            badge
                        } else {
                            [21, 38, 44]
                        }
                    } else {
                        if ((u - 16.).abs() - 8.)
                            .max(0.)
                            .hypot(((v - 16.).abs() - 8.).max(0.))
                            > 8.
                        {
                            continue;
                        }
                        let (a, b) = if v < 16. { (u, v) } else { (32. - u, 32. - v) };
                        let shaft = (6.0..=24.).contains(&a) && (b - 10.5).abs() < 1.65;
                        let head =
                            (17.0..=26.).contains(&a) && (a + (b - 10.5).abs() - 24.).abs() < 2.12;
                        if shaft || head {
                            if v < 16. {
                                [255, 255, 255]
                            } else {
                                [138, 249, 225]
                            }
                        } else {
                            let gradient = ((32. - v) * 0.95) as u32;
                            [4, 101 + gradient, 95 + gradient]
                        }
                    };
                    for i in 0..3 {
                        sum[i] += color[i];
                    }
                    coverage += 1;
                }
            }
            rgba.extend(sum.map(|n| (n / coverage.max(1)) as u8));
            rgba.push(((coverage * 255 + 8) / 16) as u8);
        }
    }
    egui::IconData {
        rgba,
        width: size,
        height: size,
    }
}
pub fn app_icon() -> egui::IconData {
    icon(64, Activity::Ready)
}

static STYLE_CHANGED: std::sync::atomic::AtomicBool = std::sync::atomic::AtomicBool::new(false);
pub fn appearance_changed() -> bool {
    STYLE_CHANGED.swap(false, std::sync::atomic::Ordering::AcqRel)
}

#[cfg(not(windows))]
pub struct Tray;

#[cfg(not(windows))]
impl Tray {
    pub fn for_window(_: &eframe::CreationContext<'_>) -> Result<Self, String> {
        Err(tr(
            "Трей доступен в Windows",
            "The system tray is available on Windows",
        )
        .into())
    }
    pub fn poll(&self) -> Option<TrayAction> {
        None
    }
    pub fn update(&mut self, _: TrayState) {}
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
    use super::{egui, icon, Activity, TrayAction, TrayState, STYLE_CHANGED};
    use crate::locale::tr;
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
            Graphics::Gdi::{
                CreateBitmap, CreateDIBSection, DeleteObject, BITMAPINFO, BITMAPINFOHEADER, BI_RGB,
                DIB_RGB_COLORS,
            },
            System::LibraryLoader::GetModuleHandleW,
            UI::{Shell::*, WindowsAndMessaging::*},
        },
    };

    use std::sync::{
        atomic::{AtomicUsize, Ordering},
        Arc, Mutex,
    };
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
    const STATUS: u32 = WM_APP + 15;
    const THEME: u32 = WM_APP + 16;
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
        state: TrayState,
        updates: Arc<Mutex<TrayState>>,
        worker: Option<JoinHandle<()>>,
    }
    impl Tray {
        pub fn for_window(cc: &eframe::CreationContext<'_>) -> Result<Self, String> {
            use raw_window_handle::{HasWindowHandle, RawWindowHandle};
            let handle = cc.window_handle().map_err(|e| e.to_string())?;
            let RawWindowHandle::Win32(win) = handle.as_raw() else {
                return Err(tr(
                    "Не удалось определить окно TailShare",
                    "Could not identify the TailShare window",
                )
                .into());
            };
            let tray = Self::new(cc.egui_ctx.clone())?;
            MAIN_WINDOW.store(win.hwnd.get() as usize, Ordering::Release);
            Ok(tray)
        }
        pub fn new(ctx: egui::Context) -> Result<Self, String> {
            let (ready, rx) = mpsc::sync_channel(1);
            let (sender, actions) = mpsc::sync_channel(8);
            let (notices, incoming) = mpsc::sync_channel(2);
            let updates = Arc::new(Mutex::new(TrayState::default()));
            let states = Arc::clone(&updates);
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
                    shell.run(ctx, sender, incoming, states);
                })
                .map_err(|e| e.to_string())?;
            let hwnd = rx.recv().map_err(|e| e.to_string())??;
            Ok(Self {
                hwnd,
                actions,
                notices,
                state: TrayState::default(),
                updates,
                worker: Some(worker),
            })
        }
        pub fn poll(&self) -> Option<TrayAction> {
            self.actions.try_recv().ok()
        }

        pub fn update(&mut self, state: TrayState) {
            if self.state == state {
                return;
            }
            // A native popup pumps its own message loop and can swallow a
            // queued update. Keep the latest state even if the menu stays
            // open across several transfers.
            *self.updates.lock().unwrap() = state;
            if unsafe { PostMessageW(self.hwnd as HWND, STATUS, 0, 0) } != 0 {
                self.state = state;
            }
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
            WM_SETTINGCHANGE | WM_THEMECHANGED | WM_DWMCOLORIZATIONCOLORCHANGED => {
                PostMessageW(hwnd, THEME, 0, 0);
                DefWindowProcW(hwnd, msg, w, l)
            }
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
        state: TrayState,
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
                    return Err(tr(
                        "Не удалось создать класс окна трея",
                        "Could not register the tray window class",
                    )
                    .into());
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
                    state: TrayState::default(),
                };
                if hwnd.is_null() {
                    return Err(tr(
                        "Не удалось создать окно трея",
                        "Could not create the tray window",
                    )
                    .into());
                }
                shell.icon = Self::render_icon(shell.state.activity);
                if shell.icon.is_null() || !shell.install() {
                    return Err(tr(
                        "Не удалось добавить значок в трей",
                        "Could not add the tray icon",
                    )
                    .into());
                }
                Ok(shell)
            }
        }
        fn render_icon(activity: Activity) -> HICON {
            unsafe {
                let size = GetSystemMetrics(SM_CXSMICON).clamp(16, 64);
                let mut pixels = icon(size as u32, activity).rgba;
                for p in pixels.chunks_exact_mut(4) {
                    p.swap(0, 2);
                    let alpha = p[3] as u16;
                    for c in &mut p[..3] {
                        *c = ((*c as u16 * alpha + 127) / 255) as u8;
                    }
                }
                // A top-down DIB keeps the activity badge at bottom right.
                // CreateIconIndirect copies the two temporary GDI objects.
                let info = BITMAPINFO {
                    bmiHeader: BITMAPINFOHEADER {
                        biSize: size_of::<BITMAPINFOHEADER>() as u32,
                        biWidth: size,
                        biHeight: -size,
                        biPlanes: 1,
                        biBitCount: 32,
                        biCompression: BI_RGB,
                        ..zeroed()
                    },
                    ..zeroed()
                };
                let mut bits = null_mut();
                let color =
                    CreateDIBSection(null_mut(), &info, DIB_RGB_COLORS, &mut bits, null_mut(), 0);
                if color.is_null() {
                    return null_mut();
                }
                let mask = CreateBitmap(size, size, 1, 1, null());
                if mask.is_null() || bits.is_null() {
                    DeleteObject(color);
                    if !mask.is_null() {
                        DeleteObject(mask);
                    }
                    return null_mut();
                }
                std::ptr::copy_nonoverlapping(pixels.as_ptr(), bits.cast(), pixels.len());
                let handle = CreateIconIndirect(&ICONINFO {
                    fIcon: 1,
                    hbmColor: color,
                    hbmMask: mask,
                    ..zeroed()
                });
                DeleteObject(color);
                DeleteObject(mask);
                handle
            }
        }
        fn tip(&self) -> [u16; 128] {
            wide(&format!(
                "TailShare · {}{}",
                self.state.activity.label(),
                if self.state.web {
                    tr(" · Веб-интерфейс включён", " · Web UI on")
                } else {
                    ""
                }
            ))
        }
        fn update_icon(&mut self, state: TrayState) {
            let changed = state.activity != self.state.activity;
            self.state = state;
            let mut data = self.data();
            data.uFlags = NIF_TIP | NIF_SHOWTIP;
            data.szTip = self.tip();
            if changed {
                let new_icon = Self::render_icon(state.activity);
                if !new_icon.is_null() {
                    data.uFlags |= NIF_ICON;
                    data.hIcon = new_icon;
                    unsafe {
                        DestroyIcon(std::mem::replace(&mut self.icon, new_icon));
                    }
                }
            }
            unsafe {
                Shell_NotifyIconW(NIM_MODIFY, &data);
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
            data.szTip = self.tip();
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
                let caption = wide::<96>(&format!("TailShare · {}", self.state.activity.label()));
                AppendMenuW(menu, MF_DISABLED | MF_GRAYED, 0, caption.as_ptr());
                AppendMenuW(menu, MF_SEPARATOR, 0, null());
                AppendMenuW(
                    menu,
                    MF_STRING,
                    1,
                    wide::<64>(tr("Открыть TailShare", "Open TailShare")).as_ptr(),
                );
                AppendMenuW(
                    menu,
                    MF_STRING,
                    5,
                    wide::<64>(tr("Входящие", "Inbox")).as_ptr(),
                );
                AppendMenuW(
                    menu,
                    MF_STRING,
                    6,
                    wide::<64>(tr("Настройки", "Settings")).as_ptr(),
                );
                AppendMenuW(menu, MF_SEPARATOR, 0, null());
                AppendMenuW(
                    menu,
                    if self.state.tailscale {
                        MF_STRING
                    } else {
                        MF_GRAYED
                    },
                    3,
                    wide::<64>(tr("Открыть в браузере", "Open in browser")).as_ptr(),
                );
                if self.state.web {
                    AppendMenuW(
                        menu,
                        MF_STRING,
                        4,
                        wide::<64>(tr("Остановить веб-интерфейс", "Stop web UI")).as_ptr(),
                    );
                }
                AppendMenuW(menu, MF_SEPARATOR, 0, null());
                AppendMenuW(menu, MF_STRING, 2, wide::<64>(tr("Выйти", "Exit")).as_ptr());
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
                    5 => Some(TrayAction::Inbox),
                    6 => Some(TrayAction::Settings),
                    _ => None,
                }
            }
        }
        fn run(
            mut self,
            ctx: egui::Context,
            actions: SyncSender<TrayAction>,
            notices: Receiver<Notice>,
            states: Arc<Mutex<TrayState>>,
        ) {
            let mut msg: MSG = unsafe { zeroed() };
            while unsafe { GetMessageW(&mut msg, null_mut(), 0, 0) } > 0 {
                let action = match msg.message {
                    ACTION => match msg.lParam as u32 & 0xffff {
                        NIN_SELECT | KEY_SELECT | NIN_BALLOONUSERCLICK => Some(TrayAction::Show),
                        WM_CONTEXTMENU => self.popup(msg.wParam),
                        _ => None,
                    },
                    STATUS => None,
                    THEME => {
                        STYLE_CHANGED.store(true, Ordering::Release);
                        ctx.request_repaint();
                        None
                    }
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
                let latest = *states.lock().unwrap();
                if self.state != latest {
                    self.update_icon(latest);
                }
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

#[cfg(test)]
mod icon_tests {
    use super::*;
    #[test]
    fn dpi_and_activity_badges() {
        for n in [16, 20, 24, 32, 48, 64] {
            let idle = icon(n, Activity::Ready);
            assert_eq!(idle.rgba.len(), (n * n * 4) as usize);
            assert!(idle.rgba.chunks_exact(4).any(|p| p[3] > 0 && p[3] < 255));
            for state in [Activity::Offline, Activity::Transfer, Activity::Request] {
                let badge = icon(n, state);
                assert_ne!(badge.rgba, idle.rgba);
                assert_eq!(&badge.rgba[..n as usize * 4], &idle.rgba[..n as usize * 4]);
            }
        }
    }
}
