"""静态追踪反例；不执行产品或客户端。"""

from graphlib import CycleError
import unittest

from tools.check_sdd import check_dependencies, production_tasks


SPEC = """### User Story 1 - US-001 交付 (Priority: P0)
- **FR-001**（US-001）：保存结果。
- **SC-001**（US-001，AC-01）：一次交付。
"""
TASKS = """- [X] T001 已完成的实验
- [ ] T002 原真实联验
## Go 生产任务
- [ ] T003 [US1] 在 `a.go` 实现；验：`a_test.go`。〔US-001；FR-001；SC-001；AC-01；依赖：无；隔离〕
- **T002** 核对原结果。〔US-001；FR-001；SC-001；AC-01；依赖：T003；授权〕
"""


class ProductionTraceTests(unittest.TestCase):
    def parse(self, text=TASKS, spec=SPEC):
        return production_tasks('F01', text, {'US-001': ['AC-01']}, spec)

    def test_only_production_and_original_gate_count(self):
        expected = {'F01:T002': ('授权', ['F01:T003']), 'F01:T003': ('隔离', [])}
        self.assertEqual(self.parse(), expected)
        self.assertEqual(self.parse(TASKS.replace('[ ]', '[X]')), expected)
        check_dependencies(expected)

    def test_invalid_id_label_reference_or_missing_path(self):
        for original, wrong in [('T003', 'T002'), ('T003', 'T004'), ('[US1]', '[US2]'),
                                ('US-001', 'US-002'), ('FR-001', 'FR-002'), ('SC-001', 'SC-002'),
                                ('AC-01', 'EX-01'), ('a_test.go', 'a.go'), ('依赖：', '')]:
            with self.subTest(wrong=wrong), self.assertRaises(ValueError):
                self.parse(TASKS.replace(original, wrong, 1))

    def test_original_gate_must_not_disappear_or_be_duplicated(self):
        for text in (TASKS.split('- **T002')[0], TASKS + TASKS.splitlines()[-1]):
            with self.assertRaises(ValueError):
                self.parse(text)

    def test_new_requirement_cannot_silently_drop_out_of_scope(self):
        for note in ('需要验证。', '（US-999）：错误归属。'):
            with self.subTest(note=note), self.assertRaisesRegex(ValueError, 'FR-002'):
                self.parse(spec=SPEC + '- **FR-002**' + note)

    def test_each_tier_must_cover_requirements(self):
        spec = SPEC + '- **FR-002**（US-001）：可取回。\n'
        for tier in ('隔离', '授权'):
            text = '\n'.join(line.replace('FR-001', 'FR-001、FR-002') if tier in line else line
                             for line in TASKS.splitlines())
            with self.subTest(tier=tier), self.assertRaisesRegex(ValueError, 'FR-002'):
                self.parse(text, spec)

    def test_story_and_scenario_must_be_paired_in_both_tiers(self):
        stories = {'US-001': ['AC-01', 'EX-03']}
        text = TASKS.replace('AC-01', 'AC-01、EX-03', 1)
        with self.assertRaisesRegex(ValueError, 'EX-03'):
            production_tasks('F01', text, stories, SPEC)

    def test_unknown_dependency_and_live_gate_before_isolated_work(self):
        for parent in ('F04:T999', 'F01:T002'):
            with self.subTest(parent=parent), self.assertRaisesRegex(ValueError, parent):
                check_dependencies(self.parse(TASKS.replace('依赖：无', '依赖：' + parent)))

    def test_cycle_across_features(self):
        with self.assertRaises(CycleError):
            check_dependencies({'F01:T001': ('隔离', ['F02:T001']),
                                'F02:T001': ('隔离', ['F01:T001'])})
