//! Session-scoped transfer grants. Only the backend owns the client key.
//! Copy the config on an explicit click. Never treat it as a command.
use super::*;

const SCOPES: [(&str, &str, &str); 3] = [
    (
        "send",
        "Отправка текста, ссылок и выбранного вами файла. Видны имена и ID сопряжённых устройств.",
        "Send text, links and a file you select. Exposes paired device names and IDs.",
    ),
    (
        "receive",
        "Приём и отклонение. Видны сведения о входящих предложениях.",
        "Accept or reject offers. Exposes pending offer metadata.",
    ),
    (
        "manage",
        "Пауза, возобновление и отмена. Видны сведения о передачах.",
        "Pause, resume or cancel. Exposes transfer metadata.",
    ),
];

fn describe(action: &str) -> Option<(usize, &'static str)> {
    Some(match action {
        "text" => (0, tr("Отправить текст?", "Send text?")),
        "link" => (0, tr("Отправить ссылку?", "Send link?")),
        "file" => (0, tr("Отправить файл?", "Send file?")),
        "accept" => (1, tr("Принять предложение?", "Accept offer?")),
        "reject" => (1, tr("Отклонить предложение?", "Reject offer?")),
        "pause" => (2, tr("Приостановить передачу?", "Pause transfer?")),
        "resume" => (2, tr("Возобновить передачу?", "Resume transfer?")),
        "cancel" => (2, tr("Отменить передачу?", "Cancel transfer?")),
        _ => return None,
    })
}

// Show direction overrides and control characters literally, including in file names.
fn literal(text: &str) -> String {
    text.chars()
        .map(|c| match c {
            '\u{061c}'
            | '\u{200b}'..='\u{200f}'
            | '\u{2028}'..='\u{202e}'
            | '\u{2060}'..='\u{206f}'
            | '\u{feff}' => c.escape_unicode().to_string(),
            _ if c.is_control() && c != '\n' => c.escape_debug().to_string(),
            _ => c.to_string(),
        })
        .collect()
}

fn reply(id: &str, accepted: bool) -> Value {
    json!({"cmd":"mcp-decision","id":id,"accepted":accepted})
}

#[derive(Default)]
pub(super) struct Access {
    pub(super) enabled: bool,
    cleanup_failed: bool,
    config: String,
    session: String,
    failed: bool,
    grants: [bool; SCOPES.len()],
    picking: Option<String>,
}

impl Access {
    pub(super) fn set_session(&mut self, value: &str) {
        if value != self.session {
            *self = Self::default();
        }
        self.session.clear();
        if value.len() == 32 && value.bytes().all(|b| b.is_ascii_hexdigit()) {
            self.session.push_str(value);
        }
    }

    fn enable_request(&self) -> Value {
        let mut options = json!({});
        for ((key, _, _), granted) in SCOPES.into_iter().zip(self.grants) {
            if granted {
                options[key] = json!("1");
            }
        }
        json!({"cmd":"mcp-enable","accepted":true,"value":self.session,"options":options})
    }

    fn details(&self) -> String {
        let mut text = tr(
            "Локальный клиент ИИ увидит число передач и запросов в очереди до конца сеанса.",
            "A local AI client can read transfer and queue counts for this session.",
        )
        .to_owned();
        for ((_, ru, en), granted) in SCOPES.into_iter().zip(self.grants) {
            if granted {
                text.push_str("\n\n• ");
                text.push_str(tr(ru, en));
            }
        }
        text.push_str(tr(
            "\n\nКаждое действие требует подтверждения. Любая программа, способная прочитать временный ключ, получит эти права. При отключении ключ будет удалён.",
            "\n\nEach action requires confirmation. Any app that can read the temporary key gets these rights. Disabling MCP deletes the key."
        ));
        text
    }

    fn prompt(&self, v: &Value) -> Option<Decision> {
        let id = s(v, "id");
        let action = s(v, "action");
        let (index, label) = describe(action)?;
        if !self.enabled
            || self.failed
            || !self.grants[index]
            || id.is_empty()
            || s(v, "peer").is_empty()
            || s(v, "fp").is_empty()
        {
            return None;
        }
        let mut command = reply(id, true);
        let mut details = format!(
            "{}\nSHA-256 · {}\n\n{}",
            literal(s(v, "peer")),
            literal(s(v, "fp")),
            literal(s(v, "value"))
        );
        if action == "file" {
            command["pick"] = json!(true);
            if !s(v, "value").is_empty() {
                details.push_str("\n\n");
            }
            details.push_str(tr("Файл с этого компьютера", "Local file"));
        } else if action == "cancel" {
            details.push_str(tr(
                "\n\nЧастично полученные данные не удаляются.",
                "\n\nPartially received data will be kept.",
            ));
        }
        Some(Decision {
            review: None,
            title: format!("MCP · {label}"),
            details,
            command,
            clear: false,
        })
    }

    #[cfg(any(windows, test))]
    fn finish_picker(&mut self, id: &str) -> bool {
        if self.picking.as_deref() != Some(id) {
            return false;
        }
        self.picking = None;
        self.enabled && !self.failed && self.grants[0]
    }

    pub(super) fn receive(&mut self, event: &Value) {
        if let Some(value) = event["mcpSession"].as_str() {
            self.set_session(value);
        }
        self.enabled = yes(event, "enabled");
        self.cleanup_failed = s(event, "error") == "cleanup";
        self.failed = !s(event, "error").is_empty();
        self.config.clear();
        self.grants =
            SCOPES.map(|(key, _, _)| self.enabled && !self.failed && event["options"][key] == "1");
        if !self.enabled || self.failed {
            self.picking = None;
        }
        if self.enabled && !self.failed {
            self.config.push_str(s(event, "config"));
        }
    }
}

impl App {
    pub(super) fn mcp_prompt(&mut self, ctx: &Context, event: &Value) {
        let id = s(event, "id");
        #[cfg(windows)]
        let busy = picker::busy(ctx);
        #[cfg(not(windows))]
        let busy = false;
        if !busy && self.confirm.is_none() && self.mcp.picking.is_none() {
            if let Some(prompt) = self.mcp.prompt(event) {
                self.confirm = Some(prompt);
                self.reveal(ctx);
                return;
            }
        }
        if !id.is_empty() {
            self.send(reply(id, false));
        }
    }

    pub(super) fn expire_mcp(&mut self, id: Option<&str>) {
        if self.confirm.as_ref().is_some_and(|d| {
            s(&d.command, "cmd") == "mcp-decision" && id.is_none_or(|id| id == s(&d.command, "id"))
        }) {
            self.confirm = None;
        }
        if id.is_none() || self.mcp.picking.as_deref() == id {
            self.mcp.picking = None;
        }
    }

    pub(super) fn decide_mcp(&mut self, _ctx: &Context, d: Decision, ok: bool) {
        let id = s(&d.command, "id").to_owned();
        if !ok || !self.mcp.enabled || self.mcp.failed {
            self.send(reply(&id, false));
        } else if yes(&d.command, "pick") {
            #[cfg(windows)]
            {
                self.mcp.picking = Some(id.clone());
                picker::open(
                    _ctx,
                    || {
                        Some(
                            rfd::FileDialog::new()
                                .set_title(tr("MCP · Выберите файл", "MCP · Choose a file"))
                                .pick_file(),
                        )
                    },
                    move |app, path| {
                        if !app.mcp.finish_picker(&id) {
                            return;
                        }
                        if let Some(path) =
                            path.and_then(|path| path.into_os_string().into_string().ok())
                        {
                            let mut command = reply(&id, true);
                            command["value"] = json!(&path);
                            app.ask(
                                &d.title,
                                format!("{}\n\n{}", d.details, literal(&path)),
                                command,
                                false,
                            );
                        } else {
                            app.send(reply(&id, false));
                        }
                    },
                );
            }
            #[cfg(not(windows))]
            self.send(reply(&id, false));
        } else {
            self.send(d.command);
        }
    }

    pub(super) fn mcp_settings(&mut self, ui: &mut Ui) {
        let c = palette(ui.ctx());
        let enabled = self.mcp.enabled;
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal_wrapped(|ui| {
                section(ui, "\u{e9d9}", tr("Доступ MCP", "MCP access"));
                if enabled {
                    ui.colored_label(c.accent, tr("До конца сеанса", "This session"));
                    if !self.mcp.config.is_empty()
                        && ui.button(tr("Копировать JSON", "Copy JSON")).clicked()
                    {
                        ui.ctx().copy_text(self.mcp.config.clone());
                        self.error = false;
                        self.status = Status::new(
                            "Конфигурация MCP скопирована",
                            "MCP configuration copied",
                        );
                    }
                    if ui.button(tr("Отключить", "Disable")).clicked() {
                        self.send(json!({"cmd":"mcp-disable"}));
                    }
                } else {
                    ui.colored_label(c.muted, tr("Выключена", "Off"));
                    if ui
                        .add_enabled(
                            !self.me.is_empty() && !self.mcp.session.is_empty() && !self.tools.blocks("mcp-enable"),
                            Button::new(tr("Включить…", "Enable…")),
                        )
                        .clicked()
                    {
                        self.ask(
                            tr("Разрешить доступ MCP?", "Allow MCP access?"),
                            self.mcp.details(),
                            self.mcp.enable_request(),
                            false,
                        );
                    }
                }
            });
            ui.add_space(6.);
            for (index, (_,ru,en)) in SCOPES.into_iter().enumerate() {
                ui.add_enabled(!enabled, egui::Checkbox::new(&mut self.mcp.grants[index], tr(ru,en)));
            }
            ui.add_space(6.);
            ui.label(RichText::new(if enabled {
                tr(
                    "Установите tailshare-mcp отдельно рядом с TailShare или измените полный путь к программе в JSON. Не публикуйте конфигурацию.",
                    "Install tailshare-mcp alongside TailShare or update the full path in the JSON. Keep the configuration private.",
                )
            } else {
                tr(
                    "Без галочек доступны только счётчики. Подтверждайте каждое действие отдельно. Требуется tailshare-mcp.",
                    "With no boxes checked, only counts are shared. Approve each action separately. Requires tailshare-mcp.",
                )
            }).small().color(c.muted));
            if self.mcp.cleanup_failed {
                ui.colored_label(c.danger, tr("MCP остановлен, но временный ключ мог остаться на диске.", "MCP stopped, but the temporary key may remain on disk."));
            } else if self.mcp.failed {
                ui.colored_label(c.danger, tr("Ошибка MCP. Повторите попытку.", "MCP failed. Try again."));
            }
        });
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn approval_captures_current_backend_session() {
        let mut state = Access::default();
        for invalid in ["", "abc", &"z".repeat(32)] {
            state.set_session(invalid);
            assert!(state.session.is_empty());
        }
        state.set_session(&"a".repeat(32));
        let request = state.enable_request();
        state.set_session(&"b".repeat(32));
        assert_eq!(request["value"], "a".repeat(32));
        assert_eq!(request["accepted"], true);
    }
    #[test]
    fn backend_controls_mcp_config_lifetime() {
        let mut state = Access::default();
        assert!(!state.enabled);
        state.receive(&json!({"enabled":true, "config":"first"}));
        assert_eq!(state.config, "first");
        state.receive(&json!({"enabled":true, "error":"failed", "config":"stale"}));
        assert!(state.failed && state.enabled && state.config.is_empty());
        state.receive(&json!({"enabled":false, "config":"stale"}));
        assert!(!state.enabled && !state.failed && state.config.is_empty());
        state.receive(&json!({"enabled":"true", "config":"stale"}));
        assert!(!state.enabled && state.config.is_empty());
    }

    #[test]
    fn each_action_needs_its_own_scope() {
        let cases = [
            ("text", 0),
            ("link", 0),
            ("file", 0),
            ("accept", 1),
            ("reject", 1),
            ("pause", 2),
            ("resume", 2),
            ("cancel", 2),
        ];
        let mut state = Access::default();
        assert_eq!(state.enable_request()["options"], json!({}));
        for (i, (scope, ru, en)) in SCOPES.into_iter().enumerate() {
            state.receive(&json!({"enabled":true, "options":{(scope):"1"}}));
            assert_eq!(state.enable_request()["options"], json!({(scope):"1"}));
            assert!(state.details().contains(tr(ru, en)));
            for (action, index) in cases {
                let v = json!({"id":"a", "action":action,"peer":"phone","fp":"fp","value":"hello"});
                let prompt = state.prompt(&v);
                assert_eq!(prompt.is_some(), index == i);
                if let Some(prompt) = prompt {
                    assert!(
                        prompt.details.contains("phone")
                            && prompt.details.contains("fp")
                            && prompt.details.contains("hello")
                    );
                    assert_eq!(yes(&prompt.command, "pick"), action == "file");
                    assert_eq!(prompt.command["id"], "a");
                    assert!(prompt.command.get("value").is_none());
                }
            }
        }
        assert_eq!(
            reply("abc", false),
            json!({"cmd":"mcp-decision","id":"abc","accepted":false})
        );
    }

    #[test]
    fn prompt_rejects_missing_identity_unknown_action_and_stale_session() {
        let mut state = Access::default();
        state.set_session(&"1".repeat(32));
        state.receive(&json!({"enabled":true,"options":{"send":"1","receive":true,"manage":1}}));
        assert_eq!(state.grants, [true, false, false]);
        let v =
            json!({"id":"n","peer":"phone","action":"text","fp":"key","value":"a\u{202e}exe\nend"});
        assert!(state.prompt(&v).unwrap().details.contains(r"a\u{202e}exe"));
        for k in ["id", "peer", "fp", "action"] {
            let mut missing = v.clone();
            missing[k] = json!("");
            assert!(state.prompt(&missing).is_none());
        }
        let mut unknown = v.clone();
        unknown["action"] = json!("open");
        assert!(state.prompt(&unknown).is_none());
        state.picking = Some("previous".to_owned());
        state.set_session(&"2".repeat(32));
        assert!(state.prompt(&v).is_none() && state.picking.is_none());
        assert_eq!(state.enable_request()["options"], json!({}));
    }

    #[test]
    fn file_choice_cannot_cross_prompts_or_revocation() {
        let mut state = Access::default();
        state.receive(&json!({"enabled":true, "options":{"send":"1"}}));
        state.picking = Some("fresh".into());
        assert!(!state.finish_picker("old"));
        assert!(state.finish_picker("fresh"));
        assert!(!state.finish_picker("fresh"));
        state.picking = Some("open".into());
        state.receive(&json!({"enabled":false}));
        assert!(!state.finish_picker("open"));
    }
}
