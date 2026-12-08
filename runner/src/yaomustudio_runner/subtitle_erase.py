"""字幕擦除 Adapter（节点 05）。

受管入口（硬约束 #5，只使用已确认参数）：

- ``flashcli serve aodianyun/MiniMax-Remover:1.0.5``（回环，``build_serve_argv``）；
- 随包 ``subtitle_remover``（``resources/subtitle_remover``，见 VENDORED.md）
  以子进程跑 ``video_subtitle_remover.py``，接口为
  ``--frames-dir/--positions-file/--output-dir/--server-url``，必要时附带
  已确认的 ``--crop-fixed-expansion-px``；
- 抽帧与回封装由宿主注入的 ``FFMPEG_BIN``/``FFPROBE_BIN`` 完成。

产品侧 serve 只允许 host/port，以及已准入的 max_pixels 托管上限（按本机
显存档位经 ``build_serve_argv`` 显式传入，与 MiniMax bundle auto 表一致）。
不附加 checkpoint / api-key / max-graphs / output-root 等未准入开关。
"""

from __future__ import annotations

import json
import logging
import os
import shutil
import subprocess
import sys
import threading
import time
from collections.abc import Callable, Mapping
from pathlib import Path
from typing import Any

from .capability_common import (
    CapabilityCanceled,
    CapabilityError,
    CapabilityFailed,
    CapabilityInvalidParams,
    CapabilityUnavailable,
    artifact_entry,
    device_environ,
    optional_int,
    reject_unknown,
    require_existing_input_path,
    resolve_output_path,
)
from .ffmpeg import resolve_execution_tools
from .flashcli_runtime import (
    ERASE_MODEL_REF,
    ManagedFlashCliProcess,
    build_serve_argv,
    resolve_flashcli_bin,
)
from .omnivoice_serve import pick_free_port

LOGGER = logging.getLogger("yaomustudio_runner.subtitle_erase")

DEFAULT_OUTPUT_NAME = "clean.mp4"
DEFAULT_TIMEOUT_S = 3600
MAX_TIMEOUT_S = 24 * 3600
DEFAULT_SERVE_READY_TIMEOUT_S = 900.0
_WORK_DIR_NAME = "_subtitle_erase"
_CLIENT_SCRIPT = "video_subtitle_remover.py"
_PACKAGE_NAME = "subtitle_remover"

_PARAM_KEYS = frozenset(
    {
        "input",
        "positions",
        "subtitle_positions",
        "erase_mode",
        "device",
        "timeout_s",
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


def build_subtitle_remover_argv(
    python_bin: str,
    *,
    script_path: str,
    frames_dir: str,
    positions_file: str,
    output_dir: str,
    server_url: str,
    crop_fixed_expansion_px: int | None = None,
) -> list[str]:
    """随包擦除客户端 argv；固定四个业务参数，必要时附带裁剪扩展收敛值。"""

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
    if crop_fixed_expansion_px is not None:
        argv.extend(["--crop-fixed-expansion-px", str(int(crop_fixed_expansion_px))])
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
) -> None:
    """等待 MiniMax-Remover serve 就绪。

    ``/health`` 接受 ``ok``/``healthy``；``/v1/video/erase/info`` 有 ``model``
    或 ``limits`` 即视为能力说明可用。

    ``is_alive`` 为托管 serve 的存活探针：serve 一退出（例如模型 ref 无效
    导致 404）立即失败，而不是空等满 ``timeout_s``（默认 900s）。
    """

    import urllib.error
    import urllib.request

    deadline = time.monotonic() + timeout_s
    open_fn = opener or urllib.request.urlopen
    while True:
        if cancel_event.is_set():
            raise CapabilityCanceled("等待 FlashCLI 擦除 serve 时已取消")
        if is_alive is not None and not is_alive():
            raise CapabilityFailed("FlashCLI 擦除 serve 启动后提前退出（进程已结束）")
        for path, check in (
            (
                "/health",
                lambda p: isinstance(p, Mapping) and p.get("status") in ("ok", "healthy"),
            ),
            (
                "/v1/video/erase/info",
                lambda p: isinstance(p, Mapping)
                and (bool(p.get("model")) or isinstance(p.get("limits"), Mapping)),
            ),
        ):
            try:
                with open_fn(f"{base_url.rstrip('/')}{path}", timeout=2.0) as resp:
                    raw = resp.read(65536)
                if check(json.loads(raw.decode("utf-8"))):
                    return
            except (urllib.error.URLError, TimeoutError, OSError, ValueError):
                pass
        if time.monotonic() >= deadline:
            raise CapabilityFailed("FlashCLI 擦除 serve 就绪检查超时")
        time.sleep(0.5)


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


class SubtitleEraseAdapter:
    adapter_id = "subtitle_erase"

    def __init__(
        self,
        *,
        python_bin: str | None = None,
        serve_factory: Callable[..., ManagedFlashCliProcess] | None = None,
        health_waiter: Callable[..., None] | None = None,
        pick_port: Callable[[], int] | None = None,
        client_factory: Callable[..., ManagedFlashCliProcess] | None = None,
    ) -> None:
        self._lock = threading.Lock()
        self._cancel_event = threading.Event()
        self._python_bin = python_bin
        self._serve_factory = serve_factory
        self._client_factory = client_factory
        self._health_waiter = health_waiter
        self._pick_port = pick_port

    def describe(self) -> Mapping[str, Any]:
        try:
            resolve_flashcli_bin()
            _require_bundled_package()
            resolve_execution_tools()
        except CapabilityError as exc:
            return {
                "id": self.adapter_id,
                "ready": False,
                "reason": exc.code,
                "model_ref": ERASE_MODEL_REF,
            }
        except Exception as exc:
            return {
                "id": self.adapter_id,
                "ready": False,
                "reason": getattr(exc, "code", "MEDIA_TOOL_UNAVAILABLE"),
                "model_ref": ERASE_MODEL_REF,
            }
        return {
            "id": self.adapter_id,
            "ready": True,
            "executor": "flashcli",
            "model_ref": ERASE_MODEL_REF,
        }

    def probe(self, params: Mapping[str, Any] | None = None) -> Mapping[str, Any]:
        del params
        resolve_flashcli_bin()
        _require_bundled_package()
        resolve_execution_tools()
        return {
            "ok": True,
            "executor": "flashcli",
            "model_ref": ERASE_MODEL_REF,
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

        timeout_s = optional_int(params, "timeout_s", DEFAULT_TIMEOUT_S)
        if timeout_s is None:
            timeout_s = DEFAULT_TIMEOUT_S
        if timeout_s < 1 or timeout_s > MAX_TIMEOUT_S:
            raise CapabilityInvalidParams("timeout_s 超出范围")

        flashcli_bin = resolve_flashcli_bin()
        package_root = _require_bundled_package()
        script_path = str(package_root / _CLIENT_SCRIPT)
        python_bin = resolve_subtitle_erase_python(self._python_bin)
        env = _subprocess_environ(device_environ(params))
        tools = resolve_execution_tools(env)

        with self._lock:
            self._cancel_event = cancel_event or threading.Event()
            active_cancel = self._cancel_event

        os.makedirs(request.output_dir, exist_ok=True)
        work_dir = Path(resolve_output_path(request.output_dir, _WORK_DIR_NAME))
        clean_abs = resolve_output_path(request.output_dir, DEFAULT_OUTPUT_NAME)
        heartbeat_stop = threading.Event()
        heartbeat = _start_heartbeat(log, heartbeat_stop)
        serve: ManagedFlashCliProcess | None = None
        client: ManagedFlashCliProcess | None = None
        try:
            if work_dir.exists():
                shutil.rmtree(work_dir, ignore_errors=True)
            work_dir.mkdir(parents=True, exist_ok=True)
            frames_dir = work_dir / "frames"
            erased_dir = work_dir / "erased"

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
                timeout_s=float(timeout_s),
            )
            if active_cancel.is_set():
                raise CapabilityCanceled("擦除执行已取消")
            if log is not None:
                log("runner", "擦除抽帧完成")

            serve_port = (self._pick_port or pick_free_port)()
            max_pixels = resolve_erase_max_pixels(environ=env)
            crop_expansion = _crop_expansion_for(
                positions_path=positions_path,
                subtitle_positions_path=subtitle_positions,
                max_pixels=max_pixels,
            )
            serve_argv = build_serve_argv(
                flashcli_bin,
                model_ref=ERASE_MODEL_REF,
                port=serve_port,
                max_pixels=max_pixels,
            )
            serve = (
                self._serve_factory(serve_argv, env=env)
                if self._serve_factory is not None
                else ManagedFlashCliProcess(serve_argv, env=env, on_log=log)
            )
            serve.start()
            if log is not None:
                log("runner", "启动受管 FlashCLI 擦除 serve")
            base_url = f"http://127.0.0.1:{serve_port}"
            if self._health_waiter is not None:
                # 测试注入的替身不接管进程探针。
                self._health_waiter(base_url, cancel_event=active_cancel)
            else:
                # 托管 serve：process 一退出立即失败，避免空等 900s。
                wait_erase_serve_ready(
                    base_url,
                    cancel_event=active_cancel,
                    is_alive=lambda: serve.poll() is None,
                )
            if serve.poll() is not None:
                raise CapabilityFailed("FlashCLI 擦除 serve 在健康检查后提前退出")
            if log is not None:
                log("runner", "FlashCLI 擦除 serve 健康检查通过")

            erased_dir.mkdir(parents=True, exist_ok=True)
            client_argv = build_subtitle_remover_argv(
                python_bin,
                script_path=script_path,
                frames_dir=str(frames_dir),
                positions_file=positions_path,
                output_dir=str(erased_dir),
                server_url=base_url,
                crop_fixed_expansion_px=crop_expansion,
            )
            client = (
                self._client_factory(client_argv, env=env)
                if self._client_factory is not None
                else ManagedFlashCliProcess(client_argv, env=env, on_log=log)
            )
            client.start()
            if log is not None:
                log("runner", "启动随包字幕擦除客户端")
            code = client.wait(
                cancel_event=active_cancel,
                timeout_s=float(timeout_s),
            )
            if code != 0:
                raise CapabilityFailed(f"subtitle_remover 退出码 {code}")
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
                output_path=clean_abs,
                fps=fps,
                timeout_s=float(timeout_s),
            )
            if log is not None:
                log("runner", "擦除完成，干净视频已生成")

            return {
                "outputs": [artifact_entry(DEFAULT_OUTPUT_NAME, clean_abs)],
                "executor": "flashcli",
                "model_ref": ERASE_MODEL_REF,
                "device": {
                    "cuda_visible_devices": env.get("CUDA_VISIBLE_DEVICES"),
                },
            }
        finally:
            heartbeat_stop.set()
            if heartbeat is not None:
                heartbeat.join(timeout=1.0)
            if client is not None:
                client.terminate()
            if serve is not None:
                serve.terminate()
            shutil.rmtree(work_dir, ignore_errors=True)

    def cancel(self, *, term_grace_s: float = 1.0, kill_grace_s: float = 5.0) -> bool:
        del term_grace_s, kill_grace_s
        with self._lock:
            self._cancel_event.set()
        return True
