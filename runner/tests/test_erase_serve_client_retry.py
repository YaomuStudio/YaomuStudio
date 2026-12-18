"""ServeClient busy 重试与清理行为（用轻量 stub 避免测试环境依赖 GPU/视觉库）。"""

from __future__ import annotations

import importlib.util
import json
import os
import sys
import tempfile
import types
import unittest
from pathlib import Path

RUNNER_SRC = Path(__file__).resolve().parents[1] / "src"
SERVE_CLIENT = RUNNER_SRC / "yaomustudio_runner" / "resources" / "subtitle_remover" / "serve_client.py"


class FakeResponse:
    def __init__(self, status_code: int, *, body: dict | None = None, headers: dict | None = None) -> None:
        self.status_code = status_code
        self._body = body or {}
        self.headers = headers or {}
        self.text = str(body or "")
        self.reason = "reason"

    def json(self):
        return self._body


class FakeSession:
    def __init__(self, responses: list[FakeResponse]) -> None:
        self.headers: dict[str, str] = {}
        self.responses = list(responses)
        self.calls: list[tuple[str, str, dict]] = []

    def request(self, method: str, url: str, **kwargs):
        self.calls.append((method, url, kwargs))
        if not self.responses:
            raise AssertionError("unexpected request")
        return self.responses.pop(0)


def load_serve_client():
    """在缺少 numpy/Pillow/requests 的测试环境里加载模块逻辑。"""
    stubs: dict[str, types.ModuleType] = {}

    def stub(name: str) -> types.ModuleType:
        module = types.ModuleType(name)
        stubs[name] = module
        return module

    numpy = stub("numpy")
    requests = stub("requests")
    pil = stub("PIL")
    pil_image = stub("PIL.Image")

    class ConnectionError(Exception):
        pass

    class Timeout(Exception):
        pass

    class Session:
        def __init__(self) -> None:
            self.headers: dict[str, str] = {}

    requests.ConnectionError = ConnectionError
    requests.Timeout = Timeout
    requests.Session = Session
    requests.Response = FakeResponse
    pil.Image = pil_image
    numpy.ndarray = object

    module_name = "serve_client_under_test"
    saved = {name: sys.modules.get(name) for name in (*stubs, "PIL.Image", module_name)}
    try:
        for name, module in stubs.items():
            sys.modules[name] = module
        spec = importlib.util.spec_from_file_location(module_name, SERVE_CLIENT)
        assert spec and spec.loader
        module = importlib.util.module_from_spec(spec)
        sys.modules[module_name] = module
        spec.loader.exec_module(module)
        return module
    finally:
        for name, original in saved.items():
            if original is None:
                sys.modules.pop(name, None)
            else:
                sys.modules[name] = original


class ClassificationTests(unittest.TestCase):
    def test_cuda_mapping_failure_is_classified_as_gpu_oom(self) -> None:
        module = load_serve_client()
        client = object.__new__(module.ServeClient)
        message, code = client._result_error(
            {
                "error": {
                    "message": "inference failed: CUDA driver error: device not ready\nFailed to create GPU mapping",
                    "code": "internal_error",
                }
            }
        )
        self.assertIn("device not ready", message)
        self.assertEqual(code, "gpu_oom")
        self.assertEqual(
            module.ServeClient._classify_error("plain job failure", "internal_error"),
            "internal_error",
        )


class ServeClientRetryTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.module = load_serve_client()

    def make_client(self, session: FakeSession, **config_overrides):
        config = self.module.ServeConfig(
            base_url="http://127.0.0.1:8790",
            model="aodianyun/MiniMax-Remover:1.0.5",
            log=lambda _: None,
            progress=config_overrides.pop("progress", None),
            **config_overrides,
        )
        client = self.module.ServeClient(config)
        client.session = session
        return client

    def test_retry_after_busy_retries_then_succeeds(self) -> None:
        events: list[dict] = []
        session = FakeSession(
            [
                FakeResponse(
                    503,
                    body={"error": {"code": "server_busy", "message": "busy"}},
                    headers={"Retry-After": "0.01"},
                ),
                FakeResponse(
                    503,
                    body={"error": {"code": "model_preparing", "message": "preparing"}},
                    headers={"Retry-After": "0.01"},
                ),
                FakeResponse(200, body={"status": "ok"}),
            ]
        )
        client = self.make_client(session, busy_timeout=1.0, progress=events.append)
        response = client._request("GET", "http://127.0.0.1:8790/health", timeout=1.0)
        self.assertEqual(response.status_code, 200)
        self.assertEqual(len(session.calls), 3)
        retries = [event for event in events if event.get("event") == "busy_retry"]
        self.assertEqual([event["code"] for event in retries], ["server_busy", "model_preparing"])
        self.assertEqual(retries[0]["status_code"], 503)

    def test_busy_retry_is_bounded_and_returns_last_response(self) -> None:
        session = FakeSession(
            [
                FakeResponse(
                    503,
                    body={"error": {"code": "server_busy", "message": "busy"}},
                    headers={"Retry-After": "0.02"},
                )
                for _ in range(20)
            ]
        )
        client = self.make_client(session, busy_timeout=0.07)
        response = client._request("POST", "http://127.0.0.1:8790/v1/video/erase", timeout=1.0)
        self.assertEqual(response.status_code, 503)
        self.assertGreaterEqual(len(session.calls), 2)
        self.assertLess(len(session.calls), 20)

    def test_model_busy_409_is_retried(self) -> None:
        session = FakeSession(
            [
                FakeResponse(409, body={"error": {"code": "model_busy", "message": "busy"}}),
                FakeResponse(200, body={"status": "ok"}),
            ]
        )
        client = self.make_client(session, busy_timeout=0.5)
        response = client._request(
            "POST", "http://127.0.0.1:8790/v1/video/erase", timeout=1.0
        )
        self.assertEqual(response.status_code, 200)
        self.assertEqual(len(session.calls), 2)

    def test_gateway_trace_records_full_request_and_response_without_secrets(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            trace_path = Path(tmp) / "gateway-trace.jsonl"
            old = os.environ.get("YAOMU_GATEWAY_TRACE_FILE")
            os.environ["YAOMU_GATEWAY_TRACE_FILE"] = str(trace_path)
            try:
                session = FakeSession(
                    [
                        FakeResponse(
                            200,
                            body={"status": "ok", "job_id": "erase-1"},
                            headers={
                                "Content-Type": "application/json",
                                "Set-Cookie": "sid=secret",
                            },
                        )
                    ]
                )
                client = self.make_client(session, api_key="top-secret")
                session.headers["Authorization"] = "Bearer top-secret"
                response = client._request(
                    "POST",
                    "http://127.0.0.1:8790/v1/video/erase?model=m",
                    data={"options": '{"seed":42}', "async": "true"},
                    files={"frames_archive": ("frames.zip", b"zip-bytes", "application/zip")},
                    timeout=5.0,
                )
                self.assertEqual(response.status_code, 200)
            finally:
                if old is None:
                    os.environ.pop("YAOMU_GATEWAY_TRACE_FILE", None)
                else:
                    os.environ["YAOMU_GATEWAY_TRACE_FILE"] = old
            records = [json.loads(line) for line in trace_path.read_text(encoding="utf-8").splitlines()]
            events = {record["event"]: record for record in records}
            self.assertIn("erase.client_config", events)
            request = events["gateway.request"]
            self.assertEqual(request["form"]["options"], '{"seed":42}')
            self.assertEqual(request["files"]["frames_archive"]["bytes"], 9)
            self.assertEqual(request["headers"]["Authorization"], "[redacted]")
            response_record = events["gateway.response"]
            self.assertIn("erase-1", response_record["body"])
            self.assertEqual(response_record["headers"]["Set-Cookie"], "[redacted]")
            self.assertEqual(response_record["status"], 200)

    def test_shape_telemetry_reports_first_and_reuse(self) -> None:
        events: list[dict] = []
        client = self.make_client(FakeSession([]), progress=events.append)
        first = client._record_shape(frames=33, width=320, height=208, steps=12, iterations=1)
        second = client._record_shape(frames=33, width=320, height=208, steps=12, iterations=1)
        different = client._record_shape(frames=33, width=384, height=208, steps=12, iterations=1)
        self.assertFalse(first)
        self.assertTrue(second)
        self.assertFalse(different)
        self.assertEqual(
            [(event["repeat"], event["unique_shapes"]) for event in events],
            [(False, 1), (True, 1), (False, 2)],
        )

    def test_delete_job_does_not_wait_for_busy_retry(self) -> None:
        session = FakeSession(
            [
                FakeResponse(
                    503,
                    body={"error": {"code": "server_busy", "message": "busy"}},
                    headers={"Retry-After": "30"},
                )
            ]
        )
        client = self.make_client(session, busy_timeout=30.0)
        client._delete_job("job-1")
        self.assertEqual(len(session.calls), 1)
        self.assertEqual(session.calls[0][0], "DELETE")


if __name__ == "__main__":
    unittest.main()
