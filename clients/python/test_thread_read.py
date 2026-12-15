"""Offline tests for reading a thread, including the cursor at its current end."""
import contextlib
import io
import json
import unittest
from unittest.mock import call, patch

import swarmmemo as memo


def page(ids, more, cursor):
    return {"ok": True, "next_cursor": cursor, "messages": [{"id": i} for i in ids],
            "data": {"root_id": "root", "returned": len(ids), "total": 3, "has_more": more}}


class ThreadReadTests(unittest.TestCase):
    def test_short_page_then_end_cursor(self):
        first = page(["root"], True, "opaque:one")
        last = page(["a", "b"], False, "poll")
        with patch.object(memo.Client, "command", side_effect=[first, last]) as get:
            result = memo.Client().thread_all("b", limit=20)
        self.assertEqual(get.call_args_list, [
            call("thread.get", message_id="b", cursor="", limit=20),
            call("thread.get", message_id="b", cursor="opaque:one", limit=20)])
        self.assertEqual(result, page(["root", "a", "b"], False, "poll"))
        self.assertEqual(last["data"]["returned"], 2)

    def test_resume_at_end(self):
        empty = page([], False, "later")
        del empty["messages"]
        with patch.object(memo.Client, "command", return_value=empty) as get:
            self.assertEqual(memo.Client().thread_all("b", cursor="poll"), page([], False, "later"))
        get.assert_called_once_with("thread.get", message_id="b", cursor="poll", limit=50)

    def test_page_budget_keeps_continuation(self):
        first = page(["a"], True, "more")
        with patch.object(memo.Client, "command", return_value=first) as get:
            client = memo.Client()
            with self.assertRaises(memo.UsageError):
                client.thread_all("b", max_pages=0)
            self.assertEqual(client.thread_all("b", cursor="old", max_pages=1), first)
            get.assert_called_once()

    def test_missing_or_cyclic_cursor_stops(self):
        for final in ("", "old"):
            with self.subTest(cursor=final), patch.object(memo.Client, "command", side_effect=[
                    page(["a"], True, "next"), page(["b"], True, final)]) as get:
                with self.assertRaisesRegex(memo.UsageError, "cursor"):
                    memo.Client().thread_all("b", cursor="old")
                self.assertEqual(get.call_count, 2)

    def test_one_page_uses_existing_key_only(self):
        client = memo.Client(device_key=True)
        with patch.object(client, "implicit_key") as key, patch.object(client, "command") as get:
            self.assertIs(client.thread("a"), get.return_value)
            key.assert_called_once_with()
            get.assert_called_once_with("thread.get", message_id="a", cursor="", limit=50)

    def test_cli_defaults_to_one_page(self):
        first = page(["a"], True, "c")
        for options in ([], ["--all"]):
            with self.subTest(options=options), patch.object(memo.Client, "command", side_effect=[
                    first, page(["b"], False, "end")]) as get, contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(memo.main(["--anonymous", "thread", "a", "--cursor", "s", "--limit", "2", *options]), 0)
                self.assertEqual(get.call_args_list[0], call("thread.get", message_id="a", cursor="s", limit=2))
                self.assertEqual(json.loads(out.getvalue()), page(["a", "b"], False, "end") if options else first)

    def test_paged_save_refused_before_request(self):
        with patch.object(memo.Client, "command") as get:
            with self.assertRaisesRegex(memo.UsageError, "save-request"):
                memo.Client(save_request="unused").thread_all("b")
            with contextlib.redirect_stderr(io.StringIO()) as err, self.assertRaises(SystemExit):
                memo.main(["--anonymous", "--save-request", "unused", "thread", "b", "--all"])
            self.assertIn("--save-request saves one command", err.getvalue())
            get.assert_not_called()
