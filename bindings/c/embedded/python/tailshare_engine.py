"""TailShare embedded ABI v1. The caller supplies a trusted native library."""
from ctypes import (CDLL, POINTER, byref, c_char_p, c_int, c_size_t, c_uint32,
                    c_uint64, c_void_p, create_string_buffer)
import json
from pathlib import Path


class EngineError(RuntimeError):
    def __init__(self, code):
        super().__init__(code)
        self.code = code


def check(status):
    if status:
        codes = {1: "invalid", 2: "closed", 3: "init", 4: "busy"}
        raise EngineError(codes.get(status, "abi"))


def encode(obj):
    return json.dumps(obj, ensure_ascii=False, allow_nan=False).encode("utf-8")


class Engine:
    """Close explicitly or use a 'with' statement. Use one poller per engine."""

    def __init__(self, library, profile, **options):
        lib = self._lib = CDLL(str(Path(library).resolve(strict=True)))
        lib.ts_engine_version.argtypes = []
        lib.ts_engine_version.restype = c_uint32
        if lib.ts_engine_version() != 1:
            raise EngineError("unsupported")
        lib.ts_engine_open.argtypes = [c_char_p, c_size_t, POINTER(c_uint64)]
        lib.ts_engine_open.restype = c_int
        lib.ts_engine_close.argtypes = [c_uint64]
        lib.ts_engine_close.restype = c_int
        lib.ts_engine_call.argtypes = [c_uint64, c_char_p, c_size_t, c_void_p, c_size_t]
        lib.ts_engine_call.restype = c_int
        options["profile"] = str(Path(profile).absolute())
        data = encode(options)
        handle = c_uint64()
        check(lib.ts_engine_open(data, len(data), byref(handle)))
        self._handle = handle.value

    def close(self):
        if self._handle:
            handle, self._handle = self._handle, 0
            check(self._lib.ts_engine_close(handle))

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()

    def call(self, op, **args):
        data = encode(dict(args, op=op))
        buf = create_string_buffer(1048577)
        check(self._lib.ts_engine_call(self._handle, data, len(data), buf, len(buf)))
        reply = json.loads(buf.value)
        if reply["code"] != "ok":
            raise EngineError(reply["code"])
        return reply

    def status(self):
        return self.call("status")

    def send_file(self, peer, path, **meta):
        return self.call("send", peer=peer, kind="file",
                         path=str(Path(path).absolute()), **meta)["id"]

    def send_text(self, peer, text, *, link=False):
        kind = "link" if link else "text"
        return self.call("send", peer=peer, kind=kind, text=text)["id"]

    def poll(self, timeout_ms=1000):
        try:
            return self.call("poll", timeout_ms=timeout_ms)["event"]
        except EngineError as exc:
            if exc.code != "timeout":
                raise
            return None

    def accept(self, offer_id):
        self.call("accept", id=offer_id)

    def reject(self, offer_id):
        self.call("reject", id=offer_id)

    def cancel(self, transfer_id, *, discard=False):
        self.call("discard" if discard else "cancel", id=transfer_id)
