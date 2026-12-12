from runner import Interrupted
from test_control import Case


class Recovery(Case):
    def test_processed_and_delivered(self):
        self.e.deliver('A', 'one', 'login')
        self.e.restart()
        self.assertNotEqual(self.original, self.attempt())
        self.assertFalse(self.e.report('A', self.original, 1, 'late'))
        self.assertTrue(self.e.report('A', self.attempt(), 1, 'read'))
        self.e.deliver('A', 'two', 'login')
        before = self.e.ticket('A')
        self.e.restart()
        after = self.e.ticket('A')
        self.assertEqual((after.inputs, after.session, after.workspace, after.mandate),
                         (before.inputs, before.session, before.workspace, before.mandate))
        self.assertEqual(after.cursor, 1)
        self.assertFalse(self.e.report('A', self.attempt(), 1, 'repeat'))
        self.assertTrue(self.e.report('A', self.attempt(), 2, 'new'))
        self.assertFalse(self.e.report('A', before.attempt['id'], 2, 'late'))
        self.assertEqual(self.e.ticket('A').progress, 'new')

    def test_started_without_receipt(self):
        self.e.request('A', self.original, 'edit', 'write')
        self.r.crash_after_start = True
        with self.assertRaises(Interrupted):
            self.e.start('A', 'edit')
        self.r.unreachable.add(('A', 'edit'))
        self.e.restart()
        self.assertIn('edit', self.e.status('A')['pending'])
        self.assertIsNone(self.e.ticket('A').attempt)
        self.assertFalse(self.e.start('A', 'edit'))
        self.r.unreachable.clear()
        self.r.exit(('A', 'edit'))
        self.e.restart()
        self.assertEqual(len(self.r.starts), 1)
        self.assertFalse(self.e.request('A', self.attempt(), 'duplicate', 'write', operation='edit'))

    def test_recover_following_original_call(self):
        self.launch()
        self.e.restart()
        self.assertNotEqual(self.original, self.attempt())
        self.assertFalse(self.e.request('A', self.attempt(), 'again', operation='full-test'))
        self.e.request('A', self.attempt(), 'edit', 'write')
        self.assertFalse(self.e.start('A', 'edit'))
        self.assertEqual(len(self.r.starts), 1)

    def test_no_automatic_wakeup(self):
        for phase in ('waiting', 'review', 'blocked', 'failed'):
            self.e.seed(phase)
            self.e.release('A')
            self.e.schedule()
            self.e.release(phase, phase=phase)
            self.e.wake(phase, 'ci')
            self.e.restart()
            self.assertEqual(self.e.ticket(phase).phase, phase)
            self.assertIsNone(self.e.ticket(phase).attempt)

    def result(self):
        self.launch()
        self.r.exit(('A', 'full-test'))
        self.e.reconcile('A')
        return self.e.publish('A', self.original)

    def test_crash_after_delivery_unknown_then_observed(self):
        self.assertFalse(self.e.publish('A', self.original))
        effect = self.result()
        self.r.delivery = 'crash'
        with self.assertRaises(Interrupted):
            self.e.flush()
        self.r.hidden.add(effect)
        self.e.restart()
        self.e.flush()
        self.assertEqual(self.e.journal.read().effects[effect]['status'], 'unknown')
        self.r.hidden.clear()
        self.e.flush()
        self.assertEqual(self.e.journal.read().effects[effect]['status'], 'received')
        self.assertEqual(len(self.r.messages), 1)
        self.assertEqual(len(self.r.starts), 1)

    def test_confirmed_absence_retries_only_original_result(self):
        self.result()
        self.r.delivery = 'absent'
        self.e.flush()
        self.assertEqual(self.r.messages, [])
        self.r.delivery = 'ok'
        self.e.restart()
        self.e.flush()
        self.e.publish('A', self.attempt())
        self.e.flush()
        self.assertEqual(len(self.r.messages), 1)
        self.assertEqual(len(self.r.starts), 1)

    def test_old_result_blocked_at_final_boundary(self):
        self.result()
        self.e.flush(before_handoff=lambda: self.e.control('s', 'stop', 'owner'))
        self.e.restart()
        self.e.flush()
        self.assertEqual(self.r.messages, [])

    def test_stop_deadline_survives_reopen(self):
        self.launch()
        self.e.control('s', 'stop', 'owner')
        self.e.tick(3)
        self.e.restart()
        self.e.tick(2)
        self.assertEqual(self.r.force, [('A', 'full-test')])


class Pause(Case):
    def test_saved_context_and_permissions(self):
        self.launch()
        self.e.request('A', self.original, 'model', 'paid')
        self.assertEqual(self.e.control('p', 'pause', 'requester'), 'paused')
        self.e.deliver('A', 'later', 'login')
        self.e.wake('A', 'ci')
        self.e.tick(15)
        self.e.restart()
        self.assertEqual(self.e.status('A')['target'], 'login')
        self.assertIsNone(self.e.ticket('A').attempt)
        self.assertFalse(self.e.start('A', 'model'))
        self.assertFalse(self.r.force)
        self.launch('second', 'B')
        self.assertEqual(self.e.control('a', 'resume', 'requester', pause_id='p1'), 'held')
        self.r.exit(('A', 'full-test'))
        self.e.members.remove('requester')
        self.assertEqual(self.e.control('b', 'resume', 'requester', pause_id='p1'), 'denied')
        self.e.members.add('requester')
        for _ in range(3):
            self.assertEqual(self.e.control('r', 'resume', 'requester', pause_id='p1'), 'resumed')
        self.assertEqual(self.e.schedule(), ['A'])
        self.assertEqual(self.e.schedule(), [])
        self.assertEqual(self.e.ticket('A').cursor, 0)
        self.assertEqual(self.e.ticket('A').session, self.r.starts[0][1]['session'])

    def test_unsafe_write_not_treated_as_quiet(self):
        self.launch('edit', kind='write')
        self.e.control('p', 'pause', 'owner')
        self.e.tick(10)
        self.assertEqual(self.r.normal + self.r.force, [])
        self.assertEqual(self.e.status('A')['pending']['edit'], 'unsafe_to_interrupt')
        self.assertEqual(self.e.control('r', 'resume', 'owner', pause_id='p1'), 'held')
        self.e.control('s', 'stop', 'owner')
        self.assertEqual(self.e.control('late', 'resume', 'owner', pause_id='p1'), 'stale')

    def test_overlay_does_not_clear_block_or_global_pause(self):
        self.e.release('A', phase='blocked')
        self.e.control('p', 'pause', 'owner')
        with self.e.journal.change() as book:
            book.frozen = True
        self.e.control('r', 'resume', 'owner', pause_id='p1')
        self.assertEqual(self.e.status('A')['state'], 'blocked')
        self.assertTrue(self.e.journal.read().frozen)
        self.assertFalse(self.e.schedule())

    def test_granted_and_revoked_per_action(self):
        for source in ('chat', 'panel'):
            self.e.grant('owner', 'viewer', 'A', ['pause'])
            self.assertEqual(self.e.control('pause', 'pause', 'viewer', source=source), 'paused')
            pause = self.e.ticket('A').pause['id']
            self.assertEqual(self.e.control('other', 'pause', 'viewer', source=source, target='B'), 'denied')
            self.assertEqual(self.e.control('no', 'resume', 'viewer', source=source, pause_id=pause), 'denied')
            self.e.grant('owner', 'viewer', 'A', ['resume'])
            self.assertEqual(self.e.control('yes', 'resume', 'viewer', source=source, pause_id=pause), 'resumed')


class Intervention(Case):
    def test_one_ack_per_request_and_no_query_ack(self):
        for _ in range(3):
            self.e.deliver('A', 'd', 'login')
            self.e.flush()
            self.e.status('A')
        self.assertEqual(len(self.r.messages), 1)
        self.assertIn('login', self.r.messages[0]['text'])
        self.assertFalse(self.e.verified('A'))

    def test_transient_retries_are_silent_bounded_and_only_if_unsent(self):
        self.e.fault('A', self.original, 'network', unsent=True)
        self.e.fault('B', self.attempt('B'), 'model', unsent=False)
        for _ in range(20):
            self.e.tick(1)
            self.e.flush()
        self.assertEqual(self.r.retries, [('A', 1), ('A', 3), ('A', 7)])
        self.assertFalse(self.r.messages)
        self.assertEqual(self.e.status('A')['state'], 'failed')
        self.assertEqual(self.e.status('B')['state'], 'blocked')

    def test_preparation_failure_and_human_retry(self):
        self.e.fault('A', self.original, 'prepare', unsent=True, output='fixture not ready')
        self.e.wake('A', 'ci')
        self.e.deliver('A', 'auto', 'login', actor='bot')
        self.e.restart()
        self.e.tick(20)
        self.assertFalse(self.e.schedule())
        self.assertFalse(self.r.retries + self.r.messages)
        self.assertIn('fixture not ready', self.e.status('A')['reason'])
        self.assertFalse(self.e.retry('A', 'viewer'))
        self.assertTrue(self.e.retry('A', 'owner'))
        self.assertEqual(self.e.schedule(), ['A'])

    def test_retry_cannot_cross_pause_or_stop(self):
        for name, kind in zip('AB', ['pause', 'stop']):
            self.e.fault(name, self.attempt(name), 'model', unsent=True)
            self.e.control(name, kind, 'owner', target=name)
        self.e.tick(20)
        self.assertFalse(self.r.retries)
        self.assertFalse(self.e.retry('B', 'owner'))

    def test_unanswered_scope_question_survives_lost_receipt(self):
        self.e.control('a', 'ambiguous_stop', 'requester')
        self.r.delivery = 'lost'
        self.e.flush()
        self.e.deliver('A', 'note', 'login')
        self.e.restart()
        self.assertEqual(self.e.status('A')['state'], 'paused')
        self.assertEqual(len(self.r.messages), 1)
        self.e.control('s', 'stop', 'owner')
        self.assertEqual(self.e.control('r', 'answer_resume', 'owner', pause_id='p1', question_id='q1'), 'stale')

    def test_question_invalidated_before_send(self):
        self.e.control('a', 'ambiguous_stop', 'requester')
        self.e.flush(before_handoff=lambda: self.e.control('s', 'stop', 'owner'))
        self.assertFalse(self.r.messages)


class Policy(Case):
    def test_serial_and_old_stop_and_accept_are_unavailable(self):
        accept = self.e.assess('new', 'thread', 'C')
        waiting = self.e.assess('next', 'thread', 'D')
        stop = self.e.assess('stop', 'other', 'A', intent='stop')
        self.assertEqual(self.e.decide(waiting, True), 'queued')
        self.e.change_policy(strength=3)
        for stale in (accept, stop):
            self.assertEqual(self.e.decide(stale, True), 'unavailable')
        self.assertNotIn('C', self.e.journal.read().tickets)
        self.assertEqual(self.e.status('A')['state'], 'active')
        new = self.e.assess('new', 'thread', 'C')
        self.assertEqual(self.e.assess('new', 'thread', 'C'), new)
        self.assertEqual(len(self.e.journal.read().evaluations), 6)
        self.assertEqual(self.e.decide(new, True), 'accepted')
        self.assertEqual(self.e.decide(new, True), 'accepted')
        self.assertEqual(self.e.decide(self.e.assess('next', 'thread', 'D'), False), 'rejected')
        self.assertEqual(self.e.ticket('C').mandate['policy'], 2)

    def test_only_affected_notified_no_scope_expansion(self):
        self.e.seed('inferred', basis='rule')
        before = self.e.ticket('inferred').mandate
        self.e.change_policy(rule=False)
        self.e.flush()
        self.assertEqual([m['ticket'] for m in self.r.messages], ['inferred'])
        self.assertEqual(self.e.ticket('inferred').mandate, before)
        self.assertEqual(self.e.ticket('A').mandate['policy'], 1)
        self.e.request('A', self.original, 'old', 'paid')
        self.r.denied.add(('A', 'paid'))
        self.assertFalse(self.e.start('A', 'old'))
        self.assertFalse(self.r.starts)

    def test_mixed_message_independent_decisions(self):
        for name, new, accept in [('A', 'C', True), ('B', 'D', False)]:
            for _ in range(3):
                event = 'replace-' + name
                self.e.control(event, 'stop', 'owner', target=name)
                self.e.decide(self.e.assess(event, name, new), accept)
            self.assertEqual(self.e.status(name)['state'], 'stopped')
            self.assertFalse(self.e.follow(name, event, 'owner'))
            self.assertFalse(self.e.reopen_review(name))
        self.assertEqual(sorted(self.e.journal.read().tickets), ['A', 'B', 'C'])
        evaluations = list(self.e.journal.read().evaluations.values())
        self.assertCountEqual([row['intent'] for row in evaluations], ['stop', 'stop', 'accept', 'accept'])
        self.assertCountEqual([row['status'] for row in evaluations], ['stopped', 'stopped', 'accepted', 'rejected'])

    def test_normal_closure_and_different_followup_actor(self):
        self.e.release('A', phase='closed')
        self.assertTrue(self.e.reopen_review('A'))
        self.assertFalse(self.e.schedule())
        self.assertTrue(self.e.follow('A', 'next', 'delegate'))
        self.assertFalse(self.e.follow('A', 'next', 'delegate'))
        self.assertEqual(self.e.schedule(), ['A'])
        self.assertEqual(self.e.ticket('A').mandate['requester'], 'requester')
        self.assertEqual(len(self.e.ticket('A').inputs), 1)

    def test_revalidate_original_basis_not_just_follower(self):
        for param, value in [('listening', False), ('qualified', False), ('allowlisted', False),
                             ('strength', 1), ('auto', False), ('rule', False)]:
            with self.subTest(param=param), type(self.e)() as e:
                e.seed('C', basis='rule')
                e.schedule()
                e.release('C', phase='closed')
                e.change_policy(**{param: value})
                for _ in range(2):
                    self.assertFalse(e.follow('C', 'question', 'owner'))
                self.assertEqual(e.status('C')['mandate'], 'revoked')
                self.assertFalse(e.schedule())
                self.assertEqual(len(e.journal.read().evaluations), int(param != 'listening'))

    def test_unmonitored_or_claimed_input_not_requeued(self):
        self.e.release('A', phase='closed')
        self.e.members.remove('requester')
        self.assertFalse(self.e.follow('A', 'claimed', 'owner', claimed=True))
        self.assertFalse(self.e.journal.read().evaluations)

    def test_decided_events_do_not_reenter_after_policy_change(self):
        ref = self.e.assess('old', 'thread', 'C')
        self.assertEqual(self.e.decide(ref, True), 'accepted')
        self.e.change_policy(auto=False)
        self.assertEqual(self.e.assess('old', 'thread', 'C'), ref)
        self.assertEqual(len(self.e.journal.read().evaluations), 1)


class FinalBoundaries(Case):
    def test_explicit_report_can_clear_block_but_not_after_restart(self):
        other = self.attempt('B')
        self.e.release('A', phase='blocked')
        self.e.release('B', phase='blocked')
        self.assertTrue(self.e.cleared('A', self.original))
        self.assertEqual(self.e.schedule(), ['A'])
        self.e.restart()
        self.assertFalse(self.e.cleared('B', other))
        self.assertEqual(self.e.status('B')['state'], 'blocked')

    def test_definitive_failure_is_not_an_automatic_status_notification(self):
        self.e.fault('A', self.original, 'prepare', unsent=True, output='fixture not ready')
        self.e.flush()
        self.assertFalse(self.r.messages)
        for _ in range(2):
            self.e.final_failure('A')
            self.e.flush()
        self.assertEqual(len(self.r.messages), 1)
        self.assertIn('未交付', self.r.messages[0]['text'])
        self.assertIn('prepare', self.r.messages[0]['text'])
        self.assertNotIn('fixture not ready', self.r.messages[0]['text'])
        self.assertTrue(self.e.deliver('A', 'new', 'login'))
        self.assertEqual(self.e.schedule(), ['A'])

    def test_denial_applies_to_running_and_resuming(self):
        self.e.request('A', self.original, 'model', 'paid')
        self.r.denied.add(('A', 'work'))
        self.assertFalse(self.e.start('A', 'model'))
        self.e.control('p', 'pause', 'owner')
        self.assertEqual(self.e.control('go', 'resume', 'owner', pause_id='p1'), 'held')
        self.assertFalse(self.r.starts)

    def test_paused_result_and_queued_write_stay_private(self):
        self.launch()
        self.r.exit(('A', 'full-test'))
        self.e.reconcile('A')
        self.assertTrue(self.e.publish('A', self.original))
        self.e.request('A', self.original, 'edit', 'write')
        self.e.control('p', 'pause', 'owner')
        self.e.restart()
        self.assertFalse(self.e.start('A', 'edit'))
        self.assertFalse(self.r.messages)
        self.assertEqual(len(self.r.starts), 1)

    def test_repeated_delivery_absence_has_bounded_compensation(self):
        self.e.deliver('A', 'new', 'login')
        self.r.delivery = 'absent'
        for _ in range(5):
            self.e.flush()
        self.assertEqual(len(self.r.send_attempts), 2)
        self.assertEqual(len(set(self.r.send_attempts)), 1)
        self.assertFalse(self.r.messages)

    def test_preserve_order_on_chat_stop_when_evaluation_already_busy(self):
        first = self.e.assess('new', 'A', 'C')
        self.assertEqual(self.e.control('s', 'stop', 'owner'), 'queued')
        self.assertEqual(self.e.status('A')['state'], 'active')
        self.e.change_policy(auto=False)
        self.assertEqual(self.e.decide(first, True), 'unavailable')
        self.e.decide(self.e.assess('new', 'A', 'C'), False)
        current = self.e.assess('s', 'A', 'A', intent='stop')
        self.assertEqual(self.e.decide(current, True), 'stopped')
        self.assertEqual(self.e.status('A')['state'], 'stopped')
        self.assertEqual(self.e.control('s', 'stop', 'owner'), 'stopped')

    def test_chat_gate_and_explicit_stop_remain_distinct(self):
        self.e.change_policy(listening=False)
        self.assertEqual(self.e.control('s', 'stop', 'owner'), 'denied')
        self.assertEqual(self.e.control('s', 'stop', 'owner', source='panel'), 'stopped')

    def test_requester_permission_is_scoped_to_the_original_ticket(self):
        self.e.seed('extra', requester='delegate')
        self.assertEqual(self.e.control('wrong', 'pause', 'requester', target='extra'), 'denied')
        self.assertEqual(self.e.control('right', 'pause', 'delegate', target='extra'), 'paused')

    def test_restarted_queued_call_is_not_an_eternal_pending_write(self):
        self.e.request('A', self.original, 'write', 'write')
        self.e.restart()
        self.assertFalse(self.e.start('A', 'write'))
        self.assertNotIn('write', self.e.status('A')['pending'])
        self.assertEqual(self.r.starts, [])

    def test_mode_switch_and_late_exit_cannot_verify_old_input(self):
        self.launch()
        self.e.control('p', 'pause', 'owner')
        self.r.exit(('A', 'full-test'))
        self.e.reconcile('A')
        self.assertEqual(self.e.ticket('A').calls['full-test']['result'], 'passed')
        self.assertFalse(self.e.verified('A'))

    def test_usage_can_arrive_after_exit_without_reopening_work(self):
        self.launch('model', kind='paid')
        self.e.control('s', 'stop', 'owner')
        self.r.exit(('A', 'model'), 'completed')
        self.e.reconcile('A')
        self.r.jobs['A', 'model']['usage'] = 7
        self.e.reconcile('A')
        self.assertEqual(self.e.ticket('A').calls['model']['usage'], 7)
        self.assertEqual(len(self.r.starts), 1)
        self.assertEqual(self.e.status('A')['state'], 'stopped')

    def test_queued_stop_revoked_during_evaluation(self):
        prior = self.e.assess('prior', 'A', 'C')
        self.e.grant('owner', 'viewer', 'A', ['stop'])
        self.assertEqual(self.e.control('stop', 'stop', 'viewer'), 'queued')
        self.e.grant('owner', 'viewer', 'A', [])
        self.e.decide(prior, False)
        ref = self.e.assess('stop', 'A', 'A', intent='stop', actor='viewer')
        self.assertEqual(self.e.decide(ref, True), 'rejected')
        self.assertEqual(self.e.control('stop', 'stop', 'viewer'), 'rejected')
        self.assertEqual(self.e.status('A')['mandate'], 'valid')

    def test_retry_rechecks_work_permission_at_dispatch(self):
        self.e.fault('A', self.original, 'network', unsent=True)
        self.r.denied.add(('A', 'work'))
        self.e.tick(2)
        self.assertFalse(self.r.retries)

    def test_retry_success_ends_backoff(self):
        self.r.retry_succeeds.add('A')
        self.e.fault('A', self.original, 'model', unsent=True)
        self.e.tick(1)
        self.e.tick(8)
        self.assertEqual(self.r.retries, [('A', 1)])
        self.assertEqual(self.e.status('A')['state'], 'active')
