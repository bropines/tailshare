"""Isolated test with two fresh profiles, never real devices or user files."""
from base64 import b64decode
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
import json
from os import urandom
from pathlib import Path
import sys
import tempfile
import time

from tailshare_engine import Engine, EngineError, _replies


def wait(engine, *types):
    until = time.monotonic() + 10
    while time.monotonic() < until:
        event = engine.poll()
        if event and event["type"] in types:
            return event
    raise TimeoutError(types)


def run(lib, root):
    a, b = root / "a", root / "b"
    with Engine(lib, a) as bootstrap:
        pin = bootstrap.status()["pin"]
        slot = _replies[0]
        assert bootstrap.status()["pin"] == pin
        assert _replies[0] is slot and not any(slot.raw)
        assert bootstrap.capabilities()["data"]["features"] == 2
        bootstrap.resource_update("eco")
        try:
            bootstrap.sync_status()
        except EngineError as e:
            assert e.code == "rejected"
        else:
            raise AssertionError("sync enabled without grant")
    sender = dict(id="sender", pin=pin, address="127.0.0.1:0")
    with Engine(lib, b, peers=[sender], listen="127.0.0.1:0") as rx:
        remote = rx.status()
        peer = dict(id="receiver", pin=remote["pin"], address=remote["address"])
        with Engine(lib, a, peers=[peer]) as tx:
            # Calls in different profiles may overlap; never share live storage.
            with ThreadPoolExecutor(max_workers=4) as pool:
                pins = list(pool.map(lambda engine: engine.status()["pin"], [tx, rx] * 100))
            assert pins == [pin, remote["pin"]] * 100
            assert len(_replies) == 1 and not any(_replies[0].raw)
            # A profile reopened in TCP mode still owns previous tsnet secrets.
            state = a / "tsnet" / "tailscaled.state"
            state.parent.mkdir(mode=0o700, exist_ok=True)
            state.write_bytes(b"synthetic test marker")
            tx.send_file("receiver", state)
            assert wait(tx, "failed")["code"] == "file"
            assert rx.poll(0) is None
            try:
                tx.send_text("unknown", "test")
            except EngineError as e:
                assert e.code == "untrusted"
            else:
                raise AssertionError("unknown peer accepted")
            msg = "привет 🌳"
            tx.send_text("receiver", msg)
            offer = wait(rx, "offer")
            assert "text" not in offer and offer["peer"] == "sender"
            rx.reject(offer["id"])
            assert wait(tx, "failed")["code"] == "rejected"
            tx.send_text("receiver", msg)
            rx.accept(wait(rx, "offer")["id"])
            assert wait(rx, "received")["text"] == msg
            wait(tx, "sent")
            file = root / "пример.bin"
            file.write_bytes(urandom(5 * 1024 * 1024 + 19))
            job = tx.send_file("receiver", file)
            offer = wait(rx, "offer")
            assert offer["name"] == file.name and offer["total"] == file.stat().st_size
            assert not list((b / "inbox").glob("*.bin"))
            rx.accept(offer["id"])  # Only this known, local test fixture.
            saved = Path(wait(rx, "received")["path"])
            assert wait(tx, "sent")["id"] == job
            assert sha256(saved.read_bytes()).digest() == sha256(file.read_bytes()).digest()
    print("verified mTLS, rejection, consent, text and file")
    notes = root / "notes"
    notes.mkdir(mode=0o700)
    content = b"hello world"
    (notes / "sample").write_bytes(content)
    def policy(device, **rules):
        return json.dumps(dict(version=1, default="deny", devices={device: rules}))
    with Engine(lib, b, peers=[sender], listen="127.0.0.1:0", drive={},
                acl=policy("sender", drive={"notes": "read"})) as rx:
        remote = rx.status()
        peer = dict(id="receiver", pin=remote["pin"], address=remote["address"])
        with Engine(lib, a, peers=[peer], drive=dict(ram_bytes=1 << 20, disk_bytes=8 << 20, cas_bytes=2 << 20),
                    acl=policy("receiver", readDrive=True)) as tx:
            rx.drive_publish("sender", str(notes), 60, True)
            rows = tx.drive_catalog("receiver", 0)["data"]["items"]
            entry = next(row["id"] for row in rows if row["name"] == "notes/sample")
            data = tx.drive_read("receiver", entry, 0, len(content), False)["data"]
            assert b64decode(data["bytes"]) == content
            tx.drive_cas_fetch("receiver", entry)
            reused = tx.drive_cas_fetch("receiver", entry)["data"]["reused"]
            assert reused == len(content)
            assert tx.drive_cas_verify("receiver")["data"]["removed"] == 0
            tx.drive_pin("receiver", entry, "sample")
            tx.drive_cas_clear("receiver")
            rx.drive_stop()
            data = tx.drive_read("receiver", entry, 1, 4, True)["data"]
            assert b64decode(data["bytes"]) == content[1:5]
            tx.drive_clear("receiver")
    print("verified Drive catalog, range, CAS reuse, cache pin, offline read and cleanup")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as work:
        run(sys.argv[1], Path(work))
