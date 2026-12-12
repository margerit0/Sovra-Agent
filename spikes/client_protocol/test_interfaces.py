"""仅合成输入；测试发现不会启动本机客户端。"""

import unittest
from pathlib import Path
from unittest.mock import patch

from check_interfaces import check_help, child_env, params


class InterfaceChecks(unittest.TestCase):
    def test_steer_must_require_the_active_turn(self):
        spec = {'required': ['threadId', 'input'], 'properties': {'expectedTurnId': {}}}
        schema = {'oneOf': [{'properties': {'method': {'enum': ['turn/steer']},
                                            'params': {'$ref': '#/definitions/Steer'}}}],
                  'definitions': {'Steer': spec}}
        with self.assertRaisesRegex(ValueError, 'expectedTurnId'):
            params(schema, 'turn/steer', 'expectedTurnId')
        spec['required'].append('expectedTurnId')
        self.assertIs(params(schema, 'turn/steer', 'expectedTurnId'), spec)
        with self.assertRaises(ValueError):
            params(schema, 'turn/interrupt')

    def test_output_format_does_not_prove_streaming_input(self):
        help_text = ('  --input-format <format>  text only\n'
                     '  --output-format <format>  text, stream-json\n')
        with self.assertRaisesRegex(ValueError, 'input-format'):
            check_help(help_text)

    def test_mentions_do_not_count_as_options(self):
        text = ('  --input-format <format>  text,\n                           stream-json\n'
                '  --output-format <format>  stream-json\n'
                '  --example  mentions --print and --restricted\n')
        with self.assertRaisesRegex(ValueError, 'print'):
            check_help(text)

    def test_no_inherited_auth_or_config(self):
        with patch.dict('os.environ', {'OPENAI_API_KEY': 'fixture', 'ANTHROPIC_AUTH_TOKEN': 'fixture',
                                      'CODEX_HOME': 'old', 'CLAUDE_CONFIG_DIR': 'old',
                                      'HTTPS_PROXY': 'fixture', 'NODE_OPTIONS': 'fixture'}):
            env = child_env(Path('empty'))
        self.assertTrue({'OPENAI_API_KEY', 'ANTHROPIC_AUTH_TOKEN', 'HTTPS_PROXY', 'NODE_OPTIONS'}.isdisjoint(env))
        for key in ('CODEX_HOME', 'CLAUDE_CONFIG_DIR'):
            self.assertEqual(Path(env[key]).parent, Path('empty'))
