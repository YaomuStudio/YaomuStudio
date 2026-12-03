"""成品合成 Adapter（节点 08，mlstools ``video_merge``）。

契约以 mlstools 1.0.x 的 ``--tool video_merge`` 为准：argv 固定
``--tool video_merge --input <json>``（内联 JSON），不构造文档外参数。
成功判定以 ``TASK_RESULT_INFO:{"code":0,...}`` 与产物存在/非空为准。

与 ffmpeg 原生 ``video_merge``/``burn_subtitles`` 的关系：Core 把 08 混片节点
路由到本适配器（adapter_id=mlstools_mix）；``MLSTOOLS_BIN`` 未注入时本适配器
describe 报 not-ready，执行报可读失败，不静默回退 ffmpeg（保持单一事实来源）。

映射（Core 计划 → vm.json）：
- ``video_src`` / ``input`` → ``video_url``
- ``audio_inputs`` 中 volume≥0.99 的配音轨 → ffmpeg 预混为单一 ``voice_audio.url``（pcm WAV）
- ``audio_inputs`` 中 volume<0.99 且不等于视频源的背景轨 → ``ambience_audio.url``
- ``subtitle`` → ``subtitle_list[0].url``（overlay=true）
- ``out`` → ``output_path``

mlstools 的 stdout/stderr 可能含字幕正文，不转发原文；只发受控阶段行。
"""

from __future__ import annotations

import json
import logging
import os
import subprocess
import threading
import time
from collections.abc import Callable, Mapping, Sequence
from typing import Any

from .capability_common import (
    CapabilityCanceled,
    CapabilityError,
    CapabilityFailed,
    CapabilityInvalidParams,
    artifact_entry,
    reject_unknown,
    require_existing_input_path,
    resolve_output_path,
)
from .executor import isolated_process_kwargs, terminate_process_tree
from .ffmpeg import AudioMixInput, build_mix_argv, resolve_execution_tools
from .protocol import ExecutionRequest
from .translate import _RESULT_MARKER, _TailBuffer, _drain, _task_result_code

LOGGER = logging.getLogger("yaomustudio_runner.mix")

ENV_MLSTOOLS_BIN = "MLSTOOLS_BIN"
DEFAULT_TIMEOUT_S = 4 * 3600
MAX_TIMEOUT_S = 24 * 3600
_CAPTURE_CHUNK = 8192
HEARTBEAT_INTERVAL_S = 10.0

_PARAM_KEYS = frozenset(
    {"op", "video_src", "audio_inputs", "subtitle", "style", "out", "overwrite"}
)
_BURN_PARAM_KEYS = frozenset({"op", "input", "subtitle", "out", "style", "overwrite"})

VOICE_VOLUME_THRESHOLD = 0.99
_VOICE_TRACK_NAME = "voice.wav"

_OVERLAY_BOTTOM = "subtitle_bottom_line1"
_OVERLAY_DEFAULT = "default"


class MixRuntimeUnavailable(CapabilityError):
    """mlstools 未注入/不可执行；Core 映射为媒体工具不可用。"""

    code = "MEDIA_TOOL_UNAVAILABLE"
    retryable = False


def resolve_mlstools_bin(environ: Mapping[str, str] | None = None) -> str:
    env = os.environ if environ is None else environ
    raw = env.get(ENV_MLSTOOLS_BIN, "").strip()
    if not raw:
        raise MixRuntimeUnavailable(f"未注入 {ENV_MLSTOOLS_BIN}：无法启动 mlstools 合成")
    if len(raw) > 4096 or "\x00" in raw or any(ord(ch) < 0x20 for ch in raw):
        raise MixRuntimeUnavailable(f"{ENV_MLSTOOLS_BIN} 含非法字符")
    if not os.path.isabs(raw):
        raise MixRuntimeUnavailable(f"{ENV_MLSTOOLS_BIN} 必须是绝对路径")
    real = os.path.realpath(raw)
    if not os.path.isfile(real):
        raise MixRuntimeUnavailable(f"{ENV_MLSTOOLS_BIN} 不是可读文件")
    if os.name != "nt" and not os.access(real, os.X_OK):
        raise MixRuntimeUnavailable(f"{ENV_MLSTOOLS_BIN} 不可执行")
    return real


def _split_voice_ambience(
    items: Sequence[AudioMixInput],
    video_src: str,
) -> tuple[list[AudioMixInput], AudioMixInput | None]:
    """按音量拆分配音轨与背景轨；背景轨等于视频源时视为视频自带音轨，不外传。"""

    voice: list[AudioMixInput] = []
    ambience: AudioMixInput | None = None
    for item in items:
        if item.volume >= VOICE_VOLUME_THRESHOLD:
            voice.append(item)
        elif os.path.realpath(item.path) != os.path.realpath(video_src):
            ambience = item
    return voice, ambience


def _parse_audio_inputs(value: object) -> list[AudioMixInput]:
    if isinstance(value, (str, bytes)) or not isinstance(value, Sequence):
        raise CapabilityInvalidParams("audio_inputs 必须是数组")
    items: list[AudioMixInput] = []
    for raw in value:
        if not isinstance(raw, Mapping):
            raise CapabilityInvalidParams("audio_inputs 每一项必须是对象")
        unknown = set(raw) - frozenset({"path", "volume", "start_ms"})
        if unknown:
            raise CapabilityInvalidParams(f"audio_inputs 含未知字段: {sorted(unknown)}")
        path = raw.get("path")
        if not isinstance(path, str) or not path:
            raise CapabilityInvalidParams("audio_inputs[].path 必须是字符串")
        volume = raw.get("volume", 1.0)
        if isinstance(volume, bool) or not isinstance(volume, (int, float)):
            raise CapabilityInvalidParams("audio_inputs[].volume 必须是数字")
        start_ms = raw.get("start_ms", 0)
        if isinstance(start_ms, bool) or not isinstance(start_ms, int):
            raise CapabilityInvalidParams("audio_inputs[].start_ms 必须是整数")
        items.append(AudioMixInput(path=path, volume=float(volume), start_ms=int(start_ms)))
    return items


def _subtitle_entry(subtitle_path: str, overlay_type: str) -> dict[str, Any]:
    return {
        "url": subtitle_path,
        "overlay": True,
        "overlay_type": overlay_type,
    }


def _build_payload(
    video_url: str,
    voice_url: str | None,
    ambience: AudioMixInput | None,
    subtitle_path: str,
    output_path: str,
    overlay_type: str,
) -> dict[str, Any]:
    payload: dict[str, Any] = {
        "video_url": video_url,
        "video_an": True,
        "subtitle_list": [_subtitle_entry(subtitle_path, overlay_type)],
        "output_path": output_path,
    }
    if voice_url:
        payload["voice_audio"] = {"url": voice_url, "volume": 1, "adaptive_loudness": True}
    if ambience is not None:
        payload["ambience_audio"] = {
            "url": ambience.path,
            "volume": ambience.volume,
            "adaptive_loudness": True,
        }
    return payload


def _start_heartbeat(
    log: Callable[[str, str], None] | None,
    stop_event: threading.Event,
) -> threading.Thread | None:
    if log is None:
        return None

    def pump() -> None:
        started = time.monotonic()
        while not stop_event.wait(HEARTBEAT_INTERVAL_S):
            seconds = max(1, int(time.monotonic() - started))
            log("runner", f"合成执行中，已用时 {seconds} 秒")

    thread = threading.Thread(target=pump, name="yaomu-mix-heartbeat", daemon=True)
    thread.start()
    return thread


class MixAdapter:
    adapter_id = "mlstools_mix"

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._cancel_event = threading.Event()
        self._last_argv: tuple[str, ...] | None = None

    @property
    def last_argv(self) -> tuple[str, ...] | None:
        return self._last_argv

    def describe(self) -> Mapping[str, Any]:
        try:
            resolve_mlstools_bin()
            return {"id": self.adapter_id, "ready": True, "executors": ["mlstools"]}
        except CapabilityError as exc:
            return {"id": self.adapter_id, "ready": False, "reason": exc.code}

    def probe(self, params: Mapping[str, Any] | None = None) -> Mapping[str, Any]:
        del params
        resolve_mlstools_bin()
        return {"ok": True, "executor": "mlstools"}

    def execute(
        self,
        request: ExecutionRequest,
        *,
        cancel_event: threading.Event | None = None,
        log: Callable[[str, str], None] | None = None,
    ) -> dict[str, Any]:
        params = dict(request.params)
        op = params.get("op")
        if op == "burn_subtitles":
            reject_unknown(params, _BURN_PARAM_KEYS, label="mix params")
            video_url = require_existing_input_path(params.get("input"), field="input")
            audio_items: list[AudioMixInput] = []
            overlay_type = _OVERLAY_DEFAULT
        elif op == "video_merge":
            reject_unknown(params, _PARAM_KEYS, label="mix params")
            video_url = require_existing_input_path(params.get("video_src"), field="video_src")
            audio_items = _parse_audio_inputs(params.get("audio_inputs", []))
            overlay_type = _OVERLAY_BOTTOM
        else:
            raise CapabilityInvalidParams("mlstools mix 仅支持 video_merge / burn_subtitles")

        subtitle_path = require_existing_input_path(params.get("subtitle"), field="subtitle")
        out_rel = params.get("out")
        if not isinstance(out_rel, str) or not out_rel:
            raise CapabilityInvalidParams("out 必须是非空相对路径")

        mlstools_bin = resolve_mlstools_bin()
        os.makedirs(request.output_dir, exist_ok=True)
        output_abs = resolve_output_path(request.output_dir, out_rel)

        voice_url: str | None = None
        ambience: AudioMixInput | None = None
        if audio_items:
            voice, ambience = _split_voice_ambience(audio_items, video_url)
            if len(voice) == 1 and voice[0].start_ms == 0:
                # 单一零起点配音轨直接引用，避免无谓重编码。
                voice_url = voice[0].path
            elif voice:
                tools = resolve_execution_tools()
                if tools.ffmpeg is None:
                    raise MixRuntimeUnavailable("未注入 FFMPEG_BIN：无法预混配音轨")
                voice_abs = os.path.join(request.output_dir, _VOICE_TRACK_NAME)
                argv_voice = build_mix_argv(
                    voice,
                    voice_abs,
                    tools.ffmpeg,
                    audio_codec="pcm_s16le",
                    overwrite=True,
                )
                self._run_ffmpeg(argv_voice, cancel_event or threading.Event())
                voice_url = voice_abs

        payload = _build_payload(video_url, voice_url, ambience, subtitle_path, output_abs, overlay_type)
        argv = [mlstools_bin, "--tool", "video_merge", "--input", json.dumps(payload, ensure_ascii=False)]
        with self._lock:
            self._cancel_event = cancel_event or threading.Event()
            active_cancel = self._cancel_event
            self._last_argv = tuple(argv)

        LOGGER.info("mix mlstools 启动 task=%s op=%s", request.task_id, op)
        if log is not None:
            log("runner", "启动 mlstools 视频合成")
        heartbeat_stop = threading.Event()
        heartbeat = _start_heartbeat(log, heartbeat_stop)
        try:
            exit_code, stdout_tail = self._run_mlstools(argv, cancel_event=active_cancel, timeout_s=DEFAULT_TIMEOUT_S)
        finally:
            heartbeat_stop.set()
            if heartbeat is not None:
                heartbeat.join(timeout=1.0)

        if exit_code != 0:
            code = _task_result_code(stdout_tail)
            detail = f"（{code}）" if code else ""
            raise CapabilityFailed(f"mlstools 退出码 {exit_code}{detail}")
        if not os.path.isfile(output_abs) or os.path.getsize(output_abs) <= 0:
            code = _task_result_code(stdout_tail)
            detail = f"（{code}）" if code else ""
            raise CapabilityFailed(f"mlstools 未生成有效成片{detail}")

        size = os.path.getsize(output_abs)
        if log is not None:
            log("runner", "mlstools 视频合成完成")
        LOGGER.info("mix mlstools 完成 task=%s output_bytes=%s", request.task_id, size)
        return {"outputs": [artifact_entry(out_rel, output_abs)], "executor": "mlstools"}

    def cancel(self, *, term_grace_s: float = 1.0, kill_grace_s: float = 5.0) -> bool:
        del term_grace_s, kill_grace_s
        with self._lock:
            self._cancel_event.set()
        return True

    def _run_ffmpeg(self, argv: list[str], cancel_event: threading.Event) -> None:
        """预混配音轨；沿用受控 ffmpeg 进程语义，失败可读。"""

        try:
            proc = subprocess.Popen(
                argv,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                shell=False,
                close_fds=True,
                **isolated_process_kwargs(),
            )
        except (FileNotFoundError, PermissionError, OSError) as exc:
            raise MixRuntimeUnavailable("无法启动 ffmpeg 预混配音轨") from exc
        stdout = proc.communicate()[0]
        if proc.returncode != 0:
            raise CapabilityFailed(f"ffmpeg 预混配音轨失败（退出码 {proc.returncode}）")
        del stdout

    def _run_mlstools(
        self,
        argv: list[str],
        *,
        cancel_event: threading.Event,
        timeout_s: float,
    ) -> tuple[int, bytes]:
        try:
            proc = subprocess.Popen(
                argv,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                shell=False,
                close_fds=True,
                env=dict(os.environ),
                **isolated_process_kwargs(),
            )
        except (FileNotFoundError, PermissionError, OSError) as exc:
            raise MixRuntimeUnavailable("无法启动 mlstools 视频合成") from exc

        stdout_tail = _TailBuffer(64 * 1024)
        stderr_tail = _TailBuffer(64 * 1024)
        readers = [
            threading.Thread(target=_drain, args=(proc.stdout, stdout_tail), daemon=True),
            threading.Thread(target=_drain, args=(proc.stderr, stderr_tail), daemon=True),
        ]
        for reader in readers:
            reader.start()

        pgid = None if os.name == "nt" else proc.pid
        deadline = time.monotonic() + timeout_s
        try:
            while True:
                if cancel_event.is_set():
                    confirmed = terminate_process_tree(proc, pgid=pgid, term_grace_s=1.0, kill_grace_s=5.0)
                    if not confirmed:
                        raise CapabilityFailed("mlstools 取消后进程树未确认退出")
                    raise CapabilityCanceled("mlstools 合成已取消")
                code = proc.poll()
                if code is not None:
                    break
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    terminate_process_tree(proc, pgid=pgid, term_grace_s=1.0, kill_grace_s=5.0)
                    raise CapabilityFailed(f"mlstools 合成超时（{timeout_s:.0f}s）")
                time.sleep(min(0.05, remaining))
        finally:
            for reader in readers:
                reader.join(timeout=2.0)
            for stream in (proc.stdout, proc.stderr):
                if stream is not None:
                    try:
                        stream.close()
                    except (OSError, ValueError):
                        pass
        return code, stdout_tail.value()
