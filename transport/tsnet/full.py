"""Build the opt-in tsnet embedded library without touching the Lite module."""
# SPDX-License-Identifier: BSD-3-Clause
from pathlib import Path
import argparse
import json
import os
import subprocess
import tempfile

root = Path(__file__).resolve().parents[2]
here = Path(__file__).resolve().parent
bindings = root / 'bindings/c'
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('output', type=Path)
parser.add_argument('--quic',action='store_true',help='include the AGPL-licensed QUIC adapter')
parser.add_argument('--test', action='store_true')
args = parser.parse_args()
with tempfile.TemporaryDirectory() as tmp:
    work = Path(tmp).resolve()
    env = dict(os.environ, GOWORK='off')
    subprocess.run(['go', 'work', 'init', str(bindings), str(here)], cwd=work, env=env, check=True)
    env['GOWORK'] = str(work / 'go.work')
    overlay = work / 'overlay.json'
    overlay.write_text(json.dumps({'Replace': {
        str(bindings / 'embedded/net_backend_tsnet.go'): str(here / 'embedded.go.txt'),
    }}), encoding='utf-8')
    flags = ['-tags=ts_omit_logtail' + (',tailshare_quic' if args.quic else ''), '-overlay=' + str(overlay)]
    if args.test:
        subprocess.run(['go', 'test', *flags, './embedded'], cwd=bindings, env=env, check=True)
    subprocess.run(['go', 'build', *flags, '-trimpath', '-ldflags=-s -w', '-buildmode=c-shared',
                    '-o', str(args.output.resolve()), './embedded'], cwd=bindings, env=env, check=True)
