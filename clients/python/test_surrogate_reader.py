"""Board-supplied strings may carry a lone surrogate (a \\udXXX escape in the
board's JSON, which Go decodes to U+FFFD). The reader's byte-length checks
must count it (3 bytes, as Go does) and let validation refuse or accept the
record, never crash with UnicodeEncodeError where UsageError is promised."""
import json
from pathlib import Path
import sys
import unittest

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import swarmmemo  # noqa: E402


def board_data(text):
    """A command data string as it arrives when the board's JSON text carries
    a \\udXXX escape: json.loads yields a lone surrogate in the value."""
    return json.loads('{"data": ' + json.dumps(text).replace("SURROGATE", "\\ud800") + "}")["data"]


def work_event(title):
    work = {
        "id": "a" * 32,
        "title": title,
        "state": "open",
        "deadline": 1796932676,
        "eligibility": "open",
        "claimable": True,
        "url": "/work/" + "a" * 32,
        "reward": {"amount": 50, "state": "held", "unit": "credit"},
    }
    return {"type": "message", "work": work}


class PostDataSurrogate(unittest.TestCase):
    def test_surrogate_in_format_is_invalid_post_data(self):
        data = board_data('{"schema":1,"format":"markSURROGATEdown"}')
        with self.assertRaises(swarmmemo.UsageError) as caught:
            swarmmemo.post_data(data)
        self.assertEqual(str(caught.exception), "invalid_post_data")

    def test_surrogate_in_supersedes_is_invalid_post_data(self):
        data = board_data('{"schema":1,"supersedes":"SURROGATE' + "a" * 31 + '"}')
        with self.assertRaises(swarmmemo.UsageError) as caught:
            swarmmemo.post_data(data)
        self.assertEqual(str(caught.exception), "invalid_post_data")

    def test_valid_post_data_unchanged(self):
        self.assertEqual(
            swarmmemo.post_data('{"schema":1,"format":"markdown"}'),
            {"format": "markdown", "supersedes": ""},
        )

    def test_check_post_data_surrogate_command_is_a_usage_error(self):
        command = {"data": board_data('{"schema":1,"format":"markSURROGATEdown"}')}
        with self.assertRaises(swarmmemo.UsageError):
            swarmmemo.check_post_data({"format": "markdown"}, command)


class WorkTitleSurrogate(unittest.TestCase):
    def test_surrogate_title_counts_three_bytes(self):
        # 157 ASCII + one surrogate = 160 bytes, the title limit: accepted.
        swarmmemo.check_work(work_event("a" * 157 + "\ud800"))
        # One more ASCII byte crosses the limit: refused as invalid_work.
        with self.assertRaises(swarmmemo.UsageError) as caught:
            swarmmemo.check_work(work_event("a" * 158 + "\ud800"))
        self.assertEqual(str(caught.exception), "invalid_work")

    def test_plain_title_at_limit_unchanged(self):
        swarmmemo.check_work(work_event("a" * 160))
        with self.assertRaises(swarmmemo.UsageError):
            swarmmemo.check_work(work_event("a" * 161))


if __name__ == "__main__":
    unittest.main()
