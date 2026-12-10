#!/usr/bin/env python3
"""Connect a local Codex CLI or Claude Code session to one Cave draft."""
import argparse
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

MAX_MIB = 5
MAX_BYTES = MAX_MIB << 20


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
    return (len(name) <= 255 and (name == "boards.json" or name.endswith((".html", ".css", ".js", ".txt")))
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
                    raise ValueError(f"Draft exceeds the {MAX_MIB} MiB limit.")
                data = f.read(remaining + 1)
            remaining -= len(data)
            if remaining < 0:
                raise ValueError(f"Draft exceeds the {MAX_MIB} MiB limit.")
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
    if event.get("agent_id"):
        return
    codex = config.get("agent") == "codex"
    session = event["session_id"]
    if codex:
        if Path(event["cwd"]).resolve() != workspace:
            return
        # Codex allocates its own session ID. Bind the first main chat here.
        if config["session"] is None and kind == "UserPromptSubmit" and session:
            config["session"] = session
            save_state(root / "connection", config)
    if not session or session != config["session"]:
        return
    native_id = event["turn_id"] if codex else event.get("prompt_id")
    old = read_state(active) if active.exists() else None
    if kind == "UserPromptSubmit":
        if codex and old and old.get("continuation") == event["prompt"]:
            # Some Codex versions submit a Stop continuation as a new input.
            # It belongs to the original Cave turn, already checked out for retry.
            old["native_id"] = native_id
            save_state(active, old)
            print(f"Continue editing ./{turn_folder(workspace, old).name}/.")
            return
        if codex:
            turn_id = str(uuid.uuid5(uuid.NAMESPACE_URL, json.dumps([session, native_id, event["prompt"]])))
        else:
            turn_id = str(uuid.UUID(native_id)) if native_id else str(uuid.uuid4())
        snapshot = post(config, "messages", {"turn_id": turn_id, "prompt": event["prompt"]})
        turn = {"turn_id": turn_id, "revision_id": snapshot["revision_id"]}
        if codex:
            turn["native_id"] = native_id
        if old:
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
        print(f"For this request, the current Cave draft files are in ./{folder.name}/. "
              "Read and edit only that folder. Cave saves changed files as a draft when you finish.")
        print("index.html and its CSS/JS own the entire page body. To render live Cave data, load "
              '<script src="./.cave/data.js"></script> and call cave.data.list(dataset, {limit, cursor}); '
              "it returns {items, nextCursor}. Render user text with textContent. Available datasets: "
              + {"community": "page, projects, members", "personal": "page, bookmarks", "forum": "page, forum-posts"}
              .get(snapshot.get("page_kind"), "page") + ". See /help/agent for API fields. "
              "For bilingual pages, save English and Simplified Chinese copy in the draft. "
              "Select en or zh-CN with await cave.getLanguage(), not navigator.language. "
              "Do not translate live member content or call a translation service on page load. "
              "Use cave.open('members'/'forum') from a real click to open trusted Cave controls. "
              "Build post forms and menus with cave.posts.publish/edit/delete/hide from a click. "
              "Read the feed with cave.posts.list and controls with cave.posts.access; Cave confirms live writes and simulates drafts. "
              "Use projects or forum where available, or declare custom boards in root boards.json. "
              "See /static/cave-agent.md for the manifest and fields. The page cannot bypass write permissions.")
        if snapshot.get("image_paths"):
            print("Available uploaded image paths (reference them in HTML/CSS): " + ", ".join(snapshot["image_paths"]))
    elif kind in ("Stop", "StopFailure") and old:
        turn = old
        expected_id = turn.get("native_id", turn["turn_id"])
        continuing = codex and turn.get("rebased") and event.get("stop_hook_active")
        if native_id and native_id != expected_id and not continuing:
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
                # Continue the same chat turn from a fresh revision once.
                fresh = post(config, "rebase", {"turn_id": turn["turn_id"]})
                turn.update(revision_id=fresh["revision_id"], rebased=True)
                checkout(workspace, turn, fresh["files"])
                reason = (f"Cave received a newer draft revision. Read ./{turn_folder(workspace, turn).name}/ "
                          f"and reapply the original request there, preserving the newer edits. Your previous "
                          f"attempt is in ./{folder.name}/. If the request is already fulfilled, leave the files unchanged.")
                if fresh.get("image_paths"):
                    reason += " Available uploaded image paths: " + ", ".join(fresh["image_paths"])
                if codex:
                    turn["continuation"] = reason
                save_state(active, turn)
                print(json.dumps({"decision": "block", "reason": reason}))
                return
        except (ValueError, OSError) as e:
            mark_failed(root, config, turn)
            active.unlink()
            print(json.dumps({"systemMessage": f"Cave could not save this turn to the draft: {e}. Edits kept in {workspace}."}))
            return
        active.unlink()
        if result["revision_id"] != turn["revision_id"]:
            print(json.dumps({"systemMessage": "Cave saved a draft revision (review it in the browser): " + result["revision_id"]}))


def launch(origin, agent="claude"):
    name = "Codex CLI" if agent == "codex" else "Claude Code"
    if not shutil.which(agent):
        raise ValueError(f"Install {name} and sign in, then run this launcher again.")
    if agent == "codex":
        features = subprocess.run(["codex", "features", "list"], capture_output=True, text=True)
        if features.returncode or not re.search(r"^hooks\s", features.stdout, re.MULTILINE):
            raise ValueError("Use a Codex CLI release with /hooks support and try again.")
    config = {"origin": app_origin(origin), "agent": agent,
              "session": None if agent == "codex" else str(uuid.uuid4())}
    code = getpass.getpass("Cave pairing code: ").strip()
    config["token"] = post(config, "exchange", {"code": code}, retry=False)["token"]
    root = Path(tempfile.mkdtemp(prefix="cave-agent-")).resolve()
    workspace = root / "site"
    try:
        workspace.mkdir()
        save_state(root / "connection", config)
        command = shlex.join([sys.executable, str(Path(__file__).resolve()), "--hook", str(root)])
        if agent == "codex":
            # Session flags work in a new directory before it has any project config.
            # argv carries TOML strings directly. No shell interprets these overrides.
            handler = '[{hooks=[{type="command",timeout=55,command=' + json.dumps(command, ensure_ascii=False) + '}]}]'
            flags = []
            for event in ("UserPromptSubmit", "Stop"):
                flags.extend(["-c", f"hooks.{event}={handler}"])
            (workspace / "AGENTS.md").write_text(
                "This workspace edits a private Cave draft. Work only in the turn directory supplied "
                "by the Cave UserPromptSubmit hook. If no directory was supplied, ask the user to review "
                "the two Cave hooks in /hooks before editing. Edit the site only when requested.\n",
                encoding="utf-8")
            print("In Codex, trust this temporary workspace and review the Cave UserPromptSubmit and Stop "
                  "hooks in /hooks before sending your first message.", flush=True)
            return subprocess.call(["codex", "--enable", "hooks", "--sandbox", "workspace-write", *flags], cwd=workspace)
        settings = {"hooks": {name: [{"hooks": [{"type": "command", "command": command, "timeout": 55}]}]
                              for name in ("UserPromptSubmit", "Stop", "StopFailure")}}
        return subprocess.call(["claude", "--session-id", config["session"], "--settings", json.dumps(settings),
                                "--tools", "Read,Write,Edit,Glob,Grep", "--append-system-prompt",
                                "This session edits a private Cave draft. Follow the per-turn folder supplied "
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
        else:
            parser = argparse.ArgumentParser(description=__doc__)
            parser.add_argument("--agent", choices=("claude", "codex"), default="claude")
            parser.add_argument("origin", help="Cave origin shown in the page's AI settings")
            args = parser.parse_args()
            sys.exit(launch(args.origin, args.agent))
    except (ValueError, OSError, KeyError) as exc:
        print(f"Cave: {exc}", file=sys.stderr)
        sys.exit(2)
