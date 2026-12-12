from test_control import Case


class WorkspaceReview(Case):
    def setUp(self):
        super().setUp()
        self.ws = self.e.workspace('A')

    def pause(self):
        self.e.control('pause', 'pause', 'requester')

    def resume(self):
        return self.e.control('resume', 'resume', 'requester', pause_id='p1')

    def test_same_file_distinct_edit_preserves_exact_bytes_and_isolation(self):
        self.pause()
        self.ws.auth.write_bytes(b'mode=legacy\r\nlog=verbose\r\n')
        self.e.restart()
        self.assertEqual(self.resume(), 'resumed')
        self.e.schedule()
        self.launch('edit', kind='write')
        self.assertEqual(self.ws.auth.read_bytes(), b'mode=verify\r\nlog=verbose\r\n')
        self.assertIn(b'mode=legacy', self.e.workspace('B').auth.read_bytes())
        self.assertFalse(self.e.journal.read().questions)

    def test_same_field_conflict(self):
        self.pause()
        self.ws.auth.write_bytes(b'mode=manual\nlog=brief\n')
        self.assertEqual(self.resume(), 'held')
        self.assertEqual(self.e.ticket('A').reviews[-1]['impact'], 'conflict')
        self.e.flush()
        self.assertEqual(len(self.r.messages), 1)
        self.assertIn(b'manual', self.ws.auth.read_bytes())
        self.assertFalse(self.r.starts)

    def test_cross_file_conflict(self):
        self.pause()
        self.ws.policy.write_bytes(b'allow=legacy\n')
        self.assertEqual(self.resume(), 'held')
        self.assertEqual(self.e.ticket('A').reviews[-1]['impact'], 'conflict')

    def test_unknown_dependency(self):
        self.pause()
        self.ws.policy.write_bytes(b'include=unknown\n')
        self.assertEqual(self.resume(), 'held')
        self.assertEqual(self.e.ticket('A').reviews[-1]['impact'], 'unknown')
        self.e.flush()
        self.assertEqual(len(self.r.messages), 1)
        self.assertFalse(self.r.starts)

    def test_changed_after_review(self):
        self.pause()
        self.resume()
        self.e.schedule()
        self.e.request('A', self.attempt(), 'edit', 'write')
        self.assertFalse(self.e.start('A', 'edit', before_handoff=lambda: self.ws.auth.write_bytes(b'manual')))
        self.assertEqual(self.ws.auth.read_bytes(), b'manual')
        self.assertFalse(self.r.starts)

    def test_validation_bound_to_snapshot(self):
        self.launch()
        self.r.exit(('A', 'full-test'))
        self.e.reconcile('A')
        self.assertTrue(self.e.verified('A'))
        self.pause()
        self.ws.auth.write_bytes(b'mode=verify\nlog=brief\n')
        self.assertFalse(self.e.verified('A'))
        self.assertEqual(self.resume(), 'resumed')
        self.e.schedule()
        self.launch('current', operation='full-test')
        self.r.exit(('A', 'current'))
        self.e.reconcile('A')
        self.assertTrue(self.e.verified('A'))

    def test_conflict_or_unknown_asks_once_without_write(self):
        self.pause()
        self.ws.policy.write_bytes(b'allow=legacy\n')
        self.resume()
        self.e.control('retry', 'resume', 'requester', pause_id='p1')
        self.e.restart()
        self.assertEqual(len(self.r.messages), 1)
        self.assertEqual(self.r.messages[0]['text'].count('？'), 1)
        self.assertFalse(self.r.starts)
