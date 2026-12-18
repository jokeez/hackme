#!/usr/bin/env python3
"""Fullscreen HackMe OS shell. Loads the local boot gate and dashboard only."""
from __future__ import annotations

import sys
from pathlib import Path
from urllib.parse import urlparse

import gi

gi.require_version("Gtk", "3.0")
gi.require_version("WebKit2", "4.1")
from gi.repository import Gtk, WebKit2  # noqa: E402

READY = Path("/run/hackme-os/ui-ready")
ALLOWED_HOSTS = {"127.0.0.1", "localhost"}
ALLOWED_PORTS = {8080, 18090}


def allowed(uri: str) -> bool:
    parsed = urlparse(uri)
    if parsed.scheme != "http":
        return False
    if parsed.hostname not in ALLOWED_HOSTS:
        return False
    port = parsed.port or 80
    return port in ALLOWED_PORTS


class Shell(Gtk.Window):
    def __init__(self, url: str) -> None:
        super().__init__(title="HackMe")
        self.set_default_size(1280, 800)
        self.fullscreen()
        self.connect("destroy", Gtk.main_quit)
        context = WebKit2.WebContext.get_default()
        context.set_cache_model(WebKit2.CacheModel.DOCUMENT_VIEWER)
        view = WebKit2.WebView()
        settings = view.get_settings()
        settings.set_enable_developer_extras(False)
        settings.set_enable_write_console_messages_to_stdout(False)
        settings.set_enable_page_cache(False)
        if hasattr(settings, "set_hardware_acceleration_policy"):
            settings.set_hardware_acceleration_policy(WebKit2.HardwareAccelerationPolicy.NEVER)
        view.connect("decide-policy", self.on_policy)
        view.connect("create", self.on_create)
        view.connect("load-changed", self.on_load)
        view.load_uri(url)
        self.view = view
        self.add(view)
        self.show_all()

    def on_create(self, _view, navigation_action):
        uri = ""
        if navigation_action is not None:
            req = navigation_action.get_request()
            uri = req.get_uri() if req is not None else ""
        if allowed(uri):
            self.view.load_uri(uri)
        return None

    def on_policy(self, _view, decision, decision_type) -> bool:
        if decision_type not in (
            WebKit2.PolicyDecisionType.NAVIGATION_ACTION,
            WebKit2.PolicyDecisionType.NEW_WINDOW_ACTION,
        ):
            return False
        nav = decision.get_navigation_action()
        uri = nav.get_request().get_uri() if nav is not None else ""
        if allowed(uri):
            return False
        decision.ignore()
        return True

    def on_load(self, _view, event) -> None:
        if event != WebKit2.LoadEvent.FINISHED:
            return
        uri = _view.get_uri() or ""
        if not allowed(uri):
            return
        try:
            READY.parent.mkdir(parents=True, exist_ok=True)
            READY.write_text("1\n", encoding="utf-8")
        except OSError:
            # The window is already on screen. A missing ready stamp must not
            # tear the dashboard down; the kiosk also watches the window title.
            return


def main() -> int:
    url = sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:18090/"
    if not allowed(url):
        print("hackme-os-shell: refusing non-local URL", file=sys.stderr)
        return 2
    Shell(url)
    Gtk.main()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
