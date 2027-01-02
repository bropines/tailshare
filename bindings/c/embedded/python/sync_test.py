"""Only isolated, known fixtures. Real apps must ask before every decision."""
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import sys
import tempfile
import time

from tailshare_engine import Engine, EngineError


def missing_ack():
    digest = "bc" * 32

    class MissingAckEngine(Engine):
        def __init__(self):
            pass

        def call_raw(self, op, **args):
            assert op == "drive_write"
            assert args["timeout_ms"] == 5000
            return {"code": "uncertain", "data": {"sha256": digest}}

    engine = MissingAckEngine()
    args = ("other", "Docs", "notes", "/fake", "", True, 5000)
    assert engine.drive_write_raw(*args)["data"]["sha256"] == digest
    try:
        engine.drive_write_with_timeout(*args)
        raise AssertionError("uncertain reported as success")
    except EngineError as exc:
        assert exc.code == "uncertain" and exc.sha256 == digest


def approval(engine, expected):
    end = time.monotonic() + 10
    while time.monotonic() < end:
        reply = engine.call_raw("drive_prompt")
        if reply["code"] == "offer":
            time.sleep(.01)
            continue
        assert reply["code"] == "ok" and reply["data"]["kind"] == expected
        assert "review" in reply["data"]  # This small local test fits on a single page.
        return reply["id"]
    raise TimeoutError("no prompt")


def idle(engine):
    end = time.monotonic() + 10
    while time.monotonic() < end:
        job = engine.sync_status()["data"][0]
        if job["State"] == "idle":
            assert job["Code"] == "ok"
            return
        time.sleep(.01)
    raise TimeoutError("sync still busy")


def run(lib, root):
    a, b = root / "a", root / "b"
    left, right = root / "left", root / "right"
    docs = root / "docs"
    for folder in (left, right, docs):
        folder.mkdir(mode=0o700)
    (left / "A").write_bytes(b"one")
    (right / "B").write_bytes(b"two")
    with Engine(lib, a) as bootstrap:
        pin = bootstrap.status()["pin"]
    grants = dict(writeDrive=dict(Docs="both"), sync=dict(notes="both"),
                  send=["file", "batch"], receive=["file", "batch"])
    acl = json.dumps(dict(version=1, default="deny", devices=dict(other=grants)))

    def config(pin, address, path):
        plan = dict(id="notes", peer="other", path=str(path), max_bytes=1 << 20,
                    two_way=True, resume=True, timeout_seconds=15)
        return dict(peers=[dict(id="other", pin=pin, address=address)],
                    acl=acl, drive=dict(plans=[plan]))

    with Engine(lib, b, listen="127.0.0.1:0", **config(pin, "127.0.0.1:0", right)) as rx:
        remote = rx.status()
        with Engine(lib, a, **config(remote["pin"], remote["address"], left)) as tx:
            tx.sync_run("notes")
            for endpoint in (tx, rx):
                token = approval(endpoint, "sync")
                endpoint.drive_decide(token, True)
                assert endpoint.call_raw("drive_decide", id=token, allow=True)["code"] != "ok"
            idle(tx)
            idle(rx)
            assert (left / "B").read_bytes() == b"two"
            assert (right / "A").read_bytes() == b"one"
            assert rx.sync_backups("notes", 0)["data"]["total"] == 0
            tx.sync_pause("notes")

            src = root / "private"
            src.write_bytes(b"pending")
            rx.drive_grant("other", "Docs", str(docs), 1 << 20, 60, True)
            with ThreadPoolExecutor(max_workers=1) as pool:
                pending = pool.submit(tx.drive_write_raw, "other", "Docs", "target",
                                      str(src), "", True, 20000)
                approval(rx, "write")
                tx.close()  # Must cancel the pending network operation.
                assert pending.result(timeout=5)["code"] != "ok"
                assert not (docs / "target").exists()
    print("verified two-way sync, single-use approvals and shutdown during a write")
    with Engine(lib, b, listen="127.0.0.1:0", peers=[dict(id="other", pin=pin, address="127.0.0.1:0")]) as rx:
        remote = rx.status()
        peer = dict(id="other", pin=remote["pin"], address=remote["address"])
        with Engine(lib, a, peers=[peer], outbox_quota=1 << 20) as tx:
            job = tx.outbox_enqueue("other", str(src), "pending", 0, 0)["data"]
            with ThreadPoolExecutor(max_workers=1) as pool:
                pending = pool.submit(tx.call_raw, "outbox_run", id=job["ID"])
                assert rx.poll(5000)["type"] == "offer"
                tx.close()
                assert pending.result(timeout=5)["code"] != "ok"
    print("verified shutdown during pending Outbox consent")


if __name__ == "__main__":
    missing_ack()
    with tempfile.TemporaryDirectory() as work:
        run(sys.argv[1], Path(work))
