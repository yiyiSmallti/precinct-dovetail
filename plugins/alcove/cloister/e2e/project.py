#!/usr/bin/env python3
"""Exercise the built Alcove sidecars over JSON-RPC, SSE and loopback HTTP."""

import argparse
import json
import os
from pathlib import Path
import queue
import shutil
import socket
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse


PROJECT = "p-01"
ISSUE = "i-04"
DELIVERY = "d-02"
WAIT = 20
MEMBER_PROJECT = "p-member"


class Wire:
    def __init__(self, reader, writer, requests):
        self.writer = writer
        self.requests = requests
        self.answers = {}
        self.sequence = 0
        self.lock = threading.Lock()
        threading.Thread(target=self.read, args=(reader,), daemon=True).start()

    def send(self, frame):
        with self.lock:
            self.writer.write(json.dumps({"jsonrpc": "2.0", **frame}).encode() + b"\n")
            self.writer.flush()

    def read(self, reader):
        for line in reader:
            frame = json.loads(line)
            if "method" in frame:
                self.requests.put((self, frame))
            else:
                self.answers[frame["id"]].put(frame)

    def call(self, method, params, expect_error=None):
        self.sequence += 1
        seq = self.sequence
        self.answers[seq] = queue.Queue()
        self.send({"id": seq, "method": method, "params": params})
        frame = self.answers[seq].get(timeout=WAIT)
        del self.answers[seq]
        if expect_error:
            assert expect_error in (frame.get("error") or {}).get("message", ""), frame
            return
        assert "error" not in frame, (method, frame)
        return frame["result"]


class Service(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def reply(self, value):
        data = json.dumps(value).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        server = self.server
        assert self.headers["Authorization"] == "Bearer e2e-org"
        if self.path == "/v1/access/stream":
            server.stream_generation += 1
            generation = server.stream_generation
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            server.connected.set()
            while not server.stopping.is_set() and generation == server.stream_generation:
                try:
                    data = server.events.get(timeout=0.25)
                except queue.Empty:
                    continue
                if generation != server.stream_generation:
                    server.events.put(data)
                    return
                self.wfile.write(b"data: " + json.dumps(data).encode() + b"\n\n")
                self.wfile.flush()
            return
        if self.path == "/v1/access/policy":
            return self.reply({"policy_version": 1, "rules": {}})
        if self.path == "/v1/bot/instances":
            return self.reply([{"instance_id": "local", "device_id": "device", "state": "active", "kind": "device"}])
        if self.path == "/v1/bot/project/tasks/updates":
            return self.reply({"updates": server.task_updates[:]})
        if self.path == "/v1/sync/bot/changes?after=0&limit=200":
            return self.reply({"changes": [], "last_seq": 0})
        if self.path == "/v1/sync/workspaces":
            return self.reply([])
        if self.path.startswith("/v1/sync/"):
            return self.reply({"workspaces": [], "changes": [], "last_seq": 0})
        assert server.project_api, self.path
        if self.path == f"/v1/projects/{PROJECT}/repo-setup":
            return self.reply({"base_url":"https://gitea.example.invalid",
                               "owner":{"id":41,"login":"alice"},"reader":{"id":42,"login":"reader"}})
        if self.path == "/v1/projects":
            return self.reply({"projects": server.projects})
        if self.path == f"/v1/projects/{MEMBER_PROJECT}/board":
            return self.reply(server.member_board)
        route = urlparse(self.path)
        delivery = f"/v1/projects/{PROJECT}/deliveries/d-file"
        if route.path == f"{delivery}/diff":
            files = [
                {"path": "交付/说明.txt", "change": "modified", "before": {"size": 3}, "after": {"size": 3},
                 "lines": [{"op": "remove", "line": "old"}, {"op": "add", "line": "new"}]},
            ]
            if server.office:
                for filename in ("方案.docx", "清单.xlsx"):
                    files.append({"path": f"交付/{filename}", "change": "modified",
                                  **{side: {"size": len(server.office[side, filename])} for side in ("before", "after")}})
            return self.reply({"parent": 6, "revision": None, "files": files})
        if route.path == f"{delivery}/file":
            query = parse_qs(route.query)
            side, filename = query["side"][0], query["path"][0]
            assert filename.startswith("交付/"), self.path
            if filename == "交付/说明.txt":
                data = {"before": b"old", "after": b"new"}[side]
            else:
                data = server.office[side, filename.split("/", 1)[1]]
            self.send_response(200)
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return
        assert self.path == f"/v1/projects/{PROJECT}/board", self.path
        return self.reply(server.board)

    def do_POST(self):
        server = self.server
        length = int(self.headers.get("Content-Length", 0))
        body = json.loads(self.rfile.read(length)) if length else {}
        if self.path == "/v1/access/refresh":
            return self.reply({"org_id": "org", "org_user_id": "u1", "device_id": "device",
                               "device_state": "approved", "org_token": "e2e-org", "refresh_token": "e2e-refresh"})
        if self.path in ("/v1/access/export", "/v1/access/forge-credential"):
            self.send_error(404)
            return
        assert self.headers["Authorization"] == "Bearer e2e-org"
        if self.path == "/v1/sync/bot/changes":
            server.replica_changes.put(body["changes"])
            assert server.release_replica.wait(WAIT), "replica push was never released"
            return self.reply({"conflicts": []})
        if self.path.startswith("/v1/bot/project/commands/"):
            server.posts.put((self.path, body))
            self.send_response(204)
            self.end_headers()
            return
        if self.path.startswith("/v1/bot/project/tasks"):
            server.task_posts.put((self.path, body))
            if self.path.endswith("/updates/ack"):
                if server.fail_update_ack.is_set():
                    server.fail_update_ack.clear()
                    self.send_error(503)
                    return
                server.task_updates[:] = [update for update in server.task_updates if update["seq"] != body["seq"]]
                return self.reply({})
            if self.path.endswith("/input"):
                return self.reply({"delivered": True})
            if self.path.endswith("/stop"):
                return self.reply({"ok": True})
            return self.reply({"accepted": True})
        if self.path.startswith("/v1/bot/"):
            if self.path == "/v1/bot/outbox" and body.get("turn_id"):
                server.outbox_turns.put(body["turn_id"])
            return self.reply({"accepted": 1})
        assert server.project_api, self.path
        server.posts.put(("POST", self.path, body))
        if self.path == f"/v1/projects/{PROJECT}/members":
            server.board["members"].append({"user_id": body["user_id"], "display_name": "新增成员", "role": "member"})
        if self.path == f"/v1/projects/{PROJECT}/repos":
            server.board["repos"].append({"repo": body["owner"] + "/" + body["repo"], "reviewer": body.get("reviewer")})
        if self.path == f"/v1/projects/{MEMBER_PROJECT}/issues" and "decision_id" not in body:
            # /issue typed in a chat (the daily plugin's chatissue.go).
            server.member_board["issues"].append({**body, "id": "i-chat", "creator": "u1", "state": "pending"})
            return self.reply({"id": "i-chat"})
        if self.path == f"/v1/projects/{MEMBER_PROJECT}/issues":
            assert body.get("decision_id") == "decision-known", body
            server.member_board["issues"].append({**body, "id": "i-proposed", "creator": "u1", "state": "proposed"})
        if self.path == f"/v1/projects/{MEMBER_PROJECT}/issues/i-proposed/confirm":
            server.member_board["issues"][0]["state"] = "pending"
        return self.reply({})

    def do_PATCH(self):
        assert self.server.project_api and self.path == f"/v1/projects/{PROJECT}", self.path
        assert self.headers["Authorization"] == "Bearer e2e-org"
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        assert isinstance(body["auto_merge"], bool)
        project = self.server.projects[0]
        project["auto_merge"] = body["auto_merge"]
        self.server.posts.put(("PATCH", self.path, body))
        self.reply(project)

    def do_DELETE(self):
        assert self.server.project_api and self.path == f"/v1/projects/{PROJECT}/members/u3", self.path
        assert self.headers["Authorization"] == "Bearer e2e-org"
        members = self.server.board["members"]
        members[:] = [member for member in members if member["user_id"] != "u3"]
        self.server.posts.put(("DELETE", self.path, None))
        self.reply({"user_id": "u3", "removed": True})


def wait_for(label, getter):
    deadline = time.monotonic() + WAIT
    while time.monotonic() < deadline:
        if value := getter():
            return value
        time.sleep(0.03)
    raise AssertionError(f"timed out waiting for {label}")


def start(script_dir, temporary, same_service, quire, issue_plan=False):
    repo = script_dir.parents[3]
    engine_dir = repo / "bundles/daily-tools/engine"
    inbox, prompts, chat_replies = queue.Queue(), queue.Queue(), queue.Queue()
    requests = queue.Queue()
    updates = {}
    engine_calls = queue.Queue()
    command_ack = queue.Queue()
    update_replies = queue.Queue()
    settle_replies = queue.Queue()
    idle_replies = queue.Queue()
    hold_settle = threading.Event()
    hold_idle = threading.Event()
    engines = queue.Queue()
    stopping = threading.Event()
    processes = []
    sidecars = []
    fixtures = temporary / "office-fixtures"
    node = shutil.which("node")
    if quire:
        assert node, "Node is required for Quire"
        subprocess.run([node, str(script_dir / "office-preview.mjs"), "fixtures", str(quire), str(fixtures)], check=True)
        manifest = json.loads((quire / "plugin/package.json").read_text())
        installed = temporary / "data/plugins/@precinct/quire" / manifest["version"]
        installed.parent.mkdir(parents=True)
        installed.symlink_to(quire / "plugin", target_is_directory=True)
        (installed.parent / "current").write_text(json.dumps({"name": manifest["name"], "version": manifest["version"], "storeDir": str(installed)}))

    for name in ("cloister", "daily"):
        subprocess.run(["go", "build", "-o", str(temporary / name),
                        f"./plugins/alcove/{name}/sidecar"], cwd=repo, check=True)

    if issue_plan:
        assert node, "Node is required for the Index engine"
        assert (engine_dir / "engine.mjs").exists(), "Build bundles/daily-tools first"
        (temporary / "bin").mkdir()
        (temporary / "engine").symlink_to(engine_dir, target_is_directory=True)
        (temporary / "daily").rename(temporary / "bin/daily")
    access = ThreadingHTTPServer(("127.0.0.1", 0), Service)
    project = access if same_service else ThreadingHTTPServer(("127.0.0.1", 0), Service)
    servers = (access,) if same_service else (access, project)
    for server in servers:
        server.project_api = server is project
        server.stopping = stopping
        server.connected = threading.Event()
        server.stream_generation = 0
        server.events = queue.Queue()
        server.posts = queue.Queue()
        server.outbox_turns = queue.Queue()
        server.replica_changes = queue.Queue()
        server.release_replica = threading.Event()
        server.task_posts = queue.Queue()
        server.task_updates = []
        server.fail_update_ack = threading.Event()
        server.office = {(side, name): (fixtures / side / name).read_bytes()
                         for side in ("before", "after") for name in ("方案.docx", "清单.xlsx")} if quire else {}
        threading.Thread(target=server.serve_forever, daemon=True).start()
    project.projects = [
        {"id": PROJECT, "name": "验收项目", "role": "owner", "auto_merge": False},
        {"id": MEMBER_PROJECT, "name": "成员项目", "role": "member", "auto_merge": True},
    ]
    project.member_board = {"issues": [], "members": [{"user_id": "u1", "display_name": "甲", "role": "member"}]}
    project.board = {
        "issues": [
            {"id": ISSUE, "project_id": PROJECT, "creator": "u1", "assignee": "u2", "title": "验证答复",
             "body": "答复请求", "kind": "answer", "review": True, "state": "review", "generation": 1},
            {"id": "i-code", "project_id": PROJECT, "creator": "u1", "assignee": "u2", "title": "验证代码",
             "body": "", "kind": "code", "repo": "org/repo", "review": True, "state": "review", "generation": 1},
            {"id": "i-file", "project_id": PROJECT, "creator": "u1", "assignee": "u2", "title": "验证文件",
             "body": "", "kind": "file", "review": True, "state": "review", "generation": 1},
        ],
        "deliveries": [
            {"id": DELIVERY, "issue_id": ISSUE, "round": 1, "kind": "answer", "state": "open",
             "reference": {"text": "交付正文", "sources": ["来源"]}},
            {"id": "d-code", "issue_id": "i-code", "round": 1, "kind": "code", "state": "open", "ci": "success",
             "reference": {"repo": "org/repo", "branch": "issue-i-code", "pr": 42,
                           "url": "https://gitea.example.invalid/org/repo/pulls/42"}},
            {"id": "d-file", "issue_id": "i-file", "round": 1, "kind": "file", "state": "open",
             "reference": {"proposal_id": "proposal", "paths": ["交付/说明.txt"]}},
        ],
        "members": [{"user_id": "u1", "display_name": "甲", "role": "owner"},
                    {"user_id": "u2", "display_name": "乙", "role": "member"}],
        "events": [{"id": "evt-1", "issue_id": ISSUE, "event": "comment", "actor": "u2", "state": "review",
                    "detail": {"text": "历史评论"}, "at": "2026-11-30T12:00:00Z"}],
        "load": [{"user_id": "u2", "count": 2}],
        "repos": [{"repo": "org/repo", "reviewer": "u2"}],
    }

    open_log = temporary / "opened"
    for command in ("open", "xdg-open"):
        opener = temporary / command
        opener.write_text('#!/bin/sh\nprintf "%s\\n" "$1" >> "$CLOISTER_E2E_OPEN_LOG"\n')
        opener.chmod(0o700)
    env = dict(os.environ, ALCOVE_DATA_DIR=str(temporary / "data"),
               ALCOVE_NODE=node or "",
               CLOISTER_E2E_OPEN_LOG=str(open_log), PATH=str(temporary) + os.pathsep + os.environ["PATH"],
               PRECINCT_CLOISTER_URL=f"http://127.0.0.1:{access.server_port}",
               PRECINCT_CLOISTER_PROJECT_URL="" if same_service else f"http://127.0.0.1:{project.server_port}",
               PRECINCT_CLOISTER_BOT_URL="", PRECINCT_CLOISTER_SYNC_URL="", PRECINCT_CLOISTER_TURN_TIMEOUT="60s",
               PRECINCT_DAILY_IDLE_AFTER="1s")
    state = Path(env["ALCOVE_DATA_DIR"]) / "cloister" / "state.json"
    state.parent.mkdir(parents=True)
    state.write_text(json.dumps({"server": env["PRECINCT_CLOISTER_URL"], "device_state": "approved",
                                 "refresh_token": "e2e-refresh", "device_id": "device",
                                 "org_id": "org", "org_user_id": "u1"}))

    def launch_engine(params):
        variables = params["env"]
        endpoint = variables["DAILY_TOOLS_HOST"]
        conn = socket.socket(socket.AF_UNIX)
        conn.connect(endpoint.removeprefix("unix://"))
        engine = Wire(conn.makefile("rb"), conn.makefile("wb"), requests)
        engine.socket = conn
        hello = engine.call("host.hello", {"protocol": "daily-tools-host/1", "token": variables["DAILY_TOOLS_HOST_TOKEN"]})
        engines.put((engine, hello))

    def dispatch():
        while not stopping.is_set():
            try:
                wire, frame = requests.get(timeout=0.25)
            except queue.Empty:
                continue
            method = frame["method"]
            params = frame.get("params", {})
            result = {}
            if method == "ui.update":
                updates[params["id"]] = params["data"]
            if method == "inbox.post" and params.get("id", "").startswith("chat-issue-"):
                chat_replies.put(params)
            if issue_plan and method == "inbox.post":
                if params.get("id", "").startswith("org-issue-plan-"):
                    inbox.put(params)
            if issue_plan and method == "session.prompt":
                if "trg_project_" in params["text"] and "project_assignment" in params["text"]:
                    prompts.put(params)
                result = {"running": False, "messageId": params["messageId"]}
            if issue_plan and method == "workspace.list":
                result = []
            if issue_plan and method == "runtime.providers":
                result = {"localEnabled": False, "providers": []}
            if issue_plan and method == "runtime.ensure":
                result = {"runtimeId": "runtime", "home": params["cwd"]}
            elif method == "runtime.ensure":
                threading.Thread(target=launch_engine, args=(params,), daemon=True).start()
                result = {"runtimeId": "runtime"}
            if method == "source.deliver":
                engine_calls.put((method, params))
                result = {"accepted": True}
            if method == "task.update":
                engine_calls.put((method, params))
                update_replies.put((wire, frame["id"]))
                continue
            if method.startswith("thread."):
                engine_calls.put((method, params))
                command_ack.put((wire, frame["id"]))
                continue
            if method == "engine.idle":
                if hold_idle.is_set():
                    idle_replies.put((wire, frame["id"]))
                    continue
                result = {"quiescent": False, "retryAfterMs": 1000}
            if method == "engine.settled":
                if hold_settle.is_set():
                    settle_replies.put((wire, frame["id"]))
                    continue
                result = {"settled": True}
            if "id" in frame:
                try:
                    wire.send({"id": frame["id"], "result": result})
                except (BrokenPipeError, ConnectionResetError):
                    # A controlled disconnect can race a routine reply.
                    continue

    threading.Thread(target=dispatch, daemon=True).start()

    def sidecar(name, capabilities):
        binary = temporary / ("bin/daily" if issue_plan and name == "daily" else name)
        process = subprocess.Popen([str(binary)], env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        processes.append(process)
        wire = Wire(process.stdout, process.stdin, requests)
        ready = wire.call("hello", {"protocol": 1, "alcoveVersion": "0.1.0", "grantedCaps": capabilities})
        sidecars.append(wire)
        return wire, ready, process

    def stop_sidecar(wire, process):
        process.terminate()
        process.wait(timeout=WAIT)
        sidecars.remove(wire)

    def respond(request, **result):
        wire, seq = request
        wire.send({"id": seq, "result": result})

    def assert_empty(items, message):
        try:
            raise AssertionError(f"{message}: {items.get(timeout=0.35)}")
        except queue.Empty:
            pass

    try:
        daily_caps = ["inbox", "background", "settings_page"]
        if issue_plan:
            daily_caps.append("workspace_task")
        cloister_caps = ["settings_page", "background", "policy_write"]
        daily, _, daily_process = sidecar("daily", daily_caps)
        plugin, ready, cloister_process = sidecar("cloister", cloister_caps)
        assert {page["title"] for page in ready["uiContributions"]} == {"组织", "项目"}, ready
        assert access.connected.wait(WAIT), "Cloister never subscribed to SSE"
        page = next(page for page in ready["uiContributions"] if page["title"] == "项目")
        board_id = page["id"]

        def board_containing(*values):
            view = updates.get(board_id)
            encoded = json.dumps(view, ensure_ascii=False)
            return view if all(value in encoded for value in values) else None

        def click(action, expect_error=None, **values):
            return plugin.call("onUiAction", {"contributionId": board_id, "action": action, "payload": {"values": values}},
                               expect_error=expect_error)

        def posted(path, expected, action, method="POST", **values):
            click(action, **values)
            assert project.posts.get(timeout=WAIT) == (method, path, expected)

        def lane_of(title):
            view = updates.get(board_id) or {}
            return next((lane["title"] for s in view.get("sections", []) for lane in s.get("lanes", [])
                         if any(item["title"] == title for item in lane["items"])), None)

        def field(view, field_id):
            return next((f for s in view["sections"] for f in s.get("fields", []) if f["id"] == field_id), None)

        base = f"/v1/projects/{PROJECT}"
        issue = f"{base}/issues/{ISSUE}"
        wait_for("initial board", lambda: board_containing("验收项目", "验证答复", "在手：乙 2 项") and lane_of("验证答复") == "待评审")
        click("project.select", project_id=MEMBER_PROJECT)
        member_board = wait_for("member project", lambda: board_containing("本项目暂无 Issue"))
        for op in ("project.member", "project.member.remove", "project.repo", "project.repoSetup", "project.auto_merge"):
            assert not field(member_board, f"{op}:{MEMBER_PROJECT}")
        click(f"project.auto_merge:{MEMBER_PROJECT}", auto_merge=False, expect_error="只有当前项目的负责人")
        assert project.posts.empty()
        click("project.page:new-issue")
        form = wait_for("new Issue page", lambda: board_containing("交付方式"))
        assert field(form, f"issue.create:{MEMBER_PROJECT}")["label"] == "创建 Issue"
        assert not field(form, "decision_id")
        assert not field(form, f"issue.propose:{MEMBER_PROJECT}")

        # Older clients can still submit proposals, and existing proposals remain actionable.
        proposal = {"title": "已有决策的提议", "body": "等待确认", "assignee": "u1", "kind": "answer",
                    "review": True, "decision_id": "decision-known"}
        click(f"issue.create:{MEMBER_PROJECT}", expect_error="创建待确认提议", **proposal)
        assert project.posts.empty()
        posted(f"/v1/projects/{MEMBER_PROJECT}/issues", proposal, f"issue.propose:{MEMBER_PROJECT}", **proposal)
        wait_for("proposal displayed before confirmation", lambda: board_containing("待确认提议") and lane_of("已有决策的提议") == "待开始")
        click("issue.open:i-proposed")
        wait_for("proposal confirmation available", lambda: board_containing("issue.confirm:i-proposed"))
        posted(f"/v1/projects/{MEMBER_PROJECT}/issues/i-proposed/confirm", {}, "issue.confirm:i-proposed")
        wait_for("confirmed proposal displayed", lambda: board_containing("待分派", "已有决策的提议"))

        # /issue in a chat files an Issue in the project the page has open, as the form's defaults would
        # (no repository here: an answer, reviewed); the chat hears what was made, once per message.
        project.member_board["viewer_id"] = "u1"
        def chat(input_id, text):
            daily.call("onInboxInput", {"id": input_id, "text": text, "ts": "2026-12-21T03:00:00Z"})
        chat("chat-1", "/issue 草稿可以删除\n发起人可以删除自己还没发布的草稿。\n已发布的不能删。")
        assert project.posts.get(timeout=WAIT) == ("POST", f"/v1/projects/{MEMBER_PROJECT}/issues", {
            "title": "草稿可以删除", "body": "发起人可以删除自己还没发布的草稿。\n已发布的不能删。",
            "assignee": "u1", "kind": "answer", "review": True})
        reply = chat_replies.get(timeout=WAIT)
        assert reply["id"] == "chat-issue-chat-1" and reply["kind"] == "message", reply
        for words in ("已在连廊新建 Issue「草稿可以删除」", "成员项目", "甲（u1）", "答复"):
            assert words in reply["text"], reply
        click("issue.back")
        wait_for("chat Issue on the board", lambda: lane_of("草稿可以删除") == "待开始")
        chat("chat-1", "/issue 草稿可以删除")
        chat("chat-4", "/issue")
        usage = chat_replies.get(timeout=WAIT)
        assert usage["id"] == "chat-issue-chat-4" and "用法" in usage["text"], usage
        assert_empty(project.posts, "a repeated or empty /issue filed an Issue")
        assert_empty(chat_replies, "a repeated /issue was answered twice")

        click("project.select", project_id=PROJECT)
        wait_for("owner project", lambda: board_containing("验证答复"))
        posted("/v1/projects", {"name": "新项目"}, "project.create", project_name="新项目")
        click("project.page:settings")
        posted(f"{base}/members", {"user_id": "u3"}, f"project.member:{PROJECT}", user_id="u3")
        owner_board = wait_for("added member visible", lambda: board_containing("新增成员"))
        assert [o["value"] for o in field(owner_board, "remove_user_id")["options"]] == ["", "u2", "u3"]
        posted(f"{base}/members/u3", None, f"project.member.remove:{PROJECT}", method="DELETE", remove_user_id="u3")
        wait_for("removed member gone", lambda: [o["value"] for o in (field(updates[board_id], "remove_user_id") or {"options": []})["options"]] == ["", "u2"])
        posted(f"{base}/repos", {"owner": "other", "repo": "ready", "reviewer": "maintainer"}, f"project.repo:{PROJECT}",
               repo_owner="other", repo_name="ready", repo_reviewer="maintainer")
        wait_for("bound Gitea repository visible", lambda: board_containing("other/ready", "maintainer"))
        click(f"project.repoSetup:{PROJECT}")
        form = wait_for("private repo form", lambda: board_containing("打开 Gitea 建仓页"))
        assert field(form, "new_repo")
        click(f"project.repoCreate:{PROJECT}")
        assert wait_for("creation form launched", lambda: open_log.exists() and open_log.read_text().strip()) == (
            "https://gitea.example.invalid/repo/create")
        open_log.unlink()
        click(f"project.repoFinish:{PROJECT}", new_repo="../wrong", expect_error="仓库名")
        posted(f"{base}/repos", {"owner":"alice","repo":"example"}, f"project.repoFinish:{PROJECT}", new_repo="example")
        wait_for("created repo visible", lambda: board_containing("alice/example"))
        before = field(updates[board_id], "auto_merge")
        assert before["value"] is False
        for value in (True, False):
            posted(base, {"auto_merge": value}, f"project.auto_merge:{PROJECT}", method="PATCH", auto_merge=value)
            assert field(updates[board_id], "auto_merge")["value"] is value
        posted(f"{base}/issues", {"title": "新任务", "body": "任务说明", "kind": "code", "assignee": "u2",
                               "review": True, "repo": "org/repo"}, f"issue.create:{PROJECT}",
               title="新任务", body="任务说明", kind="code", assignee="u2", review=False, repo="org/repo")
        click(f"issue.open:{ISSUE}")
        wait_for("answer detail", lambda: board_containing("交付正文", "历史评论", "来源"))
        posted(f"{issue}/comments", {"text": "新评论"}, f"issue.comment:{ISSUE}", comment="新评论")
        posted(f"{issue}/assign", {"assignee": "u1"}, f"issue.assign:{ISSUE}", issue_assignee="u1")
        for action in ("approve", "changes_requested", "reject"):
            posted(f"{issue}/reviews", {"action": action, "text": "评审意见", "delivery_id": DELIVERY},
                   f"issue.{action}:{DELIVERY}", review_text="评审意见")
        posted(f"{issue}/close", {"reason": "无需继续"}, f"issue.close:{ISSUE}", close_reason="无需继续")
        click("issue.open:i-code")
        code_board = wait_for("code detail", lambda: board_containing("org/repo", "42", "CI", "Gitea"))
        assert "issue.approve:d-code" not in json.dumps(code_board)
        assert "issue.changes_requested:d-code" not in json.dumps(code_board)
        assert "issue.pr:d-code" in json.dumps(code_board)
        click("issue.pr:d-code")
        assert wait_for("Gitea opens", lambda: open_log.exists() and open_log.read_text().strip()) == (
            "https://gitea.example.invalid/org/repo/pulls/42")

        click("issue.open:i-file")
        click("issue.diff:d-file")
        wait_for("text diff", lambda: board_containing('{"op": "remove", "text": "old"}', '{"op": "add", "text": "new"}', "基线版本 6", "说明.txt"))
        for side, expected in (("before", b"old"), ("after", b"new")):
            click(f"file.{side}:交付/说明.txt")
            files = Path(env["ALCOVE_DATA_DIR"]) / "cloister" / "project-files"
            [file] = list(files.glob(f"{side}-*/说明.txt"))
            assert file.read_bytes() == expected
            assert file.stat().st_mode & 0o777 == 0o600
        if quire:
            for index, filename in enumerate(("方案.docx", "清单.xlsx"), start=2):
                assert board_containing(f"file.compare:交付/{filename}")
                click(f"file.compare:交付/{filename}")
                wait_for(f"{filename} comparison opens", lambda: len(open_log.read_text().splitlines()) == index)
            click("file.before:交付/清单.xlsx")
            wait_for("single Excel revision opens", lambda: len(open_log.read_text().splitlines()) == 4)
            pages = open_log.read_text().splitlines()[1:]
            assert all(url.startswith("file://") and url.endswith(".html") for url in pages), pages
            subprocess.run([node, str(script_dir / "office-preview.mjs"), "browser", str(quire),
                            str(temporary), *pages], check=True, timeout=60)

        project.board["issues"][0]["state"] = "completed"
        click("issue.back")
        access.events.put({"id": "changed", "type": "project.changed", "project_id": PROJECT})
        wait_for("SSE board refresh", lambda: lane_of("验证答复") == "已结束")

        if issue_plan:
            access.release_replica.set()
            org = Path(env["ALCOVE_DATA_DIR"]) / "bot-org"
            mcp = subprocess.Popen([node, str(engine_dir / "mcp.mjs")], cwd=org, env=dict(env, ALCOVE_WORKSPACE_DIR=str(org)),
                                   stdin=subprocess.PIPE, stdout=subprocess.PIPE)
            processes.append(mcp)
            tools = Wire(mcp.stdout, mcp.stdin, requests)
            # Use the real engine's MCP tool surface. Only the model decision is scripted.
            def route_issue(session, decision):
                result = tools.call("tools/call", {"_meta": {"alcove/sessionId": session},
                                    "name": "orchestrator_route", "arguments": {"decisions": [decision]}})
                assert not result.get("isError"), result
                return json.loads(result["content"][0]["text"])["results"][0]

            for action, kind in (("return", "code"), ("start", "code"), ("start", "file"), ("start", "answer")):
                case = action + "-" + kind
                title = "修复看板卡片溢出-" + case
                data = {"title": title, "body": "窄屏显示负责人", "kind": kind, "assignee": "u1", "review": True}
                if kind == "code":
                    data["repo"] = "org/repo"
                posted(f"{base}/issues", data, f"issue.create:{PROJECT}", **data)
                tid = "trg_project_" + case
                iid = "i-" + case
                thread = "issue:" + iid
                trigger = {"id": tid, "source": "project", "threads": [{"source": "project", "id": thread}], "human": True,
                           "actor": {"source": "project", "id": "project"}, "addressed": "direct", "text": title + "\n\n" + data["body"],
                           "channel": {"source": "project", "thread": thread, "address": {}},
                           "meta": {"kind": "issue.assigned", "title": title, "project_id": PROJECT, "issue_id": iid, "generation": 1,
                                    **({"repo": data["repo"]} if "repo" in data else {}), "workspace_id": PROJECT, "event_id": case},
                           "at": "2026-12-12T10:00:00Z", "review": True, "deliverable": kind}
                access.events.put({"id": "event-" + case, "type": "bot.turn", "turn": {"turn_id": "turn-" + case, "triggers": [trigger]}})
                receipt = inbox.get(timeout=WAIT)
                assert title in receipt["card"]["body"] and not receipt["card"]["actions"], receipt
                prompt = prompts.get(timeout=WAIT)
                assert tid in prompt["text"] and "project_assignment" in prompt["text"], prompt["text"]
                assert "orchestrator_route" in prompt["agent"]["tools"], prompt["agent"]["tools"]
                plan = "将仓库名移到独立行，保留负责人。用 960 和 1280 像素宽度验证。"
                decision = {"kind": "accept", "executor": "cloud-sandbox", "trigger_id": tid, "title": title, "worktree_name": "fix-lane",
                            "acknowledgement": "收到，等待审核。", "plan": plan}
                missing = route_issue(prompt["sessionId"], {**decision, "plan": ""})
                assert "plan" in missing.get("refused", ""), missing
                routed = route_issue(prompt["sessionId"], decision)
                assert "ticket" in routed, routed
                review = inbox.get(timeout=WAIT)
                assert receipt["id"] == review["id"] and plan in review["card"]["body"], review
                assert [a["id"] for a in review["card"]["actions"]] == ["start", "return"]
                assert_empty(access.task_posts, "started before approval")
                click_review = {"contributionId": review["id"], "action": action, "payload": {}}
                daily.call("onUiAction", click_review)
                final = inbox.get(timeout=WAIT)
                assert final["id"] == receipt["id"] and not final["card"]["actions"], final
                daily.call("onUiAction", click_review, expect_error="no action")
                if action == "start":
                    path, launch = access.task_posts.get(timeout=WAIT)
                    assert path == "/v1/bot/project/tasks" and launch["triggerId"] == tid, launch
                    assert launch["executor"] == "cloud-sandbox" and launch["origin"] == "project", launch
                    assert launch["ticketId"] == routed["ticket"]["ticket_id"] and plan in json.loads(launch["prompt"])["assignment"]
                assert_empty(access.task_posts, "unexpected task launch")
                print("PASS Issue", case, final["card"]["title"], flush=True)
            return
        thread = {"source": "project", "id": f"issue:{ISSUE}"}
        trigger = {"id": "project-assigned", "source": "project", "threads": [thread], "human": True,
                   "actor": {"source": "project", "id": "u1"}, "addressed": "direct", "text": "开始工作",
                   "at": "2026-11-30T12:00:00Z", "review": True, "deliverable": "answer"}
        access.events.put({"id": "turn-event", "type": "bot.turn",
                           "turn": {"turn_id": "project-turn", "triggers": [trigger]}})
        method, params = engine_calls.get(timeout=WAIT)
        assert method == "source.deliver", (method, params)
        actual = params["trigger"]
        assert actual["source"] == "org" and actual["meta"]["cloisterSource"] == "project", actual
        assert actual["threads"] == [{"source": "org", "id": thread["id"]}], actual
        assert actual["review"] is True and actual["deliverable"] == "answer", actual

        engine, hello = engines.get(timeout=WAIT)
        assert "task.project" in hello["capabilities"], hello
        task = {"taskId": "assignment", "ticketId": "ticket", "assignmentId": "assignment",
                "prompt": "完成文件任务", "title": "交付文档", "triggerId": trigger["id"], "origin": "project"}
        assert engine.call("task.launch", task)["accepted"] is True
        assert access.task_posts.get(timeout=WAIT) == ("/v1/bot/project/tasks", task)
        followup = {"taskId": "assignment", "inputId": "input", "text": "请补充说明"}
        assert engine.call("task.input", followup)["delivered"] is True
        assert access.task_posts.get(timeout=WAIT) == ("/v1/bot/project/tasks/input", followup)
        report = {"taskId": "assignment", "ticketId": "ticket", "event": {
            "id": "task-report", "kind": "report", "state": "ready", "text": "已交付", "final": False,
            "deliverable": {"kind": "file", "paths": ["note.md"]},
        }}
        access.task_updates.append({"seq": 7, **report})
        method, delivery = engine_calls.get(timeout=WAIT)
        assert method == "task.update" and {k: delivery[k] for k in report} == report
        respond(update_replies.get(timeout=WAIT), ok=True)
        assert_empty(access.task_posts, "Local-only project task response acknowledged")
        assert delivery["requireReplica"] is True

        # The engine still has local effects when its connection is lost.
        # Bothost keeps the update and the next engine receives the same ID.
        replay = update_replies.get(timeout=WAIT)
        assert engine_calls.get(timeout=WAIT) == ("task.update", delivery)
        replay[0].socket.shutdown(socket.SHUT_RDWR)
        engine, _ = engines.get(timeout=WAIT)
        assert engine_calls.get(timeout=WAIT) == ("task.update", delivery)
        retry = update_replies.get(timeout=WAIT)
        assert retry[0] is engine

        report_push = queue.Queue()
        change = {"table": "ticket", "pk": {"id": "ticket"}, "op": "update", "row": {"id": "ticket", "report": report["event"]}}
        threading.Thread(target=lambda: report_push.put(engine.call("replica.push", {"changes": [change]})), daemon=True).start()
        [written] = access.replica_changes.get(timeout=WAIT)
        assert written["row"] == change["row"]
        assert_empty(access.task_posts, "Project update acknowledged during replica write")
        access.release_replica.set()
        assert report_push.get(timeout=WAIT)["ok"] is True
        access.release_replica.clear()
        access.fail_update_ack.set()
        respond(retry, ok=True, replicated=True)
        assert access.task_posts.get(timeout=WAIT) == ("/v1/bot/project/tasks/updates/ack", {"seq": 7})
        assert engine_calls.get(timeout=WAIT) == ("task.update", delivery)
        respond(update_replies.get(timeout=WAIT), ok=True, replicated=True)
        assert access.task_posts.get(timeout=WAIT) == ("/v1/bot/project/tasks/updates/ack", {"seq": 7})
        wait_for("Bothost removed the replicated report after ACK retry", lambda: not access.task_updates)
        stop_task = {"taskId": "assignment", "reason": "停止云端执行"}
        assert engine.call("task.stop", stop_task)["ok"] is True
        assert access.task_posts.get(timeout=WAIT) == ("/v1/bot/project/tasks/stop", stop_task)

        assert access.outbox_turns.get(timeout=WAIT) == "project-turn"
        hold_settle.set()

        def ordinary_turn(turn_id):
            access.events.put({"id": turn_id, "type": "bot.turn",
                               "turn": {"turn_id": turn_id, "triggers": [{**trigger, "id": turn_id}]}})
            method, params = engine_calls.get(timeout=WAIT)
            assert method == "source.deliver" and params["trigger"]["id"] == turn_id

        def project_command(event, event_id, unsupported=False, **fields):
            turn_id = f"turn-{event_id}"
            params = {"at": "2026-11-30T12:01:00Z", **fields, "eventId": event_id,
                      "expectedTriggerId": trigger["id"], "expectedTicketId": "ticket",
                      "generation": 1, "thread": {"source": "org", "id": thread["id"]}}
            command = {"turn_id": turn_id, "event_id": event_id, "method": event, "params": params}
            envelope = {"id": event_id, "type": "bot.project.command", "project_command": command}
            access.events.put(envelope)
            assert engine_calls.get(timeout=WAIT) == (event, params)
            request = command_ack.get(timeout=WAIT)
            if unsupported:
                wire, seq = request
                wire.send({"id": seq, "error": {"code": -32601, "message": f"{event} is unavailable"}})
            else:
                respond(request, ended=["ticket"])
            return envelope

        def assert_ack(envelope):
            event_id = envelope["id"]
            assert access.posts.get(timeout=WAIT) == (f"/v1/bot/project/commands/{event_id}/ack",
                                                     {"turn_id": f"turn-{event_id}"})

        ordinary_turn("ordinary-during-stop")
        stale = settle_replies.get(timeout=WAIT)
        stop = project_command("thread.stop", "thread-stop", reason="改派")
        assert_empty(access.posts, "project ACK before settlement")
        respond(stale, settled=True)
        confirm = settle_replies.get(timeout=WAIT)
        respond(confirm, settled=False, retryAfterMs=250)
        retry = settle_replies.get(timeout=WAIT)
        assert_empty(access.posts, "project ACK after a stale or negative settlement")
        assert_empty(access.outbox_turns, "ordinary turn closed on a stale settlement")

        # Lose the engine connection during the next probe. After reconnect,
        # a generation already applied locally must seek a fresh settlement.
        retry[0].socket.shutdown(socket.SHUT_RDWR)
        recovered, _ = engines.get(timeout=WAIT)
        fresh = settle_replies.get(timeout=WAIT)
        assert fresh[0] is recovered
        assert_empty(access.posts, "project ACK after losing the engine connection")
        pushed = queue.Queue()
        change = {"table": "ticket", "pk": {"id": "ticket"}, "op": "update", "row": {"id": "ticket", "ended": "stopped"}}

        def push_replica():
            pushed.put(recovered.call("replica.push", {"changes": [change]}))

        threading.Thread(target=push_replica, daemon=True).start()
        [written] = access.replica_changes.get(timeout=WAIT)
        assert written["origin_instance"] == "local" and written["row"] == change["row"]
        try:
            assert_empty(access.posts, "project ACK while replication is blocked")
        finally:
            access.release_replica.set()
        assert pushed.get(timeout=WAIT)["ok"] is True
        respond(fresh, settled=True)
        assert_ack(stop)
        assert access.outbox_turns.get(timeout=WAIT) == "ordinary-during-stop"
        access.events.put(stop)
        assert_empty(engine_calls, "settled command was dispatched again")

        closed = project_command("thread.closed", "thread-closed", outcome="merged")
        settle_replies.get(timeout=WAIT)
        assert_empty(access.posts, "close ACK before settlement")
        stop_sidecar(daily, daily_process)
        stop_sidecar(plugin, cloister_process)
        # Reproduce a lost org.project.command response from Cloister's side.
        # Both persisted sidecars restart and Cloister re-delivers over IPC.
        saved = json.loads(state.read_text())
        saved["turns"]["turn-thread-closed"]["delivered"] = 0
        state.write_text(json.dumps(saved))
        daily, _, daily_process = sidecar("daily", daily_caps)
        plugin, _, cloister_process = sidecar("cloister", cloister_caps)
        restarted, _ = engines.get(timeout=WAIT)
        probe = settle_replies.get(timeout=WAIT)
        assert probe[0] is restarted
        wait_for("Cloister re-delivered the command over the org link",
                 lambda: json.loads(state.read_text())["turns"]["turn-thread-closed"]["delivered"] == 1)
        assert_empty(engine_calls, "applied command replayed after Daily restart")
        assert_empty(access.posts, "close ACK during restart")
        respond(probe, settled=True)
        assert_ack(closed)

        # Older engines can still finish ordinary turns after idle. Idle is
        # insufficient evidence to acknowledge a project termination.
        legacy = project_command("thread.stop", "thread-legacy", reason="旧引擎")
        wire, seq = settle_replies.get(timeout=WAIT)
        wire.send({"id": seq, "error": {"code": -32601, "message": "engine.settled is unavailable"}})
        hold_idle.set()
        ordinary_turn("ordinary-legacy")
        idle = idle_replies.get(timeout=WAIT)
        respond(idle, quiescent=True, pendingOutbox=0)
        assert access.outbox_turns.get(timeout=WAIT) == "ordinary-legacy"
        assert_empty(access.posts, "legacy idle closed the project turn")
        hold_idle.clear()

        # Simulate an unacknowledged record from the previous Daily version.
        stop_sidecar(daily, daily_process)
        daily_state = Path(env["ALCOVE_DATA_DIR"]) / "bot-org" / "alcove-daily-host.json"
        saved = json.loads(daily_state.read_text())
        legacy_turn = saved["orgTurns"]["turn-thread-legacy"]
        legacy_turn.pop("project", None)
        legacy_turn["done"] = True
        daily_state.write_text(json.dumps(saved))
        daily, _, daily_process = sidecar("daily", daily_caps)
        upgraded, _ = engines.get(timeout=WAIT)
        probe = settle_replies.get(timeout=WAIT)
        assert probe[0] is upgraded
        assert_empty(access.posts, "upgraded Daily trusted a legacy Done flag")
        respond(probe, settled=True)
        assert_ack(legacy)

        # Older engines may have neither lifecycle command. A queued command
        # must survive without occupying the flush loop or ACKing early.
        unhandled = project_command("thread.stop", "thread-unsupported", unsupported=True, reason="等待引擎升级")
        ordinary_turn("ordinary-with-unsupported-command")
        respond(settle_replies.get(timeout=WAIT), settled=True)
        assert access.outbox_turns.get(timeout=WAIT) == "ordinary-with-unsupported-command"
        assert_empty(access.posts, "unsupported lifecycle command was acknowledged")
        assert_empty(engine_calls, "unsupported lifecycle command monopolized the session")
        upgraded.socket.shutdown(socket.SHUT_RDWR)
        newer, _ = engines.get(timeout=WAIT)
        assert engine_calls.get(timeout=WAIT) == ("thread.stop", unhandled["project_command"]["params"])
        respond(command_ack.get(timeout=WAIT), ended=["ticket"])
        probe = settle_replies.get(timeout=WAIT)
        assert probe[0] is newer
        respond(probe, settled=True)
        assert_ack(unhandled)

        access.events.put({"id": "wipe", "type": "wipe"})
        cleared = wait_for("cleared board", lambda: board_containing("加入组织"))
        assert "验收项目" not in json.dumps(cleared, ensure_ascii=False)
        wait_for("removed project files", lambda: not files.exists())
        api = "AccessURL fallback" if same_service else "separate ProjectURL"
        print(f"PASS ({api}): board, previews, project task RPCs, stop/close settlement, disconnect, restart, replay, legacy, wipe")
    finally:
        for wire in reversed(sidecars):
            try:
                wire.call("shutdown", {})
            except (AssertionError, BrokenPipeError, queue.Empty):
                pass
        for process in processes:
            if process.poll() is None:
                process.terminate()
            process.wait(timeout=WAIT)
        stopping.set()
        for server in servers:
            server.shutdown()
            server.server_close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--same-service", action="store_true", help="test the AccessURL fallback")
    parser.add_argument("--quire", type=Path, help="Quire checkout for the real Office and Chrome preview checks")
    parser.add_argument("--issue-plan", action="store_true", help="exercise Issue approval with the built daily-tools engine and a scripted model")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="cloister-project-e2e-") as temporary:
        start(Path(__file__).resolve().parent, Path(temporary), args.same_service, args.quire.resolve() if args.quire else None, args.issue_plan)
