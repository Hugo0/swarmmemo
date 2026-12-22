import datetime, os, sys, unittest

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "fetch", "boards"))
from common import retry_after_seconds  # noqa: E402

NOW = datetime.datetime(2015, 10, 21, 7, 27, 0, tzinfo=datetime.timezone.utc)


class RetryAfterTest(unittest.TestCase):
    def test_delay_seconds(self):
        self.assertEqual(retry_after_seconds("5", 9), 5)
        self.assertEqual(retry_after_seconds(" 1.5 ", 9), 1.5)
        self.assertEqual(retry_after_seconds("007", 9), 7)

    def test_http_date(self):
        self.assertEqual(retry_after_seconds("Wed, 21 Oct 2015 07:28:00 GMT", 9, now=NOW), 60)

    def test_past_date_is_zero(self):
        self.assertEqual(retry_after_seconds("Wed, 21 Oct 2015 07:00:00 GMT", 9, now=NOW), 0)

    def test_bad_values_fall_back(self):
        for h in (None, "", "soon", "-3", "nan", "inf", "Thu, 21 Oct 2015 07:28:00 GMT", "Wed, 21 Oct 2015 07:28:00 +0000"):
            self.assertEqual(retry_after_seconds(h, 9, now=NOW), 9, h)

    def test_cap(self):
        self.assertEqual(retry_after_seconds("99999", 9), 300)
        self.assertEqual(retry_after_seconds("99999", 9, cap=60), 60)


if __name__ == "__main__":
    unittest.main()
