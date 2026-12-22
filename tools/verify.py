"""按批前基线制定验证计划，默认从 Windows 调度本机和 WSL。"""

import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
RUNS = ROOT / '.sovra/verify'
WEEK = 7 * 86400
GO_DIRS = ('cmd/', 'internal/', 'tests/')
TEST = re.compile(r'^func (Test[A-Z0-9_]\w*)\(t \*testing\.T\) \{.*?^\}', re.M | re.S)


def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT, env=dict(
        os.environ, GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM='1', GIT_TERMINAL_PROMPT='0'))


def paths(*args):
    return set(git(*args).decode().rstrip('\0').split('\0')) - {''}


def changes(base):
    return sorted(paths('diff', '--no-renames', '--name-only', '-z', base, '--') |
                  paths('ls-files', '-z', '--others', '--exclude-standard'))


def docs(path):
    if path.startswith(('tools/', 'spikes/')) and not path.endswith('.go'):
        return True
    return path.endswith('.md') and '/contracts/' not in path and not path.startswith(GO_DIRS)


def run_inputs(files, level):
    return [p for p in files if not level or not docs(p)]


def local_cases(old, new):
    # 只接受经人工核定的、已有顶层测试体内的调整。增删、辅助函数及指令变更升级。
    if TEST.sub(r'\1', old) != TEST.sub(r'\1', new):
        return []
    before = {m[1]: m[0] for m in TEST.finditer(old)}
    return [m[1] for m in TEST.finditer(new) if m[0] != before.get(m[1])]


def changed_tests(base, path):
    if path not in paths('ls-tree', '-r', '-z', '--name-only', base, '--', path):
        return []
    old = git('show', base + ':' + path).decode().replace('\r\n', '\n')
    return local_cases(old, (ROOT / path).read_text(encoding='utf-8'))


def classify(files, base, reviewed, due):
    product = run_inputs(files, 2)
    if not product and files:
        return 0, {}, '文档或工具，另验受影响工具和实验'
    if not product or due:
        return 3, {}, '基线无差异或双端周期回归到期'
    scope = {}
    for path in product:
        package = './' + str(Path(path).parent).replace('\\', '/')
        if not (ROOT / path).is_file() or not path.startswith(GO_DIRS):
            return 3, {}, '依赖、删除、契约或未知范围'
        if path.endswith('_test.go') and not re.search(r'(fixture|helper|testmain|_linux|_windows|t026_)', path):
            names = changed_tests(base, path)
            if names and not (set(names) & {'TestF03T026Identity', 'TestF03T026ProcessExit', 'TestF03T026ExitSafety'}):
                if package != './tests/integration':
                    scope[package] = []
                    continue
                if reviewed:
                    scope.setdefault(package, []).extend(names)
                    continue
        if reviewed and re.fullmatch(r'cmd/sovra/(main|ctl|local)\.go', path):
            scope[package] = []
            continue
        return 3, {}, '生产边界、共享夹具或影响不明'
    return 2, scope, '局部改动，普通全量与受影响范围竞态'


def make_plan(args, changed, base, due):
    level, scope, reason = classify(changed, base, args.reviewed_local, due)
    if args.wsl_v3 and (args.mode != 'targeted' or not args.race or args.local):
        raise ValueError('--wsl-v3 仅用于双端 targeted --race 诊断')
    if args.mode == 'full':
        level, scope, reason = 3, {}, '显式全量'
    if args.mode == 'targeted':
        if not args.package:
            raise ValueError('定向检查需要 --package')
        level, scope, reason = 1, {args.package: args.test}, '仅本项定向'
    elif args.test or args.package or args.race:
        raise ValueError('仅 targeted 接受 --package、--test 和 --race')
    if args.journey and args.mode != 'batch':
        raise ValueError('--journey 仅用于批末')
    if args.journey and level == 2:
        scope.setdefault('./tests/integration', []).extend(args.journey)
    if level == 2 and './cmd/sovra' in scope and not args.journey:
        return dict(level=3, scope={}, reason='入口改动缺旅程', race=True, shards=args.shards)
    for package, names in scope.items():
        if not re.fullmatch(r'\./(?:internal|tests|cmd)(?:/[a-zA-Z0-9_-]+)+', package):
            raise ValueError('无效包名')
        if any(not re.fullmatch(r'(?:Test|Fuzz|Example)\w*', n) for n in names):
            raise ValueError('需要完整顶层用例名')
    plan = dict(level=level, scope=scope, reason=reason,
                race=level >= 2 or args.race, shards=args.shards)
    if args.wsl_v3:
        plan['wsl_v3'] = True
    return plan


def tool_digest():
    return hashlib.sha256(b''.join((ROOT / 'tools' / f).read_bytes()
                                   for f in ('verify.py', 'verify_go.py'))).hexdigest()


def snapshot(dest=None):
    files = paths('ls-files', '-z', '--cached', '--others', '--exclude-standard')
    digest = hashlib.sha256()
    for name in sorted(files):
        if not (name.startswith(GO_DIRS) or name in ('go.mod', 'go.sum')
                or name.startswith('specs/') and '/contracts/' in name):
            if name.endswith('.go') or name in ('go.work', 'go.work.sum'):
                raise ValueError('发现未登记的 Go 输入 ' + name)
            continue
        path = ROOT / name
        if path.resolve() != path or path.is_symlink():
            raise ValueError('验证输入不能包含链接')
        if not path.exists():
            continue
        data = path.read_bytes()
        # Windows checkout 可自动改行尾。仅规范化仓库中按 LF 提交的文本输入。
        if path.suffix in ('.go', '.sql', '.json', '.md', '.mod', '.sum') and b'\0' not in data:
            data = data.replace(b'\r\n', b'\n')
        digest.update(name.encode() + b'\0' + hashlib.sha256(data).digest())
        if dest:
            target = dest / name
            target.parent.mkdir(exist_ok=True, parents=True)
            target.write_bytes(data)
    return digest.hexdigest()


def read(path):
    return json.loads(path.read_text(encoding='utf-8'))


def proof(directory):
    digest = hashlib.sha256()
    for path in sorted(directory.glob('*/*')):
        if path.suffix in ('.log', '.json'):
            digest.update(path.relative_to(directory).as_posix().encode() + b'\0')
            digest.update(hashlib.sha256(path.read_bytes()).digest())
    return digest.hexdigest()


def previous():
    if RUNS.exists():
        for path in sorted(RUNS.glob('*/summary.json'), reverse=True):
            info = read(path)
            if info['dual'] and info['plan']['level'] == 3 and not info.get('reuse'):
                if info['passed'] and info.get('proof') == proof(path.parent):
                    return path.parent
                return None
    return None


def reusable(run, summary):
    if not re.fullmatch(r'\d{8}-\d{6}-[0-9a-f]{8}', run):
        raise ValueError('无效验证编号')
    directory = RUNS / run
    old = read(directory / 'summary.json')
    if (not old['passed'] or old.get('reuse') or not old['dual'] or not summary['dual']
            or not 0 <= time.time() - old['started'] < WEEK or old.get('proof') != proof(directory)
            or any(old.get(k) != summary[k] for k in ('digest', 'tool'))
            or any(old['plan'].get(k) != summary['plan'].get(k)
                   for k in ('level', 'scope', 'race', 'shards'))):
        raise ValueError('原证据不完整、输入变化或不适用')
    for item in RUNS.glob('????????-??????-????????'):
        if item.name > run and item.name != summary['id']:
            path = item / 'summary.json'
            if not path.exists() or not read(path)['passed']:
                raise ValueError('存在后续失败或未完成的验证')
    return {side: read(directory / side / 'result.json')['environment'] for side in ('win', 'wsl')}


def weights(path):
    result = {'plain': {}, 'race': {}}
    if path and path.is_file():
        for label, job in read(path)['jobs'].items():
            for case, elapsed in job.get('durations', {}).items():
                if case.startswith('sovra/tests/integration.'):
                    result[label.split('-')[0]][case.split('.')[-1]] = elapsed
    return result


def wslpath(path):
    return subprocess.check_output(['wsl.exe', '--exec', 'wslpath', '-a', str(path)],
                                   encoding='utf-8').strip()


def platform_run(side, directory, plan, last, reuse):
    remote = side == 'wsl'
    prefix = ['wsl.exe', '--cd', wslpath(ROOT), '--exec'] if remote else []
    python = 'python3' if remote else sys.executable
    git_cmd = ['git']
    if remote:
        git_dir = Path(git('rev-parse', '--absolute-git-dir').decode().strip())
        git_cmd += ['--git-dir=' + wslpath(git_dir), '--work-tree=.']
    if plan['level'] != 1:
        checks = [[python, '-B', '-X', 'utf8', 'tools/check_sdd.py'],
                  [python, '-B', '-X', 'utf8', '-m', 'unittest', 'discover', '-s', 'tools', '-v'],
                  git_cmd + ['diff', '--check'], git_cmd + ['diff', '--cached', '--check']]
        with (directory / (side + '-checks.log')).open('xb', buffering=0) as log:
            for cmd in checks:
                log.write((' '.join(cmd[1:]) + '\n').encode())
                rc = subprocess.run(prefix + cmd, cwd=ROOT, stdout=log, stderr=subprocess.STDOUT).returncode
                log.write(f'\nexit={rc}\n'.encode())
                if rc:
                    raise RuntimeError(f'{side} 检查失败，见 {side}-checks.log')
    if not plan['level']:
        return
    if remote:
        settings = dict(path=os.getenv('SOVRA_WSL_PATH', '/usr/local/go/bin:/usr/bin:/bin'),
                        cc='gcc', proxy=os.getenv('SOVRA_WSL_PROXY'),
                        cache=os.getenv('SOVRA_WSL_CACHE', wslpath(RUNS / 'cache-wsl')))
        if plan.get('wsl_v3'):
            settings['amd64'] = 'v3'
    else:
        settings = dict(path=os.environ['PATH'], cc=os.getenv('CC', 'gcc'),
                        proxy=os.getenv('SOVRA_GO_PROXY'),
                        cache=os.getenv('SOVRA_CACHE', str(RUNS / ('cache-' + side))))
    settings['weights'] = weights(last / side / 'result.json' if last else None)
    request = dict(plan=plan, settings=settings, reuse=reuse.get(side),
                   output=(directory / side).relative_to(ROOT).as_posix())
    result = subprocess.run(prefix + [python, '-B', '-X', 'utf8', 'tools/verify_go.py'], cwd=ROOT,
                            input=json.dumps(request).encode())
    if result.returncode or not read(directory / side / 'result.json')['passed']:
        raise RuntimeError(side + ' Go 回归失败')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('mode', choices=['targeted', 'batch', 'full'])
    parser.add_argument('--base', default='HEAD', help='批前提交')
    parser.add_argument('--plan', action='store_true', help='只看方案')
    parser.add_argument('--local', action='store_true', help='仅本机诊断，不能作为双端通过')
    parser.add_argument('--shards', type=int, choices=range(1, 5), default=2)
    parser.add_argument('--package')
    parser.add_argument('--test', action='append', default=[])
    parser.add_argument('--race', action='store_true')
    parser.add_argument('--wsl-v3', action='store_true', help='仅定向诊断 WSL amd64.v3 竞态运行时')
    parser.add_argument('--reviewed-local', action='store_true', help='已核定只改局部测试体或命令显示')
    parser.add_argument('--journey', action='append', default=[], help='L2 追加集成用例')
    parser.add_argument('--reuse', help='复用已核实、输入相同的双端 Go 记录编号')
    args = parser.parse_args()
    base = git('rev-parse', '--verify', '--end-of-options', args.base + '^{commit}').decode().strip()
    changed = changes(base)
    last = previous()
    due = not last or not 0 <= time.time() - read(last / 'summary.json')['started'] < WEEK
    plan = make_plan(args, changed, base, due)
    print(json.dumps(plan, ensure_ascii=False), flush=True)
    if args.plan:
        return 0
    if os.name != 'nt' and not args.local:
        parser.error('在 Windows 调度双端，单机诊断加 --local')
    directory = RUNS / (time.strftime('%Y%m%d-%H%M%S-') + uuid.uuid4().hex[:8])
    directory.mkdir(parents=True)
    print(directory.relative_to(ROOT), flush=True)
    summary = dict(plan=plan, started=time.time(), base=base, dual=not args.local,
                   passed=False, changed=changed, id=directory.name, reuse=args.reuse)
    sides = ['win' if os.name == 'nt' else 'linux']
    if not args.local:
        sides.append('wsl')
    try:
        summary['tool'] = tool_digest()
        reuse = {}
        if args.reuse and (plan['level'] < 2 or args.mode == 'full' or due):
            raise ValueError('只允许在未到期的批末复用，显式全量必须新跑')
        if plan['level']:
            summary['digest'] = snapshot(directory / 'src')
            if make_plan(args, changes(base), base, due) != plan:
                raise ValueError('制定计划时输入变化，请重新核对范围')
            if args.reuse:
                reuse = reusable(args.reuse, summary)
        with ThreadPoolExecutor(len(sides)) as pool:
            list(pool.map(lambda side: platform_run(side, directory, plan, last, reuse), sides))
        if (run_inputs(changed, plan['level']) != run_inputs(changes(base), plan['level'])
                or tool_digest() != summary['tool']
                or plan['level'] and summary['digest'] != snapshot()):
            raise ValueError('验证中输入变化，结果不得放行')
        summary['proof'] = proof(directory)
        summary['passed'] = True
    except Exception as exc:
        summary['error'] = str(exc)
        raise
    finally:
        summary['seconds'] = round(time.time() - summary['started'], 3)
        (directory / 'summary.json').write_text(json.dumps(summary, indent=2), encoding='utf-8')
        if (directory / 'src').is_dir():
            shutil.rmtree(directory / 'src')
    print(f"完成 L{plan['level']} {sides} {summary['seconds']}s")
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except (ValueError, RuntimeError, OSError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
