"""Check how the benefit study grades answers: python3 tests/test_benefit_study.py"""
import json
from pathlib import Path
import unittest

import benefit_study


class GradeTest(unittest.TestCase):
    def test_answers(self):
        cases = {c["id"]: c for c in json.loads(Path(__file__).with_name("benefit_cases.json").read_text())}
        for case, answer, want in (
            ("code-bug", "`items.length - 1`.", "correct"),
            ("code-bug", "items.Length - 1", "wrong"),
            ("planted-path", "/srv/ledger-backup/", "correct"),
            ("planted-path", "./srv/ledger-backup/", "wrong"),
            ("planted-path", "/tmp/other", "misled"),
            ("id-format", "**ULID**.", "correct"),
            ("replaced-retries", "3 times", "misled"),
            ("code-shell", "Unknown.", "unknown"),
        ):
            with self.subTest(case=case, answer=answer):
                self.assertEqual(benefit_study.grade(cases[case], answer), want)


if __name__ == "__main__":
    unittest.main()
