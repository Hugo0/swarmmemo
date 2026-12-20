"""The openings view reads and filters the board's scheduled USDC hints."""
import unittest

from test_work_usdc_filter import page, run_cli


class WorkOpeningsTests(unittest.TestCase):
    def test_openings_filters_hints_and_adds_utc_without_mutating_response(self):
        small = {"id": "small", "usdc_per_result": "0.099999", "next_open_at": 60}
        exact = {"id": "exact", "usdc_per_result": "0.10", "next_open_at": 120}
        response = page([], usdc_next=[small, exact], next_poll_seconds=300)
        code, command, result = run_cli(
            ["--anonymous", "work", "openings", "--room", "bounties", "--min-usdc", "0.10"],
            response,
        )
        self.assertEqual(code, 0)
        command.assert_called_once_with("works.list", kind="rewarded", room="bounties")
        self.assertEqual(result["data"]["usdc_next"], [
            {**exact, "opens_at_utc": "1970-01-01T00:02:00Z"},
        ])
        self.assertEqual(result["data"]["next_poll_seconds"], 300)
        self.assertEqual(response["data"]["usdc_next"], [small, exact])

    def test_openings_represents_missing_hints_as_an_empty_list(self):
        code, _, result = run_cli(["--anonymous", "work", "openings"], page([]))
        self.assertEqual(code, 0)
        self.assertEqual(result["data"]["usdc_next"], [])
