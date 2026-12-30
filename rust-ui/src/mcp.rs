//! Per-session diagnostics grant. Only the backend owns the client key.
//! Copy the config on an explicit click. Never treat it as a command.
use super::*;

#[derive(Default)]
pub(super) struct Diagnostics {
    pub(super) enabled: bool,
    cleanup_failed: bool,
    config: String,
    session: String,
    failed: bool,
}

impl Diagnostics {
    pub(super) fn set_session(&mut self, value: &str) {
        self.session.clear();
        if value.len() == 32 && value.bytes().all(|b| b.is_ascii_hexdigit()) {
            self.session.push_str(value);
        }
    }

    fn enable_request(&self) -> Value {
        json!({"cmd":"mcp-enable","accepted":true,"value":self.session})
    }

    pub(super) fn receive(&mut self, event: &Value) {
        if let Some(value) = event["mcpSession"].as_str() {
            self.set_session(value);
        }
        self.enabled = yes(event, "enabled");
        self.cleanup_failed = s(event, "error") == "cleanup";
        self.failed = !s(event, "error").is_empty();
        self.config.clear();
        if self.enabled && !self.failed {
            self.config.push_str(s(event, "config"));
        }
    }
}

impl App {
    pub(super) fn mcp_settings(&mut self, ui: &mut Ui) {
        let c = palette(ui.ctx());
        let enabled = self.mcp.enabled;
        card(ui).show(ui, |ui| {
            ui.set_width(ui.available_width());
            ui.horizontal_wrapped(|ui| {
                section(ui, "\u{e9d9}", tr("Диагностика MCP", "MCP diagnostics"));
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
                            tr("Разрешить диагностику MCP?", "Allow MCP diagnostics?"),
                            tr(
                                "До конца сеанса локальный клиент ИИ сможет читать число активных передач и запросов в очереди. Имена, пути и содержимое файлов недоступны.\n\nTailShare создаст временный ключ. Любая программа, способная прочитать его, получит этот доступ. При отключении ключ будет удалён.",
                                "For this session, a local AI client can read transfer and queue counts. File names, paths and contents stay private.\n\nTailShare will create a temporary key. Any app that can read it gains this access. Disabling MCP deletes the key.",
                            ).into(),
                            self.mcp.enable_request(),
                            false,
                        );
                    }
                }
            });
            ui.label(RichText::new(if enabled {
                tr(
                    "Установите tailshare-mcp отдельно рядом с TailShare или измените полный путь к программе в JSON. Не публикуйте конфигурацию.",
                    "Install tailshare-mcp alongside TailShare or update the full path in the JSON. Keep the configuration private.",
                )
            } else {
                tr(
                    "Только счётчики передач и очереди для локального клиента ИИ. Требуется отдельный tailshare-mcp.",
                    "Share transfer and queue counts with a local AI client. Requires the separate tailshare-mcp program.",
                )
            }).small().color(c.muted));
            if self.mcp.cleanup_failed {
                ui.colored_label(c.danger, tr("MCP остановлен, но временный ключ мог остаться на диске.", "MCP stopped, but the temporary key may remain on disk."));
            } else if self.mcp.failed {
                ui.colored_label(c.danger, tr("Ошибка диагностики MCP. Повторите попытку.", "MCP diagnostics failed. Try again."));
            }
        });
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn approval_captures_current_backend_session() {
        let mut state = Diagnostics::default();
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
        let mut state = Diagnostics::default();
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
}
