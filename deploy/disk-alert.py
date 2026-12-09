#!/usr/bin/env python3
"""Send Cave disk alerts using the existing SMTP relay and root admin list."""

import argparse
import math
import os
from pathlib import Path
import smtplib
import ssl
import sys
import time
from email.message import EmailMessage

GIB = 1024 ** 3
REMINDER_SECONDS = 24 * 60 * 60


def disk_status(used_percent, available):
    if used_percent >= 90 or available < GIB:
        return "critical"
    if used_percent >= 80 or available < 3 * GIB:
        return "warning"
    return "ok"


def send(subject, text):
    host, port = os.environ["CAVE_SMTP_ADDR"].rsplit(":", 1)
    recipients = [address.strip() for address in os.environ["CAVE_ROOT_ADMIN_EMAILS"].split(",") if address.strip()]
    if os.environ.get("CAVE_SMTP_STARTTLS") != "true" or not recipients:
        raise ValueError("disk alerts require STARTTLS and a root admin recipient")
    message = EmailMessage()
    message["From"] = os.environ["CAVE_MAIL_FROM"]
    message["To"] = ", ".join(recipients)
    message["Subject"] = subject
    message.set_content(text)
    client = smtplib.SMTP(host, int(port), timeout=15)
    try:
        client.starttls(context=ssl.create_default_context())
        if user := os.environ.get("CAVE_SMTP_USER"):
            client.login(user, os.environ["CAVE_SMTP_PASSWORD"])
        refused = client.send_message(message, to_addrs=recipients)
        if refused:
            raise RuntimeError("not all disk alert recipients accepted")
    finally:
        # DATA acceptance, not QUIT, is what determines a successful send.
        client.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--check", action="store_true", help="Print disk status without sending or updating state")
    mode.add_argument("--test-email", action="store_true", help="Send a labeled test without updating alert state")
    args = parser.parse_args()
    fs = os.statvfs("/")
    available = fs.f_bavail * fs.f_frsize
    used = fs.f_blocks - fs.f_bfree
    used_percent = math.ceil(100 * used / (used + fs.f_bavail))
    status = disk_status(used_percent, available)
    text = f"Cave VPS root filesystem: {used_percent}% used, {available / GIB:.1f} GiB available."
    print(f"{status}: {text}", flush=True)
    if args.check:
        return
    if args.test_email:
        send("[Cave] Disk monitor test", text + "\n\nThis is a test of the disk alert, not a new incident.")
        print("Test alert accepted by SMTP relay")
        return

    state = Path(os.environ["STATE_DIRECTORY"]) / "last-alert"
    previous, sent = "ok", 0
    if state.exists():
        previous, stamp = state.read_text().split()
        sent = int(stamp)
    now = int(time.time())
    if status == previous and (status == "ok" or now - sent < REMINDER_SECONDS):
        return
    send(f"[Cave] Disk {status if status != 'ok' else 'recovered'}", text)
    pending = state.with_suffix(".new")
    pending.write_text(f"{status} {now}\n")
    pending.replace(state)
    print("Disk alert accepted by SMTP relay")


if __name__ == "__main__":
    try:
        main()
    except Exception as err:
        # SMTP errors can contain addresses or relay details. Don't log their bodies.
        print(f"Cave disk monitor failed: {type(err).__name__}", file=sys.stderr)
        sys.exit(1)
