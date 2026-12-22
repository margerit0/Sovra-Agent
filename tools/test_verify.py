"""验证分级、分片和证据的隔离反例。"""

from argparse import Namespace
import json
from pathlib import Path
import tempfile
import time
import unittest
from unittest.mock import patch

from tools import verify, verify_go as worker


class VerificationTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        for key, path in [('ROOT', self.root), ('RUNS', self.root / 'runs')]:
            mock = patch.object(verify, key, path)
            mock.start()
            self.addCleanup(mock.stop)
        self.args = Namespace(mode='batch', package=None, test=[], race=False, shards=2,
                              reviewed_local=False, journey=[], wsl_v3=False, local=False)

    def plan(self, name, due=False):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.touch()
        return verify.make_plan(self.args, [name], 'base', due)

    def test_docs_and_contract_inputs_differ(self):
        names = ['README.md', 'internal/local/a.go', 'specs/a/contracts/runner.md']
        self.assertEqual(verify.run_inputs(names, 1), names[1:])
        self.assertEqual(verify.run_inputs(names, 0), names)
        for name in ['README.md', 'specs/a/tasks.md', 'tools/verify.py']:
            self.assertEqual(self.plan(name, True)['level'], 0)
        for name in ['specs/a/contracts/runner.md', 'go.mod', 'internal/store/migrations/1.sql',
                     'tests/integration/fixture_test.go', 'internal/runner/start.go', 'unknown']:
            self.assertEqual(self.plan(name)['level'], 3)
        self.args.mode = 'full'
        self.assertEqual(self.plan('README.md')['level'], 3)

    def test_changed_tests_only_and_periodic_upgrade(self):
        with patch.object(verify, 'changed_tests', return_value=['TestLocal']):
            self.assertEqual(self.plan('internal/engine/abc_test.go')['scope'], {'./internal/engine': []})
            path = 'tests/integration/abc_test.go'
            self.assertEqual(self.plan(path)['level'], 3)
            self.args.reviewed_local = True
            self.assertEqual(self.plan(path)['scope'], {'./tests/integration': ['TestLocal']})
            self.assertEqual(self.plan(path, True)['level'], 3)
        with patch.object(verify, 'changed_tests', return_value=[]):
            self.assertEqual(self.plan(path)['level'], 3)

    def test_local_does_not_override_high_risk(self):
        self.args.reviewed_local = True
        self.assertEqual(self.plan('cmd/sovra/main.go')['level'], 3)
        self.args.journey = ['TestLocal']
        self.assertEqual(self.plan('cmd/sovra/main.go')['level'], 2)
        for name in ['internal/engine/engine.go', 'internal/provider/grant.go', 'internal/protocol/v.go']:
            self.assertEqual(self.plan(name)['level'], 3)

    def test_only_test_body_can_narrow(self):
        old = 'func TestOne(t *testing.T) {\n\ta()\n}\nfunc helper() {}\n'
        self.assertEqual(verify.local_cases(old, old.replace('a()', 'b()')), ['TestOne'])
        for change in ['helper', 'TestOne']:
            self.assertFalse(verify.local_cases(old, old.replace(change, 'changed')))

    def test_targeted_is_never_a_batch_pass(self):
        self.args.mode = 'targeted'
        for package in [None, '../private', '-flag', './tests/...']:
            self.args.package = package
            with self.assertRaises(ValueError):
                self.plan('go.mod')
        self.args.package = './tests/integration'
        self.args.test = ['TestOne']
        self.args.race = True
        self.assertEqual(self.plan('go.mod', True)['level'], 1)

    def test_untracked_input_and_contract_drift(self):
        names = {'go.mod', 'internal/untracked.go', 'specs/a/contracts/runner.md', 'README.md'}
        for name in names:
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(b'old')
        with patch.object(verify, 'paths', return_value=names):
            initial = verify.snapshot(self.root / 'copy')
            (self.root / 'README.md').write_bytes(b'new')
            self.assertEqual(initial, verify.snapshot())
            for name in names - {'README.md'}:
                path = self.root / name
                path.write_bytes(b'new')
                self.assertNotEqual(initial, verify.snapshot())
                path.write_bytes(b'old')
            names.add('unknown/main.go')
            with self.assertRaises(ValueError):
                verify.snapshot()

    def test_windows_checkout_preserves_git_text_and_binary(self):
        names = ['go.mod', 'tests/data.bin']
        (self.root / 'tests').mkdir()
        for name in names:
            (self.root / name).write_bytes(b'a\r\n')
        dest = self.root / 'copy'
        with patch.object(verify, 'paths', return_value=names):
            verify.snapshot(dest)
        self.assertEqual((dest / 'go.mod').read_bytes(), b'a\n')
        self.assertEqual((dest / 'tests/data.bin').read_bytes(), b'a\r\n')

    def test_weighted_shards_cover_each_case_once(self):
        weights = {'a': 11, 'b': 7, 'c': 4}
        self.assertEqual(worker.partition(weights, weights, 2), [['a'], ['b', 'c']])
        for count in range(1, 5):
            groups = worker.partition(set('abcdef'), weights, count)
            self.assertEqual(sorted(sum(groups, [])), list('abcdef'))
            self.assertTrue(all(groups))

    def test_incomplete_duplicate_skipped_and_failed_cases_block(self):
        def event(action, name):
            return dict(Action=action, Package='p', Test=name)
        events = [event('run', 'TestOne'), event('pass', 'TestOne'), event('pass', '')]
        check = lambda rows: worker.audit(rows, {'p': {'TestOne'}})['first_error']
        self.assertIsNone(check(events))
        for bad in [[], events[1:], events[:-1], events * 2, events + [event('run', 'TestOne/sub')],
                    events + [event('fail', '')], events + [event('pass', 'TestOther')],
                    [events[0], event('skip', 'TestOne'), events[-1]]]:
            self.assertTrue(check(bad))

    def test_inventory_and_no_hit(self):
        runner = worker.Runner(dict(level=1, scope={'./tests/integration': ['TestAbsent']},
                                    shards=2), self.root, self.root, dict(cache='tmp', weights={}))
        def execute(label, cmd, expected):
            self.assertNotIn('-list', cmd)
            self.assertTrue(worker.audit([], expected)['first_error'])
        with patch.object(runner, 'execute', side_effect=execute):
            runner.suite(True)
            for name in worker.SPECIAL:
                runner.plan['scope']['./tests/integration'] = [name]
                with self.assertRaises(ValueError):
                    runner.suite(False)

    def test_full_partition_and_system_exclusions(self):
        runner = worker.Runner(dict(level=3, scope={}, shards=2), self.root, self.root,
                               dict(cache='tmp', weights={}))
        seen = []

        def execute(label, cmd, expected=None):
            if expected is None:
                return [dict(Action='output', Package=worker.INTEGRATION, Output=name)
                        for name in ['TestOne', 'TestTwo', 'TestSwitchIntentInterleaving', *worker.SPECIAL]]
            seen.extend(expected[worker.INTEGRATION])
        with patch.object(runner, 'execute', side_effect=execute):
            runner.suite(True)
        self.assertEqual(seen[0], 'TestSwitchIntentInterleaving')
        self.assertEqual(sorted(seen), ['TestOne', 'TestSwitchIntentInterleaving', 'TestTwo'])
        self.assertEqual(set(runner.report['excluded']['race']), worker.SPECIAL)

    def test_environment_is_offline(self):
        settings = dict(path='path', cc='gcc')
        with patch.dict('os.environ', {'GITHUB_TOKEN': 'synthetic', 'GOFLAGS': 'bad'}):
            env = worker.environment(self.root, self.root, settings)
            self.assertNotIn('GITHUB_TOKEN', env)
            self.assertEqual(env['GOPROXY'], 'off')
            self.assertEqual(env['GOENV'], 'off')
        for proxy in ['https://example.invalid', 'file:///cache,direct', 'file:///cache|direct']:
            with self.assertRaises(ValueError):
                worker.environment(self.root, self.root, dict(settings, proxy=proxy))

    def test_wsl_v3_is_explicit_diagnostic_only(self):
        self.args.wsl_v3 = True
        for mode in ('batch', 'full', 'targeted'):
            self.args.mode = mode
            with self.assertRaises(ValueError):
                self.plan('README.md')
        self.args.race = True
        self.args.package = './tests/integration'
        self.assertTrue(self.plan('README.md')['wsl_v3'])
        settings = dict(path='path', cc='gcc')
        self.assertNotIn('GOAMD64', worker.environment(self.root, self.root, settings))
        env = worker.environment(self.root, self.root, dict(settings, amd64='v3'))
        self.assertEqual(env['GOAMD64'], 'v3')

    def test_proof_cannot_mask_failure_drift_or_expiry(self):
        run = '20261220-120000-abcde123'
        directory = verify.RUNS / run
        for side in ['win', 'wsl']:
            (directory / side).mkdir(parents=True)
            (directory / side / 'result.json').write_text('{"environment":"test"}')
        old = dict(passed=True, dual=True, plan={'level': 3}, started=time.time(),
                   digest='d', tool='t', proof=verify.proof(directory), id='current')
        path = directory / 'summary.json'
        path.write_text(json.dumps(old))
        self.assertEqual(verify.previous(), directory)
        self.assertEqual(verify.reusable(run, old)['win'], 'test')
        for change in [dict(passed=False), dict(started=0), dict(dual=False), dict(tool='other'),
                       dict(reuse='older'), dict(digest='different'), dict(plan={'level': 2})]:
            path.write_text(json.dumps(dict(old, **change)))
            with self.assertRaises(ValueError):
                verify.reusable(run, old)
        path.write_text(json.dumps(old))
        late = verify.RUNS / '20261220-120002-abcde124'
        late.mkdir()
        with self.assertRaises(ValueError):
            verify.reusable(run, old)
        (late / 'summary.json').write_text(json.dumps(dict(old, passed=False)))
        with self.assertRaises(ValueError):
            verify.reusable(run, old)
        self.assertIsNone(verify.previous())
        (directory / 'win' / 'case.log').write_text('changed')
        self.assertNotEqual(old['proof'], verify.proof(directory))
