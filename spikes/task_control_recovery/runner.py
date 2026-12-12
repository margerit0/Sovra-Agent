"""Independent, inspectable receivers. No commands, network, clients or OS signals."""

from copy import deepcopy


class Interrupted(Exception):
    """The receiver accepted a request but the controller did not commit its receipt."""


class Runner:
    def __init__(self):
        self.starts = []
        self.jobs = {}
        self.normal = []
        self.force = []
        self.offline = set()
        self.unreachable = set()
        self.denied = set()
        self.retries = []
        self.retry_succeeds = set()
        self.send_attempts = []
        self.messages = []
        self.receipts = {}
        self.hidden = set()
        self.reliable_clock = True
        self.crash_after_start = False
        self.delivery = 'ok'

    def start(self, ticket, call):
        ref = (ticket, call['id'])
        self.starts.append((ref, deepcopy(call)))
        self.jobs[ref] = dict(owner=call['owner'], risk=call['risk'], result=None,
                              children=False, usage=None)
        if self.crash_after_start:
            raise Interrupted

    def observe(self, ref):
        if ref[0] in self.offline or ref in self.unreachable:
            return None
        return self.jobs.get(ref, {})  # empty: confirmed absent, not merely unreachable

    def exit(self, ref, result='passed', *, children=False, usage=None):
        self.jobs[ref].update(result=result, children=children, usage=usage)

    def signal(self, ref, force=False):
        (self.force if force else self.normal).append(ref)  # intentionally no dedup or exit

    def retry(self, name, clock):
        self.retries.append((name, clock))
        return name in self.retry_succeeds

    def send(self, effect):
        self.send_attempts.append(effect['id'])
        if self.delivery != 'absent':
            self.messages.append(deepcopy(effect))
            self.receipts[effect['id']] = f'receipt-{len(self.messages)}'
        if self.delivery == 'crash':
            raise Interrupted
        if self.delivery == 'ok':
            return self.receipts[effect['id']]

    def lookup(self, effect_id):
        if effect_id not in self.hidden:
            return self.receipts.get(effect_id, 'absent')
