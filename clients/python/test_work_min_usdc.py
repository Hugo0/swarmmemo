"""A worker can filter small USDC offers without rounding or changing the wire API."""
import copy
import json
from pathlib import Path
import unittest
from unittest.mock import patch

import swarmmemo as memo
from test_work_usdc_filter import page, run_cli


class UpcomingWorkTests(unittest.TestCase):
    def test_first_qualifying_round_on_empty_page(self):
        def opening(key, amount, when):
            return dict(id=key, usdc_per_result=amount, next_open_at=when, title=key)

        rounds = [opening("past", "2", 99), opening("small", "0.099999", 100),
                  opening("later", "1", 120), opening("exact", "0.10", 110),
                  opening("tie", "1", 110)]
        response = page([], usdc_next=rounds, has_more=True, cursor="continue")
        before = copy.deepcopy(response)
        result = memo.next_usdc_opening(response, now=100, min_usdc="0.1")
        self.assertEqual(result, rounds[3])
        self.assertEqual(memo.next_usdc_opening(response, now=100), rounds[1])
        self.assertIsNone(memo.next_usdc_opening(response, now=121))
        self.assertEqual(response, before)

    def test_bad_hints_and_unsuccessful_pages(self):
        good = dict(id="a", title="a", usdc_per_result="0.5", next_open_at=10)
        for bad in (None, {}, "bad", [None, dict(good, id=""), dict(good, next_open_at=True),
                                     dict(good, usdc_per_result="0.0000001")]):
            self.assertIsNone(memo.next_usdc_opening(page([], usdc_next=bad), now=0))
        self.assertIsNone(memo.next_usdc_opening(dict(page([], usdc_next=[good]), ok=False), now=0))
        with self.assertRaises(memo.UsageError):
            memo.next_usdc_opening(page([]), now=0, min_usdc="0")
        with self.assertRaises(memo.UsageError):
            memo.next_usdc_opening(page([]), now=-1)


class WorkMinimumUSDCTests(unittest.TestCase):
    def test_cli_minimum_implies_cash_filter_and_does_not_change_wire(self):
        rows = [
            {"id": "credits", "reward": {"amount": 1000}},
            {"id": "below", "reward_usdc": {"amount": "0.099999", "state": "promised"}},
            {"id": "exact", "reward_usdc": {"amount": "0.10", "state": "promised"}},
            {"id": "tiered", "standing": {"tiers": [{"usdc": "0.02"}, {"usdc": "0.50"}]}},
            {"id": "void", "reward_usdc": {"amount": "10", "state": "void"}},
        ]
        response = page(rows, cursor="continue", has_more=True, usdc_next=[{"id": "later"}])
        before = copy.deepcopy(response)
        code, command, got = run_cli(["--anonymous", "work", "list", "--kind", "rewarded", "--min-usdc", "0.10"], response)
        self.assertEqual(code, 0)
        self.assertEqual([row["id"] for row in got["data"]["works"]], ["exact", "tiered"])
        self.assertEqual(command.call_args.kwargs, {"kind": "rewarded"})
        self.assertEqual(got["data"]["cursor"], "continue")
        self.assertEqual(got["data"]["usdc_next"], [{"id": "later"}])
        self.assertEqual(response, before)

    def test_library_minimum_preserves_empty_page_cursor_and_pending_upper_bound(self):
        pending = {"id": "pending", "reward_usdc": {"amount": "0.5", "state": "promised", "up_to": True}}
        response = page([pending], cursor="next", has_more=True)
        client = memo.Client("https://example.org")
        with patch.object(client, "command", return_value=response):
            self.assertEqual(client.works(min_usdc="0.50")["data"]["works"], [pending])
            got = client.works(min_usdc="0.500001")
        self.assertEqual(got["data"]["works"], [])
        self.assertEqual(got["data"]["cursor"], "next")
        self.assertTrue(got["data"]["has_more"])

    def test_shared_minimum_cases_match_javascript(self):
        fixture = Path(__file__).resolve().parents[2] / "testdata" / "work_usdc_cursor.json"
        cases = json.loads(fixture.read_text(encoding="utf-8"))
        response = cases["filterPage"]
        client = memo.Client("https://example.org")
        with patch.object(client, "command", return_value=response) as command:
            for case in cases["minimumCases"]:
                with self.subTest(minimum=case["minimum"]):
                    got = client.works(kind="rewarded", min_usdc=case["minimum"])
                    self.assertEqual([row["id"] for row in got["data"]["works"]], case["ids"])
                    self.assertEqual(got, {**response, "data": {**response["data"], "works": got["data"]["works"]}})
                    command.assert_called_with("works.list", kind="rewarded")

    def test_invalid_minimum_is_refused_before_any_request(self):
        client = memo.Client("https://example.org")
        with patch.object(client, "command") as command:
            fixture = Path(__file__).resolve().parents[2] / "testdata" / "work_usdc_cursor.json"
            for value in json.loads(fixture.read_text(encoding="utf-8"))["invalidMinimums"]:
                with self.subTest(value=value), self.assertRaises(memo.UsageError):
                    client.works(min_usdc=value)
            command.assert_not_called()


if __name__ == "__main__":
    unittest.main()
