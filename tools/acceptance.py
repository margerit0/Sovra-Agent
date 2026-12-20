"""离线构建独占验收程序，或只读汇总已指定的专项记录。永不运行产物。"""

import argparse
import hashlib
import json
import math
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import time


def check_path(path):
    """拒绝符号链接、Windows 联接和父目录别名。"""
    for part in (path, *path.parents):
        if part.is_symlink() or (part.exists() and
                getattr(part.lstat(), 'st_file_attributes', 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT):
            raise ValueError('路径存在链接')
    return path


def snapshot(source, probe, dest):
    files = {}

    def copy(path, name):
        if not check_path(path).is_file():
            raise ValueError('缺少普通输入文件')
        data = path.read_bytes()
        target = dest / name
        target.parent.mkdir(parents=True, exist_ok=True)
        with target.open('xb') as stream:
            stream.write(data)
        files[name] = hashlib.sha256(data).hexdigest()

    def visit(directory):
        for path in directory.iterdir():
            if check_path(path).is_dir():
                visit(path)
            else:
                copy(path, path.relative_to(source).as_posix())

    for name in ('go.mod', 'go.sum'):
        copy(source / name, name)
    for name in ('cmd', 'internal', 'tests', 'specs'):
        directory = check_path(source / name)
        if directory.exists():
            visit(directory)
    copy(probe, 'cmd/a01probe/main.go')
    digest = hashlib.sha256(json.dumps(files, sort_keys=True, separators=(',', ':')).encode()).hexdigest()
    return {'digest': digest, 'files': files}


def save(path, data):
    with path.open('x', encoding='utf-8') as stream:
        json.dump(data, stream, indent=2, ensure_ascii=False)


def build(args):
    batch = check_path(args.batch.absolute())
    go = check_path(args.go.absolute())
    if not re.fullmatch(r'[a-z0-9][a-z0-9-]{0,62}', args.run):
        raise ValueError('专项名只支持小写字母、数字和短横线')
    if not go.is_file() or not check_path(batch / 'mods').is_dir():
        raise ValueError('缺少专用工具链或离线模块目录')
    run = batch / ('run-' + args.run)
    run.mkdir(mode=0o700)
    for name in ('tmp', 'profile', 'src'):
        (run / name).mkdir(mode=0o700)
    manifest = snapshot(check_path(batch / 'src'), args.probe.absolute(), run / 'src')
    save(run / 'source-manifest.json', manifest)
    host = 'windows' if os.name == 'nt' else 'linux'
    target = args.target or host
    cache = check_path(batch / ('cache-' + host + '-' + target))
    cache.mkdir(mode=0o700, exist_ok=True)
    env = {key: os.environ[key] for key in ('SystemRoot', 'WINDIR', 'COMSPEC', 'PATHEXT')
           if key in os.environ}
    for key in ('HOME', 'USERPROFILE', 'APPDATA', 'LOCALAPPDATA', 'XDG_CONFIG_HOME'):
        env[key] = str(run / 'profile')
    for key in ('TEMP', 'TMP', 'TMPDIR', 'GOTMPDIR'):
        env[key] = str(run / 'tmp')
    env.update(PATH=str(go.parent), GOENV='off', GOWORK='off', GOTOOLCHAIN='local',
               GOOS=target, CGO_ENABLED='0', GOAUTH='off', GOPROXY='off', GOSUMDB='off',
               GOVCS='*:off', GIT_TERMINAL_PROMPT='0', GOCACHE=str(cache),
               GOMODCACHE=str(batch / 'mods'), GOPATH=str(run / 'gopath'), GOMAXPROCS='2')
    binary = run / ('probe.exe' if target == 'windows' else 'probe')
    cmd = [str(go), 'build', '-trimpath', '-buildvcs=false', '-mod=readonly',
           '-o', str(binary), './cmd/a01probe']
    started = time.monotonic()
    record = {'target': target, 'source_digest': manifest['digest'], 'exit_code': None,
              'args': cmd, 'timed_out': False}
    try:
        with (run / 'build.log').open('xb') as log:
            result = subprocess.run(cmd, cwd=run / 'src', env=env, stdin=subprocess.DEVNULL,
                                    stdout=log, stderr=subprocess.STDOUT, timeout=300)
        record['exit_code'] = result.returncode
        if result.returncode == 0:
            record['binary_digest'] = hashlib.sha256(binary.read_bytes()).hexdigest()
    except subprocess.TimeoutExpired:
        record['timed_out'] = True
    finally:
        record['elapsed_seconds'] = round(time.monotonic() - started, 3)
        save(run / (host + '-build.json'), record)
    print(json.dumps({k: v for k, v in record.items() if k != 'args'}))
    return 0 if 'binary_digest' in record else 1


def read(root, name):
    path = check_path(root / name)
    if not path.exists():
        return None
    if not path.is_file() or path.stat().st_size > 2_000_000:
        raise ValueError('无效记录')
    value = json.loads(path.read_text(encoding='utf-8-sig'))
    if not isinstance(value, dict):
        raise ValueError('无效记录')
    return value


def seconds(data):
    value = (data or {}).get('elapsed_seconds')
    if value is None:
        return None
    if type(value) not in (int, float) or not 0 <= value < math.inf:
        raise ValueError('无效耗时')
    return value


def unsuccessful(data):
    return (any(type(data[key]) is not int or data[key] != 0
                for key in ('exit_code', 'actual_wait_exit_code') if key in data)
            or bool(data.get('timed_out') or data.get('verification_errors'))
            or data.get('same_final_inputs') is False or data.get('same_source_inputs') is False
            or 'fail' in str(data.get('state', '')).lower())


def summarize(root):
    check_path(root)
    final = read(root, 'final-result.json')
    if final is None:
        final = read(root, 'result.json') or {}
    runtime = read(root, 'runtime-result.json')
    if runtime is None:
        runtime = read(root, 'execution.json') or read(root, 'root-read-only-query.json') or {}
    row = {'run': root.name, 'runtime_s': seconds(runtime)}
    failed = read(root, 'first-runtime-failure.json') is not None
    sources = set()
    for data in (final, runtime):
        failed |= unsuccessful(data)
        if 'source_digest' in data:
            sources.add(data['source_digest'])
    for host in ('windows', 'linux'):
        data = read(root, host + '-build.json')
        row[host + '_build_s'] = seconds(data)
        if data is not None:
            code = data.get('exit_code')
            row[host + '_exit'] = code if type(code) is int else None
            failed |= row[host + '_exit'] != 0 or unsuccessful(data)
            if 'source_digest' in data:
                sources.add(data['source_digest'])
    if failed:
        row['record'] = '有失败记录'
    elif len(sources) > 1:
        row['record'] = '输入不一致'
    else:
        row['record'] = {
            'specialty_passed': '专项通过',
            'storage_layer_confirmation_passed': '块层对照通过',
            'nbd_diagnostic_passed': '握手诊断通过',
            'read_only_preflight_completed': '只读预检完成',
            'read_only_capability_query_completed': '能力查询完成',
        }.get(final.get('state'), '待核对')
    return row


def report(roots):
    incomplete = False
    for root in roots:
        try:
            row = summarize(root.absolute())
        except (OSError, ValueError, TypeError):
            row = {'run': root.name, 'record': '记录不可用'}
        print(json.dumps(row, ensure_ascii=False))
        incomplete |= row['record'] in ('有失败记录', '输入不一致', '待核对', '记录不可用')
    return int(incomplete)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    prepare = commands.add_parser('build', help='仅离线构建，无账号、无执行')
    for option in ('batch', 'go', 'probe'):
        prepare.add_argument('--' + option, type=Path, required=True)
    prepare.add_argument('--run', required=True)
    prepare.add_argument('--target', choices=('windows', 'linux'))
    commands.add_parser('report', help='逐目录显示已有记录，不判定任务完成').add_argument(
        'roots', nargs='+', type=Path)
    args = parser.parse_args()
    if args.command == 'report':
        return report(args.roots)
    try:
        return build(args)
    except (OSError, ValueError) as error:
        parser.error(str(error))


if __name__ == '__main__':
    sys.exit(main())
