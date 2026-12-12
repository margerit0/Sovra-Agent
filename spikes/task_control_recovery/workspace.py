"""Two disposable text files. This is not a general merge or dependency analyser."""

import hashlib
import re
from pathlib import Path
from tempfile import mkdtemp


class Workspace:
    def __init__(self, tmp):
        root = Path(mkdtemp(dir=tmp))
        self.auth = root / 'auth.cfg'
        self.policy = root / 'policy.cfg'
        self.auth.write_bytes(b'mode=legacy\nlog=brief\n')
        self.policy.write_bytes(b'allow=verify\n')

    def snapshot(self):
        try:
            auth, policy = self.auth.read_bytes(), self.policy.read_bytes()
        except OSError:
            return dict(version=None, mode=None, rule=None)
        mode = re.fullmatch(rb'mode=([a-z]+)\r?\nlog=[a-z]+\r?\n?', auth)
        rule = re.fullmatch(rb'allow=(legacy|verify)\r?\n?', policy)
        digest = hashlib.sha256(len(auth).to_bytes(8, 'big') + auth + policy).hexdigest()
        return dict(version=digest, mode=mode[1].decode() if mode else None,
                    rule=rule[1].decode() if rule else None)

    def review(self, pause, target):
        initial = pause['baseline']
        now = self.snapshot()
        if (not now['mode'] or not now['rule'] or not initial['mode'] or not initial['rule']
                or target not in {'login', 'full-test'}):
            impact = 'unknown'
        elif (now['rule'] != 'verify' or now['mode'] not in {'legacy', 'verify'}
              or (now['mode'] != initial['mode'] and now['mode'] != 'verify')):
            impact = 'conflict'
        else:
            impact = 'independent'
        return dict(pause=pause['id'], baseline=initial['version'], current=now['version'],
                    intent=target, impact=impact, proof=now)

    def apply(self, version):
        # Single-threaded fixture only: never replace the whole file from an old plan.
        now = self.snapshot()
        if (version != now['version'] or now['rule'] != 'verify'
                or now['mode'] not in {'legacy', 'verify'}):
            return False
        self.auth.write_bytes(self.auth.read_bytes().replace(b'mode=legacy', b'mode=verify', 1))
        return True
