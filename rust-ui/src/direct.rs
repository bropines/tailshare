use super::*;

#[derive(Default)]
pub(super) struct Direct {
    pub ready: bool,
    waiting: Vec<(String, Vec<String>)>,
    requests: std::collections::HashMap<String, String>,
    #[cfg(windows)]
    toast: Option<crate::toast::Progress>,
}

impl Direct {
    pub(super) fn idle(&self) -> bool {
        self.waiting.is_empty() && self.requests.is_empty()
    }
}

fn command(peers: &[Value], target: &str, paths: Vec<String>) -> Option<Value> {
    let id = recipient_id(peers, target)?;
    let peer = peers
        .iter()
        .find(|p| s(p, "id") == id && s(p, "target") == target)?;
    let draft = Draft {
        paths,
        ..Draft::default()
    };
    draft.message(peer).ok()
}

impl App {
    pub(super) fn queue_direct(&mut self, target: &str, paths: Vec<String>) -> bool {
        if self.direct.waiting.len() + self.direct.requests.len() >= 32
            || self.bridge.is_none()
            || (!self.direct.ready && self.error)
        {
            self.direct_error();
            return false;
        }
        if !self.direct.ready {
            self.direct.waiting.push((target.to_owned(), paths));
            return true;
        }
        let Some(mut cmd) = command(&self.peers, target, paths) else {
            self.direct_error();
            return false;
        };
        self.serial += 1;
        let request = format!("10000000-0000-4000-8000-{:012x}", self.serial);
        cmd["request"] = json!(request);
        if !self.send(cmd) {
            self.direct_error();
            return false;
        }
        self.direct.requests.insert(request, String::new());
        self.direct_notice(None);
        true
    }
    pub(super) fn direct_ready(&mut self) {
        self.direct.ready = true;
        for (target, paths) in std::mem::take(&mut self.direct.waiting) {
            self.queue_direct(&target, paths);
        }
    }
    fn direct_error(&mut self) {
        let msg = Status::new(
            "Не удалось отправить. Проверьте подключение и сопряжение.",
            "Could not send. Check connection and pairing.",
        );
        if let Some(t) = &self.tray {
            t.notify("TailShare", msg.text())
        }
        self.warn(msg);
    }
    pub(super) fn direct_event(&mut self, v: &Value) {
        let request = s(v, "request");
        match s(v, "type") {
            "started" => {
                if let Some(tag) = self.direct.requests.get_mut(request) {
                    *tag = s(v, "id").to_owned();
                }
            }
            "progress" if self.direct.requests.values().any(|id| id == s(v, "id")) => {
                self.direct_notice(None)
            }
            "error" | "finished" if self.direct.requests.remove(request).is_some() => {
                let ok = s(v, "type") == "finished" && s(v, "message").is_empty();
                if self.direct.requests.is_empty() {
                    self.direct_notice(Some(ok))
                } else if !ok {
                    self.direct_error()
                }
            }
            "error" if !self.direct.ready && !self.direct.waiting.is_empty() => {
                self.direct.waiting.clear();
                self.direct_error()
            }
            "backend-exit" | "disconnected"
                if !self.direct.waiting.is_empty() || !self.direct.requests.is_empty() =>
            {
                self.direct_notice(Some(false))
            }
            _ => {}
        }
    }
    fn direct_notice(&mut self, finished: Option<bool>) {
        #[cfg(windows)]
        {
            let percent = transfer_percent_iter(
                self.active
                    .iter()
                    .filter(|v| self.direct.requests.values().any(|id| id == s(v, "id"))),
            );
            if crate::toast::progress(&mut self.direct.toast, percent, finished) {
                return;
            }
        }
        if let (Some(t), Some(ok)) = (&self.tray, finished) {
            t.notify(
                "TailShare",
                if ok {
                    tr("Доставлено", "Delivered")
                } else {
                    tr("Не удалось отправить", "Could not send")
                },
            );
        }
    }
}
#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn only_a_current_paired_target_can_send_its_own_paths() {
        let mut peers =
            vec![json!({"trusted":true,"id":"wsa","fp":"a".repeat(64),"target":"exact"})];
        let files = vec!["selected.txt".to_owned()];
        assert!(command(&peers, "pair", files.clone()).is_none());
        assert!(command(&peers, "old", files.clone()).is_none());
        assert!(command(&peers, "exact", vec![]).is_none());
        let msg = command(&peers, "exact", files.clone()).unwrap();
        assert_eq!(msg["cmd"], "selection");
        assert_eq!(msg["paths"], json!(files));
        assert_eq!(msg["id"], "wsa");
        peers[0]["trusted"] = json!(false);
        assert!(command(&peers, "exact", files).is_none());
    }
}
