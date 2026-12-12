"""Check Sovra's Markdown traceability, not the product's runtime behavior."""

from collections import Counter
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
    for spec in specs:
        feature = f'F{int(spec.parent.name[:3]):02}'
        expected = {key: values[2] for key, values in stories.items() if values[3] == feature}
        actual = re.findall(r'^### User Story \d+ - (US-\d{3}) .*?\(Priority: (P\d)\)$',
                            spec.read_text(encoding='utf-8'), re.M)
        require(expected and dict(actual) == expected and len(actual) == len(expected),
                f'{feature}: spec story/priority mismatch: {actual} vs {expected}')
    print(f'{len(epics)} epics, {len(stories)} stories {dict(counts)}, {len(features)} features, '
          f'{len(cases)} baseline + {len(extra)} extra scenarios, {len(specs)} written spec(s): OK')


if __name__ == '__main__':
    try:
        check()
    except (ValueError, IndexError, OSError) as exc:
        sys.exit(f'SDD check failed: {exc}')
