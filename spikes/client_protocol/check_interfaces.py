"""ADR 004：只检查可信本机程序导出的协议与帮助，不启动模型会话。"""

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile


def child_env(root):
    # 不继承令牌、代理、登录目录、扩展和启动脚本设置。这不是操作系统沙箱。
    env = {k: os.environ[k] for k in ('SystemRoot', 'WINDIR', 'COMSPEC') if k in os.environ}
    env.update({k: str(root) for k in ('HOME', 'USERPROFILE', 'APPDATA', 'LOCALAPPDATA',
                                      'TEMP', 'TMP', 'TMPDIR', 'XDG_CONFIG_HOME')})
    system_path = str(Path(env['SystemRoot']) / 'System32') if os.name == 'nt' else os.defpath
    env.update(PATH=system_path, CODEX_HOME=str(root / 'codex'), CLAUDE_CONFIG_DIR=str(root / 'claude'),
               DISABLE_AUTOUPDATER='1', CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC='1', NO_COLOR='1')
    return env


def params(schema, method, *required):
    # 只检查目标方法实际引用的定义，不能从其他消息中拼齐字段。
    for entry in schema['oneOf']:
        fields = entry['properties']
        if fields['method'].get('enum') == [method]:
            ref = fields['params']['$ref']
            if not ref.startswith('#/definitions/'):
                break
            spec = schema['definitions'][ref.removeprefix('#/definitions/')]
            for name in required:
                if name not in spec.get('required', ()) or name not in spec['properties']:
                    raise ValueError(f'{method}: missing required {name}')
            return spec
    raise ValueError(f'unknown method or schema: {method}')


def check_help(text):
    # 选项说明会折行，也会提及其他选项；只匹配选项本身的声明。
    parts = re.split(r'^  (?:-\w, )?(--[\w-]+)\b', text, flags=re.MULTILINE)
    flags = dict(zip(parts[1::2], parts[2::2]))
    for flag in ('--input-format', '--output-format'):
        if 'stream-json' not in flags.get(flag, ''):
            raise ValueError(f'{flag}: missing stream-json')
    for flag in ('--print', '--verbose', '--resume', '--replay-user-messages', '--tools',
                 '--restricted', '--mcp-config', '--strict-mcp-config'):
        if flag not in flags:
            raise ValueError(f'option not declared: {flag}')


def inspect(codex, claude, root):
    env = child_env(root)
    for key in ('CODEX_HOME', 'CLAUDE_CONFIG_DIR'):
        Path(env[key]).mkdir()

    def run(exe, *args):
        result = subprocess.run([exe, *args], cwd=root, env=env, stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=30, check=True)
        return result.stdout.decode('utf-8')

    for name, exe in [('Codex', codex), ('Claude Code', claude)]:
        version = re.search(r'\b\d+\.\d+\.\d+\b', run(exe, '--version'))
        if not version:
            raise ValueError(f'{name}: unknown version format')
        print(name, version.group())

    def export(folder, *options):
        run(codex, 'app-server', 'generate-json-schema', '--out', folder, *options)
        return json.loads((root / folder / 'ClientRequest.json').read_text('utf-8'))

    default = export('default')
    params(default, 'thread/resume', 'threadId')
    params(default, 'turn/start', 'threadId', 'input')
    params(default, 'turn/steer', 'threadId', 'expectedTurnId', 'input')
    params(default, 'turn/interrupt', 'threadId', 'turnId')
    account = params(default, 'account/read')
    if account['properties']['refreshToken']['type'] != 'boolean':
        raise ValueError('account/read: unexpected refreshToken type')
    for label, schema in [('default', default), ('experimental', export('experimental', '--experimental'))]:
        fields = params(schema, 'thread/start')['properties']
        print(f"thread/start dynamicTools ({label}): {'dynamicTools' in fields}")
    check_help(run(claude, '--help'))
    print('Codex request schema and Claude Code CLI declarations: OK (no session test)')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--codex', type=Path, required=True)
    parser.add_argument('--claude', type=Path, required=True)
    args = parser.parse_args()
    for path in (args.codex, args.claude):
        if not path.is_absolute() or not path.is_file() or (os.name == 'nt' and path.suffix.lower() != '.exe'):
            parser.error('Supply absolute paths to trusted native executables.')
    try:
        with tempfile.TemporaryDirectory() as directory:
            inspect(args.codex, args.claude, Path(directory))
    except (OSError, subprocess.SubprocessError, KeyError, TypeError, ValueError) as error:
        # 不打印客户端的原始输出或私人路径。
        detail = str(error) if type(error) is ValueError else type(error).__name__
        parser.exit(1, f'Interface check failed: {detail}\n')
