"""只在临时仓库实测提交身份，不读取账号或连接远端。"""

import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


SOURCE = Path(__file__).with_name('check_commit_identity.py')
NAME = 'Fixture Developer'
EMAIL = 'fixture@example.test'


class CommitIdentityTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='sovra-commit-identity-')
        self.addCleanup(self.temp.cleanup)
        self.repo = Path(self.temp.name) / 'repo'
        self.repo.mkdir()
        self.env = {key: value for key, value in os.environ.items()
                    if not key.startswith('GIT_') and key != 'EMAIL'}
        self.env.update(GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM='1',
                        GIT_TERMINAL_PROMPT='0')
        self.git('init', '-q')
        self.git('config', 'user.name', NAME)
        self.git('config', 'user.email', EMAIL)
        self.git('config', 'user.useConfigOnly', 'true')
        self.git('config', 'commit.gpgsign', 'false')

    def run_command(self, args, *, env=None, cwd=None):
        return subprocess.run(args, cwd=cwd or self.repo, env=env or self.env,
                              capture_output=True, text=True, encoding='utf-8')

    def git(self, *args, env=None, ok=True):
        result = self.run_command(['git', *args], env=env)
        if ok:
            self.assertEqual(result.returncode, 0, result.stderr)
        return result

    def install(self):
        target = self.repo / 'tools' / SOURCE.name
        target.parent.mkdir()
        shutil.copyfile(SOURCE, target)
        result = self.run_command([sys.executable, str(target), '--install',
                                   '--name', NAME, '--email', EMAIL])
        self.assertEqual(result.returncode, 0, result.stderr)
        return target

    def assert_rejected(self, *args, env=None):
        result = self.git(*args, env=env, ok=False)
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn('commit identity:', result.stderr)
        self.assertNotEqual(self.git('rev-parse', '--verify', 'HEAD', ok=False).returncode, 0)

    def test_config_only_still_allows_explicit_placeholder(self):
        # 原问题反例：即便仓库身份正确，命令行仍可覆盖作者和提交者。
        self.git('-c', 'user.name=Codex', '-c', 'user.email=codex@local.invalid',
                 'commit', '--allow-empty', '-qm', 'counterexample')
        actual = self.git('log', '-1', '--format=%an <%ae>|%cn <%ce>').stdout.strip()
        self.assertEqual(actual, 'Codex <codex@local.invalid>|Codex <codex@local.invalid>')

    def test_accepts_owner_and_checks_committed_metadata(self):
        target = self.install()
        self.git('commit', '--allow-empty', '-qm', 'fixture')
        result = self.run_command([sys.executable, str(target), '--commit', 'HEAD'])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.git('log', '-1', '--format=%an <%ae>|%cn <%ce>').stdout.strip(),
                         f'{NAME} <{EMAIL}>|{NAME} <{EMAIL}>')

    def test_rejects_command_line_placeholder(self):
        self.install()
        self.assert_rejected('-c', 'user.name=Codex', '-c', 'user.email=codex@local.invalid',
                             'commit', '--allow-empty', '-qm', 'fixture')

    def test_rejects_author_environment(self):
        self.install()
        env = dict(self.env, GIT_AUTHOR_NAME='Codex', GIT_AUTHOR_EMAIL='codex@local.invalid')
        self.assert_rejected('commit', '--allow-empty', '-qm', 'fixture', env=env)

    def test_rejects_committer_environment(self):
        self.install()
        env = dict(self.env, GIT_COMMITTER_NAME='Codex',
                   GIT_COMMITTER_EMAIL='codex@local.invalid')
        self.assert_rejected('commit', '--allow-empty', '-qm', 'fixture', env=env)

    def test_rejects_author_option(self):
        self.install()
        self.assert_rejected('commit', '--allow-empty', '--author=Codex <codex@local.invalid>',
                             '-qm', 'fixture')

    def test_no_verify_does_not_skip_identity_guard(self):
        self.install()
        self.assert_rejected('-c', 'user.email=codex@local.invalid', 'commit', '--no-verify',
                             '--allow-empty', '-qm', 'fixture')

    def test_isolated_global_config_keeps_local_identity(self):
        self.install()
        self.git('commit', '--allow-empty', '-qm', 'fixture')
        self.assertEqual(self.git('log', '-1', '--format=%ae|%ce').stdout.strip(),
                         f'{EMAIL}|{EMAIL}')

    def test_refuses_existing_foreign_hook(self):
        hook = self.repo / '.git/hooks/prepare-commit-msg'
        original = b'#!/bin/sh\nexit 0\n'
        hook.write_bytes(original)
        result = self.run_command([sys.executable, str(SOURCE), '--install',
                                   '--name', NAME, '--email', EMAIL])
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(hook.read_bytes(), original)
        self.assertNotEqual(self.git('config', '--local', '--get',
                                    'sovra.commitIdentityName', ok=False).returncode, 0)

    def test_refuses_placeholder_install(self):
        result = self.run_command([sys.executable, str(SOURCE), '--install',
                                   '--name', 'Codex', '--email', 'codex@local.invalid'])
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.git('config', 'user.email').stdout.strip(), EMAIL)

    def test_detects_disabled_hook_path(self):
        target = self.install()
        for value in ('', str(self.repo / 'empty-hooks')):
            with self.subTest(value=value):
                self.git('config', 'core.hooksPath', value)
                result = self.run_command([sys.executable, str(target)])
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('hooksPath', result.stderr)

    def test_checks_history_instead_of_trusting_current_config(self):
        self.git('-c', 'user.email=codex@local.invalid', 'commit', '--allow-empty', '-qm', 'old')
        target = self.install()
        result = self.run_command([sys.executable, str(target), '--commit', 'HEAD'])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('committed author', result.stderr)

    def test_linked_worktree_inherits_guard(self):
        self.install()
        self.git('add', 'tools/check_commit_identity.py')
        self.git('commit', '-qm', 'base')
        linked = Path(self.temp.name) / 'linked'
        self.git('worktree', 'add', '-qb', 'linked', str(linked))
        result = self.run_command(['git', '-c', 'user.email=codex@local.invalid',
                                   'commit', '--allow-empty', '-qm', 'fixture'], cwd=linked)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('commit identity:', result.stderr)


if __name__ == '__main__':
    unittest.main()
