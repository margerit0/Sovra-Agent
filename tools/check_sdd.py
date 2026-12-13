"""Check Sovra's Markdown traceability, not the product's runtime behavior."""

from collections import Counter
from graphlib import TopologicalSorter
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[1]


def require(condition, message):
    if not condition:
        raise ValueError(message)


def rows(document, pattern, width):
    result = {}
    for number, line in enumerate(document.splitlines(), 1):
        if not line.startswith('| '):
            continue
        columns = [cell.strip() for cell in line.strip('|').split('|')]
        key = columns[0]
        if not re.fullmatch(pattern, key):
            continue
        require(len(columns) == width and all(columns), f'{key}: malformed row {number}')
        require(key not in result, f'{key}: duplicate ID')
        result[key] = columns[1:]
    require(result, f'No rows for {pattern}')
    return result


def production_tasks(feature, text, stories, spec):
    """Read only the production section, including annotations of older live gates."""
    history, marker, production = text.partition('## Go 生产任务\n')
    require(marker, f'{feature}: missing production section')
    boxes = re.findall(r'^- \[([ xX])\] (T\d{3}) ', text, re.M)
    require([key for _, key in boxes] == [f'T{i:03}' for i in range(1, len(boxes) + 1)],
            f'{feature}: missing, reordered or duplicate task ID')
    legacy = set(re.findall(r'^- \[[ xX]\] (T\d{3}) ', history, re.M))
    required = {key for state, key in boxes if state == ' ' or key not in legacy}
    order = dict(re.findall(r'^### User Story (\d+) - (US-\d{3}) ', spec, re.M))
    owners = {}
    for key, note in re.findall(r'^- \*\*((?:FR|SC)-\d{3})\*\*(.*)$', spec, re.M):
        linked = set(re.findall(r'US-\d{3}', note.partition('）')[0]))
        require(key not in owners and linked and linked <= stories.keys(),
                f'{feature} {key}: duplicate or missing story attribution')
        owners[key] = linked
    criteria = {key for key in owners if key.startswith('SC-')}
    functions = owners.keys() - criteria
    acceptance = {(story, ref) for story, refs in stories.items() for ref in refs}
    tasks = {}
    covered = {'隔离': set(), '授权': set()}
    pairs = {'隔离': set(), '授权': set()}
    for number, line in enumerate(production.splitlines(), history.count('\n') + 2):
        if not line.startswith(('- [', '- **T')):
            continue
        at = f'{feature}/tasks.md:{number}'
        match = re.fullmatch(r'- (?:\[[ xX]\] (T\d{3})|\*\*(T\d{3})\*\*) (.+)〔(.+)〕', line)
        require(match, f'{at}: malformed production task')
        new, old, body, meta = match.groups()
        key = new or old
        require(key not in tasks and (not old or old in legacy), f'{at}: invalid annotation {key}')
        parts = meta.split('；')
        require(len(parts) == 6 and parts[4].startswith('依赖：'), f'{at}: missing trace metadata')
        us, fr, sc, refs = [part.split('、') for part in parts[:4]]
        mode = parts[5]
        require(mode in covered and (not old or mode == '授权'), f'{at}: invalid evidence tier')
        require(set(us) <= stories.keys() and set(fr) <= functions and set(sc) <= criteria
                and all(owners[key].intersection(us) for key in fr + sc)
                and all(any(ref in stories[story] for story in us) for ref in refs),
                f'{at}: unknown or out-of-scope reference in {meta}')
        label = re.match(r'(?:\[P\] )?\[US(\d+)\]', body)
        require(not label or order.get(label[1]) == us[0], f'{at}: local story mismatch')
        if new:
            require(re.search(r'`[^`]+\.(?:go|md)`', body), f'{at}: missing task path')
        if mode == '隔离':
            require('验：' in body and '_test.go' in body, f'{at}: missing verification')
        deps = parts[4].removeprefix('依赖：')
        parents = [] if deps == '无' else deps.split('、')
        tasks[key] = (mode, [p if ':' in p else f'{feature}:{p}' for p in parents])
        covered[mode].update(fr + sc)
        pairs[mode].update((story, ref) for story in us for ref in refs)
    require(required <= tasks.keys(), f'{feature}: untraced tasks {sorted(required - tasks.keys())}')
    for mode in covered:
        missing = owners.keys() - covered[mode]
        gaps = acceptance - pairs[mode]
        require(not missing and not gaps,
                f'{feature} {mode}: missing {sorted(missing)}, story/scenario gaps {sorted(gaps)}')
    return {f'{feature}:{key}': entry for key, entry in tasks.items()}


def check_dependencies(tasks):
    graph = TopologicalSorter()
    for key, (mode, parents) in tasks.items():
        for parent in parents:
            require(parent in tasks, f'{key}: unknown prerequisite {parent}')
            require(mode != '隔离' or tasks[parent][0] == '隔离',
                    f'{key}: isolated work depends on live gate {parent}')
        graph.add(key, *parents)
    graph.prepare()  # CycleError is a ValueError; report the cycle through the normal CLI.


def check():
    architecture = (ROOT / 'orca-claude-codex-architecture.md').read_text(encoding='utf-8')
    acceptance = architecture.split('## 10. 第一版验收场景\n', 1)[1].split('## 附录', 1)[0]
    roadmap = (ROOT / 'docs/user-story-map.md').read_text(encoding='utf-8')
    cases = rows(acceptance, r'AC-\d{2}', 3)
    require({f'AC-{i:02}' for i in range(1, 26)} <= cases.keys(), 'Missing baseline scenarios')
    extra = rows(roadmap, r'EX-\d{2}', 2)
    features = rows(roadmap, r'F\d{2}', 4)
    stories = rows(roadmap, r'US-\d{3}', 8)
    epics = set(re.findall(r'^\| (E\d+) ', roadmap, re.M))
    stages = {'P0': 'MVP', 'P1': 'V1', 'P2': '后续', 'P3': '探索'}
    coverage = set()
    owners = set()
    counts = Counter()
    for key, (epic, kind, priority, feature, _, _, refs) in stories.items():
        require(epic in epics and kind in {'主要', '次要', '异常', '管理'}, f'{key}: epic/type')
        require(feature in features, f'{key}: unknown feature {feature}')
        require(stages.get(priority) == features[feature][0], f'{key}: priority/release mismatch')
        counts[priority] += 1
        owners.add(feature)
        for ref in refs.split('、'):
            require(ref in cases or ref in extra, f'{key}: unknown scenario {ref}')
            if priority in ('P0', 'P1') or ref in extra:
                coverage.add(ref)
    missing = (cases.keys() | extra.keys()) - coverage
    require(not missing, f'Uncovered scenarios: {sorted(missing)}')
    require(owners == features.keys(), f'No story for {features.keys() - owners}')

    specs = sorted((ROOT / 'specs').glob('[0-9][0-9][0-9]-*/spec.md'))
    require(specs, 'No feature specification')
    tasks = {}
    p0 = {key: values[3] for key, values in stories.items() if values[2] == 'P0'}
    written = set()
    for spec in specs:
        feature = f'F{int(spec.parent.name[:3]):02}'
        require(feature not in written, f'{feature}: duplicate specification')
        written.add(feature)
        document = spec.read_text(encoding='utf-8')
        expected = {key: values[2] for key, values in stories.items() if values[3] == feature}
        actual = re.findall(r'^### User Story \d+ - (US-\d{3}) .*?\(Priority: (P\d)\)$',
                            document, re.M)
        require(expected and dict(actual) == expected and len(actual) == len(expected),
                f'{feature}: spec story/priority mismatch: {actual} vs {expected}')
        owned = {key: stories[key][-1].split('、') for key, owner in p0.items() if owner == feature}
        if owned:
            task_text = spec.with_name('tasks.md').read_text(encoding='utf-8')
            tasks.update(production_tasks(feature, task_text, owned, document))
    require(set(p0.values()) <= written, 'Missing P0 feature specification')
    check_dependencies(tasks)
    tiers = Counter(mode for mode, _ in tasks.values())
    print(f'MVP: {len(p0)} P0 stories, {tiers["隔离"]} implementation tasks, '
          f'{tiers["授权"]} live gates, dependency graph OK')
    print(f'{len(epics)} epics, {len(stories)} stories {dict(counts)}, {len(features)} features, '
          f'{len(cases)} baseline + {len(extra)} extra scenarios, {len(specs)} written spec(s): OK')


if __name__ == '__main__':
    try:
        check()
    except (ValueError, IndexError, OSError) as exc:
        sys.exit(f'SDD check failed: {exc}')
