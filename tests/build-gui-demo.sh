#!/bin/sh
# Build a UI-only Windows sample without changing production files.
set -eu
cd "$(dirname "$0")/../desktop"
work=$(mktemp -d)
trap 'rm -f "$work"/gui*.go "$work"/overlay.json "$work"/main.go; rmdir "$work"' EXIT
python3 - "$work" <<'PY'
from pathlib import Path
import sys,json
work=Path(sys.argv[1])
overlay={str(Path("gui_demo_windows.go").absolute()):str(Path("../tests/gui_demo.go.txt").resolve())}
def edit(name,*pairs):
    source=Path(name)
    text=source.read_text()
    for a,b in pairs:
        assert a in text,a
        text=text.replace(a,b)
    path=work/name
    path.write_text(text)
    overlay[str(source.resolve())]=str(path)
edit("main.go",('func main() {','func main(){windowsDesktop()}\nfunc disabledCLI() {'))
edit("gui_windows.go",('g.connect("")','populateDemo(g)'),('win.DragAcceptFiles(g.h, true)',''),('g.drop(win.HDROP(w))','return 0'),('if (len(g.running) > 0 || len(g.inbox.waiting) != 0)', 'if false'),('wide("TailShare"), win.WS_OVERLAPPEDWINDOW','wide("TailShare · Demo"), win.WS_OVERLAPPEDWINDOW'))
edit("gui_actions_windows.go",('func (g *desktopWindow) refresh() {','func (g *desktopWindow) refresh() {}\nfunc (g *desktopWindow) disabledRefresh() {'))
edit("gui_gdi_windows.go",('if run == nil {\n\t\treturn','if key!="exit" && key!="quit" && key!="tray" && !strings.HasPrefix(key,"page") && !strings.HasPrefix(key,"peer") {return}; if run==nil{\n return'))
(work/"overlay.json").write_text(json.dumps({"Replace":overlay}))
PY
mkdir -p ../../tailsocks/tmp
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -overlay "$work/overlay.json" -trimpath -ldflags="-s -w" -o ../../tailsocks/tmp/p3-gui-demo.exe .
sha256sum ../../tailsocks/tmp/p3-gui-demo.exe
