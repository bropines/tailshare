use crate::locale::tr;
use std::os::windows::ffi::OsStrExt;
use windows_sys::{
    core::w,
    Win32::{Foundation::ERROR_FILE_NOT_FOUND, System::Registry::*},
};

#[cfg(not(test))]
const KEY: *const u16 = w!("Software\\Microsoft\\Windows\\CurrentVersion\\Run");
#[cfg(not(test))]
const NAME: *const u16 = w!("TailShare");

fn command() -> Option<Vec<u16>> {
    let exe = std::env::current_exe()
        .ok()?
        .with_file_name("tailshare.exe");
    let cmd: Vec<_> = [34]
        .into_iter()
        .chain(exe.as_os_str().encode_wide())
        .chain("\" --tray\0".encode_utf16())
        .collect();
    (cmd.len() <= 260).then_some(cmd)
}

// Never remove or replace a registration belonging to a different copy.
fn state(cmd: &[u16]) -> Option<bool> {
    let mut data = [0u16; 261];
    let mut size = std::mem::size_of_val(&data) as u32;
    let rc = unsafe {
        RegGetValueW(
            HKEY_CURRENT_USER,
            KEY,
            NAME,
            RRF_RT_REG_SZ,
            std::ptr::null_mut(),
            data.as_mut_ptr().cast(),
            &mut size,
        )
    };
    match rc {
        ERROR_FILE_NOT_FOUND => Some(false),
        0 if data.get(..size as usize / 2) == Some(cmd) => Some(true),
        _ => None,
    }
}
fn change(enable: bool) -> bool {
    let Some(cmd) = command() else { return false };
    if state(&cmd) != Some(!enable) {
        return false;
    }
    unsafe {
        if enable {
            RegSetKeyValueW(
                HKEY_CURRENT_USER,
                KEY,
                NAME,
                REG_SZ,
                cmd.as_ptr().cast(),
                (cmd.len() * 2) as u32,
            ) == 0
        } else {
            RegDeleteKeyValueW(HKEY_CURRENT_USER, KEY, NAME) == 0
        }
    }
}

#[derive(Default)]
pub struct Startup {
    menu: crate::start_menu::StartMenu,
    enabled: Option<bool>,
    failed: bool,
}
impl Startup {
    pub fn settings(&mut self, ui: &mut eframe::egui::Ui) {
        ui.set_width(ui.available_width());
        ui.horizontal(|ui| crate::style::section(ui, "\u{e7e8}", tr("Запуск", "Startup")));
        if crate::portable().is_some() {
            ui.label(tr(
                "Переносная версия хранит данные рядом с EXE. Автозапуск доступен после установки.",
                "Portable data is stored beside the EXE. Install TailShare to enable startup.",
            ));
            return;
        }
        if self.enabled.is_none() {
            self.enabled = command().and_then(|cmd| state(&cmd));
        }
        let mut enabled = self.enabled.unwrap_or(false);
        if ui
            .add_enabled(
                self.enabled.is_some(),
                eframe::egui::Checkbox::new(
                    &mut enabled,
                    tr(
                        "Запускать в трее при входе в Windows",
                        "Start in the tray when I sign in to Windows",
                    ),
                ),
            )
            .changed()
        {
            self.failed = !change(enabled);
            self.enabled = command().and_then(|cmd| state(&cmd));
        }
        self.menu.settings(ui);
        if self.failed || self.enabled.is_none() {
            ui.label(tr(
                "Проверьте автозапуск TailShare в Windows или другую установленную копию.",
                "Check Windows startup settings or another TailShare installation.",
            ));
        }
    }
}

// Exercise the registry round trip without ever registering a startup app.
#[cfg(test)]
const KEY: *const u16 = w!("Software");
#[cfg(test)]
const NAME: *const u16 = w!("TailShare-Startup-Test-CAF61709-BE8E-4F60-878F-FA96CB27D251");
#[test]
fn startup_round_trip() {
    let cmd = command().unwrap();
    assert!(String::from_utf16_lossy(&cmd).ends_with("tailshare.exe\" --tray\0"));
    assert_eq!(state(&cmd), Some(false));
    assert!(change(true));
    let enabled = state(&cmd);
    let foreign = state(&[0]);
    assert!(change(false));
    assert_eq!(enabled, Some(true));
    assert_eq!(foreign, None);
    assert_eq!(state(&cmd), Some(false));
}
