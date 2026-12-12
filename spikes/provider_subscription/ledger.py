"""单机离线账本。数据库仅用于临时合成数据，不是生产授权或客户端执行接口。"""
import hashlib
import json
import sqlite3
import time
from contextlib import contextmanager
from dataclasses import asdict, dataclass, replace

from routing import Binding, Decision, Route


def encode(value):
    return json.dumps(value, sort_keys=True, separators=(',', ':'))


def routes(raw):
    return frozenset(Route(*r) for r in json.loads(raw))


@dataclass(frozen=True)
class Call:
    work: str
    role: str
    operation: str
    request: str
    content: str = 'synthetic input'
    attempt: int = 1
    revision: int = 1

    def fingerprint(self):
        fields = asdict(self)
        del fields['request']
        return hashlib.sha256(encode(fields).encode()).hexdigest()


def _amount(value):
    if value is not None and (type(value) is not int or not 0 <= value <= 2**63 - 1):
        raise ValueError('amount must be non-negative integer minor units')
    return value


def decide_budget(*, mode, limit, spent, held, upper, forecast, gate='ok'):
    if gate != 'ok':
        return 'paused', gate, 0
    if limit is None:
        return 'prepared', None, 0
    if mode == 'advisory':
        if forecast is None:
            return 'prepared', 'advisory_both' if spent >= limit else 'advisory_unknown', 0
        return 'prepared', 'advisory_threshold' if forecast >= limit else None, 0
    if mode not in (None, 'strict'):
        raise ValueError('invalid budget mode')
    if upper is None:
        return 'paused', 'bound_unknown', 0
    if spent + held >= limit or spent + held + upper > limit:
        return 'paused', 'budget_exhausted', 0
    return 'prepared', None, upper


@dataclass(frozen=True)
class CapProof:
    # 合成证明：相同窗口、路径和配置，外部可同步拒绝超额的独占出口。
    profile: str
    day: int
    routes: frozenset[Route]
    limit: int
    enforced: bool


SCHEMA = '''
CREATE TABLE IF NOT EXISTS work (
 id TEXT PRIMARY KEY, project TEXT, allowed TEXT, state TEXT DEFAULT 'received', attempt INTEGER DEFAULT 1
);
CREATE TABLE IF NOT EXISTS binding (
 work TEXT, role TEXT, snapshot TEXT, PRIMARY KEY(work,role)
);
CREATE TABLE IF NOT EXISTS dispatch (
 request TEXT PRIMARY KEY, work TEXT, role TEXT, operation TEXT, fingerprint TEXT,
 attempt INTEGER, revision INTEGER, runner TEXT, profile TEXT, forwarded INTEGER,
 expected TEXT, state TEXT, usage TEXT DEFAULT 'not_called', actual TEXT, created INTEGER, denial TEXT,
 UNIQUE(work,role,operation)
);
CREATE TABLE IF NOT EXISTS evidence (
 source TEXT, id TEXT, request TEXT, actual TEXT, amount INTEGER, observed INTEGER, PRIMARY KEY(source,id)
);
CREATE TABLE IF NOT EXISTS policy (
 profile TEXT, revision INTEGER, mode TEXT, ceiling INTEGER, actor TEXT, effective INTEGER,
 PRIMARY KEY(profile, revision)
);
CREATE TABLE IF NOT EXISTS charge (
 request TEXT PRIMARY KEY, profile TEXT, day INTEGER, revision INTEGER, grants TEXT,
 upper INTEGER, hold INTEGER, estimate INTEGER, actual INTEGER, proof TEXT, warning TEXT, via_cap INTEGER
);
CREATE INDEX IF NOT EXISTS by_window ON charge(profile,day);
CREATE TABLE IF NOT EXISTS grants (
 id TEXT, revision INTEGER, profile TEXT, permitted TEXT, role TEXT, project TEXT,
 state TEXT, actor TEXT, effective INTEGER, PRIMARY KEY(id,revision)
);
CREATE VIEW IF NOT EXISTS active_grants AS
 SELECT * FROM grants g WHERE state='active' AND NOT EXISTS
 (SELECT 1 FROM grants newer WHERE newer.id=g.id AND newer.revision>g.revision);
CREATE TABLE IF NOT EXISTS handoff (
 work TEXT, role TEXT, revision INTEGER, refs TEXT, PRIMARY KEY(work,role,revision)
);
CREATE TABLE IF NOT EXISTS frozen (profile TEXT PRIMARY KEY);
'''


class Ledger:
    def __init__(self, path, inventory, outlet, clock=time.time):
        self.inv, self.out, self.clock = inventory, outlet, clock
        self.conn = sqlite3.connect(path, isolation_level=None, timeout=10)
        self.conn.row_factory = sqlite3.Row
        self.conn.executescript(SCHEMA)

    def close(self):
        self.conn.close()

    @contextmanager
    def write(self):
        with self.conn:
            self.conn.execute('BEGIN IMMEDIATE')
            yield self.conn

    def one(self, sql, *args):
        return self.conn.execute(sql, args).fetchone()

    def receive(self, work, project, allowed):
        payload = encode(sorted(set(allowed)))
        with self.write() as db:
            db.execute('INSERT OR IGNORE INTO work(id,project,allowed) VALUES(?,?,?)', (work, project, payload))
            row = self.one('SELECT * FROM work WHERE id=?', work)
            if (row['project'], row['allowed']) != (project, payload):
                raise ValueError('id_conflict')
            return row['state']

    def evaluate(self, work, *, policy=True):
        # 仅模拟可信 Eval 已作出的固定准入决定；工作键兼作唯一 Ticket 键。
        with self.write() as db:
            router = self.binding(work, 'router')
            current = self.one('SELECT * FROM work WHERE id=?', work)
            if router and current['state'] == 'received':
                policy = policy and not self._path_issue(router, current)
            if policy:
                db.execute("UPDATE work SET state='active' WHERE id=? AND state='received'", (work,))
            return self.one('SELECT state FROM work WHERE id=?', work)['state'] == 'active'

    def binding(self, work, role):
        row = self.one('SELECT snapshot FROM binding WHERE work=? AND role=?', work, role)
        if row:
            data = json.loads(row['snapshot'])
            data['routes'] = frozenset(Route(*r) for r in data['routes'])
            return Binding(**data)

    def _save(self, binding):
        data = asdict(binding)
        data['routes'] = sorted(binding.routes)
        self.conn.execute('INSERT OR REPLACE INTO binding VALUES(?,?,?)',
                          (binding.work, binding.role, encode(data)))

    def bind(self, work, role, **selection):
        with self.write():
            saved = self.binding(work, role)
            if saved:
                return saved
            candidate = self.inv.inspect(work, role, **selection)
            self._save(candidate)
            return candidate

    def _check(self, b, call):
        work = self.one('SELECT * FROM work WHERE id=?', call.work)
        if not work or work['state'] != 'active' or call.attempt != work['attempt']:
            return 'work_denied'
        if call.revision != b.revision:
            return 'stale_revision'
        return self._path_issue(b, work)

    def _path_issue(self, b, work):
        if b.paused:
            return b.paused
        if self.one('SELECT 1 FROM frozen WHERE profile=?', b.profile):
            return 'evidence_mismatch'
        problem = self.inv.check(b, routes(work['allowed']))
        if problem:
            return problem
        for route in self.inv.observe(b).profile.routes:
            if route.billing != 'subscription' and not self.one(
                "SELECT 1 FROM active_grants WHERE profile=? AND role=? AND project=? AND permitted=?",
                b.profile, b.role, work['project'], encode(route)):
                return 'grant_denied'

    def _cancel_prepared(self, work, reason, role=None):
        # 只处理确定未交给出口的记录；sending 可能已送达，不得释放。
        pending = self.conn.execute("""SELECT request FROM dispatch WHERE work=? AND state='prepared'
            AND (? IS NULL OR role=?)""", (work, role, role)).fetchall()
        for row in pending:
            self._not_sent(row['request'], reason)

    def _not_sent(self, request, reason):
        self.conn.execute('DELETE FROM charge WHERE request=?', (request,))
        self.conn.execute("UPDATE dispatch SET state='not_sent',denial=? WHERE request=?", (reason, request))

    def new_attempt(self, work):
        with self.write() as db:
            if not db.execute("UPDATE work SET attempt=attempt+1 WHERE id=? AND state='active'", (work,)).rowcount:
                raise PermissionError('work_denied')
            self._cancel_prepared(work, 'work_denied')

    def stop(self, work):
        with self.write() as db:
            db.execute("UPDATE work SET state='stopped' WHERE id=?", (work,))
            self._cancel_prepared(work, 'work_denied')

    def grant(self, grant_id, profile, route, role, project, *, actor='maintainer'):
        # 实验把许可细分到单一路径、单个角色和项目；收窄通过撤销相应记录实现。
        if actor != 'maintainer' or route.billing not in ('metered', 'extra_paid'):
            raise PermissionError('grant_denied')
        if role not in ('worker', 'router') or not all((grant_id, profile, project, *route)):
            raise ValueError('invalid grant')
        with self.write() as db:
            existing = self.one('SELECT * FROM grants WHERE id=? ORDER BY revision DESC', grant_id)
            values = (profile, encode(route), role, project)
            if existing:
                if tuple(existing)[2:6] != values or existing['state'] != 'active':
                    raise ValueError('id_conflict')
                return
            db.execute('INSERT INTO grants VALUES(?,1,?,?,?,?,?,?,?)',
                       (grant_id, *values, 'active', actor, int(self.clock())))

    def revoke(self, grant_id, *, actor='maintainer'):
        if actor != 'maintainer':
            raise PermissionError('grant_denied')
        with self.write() as db:
            db.execute("""INSERT INTO grants SELECT id,revision+1,profile,permitted,role,project,
                        'revoked',?,? FROM active_grants WHERE id=?""", (actor, int(self.clock()), grant_id))
            rows = db.execute("""SELECT request,grants FROM charge JOIN dispatch USING(request)
                                 WHERE state='prepared'""").fetchall()
            for row in rows:
                if grant_id in json.loads(row['grants']):
                    self._not_sent(row['request'], 'grant_denied')

    def switch(self, work, role, revision, target, handoff, history, *, runner=None, actor='maintainer'):
        if actor != 'maintainer':
            raise PermissionError('work_denied')
        with self.write() as db:
            old = self.binding(work, role)
            if not old or old.revision != revision:
                raise ValueError('stale_revision')
            current = self.one('SELECT * FROM work WHERE id=?', work)
            if current['state'] != 'active':
                raise PermissionError('work_denied')
            new = self.inv.inspect(work, role, runner or old.runner, old.client, target, revision+1)
            problem = self._path_issue(new, current)
            if old.profile == new.profile and old.routes and not new.routes <= old.routes:
                problem = 'route_unapproved'
            if self.one("SELECT 1 FROM dispatch WHERE work=? AND role=? AND state IN ('sending','unknown')", work, role):
                problem = 'outcome_unknown'
            self._cancel_prepared(work, problem or 'stale_revision', role)
            if problem:
                # 改选失败也必须留下暂停状态，不能随异常回滚后继续向旧目标发送。
                self._save(replace(old, paused=problem))
            else:
                summary = handoff.project(old, new, history)
                self._save(new)
                db.execute('INSERT INTO handoff VALUES(?,?,?,?)', (work, role, new.revision, encode(summary['refs'])))
                return summary
        if problem == 'outcome_unknown':
            raise ValueError(problem)
        raise PermissionError(problem)

    def recall(self, work, role, revision, ref, history):
        with self.write():
            b = self.binding(work, role)
            saved = self.one('SELECT refs FROM handoff WHERE work=? AND role=? AND revision=?', work, role, revision)
            current = self.one('SELECT * FROM work WHERE id=?', work)
            if not saved or b.revision != revision or current['state'] != 'active':
                return None
            if ref in json.loads(saved['refs']) and ref in history and not self._path_issue(b, current):
                return history[ref].read(b.routes)

    @staticmethod
    def _decision(b, state, reason=None, reserved=0):
        return Decision(state, reason, b.role, b.runner, b.profile, reserved)

    def _prior(self, call):
        rows = self.conn.execute('''SELECT * FROM dispatch WHERE request=? OR
            (work=? AND role=? AND operation=?)''',
            (call.request, call.work, call.role, call.operation)).fetchall()
        if not rows:
            return None
        if len(rows) != 1 or rows[0]['fingerprint'] != call.fingerprint():
            return Decision('paused', 'id_conflict', call.role, '', None)
        row = rows[0]
        unknown = row['state'] in ('sending', 'unknown')
        return Decision('unknown' if unknown else row['state'], 'outcome_unknown' if unknown else row['denial'],
                        row['role'], row['runner'], row['profile'])

    def _day(self):
        return int(self.clock()) // 86400 * 86400

    def _policy(self, profile):
        return self.one('SELECT * FROM policy WHERE profile=? ORDER BY revision DESC', profile) or {
            'mode': 'off', 'ceiling': None, 'revision': 0}

    def budget(self, profile, limit, mode=None, *, actor='maintainer', currency='USD', precision=2,
               period='day', timezone='UTC'):
        if actor != 'maintainer':
            raise PermissionError('grant_denied')
        if (currency, precision, period, timezone) != ('USD', 2, 'day', 'UTC'):
            raise ValueError('unsupported budget window or currency')
        _amount(limit)
        if mode is None:
            mode = 'off' if limit is None else 'strict'
        if mode not in ('strict', 'advisory', 'off') or (mode == 'off') != (limit is None):
            raise ValueError('invalid budget')
        with self.write() as db:
            old = self._policy(profile)
            if (old['mode'], old['ceiling']) != (mode, limit):
                db.execute('INSERT INTO policy VALUES(?,?,?,?,?,?)',
                           (profile, old['revision'] + 1, mode, limit, actor, int(self.clock())))
                rows = db.execute("""SELECT request FROM charge JOIN dispatch USING(request)
                                     WHERE state='prepared' AND charge.profile=?""", (profile,)).fetchall()
                for row in rows:
                    self._not_sent(row['request'], 'stale_revision')

    def _window(self, profile, day):
        return self.one("""SELECT coalesce(sum(actual),0) spent, coalesce(sum(hold),0) held,
            count(*) FILTER(WHERE actual IS NULL AND upper IS NULL) unbounded,
            count(*) FILTER(WHERE actual IS NULL AND estimate IS NULL) unpriced,
            coalesce(sum(coalesce(actual,estimate)),0) forecast
            FROM charge WHERE profile=? AND day=?""", profile, day)

    def totals(self, profile, day=None):
        row = self._window(profile, self._day() if day is None else day)
        return row['spent'], row['held']

    def _grants(self, b, expected):
        work = self.one('SELECT project FROM work WHERE id=?', b.work)
        active = self.conn.execute('SELECT id,permitted FROM active_grants WHERE profile=? AND project=? AND role=? ORDER BY id',
                                   (b.profile, work['project'], b.role))
        return encode([row['id'] for row in active if Route(*json.loads(row['permitted'])) in expected])

    def _cap_valid(self, profile, expected, day, ceiling):
        cap = self.inv.caps.get(profile)
        return (isinstance(cap, CapProof) and cap.enforced is True and cap.profile == profile
                and cap.day == day and cap.routes == expected and _amount(cap.limit) == ceiling)

    def _reserve(self, call, b, expected, upper, estimate):
        if all(r.billing == 'subscription' for r in expected):
            return self._decision(b, 'prepared')
        day = self._day()
        policy = self._policy(b.profile)
        w = self._window(b.profile, day)
        ceiling = policy['ceiling']
        via_cap = False
        if policy['mode'] == 'strict':
            if w['unbounded']:
                return self._decision(b, 'paused', 'bound_unknown')
            # 外部强制限额只模拟可证的最保守形式：独占剩余预算，不额外发一份余额。
            if upper is None and self._cap_valid(b.profile, expected, day, ceiling):
                via_cap = True
                upper = max(0, ceiling - w['spent'] - w['held'])
        forecast = None if estimate is None or w['unpriced'] else w['forecast'] + estimate
        state, reason, hold = decide_budget(mode=policy['mode'], limit=ceiling, spent=w['spent'],
                                           held=w['held'], upper=upper, forecast=forecast)
        if state == 'prepared':
            self.conn.execute("""INSERT INTO charge(request,profile,day,revision,grants,upper,hold,estimate,warning,via_cap)
                VALUES(?,?,?,?,?,?,?,?,?,?)""", (call.request, b.profile, day, policy['revision'],
                self._grants(b, expected), upper if policy['mode'] == 'strict' else None, hold, estimate, reason, via_cap))
        return self._decision(b, state, reason, hold)

    def prepare(self, call, *, upper=None, estimate=None):
        _amount(upper)
        _amount(estimate)
        with self.write() as db:
            prior = self._prior(call)
            if prior and prior.state != 'not_sent':
                return prior
            b = self.binding(call.work, call.role)
            if b is None:
                return Decision('paused', 'route_unknown', call.role, '', None)
            problem = self._check(b, call)
            if problem:
                return self._decision(b, 'paused', problem)
            expected = self.inv.observe(b).profile.routes
            if prior:
                # 旧尝试已在出口确认未发。保留业务键，必须按最新条件重新预留。
                if not self.one('SELECT 1 FROM dispatch WHERE request=?', call.request):
                    return self._decision(b, 'paused', 'id_conflict')
            result = self._reserve(call, b, expected, upper, estimate)
            if result.state == 'prepared':
                if prior:
                    db.execute('DELETE FROM dispatch WHERE request=?', (call.request,))
                db.execute("""INSERT INTO dispatch(request,work,role,operation,fingerprint,attempt,revision,
                    runner,profile,forwarded,expected,state,created) VALUES(?,?,?,?,?,?,?,?,?,?,?,'prepared',?)""",
                    (call.request, call.work, call.role, call.operation, call.fingerprint(), call.attempt,
                     b.revision, b.runner, b.profile, b.forwarded, encode(sorted(expected)), int(self.clock())))
            return result

    def send(self, call):
        # 先提交意图。若此后进程死亡，不知道是否已交付，绝不能再次投递。
        with self.write() as db:
            prior = self._prior(call)
            if not prior:
                raise ValueError('prepare first')
            if prior.state == 'not_sent':
                return Decision('paused', prior.reason, call.role, prior.runner, prior.profile)
            if prior.state != 'prepared':
                return prior
            changed = db.execute("UPDATE dispatch SET state='sending' WHERE request=? AND state='prepared'",
                                 (call.request,)).rowcount
            if not changed:
                return Decision('paused', 'id_conflict', call.role, prior.runner, prior.profile)
        with self.write() as db:
            b = self.binding(call.work, call.role)
            problem = self._check(b, call)
            row = self.one('SELECT * FROM dispatch WHERE request=?', call.request)
            if row['state'] != 'sending' or row['usage'] != 'not_called':
                return self._prior(call)
            if not problem:
                current = self.inv.observe(b).profile.routes
                if not current <= routes(row['expected']):
                    problem = 'route_unapproved'
            charge = self.one('SELECT * FROM charge WHERE request=?', call.request)
            if not problem and charge:
                policy = self._policy(b.profile)
                if (charge['day'] != self._day() or charge['revision'] != policy['revision']
                        or charge['grants'] != self._grants(b, routes(row['expected']))):
                    problem = 'stale_revision'
                elif charge['via_cap'] and not self._cap_valid(b.profile, current, charge['day'], policy['ceiling']):
                    problem = 'bound_unknown'
            if problem:
                self._not_sent(call.request, problem)
                return self._decision(b, 'paused', problem)
            self.out.deliver(call.request, b, current)
            db.execute("UPDATE dispatch SET state='sent',usage='pending',expected=? WHERE request=?",
                       (encode(sorted(current)), call.request))
            return self._decision(b, 'sent')

    def reconcile(self, request, evidence_id, actual=None, *, amount=None, source='meter'):
        _amount(amount)
        with self.write() as db:
            row = self.one('SELECT * FROM dispatch WHERE request=?', request)
            if not row or row['state'] not in ('sending', 'sent', 'unknown'):
                raise ValueError('no possible dispatch')
            proof = self.one('SELECT * FROM evidence WHERE source=? AND id=?', source, evidence_id)
            if proof:
                if (proof['request'], proof['actual'], proof['amount']) != (request, encode(actual), amount):
                    raise ValueError('id_conflict')
                return row['usage']
            db.execute('INSERT INTO evidence VALUES(?,?,?,?,?,?)',
                       (source, evidence_id, request, encode(actual), amount, int(self.clock())))
            known = Route(*json.loads(row['actual'])) if row['actual'] else None
            mismatch = actual and (actual not in routes(row['expected']) or (known and actual != known))
            if amount is not None:
                charge = self.one('SELECT * FROM charge WHERE request=?', request)
                if not charge:
                    mismatch = mismatch or amount != 0
                elif charge['actual'] is not None:
                    mismatch = mismatch or charge['actual'] != amount
                else:
                    mismatch = mismatch or (charge['upper'] is not None and amount > charge['upper'])
                    db.execute('UPDATE charge SET actual=?,hold=0,proof=? WHERE request=?',
                               (amount, encode((source, evidence_id)), request))
                    policy = self._policy(charge['profile'])
                    if policy['mode'] == 'advisory' and self.totals(charge['profile'], charge['day'])[0] >= policy['ceiling']:
                        db.execute("UPDATE charge SET warning='advisory_threshold' WHERE request=?", (request,))
            if mismatch or row['usage'] == 'mismatch':
                status = 'mismatch'
                db.execute('INSERT OR IGNORE INTO frozen VALUES(?)', (row['profile'],))
            else:
                status = 'verified' if known or actual else 'pending'
            db.execute('''UPDATE dispatch SET usage=?,actual=?,state=CASE WHEN ? THEN 'sent' ELSE state END
                          WHERE request=?''', (status, encode(known or actual) if known or actual else None,
                                               actual is not None, request))
            return status

    def records(self, work, role):
        results = []
        for row in self.conn.execute('SELECT * FROM dispatch WHERE work=? AND role=? ORDER BY rowid', (work, role)):
            entry = {k: row[k] for k in ('request', 'runner', 'profile', 'state', 'usage', 'forwarded')}
            entry['expected'] = sorted(routes(row['expected']))
            entry['reason'] = row['denial']
            if entry['state'] == 'sending':
                entry.update(state='unknown', usage='pending')
            entry['actual'] = Route(*json.loads(row['actual'])) if row['actual'] else None
            charge = self.one('SELECT actual,estimate,hold,warning FROM charge WHERE request=?', row['request'])
            entry['cost'] = dict(charge) if charge else None
            results.append(entry)
        return results
