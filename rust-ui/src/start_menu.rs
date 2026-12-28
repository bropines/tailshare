// The shortcut owns this preference. Changing it never changes the Run key.
use crate::locale::tr;
use std::{
    os::windows::fs::MetadataExt,
    path::{Path, PathBuf},
};
use windows::{
    core::{Interface, GUID, HSTRING, PROPVARIANT},
    Win32::{
        System::Com::*,
        UI::Shell::{
            PropertiesSystem::{IPropertyStore, PROPERTYKEY},
            *,
        },
    },
};

#[derive(Clone, Copy, PartialEq, Debug)]
enum State {
    Missing,
    Present(bool),
    Conflict,
}

fn read_string(buf: &[u16]) -> Option<String> {
    String::from_utf16(&buf[..buf.iter().position(|v| *v == 0)?]).ok()
}

unsafe fn shortcut(path: &Path, exe: &Path, change: Option<bool>) -> Option<State> {
    let link: IShellLinkW = CoCreateInstance(&ShellLink, None, CLSCTX_INPROC_SERVER).ok()?;
    let file: IPersistFile = link.cast().ok()?;
    let name = HSTRING::from(path.as_os_str());
    let exists = path.try_exists().ok()?;
    if exists {
        let meta = path.symlink_metadata().ok()?;
        if !meta.is_file() || meta.file_attributes() & 0x400 != 0 {
            return None;
        }
        file.Load(
            &name,
            if change.is_some() {
                STGM_READWRITE
            } else {
                STGM_READ
            },
        )
        .ok()?;
        let mut target = vec![0; 32768];
        link.GetPath(&mut target, std::ptr::null_mut(), 0).ok()?;
        if !Path::new(&read_string(&target)?)
            .as_os_str()
            .eq_ignore_ascii_case(exe.as_os_str())
        {
            return None;
        }
        let mut args = vec![0; 32768];
        link.GetArguments(&mut args).ok()?;
        let tray = match read_string(&args)?.as_str() {
            "" => false,
            "--tray" => true,
            _ => return None,
        };
        if change.is_none() {
            return Some(State::Present(tray));
        }
    } else if change.is_none() {
        return Some(State::Missing);
    }
    let tray = change?;
    let target = HSTRING::from(exe.as_os_str());
    link.SetPath(&target).ok()?;
    link.SetWorkingDirectory(&HSTRING::from(exe.parent()?.as_os_str()))
        .ok()?;
    link.SetArguments(&HSTRING::from(if tray { "--tray" } else { "" }))
        .ok()?;
    link.SetIconLocation(&target, 0).ok()?;
    let store: IPropertyStore = link.cast().ok()?;
    let key = PROPERTYKEY {
        fmtid: GUID::from_u128(0x9f4c2855_9f79_4b39_a8d0_e1d42de1d5f3),
        pid: 5,
    };
    store
        .SetValue(&key, &PROPVARIANT::from("Bropines.TailShare"))
        .ok()?;
    store.Commit().ok()?;
    file.Save(&name, true).ok()?;
    SHChangeNotify(
        if exists {
            SHCNE_UPDATEITEM
        } else {
            SHCNE_CREATE
        },
        SHCNF_PATHW,
        Some(name.as_ptr().cast()),
        None,
    );
    Some(State::Present(tray))
}

fn update(change: Option<bool>) -> State {
    std::thread::spawn(move || unsafe {
        CoInitializeEx(None, COINIT_APARTMENTTHREADED).ok().ok()?;
        let result = (|| {
            let exe = std::env::current_exe()
                .ok()?
                .with_file_name("tailshare.exe");
            let root = SHGetKnownFolderPath(&FOLDERID_Programs, KF_FLAG_DEFAULT, None).ok()?;
            let dir = root.to_string().ok().map(PathBuf::from);
            CoTaskMemFree(Some(root.0.cast()));
            shortcut(&dir?.join("TailShare.lnk"), &exe, change)
        })();
        CoUninitialize();
        result
    })
    .join()
    .ok()
    .flatten()
    .unwrap_or(State::Conflict)
}

#[derive(Default)]
pub struct StartMenu(Option<State>);
impl StartMenu {
    pub fn settings(&mut self, ui: &mut eframe::egui::Ui) {
        let state = *self.0.get_or_insert_with(|| update(None));
        match state {
            State::Present(mut tray) => {
                if ui
                    .checkbox(
                        &mut tray,
                        tr(
                            "Запускать в трее из меню «Пуск»",
                            "Start in the tray from the Start menu",
                        ),
                    )
                    .changed()
                {
                    self.0 = Some(update(Some(tray)));
                }
            }
            State::Conflict => {
                ui.label(tr("Проверьте ярлык TailShare в меню «Пуск». Возможно, он принадлежит другой копии.","Check the TailShare shortcut in Start. It may belong to a different copy."));
            }
            State::Missing => {}
        }
        ui.horizontal_wrapped(|ui| {
            if state == State::Conflict {
                if ui.button(tr("Проверить снова", "Check again")).clicked() {
                    self.0 = None;
                }
            } else {
                let text = if state == State::Missing {
                    tr("Добавить в меню «Пуск»", "Add to Start menu")
                } else {
                    tr(
                        "Обновить ярлык в меню «Пуск»",
                        "Refresh Start menu shortcut",
                    )
                };
                if ui.button(text).clicked() {
                    self.0 = Some(update(Some(state == State::Present(true))))
                }
            }
        });
    }
}
#[test]
fn shortcut_round_trip() {
    let root = std::env::temp_dir().join(format!("TailShare shortcut {}", std::process::id()));
    std::fs::create_dir(&root).unwrap();
    let path = root.join("TailShare.lnk");
    let exe = std::env::current_exe().unwrap();
    unsafe {
        CoInitializeEx(None, COINIT_APARTMENTTHREADED).ok().unwrap();
        assert_eq!(shortcut(&path, &exe, None), Some(State::Missing));
        for tray in [false, true, false] {
            assert_eq!(
                shortcut(&path, &exe, Some(tray)),
                Some(State::Present(tray))
            );
            assert_eq!(shortcut(&path, &exe, None), Some(State::Present(tray)));
            assert_eq!(shortcut(&path, &root.join("other.exe"), Some(true)), None);
        }
        CoUninitialize();
    }
    std::fs::remove_dir_all(root).unwrap();
}
