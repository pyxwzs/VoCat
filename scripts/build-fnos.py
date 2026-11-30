#!/usr/bin/env python3
"""Package official VoCat binaries with a separately compiled persistent update helper."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import tarfile

ROOT = Path(__file__).resolve().parents[1]
ARCHES = {'arm64': ('arm', 183), 'amd64': ('x86', 62)}

def fetch(url, path):
    if url.startswith("https://github.com/"):
        url = "https://gh-proxy.org/" + url
    subprocess.run(["curl", "--fail", "--location", "--silent", "--show-error",
                    "--retry", "3", "--max-time", "180", url, "-o", str(path)], check=True)

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--tag', default='v0.3.36')
    parser.add_argument('--arch', choices=ARCHES, action='append')
    parser.add_argument('--fnpack', default=os.environ.get('FNPACK_BIN', 'fnpack'))
    parser.add_argument('--upgrade-test', action='store_true', help='Build an isolated older-version upgrade test app on port 7575')
    parser.add_argument('--binary-dir', type=Path, help='Package locally compiled binaries and SHA256SUMS')
    parser.add_argument('--output-dir', type=Path, default=ROOT / 'build' / 'fnos-output')
    args = parser.parse_args()
    if not args.tag.startswith('v') or any(c not in 'v0123456789.-abcdefghijklmnopqrstuvwxyz' for c in args.tag):
        parser.error('invalid release tag')
    work = ROOT / 'build' / 'fnos' / args.tag
    work.mkdir(parents=True, exist_ok=True)
    output = args.output_dir
    output.mkdir(parents=True, exist_ok=True)
    base = f'https://github.com/pyxwzs/VoCat/releases/download/{args.tag}'
    sums = work / 'SHA256SUMS'
    if args.binary_dir:
        shutil.copyfile(args.binary_dir / 'SHA256SUMS', sums)
    else:
        fetch(f'{base}/SHA256SUMS', sums)
    expected = {line.split()[1].lstrip('*'): line.split()[0] for line in sums.read_text().splitlines() if len(line.split()) == 2}
    for arch in args.arch or ARCHES:
        platform, machine = ARCHES[arch]
        name = f'vocat-linux-{arch}'
        binary = work / name
        cached = ROOT / 'build' / 'fnos-downloads' / name
        if args.binary_dir:
            shutil.copyfile(args.binary_dir / name, binary)
        elif cached.exists() and hashlib.sha256(cached.read_bytes()).hexdigest() == expected.get(name):
            shutil.copyfile(cached, binary)
        else:
            fetch(f'{base}/{name}', binary)
        digest = hashlib.sha256(binary.read_bytes()).hexdigest()
        if digest != expected.get(name):
            raise RuntimeError(f'checksum mismatch: {name}')
        data = binary.read_bytes()
        if data[:6] != b'\x7fELF\x02\x01' or struct.unpack_from('<H', data, 18)[0] != machine:
            raise RuntimeError(f'incorrect ELF architecture: {name}')
        # Require a static executable, as promised by the upstream release.
        phoff = struct.unpack_from('<Q', data, 32)[0]
        phsize, phnum = struct.unpack_from('<HH', data, 54)
        if any(struct.unpack_from('<I', data, phoff + i * phsize)[0] == 3 for i in range(phnum)):
            raise RuntimeError(f'unexpected dynamic loader: {name}')
        stage = work / f'package-{arch}'
        if stage.exists(): shutil.rmtree(stage)
        shutil.copytree(ROOT / 'packaging' / 'fnos', stage)
        manifest = stage / 'manifest'
        manifest.write_text(manifest.read_text().replace('platform = arm', f'platform = {platform}'))
        appname = 'vocat'
        if args.upgrade_test:
            appname = 'vocat-upgrade-test'
            for rel in ['manifest', 'app/ui/config', 'app/bin/launch', 'app/bin/launch-helper', 'cmd/main',
                        'cmd/uninstall_init', 'cmd/upgrade_init', 'wizard/install']:
                path = stage / rel
                text = path.read_text()
                text = text.replace('/var/apps/vocat/', '/var/apps/vocat-upgrade-test/')
                text = text.replace('vocat-fpk.service', 'vocat-upgrade-test.service')
                text = text.replace('vocat-fpk-helper.service', 'vocat-upgrade-test-helper.service')
                text = text.replace('vocat.Application', 'vocat-upgrade-test.Application')
                if rel == 'manifest':
                    text = text.replace('appname = vocat\n', 'appname = vocat-upgrade-test\n')
                    text = text.replace('display_name = VoCat\n', 'display_name = VoCat 升级测试\n')
                if rel == 'app/ui/config':
                    text = text.replace('"title": "VoCat"', '"title": "VoCat 升级测试"')
                path.write_text(text)
            privilege = stage / 'config/privilege'
            obj = json.loads(privilege.read_text())
            obj.update(username='vocat_upgrade_test', groupname='vocat_upgrade_test')
            privilege.write_text(json.dumps(obj, indent=2))
        target = stage / 'app' / 'bin' / 'vocat'
        shutil.copyfile(binary, target)
        target.chmod(0o755)
        helper = stage / 'app/bin/fnos-update-proxy'
        subprocess.run(['go', 'build', '-trimpath', '-ldflags=-s -w', '-o', str(helper),
                        './cmd/fnos-update-proxy'], cwd=ROOT,
                       env={**os.environ, 'GOOS':'linux', 'GOARCH':arch, 'CGO_ENABLED':'0'}, check=True)
        helper.chmod(0o755)
        for f in (stage / 'cmd').iterdir():
            subprocess.run(['bash', '-n', str(f)], check=True)
        for launcher in ['launch', 'launch-helper']:
            subprocess.run(['bash', '-n', str(stage / 'app/bin' / launcher)], check=True)
        for f in ['config/privilege', 'config/resource', 'app/ui/config', 'wizard/install']:
            json.loads((stage / f).read_text())
        subprocess.run([str(Path(args.fnpack).resolve()) if '/' in args.fnpack else args.fnpack, 'build', '-d', str(stage)], cwd=work, check=True)
        package = output / f'VoCat-{arch}.fpk'
        if args.upgrade_test:
            package = output / f'VoCat-upgrade-test-{args.tag}-{arch}.fpk'
        shutil.move(str(work / f'{appname}.fpk'), package)
        # Reverse-audit the actual artifact, not just the staging tree.
        import io
        with tarfile.open(package) as outer:
            with tarfile.open(fileobj=io.BytesIO(outer.extractfile('app.tgz').read())) as app:
                member = next(m for m in app.getmembers() if m.name.lstrip('./') == 'bin/vocat')
                assert hashlib.sha256(app.extractfile(member).read()).hexdigest() == digest
                assert member.mode & 0o111
                helper_member = next(m for m in app.getmembers() if m.name.lstrip('./') == 'bin/fnos-update-proxy')
                assert hashlib.sha256(app.extractfile(helper_member).read()).digest() == hashlib.sha256(helper.read_bytes()).digest()
                assert helper_member.mode & 0o111
        (output / f'{package.name}.sha256').write_text(f'{hashlib.sha256(package.read_bytes()).hexdigest()}  {package.name}\n')
        print(f'Verified {package}: upstream {args.tag}, {arch}', flush=True)

if __name__ == '__main__': main()
