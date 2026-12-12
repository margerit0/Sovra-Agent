import tempfile
import unittest
from dataclasses import replace
from pathlib import Path

from ledger import Call, Ledger
from routing import Inventory, Observation, Outlet, Profile, Route

A = Route('provider', 'account-a')
B = Route('other', 'account-b')


class LedgerCase(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path = Path(tmp.name) / 'lab.db'
        self.inv = Inventory()
        self.inv.add(Observation('local', Profile('A', frozenset({A}))), native=True)
        self.out = Outlet()
        self.now = 100
        self.db = Ledger(self.path, self.inv, self.out, clock=lambda: self.now)
        self.addCleanup(self.db.close)

    def start(self, work='job', role='worker', project='demo', task=None, allowed=(A,)):
        self.db.receive(work, project, allowed)
        self.assertTrue(self.db.evaluate(work))
        self.db.bind(work, role, task=task)
        return Call(work, role, 'test', 'req-' + work)


class EvidenceTests(LedgerCase):
    def test_delayed_usage_replay_and_conflict(self):
        call = self.start()
        self.assertEqual(self.db.prepare(call).state, 'prepared')
        self.assertFalse(self.out.calls)
        self.assertEqual(self.db.send(call).state, 'sent')
        self.assertEqual(self.db.records('job', 'worker')[0]['usage'], 'pending')
        self.assertEqual(self.db.prepare(replace(call, request='new-id')).state, 'sent')
        self.assertEqual(self.db.prepare(replace(call, content='changed')).reason, 'id_conflict')
        self.assertEqual(self.db.send(call).state, 'sent')
        self.assertEqual(len(self.out.calls), 1)
        self.assertEqual(self.db.reconcile(call.request, 'e1'), 'pending')
        for _ in range(2):
            self.assertEqual(self.db.reconcile(call.request, 'e2', A), 'verified')
        self.assertEqual(self.db.records('job', 'worker')[0]['actual'], A)
        self.assertEqual(self.db.records('job', 'router'), [])
        self.assertEqual(len(self.out.calls), 1)

    def test_contradiction_after_verified_freezes_path(self):
        call = self.start()
        self.db.prepare(call)
        self.db.send(call)
        self.db.reconcile(call.request, 'e1', A)
        self.assertEqual(self.db.reconcile(call.request, 'e2', B), 'mismatch')
        self.assertEqual(self.db.reconcile(call.request, 'e3', A), 'mismatch')
        self.assertEqual(self.db.prepare(self.start('other')).reason, 'evidence_mismatch')
        self.assertEqual(len(self.out.calls), 1)
        self.assertEqual(self.db.records('job', 'worker')[0]['usage'], 'mismatch')

    def test_one_evidence_cannot_be_used_for_two_requests(self):
        for work in ('first', 'second'):
            call = self.start(work)
            self.db.prepare(call)
            self.db.send(call)
        self.db.reconcile('req-first', 'same', A)
        with self.assertRaises(ValueError):
            self.db.reconcile('req-second', 'same', A)
        self.assertEqual(self.db.records('second', 'worker')[0]['usage'], 'pending')


PAID = Route('vendor', 'acct-p', 'metered')


class BudgetTests(LedgerCase):
    def setUp(self):
        super().setUp()
        self.inv.add(Observation('local', Profile('P', frozenset({PAID})), auth_class='api_key'))
        self.call = self.paid('first')

    def paid(self, work, **kwargs):
        return self.start(work, task='P', allowed=(PAID,), **kwargs)

    def authorize(self):
        self.db.grant('g', 'P', PAID, 'worker', 'demo')

    def test_contract_vectors(self):
        import json
        from ledger import decide_budget
        path = Path(__file__).resolve().parents[2] / 'specs/002-provider-subscription/contracts/budget-cases.json'
        for row in json.loads(path.read_text(encoding='utf-8')):
            with self.subTest(case=row.pop('id')):
                expected = row.pop('expected')
                self.assertEqual(list(decide_budget(**row)), expected)

    def test_grant_scope_reuse_and_revoke_at_send(self):
        self.assertEqual(self.db.prepare(self.call).reason, 'grant_denied')
        self.authorize()
        for call in (self.call, self.paid('second')):
            self.assertEqual(self.db.prepare(call).state, 'prepared')
            self.db.send(call)
        for call in (self.paid('other-role', role='router'), self.paid('other-project', project='other')):
            self.assertEqual(self.db.prepare(call).reason, 'grant_denied')
        self.db.budget('P', 300)
        queued = self.paid('queued')
        self.assertEqual(self.db.prepare(queued, upper=200).reserved, 0)  # 旧费用未知
        self.db.reconcile(self.call.request, 'first-charge', PAID, amount=40)
        self.db.reconcile('req-second', 'second-charge', PAID, amount=30)
        self.assertEqual(self.db.prepare(queued, upper=200).reserved, 200)
        self.db.revoke('g')
        self.assertEqual(self.db.send(queued).reason, 'grant_denied')
        self.assertEqual(self.db.totals('P'), (70, 0))
        self.assertEqual(len(self.out.calls), 2)

    def test_strict_advisory_and_off_are_independent(self):
        self.authorize()
        self.db.budget('P', 100)
        self.assertEqual(self.db.prepare(self.call, estimate=10).reason, 'bound_unknown')
        self.db.budget('P', 100, 'advisory')
        self.assertEqual(self.db.prepare(self.call, estimate=150).reason, 'advisory_threshold')
        self.db.send(self.call)
        self.assertEqual(self.db.prepare(self.paid('unknown')).reason, 'advisory_unknown')
        self.db.revoke('g')
        for mode, limit in [('advisory', 100), (None, None), ('strict', 100)]:
            self.db.budget('P', limit, mode)
            self.assertEqual(self.db.prepare(self.paid(str(mode))).reason, 'grant_denied')
        self.assertEqual(len(self.out.calls), 1)

    def test_concurrent_holds_once_25_rounds(self):
        from concurrent.futures import ThreadPoolExecutor
        from threading import Barrier
        self.authorize()
        self.db.budget('P', 300)
        with ThreadPoolExecutor(2) as pool:
            for i in range(25):
                self.now = i * 86400 + 100
                calls = [self.paid(f'{i}-{j}') for j in (1, 2)]
                barrier = Barrier(2)
                def compete(call):
                    other = Ledger(self.path, self.inv, self.out, clock=lambda: self.now)
                    try:
                        barrier.wait(timeout=5)
                        return other.prepare(call, upper=200).state
                    finally:
                        other.close()
                states = list(pool.map(compete, calls))
                self.assertEqual(sorted(states), ['paused', 'prepared'])
                winner = calls[states.index('prepared')]
                self.assertEqual(self.db.prepare(winner, upper=200).state, 'prepared')
                reopened = Ledger(self.path, self.inv, self.out, clock=lambda: self.now)
                try:
                    third = self.paid(f'{i}-3')
                    self.assertEqual(reopened.prepare(third, upper=200).reason, 'budget_exhausted')
                    self.assertEqual(reopened.totals('P'), (0, 200))
                finally:
                    reopened.close()
        self.assertFalse(self.out.calls)

    def test_late_charge_keeps_original_window_and_is_idempotent(self):
        self.authorize()
        self.db.budget('P', 300)
        self.db.prepare(self.call, upper=200)
        self.db.send(self.call)
        self.now += 86400
        for _ in range(2):
            self.db.reconcile(self.call.request, 'late', PAID, amount=80)
        self.assertEqual(self.db.totals('P'), (0, 0))
        self.assertEqual(self.db.totals('P', 0), (80, 0))
        with self.assertRaises(ValueError):
            self.db.reconcile(self.call.request, 'late', PAID, amount=90)

    def test_changed_budget_or_day_invalidates_queued_request(self):
        self.authorize()
        self.db.budget('P', 300)
        self.db.prepare(self.call, upper=180)
        self.db.budget('P', 100)
        self.assertEqual(self.db.send(self.call).reason, 'stale_revision')
        self.assertEqual(self.db.totals('P'), (0, 0))
        self.db.prepare(self.call, upper=90)
        self.now += 86400
        self.assertEqual(self.db.send(self.call).reason, 'stale_revision')
        self.assertEqual(self.db.totals('P', 0), (0, 0))
        self.assertFalse(self.out.calls)

    def test_child_dies_after_delivery_intent(self):
        import subprocess
        import sys
        self.authorize()
        self.db.budget('P', 300)
        self.db.prepare(self.call, upper=200)
        child = '''
import os, sys
from ledger import Call, Ledger
from routing import Inventory, Observation, Outlet, Profile, Route
class Crash(Outlet):
    def deliver(self, request, binding, routes):
        with open(sys.argv[2], 'a') as f: f.write(request)
        os._exit(47)
inv=Inventory()
inv.add(Observation('local', Profile('P', frozenset({Route('vendor','acct-p','metered')})),auth_class='api_key'))
Ledger(sys.argv[1],inv,Crash(),clock=lambda:100).send(Call('first','worker','test','req-first'))
'''
        receipt = self.path.with_suffix('.receipt')
        result = subprocess.run([sys.executable, '-B', '-c', child, self.path, receipt],
                                cwd=Path(__file__).parent, timeout=15)
        self.assertEqual(result.returncode, 47)
        self.assertEqual(receipt.read_text(), self.call.request)
        self.assertEqual(self.db.send(self.call).state, 'unknown')
        self.assertEqual(self.db.totals('P'), (0, 200))
        self.assertEqual(self.db.prepare(self.paid('other'), upper=200).reason, 'budget_exhausted')
        self.assertFalse(self.out.calls)
        self.db.reconcile(self.call.request, 'proof', PAID, amount=50)
        self.assertEqual(self.db.totals('P'), (50, 0))

    def test_external_cap_must_cover_all_routes_and_remain_valid(self):
        from ledger import CapProof
        self.authorize()
        self.db.budget('P', 300)
        cap = CapProof('P', 0, frozenset({PAID}), 300, True)
        for invalid in [replace(cap, day=86400), replace(cap, routes=frozenset({A})),
                        replace(cap, enforced=False), replace(cap, limit=500)]:
            self.inv.caps['P'] = invalid
            self.assertEqual(self.db.prepare(self.call).reason, 'bound_unknown')
        self.inv.caps['P'] = cap
        self.assertEqual(self.db.prepare(self.call).reserved, 300)
        self.inv.caps.clear()
        self.assertEqual(self.db.send(self.call).reason, 'bound_unknown')
        self.assertEqual(self.db.totals('P'), (0, 0))
        self.assertFalse(self.out.calls)

    def test_two_profiles_different_modes_and_post_bill_alert(self):
        self.authorize()
        self.db.budget('P', 100)
        self.inv.add(Observation('local', Profile('Q', frozenset({PAID})), auth_class='api_key'))
        self.db.grant('g2', 'Q', PAID, 'worker', 'demo')
        self.db.budget('Q', 10, 'advisory')
        other = self.start('other', task='Q', allowed=(PAID,))
        self.assertIsNone(self.db.prepare(other, estimate=5).reason)
        self.db.send(other)
        self.db.reconcile(other.request, 'cost', PAID, amount=15)
        record = self.db.records('other', 'worker')[0]
        self.assertEqual(record['cost']['warning'], 'advisory_threshold')
        self.assertEqual(self.db.prepare(self.call).reason, 'bound_unknown')
        self.assertEqual(self.db.totals('P'), (0, 0))
        self.assertEqual(self.db.totals('Q'), (15, 0))

    def test_overrun_never_truncates_charge_or_allows_next_send(self):
        self.authorize()
        self.db.budget('P', 300)
        self.db.prepare(self.call, upper=70)
        self.db.send(self.call)
        self.assertEqual(self.db.reconcile(self.call.request, 'bill', PAID, amount=80), 'mismatch')
        self.assertEqual(self.db.totals('P'), (80, 0))
        self.assertEqual(self.db.prepare(self.paid('second'), upper=10).reason, 'evidence_mismatch')

    def test_prepared_only_stop_releases_immediately_no_revival(self):
        self.authorize()
        self.db.budget('P', 300)
        self.db.prepare(self.call, upper=250)
        self.db.stop('first')
        self.assertEqual(self.db.totals('P'), (0, 0))
        self.assertEqual(self.db.send(self.call).reason, 'work_denied')
        self.assertEqual(self.db.prepare(self.call, upper=10).reason, 'work_denied')
        self.assertFalse(self.out.calls)

    def test_unknown_receipt_prevents_switch_and_resend(self):
        from routing import Handoff
        self.authorize()
        self.db.budget('P', 300)
        self.db.prepare(self.call, upper=200)
        def lost(*args):
            raise TimeoutError('no receipt')
        self.out.deliver = lost
        with self.assertRaises(TimeoutError):
            self.db.send(self.call)
        with self.assertRaisesRegex(ValueError, 'outcome_unknown'):
            self.db.switch('first', 'worker', 1, 'P', Handoff({}, {}, ()), {})
        self.assertEqual(self.db.send(self.call).state, 'unknown')
        self.assertEqual(self.db.totals('P'), (0, 200))

    def test_invalid_budget_values_and_non_owner(self):
        for bad in (-1, 0.1, True):
            with self.assertRaises(ValueError):
                self.db.budget('P', bad)
        with self.assertRaises(ValueError):
            self.db.budget('P', 300, currency='EUR')
        with self.assertRaises(PermissionError):
            self.db.budget('P', None, actor='worker')
        with self.assertRaises(PermissionError):
            self.db.grant('g', 'P', PAID, 'worker', 'demo', actor='worker')

    def test_paid_identity_replacement_cannot_reuse_grant(self):
        self.authorize()
        changed = PAID._replace(account='different')
        self.inv.add(Observation('local', Profile('P', frozenset({changed})), auth_class='api_key'))
        next_call = self.start('next', task='P', allowed=(changed,))
        self.assertEqual(self.db.prepare(next_call).reason, 'grant_denied')
        self.assertEqual(self.db.prepare(self.call).reason, 'route_unapproved')
        self.assertFalse(self.out.calls)
