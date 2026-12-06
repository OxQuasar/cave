#!/usr/bin/env python3
"""Connect one interactive Claude Code session to a Cave personal homepage."""
import fcntl
import getpass
import json
import os
import re
import shlex
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import uuid
from http.client import IncompleteRead
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

MAX_BYTES = 1 << 20


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def app_origin(value):
    u = urlsplit(value)
    if (not u.hostname or u.username is not None or u.password is not None
            or u.path not in ("", "/") or u.query or u.fragment
            or (u.scheme != "https" and not
                (u.scheme == "http" and u.hostname in ("localhost", "127.0.0.1")))):
        raise ValueError("Enter the HTTPS origin shown on your Cave homepage (HTTP is supported on localhost).")
    return f"{u.scheme}://{u.netloc}"


class VersionConflict(ValueError):
    pass


def post(config, route, payload, *, retry=True):
    headers = {"Content-Type": "application/json", "Origin": config["origin"]}
    if "token" in config:
        headers["Authorization"] = "Bearer " + config["token"]
    req = Request(config["origin"] + "/api/agent/" + route, json.dumps(payload, ensure_ascii=False).encode(), headers)
    for attempt in range(2):
        try:
            with build_opener(NoRedirect()).open(req, timeout=8) as reply:
                return json.load(reply)
        except HTTPError as e:
            if e.code == 409:
                raise VersionConflict(e.read(512).decode(errors="replace").strip()) from None
            if not retry or attempt or e.code < 500:
                raise ValueError(f"Cave HTTP {e.code}: " + e.read(512).decode(errors="replace")) from None
        except (URLError, TimeoutError, ConnectionError, IncompleteRead):
            if not retry or attempt:
                raise ValueError("Cave is unreachable. Check the connection and try again.") from None
        time.sleep(0.2)


def valid_path(name):
    parts = name.split("/")
    return (len(name) <= 255 and name.endswith((".html", ".css", ".js", ".txt"))
            and all(re.fullmatch(r"[a-zA-Z0-9_-][a-zA-Z0-9._-]*", p)
                    and not p.endswith(".") for p in parts))


def load_files(folder):
    files, remaining = {}, MAX_BYTES

    def on_error(error):
        raise error  # A partial walk would publish unreadable files as deletions.

    if folder.is_symlink() or not folder.is_dir():
        raise ValueError("The turn folder was moved or replaced.")
    for directory, dirs, names, dirfd in os.fwalk(folder, onerror=on_error):
        for subdir in dirs:
            if stat.S_ISLNK(os.stat(subdir, dir_fd=dirfd, follow_symlinks=False).st_mode):
                raise ValueError(f"Unsupported linked directory: {subdir}")
        for entry in names:
            name = (Path(directory) / entry).relative_to(folder).as_posix()
            if not valid_path(name):
                raise ValueError(f"Unsupported page file: {name}")
            # Pin the directory and validate the opened file itself, including
            # when a tool renames a file between enumeration and upload.
            fd = os.open(entry, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=dirfd)
            with os.fdopen(fd, "rb") as f:
                info = os.fstat(f.fileno())
                if not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
                    raise ValueError(f"Unsupported page file: {name}")
                remaining -= len(name)
                if info.st_size > remaining:
                    raise ValueError("Page exceeds the 1 MiB limit.")
                data = f.read(remaining + 1)
            remaining -= len(data)
            if remaining < 0:
                raise ValueError("Page exceeds the 1 MiB limit.")
            files[name] = data.decode("utf-8")
    return files


def save_state(path, value):
    tmp = path.with_suffix(".new")
    tmp.write_text(json.dumps(value), encoding="utf-8")
    tmp.replace(path)


def read_state(path):
    return json.loads(path.read_text(encoding="utf-8"))


def turn_folder(workspace, turn):
    return workspace / (turn["turn_id"] + ("-retry" if turn.get("rebased") else ""))


def checkout(workspace, turn, files):
    folder = turn_folder(workspace, turn)
    staging = Path(tempfile.mkdtemp(dir=workspace))
    try:
        for name, text in files.items():
            if not valid_path(name):
                raise ValueError("Invalid path in Cave snapshot.")
            path = staging / name
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open("xb") as f:
                f.write(text.encode("utf-8"))
        staging.rename(folder)
    finally:
        if staging.exists():
            shutil.rmtree(staging)


def turn_ref(turn):
    return {"turn_id": turn["turn_id"], "revision_id": turn["revision_id"]}


def mark_failed(root, config, turn):
    (root / "keep-edits").touch()
    try:
        post(config, "finish", {**turn_ref(turn), "failed": True})
    except ValueError:
        pass  # The local edits are still available when the service is offline.


def hook(root, event):
    config = read_state(root / "connection")
    active = root / "active"
    workspace = root / "site"
    kind = event["hook_event_name"]
    if event.get("agent_id") or event["session_id"] != config["session"]:
        return
    if kind == "UserPromptSubmit":
        turn_id = str(uuid.UUID(event["prompt_id"])) if event.get("prompt_id") else str(uuid.uuid4())
        snapshot = post(config, "messages", {"turn_id": turn_id, "prompt": event["prompt"]})
        turn = {"turn_id": turn_id, "revision_id": snapshot["revision_id"]}
        if active.exists():
            old = read_state(active)
            if old["turn_id"] != turn_id:
                mark_failed(root, config, old)
            else:
                turn = old
        folder = turn_folder(workspace, turn)
        if not folder.exists():
            try:
                checkout(workspace, turn, snapshot["files"])
            except (ValueError, OSError):
                mark_failed(root, config, turn)
                raise
        save_state(active, turn)
        print(f"For this request, the current Cave homepage files are in ./{folder.name}/. "
              "Read and edit only that folder. Cave applies changed files when you finish.")
    elif kind in ("Stop", "StopFailure") and active.exists():
        turn = read_state(active)
        if event.get("prompt_id") and event["prompt_id"] != turn["turn_id"]:
            return
        if kind == "StopFailure":
            mark_failed(root, config, turn)
            active.unlink()
            return
        try:
            folder = turn_folder(workspace, turn)
            files = load_files(folder)
            try:
                result = post(config, "finish", {**turn_ref(turn), "files": files})
            except VersionConflict:
                if turn.get("rebased"):
                    raise
                # Continue the same Claude turn from a fresh revision once.
                # A dirty web draft or terminal turn cannot be rebased.
                fresh = post(config, "rebase", {"turn_id": turn["turn_id"]})
                turn = {"turn_id": turn["turn_id"], "revision_id": fresh["revision_id"], "rebased": True}
                checkout(workspace, turn, fresh["files"])
                save_state(active, turn)
                print(json.dumps({"decision": "block", "reason":
                    f"Cave received a newer homepage revision. Read ./{turn_folder(workspace, turn).name}/ "
                    f"and reapply the original request there, preserving the newer edits. Your previous "
                    f"attempt is in ./{folder.name}/. If the request is already fulfilled, leave the files unchanged."}))
                return
        except (ValueError, OSError) as e:
            mark_failed(root, config, turn)
            active.unlink()
            print(json.dumps({"systemMessage": f"Cave could not apply this turn: {e}. Edits kept in {workspace}."}))
            return
        active.unlink()
        if result["revision_id"] != turn["revision_id"]:
            print(json.dumps({"systemMessage": "Cave applied your homepage revision " + result["revision_id"]}))


def launch(origin):
    if not shutil.which("claude"):
        raise ValueError("Install Claude Code and sign in, then run this launcher again.")
    config = {"origin": app_origin(origin), "session": str(uuid.uuid4())}
    code = getpass.getpass("Cave pairing code: ").strip()
    config["token"] = post(config, "exchange", {"code": code}, retry=False)["token"]
    root = Path(tempfile.mkdtemp(prefix="cave-agent-")).resolve()
    workspace = root / "site"
    try:
        workspace.mkdir()
        save_state(root / "connection", config)
        command = shlex.join([sys.executable, str(Path(__file__).resolve()), "--hook", str(root)])
        settings = {"hooks": {name: [{"hooks": [{"type": "command", "command": command, "timeout": 55}]}]
                              for name in ("UserPromptSubmit", "Stop", "StopFailure")}}
        return subprocess.call(["claude", "--session-id", config["session"], "--settings", json.dumps(settings),
                                "--tools", "Read,Write,Edit,Glob,Grep", "--append-system-prompt",
                                "This is a Cave personal homepage session. Follow the per-turn folder supplied "
                                "by the Cave hook. Edit static HTML/CSS/JS/text files only when requested."], cwd=workspace)
    finally:
        if (root / "active").exists():
            mark_failed(root, config, read_state(root / "active"))
        (root / "connection").unlink(missing_ok=True)
        if (root / "keep-edits").exists():
            print(f"Local turn files kept in {workspace}", file=sys.stderr)
        else:
            shutil.rmtree(root)


if __name__ == "__main__":
    try:
        if len(sys.argv) == 3 and sys.argv[1] == "--hook":
            root = Path(sys.argv[2])
            event = json.load(sys.stdin)
            with (root / "hook.lock").open("a") as lock:
                fcntl.flock(lock, fcntl.LOCK_EX)
                hook(root, event)
        elif len(sys.argv) == 2:
            sys.exit(launch(sys.argv[1]))
        else:
            sys.exit("Usage: python3 cave-agent.py https://your-cave-site")
    except (ValueError, OSError, KeyError) as exc:
        print(f"Cave: {exc}", file=sys.stderr)
        sys.exit(2)
