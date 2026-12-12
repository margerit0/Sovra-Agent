"""F01 single-process acceptance model. Trusted fixture events only; no real adapters."""

from dataclasses import asdict, dataclass
from hashlib import sha256
import json
from pathlib import Path
import sqlite3
from uuid import uuid4


def digest(text: str) -> str:
    return sha256(text.encode()).hexdigest()


@dataclass(frozen=True)
class Issue:
    source: str
    repo: str
    event_id: str
    issue: int
    sender: str
    kind: str
    scope: str
    request: str

    @property
    def key(self):
        return json.dumps([self.source, self.repo, self.event_id])

    @property
    def fingerprint(self):
        return digest(json.dumps(asdict(self), sort_keys=True))


@dataclass(frozen=True)
class Work:
    ticket: int
    attempt: str


@dataclass(frozen=True)
class Evidence:
    work: Work
    base: str
    patch: str
    passed: bool


@dataclass(frozen=True)
class Message:
    ticket: int
    purpose: str
    target: str
    body: str


class Mailbox:
    """Independent channel with strong reads. A second send really would duplicate."""

    def __init__(self):
        self.messages: list[Message] = []
        self.readable = True
        self.lose_receipt_for = None

    def lookup(self, message):
        if not self.readable:
            raise ConnectionError('unknown delivery state')
        for receipt, sent in enumerate(self.messages, 1):
            if (sent.ticket, sent.purpose, sent.target) == (message.ticket, message.purpose, message.target):
                return receipt
        return None

    def send(self, message):
        self.messages.append(message)
        if self.lose_receipt_for == message.purpose:
            self.lose_receipt_for = None
            raise ConnectionError('receipt lost')
        return len(self.messages)


class Engine:
    def __init__(self, path: Path):
        self.enabled = True
        self.db = sqlite3.connect(path)
        self.db.executescript('''
            CREATE TABLE IF NOT EXISTS decisions (
                event_key TEXT PRIMARY KEY, fingerprint TEXT NOT NULL,
                reason TEXT NOT NULL, ticket INTEGER UNIQUE);
            CREATE TABLE IF NOT EXISTS conflicts (
                event_key TEXT, fingerprint TEXT, PRIMARY KEY (event_key, fingerprint));
            CREATE TABLE IF NOT EXISTS tickets (
                id INTEGER PRIMARY KEY, target TEXT, scope TEXT, state TEXT,
                attempt TEXT, base TEXT, evidence TEXT);
            CREATE TABLE IF NOT EXISTS outbox (
                ticket INTEGER, purpose TEXT, target TEXT, body TEXT,
                receipt INTEGER, error TEXT, PRIMARY KEY (ticket, purpose));
        ''')

    def close(self):
        self.db.close()

    def _gate(self, event):
        if not self.enabled:
            return 'deny:disabled'
        if event.source != 'github' or event.repo != 'owner/demo' or event.kind != 'opened':
            return 'deny:source'
        if event.sender != 'owner':
            return 'deny:sender'
        if event.scope != 'labels.json' or event.request != '修正登录按钮拼写':
            return 'deny:scope'
        return 'accept'

    def decision(self, event):
        row = self.db.execute('SELECT reason FROM decisions WHERE event_key=? AND fingerprint=?',
                              (event.key, event.fingerprint)).fetchone()
        if row:
            return row[0]
        if self.db.execute('SELECT 1 FROM conflicts WHERE event_key=? AND fingerprint=?',
                           (event.key, event.fingerprint)).fetchone():
            return 'deny:conflict'
        return None

    def accept(self, event: Issue) -> int | None:
        with self.db:
            old = self.db.execute('SELECT fingerprint, ticket FROM decisions WHERE event_key=?',
                                  (event.key,)).fetchone()
            if old:
                if old[0] == event.fingerprint:
                    return old[1]
                self.db.execute('INSERT OR IGNORE INTO conflicts VALUES (?,?)',
                                (event.key, event.fingerprint))
                return None
            reason = self._gate(event)
            ticket = None
            if reason == 'accept':
                target = f'{event.repo}#{event.issue}'
                ticket = self.db.execute("INSERT INTO tickets(target,scope,state) VALUES (?,?,'new')",
                                         (target, event.scope)).lastrowid
                self._enqueue(ticket, 'ack', f'已接单：将在 {event.scope} 中{event.request}并验证。')
            self.db.execute('INSERT INTO decisions VALUES (?,?,?,?)',
                            (event.key, event.fingerprint, reason, ticket))
            return ticket

    def state(self, ticket):
        return self.db.execute('SELECT state FROM tickets WHERE id=?', (ticket,)).fetchone()[0]

    def claim(self, ticket: int, base: str) -> Work | None:
        attempt = uuid4().hex
        with self.db:
            claimed = self.db.execute("""UPDATE tickets SET state='running', attempt=?, base=?
                                         WHERE id=? AND state='new'""", (attempt, digest(base), ticket))
            return Work(ticket, attempt) if claimed.rowcount else None

    def stop(self, ticket):
        with self.db:
            stopped = self.db.execute("""UPDATE tickets SET state='stopped', attempt=NULL
                               WHERE id=? AND state IN ('new','running','unverified','retry')""", (ticket,))

            if stopped.rowcount:
                self.db.execute('DELETE FROM outbox WHERE ticket=? AND receipt IS NULL AND error IS NULL',
                                (ticket,))

    def report(self, work: Work, patch: str, proof: Evidence | None, *, terminal=False):
        with self.db:
            row = self.db.execute("""SELECT base FROM tickets WHERE id=? AND attempt=?
                                     AND state IN ('running','unverified','retry')""",
                                  (work.ticket, work.attempt)).fetchone()
            if not row:
                return
            if proof is not None and (
                not patch or proof.work != work or proof.base != row[0]
                or proof.patch != digest(patch) or type(proof.passed) is not bool
            ):
                return
            if proof is None:
                state = 'unverified'
            elif proof.passed:
                state = 'ready'
                self._enqueue(work.ticket, 'result',
                              f'登录按钮拼写已修正，补丁应用及标签验证通过。\n```diff\n{patch}```')
            elif terminal:
                state = 'failed'
                self._enqueue(work.ticket, 'result', '标签验证失败，未交付修改。')
            else:
                state = 'retry'
            self.db.execute('UPDATE tickets SET state=?, evidence=? WHERE id=?',
                            (state, json.dumps(asdict(proof)) if proof else None, work.ticket))

    def _enqueue(self, ticket, purpose, body):
        self.db.execute('''INSERT INTO outbox(ticket,purpose,target,body)
                           SELECT id,?,target,? FROM tickets WHERE id=?''', (purpose, body, ticket))

    def pending(self):
        return self.db.execute('SELECT count(*) FROM outbox WHERE receipt IS NULL').fetchone()[0]

    def deliver(self, channel: Mailbox):
        pending = self.db.execute('''SELECT ticket,purpose,target,body FROM outbox
                                     WHERE receipt IS NULL ORDER BY rowid''').fetchall()
        blocked = set()
        for row in pending:
            message = Message(*row)
            if message.ticket in blocked:
                continue
            try:
                receipt = channel.lookup(message)
                if receipt is None:
                    if self.state(message.ticket) == 'stopped':
                        with self.db:
                            self.db.execute('DELETE FROM outbox WHERE ticket=? AND purpose=?',
                                            (message.ticket, message.purpose))
                        continue
                    receipt = channel.send(message)
                error = None
            except ConnectionError as exc:
                receipt, error = None, str(exc)
                blocked.add(message.ticket)
            with self.db:
                self.db.execute('UPDATE outbox SET receipt=?, error=? WHERE ticket=? AND purpose=?',
                                (receipt, error, message.ticket, message.purpose))
