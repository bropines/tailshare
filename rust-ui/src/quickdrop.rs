//! One local file drop opens the same recipient review as Explorer.
use super::*;

#[cfg(windows)]
pub(super) fn local_path(path: &std::path::Path) -> bool {
    use std::{
        os::windows::fs::MetadataExt,
        path::{Component, Prefix},
    };
    use windows::{core::PCWSTR, Win32::Storage::FileSystem::GetDriveTypeW};
    let mut parts = path.components();
    let Some(Component::Prefix(prefix)) = parts.next() else {
        return false;
    };
    let Prefix::Disk(letter) = prefix.kind() else {
        return false;
    };
    if parts.next() != Some(Component::RootDir) {
        return false;
    }
    let root = [letter as u16, 58, 92, 0];
    // Removable, fixed, optical, RAM disk. Never query network paths.
    if !matches!(
        unsafe { GetDriveTypeW(PCWSTR(root.as_ptr())) },
        2 | 3 | 5 | 6
    ) {
        return false;
    }
    let mut current = PathBuf::from(format!("{}:\\", letter as char));
    for part in parts {
        let Component::Normal(name) = part else {
            return false;
        };
        if name.to_string_lossy().contains(':') {
            return false;
        }
        current.push(name);
        match current.symlink_metadata() {
            Ok(meta) if meta.file_attributes() & 0x400 == 0 => {}
            _ => return false,
        }
    }
    current.file_name().is_some()
}
#[cfg(not(windows))]
fn local_path(path: &std::path::Path) -> bool {
    path.is_absolute()
}

fn prepare(current: &Draft, busy: bool, files: Vec<DroppedFile>) -> Result<Draft, Status> {
    prepare_with(current, busy, files, local_path)
}
fn prepare_with(
    current: &Draft,
    busy: bool,
    files: Vec<DroppedFile>,
    valid: fn(&std::path::Path) -> bool,
) -> Result<Draft, Status> {
    if busy || !current.empty() {
        return Err(Status::new(
            "Завершите или очистите черновик и повторите перетаскивание",
            "Finish or clear the current draft and drop again",
        ));
    }
    let paths = files
        .into_iter()
        .map(|f| f.path.filter(|p| valid(p)))
        .collect::<Option<Vec<_>>>()
        .filter(|paths| !paths.is_empty())
        .ok_or_else(|| Status::new("Нужны локальные файлы", "Choose local files"))?;
    let mut draft = Draft::default();
    draft.add(paths)?;
    Ok(draft)
}

#[cfg(windows)]
pub use native::QuickDrop;
#[cfg(windows)]
mod native {
    use super::*;
    use std::sync::mpsc::{sync_channel, Receiver, SyncSender};

    enum Action {
        Disable,
        Drop(Vec<DroppedFile>),
    }

    pub struct QuickDrop {
        enabled: bool,
        saved: bool,
        tx: SyncSender<Action>,
        rx: Receiver<Action>,
    }

    impl QuickDrop {
        pub fn new() -> Self {
            let (tx, rx) = sync_channel(1);
            Self {
                enabled: material::read_quick_drop(),
                saved: true,
                tx,
                rx,
            }
        }

        fn save(&mut self) {
            self.saved = material::save_quick_drop(self.enabled);
        }

        pub fn settings(&mut self, ui: &mut Ui) {
            if toggle(
                ui,
                &mut self.enabled,
                tr("Quick Drop на краю экрана", "Quick Drop at screen edge"),
            )
            .changed()
            {
                self.save();
                ui.ctx().request_repaint();
            }
            ui.colored_label(palette(ui.ctx()).muted, tr(
                "Перетащите файлы на панель слева, затем выберите получателя и подтвердите отправку.",
                "Drop files on the left edge panel, then choose a recipient and confirm.",
            ));
            if !self.saved {
                ui.colored_label(
                    palette(ui.ctx()).danger,
                    tr(
                        "Не удалось сохранить настройку Quick Drop.",
                        "Could not save Quick Drop preference.",
                    ),
                );
            }
        }
    }

    impl App {
        pub(crate) fn quick_drop_update(&mut self, ctx: &Context) {
            if !self.quick_drop.enabled || self.exit {
                return;
            }
            match self.quick_drop.rx.try_recv() {
                Ok(Action::Disable) => {
                    self.quick_drop.enabled = false;
                    self.quick_drop.save();
                    return;
                }
                Ok(Action::Drop(files)) => {
                    self.reveal(ctx);
                    let busy = self.confirm.is_some() || self.pending.is_some();
                    match prepare(&self.draft, busy, files) {
                        Ok(draft) => {
                            self.selected.clear();
                            self.tab = 0;
                            self.confirm = Some(Decision::pick_recipient(&draft));
                            self.draft = draft;
                        }
                        Err(e) => self.warn(e),
                    }
                }
                Err(_) => {}
            }
            let tx = self.quick_drop.tx.clone();
            let builder = ViewportBuilder::default()
                .with_title("TailShare · Quick Drop")
                .with_decorations(false)
                .with_active(false)
                .with_taskbar(false)
                .with_always_on_top()
                .with_resizable(false)
                .with_drag_and_drop(true)
                .with_position([0., 220.])
                .with_inner_size([154., 82.]);
            ctx.show_viewport_deferred(
                ViewportId::from_hash_of("quick-drop"),
                builder,
                move |ctx, _| {
                    let (hover, mut close) = ctx.input(|i| {
                        (
                            !i.raw.hovered_files.is_empty(),
                            i.viewport().close_requested(),
                        )
                    });
                    let c = palette(ctx);
                    CentralPanel::default()
                        .frame(
                            Frame::new()
                                .fill(if hover { c.selected } else { c.panel })
                                .inner_margin(6)
                                .stroke(Stroke::new(1.0_f32, c.accent)),
                        )
                        .show(ctx, |ui| {
                            ui.horizontal(|ui| {
                                ui.strong("TailShare");
                                ui.with_layout(Layout::right_to_left(Align::Center), |ui| {
                                    close |= ui
                                        .small_button("×")
                                        .on_hover_text(tr(
                                            "Выключить Quick Drop",
                                            "Turn off Quick Drop",
                                        ))
                                        .clicked();
                                });
                            });
                            ui.colored_label(c.link, tr("Файлы сюда", "Drop files here"));
                        });
                    let files = ctx.input_mut(|i| std::mem::take(&mut i.raw.dropped_files));
                    let action = if close {
                        Action::Disable
                    } else if !files.is_empty() {
                        Action::Drop(files)
                    } else {
                        return;
                    };
                    if tx.try_send(action).is_ok() {
                        if !close {
                            shell::wake_window();
                        }
                        ctx.request_repaint_of(ViewportId::ROOT);
                        shell::refresh_hidden();
                    }
                },
            );
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    fn prepare(current: &Draft, busy: bool, files: Vec<DroppedFile>) -> Result<Draft, Status> {
        prepare_with(current, busy, files, std::path::Path::is_absolute)
    }
    #[cfg(windows)]
    #[test]
    fn rejects_unc() {
        assert!(!local_path(std::path::Path::new(r"\\server\share\a")));
    }
    fn file(n: usize) -> DroppedFile {
        DroppedFile {
            path: Some(std::env::temp_dir().join(format!("quick-{n}"))),
            ..Default::default()
        }
    }

    #[test]
    fn drop_requires_recipient_and_confirmation() {
        let draft = prepare(&Draft::default(), false, vec![file(1), file(1)])
            .ok()
            .unwrap();
        assert_eq!(draft.paths.len(), 1);
        let decision = Decision::pick_recipient(&draft);
        assert!(decision.command.is_null() && decision.review.unwrap().picker);
        assert!(prepare(&draft, false, vec![file(2)]).is_err());
    }

    #[test]
    fn reject_busy_missing_and_oversized_drops() {
        let draft = Draft::default();
        assert!(prepare(&draft, true, vec![file(1)]).is_err());
        assert!(prepare(&draft, false, vec![file(1), Default::default()]).is_err());
        assert!(prepare(&draft, false, (0..33).map(file).collect()).is_err());
        assert!(prepare(&draft, false, (0..32).map(file).collect()).is_ok());
    }
}
