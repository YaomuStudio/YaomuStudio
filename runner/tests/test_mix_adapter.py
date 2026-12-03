"""应用内媒体工具：mlstools video_merge 的 vm.json 映射与产物校验。"""

from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import _helpers  # noqa: F401

from yaomustudio_runner.mix import MlstoolsVideoMerge

SRT = "1\n00:00:00,000 --> 00:00:01,000\n你好\n\n"


class MlstoolsVideoMergeTests(unittest.TestCase):
    def setUp(self) -> None:
        self._temp = tempfile.TemporaryDirectory()
        self.addCleanup(self._temp.cleanup)
        self.root = Path(self._temp.name)
        self.output_dir = self.root / "attempt"
        self.output_dir.mkdir()
        self.video = self.root / "src.mp4"
        self.video.write_bytes(b"v")
        self.srt = self.root / "sub.srt"
        self.srt.write_text(SRT, encoding="utf-8")
        self.runner = MlstoolsVideoMerge()

    def _write_fake_mlstools(self, *, exit_code: int = 0) -> Path:
        source = (
            "import json, pathlib, sys\n"
            "args = sys.argv\n"
            "payload = json.loads(args[args.index('--input') + 1])\n"
            "pathlib.Path(payload['output_path']).write_text('x')\n"
            f"raise SystemExit({exit_code})\n"
        )
        if os.name == "nt":
            script = self.root / "mlstools_fake.py"
            script.write_text(source, encoding="utf-8")
            shim = self.root / "mlstools.cmd"
            shim.write_text(
                "@echo off\r\n"
                f'"{sys.executable}" "%~dp0mlstools_fake.py" %*\r\n',
                encoding="utf-8",
                newline="",
            )
            return shim
        script = self.root / "mlstools"
        script.write_text("#!/usr/bin/env python3\n" + source, encoding="utf-8")
        os.chmod(script, 0o755)
        return script

    def _run(self, script: Path, params: dict) -> str:
        with mock.patch.dict(os.environ, {"MLSTOOLS_BIN": str(script)}, clear=False):
            return self.runner.run(
                params,
                task_id="task-mix",
                output_dir=str(self.output_dir),
                ffmpeg_bin="",
                cancel_event=None,
            )

    def test_burn_subtitles_maps_video_and_subtitle(self) -> None:
        script = self._write_fake_mlstools()
        output_abs = self._run(
            script,
            {"op": "burn_subtitles", "input": str(self.video), "subtitle": str(self.srt), "out": "out.mp4"},
        )
        self.assertTrue(output_abs.endswith("out.mp4"))
        argv = self.runner.last_argv
        self.assertEqual(argv[1:4], ("--tool", "video_merge", "--input"))
        payload = json.loads(argv[4])
        self.assertEqual(payload["video_url"], str(self.video.resolve()))
        self.assertEqual(payload["subtitle_list"][0]["url"], str(self.srt.resolve()))
        self.assertTrue(payload["subtitle_list"][0]["overlay"])
        self.assertNotIn("voice_audio", payload)

    def test_video_merge_single_voice_shortcuts_premix(self) -> None:
        voice = self.root / "voice.wav"
        voice.write_bytes(b"v")
        script = self._write_fake_mlstools()
        self._run(
            script,
            {
                "op": "video_merge",
                "video_src": str(self.video),
                "audio_inputs": [
                    {"path": str(voice), "volume": 1, "start_ms": 0},
                    {"path": str(self.video), "volume": 0.3},
                ],
                "subtitle": str(self.srt),
                "out": "out.mp4",
            },
        )
        payload = json.loads(self.runner.last_argv[4])
        self.assertEqual(payload["voice_audio"]["url"], str(voice))
        # 背景轨等于视频源：不重复作为 ambience_audio 外传
        self.assertNotIn("ambience_audio", payload)

    def test_missing_bin_is_media_tool_unavailable(self) -> None:
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("MLSTOOLS_BIN", None)
            with self.assertRaises(Exception) as ctx:
                self.runner.run(
                    {"op": "burn_subtitles", "input": str(self.video), "subtitle": str(self.srt), "out": "out.mp4"},
                    task_id="task-mix",
                    output_dir=str(self.output_dir),
                    ffmpeg_bin="",
                    cancel_event=None,
                )
        self.assertEqual(ctx.exception.code, "MEDIA_TOOL_UNAVAILABLE")
