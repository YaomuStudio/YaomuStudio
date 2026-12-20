"""字幕擦除 P0 运行时：安全进度、无进展超时与远端作业清理。"""

from __future__ import annotations

import sys
import tempfile
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

import _helpers  # noqa: F401  # 把 runner/src 加入 sys.path

from yaomustudio_runner import subtitle_erase
from yaomustudio_runner.capability_common import (
    CAPABILITY_BUSY,
    CAPABILITY_GPU_OOM,
    CAPABILITY_TIMEOUT,
    CapabilityBusy,
    CapabilityCanceled,
    CapabilityGpuOutOfMemory,
    CapabilityTimedOut,
)


class FakeClient:
    def __init__(self, *, code: int | None = None, delay_ticks: int = 0) -> None:
        self._code = code
        self._ticks = delay_ticks
        self.terminated = False

    def poll(self) -> int | None:
        if self._ticks > 0:
            self._ticks -= 1
            return None
        return self._code

    def terminate(self) -> bool:
        self.terminated = True
        return True


class ProgressTrackerTests(unittest.TestCase):
    def test_tracker_reads_complete_lines_and_tracks_active_jobs(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "progress.jsonl"
            path.write_text(
                '{"event":"job_submitted","job_id":"job-1"}\n'
                '{"event":"job_status","job_id":"job-1","status":"running"}\n'
                '{"event":"partial"',
                encoding="utf-8",
            )
            tracker = subtitle_erase._EraseProgressTracker(path)
            events, advanced = tracker.poll()
            self.assertTrue(advanced)
            self.assertEqual([event["event"] for event in events], ["job_submitted", "job_status"])
            self.assertEqual(tracker.active_job_ids(), ["job-1"])

            with path.open("a", encoding="utf-8") as handle:
                handle.write(',"job_id":"job-1"}\n{"event":"job_deleted","job_id":"job-1"}\n')
            events, advanced = tracker.poll()
            self.assertTrue(advanced)
            self.assertEqual(events[0]["event"], "partial")
            self.assertEqual(tracker.active_job_ids(), [])

    def test_tracker_records_last_safe_error_code(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "progress.jsonl"
            path.write_text('{"event":"error","code":"server_busy\\n泄露"}\n', encoding="utf-8")
            tracker = subtitle_erase._EraseProgressTracker(path)
            tracker.poll()
            self.assertEqual(tracker.last_error_code(), "server_busy")

    def test_progress_formatter_never_echoes_subtitle_text_or_paths(self) -> None:
        message = subtitle_erase._format_progress_event(
            {
                "event": "unit_start",
                "index": 1,
                "total": 3,
                "frames": 25,
                "text": "机密字幕",
                "path": "/tmp/secret.srt",
            }
        )
        self.assertIsNotNone(message)
        self.assertIn("第 1/3 段", message)
        self.assertNotIn("机密", message)
        self.assertNotIn("/tmp", message)

    def test_busy_and_error_messages_are_readable(self) -> None:
        busy = subtitle_erase._format_progress_event(
            {"event": "busy_retry", "status_code": 503, "code": "server_busy", "wait_s": 2.5}
        )
        self.assertIn("HTTP 503 server_busy", busy)
        self.assertIn("2.5s", busy)
        err = subtitle_erase._format_progress_event({"event": "error", "code": "job_timeout"})
        self.assertEqual(err, "字幕擦除错误：job_timeout")

    def test_shape_progress_reports_reuse_and_unique_count(self) -> None:
        first = subtitle_erase._format_progress_event(
            {
                "event": "shape",
                "frames": 33,
                "width": 320,
                "height": 208,
                "steps": 12,
                "iterations": 1,
                "repeat": False,
                "unique_shapes": 1,
            }
        )
        self.assertIn("33 帧 320x208", first)
        self.assertIn("首次", first)
        self.assertIn("已见 1 种", first)
        reuse = subtitle_erase._format_progress_event(
            {
                "event": "shape",
                "frames": 33,
                "width": 320,
                "height": 208,
                "repeat": True,
                "unique_shapes": 2,
            }
        )
        self.assertIn("复用", reuse)


class WaitClientTests(unittest.TestCase):
    def setUp(self) -> None:
        self._old_poll = subtitle_erase.PROGRESS_POLL_S
        subtitle_erase.PROGRESS_POLL_S = 0.01

    def tearDown(self) -> None:
        subtitle_erase.PROGRESS_POLL_S = self._old_poll

    def test_wait_logs_safe_progress_and_returns_exit_code(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "progress.jsonl"
            path.write_text(
                '{"event":"plan","subtitle_items":2,"units":1}\n'
                '{"event":"job_submitted","job_id":"job-1"}\n',
                encoding="utf-8",
            )
            tracker = subtitle_erase._EraseProgressTracker(path)
            logs: list[tuple[str, str]] = []
            client = FakeClient(code=0)
            code = subtitle_erase._wait_client_with_progress(
                client,  # type: ignore[arg-type]
                cancel_event=threading.Event(),
                tracker=tracker,
                idle_timeout_s=1.0,
                hard_timeout_s=2.0,
                log=lambda stream, text: logs.append((stream, text)),
            )
            self.assertEqual(code, 0)
            self.assertEqual(tracker.active_job_ids(), ["job-1"])
            messages = [text for _, text in logs]
            self.assertTrue(any("擦除计划" in item for item in messages))
            self.assertTrue(any("job-1" in item for item in messages))

    def test_wait_raises_timed_out_on_no_progress(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            tracker = subtitle_erase._EraseProgressTracker(Path(tmp) / "progress.jsonl")
            client = FakeClient(code=None)
            with self.assertRaises(CapabilityTimedOut) as raised:
                subtitle_erase._wait_client_with_progress(
                    client,  # type: ignore[arg-type]
                    cancel_event=threading.Event(),
                    tracker=tracker,
                    idle_timeout_s=0.03,
                    hard_timeout_s=1.0,
                    log=None,
                )
            self.assertTrue(client.terminated)
            self.assertEqual(raised.exception.code, CAPABILITY_TIMEOUT)
            self.assertTrue(raised.exception.retryable)
            self.assertIn("无进展", raised.exception.message)

    def test_wait_respects_cancel(self) -> None:
        event = threading.Event()
        event.set()
        client = FakeClient(code=None, delay_ticks=1000)
        with self.assertRaises(CapabilityCanceled):
            subtitle_erase._wait_client_with_progress(
                client,  # type: ignore[arg-type]
                cancel_event=event,
                tracker=None,
                idle_timeout_s=1.0,
                hard_timeout_s=2.0,
                log=None,
            )
        self.assertTrue(client.terminated)

    def test_busy_error_is_retryable(self) -> None:
        error = CapabilityBusy("字幕擦除网关繁忙，请稍后重试")
        self.assertEqual(error.code, CAPABILITY_BUSY)
        self.assertTrue(error.retryable)

    def test_gpu_oom_client_exit_maps_to_gpu_oom_capability(self) -> None:
        with self.assertRaises(CapabilityGpuOutOfMemory) as raised:
            subtitle_erase._raise_for_client_exit(1, "gpu_oom")
        self.assertEqual(raised.exception.code, CAPABILITY_GPU_OOM)
        self.assertTrue(raised.exception.retryable)


class CancelRemoteJobsTests(unittest.TestCase):
    def test_cancel_sends_delete_with_model_and_authorization(self) -> None:
        seen: list[tuple[str, str | None, str | None]] = []

        class Handler(BaseHTTPRequestHandler):
            def do_DELETE(self) -> None:  # noqa: N802
                seen.append((self.path, self.headers.get("Authorization"), self.headers.get("Accept")))
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b"{}")

            def log_message(self, format: str, *args: object) -> None:
                del format, args

        server = HTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            host, port = server.server_address
            logs: list[tuple[str, str]] = []
            subtitle_erase._cancel_remote_jobs(
                f"http://{host}:{port}",
                "aodianyun/MiniMax-Remover:1.0.5",
                ["job/1"],
                env={"FLASHCLI_API_KEY": "secret-token"},
                log=lambda stream, text: logs.append((stream, text)),
            )
            self.assertEqual(
                seen,
                [
                    (
                        "/v1/video/erase/jobs/job%2F1?model=aodianyun%2FMiniMax-Remover%3A1.0.5",
                        "Bearer secret-token",
                        "application/json",
                    )
                ],
            )
            self.assertTrue(any("已请求取消 1 个" in text for _, text in logs))
        finally:
            server.shutdown()
            server.server_close()
            thread.join(timeout=2)


class EraseCheckpointRuntimeTests(unittest.TestCase):
    def test_source_fingerprint_is_stable_and_changes_with_inputs(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "input.mp4").write_bytes(b"video")
            (root / "base.mp4").write_bytes(b"base")
            (root / "positions.json").write_text("[]", encoding="utf-8")
            gateway = {
                "engine": "flashrt-minimax-remover",
                "model": "zibojia/minimax-remover",
                "version": 1,
                "limits": {"max_frames": 121, "max_pixels": 103680},
                "runtime": {"precision": "int8", "route": "int8-graph"},
            }
            kwargs = dict(
                input_path=str(root / "input.mp4"),
                base_path=str(root / "base.mp4"),
                positions_path=str(root / "positions.json"),
                subtitle_positions=None,
                fps=30.0,
                model="zibojia/minimax-remover",
                max_pixels=103680,
                crop_expansion=0,
                gateway_info=gateway,
            )
            first = subtitle_erase.build_erase_source_fingerprint(**kwargs)
            self.assertEqual(len(first), 64)
            self.assertEqual(first, subtitle_erase.build_erase_source_fingerprint(**kwargs))

            changed = dict(kwargs, model="other/model")
            self.assertNotEqual(first, subtitle_erase.build_erase_source_fingerprint(**changed))
            changed_gateway = dict(gateway, version=2)
            self.assertNotEqual(
                first,
                subtitle_erase.build_erase_source_fingerprint(
                    **dict(kwargs, gateway_info=changed_gateway)
                ),
            )
            (root / "positions.json").write_text("[{}]", encoding="utf-8")
            self.assertNotEqual(
                first, subtitle_erase.build_erase_source_fingerprint(**kwargs)
            )

    def test_prune_erase_cache_keeps_recent_entries_and_drops_old_or_excess(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            now = 2_000_000_000.0
            for index, age_s in enumerate([100, 200, 300, 400, 500]):
                child = root / f"entry-{index}"
                child.mkdir()
                import os

                os.utime(child, (now - age_s, now - age_s))
            old = root / "old"
            old.mkdir()
            import os

            os.utime(
                old,
                (now - subtitle_erase.ERASE_CACHE_PRUNE_AGE_S - 1,) * 2,
            )
            subtitle_erase._prune_erase_cache(root, now=now)
            remaining = sorted(p.name for p in root.iterdir())
            self.assertNotIn("old", remaining)
            self.assertLessEqual(len(remaining), subtitle_erase.ERASE_CACHE_KEEP_ENTRIES)
            self.assertNotIn("entry-4", remaining)
            self.assertIn("entry-0", remaining)

    def test_argv_includes_checkpoint_only_when_both_values_present(self) -> None:
        base = dict(
            python_bin="python3",
            script_path="/script.py",
            frames_dir="/frames",
            positions_file="/positions.json",
            output_dir="/out",
            server_url="http://127.0.0.1:8790",
            model="zibojia/minimax-remover",
            crop_fixed_expansion_px=0,
        )
        plain = subtitle_erase.build_subtitle_remover_argv(**base)
        self.assertNotIn("--checkpoint-root", plain)
        self.assertNotIn("--source-fingerprint", plain)
        with_checkpoint = subtitle_erase.build_subtitle_remover_argv(
            **base,
            checkpoint_root="/cache/subtitle_erase",
            source_fingerprint="a" * 64,
        )
        self.assertIn("--checkpoint-root", with_checkpoint)
        self.assertEqual(
            with_checkpoint[with_checkpoint.index("--checkpoint-root") + 1],
            "/cache/subtitle_erase",
        )
        self.assertEqual(
            with_checkpoint[with_checkpoint.index("--source-fingerprint") + 1],
            "a" * 64,
        )


if __name__ == "__main__":
    unittest.main()
