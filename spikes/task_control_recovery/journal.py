"""Small, single-writer fixture. One transaction per decision, never per conversation."""

import json
import sqlite3
from contextlib import contextmanager
from dataclasses import asdict, dataclass, field


def key(*parts):
    return json.dumps(parts, separators=(',', ':'), ensure_ascii=False)


@dataclass
class Ticket:
    id: str
    mandate: dict
    workspace: str
    approved: str = ''
    phase: str = 'active'
    epoch: int = 0
    rev: int = 0
    target: str = 'full-test'
    attempt: dict | None = None
    session: str | None = None
    inputs: list = field(default_factory=list)
    cursor: int = 0
    progress: str = ''
    calls: dict = field(default_factory=dict)
    pauses: list = field(default_factory=list)
    reviews: list = field(default_factory=list)
    reason: str = ''
    retry: dict | None = None
    needs: list = field(default_factory=list)
    automatic: list = field(default_factory=list)
    tracking: bool = True

    @property
    def pause(self):
        if self.pauses and self.pauses[-1]['state'] == 'open':
            return self.pauses[-1]

    @property
    def runnable(self):
        return self.phase == 'active' and not self.pause and self.mandate['status'] == 'valid'

    def owns(self, attempt):
        return bool(self.runnable and self.attempt and self.attempt['id'] == attempt)

    def invalidate(self):
        self.epoch += 1
        self.attempt = None


@dataclass
class Book:
    tickets: dict = field(default_factory=dict)
    queue: dict = field(default_factory=dict)
    events: dict = field(default_factory=dict)
    conflicts: list = field(default_factory=list)
    effects: dict = field(default_factory=dict)
    questions: list = field(default_factory=list)
    grants: list = field(default_factory=list)
    evaluations: dict = field(default_factory=dict)
    rules: dict = field(default_factory=lambda: dict(listening=True, qualified=True, allowlisted=True,
                                                     strength=2, auto=True, rule=True))
    policy: int = 1
    frozen: bool = False
    clock: int = 0

    def accept(self, name, evaluation):
        if (name in self.tickets or evaluation['status'] != 'accepted'
                or evaluation['policy'] != self.policy):
            return False
        mandate = dict(id=key(name, 'mandate'), status='valid', scope='login', policy=self.policy,
                       requester=evaluation.get('actor', 'requester'), source='fixture',
                       strength=self.rules['strength'], basis=evaluation['basis'])
        self.tickets[name] = Ticket(name, mandate, f'ws-{len(self.tickets) + 1}')
        self.queue[name] = 'new'
        return True


class Journal:
    def __init__(self, path):
        self.path = path
        self.db = sqlite3.connect(path)
        with self.db:
            self.db.execute('CREATE TABLE IF NOT EXISTS fixture (id INTEGER PRIMARY KEY, body TEXT)')
            self.db.execute("INSERT OR IGNORE INTO fixture VALUES (1, '{}')")

    def read(self):
        book = Book(**json.loads(self.db.execute('SELECT body FROM fixture WHERE id=1').fetchone()[0]))
        book.tickets = {k: Ticket(**v) for k, v in book.tickets.items()}
        return book

    @contextmanager
    def change(self):
        # All final simulated handoffs use this same fence. Not a distributed lock.
        with self.db:
            self.db.execute('BEGIN IMMEDIATE')
            book = self.read()
            yield book
            self.db.execute('UPDATE fixture SET body=? WHERE id=1', (json.dumps(asdict(book)),))
