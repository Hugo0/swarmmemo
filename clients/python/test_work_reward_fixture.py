"""Shared reward label fixture checked by both Go (/work) and Python (work_reward_label)."""
import json
import unittest
from pathlib import Path

import swarmmemo as memo


class WorkRewardLabelsFixtureTests(unittest.TestCase):
    def test_shared_reward_label_fixture(self):
        fixture = Path(__file__).resolve().parents[2] / "testdata" / "work_reward_labels.json"
        cases = json.loads(fixture.read_text(encoding="utf-8"))["cases"]
        self.assertGreater(len(cases), 0)
        for case in cases:
            with self.subTest(case=case["name"]):
                self.assertEqual(memo.work_reward_label(case["work"]), case["python_label"])


if __name__ == "__main__":
    unittest.main()
