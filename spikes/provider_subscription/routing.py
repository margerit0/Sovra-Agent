"""F02 离线实验。所有身份、路由、权限和证据来自合成样例。"""
from dataclasses import dataclass
from typing import NamedTuple


class Route(NamedTuple):
    service: str
    account: str
    billing: str = 'subscription'


@dataclass(frozen=True)
class Profile:
    profile_id: str
    routes: frozenset[Route]
    client: str = 'codex'
    manager: str = 'native'
    forwarded: bool = False
    revision: int = 1

    def __post_init__(self):
        if self.client not in ('codex', 'claude') or not self.profile_id:
            raise ValueError('invalid profile')
        if self.manager not in ('native', 'unknown', 'cc_switch', 'magpie'):
            raise ValueError('invalid manager')
        if not isinstance(self.routes, frozenset) or self.revision < 1:
            raise ValueError('invalid snapshot')


@dataclass(frozen=True)
class Observation:
    runner: str
    profile: Profile
    auth_class: str = 'login'
    constrained: bool = True
    evidence_ref: str = 'fixture'
    client_version: str = 'sim-1'
    observed_at: int = 0
    exhausted: bool = False


ACTIONS = {
    'route_unknown': '核对设备上的配置、认证及所有可能去向',
    'route_unapproved': '移除未获准的接收方或备用路径',
    'isolation_lost': '恢复原配置的独立路由或手动改选',
    'auth_unavailable': '在原设备恢复认证或转发',
    'quota_exhausted': '恢复订阅额度，不自动转付费',
    'work_denied': '核对执行权；已停止的工单不得恢复',
    'grant_denied': '核对该账户、角色及项目的付费许可',
    'bound_unknown': '核实整次费用上界和在途消费',
    'budget_exhausted': '核对本期消费和预留',
    'advisory_both': '已达预算，后续金额未知，非硬限额，可能超支',
    'advisory_unknown': '金额未知，非硬限额，可能超支',
    'advisory_threshold': '已用或预计达到预算，非硬限额，可能超支',
    'outcome_unknown': '核对原请求，禁止重发',
    'evidence_mismatch': '核实已发请求与授权的差异',
    'id_conflict': '核对业务标识及内容',
    'stale_revision': '按当前版本重新准备',
}


@dataclass(frozen=True)
class Decision:
    state: str
    reason: str | None
    role: str
    runner: str
    profile: str | None
    reserved: int = 0

    @property
    def next_action(self):
        return ACTIONS[self.reason] if self.reason else None


@dataclass(frozen=True)
class Binding:
    work: str
    role: str
    runner: str
    client: str
    profile: str | None
    layer: str
    routes: frozenset[Route]
    manager: str
    forwarded: bool | None
    revision: int
    paused: str | None = None


class Inventory:
    """模拟设备侧可观察的配置；不扫描进程、文件或环境变量。"""

    def __init__(self):
        self.observations = {}
        self.native = {}
        self.external = {}
        self.roles = {}
        self.caps = {}

    def add(self, obs, *, native=False, external=False):
        p = obs.profile
        key = (obs.runner, p.client)
        self.observations[*key, p.profile_id] = obs
        if native:
            self.native[key] = p.profile_id
        if external:
            self.external[key] = p.profile_id

    def inspect(self, work, role, runner='local', client='codex', task=None, revision=1):
        if role not in ('router', 'worker') or client not in ('codex', 'claude'):
            raise ValueError('invalid role or client')
        key = (runner, client)
        if task is not None:
            layer, pid = 'task', task
        elif (*key, role) in self.roles:
            layer, pid = 'role', self.roles[*key, role]
        elif key in self.external:
            layer, pid = 'external', self.external[key]
        else:
            layer, pid = 'native', self.native.get(key)
        obs = self.observations.get((*key, pid))
        p = obs.profile if obs else None
        return Binding(work, role, runner, client, pid, layer, p.routes if p else frozenset(),
                       p.manager if p else 'unknown', p.forwarded if p else None, revision)

    def observe(self, binding):
        return self.observations.get((binding.runner, binding.client, binding.profile))

    def check(self, binding, allowed):
        obs = self.observe(binding)
        if not obs or not obs.evidence_ref or not binding.routes:
            return 'route_unknown'
        if obs.auth_class not in ('login', 'gateway', 'api_key'):
            return 'auth_unavailable'
        if obs.exhausted:
            return 'quota_exhausted'
        if not obs.constrained or obs.profile.forwarded != binding.forwarded:
            return 'isolation_lost'
        routes = obs.profile.routes
        if not routes or any(not r.service or not r.account or r.billing not in
                             ('subscription', 'extra_paid', 'metered') for r in routes):
            return 'route_unknown'
        if obs.auth_class == 'api_key' and any(r.billing == 'subscription' for r in routes):
            return 'auth_unavailable'
        if not routes <= binding.routes or not routes <= set(allowed):
            return 'route_unapproved'
        return None


class Outlet:
    """不与实验账本共享事务，便于观察丢回执时实际发生了几次交付。"""

    def __init__(self):
        self.calls = []

    def deliver(self, request, binding, routes):
        self.calls.append((request, binding.profile, sorted(routes)[0]))


@dataclass(frozen=True)
class Fragment:
    """受信样例把可交接片段与私有字段分开；不尝试自动检测任意文本中的秘密。"""
    public: str
    audience: set[Route]
    private: str = ''

    def read(self, targets):
        if targets and targets <= self.audience:
            return self.public


@dataclass(frozen=True)
class Handoff:
    progress: dict
    tools: dict
    refs: tuple[str, ...]

    def project(self, old, new, history):
        # 仅允许预分类的合成工作事实。带额外权限的事实用 Fragment 表示。
        allowed = {'goal', 'instruction', 'decisions', 'changes', 'commands', 'results', 'pending', 'version'}
        progress = {}
        for name, value in self.progress.items():
            if name in allowed:
                if isinstance(value, Fragment):
                    value = value.read(new.routes)
                if isinstance(value, str):
                    progress[name] = value
        tools = {key: state for key, state in self.tools.items()
                 if state in ('running', 'unknown', 'completed', 'cancelled')}
        return {'work': old.work, 'role': old.role, 'revisions': [old.revision, new.revision],
                'scope': sorted(new.routes), 'progress': progress, 'tools': tools,
                'refs': [key for key in self.refs if key in history and history[key].read(new.routes) is not None]}
