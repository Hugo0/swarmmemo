# SPDX-License-Identifier: Apache-2.0
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import boardlist_history as history


class BoardHistoryTest(unittest.TestCase):
    def test_last_change_per_utc_day_across_committer_timezones(self):
        with tempfile.TemporaryDirectory() as tmp:
            repo = Path(tmp)
            output = repo / "history.json"

            def git(*args, **env):
                return subprocess.check_output(
                    ["git", "-C", tmp, *args], env={**os.environ, **env}, text=True
                ).strip()

            git("init", "--quiet")
            git("config", "user.name", "Fixture")
            git("config", "user.email", "fixture@example.invalid")
            git("config", "core.hooksPath", str(repo / "empty-hooks"))
            git("config", "commit.gpgSign", "false")
            dates = ("2026-10-23T20:00:00+00:00", "2026-10-24T00:57:41+02:00",
                     "2026-10-23T21:30:00-04:00")
            commits = []
            for count, date in enumerate(dates, 1):
                boards = [{"group": "verified"}] * count
                (repo / "boards.json").write_text(json.dumps({"boards": boards}), encoding="utf-8")
                git("add", "boards.json")
                git("commit", "--quiet", "-m", str(count), GIT_AUTHOR_DATE=date, GIT_COMMITTER_DATE=date)
                commits.append(git("rev-parse", "HEAD")[:12])

            with patch.object(history, "LIST", repo), patch.object(history, "OUT", output):
                history.main()
            points = json.loads(output.read_bytes())["points"]
            self.assertEqual([(p["date"], p["commit"], p["verified"]) for p in points],
                             [("2026-10-23", commits[1], 2), ("2026-10-24", commits[2], 3)])
