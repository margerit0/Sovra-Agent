import itertools
import tempfile
import unittest
from dataclasses import replace
from pathlib import Path

from routing import Inventory, Observation, Outlet, Profile, Route
from ledger import Call, Ledger

A = Route('provider', 'account-a')
B = Route('provider', 'account-b')
C = Route('other', 'account-c')


class SelectionTests(unittest.TestCase):
    def setUp(self):
        self.inv = Inventory()
        self.out = Outlet()
        for runner, client in itertools.product(('local', 'cloud'), ('codex', 'claude')):
            profile = Profile('A', frozenset({A}), client)
            self.inv.add(Observation(runner, profile), native=True)

    def test_native_matrix_and_default(self):
        for runner, router, worker in itertools.product(('local', 'cloud'), ('codex', 'claude'), ('codex', 'claude')):
            for role, client in [('router', router), ('worker', worker)]:
                b = self.inv.inspect('job', role, runner, client)
                self.assertEqual((b.runner, b.client, b.layer), (runner, client, 'native'))
                self.assertIsNone(self.inv.check(b, {A}))
        self.assertEqual(self.inv.inspect('job', 'router').client, 'codex')
        self.assertFalse(self.out.calls)

    def test_manager_is_not_billing_or_transport(self):
        for manager, forwarded in itertools.product(('cc_switch', 'magpie', 'unknown'), (False, True)):
            p = Profile('selected', frozenset({A}), manager=manager, forwarded=forwarded)
            self.inv.add(Observation('local', p), external=True)
            b = self.inv.inspect('job', 'worker')
            self.assertEqual((b.layer, b.manager, b.forwarded), ('external', manager, forwarded))
            self.assertEqual(b.routes, {A})

    def test_missing_override_never_falls_back(self):
        b = self.inv.inspect('job', 'worker', task='missing')
        self.assertEqual((b.layer, b.profile), ('task', 'missing'))
        self.assertEqual(self.inv.check(b, {A}), 'route_unknown')

    def test_pool_can_narrow_but_not_expand(self):
        pool = Profile('pool', frozenset({A, B}), manager='magpie', forwarded=True)
        self.inv.add(Observation('local', pool), external=True)
        b = self.inv.inspect('job', 'worker')
        self.inv.add(Observation('local', replace(pool, routes=frozenset({B}))))
        self.assertIsNone(self.inv.check(b, {A, B}))
        self.inv.add(Observation('local', replace(pool, routes=frozenset({B, C}))))
        self.assertEqual(self.inv.check(b, {A, B, C}), 'route_unapproved')

    def test_no_cartesian_product_of_permissions(self):
        impostor = Route(C.service, A.account)
        self.inv.add(Observation('cloud', Profile('A', frozenset({impostor}))))
        self.assertEqual(self.inv.check(self.inv.inspect('job', 'worker', 'cloud'), {A, C}), 'route_unapproved')
        self.assertIsNone(self.inv.check(self.inv.inspect('job', 'worker'), {A}))

    def test_interleaved_jobs_keep_config_and_account_evidence(self):
        for pid, route, manager in [('A', A, 'cc_switch'), ('B', B, 'magpie'), ('C', C, 'cc_switch')]:
            p = Profile(pid, frozenset({route}), manager=manager, forwarded=(pid != 'A'))
            self.inv.add(Observation('local', p), external=(pid == 'A'))
        self.inv.roles['local', 'codex', 'worker'] = 'B'
        defaults = self.inv.external.copy(), self.inv.roles.copy()
        with tempfile.TemporaryDirectory() as tmp:
            db = Ledger(Path(tmp) / 'lab.db', self.inv, self.out)
            try:
                def queue(job, role, task=None):
                    db.receive(job, 'demo', (A, B, C))
                    db.evaluate(job)
                    db.bind(job, role, task=task)
                    call = Call(job, role, 'test', job + role)
                    self.assertEqual(db.prepare(call).state, 'prepared')
                    return call

                calls = [queue('one', 'router'), queue('one', 'worker'), queue('two', 'worker', 'C')]
                self.assertFalse(self.out.calls)
                for call in reversed(calls):
                    self.assertEqual(db.send(call).state, 'sent')
                db.send(queue('three', 'worker'))
                self.assertEqual([x[1] for x in self.out.calls], ['C', 'B', 'A', 'B'])
                self.assertEqual(db.reconcile('oneworker', 'record', B), 'verified')
                self.assertTrue(db.records('one', 'worker')[0]['forwarded'])
                self.assertEqual(defaults, (self.inv.external, self.inv.roles))
            finally:
                db.close()


class ChangeTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = Path(tmp.name) / 'lab.db'
        self.inv, self.out = Inventory(), Outlet()
        self.a = Observation('local', Profile('A', frozenset({A}), manager='cc_switch'))
        self.b = Observation('local', Profile('B', frozenset({B}), manager='magpie', forwarded=True))
        self.inv.add(self.a, external=True)
        self.inv.add(self.b)
        self.db = Ledger(self.path, self.inv, self.out)
        self.addCleanup(self.db.close)
        self.db.receive('one', 'project', (A, B))
        self.db.evaluate('one')
        for role in ('worker', 'router'):
            self.db.bind('one', role)
        self.call = Call('one', 'worker', 'check', 'q')

    def test_external_change_does_not_redirect_old_job(self):
        self.inv.add(self.b, external=True)
        self.db.receive('two', 'project', (A, B))
        self.db.evaluate('two')
        self.assertEqual(self.db.bind('two', 'worker').profile, 'B')
        another = Ledger(self.path, self.inv, self.out)
        self.addCleanup(another.close)
        self.assertEqual(another.bind('one', 'worker').profile, 'A')
        another.prepare(self.call)
        self.inv.add(replace(self.a, constrained=False))
        denied = another.send(self.call)
        self.assertEqual((denied.role, denied.reason), ('worker', 'isolation_lost'))
        self.assertTrue(denied.next_action)
        self.assertFalse(self.out.calls)
        self.inv.add(self.a)
        self.assertEqual(another.prepare(self.call).state, 'prepared')
        another.send(self.call)
        self.assertEqual(self.out.calls[0][2], A)

    def test_controlled_switch_preserves_tools_and_limits_recall(self):
        from routing import Handoff, Fragment
        self.db.prepare(self.call)
        history = {'log': Fragment('test ran', {B}, private='fake-secret'),
                   'review': Fragment('scope reduced', {B}),
                   'forbidden': Fragment('full history', {A})}
        progress = {'goal': 'fix', 'instruction': 'login tests only', 'changes': 'login.py',
                    'pending': 'wait', 'results': 'lint passed', 'history': 'not permitted'}
        handoff = Handoff(progress, {'tool-1': 'running'}, ('log', 'review', 'forbidden'))
        summary = self.db.switch('one', 'worker', 1, 'B', handoff, history)
        self.assertEqual(summary['progress']['instruction'], 'login tests only')
        self.assertEqual(summary['tools'], {'tool-1': 'running'})
        self.assertNotIn('history', summary['progress'])
        self.assertEqual(summary['refs'], ['log', 'review'])
        self.assertNotIn('scope reduced', str(summary))
        self.assertEqual(self.db.recall('one', 'worker', 2, 'log', history), 'test ran')
        history['review'] = Fragment('scope reduced', {A})
        self.assertIsNone(self.db.recall('one', 'worker', 2, 'review', history))
        self.assertIsNone(self.db.recall('one', 'worker', 1, 'log', history))
        self.assertEqual(self.db.binding('one', 'router').profile, 'A')
        self.assertEqual(self.db.send(self.call).state, 'paused')
        fresh = replace(self.call, operation='next', request='new', revision=2)
        self.assertEqual(self.db.prepare(fresh).state, 'prepared')
        self.db.send(fresh)
        self.assertEqual(self.out.calls, [('new', 'B', B)])
        self.db.stop('one')
        self.assertIsNone(self.db.recall('one', 'worker', 2, 'log', history))

    def test_auth_failures_and_unapproved_fallback(self):
        for obs, code in [(replace(self.a, auth_class='conflict'), 'auth_unavailable'),
                          (replace(self.a, auth_class='offline'), 'auth_unavailable'),
                          (replace(self.a, exhausted=True), 'quota_exhausted'),
                          (replace(self.a, evidence_ref=''), 'route_unknown'),
                          (replace(self.a, profile=replace(self.a.profile, routes=frozenset({A, C}))), 'route_unapproved')]:
            self.inv.add(obs)
            result = self.db.prepare(self.call)
            self.assertEqual(result.reason, code)
            self.assertTrue(result.next_action)
        self.assertFalse(self.out.calls)

    def test_repeated_intake_then_stop_and_late_evidence(self):
        self.inv.add(replace(self.a, auth_class='offline'))
        for _ in range(3):
            self.assertEqual(self.db.receive('event', 'demo', (A,)), 'received')
            self.db.bind('event', 'router')
            self.assertFalse(self.db.evaluate('event'))
        self.inv.add(self.a)
        self.assertTrue(self.db.evaluate('event'))
        self.assertEqual(self.db.receive('event', 'demo', (A,)), 'active')
        self.assertTrue(self.db.evaluate('event'))
        self.db.prepare(self.call)
        self.db.send(self.call)
        self.db.stop('one')
        self.assertFalse(self.db.evaluate('one'))
        self.assertEqual(self.db.reconcile('q', 'late', A), 'verified')
        self.assertEqual(self.db.prepare(replace(self.call, operation='next', request='new')).reason, 'work_denied')
        self.assertEqual(len(self.out.calls), 1)

    def test_denied_switch_pauses_original_until_explicit_recovery(self):
        from routing import Handoff
        self.db.prepare(self.call)
        with self.assertRaisesRegex(PermissionError, 'route_unknown'):
            self.db.switch('one', 'worker', 1, 'missing', Handoff({}, {}, ()), {})
        self.assertEqual(self.db.binding('one', 'worker').profile, 'A')
        self.assertEqual(self.db.send(self.call).state, 'paused')
        self.assertEqual(self.db.prepare(self.call).reason, 'route_unknown')
        self.assertFalse(self.out.calls)
        self.db.switch('one', 'worker', 1, 'A', Handoff({}, {}, ()), {})
        self.assertEqual(self.db.binding('one', 'worker').revision, 2)

    def test_stale_attempt_cannot_send_and_completed_work_cannot_replay(self):
        self.db.prepare(self.call)
        self.db.send(self.call)
        queued = replace(self.call, operation='queued', request='queued')
        self.db.prepare(queued)
        self.db.new_attempt('one')
        self.assertEqual(self.db.send(queued).reason, 'work_denied')
        self.assertEqual(self.db.reconcile('q', 'late', A), 'verified')
        retry = replace(self.call, request='new', attempt=2)
        self.assertNotEqual(self.db.prepare(retry).state, 'prepared')
        self.assertEqual(len(self.out.calls), 1)

    def test_pool_rotation_records_actual_account_only_after_evidence(self):
        pool = Profile('pool', frozenset({A, B}), manager='magpie', forwarded=True)
        self.inv.add(Observation('local', pool), external=True)
        self.db.receive('pool-job', 'project', (A, B))
        self.db.evaluate('pool-job')
        self.db.bind('pool-job', 'worker')
        call = replace(self.call, work='pool-job')
        self.db.prepare(call)
        self.inv.add(Observation('local', replace(pool, routes=frozenset({B}))))
        self.db.send(call)
        self.assertEqual(self.out.calls, [('q', 'pool', B)])
        self.assertEqual(self.db.reconcile('q', 'pool-only'), 'pending')
        self.assertIsNone(self.db.records('pool-job', 'worker')[0]['actual'])
        self.assertEqual(self.db.reconcile('q', 'actual', B), 'verified')

    def test_switch_new_device_cannot_reuse_same_name_for_other_account(self):
        from routing import Handoff
        self.inv.add(Observation('cloud', Profile('A', frozenset({B}))))
        with self.assertRaisesRegex(PermissionError, 'route_unapproved'):
            self.db.switch('one', 'worker', 1, 'A', Handoff({}, {}, ()), {}, runner='cloud')
        self.assertFalse(self.out.calls)
