"""Regression checks for native agent events that cannot be exercised by HTTP smoke alone."""
import contextlib
import importlib.util
import io
import json
import tempfile
import unittest
import uuid
from pathlib import Path
from unittest.mock import patch

script = Path(__file__).resolve().parents[1] / "internal/web/static/cave-agent.py"
spec = importlib.util.spec_from_file_location("cave_agent", script)
agent = importlib.util.module_from_spec(spec)
spec.loader.exec_module(agent)


class AgentHooksTest(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name).resolve()
        self.site = self.root / "site"
        self.site.mkdir()
        agent.save_state(self.root / "connection", {"agent": "codex", "session": None})
        self.snapshot = {"revision_id": str(uuid.uuid4()), "files": {"index.html": "original"}}

    def event(self, kind, **fields):
        event = dict(session_id="main", cwd=str(self.site), turn_id="turn-1", hook_event_name=kind)
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            agent.hook(self.root, {**event, **fields})
        return output.getvalue()

    def test_launcher_uses_the_five_mib_draft_limit(self):
        path = self.site / "index.html"
        body = b"x" * ((5 << 20) - len(path.name))
        path.write_bytes(body)
        self.assertEqual(agent.load_files(self.site)[path.name].encode(), body)
        with path.open("ab") as f:
            f.write(b"x")
        with self.assertRaisesRegex(ValueError, "5 MiB"):
            agent.load_files(self.site)

    def test_only_bound_session_and_matching_stop_can_publish(self):
        with patch.object(agent, "post", return_value=self.snapshot) as post:
            self.event("UserPromptSubmit", agent_id="child", prompt="private")
            self.event("UserPromptSubmit", cwd=str(self.root), prompt="elsewhere")
            post.assert_not_called()
            self.event("UserPromptSubmit", prompt="edit")
            turn = agent.read_state(self.root / "active")
            (agent.turn_folder(self.site, turn) / "index.html").write_text("edited")
            self.event("UserPromptSubmit", prompt="edit")  # Transport replay uses the same Cave ID and files.
            self.assertEqual(post.call_args_list[0], post.call_args_list[1])
            self.event("UserPromptSubmit", session_id="other", prompt="private")
            self.event("Stop", turn_id="previous")
            self.assertEqual(post.call_count, 2)
            self.event("Stop")
            self.assertEqual(post.call_args.args[2]["files"], {"index.html": "edited"})

    def test_codex_continuation_finishes_original_message(self):
        with patch.object(agent, "post", side_effect=[
            self.snapshot, agent.VersionConflict(), self.snapshot, self.snapshot,
        ]) as post:
            self.event("UserPromptSubmit", prompt="edit")
            decision = json.loads(self.event("Stop"))
            self.assertEqual(decision["decision"], "block")
            self.event("UserPromptSubmit", turn_id="continuation", prompt=decision["reason"])
            self.event("Stop", turn_id="continuation", stop_hook_active=True)
            self.assertEqual([c.args[1] for c in post.call_args_list], ["messages", "finish", "rebase", "finish"])
            self.assertEqual(len({c.args[2]["turn_id"] for c in post.call_args_list}), 1)
            self.assertFalse((self.root / "active").exists())

    def test_claude_uses_its_preassigned_session_and_prompt_id(self):
        agent.save_state(self.root / "connection", {"session": "main", "agent": "claude"})
        prompt_id = str(uuid.uuid4())
        with patch.object(agent, "post", return_value=self.snapshot) as post:
            self.event("UserPromptSubmit", prompt_id=prompt_id, prompt="hello")
            self.event("Stop", prompt_id=prompt_id)
            self.assertEqual([c.args[2]["turn_id"] for c in post.call_args_list], [prompt_id, prompt_id])


if __name__ == "__main__":
    unittest.main()
