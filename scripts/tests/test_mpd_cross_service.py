"""Run from mpd-api's Poetry environment against two disposable loopback DBs.

MPD_API_CHECKOUT=/path/to/mpd-api/application SENDREC_TEST_PG_DSN=... \
TEST_DATABASE_URL=postgres://... poetry run pytest /path/to/sendrec/scripts/tests/test_mpd_cross_service.py -v

Install the Go toolchain from go.mod. Both services run on this machine.
The test uses synthetic media and stubs enrichment, bookings and task delivery.
"""

import importlib.util
import json
import os
from pathlib import Path
import socket
import subprocess
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest.mock import Mock
from uuid import UUID

import pytest
import requests
from fastapi import FastAPI, Request, Response
from fastapi.testclient import TestClient
from pydantic import SecretStr

if not os.environ.get("MPD_API_CHECKOUT"):
    pytest.skip(
        "MPD_API_CHECKOUT is required for the optional cross-service drill",
        allow_module_level=True,
    )
API = Path(os.environ["MPD_API_CHECKOUT"]).resolve()
# Load the consumer's existing synthetic configuration without touching its checkout.
config_spec = importlib.util.spec_from_file_location(
    "consumer_test_config", API / "tests/conftest.py"
)
config_fixture = importlib.util.module_from_spec(config_spec)
config_spec.loader.exec_module(config_fixture)
config_fixture.pytest_configure(None)
REPO = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location(
    "cross_service_fixtures", API / "tests/video_report/sendrec/conftest.py"
)
fixtures = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fixtures)
db = fixtures.db


def test_actual_provider_and_consumer(db, monkeypatch, tmp_path):
    from config import settings
    from api.principal import Principal, PrincipalKind
    from api_client.permissions import ALL_PERMISSIONS
    from video_report import follow_ups
    from video_report.sendrec import routes
    from video_report.sendrec.adapter import SendRecAdapter
    from video_report.sendrec.processing import process_recording
    from video_report.sendrec.repository import RecordingRepository
    from video_report.sendrec.sending import send_report

    monkeypatch.setattr(follow_ups, "bookings", lambda *_: [])
    monkeypatch.setattr(follow_ups, "file_sent", Mock())
    monkeypatch.setattr(routes, "pooled_connection", db.connection)
    monkeypatch.setattr(settings, "sendrec_service_token", SecretStr("s" * 32))
    app = FastAPI()
    app.include_router(routes.webhook_router)
    client = TestClient(app)
    evidence = {"attempts": 0, "lost_response": False}

    class Receiver(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            raw = self.rfile.read(int(self.headers["Content-Length"]))
            result = client.post(
                "/api/video-reports/sendrec/webhook",
                content=raw,
                headers=dict(self.headers),
            )
            evidence["attempts"] += 1
            if result.status_code == 202 and not evidence["lost_response"]:
                evidence["lost_response"] = True
                self.connection.shutdown(socket.SHUT_RDWR)
                self.connection.close()
                return
            self.send_response(result.status_code)
            self.end_headers()
            self.wfile.write(result.content)

    # Keep the webhook and the Go server on the same loopback interface.
    database_url = os.environ["TEST_DATABASE_URL"]
    binary = tmp_path / "provider.test"
    subprocess.run(
        ["go", "test", "-c", "-o", str(binary), "./internal/video"],
        cwd=REPO,
        check=True,
        timeout=300,
    )
    receiver = ThreadingHTTPServer(("127.0.0.1", 0), Receiver)
    thread = threading.Thread(target=receiver.serve_forever, daemon=True)
    thread.start()
    output = tmp_path / "provider.json"
    log = tmp_path / "provider.log"
    env = {
        "TZ": "Australia/Melbourne",
        "TEST_DATABASE_URL": database_url,
        "SENDREC_CROSS_SERVICE_OUTPUT": str(output),
        "SENDREC_CROSS_SERVICE_RECEIVER": f"http://127.0.0.1:{receiver.server_port}/events",
        "SENDREC_CROSS_SERVICE_TENANT": str(db.ids.tenant),
        "SENDREC_CROSS_SERVICE_STAFF": str(db.ids.owner),
    }
    stream = log.open("w")
    process = subprocess.Popen(
        [str(binary), "-test.run=^TestMPDCrossServiceHarness$", "-test.v"],
        cwd=REPO / "internal/video",
        env=env,
        stdout=stream,
        stderr=subprocess.STDOUT,
    )
    origin = None

    def control(operation):
        response = requests.post(
            f"{origin}/control/{operation}",
            headers={"Authorization": "Bearer synthetic-control"},
            timeout=90,
        )
        assert response.status_code == 204, response.text

    def drain():
        while True:
            with db.connection() as conn:
                work = RecordingRepository(conn).lease("video_provider_inbox")
            if not work:
                return
            with db.connection() as conn:
                RecordingRepository(conn).apply(work)

    def row():
        with db.connection() as conn:
            return RecordingRepository(conn).one(
                "SELECT * FROM video_provider_recording WHERE video_id=%s",
                (video,),
            )

    def process_recording_once():
        with db.connection() as conn:
            work = RecordingRepository(conn).lease("video_provider_recording")
        assert work
        transcripts = Mock()
        transcripts.reformat_transcript.side_effect = lambda text: text
        transcripts.extract_summary_sections.return_value = []
        transcripts.extract_follow_ups.return_value = []
        transcripts.process_text.side_effect = lambda text, *, tasks: {
            "transcript": text,
            "topic": "Synthetic",
            "summary": "Synthetic",
        }
        process_recording(
            work,
            SendRecAdapter(work_version=work["work_version"]),
            transcripts,
            db.connection,
        )

    try:
        deadline = time.monotonic() + 300
        while not output.exists():
            assert process.poll() is None, log.read_text()
            assert time.monotonic() < deadline, log.read_text()
            time.sleep(0.2)
        info = json.loads(output.read_text())
        origin, video = info["origin"], UUID(info["videoId"])
        monkeypatch.setattr(settings, "sendrec_origin", origin)
        control("deliver")
        control("deliver")
        drain()
        assert evidence["lost_response"] and evidence["attempts"] == 3
        assert row()["state"] == "unclaimed"
        with db.connection() as conn:
            assert (
                conn.execute("SELECT count(*) FROM video_provider_inbox").fetchone()[0]
                == 2
            )
            principal = Principal(
                PrincipalKind.STAFF,
                str(db.ids.owner),
                db.ids.tenant,
                ALL_PERMISSIONS,
                "Synthetic",
            )
            routes.claim(
                row()["id"],
                routes.ClaimRequest(patientId=db.ids.patient),
                Request(
                    {
                        "type": "http",
                        "path": "/api/v1/video-recordings/claim",
                        "headers": [],
                    }
                ),
                Response(),
                principal,
                conn,
                Mock(),
            )
        process_recording_once()
        with db.connection() as conn:
            assert conn.execute("SELECT count(*) FROM video_report").fetchone()[0] == 1
            assert (
                conn.execute("SELECT count(*) FROM patient_timeline").fetchone()[0] == 0
            )
            assert conn.execute(
                "SELECT viewed_by_user,available,sent_at FROM video_report"
            ).fetchone() == (False, True, None)
        adapter = SendRecAdapter()
        identity = (video, db.ids.owner, 1)
        private = adapter.metadata(*identity)
        assert private.password_protected and not private.published

        report_id = row()["report_id"]

        def send():
            with db.connection() as conn:
                return send_report(
                    conn, db.ids.tenant, report_id, notify=False, actor_id=db.ids.owner
                )

        first = send()
        retry = send()
        assert first["sent_at"] and first["sent_at"] == retry["sent_at"]
        assert adapter.metadata(*identity).published
        with db.connection() as conn:
            assert (
                conn.execute("SELECT count(*) FROM patient_timeline").fetchone()[0] == 1
            )
            assert (
                conn.execute("SELECT count(*) FROM video_provider_effect").fetchone()[0]
                == 0
            )
            assert conn.execute(
                "SELECT viewed_by_user,available FROM video_report"
            ).fetchone() == (False, True)
        control("preview")
        control("deliver")
        drain()
        with db.connection() as conn:
            assert (
                conn.execute("SELECT viewed_by_user FROM video_report").fetchone()[0]
                is False
            )
        control("anonymous")
        control("deliver")
        drain()
        with db.connection() as conn:
            assert (
                conn.execute("SELECT viewed_by_user FROM video_report").fetchone()[0]
                is True
            )
        control("transcript")
        control("deliver")
        drain()
        process_recording_once()
        with db.connection() as conn:
            assert conn.execute("SELECT count(*) FROM video_report").fetchone()[0] == 1
            assert (
                conn.execute("SELECT transcript FROM video_report").fetchone()[0]
                == "Synthetic updated caption"
            )
            assert (
                conn.execute("SELECT count(*) FROM patient_timeline").fetchone()[0] == 1
            )
        control("delete")
        control("deliver")
        drain()
        assert row()["state"] == "deleted"
        with db.connection() as conn:
            assert conn.execute(
                "SELECT available,video_url,video_link FROM video_report"
            ).fetchone() == (False, None, None)
            assert (
                conn.execute("SELECT count(*) FROM patient_timeline").fetchone()[0] == 1
            )
        print("Cross-service evidence:", json.dumps(evidence, sort_keys=True))
    finally:
        try:
            if origin:
                control("stop")
                process.wait(timeout=30)
        finally:
            if process.poll() is None:
                process.kill()
                process.wait(timeout=10)
            stream.close()
            receiver.shutdown()
            receiver.server_close()
            thread.join(timeout=5)
    assert process.returncode == 0, log.read_text()
