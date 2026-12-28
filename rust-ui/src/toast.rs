// One Windows notification per group of Explorer sends. Keep file names,
// paths, node IDs and peer names out of notification history.
use crate::locale::tr;
use std::time::{Duration, Instant};
use windows::{
    core::{Result, HSTRING},
    Data::Xml::Dom::XmlDocument,
    UI::Notifications::*,
};

pub struct Progress {
    notifier: Result<Option<ToastNotifier>>,
    updated: Instant,
    last: Option<u8>,
}
fn text(p: Option<u8>, finished: Option<bool>) -> &'static str {
    match finished {
        Some(true) => tr("Доставлено", "Delivered"),
        Some(false) => tr("Не удалось отправить", "Could not send"),
        None if p.is_none() => tr("Ожидаем подтверждения", "Waiting for approval"),
        None => tr("Отправка", "Sending"),
    }
}
fn data(p: Option<u8>, finished: Option<bool>) -> Result<NotificationData> {
    let d = NotificationData::new()?;
    let fields = d.Values()?;
    let value = match finished {
        Some(true) => Some(100),
        Some(false) => Some(0),
        None => p,
    };
    let label = if finished.is_some() {
        String::new()
    } else {
        p.map(|n| format!("{n}%")).unwrap_or_default()
    };
    fields.Insert(&"status".into(), &text(p, finished).into())?;
    fields.Insert(&"percent".into(), &HSTRING::from(label))?;
    fields.Insert(
        &"progress".into(),
        &HSTRING::from(
            value
                .map(|n| format!("{:.2}", n as f32 / 100.))
                .unwrap_or_else(|| "indeterminate".into()),
        ),
    )?;
    Ok(d)
}
fn start() -> Result<Option<ToastNotifier>> {
    let n = ToastNotificationManager::CreateToastNotifierWithId(&"Bropines.TailShare".into())?;
    // A fresh user registration can report ERROR_NOT_FOUND until the first
    // Show. Windows still applies the user's notification policy on Show.
    if n.Setting()
        .is_ok_and(|setting| setting != NotificationSetting::Enabled)
    {
        return Ok(None);
    }
    let doc = XmlDocument::new()?;
    doc.LoadXml(&r#"<toast><visual><binding template="ToastGeneric"><text>TailShare</text><progress value="{progress}" valueStringOverride="{percent}" status="{status}"/></binding></visual><audio silent="true"/></toast>"#.into())?;
    let toast = ToastNotification::CreateToastNotification(&doc)?;
    toast.SetTag(&"send".into())?;
    toast.SetData(&data(None, None)?)?;
    n.Show(&toast)?;
    Ok(Some(n))
}
pub(super) fn progress(slot: &mut Option<Progress>, p: Option<u8>, finished: Option<bool>) -> bool {
    let item = slot.get_or_insert_with(|| Progress {
        notifier: start(),
        updated: Instant::now(),
        last: None,
    });
    let ok = if let Ok(Some(n)) = &item.notifier {
        if finished.is_none()
            && (item.last == p
                || (item.last.is_some() && item.updated.elapsed() < Duration::from_secs(1)))
        {
            return true;
        }
        item.updated = Instant::now();
        item.last = p;
        data(p, finished)
            .and_then(|d| n.UpdateWithTag(&d, &"send".into()))
            .is_ok_and(|r| r == NotificationUpdateResult::Succeeded)
    } else {
        item.notifier.is_ok()
    };
    if finished.is_some() {
        *slot = None
    }
    ok
}
