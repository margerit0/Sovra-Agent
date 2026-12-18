"""安装并核对仓库级 Git 提交身份；不读取凭据，不连接远端。"""

import argparse
import os
from pathlib import Path
import re
import subprocess
import sys


NAME_KEY = 'sovra.commitIdentityName'
EMAIL_KEY = 'sovra.commitIdentityEmail'
HOOK = '''#!/bin/sh
# Sovra commit identity guard v1
set -eu
root=$(git rev-parse --show-toplevel)
if command -v python >/dev/null 2>&1; then
    exec python "$root/tools/check_commit_identity.py"
fi
exec python3 "$root/tools/check_commit_identity.py"
'''


def git(*args, optional=False):
    result = subprocess.run(['git', *args], capture_output=True, text=True,
                            encoding='utf-8', errors='replace')
    if optional and result.returncode == 1:
        return ''
    if result.returncode:
        raise ValueError(result.stderr.strip() or f'git {args[0]} failed')
    return result.stdout.strip()


def valid_identity(name, email):
    if not name.strip() or any(char in name for char in '\r\n<>'):
        raise ValueError('a nonempty configured author name is required')
    if not re.fullmatch(r'[^\s<>@]+@[^\s<>@]+\.[^\s<>@]+', email):
        raise ValueError('a configured commit email is required')
    domain = email.rsplit('@', 1)[1].lower()
    if domain.endswith(('.invalid', '.localhost', '.local')):
        raise ValueError('placeholder commit emails are forbidden')


def hook_path():
    # --git-path 在普通检出和 linked worktree 中均指向实际共用钩子目录。
    return Path(git('rev-parse', '--git-path', 'hooks/prepare-commit-msg')).resolve()


def require_default_hooks():
    result = subprocess.run(['git', 'config', '--get', 'core.hooksPath'],
                            capture_output=True, text=True, encoding='utf-8', errors='replace')
    # 显式空值也会改变 Git 的钩子查找位置，不能当作“未配置”。
    if result.returncode == 0:
        raise ValueError('core.hooksPath overrides the identity guard; preserve and reconcile it first')
    if result.returncode != 1:
        raise ValueError('cannot check core.hooksPath')


def install(name, email):
    valid_identity(name, email)
    require_default_hooks()
    script = Path(git('rev-parse', '--show-toplevel')) / 'tools/check_commit_identity.py'
    if not script.is_file():
        raise ValueError('tools/check_commit_identity.py must exist in this checkout')
    hook = hook_path()
    if hook.exists() and hook.read_bytes() != HOOK.encode('utf-8'):
        raise ValueError('an existing prepare-commit-msg hook must be preserved and reconciled first')
    for key, value in (('user.name', name), ('user.email', email),
                       ('user.useConfigOnly', 'true'), (NAME_KEY, name), (EMAIL_KEY, email)):
        git('config', '--local', key, value)
    hook.parent.mkdir(parents=True, exist_ok=True)
    hook.write_bytes(HOOK.encode('utf-8'))
    hook.chmod(hook.stat().st_mode | 0o111)
    check()


def actual_identity(kind):
    raw = git('var', kind)
    match = re.fullmatch(r'(.*) <([^<>]+)> -?\d+ [+-]\d{4}', raw)
    if not match:
        raise ValueError(f'cannot parse {kind}')
    return match.group(1), match.group(2)


def require_match(label, actual, expected):
    if actual != expected:
        # 不回显环境变量或错误身份，避免把意外输入带入日志。
        raise ValueError(f'{label} differs from the pinned repository identity')


def check(commit=None):
    name = git('config', '--local', '--get', NAME_KEY, optional=True)
    email = git('config', '--local', '--get', EMAIL_KEY, optional=True)
    valid_identity(name, email)
    expected = name, email
    if git('config', '--local', '--get', 'user.useConfigOnly', optional=True) != 'true':
        raise ValueError('repository user.useConfigOnly must be true')
    require_default_hooks()
    hook = hook_path()
    if not hook.is_file() or hook.read_bytes() != HOOK.encode('utf-8'):
        raise ValueError('prepare-commit-msg identity guard is missing or changed')
    if os.name != 'nt' and not os.access(hook, os.X_OK):
        raise ValueError('prepare-commit-msg identity guard is not executable')
    require_match('effective author', actual_identity('GIT_AUTHOR_IDENT'), expected)
    require_match('effective committer', actual_identity('GIT_COMMITTER_IDENT'), expected)
    if commit:
        oid = git('rev-parse', '--verify', '--end-of-options', commit + '^{commit}')
        fields = git('log', '-1', '--format=%an%n%ae%n%cn%n%ce', oid).splitlines()
        if len(fields) != 4:
            raise ValueError('cannot parse committed identity')
        require_match('committed author', tuple(fields[:2]), expected)
        require_match('committed committer', tuple(fields[2:]), expected)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--install', action='store_true')
    parser.add_argument('--name')
    parser.add_argument('--email')
    parser.add_argument('--commit', help='核对已经写入的提交，例如 HEAD')
    args = parser.parse_args()
    if args.install and (not args.name or not args.email or args.commit):
        parser.error('--install requires --name and --email, without --commit')
    if not args.install and (args.name or args.email):
        parser.error('--name and --email are only accepted with --install')
    try:
        if args.install:
            install(args.name, args.email)
        else:
            check(args.commit)
    except (ValueError, OSError) as error:
        print(f'commit identity: {error}', file=sys.stderr)
        return 1
    print('commit identity: OK')
    return 0


if __name__ == '__main__':
    sys.exit(main())
