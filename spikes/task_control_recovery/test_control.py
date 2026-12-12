import json
import unittest
from itertools import permutations
from pathlib import Path

from control import Engine


class Scheduling(unittest.TestCase):
    def test_capacity_and_priority(self):
        for n in (1, 2):
            with self.subTest(n=n), Engine(n) as engine:
                for name in 'XYZ':
                    engine.seed(name)
                    engine.schedule()
                    engine.release(name)
                for name in 'AB'[:n]:
                    engine.seed(name)
                engine.schedule()
                engine.seed('new')
                engine.wake('Z', 'ci')
                self.assertEqual(engine.schedule(), [])
                engine.wake('X', 'follow')
                engine.wake('Y', 'status')
                self.assertEqual(engine.schedule(), ['X'])
                self.assertEqual(engine.ticket('X').attempt['slot'], 'extra')
                engine.release('A')
                self.assertEqual(engine.schedule(), ['Y'])
                self.assertEqual(engine.schedule(), [])
                self.assertIsNone(engine.ticket('Z').attempt)
                self.assertIsNone(engine.ticket('new').attempt)

    def test_offline_preparation_background_and_handoff(self):
        with Engine(1) as engine:
            for name in 'ABC':
                engine.seed(name)
            engine.runner.offline.add('A')
            self.assertEqual(engine.schedule(), ['B'])
            self.assertEqual(engine.schedule(), [])
            engine.release('B', background=True)
            self.assertEqual(engine.schedule(), [])
            engine.release('B', phase='waiting')
            self.assertEqual(engine.schedule(), ['C'])
            engine.release('C')
            engine.runner.offline.clear()
            self.assertEqual(engine.schedule(), ['A'])

    def test_reuse_and_read_only_status(self):
        with Engine() as engine:
            for name in 'AB':
                engine.seed(name)
            engine.schedule()
            before = engine.ticket('A')
            engine.wake('A', 'follow')
            self.assertEqual(engine.schedule(), [])
            self.assertEqual(engine.ticket('A'), before)
            self.assertNotEqual(before.workspace, engine.ticket('B').workspace)
            self.assertNotEqual(before.mandate['id'], engine.ticket('B').mandate['id'])
            engine.release('A')
            self.assertEqual(engine.status('A')['state'], 'active')
            self.assertEqual(engine.schedule(), [])


class Case(unittest.TestCase):
    def setUp(self):
        self.e = self.enterContext(Engine())
        self.r = self.e.runner
        for name in 'AB':
            self.e.seed(name)
        self.e.schedule()
        self.original = self.attempt()

    def attempt(self, name='A'):
        return self.e.ticket(name).attempt['id']

    def launch(self, call='full-test', name='A', kind='test', **kwargs):
        self.assertTrue(self.e.request(name, self.attempt(name), call, kind, **kwargs))
        self.assertTrue(self.e.start(name, call))

    def change(self):
        self.e.deliver('A', 'change', 'login', cancel='full-test')
        self.assertTrue(self.e.report('A', self.original, 1, 'read'))


class Redirect(Case):
    def test_change_while_running(self):
        self.launch()
        self.launch('lint')
        self.change()
        self.assertEqual(self.r.normal, [('A', 'full-test')])
        self.assertIsNone(self.r.jobs['A', 'full-test']['result'])
        self.assertFalse(self.e.deliver('A', 'change', 'login', cancel='full-test'))
        self.assertEqual(self.attempt(), self.original)
        self.r.exit(('A', 'full-test'))
        self.e.reconcile('A')
        self.assertFalse(self.e.verified('A'))
        self.launch('login')
        self.assertFalse(self.e.request('A', self.original, 'other', operation='login'))
        self.r.exit(('A', 'login'))
        self.e.reconcile('A')
        self.assertTrue(self.e.verified('A'))
        self.assertFalse(self.e.verified('B'))
        self.assertEqual(len({c['session'] for _, c in self.r.starts}), 1)
        self.assertEqual(self.e.status('A')['pending'], {'lint': 'running'})

    def test_queued_cancel(self):
        self.e.request('A', self.original, 'full-test')
        self.change()
        self.assertFalse(self.e.start('A', 'full-test'))
        self.assertEqual(self.r.starts, [])
        self.assertEqual(self.r.normal, [])
        self.launch('login')

    def test_completion_wins(self):
        self.launch()
        self.r.exit(('A', 'full-test'))
        self.change()
        self.assertEqual(self.r.normal, [])
        self.assertEqual(self.e.ticket('A').calls['full-test']['result'], 'passed')
        self.assertFalse(self.e.verified('A'))
        self.assertFalse(self.e.report('A', self.original, 1, 'old', rev=0))

    def test_offline_is_not_exit(self):
        self.launch()
        self.r.unreachable.add(('A', 'full-test'))
        self.change()
        self.assertEqual(self.e.status('A')['pending']['full-test'], 'outcome_unknown')
        self.e.request('A', self.original, 'update', 'write')
        self.assertFalse(self.e.start('A', 'update'))
        self.r.unreachable.clear()
        self.e.reconcile('A')
        self.assertEqual(self.r.normal, [('A', 'full-test')])

    def test_checkpoint_cannot_skip_a_gap(self):
        self.e.deliver('A', 'one', 'login')
        self.e.deliver('A', 'two', 'login')
        self.assertFalse(self.e.report('A', self.original, 2, 'skipped'))
        self.assertEqual(self.e.ticket('A').cursor, 0)


class DirectControl(Case):
    """ADR 005: 'panel' is the fixture's direct input, not a running CLI or web UI."""

    def test_old_resume_receipt_does_not_describe_the_current_pause(self):
        control = self.e.control
        self.assertEqual(control('first', 'pause', 'owner', source='panel'), 'paused')
        first = self.e.ticket('A').pause['id']
        resume = dict(kind='resume', actor='owner', source='panel', pause_id=first)
        self.assertEqual(control('r1', **resume), 'resumed')
        self.assertEqual(control('second', 'pause', 'requester'), 'paused')
        self.e.restart()
        current = self.e.ticket('A')
        self.assertNotEqual(current.pause['id'], first)
        self.assertEqual(current.pause['by'], 'requester')
        self.assertEqual(control('r1', **resume), 'resumed')  # original decision
        self.assertEqual(control('r2', **resume), 'stale')    # new request, old pause
        self.assertEqual(self.e.status('A')['state'], 'paused')
        self.assertEqual(self.e.ticket('A'), current)
        self.assertEqual(self.e.schedule(), [])

    def test_lost_stop_receipt_with_offline_tool_at_capacity(self):
        self.launch()
        self.r.offline.add('A')
        self.e.control('s1', 'stop', 'owner', source='panel')  # discard reply
        self.e.restart()
        self.assertEqual(self.e.control('s1', 'stop', 'owner', source='panel'), 'stopped')
        self.assertEqual(self.e.control('s1', 'stop', 'owner', source='panel', target='B'), 'conflict')
        status = self.e.status('A')
        self.assertEqual((status['state'], status['mandate']), ('stopped', 'withdrawn'))
        self.assertEqual(status['pending'], {'full-test': 'outcome_unknown'})
        self.assertEqual(self.e.status('B')['state'], 'active')
        self.assertEqual(self.r.normal, [])
        self.r.offline.clear()
        self.e.reconcile('A')
        self.e.reconcile('A')
        self.assertEqual(self.r.normal, [('A', 'full-test')])
        self.assertIn('full-test', self.e.status('A')['pending'])
        self.r.exit(('A', 'full-test'))
        self.e.reconcile('A')
        self.assertEqual(self.e.status('A')['pending'], {})
        self.assertEqual(self.e.status('A')['state'], 'stopped')
        self.assertFalse(self.e.verified('A'))
        self.assertEqual(len(self.r.starts), 1)


class Stop(Case):
    def test_denied_ignored_or_stale(self):
        for source in ('panel', 'chat'):
            for actor in ('viewer', 'requester', 'unknown', 'bot', None):
                self.assertEqual(self.e.control(str(actor), 'stop', actor, source=source), 'denied')
        self.assertEqual(self.e.control('quote', 'quote', 'owner'), 'denied')
        self.assertEqual(self.e.control('old', 'stop', 'owner', policy=0), 'stale')
        self.assertEqual(self.e.control('gate', 'stop', 'owner', gate=False), 'denied')
        self.assertEqual(self.e.status('A')['mandate'], 'valid')

    def test_grant_rechecked_at_commit(self):
        self.assertFalse(self.e.grant('viewer', 'viewer', 'A', ['stop']))
        self.assertFalse(self.e.grant('owner', 'bot', 'A', ['stop']))
        self.assertFalse(self.e.grant('owner', 'viewer', 'A', ['paid']))
        self.e.grant('owner', 'viewer', 'A', ['stop'])
        self.assertEqual(self.e.control('other', 'stop', 'viewer', target='B'), 'denied')
        queued = ('before', 'stop', 'viewer')
        self.e.grant('owner', 'viewer', 'A', [])
        self.assertEqual(self.e.control(*queued), 'denied')
        self.e.grant('owner', 'viewer', 'A', ['stop'])
        self.assertEqual(self.e.control(*queued), 'denied')
        self.assertEqual(self.e.control('now', 'stop', 'viewer'), 'stopped')
        self.assertEqual(self.e.control('now', 'stop', 'viewer'), 'stopped')
        self.assertEqual(self.e.control('now', 'stop', 'owner', target='B'), 'conflict')
        self.assertEqual(len(self.e.journal.read().conflicts), 1)
        self.assertEqual(self.e.status('B')['state'], 'active')

    def test_fence_between_preparation_and_handoff(self):
        for name, kind, source in [('A', 'write', 'panel'), ('B', 'paid', 'chat')]:
            self.e.request(name, self.attempt(name), 'queued')
            self.e.request(name, self.attempt(name), 'work', kind)
            def stop():
                self.assertEqual(self.e.control('stop', 'stop', 'owner', target=name, source=source), 'stopped')
            self.assertFalse(self.e.start(name, 'work', before_handoff=stop))
            self.assertFalse(self.e.start(name, 'queued'))
            self.assertEqual(self.e.status(name)['mandate'], 'withdrawn')
            self.assertFalse(self.e.deliver(name, 'later', 'login'))
        self.assertEqual(self.r.starts, [])
        self.assertEqual(self.e.schedule(), [])

    def test_grace_and_late_receipt(self):
        for name in ('fast', 'slow'):
            self.launch(name)
        self.launch('model', kind='paid')
        self.launch('full-test', 'B')
        self.e.control('s', 'stop', 'owner')
        self.assertEqual(self.r.normal, [('A', 'fast'), ('A', 'slow')])
        self.r.exit(('A', 'fast'))
        self.r.exit(('A', 'slow'), children=True)
        self.r.exit(('A', 'model'), usage=3)
        self.e.tick(4)
        self.assertFalse(self.r.force)
        self.e.tick(1)
        self.e.tick(20)
        self.assertEqual(self.r.force, [('A', 'slow')])
        self.assertIn('slow', self.e.status('A')['pending'])
        self.assertEqual(self.e.ticket('A').calls['model']['usage'], 3)
        self.r.exit(('A', 'slow'), 'terminated')
        self.e.reconcile('A')
        self.assertFalse(self.e.status('A')['pending'])
        self.assertEqual(self.e.status('B')['state'], 'active')

    def test_no_escalation_when_proof_changes(self):
        for job in ['shared', 'unknown', 'changed', 'offline', 'clock']:
            self.launch(job)
        self.r.jobs['A', 'shared']['risk'] = 'shared'
        self.r.jobs['A', 'unknown']['owner'] = None
        self.r.unreachable.add(('A', 'offline'))
        self.e.control('s', 'stop', 'owner')
        self.r.jobs['A', 'changed']['owner'] = 'different'
        self.r.reliable_clock = False
        self.e.tick(6)
        self.assertEqual(self.r.normal, [('A', 'changed'), ('A', 'clock')])
        self.assertFalse(self.r.force)
        self.assertEqual(len(self.e.status('A')['pending']), 5)
        self.r.reliable_clock = True
        self.r.exit(('A', 'offline'))
        self.r.unreachable.clear()
        self.e.tick(1)
        self.assertEqual(self.r.force, [('A', 'clock')])
        self.assertEqual(len(self.r.starts), 5)


class ControlVectors(unittest.TestCase):
    @staticmethod
    def replay(e, event):
        event = event.copy()
        kind = event.pop('kind')
        if kind == 'restart':
            e.restart()
        elif kind == 'exit':
            e.runner.exit(('A', event['call_id']), 'terminated')
            e.reconcile('A')
        elif kind == 'grace_elapsed':
            e.tick(6)
        else:
            e.control(event.pop('id'), kind, **event)
        e.flush()

    def test_contract(self):
        file = Path(__file__).resolve().parents[2] / 'specs/003-task-control-recovery/contracts/control-cases.json'
        cases = json.loads(file.read_text('utf-8'))
        self.assertEqual(len(cases), 17)
        for case in cases:
            with self.subTest(case=case['id']), Engine() as e:
                e.seed('A')
                e.grant('owner', 'delegate', 'A', ['pause'])
                e.schedule()
                e.request('A', e.ticket('A').attempt['id'], 'full-test')
                e.start('A', 'full-test')
                for event in case['events']:
                    self.replay(e, event)
                pauses = e.ticket('A').pauses
                questions = e.journal.read().questions
                observed = dict(state=e.status('A')['state'], pauses=len(pauses), questions=len(questions),
                                normal=len(e.runner.normal), force=len(e.runner.force),
                                resumes=sum(p['state'] == 'resumed' for p in pauses))
                self.assertEqual(observed, case['expect'])
                self.assertEqual(len(e.runner.messages), len(questions))
                self.assertEqual(len(e.runner.starts), 1)

    def test_all_orders_of_duplicate_pause_stop_and_launch(self):
        starts = pauses = 0
        for order in permutations('WABS'):
            with self.subTest(order=order), Engine() as e:
                e.seed('A')
                e.schedule()
                e.request('A', e.ticket('A').attempt['id'], 'write', 'write')
                for op in order:
                    if op == 'W':
                        e.start('A', 'write')
                    elif op == 'S':
                        e.control('s', 'stop', 'owner')
                    else:
                        e.control('repeat', 'ambiguous_stop', 'requester')
                e.flush()
                self.assertEqual(e.status('A')['state'], 'stopped')
                self.assertEqual(len(e.runner.starts), int(order[0] == 'W'))
                self.assertEqual(e.runner.messages, [])
                starts += len(e.runner.starts)
                pauses += len(e.ticket('A').pauses)
        self.assertEqual((starts, pauses), (6, 16))


class Questions(Case):
    def test_committed_before_question(self):
        self.launch()
        self.e.control('a', 'ambiguous_stop', 'requester')
        self.assertEqual(self.e.status('A')['state'], 'paused')
        self.assertFalse(self.r.messages)
        self.e.restart()
        self.e.control('b', 'ambiguous_stop', 'requester')
        self.e.flush()
        self.assertEqual(len(self.r.messages), 1)
        self.assertIn('待核对', self.r.messages[0]['text'])
        self.assertEqual(self.r.messages[0]['text'].count('？'), 1)
        self.assertNotIn('永久停止', self.r.messages[0]['text'])
        self.assertEqual(self.e.control('no', 'answer_stop', 'requester', pause_id='p1', question_id='q1'), 'denied')
        self.assertEqual(self.e.control('wait', 'answer_hold', 'requester', pause_id='p1', question_id='q1'), 'held')
        self.assertEqual(self.e.control('late', 'answer_resume', 'owner', pause_id='p1', question_id='q1'), 'stale')

    def test_cancel_and_resume_check_both_permissions(self):
        self.launch()
        self.e.control('a', 'ambiguous_stop', 'owner')
        answer = dict(pause_id='p1', question_id='q1', call_id='full-test')
        self.assertEqual(self.e.control('no', 'answer_cancel_resume', 'requester', **answer), 'denied')
        self.r.exit(('A', 'full-test'))
        self.assertEqual(self.e.control('yes', 'answer_cancel_resume', 'owner', **answer), 'resumed')
        self.assertEqual(len(self.r.normal), 1)

    def test_only_one_blocker_at_a_time(self):
        self.e.block('A', self.original, ['permission', 'sample'])
        self.e.flush()
        self.e.restart()
        self.assertEqual(len(self.r.messages), 1)
        self.assertFalse(self.e.answer('A', 'q1', 'viewer'))
        self.assertFalse(self.e.answer('A', 'q1', 'requester'))
        self.assertTrue(self.e.answer('A', 'q1', 'owner'))
        self.assertFalse(self.e.answer('A', 'q1', 'owner'))
        self.e.flush()
        self.assertEqual(len(self.r.messages), 2)
        self.assertTrue(self.e.answer('A', 'q2', 'requester'))
        self.assertEqual(self.e.schedule(), ['A'])
        self.assertEqual(self.e.ticket('A').mandate['scope'], 'login')
        self.assertFalse(self.e.journal.read().grants)
