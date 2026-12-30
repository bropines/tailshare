//! Keep dispatching helper events while a native file dialog is open.
use super::*;
use std::sync::{mpsc, Arc, Mutex};

type Apply = Box<dyn FnOnce(&mut App) + Send>;
type Pending = Arc<Mutex<mpsc::Receiver<Apply>>>;

fn id() -> Id {
    Id::new("native-picker")
}

pub(super) fn busy(ctx: &Context) -> bool {
    ctx.data(|d| d.get_temp::<Pending>(id()).is_some())
}

pub(super) fn invalidate(ctx: &Context) {
    ctx.data_mut(|d| d.remove::<Pending>(id()));
}

pub(super) fn open<T: Send + 'static>(
    ctx: &Context,
    choose: impl FnOnce() -> Option<T> + Send + 'static,
    apply: impl FnOnce(&mut App, T) + Send + 'static,
) {
    if busy(ctx) {
        return;
    }
    let (tx, rx) = mpsc::channel::<Apply>();
    ctx.data_mut(|d| d.insert_temp(id(), Arc::new(Mutex::new(rx))));
    let repaint = ctx.clone();
    std::thread::spawn(move || {
        let value = choose();
        let _ = tx.send(Box::new(move |app| {
            if let Some(value) = value {
                apply(app, value);
            }
        }));
        repaint.request_repaint();
    });
}

#[cfg(windows)]
pub(super) fn update(ctx: &Context, app: &mut App) {
    let Some(rx) = ctx.data(|d| d.get_temp::<Pending>(id())) else {
        return;
    };
    let result = rx.lock().unwrap().try_recv();
    match result {
        Err(mpsc::TryRecvError::Empty) => {
            egui::Modal::new(id()).show(ctx, |ui| {
                ui.spinner();
                ui.label(tr("Ожидание выбора…", "Waiting for selection…"));
            });
        }
        result => {
            invalidate(ctx);
            if let Ok(apply) = result {
                if app.confirm.is_none() {
                    apply(app);
                    ctx.request_repaint();
                }
            }
        }
    }
}

#[test]
fn reset_discards_the_in_flight_dialog() {
    let ctx = Context::default();
    let (release, wait) = mpsc::channel::<()>();
    open(&ctx, move || wait.recv().ok(), |_, _| unreachable!());
    let first = ctx.data(|d| d.get_temp::<Pending>(id())).unwrap();
    open(&ctx, || Some(()), |_, _| unreachable!());
    let current = ctx.data(|d| d.get_temp::<Pending>(id())).unwrap();
    assert!(Arc::ptr_eq(&first, &current));
    invalidate(&ctx);
    assert!(ctx.data(|d| d.get_temp::<Pending>(id())).is_none());
    release.send(()).unwrap();
    assert!(first
        .lock()
        .unwrap()
        .recv_timeout(std::time::Duration::from_secs(5))
        .is_ok());
    assert!(ctx.data(|d| d.get_temp::<Pending>(id())).is_none());
}
