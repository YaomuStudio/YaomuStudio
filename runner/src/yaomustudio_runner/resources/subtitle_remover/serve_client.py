"""HTTP client for the FlashRT / ``flashcli serve`` video-erase endpoint.

This module contains **no model code and no CUDA dependency**.  It speaks the
native ``POST /v1/video/erase`` protocol implemented by the MiniMax-Remover
bundle (``video_serve``), using:

* ``frames_archive`` -- a ZIP of RGB PNG frames,
* ``mask_video``      -- a ZIP of grayscale PNG masks (same count/size),
* ``output.format=zip`` -- one ZIP of erased PNG frames back,
* ``async=true``      -- submit, poll ``/v1/video/erase/jobs/{id}``, download.

The server thresholds masks at ``options.mask_threshold``; this client sends
``mask_threshold=0`` so every non-zero mask pixel is part of the region, which
matches the reference pipeline's ``mask > 0`` test exactly.
"""

from __future__ import annotations

import io
import json
import os
import threading
import time
import zipfile
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from datetime import datetime, timezone
from email.utils import parsedate_to_datetime
from pathlib import Path
from typing import Any, Callable, Iterable, Optional
from urllib.parse import quote, urlsplit, urlunsplit

import numpy as np
import requests
from PIL import Image

__all__ = [
    "ServeConfig",
    "ServeClient",
    "ServeError",
    "ServeFrameResult",
]


class ServeError(RuntimeError):
    """A failed server request or job, with the remote error details attached."""

    def __init__(
        self,
        message: str,
        *,
        status_code: Optional[int] = None,
        code: Optional[str] = None,
        job_id: Optional[str] = None,
        payload: Any = None,
    ) -> None:
        super().__init__(message)
        self.status_code = status_code
        self.code = code
        self.job_id = job_id
        self.payload = payload


_SENSITIVE_HEADER_FRAGMENTS = (
    "authorization",
    "token",
    "api_key",
    "apikey",
    "secret",
    "cookie",
    "credential",
)


def _mask_headers(headers: Any) -> dict[str, Any]:
    out: dict[str, Any] = {}
    if not headers:
        return out
    try:
        items = dict(headers).items()
    except Exception:
        return {"headers": str(headers)}
    for key, value in items:
        lower = str(key).lower()
        if any(fragment in lower for fragment in _SENSITIVE_HEADER_FRAGMENTS):
            out[str(key)] = "[redacted]"
        else:
            out[str(key)] = value
    return out


class _GatewayTrace:
    """把每次网关 HTTP 交互完整追加到 JSONL（凭据头遮蔽，正文/参数不截断）。"""

    def __init__(self, path: str) -> None:
        raw = (path or "").strip()
        self._path = Path(raw) if raw else None
        self._lock = threading.Lock()

    def write(self, event: str, **fields: Any) -> None:
        if self._path is None:
            return
        record = {
            "ts": datetime.now(timezone.utc).isoformat(),
            "event": str(event),
        }
        record.update(fields)
        try:
            line = json.dumps(record, ensure_ascii=False, separators=(",", ":"), default=str) + "\n"
        except Exception:
            return
        try:
            with self._lock:
                self._path.parent.mkdir(parents=True, exist_ok=True)
                with self._path.open("a", encoding="utf-8") as handle:
                    handle.write(line)
        except OSError:
            pass


@dataclass
class ServeFrameResult:
    """Decoded erased frames plus the server's structured result block."""

    frames: np.ndarray
    job_id: str
    result: dict[str, Any]
    upload_bytes: int = 0
    download_bytes: int = 0
    request_elapsed_ms: float = 0.0

    @property
    def timing(self) -> dict[str, Any]:
        return dict(self.result.get("timing") or {})

    @property
    def memory(self) -> dict[str, Any]:
        return dict(self.result.get("memory") or {})

    @property
    def route(self) -> str:
        return str(self.result.get("route") or "")

    @property
    def precision(self) -> str:
        return str(self.result.get("precision") or "")

    def summary(self) -> str:
        timing = self.timing
        memory = self.memory
        parts = [
            f"job={self.job_id}",
            f"route={self.route or '?'}",
            f"e2e={float(timing.get('e2e_ms') or 0.0) / 1000.0:.2f}s",
            f"infer={float(timing.get('inference_ms') or 0.0) / 1000.0:.2f}s",
            f"up={self.upload_bytes / 2 ** 20:.1f}MiB",
            f"down={self.download_bytes / 2 ** 20:.1f}MiB",
        ]
        peak = memory.get("peak_allocated_gib")
        if isinstance(peak, (int, float)) and peak > 0:
            parts.append(f"peak={float(peak):.2f}GiB")
        return " ".join(parts)


@dataclass
class ServeConfig:
    """Connection and protocol settings for one server."""

    base_url: str
    api_key: str = ""
    # flashserver 网关用 ?model= 选择模型；直连 flashcli serve 时留空。
    model: str = ""
    request_timeout: float = 300.0
    job_timeout: float = 3600.0
    # 网关 busy（429/503/409 model_busy 等）的有界等待预算；到点后返回最后一次响应。
    busy_timeout: float = 900.0
    poll_interval: float = 0.5
    retries: int = 2
    verify_tls: bool = True
    keep_jobs: bool = False
    user_agent: str = "video-subtitle-remover/1.0"
    log: Callable[[str], None] = print
    progress: Optional[Callable[[dict[str, Any]], None]] = None

    def __post_init__(self) -> None:
        self.base_url = normalize_base_url(self.base_url)
        self.api_key = (self.api_key or "").strip()
        self.request_timeout = max(1.0, float(self.request_timeout))
        self.job_timeout = max(1.0, float(self.job_timeout))
        self.busy_timeout = max(0.0, float(self.busy_timeout))
        self.poll_interval = max(0.05, float(self.poll_interval))
        self.retries = max(0, int(self.retries))


def normalize_base_url(url: str) -> str:
    """Accept ``http://host:port`` or ``http://host:port/v1``; strip ``/v1``."""
    text = str(url or "").strip()
    if not text:
        raise ServeError("server URL is empty; pass --server-url "
                         "(e.g. http://192.168.2.36:8080)")
    parts = urlsplit(text)
    if parts.scheme not in ("http", "https"):
        raise ServeError(
            f"server URL must start with http:// or https://: {text!r}")
    if not parts.netloc:
        raise ServeError(f"server URL has no host: {text!r}")
    path = parts.path.rstrip("/")
    if path.endswith("/v1"):
        path = path[:-3]
    return urlunsplit((parts.scheme, parts.netloc, path, "", "")).rstrip("/")


def _png_bytes(arr: np.ndarray, *, gray: bool = False) -> bytes:
    if gray:
        image = Image.fromarray(np.ascontiguousarray(arr), mode="L")
    else:
        image = Image.fromarray(np.ascontiguousarray(arr), mode="RGB")
    buffer = io.BytesIO()
    # PNG is lossless; compression level only trades encode time for size.
    image.save(buffer, format="PNG", compress_level=1)
    return buffer.getvalue()


def _encode_png_zip(images: Iterable[np.ndarray], *, gray: bool,
                    workers: int = 8) -> bytes:
    """Encode frames/masks to ``000000.png`` members of one ZIP (in order)."""
    items = list(images)
    if not items:
        raise ServeError("internal error: refusing to upload an empty frame set")

    def encode(item: np.ndarray) -> bytes:
        return _png_bytes(item, gray=gray)

    worker_count = max(1, min(int(workers), os.cpu_count() or 4, len(items)))
    if worker_count > 1:
        with ThreadPoolExecutor(max_workers=worker_count) as pool:
            encoded = list(pool.map(encode, items))
    else:
        encoded = [encode(item) for item in items]

    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w", compression=zipfile.ZIP_DEFLATED,
                         compresslevel=1) as archive:
        for index, data in enumerate(encoded):
            archive.writestr(f"{index:06d}.png", data)
    return buffer.getvalue()


def _frame_sort_key(name: str) -> tuple[int, Any]:
    stem = Path(name).stem
    try:
        return (0, int(stem))
    except ValueError:
        return (1, name)


def _decode_frames_zip(data: bytes, *, expected: int,
                       expected_size: tuple[int, int]) -> np.ndarray:
    """Read ``frames/*.png`` from the server ZIP, sorted by numeric stem."""
    try:
        archive = zipfile.ZipFile(io.BytesIO(data))
    except zipfile.BadZipFile as exc:
        raise ServeError(f"server returned an invalid ZIP: {exc}",
                         code="invalid_server_output") from exc
    with archive:
        # 1.0.x writes frames/<index>.png; accept root-level PNGs too so the
        # client keeps working with other packaging implementations.
        names = [
            name for name in archive.namelist()
            if not name.endswith("/") and Path(name).suffix.lower() == ".png"
            and "result" not in Path(name).name.lower()
        ]
        names.sort(key=_frame_sort_key)
        if not names:
            raise ServeError("server ZIP contains no frames/*.png members",
                             code="invalid_server_output")
        frames = []
        for name in names:
            try:
                with Image.open(io.BytesIO(archive.read(name))) as image:
                    rgb = np.asarray(image.convert("RGB"), dtype=np.uint8)
            except Exception as exc:  # noqa: BLE001 - surfaced to the caller
                raise ServeError(
                    f"cannot decode server frame {name!r}: {exc}",
                    code="invalid_server_output") from exc
            frames.append(rgb)
    if len(frames) != expected:
        raise ServeError(
            f"server returned {len(frames)} frame(s), expected {expected}; "
            "the server may have truncated the input (check its --max-frames)",
            code="frame_count_mismatch")
    height, width = expected_size[1], expected_size[0]
    for index, frame in enumerate(frames):
        if frame.shape[:2] != (height, width):
            raise ServeError(
                f"server frame {index} is {frame.shape[1]}x{frame.shape[0]}, "
                f"expected {width}x{height}",
                code="frame_size_mismatch")
    return np.stack(frames, axis=0)


class ServeClient:
    """Blocking client with async-job submission and retry for safe calls."""

    def __init__(self, config: ServeConfig) -> None:
        self.config = config
        self.session = requests.Session()
        self.session.headers.update({
            "Accept": "application/json",
            "User-Agent": config.user_agent,
        })
        if config.api_key:
            self.session.headers["Authorization"] = f"Bearer {config.api_key}"
        self._info: Optional[dict[str, Any]] = None
        # 网关交互完整 trace（由 Runner 通过 YAOMU_GATEWAY_TRACE_FILE 注入）。
        trace_path = os.environ.get("YAOMU_GATEWAY_TRACE_FILE", "").strip()
        self._trace = _GatewayTrace(trace_path)
        self._trace_seq = 0
        self._trace_seq_lock = threading.Lock()
        if trace_path:
            self._trace.write(
                "erase.client_config",
                base_url=config.base_url,
                model=config.model,
                api_key_present=bool(config.api_key),
                request_timeout=config.request_timeout,
                job_timeout=config.job_timeout,
                busy_timeout=config.busy_timeout,
                poll_interval=config.poll_interval,
                retries=config.retries,
                verify_tls=config.verify_tls,
                keep_jobs=config.keep_jobs,
                user_agent=config.user_agent,
                session_headers=_mask_headers(self.session.headers),
            )
        # Counters only: keeping decoded windows here would retain every crop
        # of a long movie in memory.
        self.calls = 0
        self.upload_bytes = 0
        self.download_bytes = 0
        self.inference_ms = 0.0
        self.server_e2e_ms = 0.0
        self.routes: set[str] = set()
        # 仅统计形状键，便于真机评估 CUDA Graph 命中率；不保留帧数据。
        self._shapes_seen: set[tuple[int, int, int, int, int]] = set()

    # --------------------------------------------------------------- helpers
    def _url(self, path: str) -> str:
        if path.startswith(("http://", "https://")):
            return path
        url = self.config.base_url + ("" if path.startswith("/") else "/") + path
        # flashserver 网关的自定义路径用 ?model= 选择模型；直连 serve 时 model 为空。
        if self.config.model and path.startswith("/v1/") and "?" not in url:
            url += "?model=" + quote(self.config.model, safe="")
        return url

    def _log(self, message: str) -> None:
        try:
            self.config.log(message)
        except Exception:  # pragma: no cover - logging must never break a run
            pass

    def _progress(self, event: str, **fields: Any) -> None:
        callback = self.config.progress
        if callback is None:
            return
        try:
            callback({"event": event, **fields})
        except Exception:  # pragma: no cover - progress must never break a run
            pass

    def _record_shape(
        self,
        *,
        frames: int,
        width: int,
        height: int,
        steps: int,
        iterations: int,
    ) -> bool:
        """记录形状键并返回是否已见过；不改变推理输入，只用于命中率遥测。"""
        shape_key = (frames, width, height, steps, iterations)
        repeated = shape_key in self._shapes_seen
        self._shapes_seen.add(shape_key)
        self._progress(
            "shape",
            frames=frames,
            width=width,
            height=height,
            steps=steps,
            iterations=iterations,
            repeat=repeated,
            unique_shapes=len(self._shapes_seen),
        )
        return repeated

    _GPU_MEMORY_PATTERNS = (
        "failed to create gpu mapping",
        "dxgkio_make_resident",
        "cuda driver error: device not ready",
        "cuda out of memory",
        "cudaerrormemoryallocation",
        "out of memory",
        "device not ready",
    )

    @classmethod
    def _classify_error(cls, message: str, code: Optional[str]) -> Optional[str]:
        lower = (message or "").lower()
        if any(pattern in lower for pattern in cls._GPU_MEMORY_PATTERNS):
            return "gpu_oom"
        return code

    @staticmethod
    def _error_payload(response: requests.Response) -> tuple[str, Optional[str], Any]:
        try:
            payload = response.json()
        except ValueError:
            payload = None
        error = (payload or {}).get("error") if isinstance(payload, dict) else None
        if isinstance(error, dict):
            message = str(error.get("message") or "")
            code = error.get("code")
        else:
            message = ""
            code = None
        if not message:
            message = (response.text or "").strip()[:500] or response.reason
        full_message = f"HTTP {response.status_code}: {message}"
        return full_message, ServeClient._classify_error(full_message, code), payload

    @staticmethod
    def _json(response: requests.Response, what: str) -> Any:
        try:
            return response.json()
        except ValueError as exc:
            snippet = (response.text or "")[:300]
            raise ServeError(
                f"{what} returned a non-JSON body: {snippet!r}",
                status_code=response.status_code,
                code="invalid_server_response") from exc

    @staticmethod
    def _error_code(response: requests.Response) -> Optional[str]:
        try:
            payload = response.json()
        except ValueError:
            return None
        error = payload.get("error") if isinstance(payload, dict) else None
        if isinstance(error, dict):
            code = error.get("code")
            return str(code) if code else None
        return None

    @classmethod
    def _is_busy_response(cls, response: requests.Response) -> bool:
        if response.status_code in (429, 502, 503, 504):
            return True
        return response.status_code == 409 and cls._error_code(response) == "model_busy"

    @staticmethod
    def _retry_after_seconds(response: requests.Response, attempt: int) -> float:
        raw = (response.headers.get("Retry-After") or "").strip()
        if raw:
            try:
                return max(0.0, float(raw))
            except ValueError:
                try:
                    parsed = parsedate_to_datetime(raw)
                    if parsed.tzinfo is not None:
                        return max(0.0, parsed.timestamp() - time.time())
                except (TypeError, ValueError, OverflowError):
                    pass
        return min(1.0 * (2 ** min(attempt, 4)), 15.0)

    def _next_trace_seq(self) -> int:
        with self._trace_seq_lock:
            self._trace_seq += 1
            return self._trace_seq

    def _trace_request_fields(self, method: str, url: str, kwargs: dict[str, Any], seq: int, *, retry: bool, connection_attempt: int, busy_attempt: int) -> dict[str, Any]:
        merged_headers = dict(self.session.headers)
        extra_headers = kwargs.get("headers")
        if extra_headers:
            try:
                merged_headers.update(dict(extra_headers))
            except Exception:
                merged_headers["headers"] = str(extra_headers)
        fields: dict[str, Any] = {
            "request_seq": seq,
            "method": method,
            "url": url,
            "headers": _mask_headers(merged_headers),
            "retry": retry,
            "connection_attempt": connection_attempt,
            "busy_attempt": busy_attempt,
        }
        if "timeout" in kwargs:
            fields["timeout"] = kwargs.get("timeout")
        if "verify" in kwargs:
            fields["verify"] = kwargs.get("verify")
        if "stream" in kwargs:
            fields["stream"] = bool(kwargs.get("stream"))
        if "params" in kwargs and kwargs.get("params") is not None:
            fields["params"] = kwargs.get("params")
        if "json" in kwargs and kwargs.get("json") is not None:
            fields["json"] = kwargs.get("json")
        if "data" in kwargs and kwargs.get("data") is not None:
            data = kwargs.get("data")
            if isinstance(data, dict):
                fields["form"] = {str(k): v for k, v in data.items()}
            elif isinstance(data, (bytes, bytearray)):
                fields["body_bytes"] = len(data)
                fields["body"] = bytes(data).decode("utf-8", "replace")
            else:
                fields["data"] = str(data)
        if "files" in kwargs and kwargs.get("files"):
            files_meta: dict[str, Any] = {}
            try:
                items = dict(kwargs["files"]).items()
            except Exception:
                items = []
            for field_name, spec in items:
                if isinstance(spec, (tuple, list)) and len(spec) >= 2:
                    filename = str(spec[0])
                    content = spec[1]
                    ctype = spec[2] if len(spec) >= 3 else None
                    if isinstance(content, (bytes, bytearray)):
                        size = len(content)
                    elif hasattr(content, "read"):
                        try:
                            pos = content.tell()
                            content.seek(0, 2)
                            size = content.tell()
                            content.seek(pos)
                        except Exception:
                            size = None
                    else:
                        size = len(str(content))
                    files_meta[field_name] = {
                        "filename": filename,
                        "content_type": ctype,
                        "bytes": size,
                    }
                else:
                    files_meta[field_name] = str(spec)
            fields["files"] = files_meta
        return fields

    def _trace_response(self, method: str, url: str, kwargs: dict[str, Any], seq: int, response: Any, duration_ms: float) -> None:
        headers = getattr(response, "headers", {}) or {}
        content_type = ""
        try:
            content_type = str(dict(headers).get("Content-Type") or dict(headers).get("content-type") or "")
        except Exception:
            content_type = ""
        stream = bool(kwargs.get("stream"))
        body: Optional[str] = None
        body_bytes: Optional[int] = None
        if not stream and (
            "json" in content_type.lower() or "text" in content_type.lower() or content_type == ""
        ):
            try:
                text = getattr(response, "text", None)
                if isinstance(text, str):
                    body = text
                    body_bytes = len(text.encode("utf-8", "replace"))
            except Exception:
                body = None
        if body_bytes is None:
            try:
                cl = dict(headers).get("Content-Length") or dict(headers).get("content-length")
                if cl is not None:
                    body_bytes = int(cl)
            except Exception:
                body_bytes = None
        self._trace.write(
            "gateway.response",
            request_seq=seq,
            method=method,
            url=url,
            status=getattr(response, "status_code", None),
            headers=_mask_headers(headers),
            content_type=content_type,
            body=body,
            bytes=body_bytes,
            duration_ms=round(duration_ms, 2),
            stream=stream,
        )

    def _request(self, method: str, url: str, *,
                 retry: bool = True, retry_connection: bool = True,
                 **kwargs: Any) -> requests.Response:
        connection_attempts = (self.config.retries + 1) if retry_connection else 1
        busy_deadline = time.monotonic() + (self.config.busy_timeout if retry else 0.0)
        last_error: Optional[Exception] = None
        connection_attempt = 0
        busy_attempt = 0
        trace_enabled = self._trace._path is not None
        while True:
            seq = self._next_trace_seq() if trace_enabled else 0
            if trace_enabled:
                self._trace.write(
                    "gateway.request",
                    **self._trace_request_fields(
                        method, url, kwargs, seq,
                        retry=retry,
                        connection_attempt=connection_attempt,
                        busy_attempt=busy_attempt,
                    ),
                )
            call_started = time.perf_counter()
            try:
                response = self.session.request(
                    method, url, verify=self.config.verify_tls, **kwargs)
            except (requests.ConnectionError, requests.Timeout) as exc:
                last_error = exc
                connection_attempt += 1
                if trace_enabled:
                    self._trace.write(
                        "gateway.error",
                        request_seq=seq,
                        method=method,
                        url=url,
                        error_type=type(exc).__name__,
                        error=str(exc),
                        duration_ms=round((time.perf_counter() - call_started) * 1000.0, 2),
                        connection_attempt=connection_attempt,
                    )
                if retry_connection and connection_attempt < connection_attempts:
                    wait = min(2.0 * connection_attempt, 8.0)
                    self._log(f"[serve] connection failed; retrying in {wait:.1f}s")
                    time.sleep(wait)
                    continue
                raise ServeError(
                    f"cannot reach the FlashRT serve endpoint at "
                    f"{self.config.base_url}: {exc}",
                    code="connection_failed") from exc
            if trace_enabled:
                self._trace_response(
                    method, url, kwargs, seq, response,
                    (time.perf_counter() - call_started) * 1000.0,
                )
            if retry and self._is_busy_response(response):
                remaining = busy_deadline - time.monotonic()
                if remaining > 0:
                    wait = max(0.05, min(
                        self._retry_after_seconds(response, busy_attempt), remaining))
                    code = self._error_code(response)
                    if trace_enabled:
                        self._trace.write(
                            "gateway.retry",
                            request_seq=seq,
                            status=response.status_code,
                            code=code or "",
                            wait_s=round(wait, 3),
                        )
                    self._log(
                        f"[serve] HTTP {response.status_code}"
                        f"{' ' + code if code else ''}; busy, retrying in {wait:.1f}s")
                    self._progress(
                        "busy_retry",
                        status_code=response.status_code,
                        code=code or "",
                        wait_s=round(wait, 3),
                    )
                    time.sleep(wait)
                    busy_attempt += 1
                    continue
            return response

    # ------------------------------------------------------------------ API
    def health(self) -> dict[str, Any]:
        response = self._request(
            "GET", self._url("/health"),
            timeout=(min(10.0, self.config.request_timeout),
                     min(30.0, self.config.request_timeout)))
        if response.status_code != 200:
            message, code, payload = self._error_payload(response)
            raise ServeError(f"health check failed: {message}",
                             status_code=response.status_code, code=code,
                             payload=payload)
        return self._json(response, "health")

    def info(self, *, refresh: bool = False) -> dict[str, Any]:
        if self._info is not None and not refresh:
            return self._info
        response = self._request(
            "GET", self._url("/v1/video/erase/info"),
            timeout=(min(10.0, self.config.request_timeout),
                     min(30.0, self.config.request_timeout)))
        if response.status_code == 404:
            self._info = {}
            return self._info
        if response.status_code != 200:
            message, code, payload = self._error_payload(response)
            raise ServeError(f"cannot read server info: {message}",
                             status_code=response.status_code, code=code,
                             payload=payload)
        self._info = self._json(response, "server info")
        return self._info

    def trace_event(self, event: str, **fields: Any) -> None:
        """Write a structured timing/metrics event into the attempt gateway trace."""
        self._trace.write(event, **fields)

    @property
    def max_frames(self) -> Optional[int]:
        limits = self.info().get("limits") or {}
        value = limits.get("max_frames")
        return int(value) if isinstance(value, (int, float)) and value > 0 else None

    @property
    def max_pixels(self) -> Optional[int]:
        limits = self.info().get("limits") or {}
        value = limits.get("max_pixels")
        return int(value) if isinstance(value, (int, float)) and value > 0 else None

    def list_jobs(self, limit: int = 20) -> list[dict[str, Any]]:
        response = self._request(
            "GET", self._url(f"/v1/video/erase/jobs?limit={int(limit)}"),
            timeout=(min(10.0, self.config.request_timeout),
                     min(30.0, self.config.request_timeout)))
        if response.status_code != 200:
            message, code, payload = self._error_payload(response)
            raise ServeError(f"cannot list jobs: {message}",
                             status_code=response.status_code, code=code,
                             payload=payload)
        return list(self._json(response, "job list").get("data") or [])

    def erase_frames(
        self,
        frames: np.ndarray,
        masks: np.ndarray,
        *,
        num_inference_steps: int = 12,
        iterations: int = 1,
        seed: int = 42,
        mask_threshold: int = 0,
        label: str = "",
    ) -> ServeFrameResult:
        """Erase one frame window.

        ``frames``: ``(N, H, W, 3)`` uint8 RGB.
        ``masks``:  ``(N, H, W)`` uint8; any value ``> mask_threshold`` is
        treated as the region to erase.  With ``mask_threshold=0`` the server
        reproduces the reference pipeline's binary ``mask > 0`` semantics.
        """
        frames = np.ascontiguousarray(frames, dtype=np.uint8)
        masks = np.ascontiguousarray(masks, dtype=np.uint8)
        if frames.ndim != 4 or frames.shape[-1] != 3:
            raise ServeError(
                f"frames must have shape (N, H, W, 3); got {frames.shape}")
        if masks.ndim != 3:
            raise ServeError(f"masks must have shape (N, H, W); got {masks.shape}")
        if frames.shape[:3] != masks.shape:
            raise ServeError(
                f"frames {frames.shape[:3]} and masks {masks.shape} do not match")
        count, height, width = int(frames.shape[0]), int(frames.shape[1]), int(frames.shape[2])
        input_height, input_width = height, width

        max_frames = self.max_frames
        if max_frames is not None and count > max_frames:
            raise ServeError(
                f"this inference window has {count} frames but the server's "
                f"--max-frames is {max_frames}; lower --segment-frames or "
                f"restart serve with a larger --max-frames",
                code="frames_limit_exceeded")
        max_pixels = self.max_pixels
        out_height, out_width = height, width
        if max_pixels is not None and width * height > max_pixels:
            # 服务端 max-pixels 是显存硬上限。字幕框略大时不再直接失败，
            # 先把裁剪窗口等比缩到上限内推理，再把擦除结果放回原尺寸。
            import math

            scale = math.sqrt(max_pixels / float(width * height)) * 0.98
            resize_w = max(16, int(width * scale) // 16 * 16)
            resize_h = max(16, int(height * scale) // 16 * 16)
            while resize_w * resize_h > max_pixels and (resize_w > 16 or resize_h > 16):
                if resize_w >= resize_h and resize_w > 16:
                    resize_w -= 16
                elif resize_h > 16:
                    resize_h -= 16
                else:
                    break
            if resize_w * resize_h > max_pixels:
                raise ServeError(
                    f"this crop is {width}x{height} ({width * height} pixels) but "
                    f"the server's --max-pixels is {max_pixels}; lower "
                    f"--crop-fixed-expansion-px/--segment-frames or restart serve "
                    f"with a larger --max-pixels",
                    code="pixels_limit_exceeded")
            self._log(
                f"[serve] crop {width}x{height} exceeds max_pixels={max_pixels}; "
                f"downscale to {resize_w}x{resize_h} for inference"
            )
            frames = np.stack([
                np.asarray(Image.fromarray(frame).resize((resize_w, resize_h), Image.Resampling.BILINEAR))
                for frame in frames
            ])
            masks = np.stack([
                np.asarray(Image.fromarray(mask, mode="L").resize((resize_w, resize_h), Image.Resampling.NEAREST))
                for mask in masks
            ])
            width, height = resize_w, resize_h

        self._record_shape(
            frames=count,
            width=width,
            height=height,
            steps=int(num_inference_steps),
            iterations=int(iterations),
        )
        started = time.perf_counter()
        self._log(f"[serve] upload {count} frames {width}x{height}"
                  f"{' (' + label + ')' if label else ''}")
        frames_zip = _encode_png_zip(frames, gray=False)
        masks_zip = _encode_png_zip(masks, gray=True)
        upload_bytes = len(frames_zip) + len(masks_zip)
        self._log(f"[serve] upload size: frames {len(frames_zip) / 2 ** 20:.1f} MiB, "
                  f"masks {len(masks_zip) / 2 ** 20:.1f} MiB")

        data = {
            "options": json.dumps({
                "num_inference_steps": int(num_inference_steps),
                "iterations": int(iterations),
                "seed": int(seed),
                "mask_threshold": int(mask_threshold),
                "max_frames": count,
            }),
            "output": json.dumps({"format": "zip"}),
            "async": "true",
        }
        files = {
            "frames_archive": ("frames.zip", frames_zip, "application/zip"),
            # ``mask_video`` accepts an archive and has the larger video byte
            # limit on the server (the ``mask`` field is capped as an image).
            "mask_video": ("masks.zip", masks_zip, "application/zip"),
        }
        self._trace.write(
            "erase.window",
            label=label,
            frames=count,
            input_width=input_width,
            input_height=input_height,
            inference_width=width,
            inference_height=height,
            max_pixels=max_pixels,
            options={
                "num_inference_steps": int(num_inference_steps),
                "iterations": int(iterations),
                "seed": int(seed),
                "mask_threshold": int(mask_threshold),
                "max_frames": count,
            },
            output={"format": "zip"},
            async_requested=True,
            frames_archive_bytes=len(frames_zip),
            mask_video_bytes=len(masks_zip),
            upload_bytes=upload_bytes,
        )

        response = self._request(
            "POST", self._url("/v1/video/erase"),
            retry=True, retry_connection=False,
            data=data, files=files,
            timeout=(min(15.0, self.config.request_timeout),
                     self.config.request_timeout),
        )
        if response.status_code not in (200, 201, 202):
            message, code, payload = self._error_payload(response)
            raise ServeError(
                f"erase request rejected: {message}",
                status_code=response.status_code, code=code, payload=payload)
        payload = self._json(response, "erase response")
        job_id = str(payload.get("job_id") or payload.get("id") or "")
        async_job = response.status_code == 202 or payload.get("status") in (
            "queued", "running")
        if async_job:
            if not job_id:
                raise ServeError("server accepted the job but returned no job id",
                                 code="invalid_server_response")
            self._log(f"[serve] job {job_id} queued")
        else:
            result = payload
            job_id = str(result.get("job_id") or job_id or "")
        if job_id:
            self._progress(
                "job_submitted", job_id=job_id, frames=count,
                width=width, height=height)
        elapsed_ms = 0.0
        try:
            if async_job:
                result = self._wait_for_job(job_id)
            if result.get("status") not in (None, "completed"):
                message, code = self._result_error(result)
                raise ServeError(message, code=code, job_id=job_id or None,
                                 payload=result)

            output = result.get("output") or {}
            zip_url = output.get("zip_url")
            if not zip_url:
                raise ServeError(
                    "server result has no output.zip_url (did it return "
                    f"format={output.get('format')!r}?)", job_id=job_id or None,
                    payload=result)
            self._log(f"[serve] download {zip_url}")
            zip_bytes = self._download(zip_url)
            frames_out = _decode_frames_zip(
                zip_bytes, expected=count, expected_size=(width, height))
            if (width, height) != (out_width, out_height):
                frames_out = np.stack([
                    np.asarray(Image.fromarray(frame).resize((out_width, out_height), Image.Resampling.BILINEAR))
                    for frame in frames_out
                ])
                self._log(f"[serve] upscale result back to {out_width}x{out_height}")
            elapsed_ms = round((time.perf_counter() - started) * 1000.0, 3)
        except BaseException as exc:
            if job_id and not self.config.keep_jobs:
                self._progress(
                    "job_cancel_requested", job_id=job_id,
                    code=str(getattr(exc, "code", None) or type(exc).__name__))
                self._delete_job(job_id)
                self._progress("job_cancelled", job_id=job_id)
            raise

        if job_id and not self.config.keep_jobs:
            self._delete_job(job_id)
            self._progress("job_deleted", job_id=job_id)
        timing = result.get("timing") or {}
        self.calls += 1
        self.upload_bytes += upload_bytes
        self.download_bytes += len(zip_bytes)
        self.inference_ms += float(timing.get("inference_ms") or 0.0)
        self.server_e2e_ms += float(timing.get("e2e_ms") or 0.0)
        route = str(result.get("route") or "")
        if route:
            self.routes.add(route)
        self._progress(
            "job_completed", job_id=job_id, frames=count,
            width=width, height=height,
            elapsed_s=round(elapsed_ms / 1000.0, 2),
            inference_ms=round(float(timing.get("inference_ms") or 0.0), 1),
            e2e_ms=round(float(timing.get("e2e_ms") or 0.0), 1),
        )
        return ServeFrameResult(
            frames=frames_out, job_id=job_id, result=result,
            upload_bytes=upload_bytes, download_bytes=len(zip_bytes),
            request_elapsed_ms=elapsed_ms)

    def summary(self) -> str:
        """One-line totals for a finished run (no extra server calls)."""
        if not self.calls:
            return "no inference requests"
        routes = ",".join(sorted(self.routes)) or "?"
        return (f"{self.calls} window(s), route={routes}, "
                f"infer={self.inference_ms / 1000.0:.2f}s, "
                f"server_e2e={self.server_e2e_ms / 1000.0:.2f}s, "
                f"up={self.upload_bytes / 2 ** 20:.1f}MiB, "
                f"down={self.download_bytes / 2 ** 20:.1f}MiB")

    # -------------------------------------------------------------- job flow
    def _result_error(self, result: dict[str, Any]) -> tuple[str, Optional[str]]:
        error = result.get("error") or {}
        if isinstance(error, dict) and error:
            message = str(error.get("message") or "server job failed")
            code = error.get("code")
            return message, self._classify_error(message, code)
        return "server job failed", None

    def _wait_for_job(self, job_id: str) -> dict[str, Any]:
        deadline = time.monotonic() + self.config.job_timeout
        last_status = ""
        while True:
            # 网关在捕获新 CUDA Graph / 首次 INT8 校准期间会长时间阻塞事件循环，
            # 轮询请求本身也会一直挂起直到推理结束；读超时不能低于 request_timeout，
            # 否则会把仍在正常执行的长作业误判为 connection_failed。
            response = self._request(
                "GET", self._url(f"/v1/video/erase/jobs/{job_id}"),
                timeout=(min(10.0, self.config.request_timeout),
                         min(300.0, self.config.request_timeout)))
            if response.status_code == 404:
                raise ServeError(f"job {job_id} disappeared from the server",
                                 status_code=404, job_id=job_id,
                                 code="job_not_found")
            if response.status_code != 200:
                message, code, payload = self._error_payload(response)
                raise ServeError(f"cannot poll job {job_id}: {message}",
                                 status_code=response.status_code, code=code,
                                 job_id=job_id, payload=payload)
            result = self._json(response, f"job {job_id}")
            status = str(result.get("status") or "")
            if status != last_status:
                self._log(f"[serve] job {job_id}: {status or 'unknown'}")
                self._progress(
                    "job_status", job_id=job_id, status=status or "unknown")
                last_status = status
            if status == "completed":
                return result
            if status == "failed":
                message, code = self._result_error(result)
                raise ServeError(f"job {job_id} failed: {message}", code=code,
                                 job_id=job_id, payload=result)
            if status == "cancelled":
                raise ServeError(f"job {job_id} was cancelled", code="cancelled",
                                 job_id=job_id, payload=result)
            if time.monotonic() >= deadline:
                raise ServeError(
                    f"job {job_id} did not finish within "
                    f"{self.config.job_timeout:.0f}s; it is still on the server "
                    f"(check GET /v1/video/erase/jobs/{job_id})",
                    code="job_timeout", job_id=job_id)
            time.sleep(self.config.poll_interval)

    def _download(self, path: str) -> bytes:
        response = self._request(
            "GET", self._url(path), stream=True,
            timeout=(min(15.0, self.config.request_timeout),
                     self.config.request_timeout))
        if response.status_code != 200:
            message, code, payload = self._error_payload(response)
            raise ServeError(f"cannot download the result: {message}",
                             status_code=response.status_code, code=code,
                             payload=payload)
        buffer = bytearray()
        for chunk in response.iter_content(chunk_size=1024 * 1024):
            if chunk:
                buffer.extend(chunk)
        self._trace.write(
            "erase.download",
            path=path,
            bytes=len(buffer),
        )
        return bytes(buffer)

    def _delete_job(self, job_id: str) -> None:
        try:
            response = self._request(
                "DELETE", self._url(f"/v1/video/erase/jobs/{job_id}"),
                retry=False,
                timeout=(min(10.0, self.config.request_timeout),
                         min(30.0, self.config.request_timeout)))
            if response.status_code not in (200, 404):
                self._log(f"[serve] warning: cannot delete job {job_id} "
                          f"(HTTP {response.status_code}); the server will "
                          f"expire it")
        except ServeError as exc:
            self._log(f"[serve] warning: cannot delete job {job_id}: {exc}")
