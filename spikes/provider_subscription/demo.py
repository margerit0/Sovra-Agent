"""运行两张虚构工单，不启动模型，不访问客户端设置。"""
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Barrier

from ledger import Call, Ledger
from routing import Handoff, Inventory, Observation, Outlet, Profile, Route


def run(path):
    inv, out = Inventory(), Outlet()
    a = Route('provider-a', 'account-a')
    b = Route('provider-b', 'account-b')
    paid = Route('vendor', 'account-p', 'metered')
    for key, route, manager in [('A', a, 'cc_switch'), ('B', b, 'magpie'), ('P', paid, 'magpie')]:
        profile = Profile(key, frozenset({route}), manager=manager, forwarded=(key != 'A'))
        inv.add(Observation('local', profile), external=(key == 'A'))
    print('F02 离线演练 · 所有配置、权限和用量均为合成数据')

    def connect():
        return Ledger(path, inv, out, clock=lambda: 100)

    with closing(connect()) as db:
        for job, selected in [('甲', 'A'), ('乙', 'B')]:
            inv.external['local', 'codex'] = selected
            db.receive(job, 'demo', (a, b, paid))
            db.bind(job, 'router')
            db.evaluate(job)
            db.bind(job, 'worker')
        print(f"预检：外部选择 B，甲仍绑定 {db.binding('甲', 'worker').profile}，"
              f"乙继承 {db.binding('乙', 'worker').profile}；发送 {len(out.calls)} 次")
        for job in ('甲', '乙'):
            call = Call(job, 'worker', 'check', 'check-' + job)
            db.prepare(call)
            db.send(call)
            db.reconcile(call.request, 'evidence-' + job, out.calls[-1][2])
        print('模拟出口：', '，'.join(f'{req} → {pid}' for req, pid, _ in out.calls))
        state = Handoff({'instruction': '只跑登录测试'}, {'test-1': 'running'}, ())
        summary = db.switch('甲', 'worker', 1, 'B', state, {})
        print(f"仅切换甲的 Worker 到 B，Router 保持 {db.binding('甲', 'router').profile}；"
              f"{summary['progress']['instruction']}，跟踪原调用 {next(iter(summary['tools']))}")
        try:
            db.switch('乙', 'worker', 1, 'P', Handoff({}, {}, ()), {})
        except PermissionError as exc:
            if str(exc) != 'grant_denied':
                raise
            print('付费配置 P：未授权，暂停；未向 P 发送任务')
        db.grant('demo-only', 'P', paid, 'worker', 'demo')
        db.budget('P', 300)
        jobs = []
        for job, revision in [('甲', 2), ('乙', 1)]:
            db.switch(job, 'worker', revision, 'P', state if job == '甲' else Handoff({}, {}, ()), {})
            jobs.append(Call(job, 'worker', 'paid', 'paid-' + job, revision=revision + 1))
        barrier = Barrier(2)

        def compete(call):
            with closing(connect()) as other:
                barrier.wait(timeout=5)
                return other.prepare(call, upper=200)

        with ThreadPoolExecutor(2) as pool:
            decisions = list(pool.map(compete, jobs))
        states = [decision.state for decision in decisions]
        if sorted(states) != ['paused', 'prepared']:
            raise RuntimeError('预留数量不符')
        print(f'严格预算：300，两个请求各申请 200；仅 1 个获准，在途预留 {db.totals("P")[1]}')
        db.revoke('demo-only')
        rejected = db.send(jobs[states.index('prepared')])
        paid_count = sum(pid == 'P' for _, pid, _ in out.calls)
        if rejected.reason != 'grant_denied' or paid_count or db.totals('P') != (0, 0):
            raise RuntimeError('撤销后不应保留待发请求或预留')
        print('最终交付前撤销许可：已释放未发预留，付费出口收到 0 次请求')


if __name__ == '__main__':
    with TemporaryDirectory() as tmp:
        run(Path(tmp) / 'lab.db')
