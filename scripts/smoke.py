#!/usr/bin/env python3
"""Exercise Cave against a local fixture with Mailpit, a seeded admin and fake AI.

Creates unique users and publishes a smoke marker to the fixture's shared page.
Does not clear the inbox or reset the database.
"""

import argparse
import base64
import http.client
import http.cookiejar
import json
import re
import sys
import time
import uuid
from html.parser import HTMLParser
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, quote, urlencode, urlsplit, urlunsplit
from urllib.request import (
    HTTPCookieProcessor, HTTPRedirectHandler, ProxyHandler, Request, build_opener,
)

BOARD = "/shared/hacker-house"
CONFIRM = "/login/confirm"
SUBJECT = "Verify your Cave email"
RESET_SUBJECT = "Reset your Cave password"
RESET = "/forgot-password/reset"
PASSWORD = "Fixture cave test passphrase"
UUID = r"[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}"
TIMEOUT = 20


class SmokeFailure(Exception):
    pass


def check(condition, message):
    if not condition:
        raise SmokeFailure(message)


def one(items, description):
    check(len(items) == 1, f"expected one {description}, found {len(items)}")
    return items[0]


def local_origin(value):
    try:
        url = urlsplit(value)
        port = url.port
    except ValueError as exc:
        raise argparse.ArgumentTypeError("invalid local HTTP origin") from exc
    if (url.scheme not in ("http", "https") or url.hostname not in ("localhost", "127.0.0.1")
            or url.username is not None or url.path not in ("", "/")
            or "?" in value or "#" in value or port == 0):
        raise argparse.ArgumentTypeError("use a localhost or 127.0.0.1 HTTP(S) origin")
    default = 443 if url.scheme == "https" else 80
    return f"{url.scheme}://{url.hostname}" + (f":{port}" if port and port != default else "")


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class HTTP:
    def __init__(self, origin, *, session=False):
        self.origin = origin
        self.cookies = http.cookiejar.CookieJar() if session else None
        handlers = [ProxyHandler({}), NoRedirect()]
        if self.cookies is not None:
            handlers.append(HTTPCookieProcessor(self.cookies))
        self.opener = build_opener(*handlers)

    def local_path(self, absolute):
        url = urlsplit(absolute)
        check(f"{url.scheme}://{url.netloc}" == self.origin and
              (not url.fragment or re.fullmatch(r"cave-storage=[a-f0-9]{32}", url.fragment)),
              f"expected an absolute link on {self.origin}")
        return urlunsplit(("", "", url.path, url.query, ""))

    def open(self, path, status=200, *, form=None, payload=None, origin=True, token=None, upload=None):
        url = urlsplit(path)
        check(path.startswith("/") and not url.netloc and not url.scheme and not url.fragment,
              "expected a local route")
        data, headers = None, {}
        if form is not None:
            data = urlencode(form).encode()
        if payload is not None:
            data = json.dumps(payload).encode()
            headers.update({"Content-Type": "application/json", "Accept": "text/event-stream"})
        if upload is not None:
            boundary = uuid.uuid4().hex
            filename, mime, body = upload
            fields = [f'--{boundary}\r\nContent-Disposition: form-data; name="{key}"\r\n\r\n{value}\r\n'
                      for key, value in form.items()]
            fields.append(f'--{boundary}\r\nContent-Disposition: form-data; name="image"; filename="{filename}"\r\n'
                          f'Content-Type: {mime}\r\n\r\n')
            data = "".join(fields).encode() + body + f"\r\n--{boundary}--\r\n".encode()
            headers["Content-Type"] = f"multipart/form-data; boundary={boundary}"
        if data is not None and origin:
            headers["Origin"] = self.origin
        if token is not None:
            headers["Authorization"] = "Bearer " + token
        req = Request(self.origin + path, data, headers)
        route = url.path if not url.path.startswith("/p/") else "/p/<grant>/"
        request_label = f"{req.get_method()} {self.origin}{route}"
        try:
            reply = self.opener.open(req, timeout=TIMEOUT)
        except HTTPError as exc:
            reply = exc  # Inspect errors and redirects without following them.
        except URLError as exc:
            raise SmokeFailure(f"{request_label}: {exc.reason}") from None
        if reply.code != status:
            reply.close()
            raise SmokeFailure(f"{request_label}: expected HTTP {status}, got {reply.code}")
        return reply

    def get(self, path, status=200):
        with self.open(path, status) as reply:
            return reply.read()

    def post(self, path, form, status=303, *, location=None, origin=True):
        with self.open(path, status, form=form, origin=origin) as reply:
            target = reply.headers.get("Location", "")
            if location is not None:
                check(target == location, f"POST {path}: expected redirect to {location}")
            return target

    def page(self, path):
        return Markup(self.get(path))


class Markup(HTMLParser):
    def __init__(self, body):
        super().__init__()
        self.text = body.decode()
        self.tags = []
        self.links = []
        self.form_fields = {}
        self.active_form = None
        self.anchor = None
        self.feed(self.text)
        self.close()

    def handle_starttag(self, tag, attrs):
        attrs = dict(attrs)
        self.tags.append((tag, attrs))
        if tag == "form":
            self.active_form = {}
            self.form_fields.setdefault(attrs.get("action"), []).append(self.active_form)
        if tag == "input" and self.active_form is not None and attrs.get("type") == "hidden":
            self.active_form[attrs["name"]] = attrs["value"]
        if tag == "a" and "href" in attrs:
            self.anchor = (attrs["href"], [])

    def handle_data(self, data):
        if self.anchor is not None:
            self.anchor[1].append(data)

    def handle_endtag(self, tag):
        if tag == "form":
            self.active_form = None
        if tag == "a" and self.anchor is not None:
            href, text = self.anchor
            self.links.append((" ".join("".join(text).split()), href))
            self.anchor = None

    def attrs(self, tag, **match):
        return [attrs for name, attrs in self.tags if name == tag
                and all(attrs.get(k) == v for k, v in match.items())]

    def attr(self, tag, key, **match):
        values = [attrs[key] for attrs in self.attrs(tag, **match) if key in attrs]
        return one(values, f"<{tag}> {key} matching {match}")

    def link(self, label):
        return one([href for text, href in self.links if text == label], f"link {label!r}")


class Mailpit:
    def __init__(self, http):
        self.http = http

    @staticmethod
    def addressed(message, recipient, subject=SUBJECT):
        return message.get("Subject") == subject and any(
            address.get("Address", "").lower() == recipient for address in message.get("To") or []
        )

    def ids(self, recipient, subject=SUBJECT):
        path = "/api/v1/search?" + urlencode({"query": f"to:{recipient}", "limit": 50})
        messages = json.loads(self.http.get(path)).get("messages") or []
        return [message["ID"] for message in messages if self.addressed(message, recipient, subject)]

    def message_link(self, recipient, old_ids, subject=SUBJECT):
        deadline = time.monotonic() + TIMEOUT
        while time.monotonic() < deadline:
            for message_id in self.ids(recipient, subject):
                if message_id not in old_ids:
                    path = "/api/v1/message/" + quote(message_id, safe="")
                    message = json.loads(self.http.get(path))
                    check(message.get("ID") == message_id and self.addressed(message, recipient, subject),
                          "Mailpit message does not match the requested ID and recipient")
                    links = [line.strip() for line in message.get("Text", "").splitlines()
                             if line.startswith(("http://", "https://"))]
                    return one(links, "account link in Mailpit message")
            time.sleep(0.25)
        raise SmokeFailure(f"no new Cave login email for {recipient}; check the Mailpit SMTP fixture")


def email_proof(app, mailpit, email, *, reset=False):
    request, confirm, subject = ("/forgot-password", RESET, RESET_SUBJECT) if reset else ("/signup", CONFIRM, SUBJECT)
    old_ids = set(mailpit.ids(email, subject))
    app.post(request, {"email": email}, 200)
    path = app.local_path(mailpit.message_link(email, old_ids, subject))
    url = urlsplit(path)
    check(url.path == confirm, "unexpected email link route")
    markup = app.page(path)
    token = markup.attr("input", "value", name="token", type="hidden")
    check(token and parse_qs(url.query).get("token") == [token] and email in markup.text,
          "confirmation did not show the requested account and token")
    assert_login_redirect(app, "/personal")  # The GET alone must not sign in.
    form = {"token": token}
    if reset:
        form["password"] = PASSWORD
    app.post(confirm, form, 403, origin=False)
    app.post(confirm, form, location="/login?password=set" if reset else "/enter")
    replay = HTTP(app.origin, session=True)
    replay.post(confirm, form, 400)
    assert_login_redirect(replay, "/personal")
    if reset:
        assert_login_redirect(app, "/personal")


def login(app, email, destination="/personal"):
    app.post("/login", {"email": email, "password": PASSWORD}, location=destination)


def project_api(account):
    page_id = account.page(BOARD).attr("iframe", "data-post-page", **{"data-cave-preview": None})
    check(re.fullmatch(UUID, page_id or ""), "missing project page ID")
    return f"/api/pages/{page_id}/posts/projects"


def project_flow(guest, admin, author, other, preview, label):
    endpoint = project_api(guest)
    dataset = "/live/hacker-house/.cave/data/posts/projects"
    content = {"title": f"{label} original", "body": f"{label} description",
               "fields": {"needs": f"{label} help", "contact": f"https://example.test/{label.split()[-1]}"}}

    def action(account, command, status=200):
        with account.open(endpoint + "/prepare", status, payload=command) as reply:
            if status != 200:
                return None
            prepared = json.load(reply)
        with account.open(endpoint + "/commit", payload=prepared["payload"]) as reply:
            return json.load(reply)["id"]

    def current(project):
        return next((post for post in json.loads(preview.get(dataset))["items"] if post["id"] == project), None)

    publish = {"action": "publish", "content": content}
    action(guest, publish, 401)
    project = action(author, publish)
    post = current(project)
    alias = author.page("/personal/settings").attr("input", "value", name="alias")
    check(post and all(post[key] == value for key, value in content.items()) and post["alias"] == alias,
          "new project was not public with the expected author and content")
    check(content["title"] not in guest.page("/directory").text, "project posts belong on the board, not in Communities")
    updated = dict(content, title=f"{label} edited")
    edit = {"action": "edit", "id": project, "content": updated}
    action(other, edit, 403)
    action(admin, edit, 403)  # Moderation is not ownership.
    action(author, edit)
    check(current(project)["title"] == updated["title"], "project edit was not public immediately")
    hide = {"action": "hide", "id": project}
    action(other, hide, 403)
    action(admin, hide)
    check(current(project) is None, "hidden project is still public")


def new_thread(app, page, canvas):
    path = app.post(page + "/threads", {})
    target = urlsplit(path)
    query = parse_qs(target.query)
    thread = one(query.get("thread", []), "chat thread")
    check(target.path == canvas and query.get("view") == ["draft"] and re.fullmatch(UUID, thread),
          "new chat did not return to its draft")
    return "/threads/" + thread, path


def preview_bytes(preview, link, page_id, revision_id=None):
    path = preview.local_path(link)
    match = re.fullmatch(rf"/p/({UUID})\.({UUID})\.\d+\.[A-Za-z0-9_-]+/index\.html", path)
    check(match and match[1] == page_id and (revision_id is None or match[2] == revision_id),
          "preview grant is not scoped to the expected page and revision")
    return preview.get(path)


HOME_DRAFT = "/personal?view=draft"


def api_key_flow(guest, author, email):
    path = "/personal/openai-key"
    key = "sk-proj-fixture-not-a-live-key"
    settings = "/personal/ai-settings"
    initial = author.page(HOME_DRAFT)
    assert_login_redirect(guest, settings)
    check(not initial.attrs("input", name="api_key") and author.page(settings).attrs("input", type="password", name="api_key"),
          "masked API key field should appear only on the settings tab")
    run = one([item["action"] for item in initial.attrs("form", method="post")
               if item.get("action", "").endswith("/run")], "homepage chat form")
    guest.post(path, {"api_key": key}, 401)
    author.post(path, {"api_key": key}, 403, origin=False)
    author.post(path, {"api_key": key}, location=settings)
    active = author.page(HOME_DRAFT)
    first = active.attr("form", "data-ai-selection", action=run)
    check(first and first != "default" and key not in active.text
          and "Provider: Your OpenAI API key" in active.text, "key selection missing or credential rendered")
    same_user = HTTP(author.origin, session=True)
    login(same_user, email)
    check(same_user.page(HOME_DRAFT).attr("form", "data-ai-selection", action=run) == "default",
          "another login to the same account inherited the key")
    author.post(path, {"api_key": key + "-replacement"}, location=settings)
    active = author.page(HOME_DRAFT)
    second = active.attr("form", "data-ai-selection", action=run)
    check(second and second != first and key not in active.text, "replacement did not change the selection")
    author.post(path + "/remove", {}, location=settings)
    check(author.page(HOME_DRAFT).attr("form", "data-ai-selection", action=run) == "default",
          "key removal left an active key")
    same_user.post(path, {"api_key": key}, location=settings)
    same_user.post("/logout", {}, location="/")
    assert_login_redirect(same_user, "/personal")
    login(same_user, email)
    check(same_user.page(HOME_DRAFT).attr("form", "data-ai-selection", action=run) == "default",
          "key survived sign out and sign in")


def private_flow(guest, admin, author, other, preview, label):
    personal = author.page(HOME_DRAFT)
    links = personal.link("Links")
    assert_login_redirect(guest, links)
    check('class="personal-main"' in personal.text and 'id="homepage-links"' not in personal.text,
          "my page should show the full-page canvas, not the links list")
    check(author.page(links).link("Browse Communities") == "/directory",
          "the Links tab is missing the Communities shortcut")
    check(author.page("/directory").link("Hacker House") == BOARD,
          "Communities is missing the shared-page link")
    dock = one(personal.attrs("details", **{"class": "chat-dock"}), "floating chat panel")
    check("open" in dock, "chat panel did not open automatically")
    run = one([attrs["action"] for attrs in personal.attrs("form", method="post")
               if re.fullmatch(f"/threads/{UUID}/run", attrs.get("action", ""))], "ready homepage chat form")
    check(run in author.page(HOME_DRAFT).text, "homepage did not reuse its chat")
    published = author.page("/personal")
    check(published.link("Edit draft") == HOME_DRAFT and personal.link("View published page") == "/personal" and
          not any("data-draft-frame" in attrs for attrs in published.attrs("iframe")), "My Home should open on the public view")
    page = one([action.removesuffix("/draft/apply?from=home") for action in personal.form_fields
                if re.fullmatch(f"/pages/{UUID}/draft/apply\\?from=home", action or "")], "personal page")
    editor = page + "/editor"
    assert_login_redirect(guest, editor)
    for visitor in (other, admin):
        visitor.get(editor, 404)
        visitor.post(page + "/threads", {}, 404)
    link = personal.attr("iframe", "src", title="Your private page preview")
    request = Request(link)
    author.cookies.add_cookie_header(request)
    check(request.get_header("Cookie") is None, "app session cookie would be sent to preview")
    preview_bytes(preview, link, editor.split("/")[2])
    with author.open(editor, 303) as response:
        check(response.headers['Location'] == HOME_DRAFT, "old editor link did not open the private draft")
    thread = run.removesuffix("/run")
    assert_login_redirect(guest, thread)
    assert_thread_denied(other, thread)
    other.get(HOME_DRAFT + "&thread=" + thread.split("/")[2], 404)
    head, body = run_chat(author, preview, thread, page.split("/")[2], f"{label} personal edit")
    action = page + "/draft/apply?from=home"
    fields = revision_form(author.page(HOME_DRAFT), action)
    check(fields["head_id"] == head and fields["base_id"] != head, "personal homepage did not show its draft")
    after = author.post(action, fields)
    check(urlsplit(after).path == "/personal" and parse_qs(urlsplit(after).query).get("notice") == ["applied"],
          "applying personal draft did not return to homepage")
    applied = author.page(after)
    check(revision_form(applied, action)["base_id"] == head and "Saved privately. Your public homepage did not change." in applied.text,
          "applied private draft is not live or the save notice is missing")
    check(preview_bytes(preview, applied.attr("iframe", "src", title="Your private page preview"), page.split("/")[2], head) == body,
          "personal apply did not preserve the reviewed draft")


PNG = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+aD1sAAAAASUVORK5CYII=")


def upload_image(app, preview, editor, action, title, *, check_invalid=False):
    before = app.page(editor)
    expected = {name: before.attr("input", "value", type="hidden", name=name)
                for name in ("expected_base", "expected_head")}
    old_scope = preview.local_path(before.attr("iframe", "src", title=title)).removesuffix("index.html")
    if check_invalid:
        app.open(action, 400, form=expected, upload=("fake.png", "image/png", b"<svg/>")).close()
    with app.open(action, 303, form=expected, upload=("picture.png", "image/png", PNG)) as reply:
        after = app.page(reply.headers["Location"])
    names = re.findall(r"<code>(images/[A-Z2-7]{26}\.png)</code>", after.text)
    img = one(sorted(set(names) - set(re.findall(r"images/[A-Z2-7]{26}\.png", before.text))), "uploaded path")
    frame = preview.local_path(after.attr("iframe", "src", title=title))
    scope = frame.removesuffix("index.html")
    preview.get(old_scope + img, 404)
    with preview.open(frame) as reply:
        policy = reply.headers["Content-Security-Policy"]
    sources = policy.partition("; img-src ")[2].split(";", 1)[0].split()
    check(sources == [preview.origin + scope + "images/", "https:"], "incorrect image CSP sources")
    with preview.open(scope + img) as reply:
        check(reply.headers.get_content_type() == "image/png" and reply.read() == PNG, "wrong image content")
    app.open(action, 409, form=expected, upload=("stale.png", "image/png", PNG)).close()
    return img


def local_agent_flow(guest, author, other, preview, email):
    def call(client, route, payload, status=200, token=None):
        with client.open(route, status, payload=payload, token=token) as reply:
            if status == 200:
                return json.load(reply)

    home = author.page(HOME_DRAFT)
    settings = author.page("/personal/ai-settings")
    check(settings.attr("div", "data-agent-origin", **{"class": "agent-settings"}) == author.origin,
          "agent handoff would use the wrong site")
    check(any("data-agent-instructions" in attrs and "readonly" in attrs for attrs in settings.attrs("textarea")),
          "agent instructions are missing the manual copy field")
    guide = guest.get("/static/cave-agent.md").decode()
    check(all(path in guide for path in ("/api/agent/exchange", "/api/agent/messages", "/api/agent/finish", "/api/agent/rebase")),
          "agent protocol guide is incomplete")
    page = preview.local_path(home.attr("iframe", "src", title="Your private page preview")).split("/")[2].split(".")[0]
    other_home = other.page(HOME_DRAFT)
    old_other = other_home.attr("div", "data-head", **{"class": "personal-workspace"})
    cursor = home.attr("div", "data-agent-cursor", **{"class": "personal-workspace"})
    call(guest, "/personal/agent/pair", {}, 401)
    pair = call(author, "/personal/agent/pair", {})
    token = call(guest, "/api/agent/exchange", pair)["token"]
    call(guest, "/api/agent/exchange", pair, 401)
    msg, finish = "/api/agent/messages", "/api/agent/finish"
    first = {"turn_id": str(uuid.uuid4()), "prompt": "Edit the heading"}
    call(author, msg, first, 401)  # A browser session is not an agent credential.
    baseline = call(guest, msg, first, token=token)
    check(call(guest, msg, first, token=token) == baseline, "retried prompt changed its snapshot")
    call(guest, msg, dict(first, prompt="different"), 409, token)
    late = dict(first, turn_id=str(uuid.uuid4()))
    call(guest, msg, late, token=token)
    files = dict(baseline["files"], **{"index.html": "<h1>Cave agent smoke</h1>"})
    edit = dict(baseline, turn_id=first["turn_id"], files=files)
    rev = call(guest, finish, edit, token=token)["revision_id"]
    check(call(guest, finish, edit, token=token)["revision_id"] == rev, "retried edit created a revision")
    call(guest, finish, dict(edit, turn_id=late["turn_id"]), 409, token)
    call(guest, finish, dict(edit, files=baseline["files"]), 409, token)
    current = author.page(HOME_DRAFT)
    frame = current.attr("iframe", "src", title="Your private page preview")
    check(preview_bytes(preview, frame, page, rev) == files["index.html"].encode(), "agent did not update the draft preview")
    action = f"/pages/{page}/draft/apply?from=home"
    form = revision_form(current, action)
    check(form["base_id"] == baseline["revision_id"] and form["head_id"] == rev,
          "local agent unexpectedly applied the draft")
    check(other.page(HOME_DRAFT).attr("div", "data-head", **{"class": "personal-workspace"}) == old_other,
          "local agent affected a different user's homepage")
    # Replay the events that happened while this browser was disconnected.
    with author.open("/personal/agent/events?after=" + cursor) as stream:
        for kind in ("message", "message", "draft_updated"):
            lines = []
            while True:
                line = stream.readline()
                check(line, "agent event stream ended early")
                if not line.strip():
                    break
                lines.append(line)
            data = json.loads(one([l[6:] for l in lines if l.startswith(b"data: ")], "agent event"))
            check(data["kind"] == kind and data["revision_id"] == rev, "incorrect replay of agent events")
    # Re-read the current draft in the same turn; retries still see the original snapshot.
    fresh = call(guest, "/api/agent/rebase", {"turn_id": late["turn_id"]}, token=token)
    check(fresh["files"] == files and fresh["revision_id"] == rev, "rebase did not read the current draft files")
    check(call(guest, msg, late, token=token) == baseline, "rebase changed the original prompt receipt")
    done = call(guest, finish, dict(fresh, turn_id=late["turn_id"]), token=token)
    check(done["revision_id"] == rev, "rebase re-published identical files")
    # A pure conversation finishes without a new revision.
    plain = dict(first, turn_id=str(uuid.uuid4()), prompt="What color is the page?")
    snapshot = call(guest, msg, plain, token=token)
    done = call(guest, finish, dict(snapshot, turn_id=plain["turn_id"]), token=token)
    check(done["revision_id"] == rev, "pure chat created a revision")
    applied = author.page(author.post(action, form))
    check(revision_form(applied, action)["base_id"] == rev, "manual Apply did not advance the saved page")
    img = upload_image(author, preview, HOME_DRAFT, f"/pages/{page}/images?from=home", "Your private page preview", check_invalid=True)
    other_frame = preview.local_path(other_home.attr("iframe", "src", title="Your private page preview")).removesuffix("index.html")
    preview.get(other_frame + img, 404)
    # Make an unapplied browser draft after the agent opened its turn.
    pending = dict(first, turn_id=str(uuid.uuid4()))
    snapshot = call(guest, msg, pending, token=token)
    check(snapshot.get("image_paths") == [img], "agent did not see the uploaded image in the same draft")
    run = one([f["action"] for f in current.attrs("form", method="post")
               if re.fullmatch(f"/threads/{UUID}/run", f.get("action", ""))], "homepage chat")
    head, _ = run_chat(author, preview, run.removesuffix("/run"), page, "Keep my browser draft")
    frame = author.page(HOME_DRAFT).attr("iframe", "src", title="Your private page preview")
    check(preview.get(preview.local_path(frame).removesuffix("index.html") + img) == PNG, "browser edit dropped the uploaded image")
    call(guest, finish, dict(snapshot, turn_id=pending["turn_id"], files=baseline["files"]), 409, token)
    check(author.page(HOME_DRAFT).attr("div", "data-head", **{"class": "personal-workspace"}) == head,
          "conflicting agent commit displaced a browser draft")
    fresh = call(guest, "/api/agent/rebase", {"turn_id": pending["turn_id"]}, token=token)
    check(fresh["revision_id"] == head, "agent did not rebase on the newer browser draft")
    call(guest, finish, {"turn_id": pending["turn_id"], "revision_id": head, "failed": True}, token=token)
    call(guest, finish, dict(fresh, turn_id=pending["turn_id"]), 409, token)
    author.post("/logout", {}, location="/")
    assert_login_redirect(author, "/personal")
    check(call(guest, msg, first, token=token) == baseline, "sign-out revoked the agent pairing")
    login(author, email)
    check("Connected until" in author.page("/personal/ai-settings").text, "pairing status missing after sign-in")
    call(author, "/personal/agent/disconnect", {}, 204)
    call(guest, msg, first, 401, token)


def assert_login_redirect(guest, path):
    with guest.open(path, 303) as reply:
        check(reply.headers.get("Location") == "/login", "private route should redirect a guest to login")


def enter_member(app, mailpit, admin, email, *, require_approval, verify=False):
    email_proof(app, mailpit, email)
    if verify:
        with app.open("/personal", 303) as reply:
            check(reply.headers.get("Location") == "/enter", "new user reached My Home before approval")
        app.post("/forum/posts", {"title": "Not yet", "body": "Not yet"}, 403)
        with app.open(project_api(app) + "/prepare", 403, payload={"action": "publish"}):
            pass
        check(not app.page("/forum").attrs("form", action="/forum/posts"), "applicant can only read Forum")
    intro = "Smoke entry check <b>plain text</b>."
    fields = {"alias": "Smoke member", "intro": intro, "password": PASSWORD}
    form = app.page("/enter")
    check(form.attrs("textarea", name="intro") and ">Enter</button>" in form.text, "missing Enter form")
    check(("A root admin will review" in form.text) == require_approval, "wrong review instructions")
    if verify:
        app.post("/enter", {"alias": "Smoke member", "intro": ""}, 400)
    subject = "You’re approved to enter Cave"
    public = HTTP(app.origin)
    if require_approval:
        app.post("/enter", fields, location="/enter")
        check("Your application is pending" in app.page("/enter").text, "pending status not visible")
        with app.open("/admin/entry", 303) as reply:
            check(reply.headers.get("Location") == "/enter", "applicant reached the private queue")
        queue = admin.page("/admin/entry")
        path = re.search(rf"{re.escape(email)}</p>[^<]*<p class=\"plain\">[^<]*</p>\s*<form[^>]*action=\"(/admin/entry/{UUID})\"", queue.text)
        check(path and "&lt;b&gt;plain text&lt;/b&gt;" in queue.text, "application missing or not escaped")
        public.get("/members/" + path[1].rsplit("/", 1)[-1], 404)
        admin.post(path[1], {"action": "approve"}, location="/admin/entry?result=mail-sent")
        check(app.local_path(mailpit.message_link(email, set(), subject)) == "/personal", "approval email points to the wrong page")
        if verify:
            admin.post(path[1], {"action": "approve"}, 409)
            check(len(mailpit.ids(email, subject)) == 1, "approval replay sent another email")
        app.post(path[1], {"action": "retry"}, 403)
    else:
        app.post("/enter", fields, location="/personal")
        app.post("/enter", fields, location="/personal")
        check(email not in admin.page("/admin/entry").text and not mailpit.ids(email, subject),
              "auto-admission should not queue a review or send approval mail")
    home = app.page(HOME_DRAFT)
    profile = home.link("Smoke member")
    check(re.fullmatch(rf"/members/{UUID}", profile), "My Home is missing the member profile link")
    body = public.page(profile)
    check("About me" in body.text and "&lt;b&gt;plain text&lt;/b&gt;" in body.text, "Public About me is missing or not escaped")
    check("Smoke member" in body.text and email not in body.text and not body.attrs("iframe"),
          "public profile is missing the alias or exposing private data")


def assert_thread_denied(other, thread):
    other.get(thread, 404)
    with other.open(thread + "/run", 404, payload={"prompt": "Smoke access check"}):
        pass


def sse_events(reply):
    name, data = "", []
    for raw_line in reply:
        line = raw_line.decode().rstrip("\r\n")
        if not line:
            if data:
                yield name, "\n".join(data)
            name, data = "", []
        else:
            key, _, value = line.partition(":")
            if key == "event":
                name = value.removeprefix(" ")
            if key == "data":
                data.append(value.removeprefix(" "))
    check(not data, "SSE ended with an incomplete event")


def run_chat(app, preview, thread, page_id, prompt):
    revision, body = None, None
    text_seen, usage_seen, apply_seen, done = False, False, False, False
    cum_new = 0
    with app.open(thread + "/run", payload={"prompt": prompt}) as reply:
        check(reply.headers.get_content_type() == "text/event-stream", "chat did not return SSE")
        for event, raw in sse_events(reply):
            check(not done, "received an SSE event after done")
            if event in ("error", "text_delta", "preview_updated", "usage", "activity"):
                data = json.loads(raw)
                check(isinstance(data, dict), f"invalid {event} payload")
            if event == "error":
                raise SmokeFailure(f"chat returned an error: {data.get('message', 'no message')}")
            if event == "text_delta":
                text = data.get("text")
                text_seen |= isinstance(text, str) and bool(text)
            elif event == "usage":
                check(all(isinstance(data.get(k), int) and data[k] >= 0 for k in ("input", "cached", "cum_new")), "invalid usage counts")
                cum_new += data["input"] - data["cached"]
                check(data["cum_new"] == cum_new, "cumnew did not add up across this send's model calls")
                usage_seen = True
            elif event == "activity":
                apply_seen |= data.get("tool") == "apply" and data.get("state") == "start"
            elif event == "preview_updated":
                check(apply_seen, "preview updated without edit activity")
                check(revision is None, "fake AI sent more than one draft update for a single edit")
                revision, link = data.get("revision_id"), data.get("url")
                check(isinstance(revision, str) and re.fullmatch(UUID, revision) and isinstance(link, str) and link,
                      "SSE draft update lacks a revision or preview link")
                # Check the committed snapshot as soon as the event is delivered.
                body = preview_bytes(preview, link, page_id, revision)
                check(prompt.encode() in body, "SSE grant did not serve the fake AI edit")
            elif event == "done":
                check(revision is not None and text_seen, "SSE done arrived before the draft update or chat text")
                check(usage_seen, "SSE done arrived without recorded token usage")
                done = True
    check(done, "SSE ended without done")
    with app.open(thread, 303) as redirect:
        chat = redirect.headers["Location"]
    check(prompt in app.page(chat).text, "chat transcript did not persist the prompt")
    return revision, body


def revision_form(markup, action):
    state = one([attrs for attrs in markup.attrs("div", **{"x-data": "caveEditor"}) if "data-head" in attrs], "editor state")
    form = one(markup.form_fields.get(action, []), f"form for {action}")
    check(all(re.fullmatch(UUID, form.get(name, "")) for name in ("base_id", "head_id"))
          and (form["base_id"], form["head_id"]) == (state.get("data-base"), state.get("data-head")),
          "editor state and revision form disagree")
    return form


def restart_draft(app, editor, page, *, live=None):
    markup = app.page(editor)
    state = one([attrs for attrs in markup.attrs("div", **{"x-data": "caveEditor"}) if "data-head" in attrs], "editor state")
    if state.get("data-stale") != "true":
        check(live is None, "expected the draft to be stale after publication")
        return
    action = page + "/draft/restart?from=board"
    form = revision_form(markup, action)
    after = app.post(action, dict(form, confirmation="discard"))
    query = parse_qs(urlsplit(after).query)
    check(urlsplit(after).path == urlsplit(editor).path and query.get("view") == ["draft"] and
          query.get("notice") == ["restarted"], "discard did not return to the draft")
    form = revision_form(app.page(editor), page + "/draft/submit?from=board")
    check(form["base_id"] == form["head_id"] and (live is None or form["base_id"] == live),
          "restarted draft is not pinned to the latest live revision")


def submit(app, thread, editor, page, revision):
    action = page + "/draft/submit?from=board"
    form = revision_form(app.page(editor), action)
    check(form["head_id"] == revision and form.get("thread_id") == thread.split("/")[2],
          "editor did not select the streamed draft head and active thread")
    app.post(action, form, location=editor + "&notice=submitted")
    return form["base_id"]


def proposal_flow(guest, admin, author, other, preview, live_url, label):
    board = author.page(BOARD)
    editor = board.link("Edit draft")
    check(editor == BOARD + "?view=draft" and not any("data-draft-frame" in attrs for attrs in board.attrs("iframe")),
          "community should open on the public view")
    page = board.link("Proposals").removesuffix("/proposals")
    page_id = page.split("/")[2]
    proposals = page + "/proposals"
    check(guest.page(proposals).attrs("h1"), "proposals should be public")
    pinned = preview.local_path(live_url)
    live = "/live/hacker-house/"
    before = preview.get(live)
    check(preview.get(pinned) == before, "public canvas is not pinned to the current live revision")
    restart_draft(author, editor, page)
    thread, chat_editor = new_thread(author, page, BOARD)
    assert_thread_denied(other, thread)

    first = f"{label} candidate one"
    second = f"{label} candidate two"
    head1, body1 = run_chat(author, preview, thread, page_id, first)
    base = submit(author, thread, chat_editor, page, head1)
    check(preview.get(live) == before, "submitting the first candidate changed the live page")
    review_url = admin.page(BOARD).link(f"Review revision {head1}")
    check(re.fullmatch(f"{proposals}/{UUID}", urlsplit(review_url).path)
          and parse_qs(urlsplit(review_url).query).get("from") == ["board"], "invalid proposal review link")
    approve = {"decision": "approve", "candidate_id": head1}
    check(not author.page(review_url).attrs("button", value="approve"), "only admins should see the proposal decision")
    author.post(review_url, approve, 403)
    review = admin.page(review_url)
    queue_return = review.link("Back to proposals")
    check(urlsplit(queue_return).path == BOARD and parse_qs(urlsplit(queue_return).query).get("panel") == ["admin"]
          and admin.page(queue_return).attrs("dialog", id="board-admin", **{"data-auto-open": None}),
          "review did not return to the Community Admin popup")
    check(first in review.text and second not in review.text and "index.html" in review.text,
          "review diff/source did not show the original submitted change")
    grant = review.attr("iframe", "src", title="Pinned proposal preview")
    check(preview_bytes(preview, grant, page_id, head1) == body1, "review preview is not the submitted snapshot")
    check(preview.get(live) == before, "review or denied approval changed the live page")

    head2, body2 = run_chat(author, preview, thread, page_id, second)
    check(head1 != head2 and body1 != body2 and first.encode() in body2, "second run did not extend the draft")
    check(submit(author, thread, chat_editor, page, head2) == base, "candidates did not share the same live base")
    check(admin.page(BOARD).link(f"Review revision {head2}") == review_url, "resubmitting created a second proposal")
    admin.post(review_url, approve, 409)
    check(preview.get(live) == before, "an old review published the new candidate")
    review = admin.page(review_url)
    grant = review.attr("iframe", "src", title="Pinned proposal preview")
    check(preview_bytes(preview, grant, page_id, head2) == body2, "updated review did not show the new snapshot")
    admin.post(review_url, dict(approve, candidate_id=head2), location=review_url)
    check(preview.get(live) == body2, "publication did not serve the updated candidate")
    form = revision_form(author.page(editor), page + "/draft/submit?from=board")
    check(form["base_id"] == form["head_id"] == head2, "the author's draft did not follow approval")
    img = upload_image(author, preview, editor, page + "/images?from=board", "Current draft preview")
    preview.get(live + img, 404)
    image_form = revision_form(author.page(editor), page + "/draft/submit?from=board")
    author.post(page + "/draft/submit?from=board", image_form)
    image_review = admin.page(proposals).link(f"Review revision {image_form['head_id']}")
    image_link = admin.page(image_review).link(img)
    check(preview.get(preview.local_path(image_link)) == PNG, "admin did not get the pinned image")
    preview.get(live + img, 404)
    check(image_review != urlsplit(review_url).path, "submitting after approval reused a closed proposal")
    admin.post(image_review, dict(approve, candidate_id=image_form["head_id"]), location=image_review)
    check(preview.get(live + img) == PNG, "shared image did not go live with approval")
    new_pin = preview.local_path(guest.page(BOARD).attr("iframe", "src", **{"data-cave-preview": None}))
    check(new_pin == live + image_form["head_id"] + "/" and preview.get(new_pin + img) == PNG,
          "public board did not switch to the new live revision")
    preview.get(pinned, 404)


def forum_flow(guest, admin, author, other, preview, label, author_email):
    forum = "/forum"
    settings = "/personal/settings"
    fields = {"title": f"{label} discussion", "body": "A <b>plain-text</b> forum post."}
    check(re.fullmatch(f"/live/forum/{UUID}/", preview.local_path(guest.page(forum).attr("iframe", "src"))),
          "forum is missing its shared document")
    preview.get("/live/forum/")
    assert_login_redirect(guest, settings)
    guest.post(settings, {"alias": "Guest"}, 401)
    guest.post(forum + "/posts", fields, 401)
    author.post(forum + "/posts", fields, 403, origin=False)
    author.post(forum + "/posts", dict(fields, title=" "), 400)
    thread = author.post(forum + "/posts", fields)
    check(re.fullmatch(f"{forum}/{UUID}", thread), "expected a public thread URL")
    check(guest.page(forum + "/discussions").link(fields["title"]) == thread, "new thread not visible in the public index")
    public = guest.page(thread)
    check("member-" in public.text and author_email not in public.text and "&lt;b&gt;plain-text&lt;/b&gt;" in public.text,
          "forum must use a generated alias and show post bodies as text")
    my_home = author.page(HOME_DRAFT)
    check(my_home.link("Settings") == settings, "My Home is missing the alias settings tab")
    check(author.page(settings).attrs("html", **{"class": "manual-page"}), "personal settings should use the manual theme")
    check(admin.page(BOARD).attrs("html", **{"class": "manual-page"}), "Hacker House should use the manual theme")
    check(my_home.attrs("html", **{"class": "manual-page"}) and my_home.attrs("iframe", **{"data-draft-frame": None}),
          "personal editing should use the manual theme and a draft preview")
    check(author.page(BOARD + "?view=draft").attrs("iframe", **{"data-draft-frame": None}), "community draft frame is missing")
    forum_draft = author.page(author.page(forum).link("Edit draft"))
    check(forum_draft.attrs("iframe", **{"data-draft-frame": None}) and forum_draft.link("View published page") == forum,
          "forum should use the same draft and published flow")
    for viewer, label_text in ((author, "Edit draft"), (admin, "Review page proposals")):
        markup = viewer.page(viewer.page(forum).link(label_text))
        check(markup.attrs("html", **{"class": "manual-page"}),
              "Forum's shared-page tools should use the manual theme")
    author.post(settings, {"alias": author_email, "about_me": ""}, 400)
    alias = "写作员-" + label.split()[-1]
    author.post(settings, {"alias": alias, "about_me": "Updated public bio"}, location=settings + "?saved=profile")
    author.post(settings, {}, 400)
    check("Updated public bio" in guest.page(guest.page(thread).link(alias)).text, "updated profile is not public via the forum byline")
    check(author.page(settings).attr("input", "value", name="alias") == alias and alias in guest.page(thread).text,
          "alias change was not persisted and applied to the existing byline")
    check("Review page proposals" in admin.page(forum).text and "Review page proposals" not in other.page(forum).text,
          "forum did not reuse admin permissions for shared-page revisions")

    reply = {"body": label + " reply"}
    guest.post(thread + "/comments", reply, 401)
    author.post(thread + "/comments", reply, location=thread + "#comments")
    public = guest.page(thread).text
    check(reply["body"] in public and public.count(alias) == 2 and author_email not in public,
          "the public reply must show the alias, not the sign-in address")
    hide_reply = one([attrs["action"] for attrs in admin.page(thread).attrs("form", method="post")
                      if re.fullmatch(f"{thread}/comments/{UUID}/hide", attrs.get("action", ""))], "comment moderation form")
    other.post(hide_reply, {}, 403)
    admin.post(hide_reply, {}, location=thread + "#comments")
    check(reply["body"] not in guest.page(thread).text, "hidden comment is still public")

    guest.post(thread + "/like", {"like": "yes"}, 401)
    for member in (author, author, other):
        member.post(thread + "/like", {"like": "yes"}, location=thread)
    check("Likes: 2" in guest.page(thread).text, "likes must count distinct accounts only")
    author.post(thread + "/like", {"like": "no"}, location=thread)
    check("Likes: 1" in guest.page(thread).text and "Unlike" in other.page(thread).text,
          "unlike must only remove the current user's like")
    other.post(thread + "/hide", {}, 403)
    admin.post(thread + "/hide", {}, location=forum)
    guest.get(thread, 404)
    check(fields["title"] not in guest.page(forum + "/discussions").text, "hidden post is still listed")
    author.post(thread + "/comments", reply, 404)
    author.post(thread + "/like", {"like": "yes"}, 404)

    # Exercise deletion separately from moderation, with dependent rows present.
    fields["title"] += " to delete"
    thread = author.post(forum + "/posts", fields)
    other.post(thread + "/comments", reply, location=thread + "#comments")
    other.post(thread + "/like", {"like": "yes"}, location=thread)
    delete = thread + "/delete"
    chinese_thread = author.page(thread + "?lang=zh-CN")
    check(author.page(thread + "?lang=en").attrs("form", action=delete, method="post")
          and "确认删除" in chinese_thread.text
          and chinese_thread.attrs("input", name="confirmation", value="delete")
          and not other.page(thread).attrs("form", action=delete)
          and not admin.page(thread).attrs("form", action=delete)
          and not guest.page(thread).attrs("form", action=delete), "only the author should see the delete form")
    confirmed = {"confirmation": "delete"}
    guest.post(delete, confirmed, 401)
    other.post(delete, confirmed, 404)
    admin.post(delete, confirmed, 404)
    author.post(delete, confirmed, 403, origin=False)
    author.post(delete, {}, 400)
    guest.get(thread)
    author.post(delete, confirmed, location=forum)
    guest.get(thread, 404)
    check(fields["title"] not in guest.page(forum + "/discussions").text, "deleted post is still listed")
    author.post(delete, confirmed, 404)


def smoke(app_url, preview_url, mailpit_url, admin_email, require_approval):
    guest, admin, author, other = [HTTP(app_url, session=True) for _ in range(4)]
    preview = HTTP(preview_url)
    mailpit = Mailpit(HTTP(mailpit_url))
    run_id = uuid.uuid4().hex[:12]
    label = f"Cave smoke {run_id}"
    print(f"{label}: public board", flush=True)
    landing = guest.page("/")
    check(any(text == "Sign in" and href == "/login" for text, href in landing.links)
          and not landing.attrs("details", **{"class": "chat-dock"}), "public landing is missing the sign-in flow")
    check(("Communities", "/directory") in landing.links and not landing.attrs("a", href=BOARD)
          and landing.link("Forum") == "/forum" and landing.link("Users") == "/users"
          and not landing.attrs("h2", id="recent-projects"),
          "landing should link directly to Forum, Users and Communities")
    for lang, home_label, communities_label, about_label in (
            ("zh-CN", "我的主页", "社区", "关于 Cave"), ("en", "My Home", "Communities", "About Cave")):
        directory = guest.page("/directory?lang=" + lang)
        header_html, content = directory.text.split('</header>', 1)
        header = Markup(header_html.encode())
        about_position = header.links.index((communities_label, "/directory")) + 1
        check(header.link(home_label) == "/personal" and not header.attrs("a", href=BOARD)
              and header.links[about_position] == (about_label, "/about")
              and header.links[about_position + 1][0] == "English",
              "About Cave should sit between Communities and the language switch")
        about = guest.page("/about?lang=" + lang)
        check(about.attrs("html", lang=lang, **{"class": "manual-page"})
              and about.attrs("a", href="/about", **{"aria-current": "page"})
              and re.search(r'<span lang="zh-CN">关于 Cave</span>\s*<span lang="en">About Cave</span>', about.text),
              "About Cave should use the manual theme with Chinese above English")
        check(re.search(r'<span lang="zh-CN">社区</span>\s*<span lang="en">Communities</span>', content),
              f"{lang}: expected Chinese above English in the directory title")
        check(Markup(content.encode()).links == [("Hacker House", BOARD)]
              and not directory.attrs("h2", id="recent-projects"),
              "Communities should only list community links")
    assert_login_redirect(guest, "/personal")
    board = guest.page(BOARD)
    live_url = board.attr("iframe", "src", **{"data-cave-preview": None})
    check(re.fullmatch(f"/live/hacker-house/{UUID}/", preview.local_path(live_url)), "wrong public preview route")
    check(b"data-project-board" in preview.get("/live/hacker-house/"), "editable canvas is missing its projects UI")
    guest.get(BOARD + "/projects", 404)

    print("  sign-in and replay (admin first)", flush=True)
    email_proof(admin, mailpit, admin_email, reset=True)
    login(admin, admin_email)
    admin_board = admin.page(BOARD)
    check(admin.page(HOME_DRAFT).link("Entry queue") == "/admin/entry", "root admin cannot find Entry queue in My Home")
    for page in (landing, admin_board, admin.page("/"), admin.page("/personal/settings"), admin.page("/about")):
        check(not page.attrs("a", href="/admin/entry"), "Entry queue link appeared outside root admin My Home")
    check(admin_board.attrs("dialog", id="board-admin") and not board.attrs("dialog", id="board-admin"),
          f"the seeded admin {admin_email} should have the Admin panel")
    admin_draft = admin.page(admin_board.link("Edit draft"))
    check(admin_draft.attrs("dialog", id="board-ai-settings") and not admin_board.attrs("dialog", id="board-ai-settings")
          and admin_draft.attrs("details", **{"class": "chat-dock", "open": None})
          and not board.attrs("details", **{"class": "chat-dock"}), "board chat and AI settings should only appear in draft view")
    author_email = f"smoke-author-{run_id}@cave.test"
    print("  Enter form, membership gate and public profile", flush=True)
    enter_member(author, mailpit, admin, author_email, require_approval=require_approval, verify=True)
    enter_member(other, mailpit, admin, f"smoke-other-{run_id}@cave.test", require_approval=require_approval)
    check(not author.page(HOME_DRAFT).attrs("a", href="/admin/entry"), "regular member can see Entry queue")
    author_board = author.page(author.page(BOARD).link("Edit draft"))
    check(author_board.attrs("details", **{"class": "chat-dock", "open": None})
          and author_board.attrs("dialog", id="board-ai-settings") and not author_board.attrs("dialog", id="board-admin"),
          "members should get the board chat and AI settings, but not the Admin panel")
    author.get("/admin/entry", 403)
    author.post("/personal/settings", {"alias": "", "about_me": ""}, location="/personal/settings?saved=profile")
    print("  forum public reading, aliases, likes, comments, and admin moderation", flush=True)
    forum_flow(guest, admin, author, other, preview, label, author_email)
    print("  OpenAI key session isolation, replacement and removal (no upstream calls)", flush=True)
    api_key_flow(guest, author, author_email)
    print("  project publish, edit, and moderation", flush=True)
    project_flow(guest, admin, author, other, preview, label)
    print("  personal page and chat privacy", flush=True)
    private_flow(guest, admin, author, other, preview, label)
    print("  local agent pairing, replay, manual Apply, conflicting edits, sign-out and revocation", flush=True)
    local_agent_flow(guest, author, other, preview, author_email)
    print("  SSE edits, pinned review, exact publication, and stale approval", flush=True)
    proposal_flow(guest, admin, author, other, preview, live_url, label)
    print("PASS: Cave fixture smoke", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.ArgumentDefaultsHelpFormatter)
    parser.add_argument("--app", "--app-url", type=local_origin, default="http://localhost:8080",
                        help="trusted Cave origin")
    parser.add_argument("--preview", "--preview-url", type=local_origin, default="http://127.0.0.1:8081",
                        help="isolated preview origin")
    parser.add_argument("--mailpit", "--mailpit-url", type=local_origin, default="http://localhost:8025",
                        help="Mailpit HTTP origin")
    parser.add_argument("--admin-email", default="admin@cave.test", help="seeded local fixture admin")
    parser.add_argument("--require-approval", action="store_true", help="expect CAVE_REQUIRE_APPROVAL=yes on the fixture")
    args = parser.parse_args()
    email = args.admin_email.strip().lower()
    if not re.fullmatch(r"[a-z0-9_.+%-]+@(?:[a-z0-9-]+\.)*(?:test|invalid|example|localhost)", email):
        parser.error("--admin-email must use a reserved fixture domain such as cave.test")
    if urlsplit(args.app).hostname == urlsplit(args.preview).hostname:
        parser.error("app and preview must use different hostnames for cookie isolation")
    try:
        smoke(args.app, args.preview, args.mailpit, email, args.require_approval)
    except (SmokeFailure, OSError, http.client.HTTPException, ValueError) as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
