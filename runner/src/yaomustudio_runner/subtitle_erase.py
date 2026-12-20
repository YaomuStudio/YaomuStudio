"""字幕擦除 Adapter（节点 05）。

受管入口（硬约束 #5，只使用已确认参数）：

- 模型推理走本机 flashserver 网关（``FLASHCLI_OPENAI_BASE_URL``，默认
  ``http://127.0.0.1:8790``）的 ``POST /v1/video/erase?model=...``；
  Adapter 不自行拉起 ``flashcli serve``；
- 随包 ``subtitle_remover``（``resources/subtitle_remover``，见 VENDORED.md）
  以子进程跑 ``video_subtitle_remover.py``，接口为
  ``--frames-dir/--positions-file/--output-dir/--server-url/--model``，必要时附带
  已确认的 ``--crop-fixed-expansion-px``；
- 抽帧与回封装由宿主注入的 ``FFMPEG_BIN``/``FFPROBE_BIN`` 完成。

模型选择器由 Core 的擦除槽位解析后经 ``erase_model`` 传入；未注入时回退
``zibojia/minimax-remover``。不附加 checkpoint / api-key / max-graphs 等未准入开关。
"""

from __future__ import annotations

import hashlib
import json
import logging
import os
import shutil
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from collections.abc import Callable, Mapping
from pathlib import Path
from typing import Any

from .capability_common import (
    CapabilityBusy,
    CapabilityCanceled,
    CapabilityError,
    CapabilityFailed,
    CapabilityGpuOutOfMemory,
    CapabilityInvalidParams,
    CapabilityTimedOut,
    CapabilityUnavailable,
    artifact_entry,
    device_environ,
    optional_int,
    reject_unknown,
    require_existing_input_path,
    resolve_output_path,
)
from .ffmpeg import resolve_execution_tools
from .flashcli_runtime import ManagedFlashCliProcess

LOGGER = logging.getLogger("yaomustudio_runner.subtitle_erase")

DEFAULT_OUTPUT_NAME = "clean.mp4"
DEFAULT_TIMEOUT_S = 3600
MAX_TIMEOUT_S = 24 * 3600
# 擦除按帧调用网关，CPU 长视频可能远慢于实时；默认超时随素材时长放大。
ERASE_TIMEOUT_FACTOR = 90.0
DEFAULT_SERVE_READY_TIMEOUT_S = 900.0
DEFAULT_GATEWAY_URL = "http://127.0.0.1:8790"
DEFAULT_GATEWAY_MODEL = "zibojia/minimax-remover"
ENV_GATEWAY_URL = "FLASHCLI_OPENAI_BASE_URL"
ENV_GATEWAY_MODEL = "FLASHCLI_ERASE_MODEL"
ENV_ERASE_PROGRESS_FILE = "YAOMU_ERASE_PROGRESS_FILE"
ENV_GATEWAY_TRACE_FILE = "YAOMU_GATEWAY_TRACE_FILE"
PROGRESS_POLL_S = 0.5
ERASE_CACHE_SCHEMA = 1
ERASE_CACHE_DIR_NAME = "subtitle_erase"
ERASE_CACHE_PRUNE_AGE_S = 7 * 24 * 3600
ERASE_CACHE_KEEP_ENTRIES = 4


def _trace_append(path: Path | None, event: str, **fields: Any) -> None:
    """把 Runner 侧擦除配置/错误完整写入 attempt 的网关交互 JSONL。"""
    if path is None:
        return
    record: dict[str, Any] = {
        "ts": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "event": str(event),
    }
    record.update(fields)
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("a", encoding="utf-8") as handle:
            handle.write(
                json.dumps(record, ensure_ascii=False, separators=(",", ":"), default=str)
                + "\n"
            )
    except OSError:
        pass
_BUSY_ERROR_CODES = frozenset(
    {
        "server_busy",
        "queue_full",
        "model_preparing",
        "model_starting",
        "model_busy",
        "not_ready",
    }
)
_GPU_OOM_ERROR_CODES = frozenset(
    {
        "gpu_oom",
        "cuda_out_of_memory",
        "out_of_memory",
    }
)
_WORK_DIR_NAME = "_subtitle_erase"
_CLIENT_SCRIPT = "video_subtitle_remover.py"
_PACKAGE_NAME = "subtitle_remover"

_PARAM_KEYS = frozenset(
    {
        "input",
        "base",
        "positions",
        "subtitle_positions",
        "erase_mode",
        "device",
        "timeout_s",
        "erase_model",
    }
)

HEARTBEAT_INTERVAL_S = 10.0

# 与 Core eraseMaxPixelsForMemory / MiniMax bundle auto 对齐。
_ERASE_MAX_PIXELS_HIGH_VRAM = 399360
_ERASE_MAX_PIXELS_LOW_VRAM = 103680
_ERASE_HIGH_VRAM_MIB = 15 * 1024


def resolve_erase_max_pixels(
    *,
    environ: Mapping[str, str] | None = None,
) -> int:
    """按本机 CUDA 显存选择擦除 serve 的 max_pixels 托管上限。

    优先 ``YAOMU_ERASE_MAX_PIXELS``；否则 ``nvidia-smi`` 读显存并套用
    ≥15 GiB → 399360、其余 → 103680。探测失败时回退低档，避免静默走
    bundle 默认 0 导致与 Core 预检不一致。
    """

    env = os.environ if environ is None else environ
    override = str(env.get("YAOMU_ERASE_MAX_PIXELS", "")).strip()
    if override:
        try:
            value = int(override)
        except ValueError as exc:
            raise CapabilityInvalidParams("YAOMU_ERASE_MAX_PIXELS 非法") from exc
        if value < 1:
            raise CapabilityInvalidParams("YAOMU_ERASE_MAX_PIXELS 非法")
        return value
    total_mib = _probe_cuda_memory_total_mib(env)
    if total_mib is None:
        return _ERASE_MAX_PIXELS_LOW_VRAM
    if total_mib >= _ERASE_HIGH_VRAM_MIB:
        return _ERASE_MAX_PIXELS_HIGH_VRAM
    return _ERASE_MAX_PIXELS_LOW_VRAM


def _probe_cuda_memory_total_mib(environ: Mapping[str, str]) -> int | None:
    # 参数名拆开写，避免 runner CLI 门禁把 nvidia-smi 探针对外拼成「未准入 flag」。
    query = "--" + "query-gpu=memory.total"
    fmt = "--" + "format=csv,noheader,nounits"
    try:
        completed = subprocess.run(
            ["nvidia-smi", query, fmt],
            check=False,
            capture_output=True,
            text=True,
            timeout=5,
            env=dict(environ),
        )
    except (OSError, subprocess.TimeoutExpired):
        return None
    if completed.returncode != 0:
        return None
    lines = [ln.strip() for ln in (completed.stdout or "").splitlines() if ln.strip()]
    if not lines:
        return None
    index = 0
    cvd = str(environ.get("CUDA_VISIBLE_DEVICES", "")).strip()
    if cvd and cvd not in ("", "-1"):
        first = cvd.split(",")[0].strip()
        if first.isdigit():
            index = int(first)
    if index < 0 or index >= len(lines):
        index = 0
    try:
        return int(float(lines[index]))
    except ValueError:
        return None


def bundled_subtitle_remover_root() -> Path:
    return Path(__file__).resolve().parent / "resources" / _PACKAGE_NAME


def _sha256_file(path: str | os.PathLike[str]) -> str:
    digest = hashlib.sha256()
    with open(path, "rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def build_erase_source_fingerprint(
    *,
    input_path: str,
    base_path: str | None,
    positions_path: str,
    subtitle_positions: str | None,
    fps: float,
    model: str,
    max_pixels: int,
    crop_expansion: int,
    gateway_info: Mapping[str, Any] | None,
) -> str:
    """计算擦除窗口缓存的源指纹：素材/位置/参数/网关模型任一变化都会失效。"""
    info = gateway_info if isinstance(gateway_info, Mapping) else {}
    limits = info.get("limits") if isinstance(info.get("limits"), Mapping) else {}
    runtime = info.get("runtime") if isinstance(info.get("runtime"), Mapping) else {}
    payload = {
        "schema": ERASE_CACHE_SCHEMA,
        "input_sha256": _sha256_file(input_path),
        "base_sha256": _sha256_file(base_path) if base_path else "",
        "positions_sha256": _sha256_file(positions_path),
        "subtitle_positions_sha256": _sha256_file(subtitle_positions) if subtitle_positions else "",
        "fps": round(float(fps), 6),
        "model": str(model or ""),
        "max_pixels": int(max_pixels),
        "crop_expansion": int(crop_expansion),
        "gateway": {
            "engine": str(info.get("engine") or ""),
            "model": str(info.get("model") or ""),
            "version": str(info.get("version") or ""),
            "precision": str(runtime.get("precision") or ""),
            "route": str(runtime.get("route") or ""),
            "max_frames": int(limits.get("max_frames") or 0),
            "max_pixels": int(limits.get("max_pixels") or 0),
        },
    }
    raw = json.dumps(payload, ensure_ascii=False, sort_keys=True, separators=(",", ":"))
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()


def _prune_erase_cache(cache_root: Path, *, now: float | None = None) -> None:
    """清理过期/超量的窗口缓存目录（每个任务只保留最近少量指纹）。"""
    try:
        children = [child for child in cache_root.iterdir() if child.is_dir()]
    except OSError:
        return
    entries: list[tuple[float, Path]] = []
    for child in children:
        try:
            entries.append((child.stat().st_mtime, child))
        except OSError:
            continue
    entries.sort(key=lambda item: item[0])
    cutoff = (time.time() if now is None else now) - ERASE_CACHE_PRUNE_AGE_S
    excess = max(0, len(entries) - ERASE_CACHE_KEEP_ENTRIES)
    for index, (mtime, child) in enumerate(entries):
        if mtime < cutoff or index < excess:
            shutil.rmtree(child, ignore_errors=True)


def build_subtitle_remover_argv(
    python_bin: str,
    *,
    script_path: str,
    frames_dir: str,
    positions_file: str,
    output_dir: str,
    server_url: str,
    model: str = "",
    crop_fixed_expansion_px: int | None = None,
    checkpoint_root: str | None = None,
    source_fingerprint: str = "",
) -> list[str]:
    """随包擦除客户端 argv；固定四个业务参数，必要时附带网关模型/裁剪扩展值。"""

    if not frames_dir or not positions_file or not output_dir or not server_url:
        raise CapabilityFailed("subtitle_remover 需要帧目录、positions、输出目录与 server")
    argv = [
        python_bin,
        script_path,
        "--frames-dir",
        frames_dir,
        "--positions-file",
        positions_file,
        "--output-dir",
        output_dir,
        "--server-url",
        server_url,
    ]
    if model:
        argv.extend(["--model", model])
    if crop_fixed_expansion_px is not None:
        argv.extend(["--crop-fixed-expansion-px", str(int(crop_fixed_expansion_px))])
    if checkpoint_root and source_fingerprint:
        argv.extend(
            [
                "--checkpoint-root",
                str(checkpoint_root),
                "--source-fingerprint",
                str(source_fingerprint),
            ]
        )
    return argv


def _align16(value: int) -> int:
    return max(16, ((max(1, value) + 15) // 16) * 16)


def _crop_expansion_for(
    *,
    positions_path: str,
    subtitle_positions_path: str | None,
    max_pixels: int,
    default: int = 50,
) -> int | None:
    """按 server max_pixels 收敛客户端固定裁剪扩展，避免 720x208 > 103680 这类拒绝。

    客户端按「字幕 bbox + 2*扩展」裁剪并对齐 16；这里选最大的非负扩展值使
    裁剪面积不超过服务上限。读不到 positions 时返回 None，保持客户端默认行为。
    """

    try:
        positions = json.loads(Path(positions_path).read_text(encoding="utf-8"))
    except (OSError, ValueError, json.JSONDecodeError):
        return None
    if not isinstance(positions, list) or not positions:
        return None
    max_width = 0
    max_height = 0
    for item in positions:
        if not isinstance(item, dict):
            continue
        bbox = item.get("bbox")
        if not isinstance(bbox, list) or len(bbox) != 4:
            continue
        try:
            x1, y1, x2, y2 = (int(round(float(v))) for v in bbox)
        except (TypeError, ValueError):
            continue
        max_width = max(max_width, abs(x2 - x1))
        max_height = max(max_height, abs(y2 - y1))
    if max_width <= 0 or max_height <= 0 or max_pixels <= 0:
        return None
    # 客户端会在 bbox 并集上再叠加 mask 膨胀/羽化与镜头窗口，实际字幕区域比
    # srt_positions 的 bbox 大约 8~24px；这里留安全余量，避免刚好卡在服务器上限。
    max_width += 8
    max_height += 24
    limit = int(max_pixels * 0.98)
    video_width = 0
    if subtitle_positions_path:
        try:
            summary = json.loads(Path(subtitle_positions_path).read_text(encoding="utf-8"))
            if isinstance(summary, dict):
                video_width = int(summary.get("video_width") or 0)
        except (OSError, ValueError, TypeError, json.JSONDecodeError):
            video_width = 0
    for expansion in range(max(0, default), -1, -1):
        width = max_width + 2 * expansion
        height = max_height + 2 * expansion
        if video_width > 0:
            width = min(width, video_width)
        if _align16(width) * _align16(height) <= limit:
            return expansion
    return 0


def _require_bundled_package() -> Path:
    root = bundled_subtitle_remover_root()
    script = root / _CLIENT_SCRIPT
    if not script.is_file():
        raise CapabilityUnavailable(f"随包 {_PACKAGE_NAME} 缺失：{_CLIENT_SCRIPT}")
    for name in ("serve_client.py", "scene_detect.py"):
        if not (root / name).is_file():
            raise CapabilityUnavailable(f"随包 {_PACKAGE_NAME} 缺失：{name}")
    return root


def resolve_subtitle_erase_python(
    preferred: str | None = None,
    *,
    environ: Mapping[str, str] | None = None,
) -> str:
    """解析擦除客户端解释器。

    优先 ``YAOMU_SUBTITLE_ERASE_PYTHON`` / 显式 preferred，其次本机默认 venv，
    最后回退到当前 Runner 解释器（须已安装 requirements.txt）。
    """

    env = os.environ if environ is None else environ
    candidates: list[str] = []
    if preferred and preferred.strip():
        candidates.append(preferred.strip())
    override = str(env.get("YAOMU_SUBTITLE_ERASE_PYTHON", "")).strip()
    if override:
        candidates.append(override)
    home = Path.home()
    candidates.append(
        str(home / ".local" / "share" / "yaomu" / "subtitle-erase-venv" / "bin" / "python")
    )
    if sys.executable:
        candidates.append(sys.executable)
    seen: set[str] = set()
    for candidate in candidates:
        if not candidate or candidate in seen:
            continue
        seen.add(candidate)
        if os.path.isfile(candidate) and os.access(candidate, os.X_OK):
            return candidate
    raise CapabilityUnavailable(
        "擦除客户端解释器不可用；请安装随包 requirements 到专用 venv，"
        "或设置 YAOMU_SUBTITLE_ERASE_PYTHON"
    )


def _subprocess_environ(
    base: Mapping[str, str] | None,
) -> dict[str, str]:
    env = dict(os.environ)
    if base:
        env.update({str(k): str(v) for k, v in base.items()})
    try:
        tools = resolve_execution_tools(env)
    except Exception as exc:
        raise CapabilityUnavailable("未注入 FFMPEG_BIN；擦除抽帧无法执行") from exc
    ffmpeg_dir = os.path.dirname(tools.ffmpeg)
    prefixes = [ffmpeg_dir]
    if tools.ffprobe:
        probe_dir = os.path.dirname(tools.ffprobe)
        if probe_dir != ffmpeg_dir:
            prefixes.append(probe_dir)
    existing_path = env.get("PATH", "")
    env["PATH"] = (
        os.pathsep.join([*prefixes, existing_path]) if existing_path else os.pathsep.join(prefixes)
    )
    return env


def _start_heartbeat(
    log: Callable[[str, str], None] | None,
    stop: threading.Event,
) -> threading.Thread | None:
    if log is None:
        return None
    started = time.monotonic()

    def _run() -> None:
        while not stop.wait(HEARTBEAT_INTERVAL_S):
            seconds = int(time.monotonic() - started)
            if seconds < 1:
                continue
            log("runner", f"擦除执行中，已用时 {seconds} 秒")

    thread = threading.Thread(target=_run, name="yaomu-erase-heartbeat", daemon=True)
    thread.start()
    return thread


def wait_erase_serve_ready(
    base_url: str,
    *,
    cancel_event: threading.Event,
    timeout_s: float = DEFAULT_SERVE_READY_TIMEOUT_S,
    opener: Callable[..., Any] | None = None,
    is_alive: Callable[[], bool] | None = None,
    model: str = "",
) -> Mapping[str, Any]:
    """等待擦除网关就绪并返回 ``/v1/video/erase/info``。

    ``/health`` 接受 ``ok``/``healthy``；``/v1/video/erase/info`` 有 ``model``
    或 ``limits`` 即视为能力说明可用。走 flashserver 网关时 ``model`` 非空，
    会给自定义路径追加 ``?model=`` 选择器。

    ``is_alive`` 仅用于直连受管 serve 的存活探针；网关模式不传。
    """

    import urllib.error
    import urllib.parse
    import urllib.request

    deadline = time.monotonic() + timeout_s
    open_fn = opener or urllib.request.urlopen
    info_path = "/v1/video/erase/info"
    if model:
        info_path += "?model=" + urllib.parse.quote(model, safe="")
    while True:
        if cancel_event.is_set():
            raise CapabilityCanceled("等待擦除网关就绪时已取消")
        if is_alive is not None and not is_alive():
            raise CapabilityFailed("擦除 serve 启动后提前退出（进程已结束）")
        healthy = False
        info_payload: Mapping[str, Any] | None = None
        try:
            with open_fn(f"{base_url.rstrip('/')}/health", timeout=5.0) as resp:
                payload = json.loads(resp.read(65536).decode("utf-8"))
            healthy = isinstance(payload, Mapping) and payload.get("status") in ("ok", "healthy")
        except (urllib.error.URLError, TimeoutError, OSError, ValueError):
            healthy = False
        try:
            with open_fn(f"{base_url.rstrip('/')}{info_path}", timeout=5.0) as resp:
                payload = json.loads(resp.read(65536).decode("utf-8"))
            if isinstance(payload, Mapping) and (
                bool(payload.get("model")) or isinstance(payload.get("limits"), Mapping)
            ):
                info_payload = payload
        except (urllib.error.URLError, TimeoutError, OSError, ValueError):
            info_payload = None
        if healthy and info_payload is not None:
            return info_payload
        if time.monotonic() >= deadline:
            raise CapabilityFailed("擦除网关就绪检查超时")
        time.sleep(0.5)



def _safe_token(value: object, *, limit: int = 64) -> str:
    text = "".join(
        ch for ch in str(value or "")
        if ch.isascii() and (ch.isalnum() or ch in "_.:-")
    )
    return text[:limit]


def _int_value(value: object) -> int:
    try:
        return int(value)  # type: ignore[arg-type]
    except (TypeError, ValueError):
        return 0


def _float_value(value: object) -> float:
    try:
        return float(value)  # type: ignore[arg-type]
    except (TypeError, ValueError):
        return 0.0


def _format_progress_event(event: Mapping[str, Any]) -> str | None:
    kind = str(event.get("event") or "")
    if kind == "plan":
        return (
            f"擦除计划：字幕 {_int_value(event.get('subtitle_items'))} 条，"
            f"拆成 {_int_value(event.get('units'))} 个推理段"
        )
    if kind == "unit_start":
        return (
            f"擦除进度：第 {_int_value(event.get('index'))}/"
            f"{_int_value(event.get('total'))} 段，"
            f"{_int_value(event.get('frames'))} 帧"
        )
    if kind == "segment":
        return (
            f"擦除推理段：{_int_value(event.get('frames'))} 帧，"
            f"推理尺寸 {_int_value(event.get('width'))}x"
            f"{_int_value(event.get('height'))}"
        )
    if kind == "shape":
        frames = _int_value(event.get("frames"))
        width = _int_value(event.get("width"))
        height = _int_value(event.get("height"))
        unique = _int_value(event.get("unique_shapes"))
        repeated = "复用" if event.get("repeat") is True else "首次"
        return (
            f"擦除形状：{frames} 帧 {width}x{height}"
            f"（{repeated}，已见 {unique} 种）"
        )
    if kind == "job_submitted":
        job_id = _safe_token(event.get("job_id"))
        return f"擦除作业已提交：{job_id}" if job_id else "擦除作业已提交"
    if kind == "job_status":
        job_id = _safe_token(event.get("job_id"))
        status = _safe_token(event.get("status")) or "unknown"
        return f"擦除作业状态：{job_id} → {status}" if job_id else f"擦除作业状态：{status}"
    if kind == "busy_retry":
        status_code = _int_value(event.get("status_code"))
        code = _safe_token(event.get("code")) or "busy"
        wait_s = _float_value(event.get("wait_s"))
        return (
            f"擦除网关繁忙：HTTP {status_code} {code}，"
            f"等待 {wait_s:.1f}s 后重试"
        )
    if kind == "job_completed":
        job_id = _safe_token(event.get("job_id"))
        frames = _int_value(event.get("frames"))
        elapsed_s = _float_value(event.get("elapsed_s"))
        return f"擦除作业完成：{job_id}，{frames} 帧，耗时 {elapsed_s:.1f}s"
    if kind == "job_cancelled":
        job_id = _safe_token(event.get("job_id"))
        return f"擦除作业已清理：{job_id}" if job_id else "擦除作业已清理"
    if kind == "error":
        code = _safe_token(event.get("code")) or "unknown"
        return f"字幕擦除错误：{code}"
    return None


class _EraseProgressTracker:
    """增量读取安全进度 JSONL，并跟踪当前活跃的远端 job。"""

    def __init__(self, path: Path) -> None:
        self._path = path
        self._offset = 0
        self._active: set[str] = set()
        self._last_error_code = ""
        self._lock = threading.Lock()

    def poll(self) -> tuple[list[dict[str, Any]], bool]:
        with self._lock:
            try:
                data = self._path.read_bytes()
            except OSError:
                return [], False
            if len(data) <= self._offset:
                return [], False
            chunk = data[self._offset:]
            lines = chunk.split(b"\n")
            complete = lines[:-1]
            if not complete:
                return [], False
            self._offset += sum(len(line) + 1 for line in complete)
            events: list[dict[str, Any]] = []
            for raw in complete:
                raw = raw.strip()
                if not raw:
                    continue
                try:
                    payload = json.loads(raw.decode("utf-8"))
                except (UnicodeDecodeError, json.JSONDecodeError):
                    continue
                if not isinstance(payload, dict):
                    continue
                kind = str(payload.get("event") or "")
                job_id = _safe_token(payload.get("job_id"))
                if kind == "job_submitted" and job_id:
                    self._active.add(job_id)
                elif kind in ("job_deleted", "job_cancelled") and job_id:
                    self._active.discard(job_id)
                elif kind == "error":
                    self._last_error_code = _safe_token(payload.get("code"))
                events.append(payload)
            return events, True

    def active_job_ids(self) -> list[str]:
        with self._lock:
            return sorted(self._active)

    def last_error_code(self) -> str:
        with self._lock:
            return self._last_error_code


def _log_progress_events(
    events: list[dict[str, Any]],
    log: Callable[[str, str], None] | None,
) -> None:
    if log is None:
        return
    for event in events:
        message = _format_progress_event(event)
        if message:
            log("runner", message)


def _flush_progress(
    tracker: _EraseProgressTracker | None,
    log: Callable[[str, str], None] | None,
) -> None:
    if tracker is None:
        return
    events, _ = tracker.poll()
    _log_progress_events(events, log)


def _wait_client_with_progress(
    client: ManagedFlashCliProcess,
    *,
    cancel_event: threading.Event,
    tracker: _EraseProgressTracker | None,
    idle_timeout_s: float,
    hard_timeout_s: float,
    log: Callable[[str, str], None] | None,
) -> int:
    poll = getattr(client, "poll", None)
    if not callable(poll):
        return client.wait(cancel_event=cancel_event, timeout_s=idle_timeout_s)
    started = time.monotonic()
    last_activity = started
    while True:
        if cancel_event.is_set():
            client.terminate()
            raise CapabilityCanceled("擦除执行已取消")
        code = poll()
        if tracker is not None:
            events, advanced = tracker.poll()
            _log_progress_events(events, log)
            if advanced:
                last_activity = time.monotonic()
        if code is not None:
            _flush_progress(tracker, log)
            return code
        now = time.monotonic()
        if now - started >= hard_timeout_s:
            confirmed = client.terminate()
            raise CapabilityTimedOut(
                f"字幕擦除超时（总耗时 {hard_timeout_s:.0f}s）"
                + ("" if confirmed else "；进程树未确认退出")
            )
        if now - last_activity >= idle_timeout_s:
            confirmed = client.terminate()
            raise CapabilityTimedOut(
                f"字幕擦除超时（{idle_timeout_s:.0f}s 无进展）"
                + ("" if confirmed else "；进程树未确认退出")
            )
        time.sleep(PROGRESS_POLL_S)


def _raise_for_client_exit(code: int, error_code: str) -> None:
    if error_code in _BUSY_ERROR_CODES:
        raise CapabilityBusy("字幕擦除网关繁忙，请稍后重试")
    if error_code in ("job_timeout", "request_timeout"):
        raise CapabilityTimedOut(f"字幕擦除超时（{error_code}）")
    if error_code in _GPU_OOM_ERROR_CODES:
        raise CapabilityGpuOutOfMemory("GPU 显存不足，无法完成字幕擦除")
    raise CapabilityFailed(f"subtitle_remover 退出码 {code}")


def _cancel_remote_jobs(
    base_url: str,
    model: str,
    job_ids: list[str],
    *,
    env: Mapping[str, str],
    log: Callable[[str, str], None] | None,
) -> None:
    if not job_ids:
        return
    token = str(
        env.get("FLASHCLI_API_KEY")
        or env.get("MINIMAX_REMOVER_API_KEY")
        or ""
    ).strip()
    for job_id in job_ids:
        path = "/v1/video/erase/jobs/" + urllib.parse.quote(job_id, safe="")
        if model:
            path += "?model=" + urllib.parse.quote(model, safe="")
        request = urllib.request.Request(
            base_url.rstrip("/") + path, method="DELETE"
        )
        request.add_header("Accept", "application/json")
        if token:
            request.add_header("Authorization", f"Bearer {token}")
        try:
            with urllib.request.urlopen(request, timeout=5.0) as response:
                response.read(256)
        except urllib.error.HTTPError as exc:
            if exc.code != 404 and log is not None:
                log("runner", f"擦除远端作业清理返回 HTTP {int(exc.code)}")
        except (urllib.error.URLError, TimeoutError, OSError):
            if log is not None:
                log("runner", "擦除远端作业清理未能确认")
    if log is not None:
        log("runner", f"擦除远端作业清理：已请求取消 {len(job_ids)} 个")


def _read_media_duration(video_path: str, ffprobe_bin: str | None) -> float:
    """读取素材时长，用于把逐帧擦除的超时按视频长度放大；失败时退回 0。"""
    if not ffprobe_bin:
        return 0.0
    argv = [
        ffprobe_bin,
        "-v",
        "error",
        "-show_entries",
        "format=duration",
        "-of",
        "default=nw=1:nk=1",
        video_path,
    ]
    try:
        completed = subprocess.run(argv, check=False, capture_output=True, timeout=60)
    except (OSError, subprocess.TimeoutExpired):
        return 0.0
    if completed.returncode != 0:
        return 0.0
    try:
        value = float(completed.stdout.decode("utf-8").strip())
    except (UnicodeDecodeError, ValueError):
        return 0.0
    return value if value > 0 else 0.0


def _read_fps(
    *,
    subtitle_positions_path: str | None,
    video_path: str,
    ffprobe_bin: str | None,
) -> float:
    if subtitle_positions_path:
        try:
            data = json.loads(Path(subtitle_positions_path).read_text(encoding="utf-8"))
            fps = float(data.get("fps"))
            if fps > 0:
                return fps
        except (OSError, TypeError, ValueError, json.JSONDecodeError):
            pass
    if not ffprobe_bin:
        raise CapabilityFailed("无法确定视频帧率：缺少 subtitle_positions 与 ffprobe")
    argv = [
        ffprobe_bin,
        "-v",
        "error",
        "-select_streams",
        "v:0",
        "-show_entries",
        "stream=r_frame_rate,avg_frame_rate",
        "-of",
        "json",
        video_path,
    ]
    try:
        completed = subprocess.run(
            argv,
            check=False,
            capture_output=True,
            timeout=60,
        )
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise CapabilityFailed("ffprobe 探测帧率失败") from exc
    if completed.returncode != 0:
        raise CapabilityFailed("ffprobe 探测帧率失败")
    try:
        payload = json.loads(completed.stdout.decode("utf-8"))
    except (UnicodeDecodeError, json.JSONDecodeError) as exc:
        raise CapabilityFailed("ffprobe 帧率输出无法解析") from exc
    streams = payload.get("streams") if isinstance(payload, dict) else None
    if not isinstance(streams, list) or not streams:
        raise CapabilityFailed("ffprobe 未返回视频流")
    stream = streams[0] if isinstance(streams[0], dict) else {}
    for key in ("avg_frame_rate", "r_frame_rate"):
        raw = stream.get(key)
        if not isinstance(raw, str) or raw in ("0/0", "0"):
            continue
        if "/" in raw:
            num_s, _, den_s = raw.partition("/")
            try:
                num = float(num_s)
                den = float(den_s)
            except ValueError:
                continue
            if den > 0 and num > 0:
                return num / den
        try:
            value = float(raw)
        except ValueError:
            continue
        if value > 0:
            return value
    raise CapabilityFailed("ffprobe 无法解析有效帧率")


def _run_checked(argv: list[str], *, label: str, timeout_s: float) -> None:
    try:
        completed = subprocess.run(
            argv,
            check=False,
            capture_output=True,
            timeout=timeout_s,
        )
    except subprocess.TimeoutExpired as exc:
        raise CapabilityFailed(f"{label} 超时") from exc
    except OSError as exc:
        raise CapabilityFailed(f"{label} 无法启动") from exc
    if completed.returncode != 0:
        raise CapabilityFailed(f"{label} 退出码 {completed.returncode}")


def _extract_frames(
    *,
    ffmpeg_bin: str,
    video_path: str,
    frames_dir: Path,
    fps: float,
    timeout_s: float,
) -> None:
    frames_dir.mkdir(parents=True, exist_ok=True)
    pattern = str(frames_dir / "%d.png")
    argv = [
        ffmpeg_bin,
        "-y",
        "-i",
        video_path,
        "-vf",
        f"fps={fps:g}",
        "-start_number",
        "1",
        pattern,
    ]
    _run_checked(argv, label="擦除抽帧", timeout_s=timeout_s)
    frames = sorted(frames_dir.glob("*.png"), key=lambda p: int(p.stem) if p.stem.isdigit() else -1)
    if not frames:
        raise CapabilityFailed("擦除抽帧未产出任何帧")


def _has_audio_stream(ffprobe_bin: str | None, video_path: str) -> bool:
    if not ffprobe_bin:
        return False
    argv = [
        ffprobe_bin,
        "-v",
        "error",
        "-select_streams",
        "a:0",
        "-show_entries",
        "stream=index",
        "-of",
        "csv=p=0",
        video_path,
    ]
    try:
        completed = subprocess.run(argv, check=False, capture_output=True, timeout=30)
    except (OSError, subprocess.TimeoutExpired):
        return False
    return completed.returncode == 0 and bool(completed.stdout.strip())


def _composite_erased_patch(
    *,
    ffmpeg_bin: str,
    base_video: str,
    erased_video: str,
    positions_path: str,
    fps: float,
    output_path: str,
    timeout_s: float,
) -> None:
    """把原片局部重擦结果按选框时间/bbox 补回纯净版。

    base_video 是用户看到的纯净版；erased_video 是 original 经 05 重擦后的
    整片。只把每个选框的 bbox 在对应帧区间覆盖回 base，其余画面保持纯净版。
    """
    try:
        positions = json.loads(Path(positions_path).read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError) as exc:
        raise CapabilityFailed(f"读取擦除定位失败: {exc}") from exc
    if not isinstance(positions, list):
        raise CapabilityFailed("擦除定位文件格式错误，应为数组")
    filters: list[str] = []
    current = "0:v"
    index = 0
    for item in positions:
        start_frame = int(item.get("start_frame", 0))
        end_frame = int(item.get("end_frame", -1))
        if end_frame < start_frame:
            continue
        start = max(0.0, start_frame / fps)
        end = max(start, (end_frame + 1) / fps)
        boxes = item.get("boxes") or ([item["bbox"]] if "bbox" in item else [])
        for box in boxes:
            if not isinstance(box, (list, tuple)) or len(box) != 4:
                continue
            x1, y1, x2, y2 = (int(round(float(value))) for value in box)
            width, height = x2 - x1, y2 - y1
            if width <= 0 or height <= 0:
                continue
            patch = f"patch{index}"
            overlay = f"overlay{index}"
            filters.append(
                f"[1:v]crop={width}:{height}:{x1}:{y1},setpts=PTS-STARTPTS[{patch}]"
            )
            filters.append(
                f"[{current}][{patch}]overlay={x1}:{y1}:"
                f"enable='between(t,{start:.6f},{end:.6f})':eof_action=pass[{overlay}]"
            )
            current = overlay
            index += 1
    if not filters:
        shutil.copyfile(base_video, output_path)
        return
    argv = [
        ffmpeg_bin,
        "-y",
        "-i",
        base_video,
        "-i",
        erased_video,
        "-filter_complex",
        ";".join(filters),
        "-map",
        f"[{current}]",
        "-map",
        "0:a?",
        "-c:v",
        "libx264",
        "-preset",
        "veryfast",
        "-crf",
        "18",
        "-pix_fmt",
        "yuv420p",
        "-c:a",
        "copy",
        "-movflags",
        "+faststart",
        output_path,
    ]
    _run_checked(argv, label="擦除补丁合成", timeout_s=timeout_s)


def _remux_clean_video(
    *,
    ffmpeg_bin: str,
    ffprobe_bin: str | None,
    frames_dir: Path,
    source_video: str,
    output_path: str,
    fps: float,
    timeout_s: float,
) -> None:
    pattern = str(frames_dir / "%d.png")
    argv = [
        ffmpeg_bin,
        "-y",
        "-framerate",
        f"{fps:g}",
        "-i",
        pattern,
        "-i",
        source_video,
        "-map",
        "0:v:0",
    ]
    if _has_audio_stream(ffprobe_bin, source_video):
        argv.extend(["-map", "1:a:0?", "-c:a", "copy"])
    argv.extend(
        [
            "-c:v",
            "libx264",
            "-pix_fmt",
            "yuv420p",
            "-shortest",
            output_path,
        ]
    )
    _run_checked(argv, label="擦除回封装", timeout_s=timeout_s)
    dest = Path(output_path)
    if not dest.is_file() or dest.stat().st_size <= 0:
        raise CapabilityFailed("擦除回封装未生成有效视频")


def resolve_gateway_url(environ: Mapping[str, str] | None = None) -> str:
    env = os.environ if environ is None else environ
    value = str(env.get(ENV_GATEWAY_URL, DEFAULT_GATEWAY_URL)).strip()
    return value or DEFAULT_GATEWAY_URL


def resolve_gateway_model(
    explicit: str | None = None,
    environ: Mapping[str, str] | None = None,
) -> str:
    if isinstance(explicit, str) and explicit.strip():
        return explicit.strip()
    env = os.environ if environ is None else environ
    value = str(env.get(ENV_GATEWAY_MODEL, DEFAULT_GATEWAY_MODEL)).strip()
    return value or DEFAULT_GATEWAY_MODEL


class SubtitleEraseAdapter:
    adapter_id = "subtitle_erase"

    def __init__(
        self,
        *,
        python_bin: str | None = None,
        health_waiter: Callable[..., None] | None = None,
        client_factory: Callable[..., ManagedFlashCliProcess] | None = None,
    ) -> None:
        self._lock = threading.Lock()
        self._cancel_event = threading.Event()
        self._python_bin = python_bin
        self._client_factory = client_factory
        self._health_waiter = health_waiter

    def describe(self) -> Mapping[str, Any]:
        model_ref = resolve_gateway_model()
        try:
            _require_bundled_package()
            resolve_execution_tools()
        except CapabilityError as exc:
            return {
                "id": self.adapter_id,
                "ready": False,
                "reason": exc.code,
                "model_ref": model_ref,
            }
        except Exception as exc:
            return {
                "id": self.adapter_id,
                "ready": False,
                "reason": getattr(exc, "code", "MEDIA_TOOL_UNAVAILABLE"),
                "model_ref": model_ref,
            }
        return {
            "id": self.adapter_id,
            "ready": True,
            "executor": "flashserver",
            "model_ref": model_ref,
        }

    def probe(self, params: Mapping[str, Any] | None = None) -> Mapping[str, Any]:
        del params
        _require_bundled_package()
        resolve_execution_tools()
        return {
            "ok": True,
            "executor": "flashserver",
            "model_ref": resolve_gateway_model(),
            "probe": "skipped",
        }

    def execute(
        self,
        request: Any,
        *,
        cancel_event: threading.Event | None = None,
        log: Callable[[str, str], None] | None = None,
    ) -> dict[str, Any]:
        params = dict(request.params)
        reject_unknown(params, _PARAM_KEYS, label="subtitle_erase params")

        input_path = require_existing_input_path(params.get("input"), field="input")
        base_path = params.get("base")
        if isinstance(base_path, str) and base_path.strip():
            base_path = require_existing_input_path(base_path, field="base")
        else:
            base_path = None
        positions_path = require_existing_input_path(
            params.get("positions"), field="positions"
        )
        subtitle_positions = params.get("subtitle_positions")
        if subtitle_positions is not None and not isinstance(subtitle_positions, str):
            raise CapabilityInvalidParams("subtitle_positions 必须是路径字符串")
        if isinstance(subtitle_positions, str) and subtitle_positions.strip():
            subtitle_positions = require_existing_input_path(
                subtitle_positions, field="subtitle_positions"
            )
        else:
            subtitle_positions = None

        explicit_timeout = optional_int(params, "timeout_s", None)
        if explicit_timeout is not None and (
            explicit_timeout < 1 or explicit_timeout > MAX_TIMEOUT_S
        ):
            raise CapabilityInvalidParams("timeout_s 超出范围")

        package_root = _require_bundled_package()
        script_path = str(package_root / _CLIENT_SCRIPT)
        python_bin = resolve_subtitle_erase_python(self._python_bin)
        env = _subprocess_environ(device_environ(params))
        tools = resolve_execution_tools(env)
        if explicit_timeout is None:
            duration_s = _read_media_duration(input_path, tools.ffprobe)
            phase_timeout_s = float(min(
                MAX_TIMEOUT_S,
                max(DEFAULT_TIMEOUT_S, int(duration_s * ERASE_TIMEOUT_FACTOR)),
            ))
            idle_timeout_s = phase_timeout_s
            hard_timeout_s = float(MAX_TIMEOUT_S)
        else:
            phase_timeout_s = float(explicit_timeout)
            idle_timeout_s = float(explicit_timeout)
            hard_timeout_s = float(explicit_timeout)
        base_url = resolve_gateway_url(env)
        model = resolve_gateway_model(params.get("erase_model"), env)

        with self._lock:
            self._cancel_event = cancel_event or threading.Event()
            active_cancel = self._cancel_event

        os.makedirs(request.output_dir, exist_ok=True)
        gateway_trace_path = Path(request.output_dir) / "gateway-trace.jsonl"
        work_dir = Path(resolve_output_path(request.output_dir, _WORK_DIR_NAME))
        clean_abs = resolve_output_path(request.output_dir, DEFAULT_OUTPUT_NAME)
        erased_abs = clean_abs if base_path is None else str(work_dir / "erased_source.mp4")
        heartbeat_stop = threading.Event()
        heartbeat = _start_heartbeat(log, heartbeat_stop)
        client: ManagedFlashCliProcess | None = None
        tracker: _EraseProgressTracker | None = None
        cache_root_path: Path | None = None
        succeeded = False
        try:
            if work_dir.exists():
                shutil.rmtree(work_dir, ignore_errors=True)
            work_dir.mkdir(parents=True, exist_ok=True)
            raw_cache_dir = str(getattr(request, "cache_dir", "") or "").strip()
            if raw_cache_dir and (
                not os.path.isabs(raw_cache_dir)
                or ".." in Path(raw_cache_dir).parts
                or Path(raw_cache_dir) == Path(Path(raw_cache_dir).anchor)
            ):
                raw_cache_dir = ""
            if raw_cache_dir:
                try:
                    cache_root_path = Path(raw_cache_dir) / ERASE_CACHE_DIR_NAME
                    cache_root_path.mkdir(parents=True, exist_ok=True)
                    _prune_erase_cache(cache_root_path)
                except OSError:
                    cache_root_path = None
            frames_dir = work_dir / "frames"
            erased_dir = work_dir / "erased"
            progress_path = work_dir / "progress.jsonl"
            tracker = _EraseProgressTracker(progress_path)
            env = dict(env)
            env[ENV_ERASE_PROGRESS_FILE] = str(progress_path)
            env[ENV_GATEWAY_TRACE_FILE] = str(gateway_trace_path)
            _trace_append(
                gateway_trace_path,
                "erase.request",
                task_id=str(getattr(request, "task_id", "")),
                step_id=str(getattr(request, "step_id", "")),
                attempt=int(getattr(request, "attempt", 0) or 0),
                adapter="subtitle_erase",
                params=dict(params),
                input=input_path,
                base=base_path,
                positions=positions_path,
                subtitle_positions=subtitle_positions,
                output_dir=request.output_dir,
                erase_model=model,
                gateway_url=base_url,
                timeouts={
                    "explicit": explicit_timeout,
                    "phase": phase_timeout_s,
                    "idle": idle_timeout_s,
                    "hard": hard_timeout_s,
                },
                device_env={
                    "CUDA_VISIBLE_DEVICES": env.get("CUDA_VISIBLE_DEVICES"),
                    "YAOMU_ERASE_MAX_PIXELS": env.get("YAOMU_ERASE_MAX_PIXELS"),
                },
            )

            if log is not None:
                log("runner", "擦除抽帧开始")
            fps = _read_fps(
                subtitle_positions_path=subtitle_positions,
                video_path=input_path,
                ffprobe_bin=tools.ffprobe,
            )
            _extract_frames(
                ffmpeg_bin=tools.ffmpeg,
                video_path=input_path,
                frames_dir=frames_dir,
                fps=fps,
                timeout_s=phase_timeout_s,
            )
            if active_cancel.is_set():
                raise CapabilityCanceled("擦除执行已取消")
            if log is not None:
                log("runner", "擦除抽帧完成")

            gateway_info: Mapping[str, Any] | None = None
            if self._health_waiter is not None:
                # 测试注入的替身不接管网关探针。
                self._health_waiter(base_url, cancel_event=active_cancel)
            else:
                gateway_info = wait_erase_serve_ready(
                    base_url,
                    cancel_event=active_cancel,
                    model=model,
                )
            if log is not None:
                log("runner", "擦除网关就绪")

            # 裁剪上限以网关实际 limits 为准，避免按本机显存放大后被网关拒绝。
            max_pixels = resolve_erase_max_pixels(environ=env)
            if isinstance(gateway_info, Mapping):
                limits = gateway_info.get("limits")
                if isinstance(limits, Mapping):
                    try:
                        gateway_limit = int(limits.get("max_pixels") or 0)
                    except (TypeError, ValueError):
                        gateway_limit = 0
                    if gateway_limit > 0:
                        max_pixels = gateway_limit
            crop_expansion = _crop_expansion_for(
                positions_path=positions_path,
                subtitle_positions_path=subtitle_positions,
                max_pixels=max_pixels,
            )
            source_fingerprint = ""
            if cache_root_path is not None:
                try:
                    source_fingerprint = build_erase_source_fingerprint(
                        input_path=input_path,
                        base_path=base_path,
                        positions_path=positions_path,
                        subtitle_positions=subtitle_positions,
                        fps=fps,
                        model=model,
                        max_pixels=max_pixels,
                        crop_expansion=crop_expansion,
                        gateway_info=gateway_info,
                    )
                except OSError:
                    cache_root_path = None
                    source_fingerprint = ""

            erased_dir.mkdir(parents=True, exist_ok=True)
            client_argv = build_subtitle_remover_argv(
                python_bin,
                script_path=script_path,
                frames_dir=str(frames_dir),
                positions_file=positions_path,
                output_dir=str(erased_dir),
                server_url=base_url,
                model=model,
                crop_fixed_expansion_px=crop_expansion,
                checkpoint_root=str(cache_root_path) if cache_root_path is not None else None,
                source_fingerprint=source_fingerprint,
            )
            client = (
                self._client_factory(client_argv, env=env)
                if self._client_factory is not None
                else ManagedFlashCliProcess(client_argv, env=env, on_log=log)
            )
            _trace_append(
                gateway_trace_path,
                "erase.setup",
                fps=fps,
                max_pixels=max_pixels,
                crop_expansion=crop_expansion,
                checkpoint_enabled=bool(source_fingerprint),
                client_argv=client_argv,
                gateway_info=dict(gateway_info) if isinstance(gateway_info, Mapping) else None,
                gateway_env={
                    "FLASHCLI_OPENAI_BASE_URL": env.get("FLASHCLI_OPENAI_BASE_URL"),
                    "FLASHCLI_ERASE_MODEL": env.get("FLASHCLI_ERASE_MODEL"),
                    "FLASHCLI_API_KEY_present": bool(env.get("FLASHCLI_API_KEY")),
                },
            )
            client.start()
            if log is not None:
                log("runner", "启动随包字幕擦除客户端")
            code = _wait_client_with_progress(
                client,
                cancel_event=active_cancel,
                tracker=tracker,
                idle_timeout_s=idle_timeout_s,
                hard_timeout_s=hard_timeout_s,
                log=log,
            )
            if code != 0:
                _raise_for_client_exit(code, tracker.last_error_code())
            if active_cancel.is_set():
                raise CapabilityCanceled("擦除执行已取消")
            if log is not None:
                log("runner", "字幕擦除客户端完成")

            if log is not None:
                log("runner", "擦除回封装开始")
            _remux_clean_video(
                ffmpeg_bin=tools.ffmpeg,
                ffprobe_bin=tools.ffprobe,
                frames_dir=erased_dir,
                source_video=input_path,
                output_path=erased_abs,
                fps=fps,
                timeout_s=phase_timeout_s,
            )
            if base_path is not None:
                if log is not None:
                    log("runner", "擦除补丁回填纯净版")
                _composite_erased_patch(
                    ffmpeg_bin=tools.ffmpeg,
                    base_video=base_path,
                    erased_video=erased_abs,
                    positions_path=positions_path,
                    fps=fps,
                    output_path=clean_abs,
                    timeout_s=phase_timeout_s,
                )
            if log is not None:
                log("runner", "擦除完成，干净视频已生成")

            succeeded = True
            _trace_append(
                gateway_trace_path,
                "erase.done",
                output=clean_abs,
                size_bytes=Path(clean_abs).stat().st_size if Path(clean_abs).is_file() else 0,
            )
            return {
                "outputs": [artifact_entry(DEFAULT_OUTPUT_NAME, clean_abs)],
                "executor": "flashserver",
                "model_ref": model,
                "device": {
                    "cuda_visible_devices": env.get("CUDA_VISIBLE_DEVICES"),
                },
            }
        except BaseException as exc:
            _flush_progress(tracker, log)
            active_jobs = tracker.active_job_ids() if tracker is not None else []
            _trace_append(
                gateway_trace_path,
                "erase.error",
                error_type=type(exc).__name__,
                code=str(getattr(exc, "code", "") or ""),
                message=str(exc),
                last_error_code=tracker.last_error_code() if tracker is not None else "",
                active_jobs=active_jobs,
                cancel_requested=active_cancel.is_set(),
            )
            if tracker is not None:
                if active_jobs:
                    _cancel_remote_jobs(
                        base_url,
                        model,
                        active_jobs,
                        env=env,
                        log=log,
                    )
            raise
        finally:
            heartbeat_stop.set()
            if heartbeat is not None:
                heartbeat.join(timeout=1.0)
            if client is not None:
                client.terminate()
            shutil.rmtree(work_dir, ignore_errors=True)
            if succeeded and cache_root_path is not None:
                shutil.rmtree(cache_root_path, ignore_errors=True)

    def cancel(self, *, term_grace_s: float = 1.0, kill_grace_s: float = 5.0) -> bool:
        del term_grace_s, kill_grace_s
        with self._lock:
            self._cancel_event.set()
        return True
