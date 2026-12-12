"""A deterministic two-ticket tour. Only the disposable example files are modified."""

from control import Engine, GRACE


def launch(engine, ticket, call, kind='test'):
    attempt = engine.ticket(ticket).attempt['id']
    if not engine.request(ticket, attempt, call, kind) or not engine.start(ticket, call):
        raise RuntimeError(f'未能启动样例 {ticket}/{call}')


def main():
    with Engine(slots=2) as engine:
        receiver = engine.runner
        for name in ('A', 'B'):
            engine.seed(name)
        engine.schedule()
        launch(engine, 'A', 'full-test')
        launch(engine, 'B', 'lint')
        session = engine.ticket('A').session
        print('1. 并行执行，模拟执行端收到：', [ref for ref, _ in receiver.starts])

        event = ('pause-message', 'ambiguous_stop', 'requester')
        engine.control(*event)
        print('2. 问题投递前中断：甲 =', engine.status('A')['state'], '，收件数 =', len(receiver.messages))
        engine.restart()
        for _ in range(2):
            engine.control(*event)
            engine.flush()
        print('3. 重开账本并重投两次，收件数 =', len(receiver.messages), receiver.messages[0]['text'])
        print('   正常退出请求：', receiver.normal, '，甲仍待核对：', list(engine.status('A')['pending']))
        engine.control('wait', 'answer_hold', 'requester', pause_id='p1', question_id='q1')
        receiver.exit(('A', 'full-test'), 'terminated')
        engine.reconcile('A')
        workspace = engine.workspace('A')
        workspace.auth.write_bytes(b'mode=legacy\r\nlog=verbose\r\n')
        engine.control('continue', 'resume', 'requester', pause_id='p1')
        engine.schedule()
        launch(engine, 'A', 'login-edit', 'write')
        receiver.exit(('A', 'login-edit'), 'completed')
        engine.reconcile('A')
        print('4. 明确恢复，沿用会话 =', engine.ticket('A').session == session,
              '，修改后的临时文件：', workspace.auth.read_text('utf-8').splitlines())

        engine.deliver('A', 'change', 'login')
        attempt = engine.ticket('A').attempt['id']
        engine.report('A', attempt, 1, '只验证登录')
        engine.flush()
        launch(engine, 'A', 'login')
        engine.request('A', attempt, 'queued-model', 'paid')
        engine.control('stop', 'stop', 'owner', source='panel')
        engine.start('A', 'queued-model')
        engine.control('late', 'answer_resume', 'requester', pause_id='p1', question_id='q1')
        engine.tick(GRACE)
        paid = sum(call['kind'] == 'paid' for _, call in receiver.starts)
        print('5. 永久停止：甲授权 =', engine.status('A')['mandate'], '，付费模拟启动 =', paid,
              '，升级请求：', receiver.force, '，仍待核对：', list(engine.status('A')['pending']))
        receiver.exit(('A', 'login'), 'terminated')
        engine.reconcile('A')
        print('6. 收到退出证据：甲待核对 =', len(engine.status('A')['pending']),
              '，乙 =', engine.status('B')['state'], '，乙原检查：', engine.status('B')['pending'])


if __name__ == '__main__':
    main()
