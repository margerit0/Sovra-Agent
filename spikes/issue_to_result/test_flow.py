"""F01 acceptance checks. No external channels, clients or credentials."""

import unittest
from dataclasses import replace
from pathlib import Path
from tempfile import TemporaryDirectory

from demo import BASE, ISSUE, apply_patch, correct, make_patch, verify
from flow import Engine, Mailbox


class FlowTests(unittest.TestCase):
    def setUp(self):
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.path = Path(temp.name) / 'ledger.db'
        self.engine = Engine(self.path)
        self.addCleanup(lambda: self.engine.close())
        self.mail = Mailbox()

    def reopen(self):
        self.engine.close()
        self.engine = Engine(self.path)

    def start(self):
        ticket = self.engine.accept(ISSUE)
        return self.engine.claim(ticket, BASE)

    def finish(self):
        work = self.start()
        patch = make_patch()
        self.engine.report(work, patch, verify(work, patch))
        return work

    def test_denials_are_audited_and_never_dispatched(self):
        for field, value in [('source', 'unknown'), ('sender', 'stranger'),
                             ('sender', 'sovra'), ('repo', 'elsewhere'),
                             ('scope', 'other.json'), ('kind', 'comment'),
                             ('request', 'also publish a PR')]:
            with self.subTest(field=field, value=value):
                event = replace(ISSUE, event_id=f'{field}:{value}', **{field: value})
                self.assertIsNone(self.engine.accept(event))
                self.assertTrue(self.engine.decision(event).startswith('deny:'))
        self.engine.enabled = False
        self.assertIsNone(self.engine.accept(ISSUE))
        self.assertEqual(self.engine.decision(ISSUE), 'deny:disabled')
        self.engine.deliver(self.mail)
        self.assertEqual(self.mail.messages, [])

    def test_replay_does_not_dispatch_twice_even_after_reopen(self):
        ticket = self.engine.accept(ISSUE)
        self.assertIsNotNone(self.engine.claim(ticket, BASE))
        self.reopen()
        for _ in range(2):
            self.assertEqual(self.engine.accept(ISSUE), ticket)
            self.assertIsNone(self.engine.claim(ticket, BASE))
        self.engine.deliver(self.mail)
        self.assertEqual(len(self.mail.messages), 1)

    def test_conflict_does_not_replace_original(self):
        ticket = self.engine.accept(ISSUE)
        edited = replace(ISSUE, request='change the target')
        self.assertIsNone(self.engine.accept(edited))
        self.assertEqual(self.engine.decision(edited), 'deny:conflict')
        self.assertEqual(self.engine.accept(ISSUE), ticket)
        self.assertEqual(self.engine.decision(ISSUE), 'accept')

    def test_equal_text_in_distinct_issues_is_not_a_replay(self):
        first = self.engine.accept(ISSUE)
        second = self.engine.accept(replace(ISSUE, event_id='other', issue=43))
        self.assertNotEqual(first, second)
        self.engine.deliver(self.mail)
        self.assertEqual([x.target for x in self.mail.messages], ['owner/demo#42', 'owner/demo#43'])

    def test_confirmation_then_independently_reproducible_patch(self):
        work = self.finish()
        self.engine.deliver(self.mail)
        ack, result = self.mail.messages
        self.assertEqual([ack.purpose, result.purpose], ['ack', 'result'])
        self.assertEqual(ack.target, result.target)
        self.assertIn('labels.json', ack.body)
        self.assertFalse(correct(BASE))
        self.assertTrue(correct(apply_patch(result.body.split('```diff\n')[1].split('```')[0])))
        self.assertIn('验证通过', result.body)
        self.assertEqual(self.engine.state(work.ticket), 'ready')

    def test_missing_failed_or_mismatched_evidence_is_not_success(self):
        work = self.start()
        patch = make_patch()
        proof = verify(work, patch)
        for evidence in [None, replace(proof, passed=False), replace(proof, base='stale'),
                         replace(proof, patch='other'), replace(proof, passed='true')]:
            self.engine.report(work, patch, evidence)
            self.assertNotEqual(self.engine.state(work.ticket), 'ready')
        self.engine.deliver(self.mail)
        self.assertEqual([m.purpose for m in self.mail.messages], ['ack'])
        self.engine.report(work, patch, proof)
        self.assertEqual(self.engine.state(work.ticket), 'ready')

    def test_old_attempt_and_stopped_work_cannot_publish(self):
        work = self.start()
        patch = make_patch()
        proof = verify(work, patch)
        self.engine.report(replace(work, attempt='old'), patch, proof)
        self.assertEqual(self.engine.state(work.ticket), 'running')
        self.engine.stop(work.ticket)
        self.engine.report(work, patch, proof)
        self.assertEqual(self.engine.state(work.ticket), 'stopped')
        self.assertIsNone(self.engine.claim(work.ticket, BASE))
        self.engine.deliver(self.mail)
        self.assertEqual(self.mail.messages, [])

    def test_identical_patch_for_another_ticket_is_not_proof(self):
        work = self.start()
        other = self.engine.accept(replace(ISSUE, event_id='other', issue=43))
        other_work = self.engine.claim(other, BASE)
        patch = make_patch()
        self.engine.report(other_work, patch, verify(work, patch))
        self.assertEqual(self.engine.state(other), 'running')

    def test_unknown_confirmation_is_not_sent_after_stop(self):
        work = self.start()
        self.mail.readable = False
        self.engine.deliver(self.mail)
        self.engine.stop(work.ticket)
        self.reopen()
        self.mail.readable = True
        self.engine.deliver(self.mail)
        self.assertEqual(self.engine.pending(), 0)
        self.assertEqual(self.mail.messages, [])

    def test_terminal_failure_is_not_a_success_and_cannot_be_overwritten(self):
        work = self.start()
        patch = make_patch()
        proof = verify(work, patch)
        self.engine.report(work, patch, replace(proof, passed=False), terminal=True)
        self.engine.report(work, patch, proof)
        self.engine.deliver(self.mail)
        self.assertEqual(self.engine.state(work.ticket), 'failed')
        self.assertIn('未交付', self.mail.messages[-1].body)
        self.assertNotIn('```diff', self.mail.messages[-1].body)

    def test_reopen_before_sending_does_not_rerun_work(self):
        work = self.finish()
        self.reopen()
        self.assertIsNone(self.engine.claim(work.ticket, BASE))
        self.engine.deliver(self.mail)
        self.engine.deliver(self.mail)
        self.assertEqual([m.purpose for m in self.mail.messages], ['ack', 'result'])

    def test_lost_receipt_is_reconciled_without_resend(self):
        self.finish()
        self.mail.lose_receipt_for = 'result'
        self.engine.deliver(self.mail)
        self.assertEqual(len(self.mail.messages), 2)
        self.assertEqual(self.engine.pending(), 1)
        self.reopen()
        self.mail.readable = False
        self.engine.deliver(self.mail)
        self.assertEqual(self.engine.pending(), 1)
        self.mail.readable = True
        self.engine.deliver(self.mail)
        self.assertEqual(self.engine.pending(), 0)
        self.assertEqual(len(self.mail.messages), 2)

    def test_unknown_ack_blocks_result_until_confirmed_absent(self):
        self.finish()
        self.mail.readable = False
        self.engine.deliver(self.mail)
        self.assertEqual(self.mail.messages, [])
        self.assertEqual(self.engine.pending(), 2)
        self.mail.readable = True
        self.engine.deliver(self.mail)
        self.assertEqual([m.purpose for m in self.mail.messages], ['ack', 'result'])


if __name__ == '__main__':
    unittest.main()
