"""Send one file or directory with TailShare. Requires Python 3.9+."""
import argparse
import json
from pathlib import Path
import subprocess
import sys


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("peer", help="verified peer ID from tailshare peers")
    parser.add_argument("path", type=Path)
    parser.add_argument("--exe", default="tailshare")
    parser.add_argument("--lan", help="local LAN IPv4 for a LAN peer")
    args = parser.parse_args()
    network = ["--lan", args.lan] if args.lan else []
    # Pass an argument vector directly. Never interpolate a path into a shell.
    command = [args.exe, "send", *network, "--peer", args.peer, "--progress",
               "--timeout", "2h", "file", str(args.path.absolute())]
    # The one-shot command emits at most one short result on stdout.
    # Drain stderr as it arrives, even during long transfers.
    with subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, text=True, encoding="utf-8",
                          errors="replace") as proc:
        for line in proc.stderr:
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                print(line.rstrip(), file=sys.stderr)
                continue
            if event["type"] == "progress":
                print(f"{event['done']} / {event['total']} bytes", file=sys.stderr)
        result = proc.stdout.read()
        if proc.wait():
            return proc.returncode
        receipt = json.loads(result)
        if receipt != {"type": "delivered", "peer": args.peer}:
            raise RuntimeError("Missing delivery receipt")
        print(result, end="")
        return 0


if __name__ == "__main__":
    sys.exit(main())
