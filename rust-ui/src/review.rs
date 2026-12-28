use super::*;

pub(super) struct Review {
    pub(super) picker: bool,
    name: String,
    items: Vec<(PathBuf, bool)>,
    message: String,
    link: bool,
}

impl Review {
    pub(super) fn new(name: &str, draft: &Draft) -> Self {
        Self {
            picker: false,
            name: name.into(),
            items: draft
                .paths
                .iter()
                .map(|s| {
                    let path = PathBuf::from(s);
                    let folder = path.is_dir();
                    (path, folder)
                })
                .collect(),
            message: draft.text.clone(),
            link: draft.link,
        }
    }

    pub(super) fn picker(draft: &Draft) -> Self {
        Self {
            picker: true,
            ..Self::new("", draft)
        }
    }
    pub(super) fn choose(&self, ui: &mut Ui, peers: &[Value], draft: &Draft, command: &mut Value) {
        let valid =
            |p: &&Value| yes(p, "trusted") && !s(p, "id").is_empty() && s(p, "fp").len() == 64;
        let current = peers
            .iter()
            .filter(valid)
            .find(|p| p["id"] == command["id"] && p["fp"] == command["fp"]);
        if current.is_none() {
            *command = Value::Null;
        }
        ui.colored_label(palette(ui.ctx()).muted, tr("Получатель", "Recipient"));
        egui::ComboBox::from_id_salt("recipient")
            .width(ui.available_width())
            .selected_text(
                current
                    .map(|p| s(p, "name"))
                    .unwrap_or(tr("Выберите устройство", "Choose a device")),
            )
            .show_ui(ui, |ui| {
                for p in peers.iter().filter(valid) {
                    let label = format!("{} · {}", s(p, "name"), s(p, "id"));
                    if ui
                        .selectable_label(p["id"] == command["id"], label)
                        .clicked()
                    {
                        *command = draft.message(p).unwrap_or_default();
                    }
                }
            });
        if !peers.iter().any(|p| valid(&p)) {
            ui.label(tr(
                "Нет сопряжённых устройств. Добавьте устройство во вкладке «Сопряжение».",
                "No paired devices. Add one in Pairing.",
            ));
        }
    }

    pub(super) fn show(&self, ui: &mut Ui, id: &str) {
        let c = palette(ui.ctx());
        ui.spacing_mut().item_spacing.y = 5.;
        if !self.picker {
            ui.colored_label(c.muted, tr("Получатель", "Recipient"));
            ui.horizontal_wrapped(|ui| {
                ui.colored_label(c.link, "\u{e77b}");
                ui.strong(&self.name);
                ui.label(RichText::new(id).small().color(c.muted));
            });
        }
        if !self.items.is_empty() {
            ui.add_space(10.);
            ui.colored_label(
                c.muted,
                format!("{} · {}", tr("Вложения", "Attachments"), self.items.len()),
            );
            for (path, folder) in &self.items {
                ui.horizontal_top(|ui| {
                    ui.colored_label(c.link, if *folder { "\u{e8b7}" } else { "\u{e8a5}" });
                    ui.vertical(|ui| {
                        ui.spacing_mut().item_spacing.y = 2.;
                        ui.add(
                            Label::new(
                                RichText::new(
                                    path.file_name()
                                        .unwrap_or(path.as_os_str())
                                        .to_string_lossy(),
                                )
                                .strong(),
                            )
                            .wrap(),
                        );
                        if let Some(parent) = path.parent() {
                            ui.add(
                                Label::new(
                                    RichText::new(parent.to_string_lossy())
                                        .small()
                                        .color(c.muted),
                                )
                                .truncate(),
                            )
                            .on_hover_text(path.display().to_string());
                        }
                    });
                });
            }
        }
        if !self.message.is_empty() {
            ui.add_space(10.);
            ui.colored_label(
                c.muted,
                if self.link {
                    tr("Ссылка", "Link")
                } else {
                    tr("Сообщение", "Message")
                },
            );
            ui.add(Label::new(&self.message).wrap());
        }
        if self.items.iter().any(|(_, folder)| *folder) {
            ui.add_space(10.);
            ui.label(tr(
                "Папки отправляются целиком, включая скрытые файлы.",
                "Folders include all their contents, including hidden files.",
            ));
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn only_directories_trigger_folder_notice() {
        let exe = std::env::current_exe().unwrap();
        let mut draft = Draft::default();
        draft.add(vec![exe.clone()]).unwrap();
        let review = Review::new("WSA", &draft);
        assert!(!review.items[0].1);
        draft.add(vec![exe.parent().unwrap().to_owned()]).unwrap();
        assert!(Review::new("WSA", &draft).items[1].1);
    }
}
