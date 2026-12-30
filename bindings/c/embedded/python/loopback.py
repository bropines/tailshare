"""Isolated test with two fresh profiles, never real devices or user files."""
from hashlib import sha256
from os import urandom
from pathlib import Path
import sys
import tempfile
import time

from tailshare_engine import Engine, EngineError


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
    sender = dict(id="sender", pin=pin, address="127.0.0.1:0")
    with Engine(lib, b, peers=[sender], listen="127.0.0.1:0") as rx:
        remote = rx.status()
        peer = dict(id="receiver", pin=remote["pin"], address=remote["address"])
        with Engine(lib, a, peers=[peer]) as tx:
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


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as work:
        run(sys.argv[1], Path(work))
