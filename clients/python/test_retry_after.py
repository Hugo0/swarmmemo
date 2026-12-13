import json
from pathlib import Path
import unittest
from unittest.mock import patch

from swarmmemo import _wait_seconds


class WaitSecondsTests(unittest.TestCase):
    def test_shared_retry_after_vectors(self):
        fixture = Path(__file__).resolve().parents[2] / "testdata" / "retry_after_vectors.json"
        vectors = json.loads(fixture.read_text(encoding="utf-8"))["vectors"]
        self.assertGreater(len(vectors), 0)
        for v in vectors:
            error = {} if v["body_retry_after"] is None else {"retry_after": v["body_retry_after"]}
            with self.subTest(name=v["name"]), patch("swarmmemo.time.time", return_value=v["now"]):
                retry, _ = _wait_seconds(v["header"], error)
                self.assertEqual(retry, v["expected"])

    @patch("swarmmemo.time.time", return_value=1445412477.25)
    def test_http_date_header_takes_precedence_and_rounds_up(self, _clock):
        error = {"retry_after": 37, "next_open_at": 1445412481}
        self.assertEqual(_wait_seconds("Wed, 21 Oct 2015 07:28:00 GMT", error),
                         (3, 1445412481))

    @patch("swarmmemo.time.time", return_value=1445412481)
    def test_expired_http_date_allows_immediate_retry(self, _clock):
        self.assertEqual(_wait_seconds("Wed, 21 Oct 2015 07:28:00 GMT", {"retry_after": 37}),
                         (0, None))

    def test_invalid_date_header_and_date_in_json(self):
        for value in ("Wed, 31 Feb 2015 07:28:00 GMT", "Wed, 21 Oct 2015 07:28:00"):
            with self.subTest(value=value):
                self.assertEqual(_wait_seconds(value, {"retry_after": 8}), (8, None))
        self.assertEqual(_wait_seconds(None, {"retry_after": "Wed, 21 Oct 2015 07:28:00 GMT"}),
                         (None, None))

    def test_malformed_header_falls_back_to_json(self):
        for header in ("²", "②", "1" * 5000, "-3", "3.5", "", "  "):
            with self.subTest(header=header[:8]):
                self.assertEqual(_wait_seconds(header, {"retry_after": 37}), (37, None))

    def test_leading_zeros_and_bounds(self):
        self.assertEqual(_wait_seconds("0" * 5000 + "37", {}), (37, None))
        self.assertEqual(_wait_seconds("0", {}), (0, None))
        self.assertEqual(_wait_seconds(" 12 ", {}), (12, None))
        self.assertEqual(_wait_seconds(str(2**53), {}), (None, None))

    def test_json_values(self):
        self.assertEqual(_wait_seconds(None, {"retry_after": "²", "next_open_at": 9}), (None, 9))
        self.assertEqual(_wait_seconds(None, {"retry_after": True}), (None, None))


if __name__ == "__main__":
    unittest.main()
