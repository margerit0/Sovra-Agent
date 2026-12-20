"""验收准备与记录汇总的离线反例。"""

from argparse import Namespace
from contextlib import redirect_stdout
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

from tools import acceptance


class AcceptanceTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)

    def test_build_reuses_only_cache_and_never_runs_output(self):
        for name in ('src', 'mods'):
            (self.root / name).mkdir()
        for name in ('src/go.mod', 'src/go.sum', 'go', 'example.go'):
            (self.root / name).touch()
        args = Namespace(batch=self.root, go=self.root / 'go', run='first',
                         probe=self.root / 'example.go', target='linux')
        environments = []

        def compile_only(cmd, **kwargs):
            self.assertEqual(cmd[1], 'build')
            self.assertIn('-trimpath', cmd)
            self.assertEqual(kwargs['env']['GOPROXY'], 'off')
            self.assertNotIn('GITHUB_TOKEN', kwargs['env'])
            environments.append(kwargs['env'])
            Path(cmd[cmd.index('-o') + 1]).write_bytes(b'fixture')
            return subprocess.CompletedProcess(cmd, 0)

        with patch('subprocess.run', side_effect=compile_only), redirect_stdout(io.StringIO()):
            self.assertEqual(acceptance.build(args), 0)
            with self.assertRaises(FileExistsError):
                acceptance.build(args)
            args.run = '../escape'
            with self.assertRaises(ValueError):
                acceptance.build(args)
            args.run = 'second'
            args.probe.write_bytes(b'changed')
            self.assertEqual(acceptance.build(args), 0)
            args.run = 'third'
            with patch('subprocess.run', side_effect=subprocess.TimeoutExpired('go', 300)):
                self.assertEqual(acceptance.build(args), 1)
        first, second = environments
        self.assertEqual(first['GOCACHE'], second['GOCACHE'])
        for key in ('HOME', 'GOPATH', 'GOTMPDIR'):
            self.assertNotEqual(first[key], second[key])
        records = [acceptance.read(p, 'source-manifest.json') for p in (self.root / 'run-first',
                                                                        self.root / 'run-second')]
        self.assertNotEqual(records[0]['digest'], records[1]['digest'])
        record = next((self.root / 'run-third').glob('*-build.json'))
        self.assertTrue(json.loads(record.read_text())['timed_out'])

    def test_failure_retained_alongside_later_success(self):
        later = self.root / 'retry'
        later.mkdir()
        for path in (self.root, later):
            acceptance.save(path / 'final-result.json', {'state': 'specialty_passed'})
        acceptance.save(self.root / 'first-runtime-failure.json', {'error': 'hidden'})
        acceptance.save(later / 'runtime-result.json', {'elapsed_seconds': 0})
        output = io.StringIO()
        with redirect_stdout(output):
            self.assertEqual(acceptance.report([self.root, later]), 1)
        self.assertNotIn('hidden', output.getvalue())
        failed, passed = map(json.loads, output.getvalue().splitlines())
        self.assertEqual(failed['record'], '有失败记录')
        self.assertIsNone(failed['runtime_s'])
        self.assertEqual(passed['runtime_s'], 0)
        self.assertEqual(passed['record'], '专项通过')

    def test_missing_bad_and_conflicting_records(self):
        self.assertEqual(acceptance.summarize(self.root)['record'], '待核对')
        acceptance.save(self.root / 'final-result.json', {'state': 'specialty_passed',
                                                         'source_digest': 'a' * 64})
        acceptance.save(self.root / 'windows-build.json', {'source_digest': 'b' * 64,
                                                           'exit_code': 0})
        self.assertEqual(acceptance.summarize(self.root)['record'], '输入不一致')
        acceptance.save(self.root / 'linux-build.json', {'exit_code': 1})
        self.assertEqual(acceptance.summarize(self.root)['record'], '有失败记录')
        (self.root / 'runtime-result.json').write_bytes(b'{')
        with redirect_stdout(io.StringIO()):
            self.assertEqual(acceptance.report([self.root]), 1)

    def test_diagnostic_never_implies_store_recovery(self):
        acceptance.save(self.root / 'final-result.json', {
            'state': 'storage_layer_confirmation_passed', 'production_store_tested': False})
        self.assertEqual(acceptance.summarize(self.root)['record'], '块层对照通过')
        acceptance.save(self.root / 'runtime-result.json', {'actual_wait_exit_code': 1})
        self.assertEqual(acceptance.summarize(self.root)['record'], '有失败记录')

    def test_unrecognized_result_and_invalid_duration(self):
        acceptance.save(self.root / 'result.json', {'state': 'unexpected'})
        self.assertEqual(acceptance.summarize(self.root)['record'], '待核对')
        for value in (True, -1, '1', float('nan'), float('inf')):
            with self.assertRaises(ValueError):
                acceptance.seconds({'elapsed_seconds': value})
