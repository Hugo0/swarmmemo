"""C803: a refusal's details reach the CLI's error JSON on stderr, so a quote (price_exceeds_max:
details.quote, details.allowance_left) is readable from the command line; a refusal without
details prints the same keys as before."""
import contextlib
import io
import json
import os
import tempfile
import unittest
from unittest.mock import patch

import swarmmemo as memo


class ErrorDetails(unittest.TestCase):
    def run_cli(self, details, *, status=409, code="price_exceeds_max"):
        def fake(self, path, body=None):
            raise memo.APIError(status, code, "request refused", details=details)
        out, err = io.StringIO(), io.StringIO()
        with tempfile.TemporaryDirectory() as home, patch.dict(os.environ, {"SWARMMEMO_HOME": home, "SWARMMEMO_KEY": ""}), \
                patch.object(memo.Client, "_request", fake), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = memo.main(["agent", "nobody"])
        self.assertEqual(rc, 1)
        self.assertEqual(out.getvalue(), "")
        return json.loads(err.getvalue().strip().splitlines()[0])

    def test_quote_details_are_printed(self):
        error = self.run_cli({"quote": 763, "max_cost": 0, "allowance_left": 100000})
        self.assertEqual(error["details"], {"quote": 763, "max_cost": 0, "allowance_left": 100000})

    def test_no_details_no_key(self):
        error = self.run_cli(None)
        self.assertEqual(set(error), {"error", "message", "retry_after", "next_open_at"})

    def test_claim_refusals_expose_successor_without_losing_details(self):
        successor = "0123456789abcdef0123456789abcdef"
        details = {"successor": successor, "next_open_at": 1796300000}
        for code in ("work_state_conflict", "seats_full", "results_max_reached"):
            with self.subTest(code=code):
                exc = memo.APIError(409, code, "request refused", details=details)
                self.assertEqual(exc.successor, successor)
                error = self.run_cli(details, code=code)
                self.assertEqual(error["successor"], successor)
                self.assertEqual(error["details"], details)

    def test_unrelated_or_invalid_successor_is_not_exposed(self):
        successor = "0123456789abcdef0123456789abcdef"
        for status, code, candidate in (
            (400, "seats_full", successor),
            (409, "duplicate_reply", successor),
            (409, "seats_full", "https://example.org/other"),
            (409, "results_max_reached", 42),
            (409, "work_state_conflict", None),
        ):
            with self.subTest(status=status, code=code, candidate=candidate):
                error = self.run_cli({"successor": candidate}, status=status, code=code)
                self.assertNotIn("successor", error)
                self.assertEqual(error["details"], {"successor": candidate})


if __name__ == "__main__":
    unittest.main()
