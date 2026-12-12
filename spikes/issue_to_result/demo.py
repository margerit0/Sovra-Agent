"""Run the fixed F01 issue offline, including a lost delivery receipt."""

from contextlib import closing
from difflib import unified_diff
import json
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

from flow import Engine, Evidence, Issue, Mailbox, digest

ISSUE = Issue('github', 'owner/demo', 'evt-01', 42, 'owner', 'opened', 'labels.json', '修正登录按钮拼写')
BASE = '{"sign_in": "Sing in"}\n'


def make_patch():
    fixed = BASE.replace('Sing in', 'Sign in')
    return ''.join(unified_diff(BASE.splitlines(True), fixed.splitlines(True),
                                'a/labels.json', 'b/labels.json'))


def apply_patch(patch):
    # This experiment accepts its own fixture only, never free-form patch paths.
    if patch != make_patch():
        raise ValueError('only the fixed demo patch may be applied')
    with TemporaryDirectory() as directory:
        path = Path(directory) / 'labels.json'
        path.write_bytes(BASE.encode())
        subprocess.run(['git', 'apply', '--no-index', '-'], input=patch.encode(),
                       cwd=directory, check=True, timeout=10)
        return path.read_text(encoding='utf-8')


def correct(text):
    return json.loads(text) == {'sign_in': 'Sign in'}


def verify(work, patch):
    return Evidence(work, digest(BASE), digest(patch), correct(apply_patch(patch)))


def main():
    channel = Mailbox()
    channel.lose_receipt_for = 'result'
    with TemporaryDirectory() as directory:
        path = Path(directory) / 'ledger.db'
        with closing(Engine(path)) as engine:
            for _ in range(3):
                ticket = engine.accept(ISSUE)
                work = engine.claim(ticket, BASE)
                if work:
                    engine.deliver(channel)
                    patch = make_patch()
                    engine.report(work, patch, verify(work, patch))
            engine.deliver(channel)
            print(f'离线演练：同一 Issue 投递 3 次，工单 #{ticket}。交付回执丢失，待核对 {engine.pending()} 条。')
        with closing(Engine(path)) as recovered:
            recovered.deliver(channel)
            print(f'重新打开记录，待核对 {recovered.pending()} 条。模拟收件箱：')
            for message in channel.messages:
                print(f'[{message.target} / {message.purpose}] {message.body}')


if __name__ == '__main__':
    main()
