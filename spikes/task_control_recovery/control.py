"""F03 offline state machine. Inputs are classified fixture facts, not raw user text."""

from pathlib import Path
from tempfile import TemporaryDirectory

import policy as evaluations
from journal import Journal, key
from runner import Runner
from workspace import Workspace

PEOPLE = {'owner', 'requester', 'viewer', 'delegate'}
ACTIONS = {'pause', 'resume', 'stop', 'cancel'}
GRACE = 5
HUMAN = {'follow', 'status'}
TERMINAL = {'exited', 'cancelled_before_start'}


class Engine:
    def __init__(self, slots=2):
        if slots < 1:
            raise ValueError('at least one regular slot')
        self.slots = slots
        self.tmp = TemporaryDirectory()
        self.journal = Journal(Path(self.tmp.name) / 'fixture.db')
        self.workspaces = {}
        self.runner = Runner()
        self.members = PEOPLE.copy()

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.journal.db.close()
        self.tmp.cleanup()

    def seed(self, name, basis='explicit', requester='requester'):
        """Fixed successful evaluation for independent fixture scenarios."""
        with self.journal.change() as book:
            if requester not in self.members:
                return False
            return self._accept(book, name, dict(status='accepted', policy=book.policy,
                                                 basis=basis, actor=requester))

    def _accept(self, book, name, evaluation):
        if not book.accept(name, evaluation):
            return False
        t = book.tickets[name]
        self.workspaces[t.workspace] = Workspace(self.tmp.name)
        t.approved = self._version(t)
        return True

    def workspace(self, name):
        return self.workspaces[self.ticket(name).workspace]

    def ticket(self, name):
        return self.journal.read().tickets[name]

    def status(self, name):
        t = self.ticket(name)
        return dict(state='paused' if t.pause else t.phase, target=t.target, progress=t.progress,
                    reason=t.reason, mandate=t.mandate['status'],
                    pending={k: c['reason'] or c['execution'] for k, c in t.calls.items()
                             if c['execution'] not in TERMINAL})

    @staticmethod
    def _enqueue(book, t, kind):
        if t.runnable and not t.attempt and book.queue.get(t.id) not in HUMAN:
            book.queue[t.id] = kind if t.session else 'new'

    def wake(self, name, kind):
        with self.journal.change() as book:
            self._enqueue(book, book.tickets[name], kind)

    def schedule(self):
        started = []
        with self.journal.change() as book:
            if book.frozen:
                return []
            used = [t.attempt['slot'] for t in book.tickets.values() if t.attempt]
            for name in sorted(book.queue, key=lambda n: book.queue[n] not in HUMAN):
                t = book.tickets[name]
                if (not t.runnable or t.attempt or name in self.runner.offline or (name, 'work') in self.runner.denied
                        or any(c['execution'] == 'unknown' for c in t.calls.values())):
                    continue
                if used.count('regular') < self.slots:
                    slot = 'regular'
                elif book.queue[name] in HUMAN and 'extra' not in used:
                    slot = 'extra'
                else:
                    continue
                t.epoch = max(1, t.epoch)  # invalidate() already advanced the fence
                t.session = t.session or key('session', name)
                t.attempt = dict(id=key(name, t.epoch), epoch=t.epoch, session=t.session,
                                 runner='fixture', slot=slot, stage='preparing')
                used.append(slot)
                started.append(name)
                del book.queue[name]
        return started

    def release(self, name, *, background=False, phase='active'):
        """Fixture handoff or end of a round (not a worker's progress report)."""
        with self.journal.change() as book:
            t = book.tickets[name]
            if not t.attempt or phase not in {'active', 'waiting', 'review', 'blocked', 'failed', 'closed'}:
                return
            if phase == 'active' and (background or any(c['execution'] not in TERMINAL for c in t.calls.values())):
                t.attempt['stage'] = 'background'
            elif phase in {'blocked', 'failed'}:
                # Relinquish the slot, but retain the current reporter until a restart or control action.
                t.attempt.update(slot=None, stage='report_only')
                t.phase = phase
            else:
                t.invalidate()
                t.phase = phase
                if phase == 'closed':
                    t.tracking = False

    def cleared(self, name, attempt):
        with self.journal.change() as book:
            t = book.tickets[name]
            if (not t.attempt or t.attempt['id'] != attempt or t.attempt['stage'] != 'report_only'
                    or t.phase not in {'blocked', 'failed'} or t.pause or t.needs
                    or t.mandate['status'] != 'valid' or (name, 'work') in self.runner.denied):
                return False
            t.invalidate()
            t.phase, t.reason = 'active', ''
            self._enqueue(book, t, 'recover')
            return True

    def deliver(self, name, event, target, *, cancel=None, actor='requester'):
        with self.journal.change() as book:
            t = book.tickets[name]
            if actor in {'bot', 'ci'} and t.phase not in {'closed', 'stopped'}:
                if event not in t.automatic:
                    t.automatic.append(event)
                return False
            if (actor not in self.members or actor not in {'owner', t.mandate['requester']}
                    or t.phase in {'closed', 'stopped'} or t.mandate['status'] != 'valid'
                    or any(i['event'] == event for i in t.inputs)):
                return False
            if not t.pause and t.phase in {'failed', 'blocked'} and not t.needs:
                self._retry(book, t, actor)
            t.rev += 1
            t.target = target
            t.inputs.append(dict(event=event, target=target, cancel=cancel, rev=t.rev))
            for call in t.calls.values():
                if call['execution'] == 'queued':
                    self._cancel(call)
            if t.runnable:
                self._outbound(book, t, 'ack', event, f'已收到修改要求：{target}。')
            self._enqueue(book, t, 'follow')
            return True

    def report(self, name, attempt, cursor, progress, *, rev=None):
        with self.journal.change() as book:
            t = book.tickets[name]
            if (not t.owns(attempt) or book.frozen or cursor != t.cursor + 1 or cursor > len(t.inputs)
                    or (rev is not None and rev != t.rev)):
                return False
            item = t.inputs[cursor - 1]
            t.cursor, t.progress = cursor, progress
            call = t.calls.get(item['cancel'])
            if call:
                self._cancel(call)
                self._observe(book, t, call)
            return True

    def _version(self, t):
        return self.workspaces[t.workspace].snapshot()['version']

    def verified(self, name):
        t = self.ticket(name)
        return self._verified(t)

    def _verified(self, t):
        return any(c['kind'] == 'test' and c['operation'] == t.target and c['rev'] == t.rev
                   and c['version'] == self._version(t) and c['proof']
                   for c in t.calls.values())

    def request(self, name, attempt, call_id, kind='test', *, operation=None):
        operation = operation or call_id
        with self.journal.change() as book:
            t = book.tickets[name]
            version = self._version(t)
            if (book.frozen or not t.owns(attempt) or t.cursor != len(t.inputs)
                    or kind not in {'test', 'write', 'paid'} or call_id in t.calls
                    or not version or (kind == 'write' and t.approved != version)
                    or any(c['operation'] == operation
                           and (kind != 'test' or c['kind'] != 'test'
                                or (c['version'] == version and c['rev'] == t.rev))
                           for c in t.calls.values())):
                return False
            t.calls[call_id] = dict(id=call_id, operation=operation, kind=kind, attempt=attempt,
                                    session=t.session, epoch=t.epoch, rev=t.rev, workspace=t.workspace,
                                    version=version, execution='queued', cancel='none',
                                    owner=key(name, attempt, call_id), risk='safe' if kind == 'test' else 'high',
                                    deadline=None, forced=False, result=None, reason='', usage=None, proof=False)
            return call_id

    def _allowed(self, book, t, c):
        if (book.frozen or not t.owns(c['attempt']) or c['epoch'] != t.epoch or c['rev'] != t.rev
                or c['workspace'] != t.workspace or c['version'] != self._version(t)
                or (t.id, c['kind']) in self.runner.denied or (t.id, 'work') in self.runner.denied
                or t.id in self.runner.offline):
            return False
        return not any(other is not c and other['execution'] in {'running', 'unknown', 'dispatching'}
                       and (other['execution'] != 'running' or 'write' in (c['kind'], other['kind']))
                       for other in t.calls.values())

    def start(self, name, call_id, *, before_handoff=None):
        with self.journal.change() as book:
            t = book.tickets[name]
            c = t.calls[call_id]
            if c['execution'] != 'queued' or not self._allowed(book, t, c):
                return False
            c['execution'] = 'dispatching'
        if before_handoff:
            before_handoff()
        with self.journal.change() as book:
            t = book.tickets[name]
            c = t.calls[call_id]
            if c['execution'] != 'dispatching':
                return False
            if not self._allowed(book, t, c):
                c.update(execution='cancelled_before_start', reason='handoff_denied')
                return False
            if c['kind'] == 'write':
                if c['version'] != t.approved or not self.workspaces[t.workspace].apply(c['version']):
                    c.update(execution='cancelled_before_start', reason='workspace_conflict')
                    return False
                t.approved = self._version(t)
            self.runner.start(name, c)
            c['execution'] = 'running'
            t.attempt['stage'] = 'running'
            return True

    @staticmethod
    def _cancel(c):
        if c['execution'] == 'queued':
            c['execution'] = 'cancelled_before_start'
        elif c['execution'] not in TERMINAL and c['cancel'] == 'none':
            c['cancel'] = 'requested'

    def _observe(self, book, t, c):
        ref = (t.id, c['id'])
        if c['execution'] == 'exited' and c['kind'] == 'paid' and c['usage'] is None:
            receipt = self.runner.observe(ref)
            if receipt and receipt['owner'] == c['owner']:
                c['usage'] = receipt['usage']
        if c['execution'] in TERMINAL | {'queued'}:
            return
        fact = self.runner.observe(ref)
        if fact is None:
            c.update(execution='unknown', reason='outcome_unknown')
        elif not fact:
            c.update(execution='cancelled_before_start' if c['cancel'] != 'none' else 'queued', reason='')
        elif fact['owner'] != c['owner']:
            c.update(execution='unknown', reason='owner_changed')
        elif fact['result'] and not fact['children']:
            current = t.owns(c['attempt']) and t.rev == c['rev'] and c['version'] == self._version(t)
            c.update(execution='exited', result=fact['result'], usage=fact['usage'], reason='',
                     proof=current and fact['result'] == 'passed')
        else:
            c.update(execution='running', reason='')
            if c['cancel'] == 'none':
                return
            if fact['risk'] != 'safe' or c['risk'] != 'safe':
                c['reason'] = 'unsafe_to_interrupt'
            elif c['cancel'] == 'requested':
                self.runner.signal(ref)
                c['cancel'] = 'acknowledged'
                if t.phase == 'stopped':
                    c['deadline'] = book.clock + GRACE
            elif t.phase == 'stopped' and not c['forced'] and book.clock >= c['deadline']:
                if self.runner.reliable_clock:
                    self.runner.signal(ref, force=True)
                    c['forced'] = True
                else:
                    c['reason'] = 'clock_unknown'

    def reconcile(self, name):
        with self.journal.change() as book:
            t = book.tickets[name]
            for c in t.calls.values():
                self._observe(book, t, c)
            if (t.attempt and t.attempt['stage'] == 'background'
                    and all(c['execution'] in TERMINAL for c in t.calls.values())):
                t.invalidate()

    def tick(self, elapsed):
        if elapsed < 0:
            raise ValueError('clock must advance')
        with self.journal.change() as book:
            book.clock += elapsed
            for t in book.tickets.values():
                self._retry_due(book, t)
                for c in t.calls.values():
                    self._observe(book, t, c)

    def grant(self, by, actor, target, actions):
        with self.journal.change() as book:
            if (by != 'owner' or by not in self.members or actor not in self.members
                    or target not in book.tickets or not set(actions) <= ACTIONS):
                return False
            book.grants.append(dict(actor=actor, target=target, actions=list(actions),
                                    revision=len(book.grants) + 1, status='valid' if actions else 'revoked'))
            return True

    def _permitted(self, book, t, actor, action):
        if actor not in self.members or action not in ACTIONS:
            return False
        if actor == 'owner':
            return True
        if actor == t.mandate['requester']:
            if action in {'pause', 'cancel'} or (action == 'resume' and t.pause and t.pause['by'] == actor):
                return True
        for grant in reversed(book.grants):
            if grant['actor'] == actor and grant['target'] == t.id:
                return action in grant['actions']
        return False

    def control(self, event, kind, actor, *, target='A', source='chat', policy=None, gate=True,
                call_id=None, pause_id=None, question_id=None):
        # gate/policy are synthetic trusted adapter facts, not claims in a message.
        ref = key(source, event)
        fingerprint = key(kind, actor, target, policy, gate, call_id, pause_id, question_id)
        with self.journal.change() as book:
            prior = book.events.get(ref)
            if prior:
                if prior['fingerprint'] == fingerprint:
                    return prior['decision']
                book.conflicts.append(dict(ref=ref, fingerprint=fingerprint))
                return 'conflict'
            if (source not in {'panel', 'chat'} or actor not in self.members
                    or (source == 'chat' and (not gate or not book.rules['listening']))):
                decision = 'denied'
            elif source == 'chat' and policy not in (None, book.policy):
                decision = 'stale'
            elif source == 'chat' and kind == 'stop' and target in book.tickets:
                # The default fixture supplies an immediate Eval unless another one owns this thread.
                evaluation = evaluations.enqueue(book, event, target, target, intent='stop', actor=actor)
                if evaluation is None:
                    decision = 'conflict'
                else:
                    row = book.evaluations[evaluation]
                    if row['status'] == 'evaluating':
                        row['status'] = self._decide(book, ref, target, kind, actor, None, None, None)
                        evaluations.advance(book, target)
                    decision = row['status']
            else:
                decision = self._decide(book, ref, target, kind, actor, call_id, pause_id, question_id)
            book.events[ref] = dict(source=source, event=event, actor=actor, target=target, intent=kind,
                                    policy=book.policy, grant_revision=len(book.grants),
                                    fingerprint=fingerprint, decision=decision,
                                    reason={'denied': 'not_authorized', 'stale': 'stale_input'}.get(decision, decision))
        if decision in {'stopped', 'paused', 'cancel_requested'}:
            self.reconcile(target)
        return decision

    def _decide(self, book, ref, target, kind, actor, call_id, pause_id, question_id):
        if target is None and kind == 'ambiguous_stop':
            self._ask(book, None, ref, 'target', actor)
            return 'needs_target'
        t = book.tickets.get(target)
        if not t or t.phase in {'closed', 'stopped'}:
            return 'stale'
        if kind.startswith('answer_'):
            question = self._pending(book, t.id)
            if (not question or question['id'] != question_id or question['kind'] != 'scope'
                    or not t.pause or question['pause'] != pause_id or pause_id != t.pause['id']):
                return 'stale'
            if actor not in question['audience']:
                return 'denied'
            kind = kind.removeprefix('answer_')
            if kind == 'hold':
                question['state'] = 'answered'
                return 'held'
            if kind not in {'cancel', 'resume', 'cancel_resume', 'stop'}:
                return 'denied'
            if not all(self._permitted(book, t, actor, action) for action in kind.split('_')):
                return 'denied'
            if kind.startswith('cancel') and call_id not in t.calls:
                return 'stale'
            question['state'] = 'answered'
            if kind == 'cancel_resume':
                self._cancel(t.calls[call_id])
                kind = 'resume'
        action = 'pause' if kind == 'ambiguous_stop' else kind
        if not self._permitted(book, t, actor, action):
            return 'denied'
        if action == 'pause':
            if not t.pause:
                t.pauses.append(dict(id=f'p{len(t.pauses) + 1}', by=actor, prior=t.phase, state='open',
                                     prior_reason=t.reason, baseline=self.workspaces[t.workspace].snapshot()))
                self._halt(book, t)
                if kind == 'ambiguous_stop':
                    self._ask(book, t, ref, 'scope', actor)
            return 'paused'
        if kind == 'resume':
            return self._resume(book, t, pause_id, ref)
        if kind == 'stop':
            self._stop(book, t)
            return 'stopped'
        if kind == 'cancel' and call_id in t.calls:
            self._cancel(t.calls[call_id])
            return 'cancel_requested'
        return 'stale'

    @staticmethod
    def _halt(book, t):
        book.queue.pop(t.id, None)
        t.retry = None
        Engine._expire_question(book, t)
        for effect in book.effects.values():
            if effect['ticket'] == t.id and effect['status'] == 'ready':
                effect['status'] = 'expired'
        t.invalidate()
        for c in t.calls.values():
            Engine._cancel(c)
            if t.phase == 'stopped' and c['execution'] not in TERMINAL:
                c['deadline'] = book.clock + GRACE

    def _stop(self, book, t):
        t.phase = 'stopped'
        t.mandate['status'] = 'withdrawn'
        if t.pause:
            t.pause['state'] = 'invalid'
        self._halt(book, t)

    def _resume(self, book, t, pause_id, ref):
        if not t.pause or pause_id != t.pause['id']:
            return 'stale'
        if t.mandate['status'] != 'valid' or (t.id, 'work') in self.runner.denied:
            t.reason = 'not_authorized'
            return 'held'
        for c in t.calls.values():
            self._observe(book, t, c)
        if any(c['execution'] not in TERMINAL for c in t.calls.values()):
            t.reason = 'outcome_unknown'
            return 'held'
        review = self.workspaces[t.workspace].review(t.pause, t.target)
        t.reviews.append(review)
        if review['impact'] != 'independent':
            t.reason = 'workspace_' + review['impact']
            self._ask(book, t, ref, 'workspace', 'owner')
            return 'held'
        t.approved = review['current']
        self._expire_question(book, t)
        t.reason = t.pause['prior_reason']
        t.pause['state'] = 'resumed'
        t.invalidate()
        if t.phase == 'active':
            t.reason = ''
            self._enqueue(book, t, 'follow')
        elif t.needs:
            self._ask(book, t, ref, t.needs[0], 'owner')
        return 'resumed'

    @staticmethod
    def _outbound(book, t, kind, identity, text, *, audience='thread', version=None):
        name = t.id if t else None
        effect_id = key(name, kind, identity, audience)
        book.effects.setdefault(effect_id, dict(id=effect_id, ticket=name, kind=kind, identity=identity,
                                                text=text, audience=audience, status='ready', receipt=None, sends=0,
                                                epoch=t.epoch if t else None, rev=t.rev if t else None,
                                                version=version))
        return effect_id

    def publish(self, name, attempt):
        with self.journal.change() as book:
            t = book.tickets[name]
            if not t.owns(attempt) or book.frozen or not self._verified(t):
                return False
            version = self._version(t)
            return self._outbound(book, t, 'result', key(t.rev, t.target, version),
                                  f'{t.target} 已验证通过。', version=version)

    def _sendable(self, book, effect):
        if effect['kind'] == 'question':
            q = self._pending(book, effect['ticket'])
            return (q is not None and q['id'] == effect['identity']
                    and set(q['audience']) <= self.members)
        t = book.tickets[effect['ticket']]
        if effect['kind'] == 'policy':
            return t.phase not in {'closed', 'stopped'} and not t.pause
        if effect['kind'] == 'failure':
            return not t.pause and t.phase == 'failed' and effect['epoch'] == t.epoch
        if not t.runnable or t.epoch != effect['epoch'] or t.rev != effect['rev']:
            return False
        if effect['kind'] == 'result':
            if (t.id, 'publish') in self.runner.denied or (t.id, 'work') in self.runner.denied:
                return False
            return self._verified(t) and self._version(t) == effect['version']
        return True

    def flush(self, *, before_handoff=None):
        for ref in self.journal.read().effects:
            with self.journal.change() as book:
                effect = book.effects[ref]
                if effect['status'] in {'received', 'expired', 'undelivered'}:
                    continue
                if effect['status'] in {'dispatching', 'unknown'}:
                    receipt = self.runner.lookup(ref)
                    if receipt != 'absent':
                        effect.update(status='received' if receipt else 'unknown', receipt=receipt)
                        continue
                if effect['sends'] >= 2:
                    effect['status'] = 'undelivered'
                    continue
                if book.frozen:
                    effect['status'] = 'ready'
                    continue
                if not self._sendable(book, effect):
                    effect['status'] = 'expired'
                    continue
                effect['status'] = 'dispatching'
                effect['sends'] += 1
            if before_handoff:
                before_handoff()
            with self.journal.change() as book:
                effect = book.effects[ref]
                if effect['status'] != 'dispatching':
                    continue
                if book.frozen or not self._sendable(book, effect):
                    effect['status'] = 'expired'
                    continue
                receipt = self.runner.send(effect)
                effect.update(status='received' if receipt else 'unknown', receipt=receipt)

    def restart(self):
        """Reopen only controller storage. Receivers and fixture files survive independently."""
        path = self.journal.path
        self.journal.db.close()
        self.journal = Journal(path)
        with self.journal.change() as book:
            for t in book.tickets.values():
                for c in t.calls.values():
                    self._observe(book, t, c)
                if t.attempt:
                    old_epoch = t.epoch
                    for c in t.calls.values():
                        if c['execution'] == 'queued':
                            self._cancel(c)
                    t.invalidate()
                    if t.runnable:
                        self._enqueue(book, t, 'follow' if len(t.inputs) > t.cursor else 'recover')
                        # Re-attest only existing, still applicable delivery intents, never tool starts.
                        for effect in book.effects.values():
                            if effect['ticket'] == t.id and effect['epoch'] == old_epoch:
                                effect['epoch'] = t.epoch
        self.schedule()
        self.flush()

    @staticmethod
    def _pending(book, name):
        return next((q for q in book.questions if q['ticket'] == name and q['state'] == 'open'), None)

    @staticmethod
    def _expire_question(book, t):
        q = Engine._pending(book, t.id)
        if q:
            q['state'] = 'expired'

    def _ask(self, book, t, event, kind, actor):
        name = t.id if t else None
        current = self._pending(book, name)
        if current:
            if current['kind'] == kind:
                return
            current['state'] = 'superseded'
        prompts = {
            'target': '你指的是哪张工单？',
            'permission': '当前不能继续验证，维护者能确认已开通所需的测试访问权限吗？',
            'sample': '缺少复现资料，能提供一个脱敏的登录失败示例吗？',
            'workspace': '人工修改与计划有冲突或影响不明，保留当前版本后应以哪条登录规则为准？',
        }
        if kind == 'scope':
            count = sum(c['execution'] not in TERMINAL for c in t.calls.values())
            options = ['保持暂停']
            if count and self._permitted(book, t, actor, 'cancel'):
                options.append('仅取消指定调用')
            if self._permitted(book, t, actor, 'resume'):
                options.append('核对后继续')
            if self._permitted(book, t, actor, 'stop'):
                options.append('永久停止')
            text = f'已暂停新操作，{count} 项待核对。你希望如何处理（{"、".join(options)}）？'
        else:
            text = prompts[kind]
        audience = [actor] if not t else sorted({'owner', t.mandate['requester']})
        q = dict(id=f'q{len(book.questions) + 1}', ticket=name, event=event, kind=kind,
                 pause=t.pause['id'] if t and t.pause else None, audience=audience, state='open')
        book.questions.append(q)
        self._outbound(book, t, 'question', q['id'], text, audience=audience)

    def block(self, name, attempt, needs):
        with self.journal.change() as book:
            t = book.tickets[name]
            if not t.owns(attempt) or not needs or not set(needs) <= {'permission', 'sample'}:
                return False
            t.invalidate()
            t.phase, t.needs, t.reason = 'blocked', list(needs), needs[0]
            self._ask(book, t, attempt, needs[0], 'owner')
            return True

    def answer(self, name, question, actor):
        with self.journal.change() as book:
            t = book.tickets[name]
            q = self._pending(book, name)
            if (not q or q['id'] != question or not t.needs or q['kind'] != t.needs[0]
                    or t.pause or t.phase != 'blocked' or t.mandate['status'] != 'valid'
                    or actor not in self.members or actor not in q['audience']
                    or (q['kind'] == 'permission' and actor != 'owner')):
                return False
            q['state'] = 'answered'
            t.needs.pop(0)
            if t.needs:
                t.reason = t.needs[0]
                self._ask(book, t, question, t.reason, actor)
            else:
                self._retry(book, t, actor)
            return True

    def fault(self, name, attempt, kind, *, unsent, output=''):
        with self.journal.change() as book:
            t = book.tickets[name]
            if not t.owns(attempt):
                return
            t.reason = f'{kind}: {output}'
            if unsent and kind in {'model', 'network'}:
                t.retry = dict(due=book.clock + 1, count=0, rev=t.rev, kind=kind)
            else:
                t.invalidate()
                t.phase = 'failed' if unsent else 'blocked'
                if not unsent:
                    t.reason = 'outcome_unknown'

    def final_failure(self, name):
        with self.journal.change() as book:
            t = book.tickets[name]
            if t.phase != 'failed' or t.pause:
                return False
            category = t.reason.partition(':')[0]
            if category not in {'prepare', 'network', 'model'}:
                category = '执行'
            return self._outbound(book, t, 'failure', t.epoch, f'{category} 失败，{t.target} 尚未交付。')

    def _retry_due(self, book, t):
        retry = t.retry
        if not retry or retry['due'] > book.clock or book.frozen:
            return
        if (not t.runnable or not t.attempt or retry['rev'] != t.rev or t.id in self.runner.offline
                or (t.id, 'paid') in self.runner.denied or (t.id, 'work') in self.runner.denied):
            t.retry = None
            return
        if self.runner.retry(t.id, book.clock):
            t.retry, t.reason = None, ''
            return
        retry['count'] += 1
        if retry['count'] == 3:
            t.invalidate()
            t.retry, t.phase = None, 'failed'
        else:
            retry['due'] = book.clock + 2 ** retry['count']

    def _retry(self, book, t, actor):
        if (actor not in self.members or actor not in {'owner', t.mandate['requester']}
                or t.phase not in {'failed', 'blocked'} or t.pause or t.needs
                or t.mandate['status'] != 'valid' or t.reason == 'outcome_unknown'
                or (t.id, 'work') in self.runner.denied):
            return False
        if t.attempt:
            t.invalidate()
        t.phase, t.reason = 'active', ''
        self._enqueue(book, t, 'follow')
        return True

    def retry(self, name, actor):
        with self.journal.change() as book:
            return self._retry(book, book.tickets[name], actor)

    def assess(self, event, thread, target, *, intent='accept', actor='owner', basis='explicit'):
        with self.journal.change() as book:
            return evaluations.enqueue(book, event, thread, target, intent=intent, actor=actor, basis=basis)

    def decide(self, ref, accepted):
        with self.journal.change() as book:
            row = book.evaluations[ref]
            if row['status'] != 'evaluating' or row['policy'] != book.policy:
                return row['status']
            target = row['target']
            row['status'] = 'rejected'
            if accepted and row['actor'] in self.members and book.rules['listening']:
                if row['intent'] == 'stop':
                    decision = self._decide(book, ref, target, 'stop', row['actor'], None, None, None)
                    if decision == 'stopped':
                        row['status'] = 'stopped'
                elif row['intent'] == 'accept':
                    original = dict(basis=row['basis'], requester=row['actor'], strength=book.rules['strength'])
                    if evaluations.eligible(book.rules, original, self.members):
                        row['status'] = 'accepted'
                        if not self._accept(book, target, row):
                            row['status'] = 'rejected'
            if row['intent'] == 'stop':
                event = book.events.get(key('chat', row['event']))
                if event and event['decision'] == 'queued' and event['target'] == target:
                    event.update(decision=row['status'], reason=row['status'], policy=book.policy,
                                 grant_revision=len(book.grants))
            evaluations.advance(book, row['thread'])
        if row['status'] == 'stopped':
            self.reconcile(target)
        return row['status']

    def change_policy(self, **changes):
        with self.journal.change() as book:
            previous = book.rules.copy()
            if not evaluations.replace(book, changes):
                return
            for t in book.tickets.values():
                if (t.phase not in {'stopped', 'closed'}
                        and evaluations.eligible(previous, t.mandate, self.members)
                        != evaluations.eligible(book.rules, t.mandate, self.members)):
                    self._outbound(book, t, 'policy', book.policy, '接单规则已调整，本单仍按原授权范围处理。')

    def reopen_review(self, name):
        with self.journal.change() as book:
            t = book.tickets[name]
            if t.phase != 'closed' or not book.rules['listening']:
                return False
            t.tracking = True
            return True

    def follow(self, name, event, actor, *, claimed=False):
        with self.journal.change() as book:
            t = book.tickets[name]
            if (t.phase != 'closed' or actor not in self.members or actor == 'viewer'
                    or any(i['event'] == event for i in t.inputs)):
                return False
            if t.mandate['status'] != 'valid' or not evaluations.eligible(book.rules, t.mandate, self.members):
                t.mandate['status'] = 'revoked'
                if book.rules['listening'] and not claimed:
                    evaluations.enqueue(book, event, name, key('unclaimed', name, event), actor=actor, basis='follow')
                return False
            if claimed or book.frozen:
                return False
            t.tracking, t.phase = True, 'active'
            t.inputs.append(dict(event=event, target=t.target, cancel=None, rev=t.rev))
            self._enqueue(book, t, 'follow')
            return True
