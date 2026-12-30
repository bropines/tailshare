"""Exercise the GNOME and macOS stdio protocol inside tests/ui-lan.sh."""
import base64
import json
import os
import subprocess
import tempfile
import uuid
from pathlib import Path


class Client:
    def __init__(self, base, n):
        self.p = subprocess.Popen(
            ["dist/tailshare-linux-amd64", "ui"], text=True,
            stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            env=dict(os.environ, XDG_CONFIG_HOME=str(base / str(n))))
        ip = "192.168.201." + str(n)
        assert ip in self.event("interfaces")["ips"]
        self.post("connect", ip=ip)
        info = self.event("ready")
        assert info["quota"] == 8 << 30 and info["rate"] == 0
        assert not info["quicAvailable"]
        tools = {item["id"] for item in info["tools"]}
        assert {"guest", "relay-keygen", "relay-send", "relay-receive"} <= tools
        assert not {"sync-exchange", "rules-run", "outbox-run"} & tools
        self.id = info["self"]
        self.fp = info["fp"]
        self.code = base / f"{n}.png"
        self.code.write_bytes(base64.b64decode(info["qr"]))
        self.event("peers")

    def post(self, cmd, **fields):
        print(json.dumps(dict(cmd=cmd, **fields)), file=self.p.stdin, flush=True)

    def event(self, expected):
        for line in self.p.stdout:
            e = json.loads(line)
            # One namespace means a shared broadcast port. TCP uses distinct IPs.
            if e["type"] == "error" and "28117" in e["message"]:
                continue
            if e["type"] == expected:
                return e
            assert e["type"] in ("progress", "status", "started", "finished", "clipboard-imported"), e
        raise AssertionError("backend stopped")

    def pair(self, other):
        self.post("decode", value=str(other.code))
        self.event("error")
        self.post("decode-image", value=str(other.code))
        review = self.event("pair")
        assert (review["id"], review["fp"]) == (other.id, other.fp)
        self.post("pin", id=other.id, fp=other.fp)
        peers = self.event("peers")["peers"]
        assert any(p["id"] == other.id and p["trusted"] for p in peers)

    def send(self, other, cmd, value, accept=True):
        payload = {"paths": value} if cmd in ("files", "selection") else {"value": value}
        request = str(uuid.uuid4())
        self.post(cmd, id=other.id, fp=other.fp, request=request, **payload)
        if cmd == "clipboard-image":
            assert self.event("clipboard-imported")["value"] == value
        start = self.event("started")
        assert start["request"] == request
        assert start["outgoing"] and start["peer"] == other.id
        offer = other.event("offer")
        assert not offer["value"] and offer["peer"] == self.id
        other.post("accept" if accept else "reject", id=offer["id"])
        result = other.event("received" if accept else "cancelled")
        assert result["id"] == offer["id"]
        if result["kind"] in {"file", "batch", "image"}:
            assert other.event("partials")["items"] == []
        finish = self.event("finished")
        assert finish["request"] == request
        assert finish["id"] == start["id"] and bool(finish["message"]) != accept
        if not accept:
            self.event("error")
        return result

    def close(self):
        self.post("quit")
        assert self.p.wait(timeout=5) == 0


with tempfile.TemporaryDirectory() as root:
    d = Path(root)
    a, b = Client(d, 1), Client(d, 2)
    try:
        keys = d / "keys"
        keys.mkdir(mode=0o700)
        a.post("tool", value="relay-keygen", options={"folder": str(keys)}, accepted=True)
        assert a.event("tool")["action"] == "started"
        key = a.event("tool")
        assert key["action"] == "output" and key["value"].startswith("age1")
        assert a.event("tool")["action"] == "done"
        a.post("tool", value="rules-run", options={"id": "test"}, accepted=True)
        assert a.event("tool")["action"] == "error"
        a.pair(b)
        invalid = str(uuid.uuid4())
        a.post("file", id=b.id, request=invalid, value="missing")
        assert a.event("error")["request"] == invalid
        b.pair(a)
        a.send(b, "text", "hidden", False)
        assert a.send(b, "text", "Привет!\n🌱")["value"] == "Привет!\n🌱"
        assert b.send(a, "send", "https://example.org/")["value"] == "https://example.org/"
        tree = d / "Album"
        (tree / "empty").mkdir(parents=True)
        (tree / "photo.png").write_bytes(a.code.read_bytes())
        got = b.send(a, "folder", str(tree))
        assert got["kind"] == "batch" and got["count"] == 3
        dest = d / "copy"
        a.post("save", id=got["id"], value=str(dest))
        while a.event("status")["message"] != "Файл сохранён":
            pass
        assert (dest / "Album/photo.png").read_bytes() == a.code.read_bytes()
        assert (dest / "Album/empty").is_dir()
        a.post("save", id=got["id"], value=str(dest))
        a.event("error")
        assert a.send(b, "send", "tg://resolve?domain=test")["kind"] == "link"
        assert a.send(b, "clipboard-image", str(a.code))["kind"] == "image"
        mixed = b.send(a, "selection", [str(tree), str(b.code)])
        assert mixed["count"] == 4 and mixed["kind"] == "batch"
        result = b.send(a, "files", [str(a.code), str(b.code)])
        assert result["count"] == 2 and result["kind"] == "batch"
        # Apply a live restriction without restarting either process.
        a.post("tool", value="acl-device", options={"peer": b.id, "receive": "link"},
               fp=b.fp, accepted=True)
        for action in ("started", "output", "done"):
            assert a.event("tool")["action"] == action
        b.post("text", id=a.id, fp=a.fp, value="blocked by ACL")
        b.event("started")
        assert b.event("finished")["message"]
        b.event("error")
        # No text offer may be queued ahead of the permitted link.
        assert b.send(a, "send", "https://example.org/acl")["kind"] == "link"
        a.post("settings", quota=1 << 40, rate=1 << 20)
        a.event("disconnected")
        prefs = a.event("ready")
        assert prefs["quota"] == 1 << 40 and prefs["rate"] == 1 << 20
        a.event("peers")
        print("PASS: live ACL, tool scope, relay key, partials, QR, pairing, refusal, text, URL, tree, no overwrite, deep link, PNG, batch, limits")
    finally:
        a.close()
        b.close()
