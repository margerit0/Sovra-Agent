"""隔离 Go 回归的本机执行器。由 verify.py 启动，两个平台分别发现用例。"""

from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
import platform
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import time

INTEGRATION = 'sovra/tests/integration'
# 需要独立授权的系统专项。不能借分片启动它们。
SPECIAL = {'TestF03T026Identity', 'TestF03T026ProcessExit', 'TestF03T026ExitSafety'}
EARLY = {INTEGRATION: {'TestSwitchIntentInterleaving', 'TestB07RolePaidBarrier'},
         'sovra/internal/engine': {'TestPrepareChargeRollbackAndNarrow'}}
SYMLINK = 'sovra/internal/runner.TestObserveFileGuards/symlink'


def partition(names, weights, count):
    groups = [[] for _ in range(count)]
    totals = [0.0] * count
    for name in sorted(names, key=lambda n: (-weights.get(n, 1), n)):
        index = min(range(count), key=lambda i: (totals[i], len(groups[i])))
        groups[index].append(name)
        totals[index] += max(0.01, weights.get(name, 1))
    return [group for group in groups if group]


def inventory(events):
    result = defaultdict(set)
    for event in events:
        if event['Action'] == 'output':
            name = event['Output'].strip()
            if re.fullmatch(r'(?:Test|Fuzz|Example)\w*', name):
                result[event['Package']].add(name)
    return dict(result)


def audit(events, expected):
    starts, ends = Counter(), Counter()
    passed, skipped, durations = set(), [], {}
    first = None
    for event in events:
        action = event['Action']
        pkg, name = event.get('Package', ''), event.get('Test', '')
        key = pkg + '.' + name
        if action in ('fail', 'build-fail'):
            first = first or key
        if not name:
            if action == 'pass':
                passed.add(pkg)
            continue
        if action == 'run':
            starts[key] += 1
        if action in ('fail', 'skip', 'pass'):
            ends[key] += 1
            if action == 'skip':
                skipped.append(key)
            if '/' not in name:
                durations[key] = event.get('Elapsed', 0)
    wanted = {p + '.' + n for p, names in expected.items() for n in names}
    missing = wanted.symmetric_difference(durations)
    if missing or not wanted or starts != ends or any(n != 1 for n in ends.values()):
        first = first or f'用例不符或未结束 {sorted(missing)[:5]}'
    if set(expected) != passed:
        first = first or '测试包未完整通过'
    for key in skipped:
        if os.name != 'nt' or key != SYMLINK:
            first = first or '跳过 ' + key
    return dict(first_error=first, skipped=skipped, durations=durations,
                tests=len(durations), subtests=sum(ends.values()) - len(durations))


def environment(cache, tmp, settings):
    env = {k: os.environ[k] for k in ('SystemRoot', 'WINDIR', 'COMSPEC', 'PATHEXT') if k in os.environ}
    for key in ('TEMP', 'TMP', 'TMPDIR', 'GOTMPDIR', 'HOME', 'USERPROFILE', 'APPDATA',
                'LOCALAPPDATA', 'XDG_CONFIG_HOME'):
        env[key] = str(tmp)
    proxy = settings.get('proxy') or 'off'
    if proxy != 'off' and (not proxy.startswith('file:///') or any(c in proxy for c in ',|')):
        raise ValueError('仅允许离线文件代理')
    env.update(PATH=settings['path'], CC=settings['cc'], GOMODCACHE=str(cache / 'mods'),
               GOCACHE=str(cache / 'build'), GOPATH=str(tmp / 'gp'), GOENV='off', GOWORK='off',
               GOAUTH='off', GOPROXY=proxy, GOSUMDB='off', GOVCS='*:off', GOTOOLCHAIN='local',
               CGO_ENABLED='1', GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM='1',
               GIT_TERMINAL_PROMPT='0', GOFLAGS='-buildvcs=false -mod=readonly')
    if settings.get('amd64') == 'v3':
        env['GOAMD64'] = 'v3'
    return env


class Runner:
    def __init__(self, plan, output, root, settings):
        self.plan, self.output, self.root = plan, output, root
        self.settings = settings
        self.cache = Path(settings['cache']).absolute()
        self.report = dict(jobs={}, excluded={}, passed=False)
        self.source = root / 'src'

    def execute(self, label, cmd, expected=None):
        tmp = self.root / label
        tmp.mkdir()
        env = environment(self.cache, tmp, self.settings)
        started = time.monotonic()
        record = {'command': cmd, 'exit': None}
        self.report['jobs'][label] = record
        print(label, flush=True)
        log = self.output / (label + '.log')
        with log.open('xb') as stream:
            proc = subprocess.run(cmd, cwd=self.source, env=env, stdin=subprocess.DEVNULL,
                                  stdout=stream, stderr=subprocess.STDOUT)
        record.update(exit=proc.returncode, seconds=round(time.monotonic() - started, 3))
        lines = log.read_text(encoding='utf-8', errors='replace').splitlines()
        events = []
        if '-json' in cmd:
            for line in lines:
                if line.startswith('{'):
                    events.append(json.loads(line))
        if expected is not None:
            record.update(audit(events, expected))
        if proc.returncode or record.get('first_error'):
            record['first_error'] = record.get('first_error') or f'{label} 退出 {proc.returncode}'
            raise RuntimeError(f"{label} {record['first_error']}，见 {log.name}")
        return events if '-json' in cmd else lines

    def suite(self, race):
        label = 'race' if race else 'plain'
        cmd = ['go', 'test', '-json', '-count=1', '-p', '3', '-timeout=3600s']
        if race:
            cmd.append('-race')
        scope = self.plan['scope'] if self.plan['level'] == 1 or (
            race and self.plan['level'] == 2) else {}
        packages = list(scope) or ['./...']
        if scope and all(scope.values()):
            # 精确选择时直接核对实跑事件，避免为列名重复链接整包。
            tests = {'sovra' + path[1:]: set(names) for path, names in scope.items()}
        else:
            tests = inventory(self.execute(label + '-list', cmd + ['-list', '.', *packages]))
        for path, selected in scope.items():
            pkg = 'sovra' + path[1:]
            if pkg not in tests or set(selected) - tests[pkg]:
                raise ValueError('定向包或用例未命中 ' + path)
            if selected:
                tests[pkg] = set(selected)
        integration = tests.pop(INTEGRATION, set())
        excluded = sorted(integration & SPECIAL)
        if excluded and scope.get('./tests/integration'):
            raise ValueError('不能在隔离回归中指定系统专项')
        self.report['excluded'][label] = excluded
        integration -= SPECIAL
        if not integration and not tests:
            raise ValueError('零用例')
        if not scope and not integration:
            raise ValueError('未发现集成测试')

        def run(item):
            key, wanted, filtered = item
            args = cmd.copy()
            if filtered:
                names = sorted(set.union(*wanted.values()))
                args.extend(['-run', '^(' + '|'.join(names) + ')$'])
            elif done:
                args.extend(['-skip', '^(' + '|'.join(sorted(done)) + ')$'])
            self.execute(label + '-' + key, args + list(wanted), wanted)

        # 先执行历史易失败项，同一轮不再重复运行它们。
        done = set()
        if not scope:
            for pkg, priority in EARLY.items():
                remaining = integration if pkg == INTEGRATION else tests.get(pkg, set())
                early = remaining & priority
                if early:
                    run(('early-' + pkg.split('/')[-1], {pkg: early}, True))
                    remaining -= early
                    if pkg != INTEGRATION:
                        done.update(early)
                        if not remaining:
                            del tests[pkg]
        jobs = []
        for i, group in enumerate(partition(integration, self.settings['weights'].get(label, {}),
                                            self.plan['shards'])):
            jobs.append((str(i), {INTEGRATION: set(group)}, True))
        if scope:
            for i, (pkg, names) in enumerate(tests.items()):
                jobs.append((f'pkg{i}', {pkg: names}, True))
        elif tests:
            jobs.append(('other', tests, False))
        with ThreadPoolExecutor(self.plan['shards'] + 1) as pool:
            list(pool.map(run, jobs))

    def verify(self, reuse):
        plan = self.plan
        shutil.copytree(self.output.parent / 'src', self.source)
        self.report['version'] = self.execute('version', ['go', 'version'])[0]
        signature = [self.report['version'], platform.platform(),
                     self.execute('compiler', [self.settings['cc'], '--version']),
                     {k: v for k, v in self.settings.items() if k != 'weights'}]
        self.report['environment'] = hashlib.sha256(json.dumps(signature, sort_keys=True).encode()).hexdigest()
        if reuse:
            if self.report['environment'] != reuse:
                raise ValueError('工具链或平台变化，请重新验证')
            self.report['passed'] = True
            return
        if plan['level'] >= 2:
            if self.execute('format', ['gofmt', '-l', 'cmd', 'internal', 'tests']):
                raise ValueError('Go 格式未通过')
            self.execute('vet', ['go', 'vet', './...'])
        self.suite(False)
        if plan['race']:
            self.suite(True)
        self.report['passed'] = True


def main():
    request = json.load(sys.stdin)
    output = Path(request['output'])
    output.mkdir()
    with tempfile.TemporaryDirectory(prefix='sv-') as name:
        runner = Runner(request['plan'], output, Path(name), request['settings'])
        try:
            runner.verify(request.get('reuse'))
        except (RuntimeError, ValueError, OSError) as exc:
            runner.report['error'] = str(exc)
            print(exc, file=sys.stderr)
            return 1
        finally:
            (output / 'result.json').write_text(json.dumps(runner.report, indent=2), encoding='utf-8')
    return 0


if __name__ == '__main__':
    sys.exit(main())
