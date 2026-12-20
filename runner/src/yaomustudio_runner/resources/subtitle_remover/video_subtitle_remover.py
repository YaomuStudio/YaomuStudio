"""视频字幕擦除（FlashRT serve 版）。

结构与 ``video_subtitle_remover.py``（原始 diffusers 版本）保持一致：帧收集、
positions 解析、镜头切分、矩形/精确文字 mask、4n+1 推理窗口、局部裁剪、回填
混合和输出文件命名都不变。区别只有一处——模型推理不再在本进程加载 torch，
而是把每个推理窗口的裁剪帧和逐帧 mask 发给 ``flashcli serve`` 的
``POST /v1/video/erase``，取回擦除后的裁剪帧后按原逻辑回填。

因此本程序只需要轻量 Python 依赖（numpy/scipy/Pillow/opencv/scenedetect），
不依赖 GPU、torch 或模型权重；GPU 和权重都在 FlashRT serve 端。

用法::

    python video_subtitle_remover.py \
        --frames-dir /path/frames --positions-file positions.json \
        --output-dir /path/out \
        --server-url http://192.168.2.36:8080 --api-key sk-xxx

输入参数和输出目录结构与原版一致：输出目录中会出现与输入同名的所有帧
（带字幕的帧被擦除，其余帧原样复制），``--save-debug-inpaint`` 时另有
``_debug_model_output/``。
"""

import argparse
import hashlib
import json
import os
import shutil
import sys
import threading
import time
from bisect import bisect_left, bisect_right
from concurrent.futures import FIRST_COMPLETED, ThreadPoolExecutor, wait, as_completed
from pathlib import Path
from typing import Any, Dict, List, NamedTuple, Optional, Sequence, Set, Tuple

import numpy as np
import scipy.ndimage
from PIL import Image, ImageFilter

from scene_detect import detect_scenes
from serve_client import ServeClient, ServeConfig, ServeError


# Wan VAE 的时间/空间缩放；FlashRT serve 端按同样的规则工作。
VAE_SCALE_FACTOR_TEMPORAL = 4
VAE_SCALE_FACTOR_SPATIAL = 8
CROP_GRID_PX = 2 * VAE_SCALE_FACTOR_SPATIAL  # 16

DEFAULT_NUM_INFERENCE_STEPS = 12
DEFAULT_SEED = 42
DEFAULT_GAP_MERGE_FRAMES = 12
DEFAULT_SEGMENT_FRAMES = 114
DEFAULT_MAX_FRAMES_FALLBACK = 121
DEFAULT_SHAPE_BUCKET = True

# 网关默认最多缓存 max_graphs=4 个 CUDA Graph；未命中形状时要重新捕获，
# 代价远高于一次推理。把每次推理统一到同一画布/帧数后，整条视频只需捕获一次。
FRAME_BUCKET_TEMPORAL = 4  # VAE 要求 4n+1 帧

# 窗口级断点续跑缓存：只缓存与当前输入/参数/模型完全匹配的已完成窗口输出。
# 修改任何会改变像素结果的算法时必须提升该 schema，使旧缓存全部失效。
ERASE_CACHE_SCHEMA = 1


def build_window_cache_key(source_fingerprint: str, params: Dict[str, Any]) -> str:
    """由 Runner 的源指纹与客户端全部生效参数派生稳定的窗口缓存 key。"""
    text = str(source_fingerprint or "").strip()
    if len(text) != 64 or any(ch not in "0123456789abcdef" for ch in text):
        raise ValueError("--source-fingerprint 必须是 64 位小写十六进制字符串")
    raw = json.dumps(
        {"schema": ERASE_CACHE_SCHEMA, "source": text, "params": params},
        ensure_ascii=False,
        sort_keys=True,
        separators=(",", ":"),
    )
    return hashlib.sha256(raw.encode("utf-8")).hexdigest()


def _cache_sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def _link_or_copy_file(src: Path, dst: Path) -> None:
    dst.parent.mkdir(parents=True, exist_ok=True)
    try:
        if dst.exists() or dst.is_symlink():
            dst.unlink()
    except OSError:
        pass
    try:
        os.link(src, dst)
    except OSError:
        shutil.copy2(src, dst)


def _store_cached_unit(
    cache_root: Path,
    cache_key: str,
    unit_index: int,
    frame_names: Sequence[str],
    output_dir: Path,
) -> bool:
    """把已完成的窗口输出原子写入缓存；任何失败都只放弃缓存，不影响结果。"""
    unit_dir = cache_root / f"unit-{unit_index:04d}"
    temp_dir = cache_root / f".tmp-unit-{unit_index:04d}-{os.getpid()}-{time.time_ns()}"
    try:
        temp_dir.mkdir(parents=True, exist_ok=False)
        frames: List[Dict[str, Any]] = []
        for name in frame_names:
            src = output_dir / name
            if not src.is_file():
                shutil.rmtree(temp_dir, ignore_errors=True)
                return False
            dst = temp_dir / name
            _link_or_copy_file(src, dst)
            frames.append({
                "name": name,
                "size": dst.stat().st_size,
                "sha256": _cache_sha256_file(dst),
            })
        manifest = {
            "schema": ERASE_CACHE_SCHEMA,
            "key": cache_key,
            "unit": int(unit_index),
            "frames": frames,
        }
        (temp_dir / "manifest.json").write_text(
            json.dumps(manifest, ensure_ascii=False, separators=(",", ":")),
            encoding="utf-8",
        )
        if unit_dir.exists():
            shutil.rmtree(unit_dir, ignore_errors=True)
        os.replace(temp_dir, unit_dir)
        return True
    except OSError:
        shutil.rmtree(temp_dir, ignore_errors=True)
        return False


def _client_trace(client: Any, event: str, **fields: Any) -> None:
    trace = getattr(client, "trace_event", None)
    if not callable(trace):
        return
    try:
        trace(event, **fields)
    except Exception:
        # 观测数据不得影响擦除主流程。
        pass


def _restore_cached_unit(
    cache_root: Path,
    cache_key: str,
    unit_index: int,
    frame_names: Sequence[str],
    output_dir: Path,
) -> bool:
    """校验并复用缓存的窗口输出；指纹、帧列表、尺寸或哈希任一不符即丢弃重算。"""
    unit_dir = cache_root / f"unit-{unit_index:04d}"
    manifest_path = unit_dir / "manifest.json"
    if not manifest_path.is_file():
        return False
    try:
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        if (
            not isinstance(manifest, dict)
            or manifest.get("schema") != ERASE_CACHE_SCHEMA
            or manifest.get("key") != cache_key
            or manifest.get("unit") != int(unit_index)
        ):
            raise ValueError("cache manifest mismatch")
        entries = manifest.get("frames")
        if not isinstance(entries, list):
            raise ValueError("cache manifest frames")
        expected_names = list(frame_names)
        names = [str(item.get("name") or "") for item in entries if isinstance(item, dict)]
        if names != expected_names:
            raise ValueError("cache frame list mismatch")
        for item in entries:
            name = str(item["name"])
            cached = unit_dir / name
            if not cached.is_file():
                raise ValueError("cache frame missing")
            if cached.stat().st_size != int(item.get("size", -1)):
                raise ValueError("cache frame size mismatch")
            if _cache_sha256_file(cached) != str(item.get("sha256") or ""):
                raise ValueError("cache frame digest mismatch")
        for item in entries:
            _link_or_copy_file(unit_dir / str(item["name"]), output_dir / str(item["name"]))
        return True
    except (OSError, ValueError, TypeError, json.JSONDecodeError):
        shutil.rmtree(unit_dir, ignore_errors=True)
        return False

# 模型根目录（原版用于加载 diffusers 权重；serve 版不再使用，保留以兼容
# 可能引用该常量的外部脚本/文档）。
BASE_DIR = Path(__file__).resolve().parent
MODEL_ROOT = BASE_DIR / "minimax-remover"

PROGRESS_ENV = "YAOMU_ERASE_PROGRESS_FILE"
_PROGRESS_KEYS = frozenset(
    {
        "job_id",
        "status",
        "code",
        "wait_s",
        "frames",
        "width",
        "height",
        "crop_width",
        "crop_height",
        "steps",
        "iterations",
        "repeat",
        "unique_shapes",
        "index",
        "total",
        "units",
        "subtitle_items",
        "elapsed_s",
        "inference_ms",
        "e2e_ms",
        "status_code",
    }
)


class EraseProgress:
    """只写结构化、无字幕文本的安全进度 JSONL；供 Runner 读取与日志上报。"""

    def __init__(self, path: Optional[Path]) -> None:
        self._path = path
        self._lock = threading.Lock()

    @classmethod
    def from_env(cls) -> "EraseProgress":
        raw = str(os.environ.get(PROGRESS_ENV, "")).strip()
        return cls(Path(raw) if raw else None)

    def emit(self, event: str, **fields: Any) -> None:
        if self._path is None:
            return
        record: Dict[str, Any] = {"event": str(event)}
        for key, value in fields.items():
            if key not in _PROGRESS_KEYS or value is None:
                continue
            if isinstance(value, str):
                value = "".join(ch for ch in value if 32 <= ord(ch) < 127)[:128]
            record[key] = value
        line = json.dumps(record, ensure_ascii=False, separators=(",", ":")) + "\n"
        try:
            with self._lock:
                self._path.parent.mkdir(parents=True, exist_ok=True)
                with self._path.open("a", encoding="utf-8") as handle:
                    handle.write(line)
                    handle.flush()
        except OSError:
            pass

    def record(self, payload: Dict[str, Any]) -> None:
        if not isinstance(payload, dict):
            return
        event = str(payload.get("event") or "unknown")
        fields = {k: v for k, v in payload.items() if k != "event"}
        self.emit(event, **fields)


def collect_frame_files(frames_dir: Path) -> List[Path]:
    """
    参考 ProPainter 版本:
    - 只接受数字命名的图片文件，数字即为帧号
    - 支持 png/jpg/jpeg（含大小写）
    - 同一帧号多种扩展名时只保留第一个，并给出警告
    """
    if not frames_dir.exists():
        raise FileNotFoundError(f"帧文件夹不存在: {frames_dir}")

    supported_patterns = ["*.png", "*.jpg", "*.jpeg", "*.PNG", "*.JPG", "*.JPEG"]
    frame_files: List[Tuple[int, Path]] = []

    for pattern in supported_patterns:
        for file in frames_dir.glob(pattern):
            try:
                frame_num = int(file.stem)
                frame_files.append((frame_num, file))
            except ValueError:
                print(f"  警告: 跳过非数字命名的文件: {file.name}")
                continue

    frame_files_dict: Dict[int, Path] = {}
    for frame_num, file_path in frame_files:
        if frame_num not in frame_files_dict:
            frame_files_dict[frame_num] = file_path
        else:
            print(
                f"  警告: 发现重复帧号 {frame_num}，已存在 {frame_files_dict[frame_num].name}，跳过 {file_path.name}"
            )

    if not frame_files_dict:
        raise ValueError(
            f"在目录 {frames_dir} 中没有找到帧图像（仅支持 png/jpg/jpeg 且文件名为数字）"
        )

    sorted_items = sorted(frame_files_dict.items(), key=lambda x: x[0])
    return [p for _, p in sorted_items]


def load_frames(
    image_paths: List[Path], num_workers: int = 8
) -> Tuple[np.ndarray, Tuple[int, int]]:
    """
    并行加载并统一 resize 到同一分辨率。

    关键点：返回 uint8，推理前再做 dtype/归一化转换，减少内存占用与 CPU 转换开销。
    """
    if not image_paths:
        raise ValueError("image_paths 不能为空")

    # 先同步加载第一帧确定基准尺寸
    img0 = Image.open(image_paths[0]).convert("RGB")
    base_width, base_height = img0.size
    img0_np = np.array(img0, dtype=np.uint8)
    images: List[np.ndarray] = [img0_np]

    if len(image_paths) == 1:
        return np.stack(images, axis=0), (base_width, base_height)

    # 线程并行加载其余帧（IO + 解码 + resize）
    max_workers = max(1, min(num_workers, (os.cpu_count() or 4), len(image_paths)))
    results: List[np.ndarray] = [img0_np] + [None] * (len(image_paths) - 1)  # type: ignore[list-item]

    def _load_one(idx: int, path: Path) -> Tuple[int, np.ndarray]:
        img = Image.open(path).convert("RGB")
        if img.size != (base_width, base_height):
            img = img.resize((base_width, base_height), Image.Resampling.BILINEAR)
        return idx, np.array(img, dtype=np.uint8)

    with ThreadPoolExecutor(max_workers=max_workers) as ex:
        futures = [
            ex.submit(_load_one, idx, path)
            for idx, path in enumerate(image_paths[1:], start=1)
        ]
        for fut in as_completed(futures):
            idx, arr = fut.result()
            results[idx] = arr

    frames = np.stack(results, axis=0)
    return frames, (base_width, base_height)


def load_positions(positions_file: Path) -> List[Dict]:
    with positions_file.open("r", encoding="utf-8") as f:
        data = json.load(f)
    if not isinstance(data, list):
        raise ValueError("positions 文件格式错误，应为数组")
    return data


def compute_inference_size(orig_width: int, orig_height: int) -> Tuple[int, int]:
    """
    旧逻辑：根据原始分辨率计算整体缩放后的推理分辨率。
    当前文件内部已不再使用该函数，保留仅为兼容外部可能的引用。
    """
    if orig_height < orig_width:
        return 848, 480  # 横向（占位返回）
    else:
        return 480, 848  # 纵向（占位返回）


TEXT_MASK_MIN_FRAMES = 3
TEXT_MASK_DILATE_ITERS = 1
TEXT_MASK_NOISE_FLOOR = 0.08

# 精确文字 mask 改进参数：用「小窗口 top-hat」提取笔画，取代「大窗口中值背景」，
# 以在相对静止画面下收窄检测范围（静止大物体/平滑渐变被抑制，只剩笔画轮廓）。
TEXT_STROKE_SIGMA = 2.2        # 高斯拉普拉斯式结构元 sigma（衡量「比笔画更细的局部结构」）
TEXT_TOP_PERCENTILE = 96.0     # 归一化上限分位（保留顶部最强笔画）
TEXT_FLOOR_PERCENTILE = 30.0   # 归一化下限分位（越低越严格收敛于文字）


def _clamp_item_boxes(
    item: Dict,
    orig_width: int,
    orig_height: int,
) -> List[Tuple[int, int, int, int]]:
    """提取条目 bbox 做合法性与边界裁剪预处理（与具体帧无关）。"""
    boxes = item.get("boxes")
    if not boxes and "bbox" in item:
        boxes = [item["bbox"]]
    if not boxes:
        return []

    clamped_boxes: List[Tuple[int, int, int, int]] = []
    dilate = 0  # 二选一：脚本侧 dilate 设为 0（膨胀交给 pipeline 的 iterations）
    for box in boxes:
        if not isinstance(box, (list, tuple)) or len(box) != 4:
            continue
        x1, y1, x2, y2 = map(int, box)
        if dilate > 0:
            x1 -= dilate
            y1 -= dilate
            x2 += dilate
            y2 += dilate
        x1 = max(0, min(orig_width, x1))
        x2 = max(0, min(orig_width, x2))
        y1 = max(0, min(orig_height, y1))
        y2 = max(0, min(orig_height, y2))
        if x2 <= x1 or y2 <= y1:
            continue
        clamped_boxes.append((x1, y1, x2, y2))
    return clamped_boxes


def _extract_static_text_alpha(
    frames: np.ndarray,
    dilate_iters: int,
    feather_px: int,
) -> Optional[np.ndarray]:
    """
    时间维背景估计：从一组覆盖某字幕时段的帧（已裁剪到 bbox+margin 区域）提取
    每像素静止文字 alpha。

    原理：
      - 字幕静止、背景在动。逐像素时间中值帧会把运动背景抹平，留下静止文字；
      - 用「小窗口 top-hat」提取比笔画更细的局部高对比结构，取代大窗口中值背景。
        这样在相对静止画面里，大块静物/平滑渐变会被抑制，检测范围自然收窄到笔画；
      - 时间标准差用于抑制恰好路过的活动物体（动态 -> 高 std -> 低 staticness）。
    返回 (rh, rw) float32 alpha ∈ [0,1]；找不到文字时返回 None。
    """
    n, rh, rw, _ = frames.shape
    if n < TEXT_MASK_MIN_FRAMES or rh < 8 or rw < 8:
        return None

    f = frames.astype(np.float32)
    tstd = f.std(axis=0)
    # 时间中值帧（而非均值）：要求该像素在多数帧一致，抗背景闪烁/细纹理误检
    tmed = np.median(f, axis=0)

    # 小窗口 top-hat：亮白 >= 平滑背景，黑笔 <= 平滑背景，两方向取最大即局部笔画对比度。
    # 高斯尺度约等于笔画粗细（比它粗的结构被抑制），因此静止大物体/渐变不会进入 score。
    sigma = max(1.0, TEXT_STROKE_SIGMA)
    stroke = np.zeros((rh, rw), dtype=np.float32)
    for c in range(3):
        bg_c = scipy.ndimage.gaussian_filter(tmed[:, :, c], sigma=sigma)
        stroke = np.maximum(stroke, np.maximum(tmed[:, :, c] - bg_c, bg_c - tmed[:, :, c]))

    # 静态性：文字像素时间 std 低，路过物体 std 高（抑制正好路过的物体）
    staticness = 1.0 / (1.0 + tstd.max(axis=-1) * 0.05)
    score = stroke * staticness

    hi = float(np.percentile(score, TEXT_TOP_PERCENTILE))
    t0 = float(np.percentile(score, TEXT_FLOOR_PERCENTILE))
    if hi <= t0 + 1e-6 or hi <= 0.0:
        return None

    alpha = np.clip((score - t0) / (hi - t0), 0.0, 1.0)
    alpha[alpha < TEXT_MASK_NOISE_FLOOR] = 0.0

    # 膨胀仅覆盖笔画自身相邻区域（覆盖文字反锯齿边缘），不做大面积扩张
    if dilate_iters > 0:
        binm = alpha > 0.05
        binm = scipy.ndimage.binary_dilation(binm, iterations=dilate_iters)
        alpha = np.maximum(alpha, binm.astype(np.float32))

    # 羽化只在笔画附近生效，且不向外溢出过多，避免软边把 mask 撑宽
    if feather_px > 0:
        hit = alpha > TEXT_MASK_NOISE_FLOOR
        soft = scipy.ndimage.gaussian_filter(alpha, sigma=max(0.5, float(feather_px)))
        allow = scipy.ndimage.binary_dilation(hit, iterations=feather_px + dilate_iters)
        alpha = np.clip(np.where(allow, soft, 0.0), 0.0, 1.0)

    return alpha


def _compute_item_text_masks(
    item_fns: List[int],
    frame_to_local: Dict[int, int],
    frame_paths: List[Path],
    clamped_boxes: List[Tuple[int, int, int, int]],
    orig_width: int,
    orig_height: int,
    feather_px: int,
) -> Optional[np.ndarray]:
    """
    为某字幕条目的所有覆盖帧生成精确文字 mask。
    返回 (n, orig_height, orig_width) float32，或失败时返回 None（调用方退回 bbox）。
    """
    if len(item_fns) < TEXT_MASK_MIN_FRAMES:
        return None

    bx1 = min(b[0] for b in clamped_boxes)
    bx2 = max(b[2] for b in clamped_boxes)
    by1 = min(b[1] for b in clamped_boxes)
    by2 = max(b[3] for b in clamped_boxes)

    margin = max(8, TEXT_MASK_DILATE_ITERS + int(feather_px) + 4)
    r1 = max(0, by1 - margin)
    c1 = max(0, bx1 - margin)
    r2 = min(orig_height, by2 + margin)
    c2 = min(orig_width, bx2 + margin)
    if r2 - r1 < 8 or c2 - c1 < 8:
        return None

    n = len(item_fns)
    region = np.zeros((n, r2 - r1, c2 - c1, 3), dtype=np.uint8)
    for j, fn in enumerate(item_fns):
        path = frame_paths[frame_to_local[fn]]
        img = Image.open(path).convert("RGB")
        if img.size != (orig_width, orig_height):
            img = img.resize((orig_width, orig_height), Image.Resampling.BILINEAR)
        region[j] = np.array(img, dtype=np.uint8)[r1:r2, c1:c2, :]

    alpha = _extract_static_text_alpha(
        region, TEXT_MASK_DILATE_ITERS, feather_px
    )
    if alpha is None:
        return None

    full = np.zeros((orig_height, orig_width), dtype=np.float32)
    full[r1:r2, c1:c2] = alpha
    # 静止字幕：同一 alpha 应用到条目覆盖的所有帧
    return np.broadcast_to(full[None, ...], (n, orig_height, orig_width))


def build_masks_for_frames(
    positions: List[Dict],
    frame_paths: List[Path],
    orig_width: int,
    orig_height: int,
    text_mask: bool = False,
    text_mask_feather_px: int = 2,
) -> Tuple[np.ndarray, List[bool]]:
    """
    按需为指定帧列表生成原始分辨率的 mask。
    返回 (masks_np, has_subtitle)，masks_np 形状为 (n, orig_height, orig_width, 1)。

    默认为矩形 bbox 填充；text_mask=True 时改用「时间维背景估计」提取精确文字
    像素级 alpha（膨胀 + 羽化），从而避免 bbox 矩形上下两条水平硬边导致的横线。
    """
    frame_numbers = [int(p.stem) for p in frame_paths]
    frame_to_local: Dict[int, int] = {fn: i for i, fn in enumerate(frame_numbers)}
    frame_numbers_sorted = sorted(frame_numbers)

    n = len(frame_paths)
    masks_np = np.zeros((n, orig_height, orig_width, 1), dtype=np.float32)
    has_subtitle = [False] * n

    for item in positions:
        start_frame = int(item.get("start_frame", 0))
        end_frame = int(item.get("end_frame", -1))
        if end_frame < start_frame:
            continue
        clamped_boxes = _clamp_item_boxes(item, orig_width, orig_height)
        if not clamped_boxes:
            continue

        # 仅迭代当前段内真实存在的帧号，避免遍历整段区间造成的浪费
        lo = bisect_left(frame_numbers_sorted, start_frame)
        hi = bisect_right(frame_numbers_sorted, end_frame)
        if lo >= hi:
            continue
        item_fns = frame_numbers_sorted[lo:hi]

        text_masks: Optional[np.ndarray] = None
        if text_mask:
            text_masks = _compute_item_text_masks(
                item_fns,
                frame_to_local,
                frame_paths,
                clamped_boxes,
                orig_width,
                orig_height,
                text_mask_feather_px,
            )

        if text_masks is not None:
            for j, fn in enumerate(item_fns):
                local_idx = frame_to_local[fn]
                masks_np[local_idx, :, :, 0] = np.maximum(
                    masks_np[local_idx, :, :, 0], text_masks[j]
                )
                has_subtitle[local_idx] = True
        else:
            for frame_id in item_fns:
                local_idx = frame_to_local[frame_id]
                for x1, y1, x2, y2 in clamped_boxes:
                    masks_np[local_idx, y1:y2, x1:x2, 0] = np.maximum(
                        masks_np[local_idx, y1:y2, x1:x2, 0], 1.0
                    )
                has_subtitle[local_idx] = True

    return masks_np, has_subtitle


def resize_frames(
    frames_np: np.ndarray, target_width: int, target_height: int
) -> np.ndarray:
    """
    将帧数组缩放到目标分辨率。
    输入: (n, h, w, 3) float32，输出: (n, target_height, target_width, 3) float32。
    """
    n = frames_np.shape[0]
    result = np.zeros((n, target_height, target_width, 3), dtype=np.float32)
    for i in range(n):
        img = Image.fromarray(frames_np[i].astype(np.uint8)).resize(
            (target_width, target_height), Image.Resampling.BILINEAR
        )
        result[i] = np.array(img, dtype=np.float32)
    return result


def resize_masks(
    masks_np: np.ndarray, target_width: int, target_height: int
) -> np.ndarray:
    """
    将 mask 数组缩放到目标分辨率（NEAREST 插值保持二值性）。
    输入: (n, h, w, 1) float32，输出: (n, target_height, target_width, 1) float32。
    """
    n = masks_np.shape[0]
    result = np.zeros((n, target_height, target_width, 1), dtype=np.float32)
    for i in range(n):
        mask_uint8 = (masks_np[i, :, :, 0] * 255).astype(np.uint8)
        mask_pil = Image.fromarray(mask_uint8, mode="L").resize(
            (target_width, target_height), Image.Resampling.NEAREST
        )
        result[i, :, :, 0] = (np.array(mask_pil) > 127).astype(np.float32)
    return result


def has_any_subtitle_in_frames(positions: List[Dict], frame_numbers: List[int]) -> bool:
    """快速判断给定帧列表中是否包含需要擦除字幕的帧，避免提前加载模型。"""
    frame_set = set(frame_numbers)
    for item in positions:
        start_frame = int(item.get("start_frame", 0))
        end_frame = int(item.get("end_frame", -1))
        if end_frame < start_frame:
            continue
        boxes = item.get("boxes") or ([item["bbox"]] if "bbox" in item else [])
        if not boxes:
            continue
        for frame_id in range(start_frame, end_frame + 1):
            if frame_id in frame_set:
                return True
    return False


def compute_feather_radius(
    orig_width: int, orig_height: int, blend_feather_radius: int
) -> int:
    """0 表示按分辨率自动估算（480p 短边约 3px）。"""
    if blend_feather_radius > 0:
        return blend_feather_radius
    ref_short = 480
    return max(1, int(3 * min(orig_width, orig_height) / ref_short))


def build_blend_alpha(
    mask_crop: np.ndarray,
    dilate_iterations: int,
    feather_radius: int,
    blend_expansion_px: int = 0,
) -> np.ndarray:
    """
    构造 crop 内合成用的 alpha，形状 (h, w, 1)，取值 [0, 1]。

    整体回填策略：
      - mask 区域 alpha=1：完整显示擦除后的修复结果；
      - mask 外围的扩展区域：alpha 由 mask 边界向外按距离平滑衰减，
        到 blend_expansion_px（即 --crop-fixed-expansion-px）处降为 0，
        实现「边缘先显示原图、再逐渐过渡到擦除后图像」的融合。
    当 blend_expansion_px<=0 时退化为整幅 crop 的全局渐变。
    """
    mask = mask_crop > 0
    if dilate_iterations > 0:
        mask = scipy.ndimage.binary_dilation(mask, iterations=dilate_iterations)
    mask_f = mask.astype(np.float32)

    # 到最近 mask 像素的欧氏距离（mask 内为 0）
    dist = scipy.ndimage.distance_transform_edt(~mask)
    max_dist = max(float(dist.max()) or 0.0, 1.0)

    # 融合宽度：优先用扩展像素；未指定则覆盖整幅 crop
    ramp_dist = float(blend_expansion_px) if blend_expansion_px > 0 else max_dist

    t = np.clip(dist / max(ramp_dist, 1.0), 0.0, 1.0)
    ramp = 1.0 - (t * t * (3.0 - 2.0 * t))  # smoothstep 补：mask 边界 1 -> 边缘 0
    alpha = np.maximum(ramp, mask_f)  # 保证 mask 区域完全不透明

    if feather_radius > 0:
        alpha_img = Image.fromarray((alpha * 255.0).astype(np.uint8), mode="L")
        soft = (
            np.array(
                alpha_img.filter(ImageFilter.GaussianBlur(radius=feather_radius)),
                dtype=np.float32,
            )
            / 255.0
        )
        alpha = np.maximum(soft, mask_f)
        alpha = np.clip(alpha, 0.0, 1.0)

    return alpha[..., None]


def build_alpha_from_mask(
    mask_crop: np.ndarray,
    dilate_iterations: int,
    feather_radius: int,
) -> np.ndarray:
    """
    精确 mask 回填用的 alpha (h, w, 1)。

    与 build_blend_alpha 的区别：不做「mask 外按距离向外扩展 ramp」，
    mask 外像素 alpha 恒为 0，因此回填后 mask 外区域完全保持原图。
    仅对 mask 本身做轻微膨胀（覆盖文字反锯齿边缘）与高斯羽化（平滑接缝）。
    """
    soft = mask_crop.astype(np.float32)
    mask = mask_crop > 0
    if dilate_iterations > 0:
        mask = scipy.ndimage.binary_dilation(mask, iterations=dilate_iterations)
    alpha = np.maximum(mask.astype(np.float32), np.clip(soft, 0.0, 1.0))

    if feather_radius > 0:
        alpha_img = Image.fromarray((alpha * 255.0).astype(np.uint8), mode="L")
        soft = (
            np.array(
                alpha_img.filter(ImageFilter.GaussianBlur(radius=feather_radius)),
                dtype=np.float32,
            )
            / 255.0
        )
        alpha = np.maximum(soft, np.clip(alpha, 0.0, 1.0))
        alpha = np.clip(alpha, 0.0, 1.0)

    return alpha[..., None]


def pad_hw_to_grid_multiple(
    height: int, width: int, grid_px: int
) -> Tuple[int, int, int, int]:
    """返回 (pad_bottom, pad_right, infer_height, infer_width)，infer_* 为 grid_px 的倍数。"""
    ph = (grid_px - height % grid_px) % grid_px
    pw = (grid_px - width % grid_px) % grid_px
    return ph, pw, height + ph, width + pw


def pad_frames_bottom_right(frames: np.ndarray, ph: int, pw: int) -> np.ndarray:
    """frames: (n, h, w, 3) uint8，在下/右用 edge 填充。"""
    if ph == 0 and pw == 0:
        return frames
    return np.pad(
        frames,
        ((0, 0), (0, ph), (0, pw), (0, 0)),
        mode="edge",
    )


def pad_masks_bottom_right(masks: np.ndarray, ph: int, pw: int) -> np.ndarray:
    """masks: (n, h, w, 1) float，填充区为 0。"""
    if ph == 0 and pw == 0:
        return masks
    return np.pad(
        masks,
        ((0, 0), (0, ph), (0, pw), (0, 0)),
        mode="constant",
        constant_values=0.0,
    )


def blend_inpainted_crop(
    orig_crop: np.ndarray,
    inpainted_crop: np.ndarray,
    alpha: np.ndarray,
) -> np.ndarray:
    """在 crop 内按 alpha 将推理结果与原图混合，crop 外由调用方保持原图。"""
    orig_f = orig_crop.astype(np.float32)
    inp_f = inpainted_crop.astype(np.float32)
    blended = orig_f * (1.0 - alpha) + inp_f * alpha
    return blended.clip(0, 255).astype(np.uint8)


def _resolve_frame_input_path(src_path: Path, output_dir: Path) -> Path:
    """优先使用已写出的擦除结果，便于重叠字幕叠擦与 lookback。"""
    out_path = output_dir / src_path.name
    return out_path if out_path.exists() else src_path


def _next_vae_temporal_length(num_frames: int, temporal: int = 4) -> int:
    """
    Wan VAE 要求帧数为 temporal*n+1，否则编解码后帧数会对不齐。
    返回 >= num_frames 的最小合法长度。
    """
    if num_frames <= 1:
        return 1
    if temporal <= 1:
        return num_frames
    rem = (num_frames - 1) % temporal
    return num_frames if rem == 0 else num_frames + (temporal - rem)


def _build_infer_window_indices(
    num_frames: int,
    core_start: int,
    core_len: int,
    lookback_frames: int,
    temporal: int = 4,
    window_min: int = 0,
    window_max: Optional[int] = None,
) -> Tuple[int, int, int]:
    """
    构造推理窗口 [window_start, window_end)。

    优先纳入 lookback 已修复帧，再向后/向前用相邻帧补齐到 temporal*n+1。
    窗口严格限制在 [window_min, window_max) 内，前后补帧都不会跨镜头。
    返回 (window_start, window_end, tensor_pad)，tensor_pad>0 表示镜头内真实帧不足，
    只能在张量尾部重复最后一帧凑齐，不会再取镜头外的文件。
    """
    if window_max is None:
        window_max = num_frames
    window_min = max(0, min(int(window_min), num_frames))
    window_max = max(window_min, min(int(window_max), num_frames))

    core_start = int(core_start)
    core_end = core_start + max(0, int(core_len))
    if core_end <= core_start:
        return window_min, window_min, 0

    before = min(max(0, int(lookback_frames)), max(0, core_start - window_min))
    window_start = core_start - before
    window_end = core_end

    target = _next_vae_temporal_length(window_end - window_start, temporal)
    need = target - (window_end - window_start)

    take_after = min(need, max(0, window_max - window_end))
    window_end += take_after
    need -= take_after

    if need > 0:
        take_before = min(need, max(0, window_start - window_min))
        window_start -= take_before

    window_start = max(window_min, window_start)
    window_end = min(window_max, max(window_end, window_start))
    have = window_end - window_start
    tensor_pad = max(0, _next_vae_temporal_length(have, temporal) - have)
    return window_start, window_end, tensor_pad


def _resolve_scene_index_bounds(
    num_frames: int,
    scene_idx_start: int,
    scene_idx_end: Optional[int],
) -> Tuple[int, int]:
    """当前镜头在 image_paths 中的 [start, end) 下标，不会扩张到邻镜头。"""
    lo = max(0, int(scene_idx_start))
    if scene_idx_end is None:
        hi = num_frames
    else:
        hi = int(scene_idx_end)
    hi = max(lo, min(num_frames, hi))
    return lo, hi


def _normalize_scene_ranges(
    scenes: Optional[Sequence[Dict]],
    frame_nums_sorted: List[int],
) -> List[Tuple[int, int]]:
    """将镜头列表规范为覆盖全部帧号的闭区间列表。"""
    if not frame_nums_sorted:
        return []
    min_fn = frame_nums_sorted[0]
    max_fn = frame_nums_sorted[-1]
    ranges: List[Tuple[int, int]] = []
    if scenes:
        for scene in scenes:
            start_frame = int(scene.get("start_frame", min_fn))
            end_frame = int(scene.get("end_frame", max_fn))
            if end_frame < start_frame:
                continue
            ranges.append((max(min_fn, start_frame), min(max_fn, end_frame)))
        ranges = [(a, b) for a, b in ranges if b >= a]
        ranges.sort()
    if not ranges:
        return [(min_fn, max_fn)]

    filled: List[Tuple[int, int]] = []
    cursor = min_fn
    for start_frame, end_frame in ranges:
        if start_frame > cursor:
            filled.append((cursor, start_frame - 1))
        if filled and start_frame <= filled[-1][1]:
            prev_start, prev_end = filled[-1]
            filled[-1] = (prev_start, max(prev_end, end_frame))
        else:
            filled.append((start_frame, end_frame))
        cursor = max(cursor, end_frame + 1)
    if cursor <= max_fn:
        filled.append((cursor, max_fn))
    return filled


def _item_boxes(item: Dict) -> List[List[int]]:
    """提取条目 bbox（支持 boxes / bbox 字段），返回整形四元组列表。"""
    boxes = item.get("boxes")
    if not boxes and "bbox" in item:
        boxes = [item["bbox"]]
    if not boxes:
        return []
    out: List[List[int]] = []
    for box in boxes:
        if isinstance(box, (list, tuple)) and len(box) == 4:
            out.append([int(box[0]), int(box[1]), int(box[2]), int(box[3])])
    return out


def _should_split_scene_items(
    scene_items: List[Tuple[Dict, List[int]]], max_merge_area_ratio: float
) -> bool:
    """
    判断同镜头内的多条字幕是否位置过散（bbox 并集面积远大于各条面积之和），
    若是则合并裁剪会得到过大的裁剪区域，退回按字幕逐条擦除更合适。
    """
    if len(scene_items) <= 1:
        return False
    if max_merge_area_ratio <= 0:
        return False
    union: Optional[List[int]] = None
    sum_area = 0.0
    for item, _ in scene_items:
        boxes = _item_boxes(item)
        if not boxes:
            continue
        b_x1 = min(b[0] for b in boxes)
        b_y1 = min(b[1] for b in boxes)
        b_x2 = max(b[2] for b in boxes)
        b_y2 = max(b[3] for b in boxes)
        sum_area += max(0, b_x2 - b_x1) * max(0, b_y2 - b_y1)
        if union is None:
            union = [b_x1, b_y1, b_x2, b_y2]
        else:
            union[0] = min(union[0], b_x1)
            union[1] = min(union[1], b_y1)
            union[2] = max(union[2], b_x2)
            union[3] = max(union[3], b_y2)
    if union is None or sum_area <= 0:
        return False
    union_area = max(0, union[2] - union[0]) * max(0, union[3] - union[1])
    return union_area / sum_area > max_merge_area_ratio


def _merge_covered_blocks(
    blocks: List[List[int]],
    merge_gap_frames: int,
    max_core_frames: int,
) -> List[List[int]]:
    """合并同镜头内间隙很小的相邻覆盖块，减少推理段数量。

    合并后跨度不超过 max_core_frames；间隙帧会进入推理窗口但无 mask，
    回填时保留原帧。merge_gap_frames<=0 时保持旧的逐连续段切块行为。
    """
    if merge_gap_frames <= 0 or len(blocks) <= 1:
        return blocks
    merged: List[List[int]] = []
    current = list(blocks[0])
    for block in blocks[1:]:
        gap = block[0] - current[-1] - 1
        span = block[-1] - current[0] + 1
        within_span = max_core_frames <= 0 or span <= max_core_frames
        if 0 <= gap <= merge_gap_frames and within_span:
            current = list(range(current[0], block[-1] + 1))
        else:
            merged.append(current)
            current = list(block)
    merged.append(current)
    return merged


def _build_scene_segments(
    item_list: List[Dict],
    covered_fns: List[int],
    frame_to_idx: Dict[int, int],
    image_paths: List[Path],
    segment_frames: int,
    scene_lo: int,
    scene_hi: int,
    scene_ordinal: int,
    merge_gap_frames: int = 0,
    max_core_frames: int = 0,
) -> List[Tuple[List[Dict], List[Path], int, int, int, int]]:
    """把镜头内覆盖帧按连续段切块，再按 segment_frames 分块，产出工作单元。"""
    units: List[Tuple[List[Dict], List[Path], int, int, int, int]] = []
    blocks: List[List[int]] = []
    for fn in covered_fns:
        if blocks and fn == blocks[-1][-1] + 1:
            blocks[-1].append(fn)
        else:
            blocks.append([fn])
    limits = [value for value in (segment_frames, max_core_frames) if value > 0]
    merge_limit = min(limits) if limits else 0
    blocks = _merge_covered_blocks(blocks, merge_gap_frames, merge_limit)
    for block in blocks:
        n = len(block)
        max_seg = n if segment_frames <= 0 else segment_frames
        for offset in range(0, n, max_seg):
            chunk_fns = block[offset : offset + max_seg]
            seg_paths = [
                image_paths[frame_to_idx[fn]]
                for fn in chunk_fns
                if fn in frame_to_idx
            ]
            if not seg_paths:
                continue
            global_start_idx = frame_to_idx[chunk_fns[0]]
            units.append(
                (item_list, seg_paths, global_start_idx, scene_ordinal, scene_lo, scene_hi)
            )
    return units


def _iter_subtitle_work_units(
    positions: List[Dict],
    image_paths: List[Path],
    segment_frames: int,
    frame_expand_frames: int = 0,
    scenes: Optional[Sequence[Dict]] = None,
    max_merge_area_ratio: float = 0.0,
    gap_merge_frames: int = 0,
    max_core_frames: int = 0,
) -> Tuple[List[Tuple[List[Dict], List[Path], int, int, int, int]], Set[int], int]:
    """
    按镜头（场景）为单位生成推理工作单元：默认同一镜头内出现的所有字幕合并为一次擦除，
    不同帧各自使用自己的 mask；若合并后 bbox 并集占地过大（过大裁剪区域），
    退回按字幕逐条擦除。

    返回:
      - work_units: [(item_list_for_mask, seg_paths, global_start_idx, scene_ordinal,
                      scene_idx_start, scene_idx_end), ...]
        item_list_for_mask 为该镜头内所有命中字幕（start/end 已按 frame_expand_frames
        扩展，bbox 不变）；scene_ordinal 为该镜头序号
        scene_idx_* 为当前镜头在 image_paths 中的 [start, end) 下标，推理窗口不得越出
      - covered_frame_nums: 被任一条字幕（含扩展）覆盖的帧号集合
      - num_subtitle_items: 参与擦除的去重字幕条数（扩展后无有效帧的被过滤）
    """
    frame_nums = [int(p.stem) for p in image_paths]
    frame_to_idx = {fn: i for i, fn in enumerate(frame_nums)}
    frame_nums_sorted = sorted(frame_to_idx.keys())
    if not frame_nums_sorted:
        return [], set(), 0
    min_fn = frame_nums_sorted[0]
    max_fn = frame_nums_sorted[-1]
    expand = max(0, int(frame_expand_frames))
    scene_ranges = _normalize_scene_ranges(scenes, frame_nums_sorted)

    # 1. 扩展并收集每条字幕的有效帧号（含 frame-expand 后的范围）
    expanded_items: List[Tuple[Dict, List[int]]] = []
    covered_frame_nums: Set[int] = set()

    for item in positions:
        start_frame = int(item.get("start_frame", 0))
        end_frame = int(item.get("end_frame", -1))
        if end_frame < start_frame:
            continue
        boxes = item.get("boxes")
        if not boxes and "bbox" in item:
            boxes = [item["bbox"]]
        if not boxes:
            continue

        start_frame = max(min_fn, start_frame - expand)
        end_frame = min(max_fn, end_frame + expand)

        lo = bisect_left(frame_nums_sorted, start_frame)
        hi = bisect_right(frame_nums_sorted, end_frame)
        if lo >= hi:
            continue

        item_for_mask = dict(item)
        item_for_mask["start_frame"] = start_frame
        item_for_mask["end_frame"] = end_frame
        item_fns = frame_nums_sorted[lo:hi]
        covered_frame_nums.update(item_fns)
        expanded_items.append((item_for_mask, item_fns))

    num_subtitle_items = len(expanded_items)

    # 2. 逐镜头生成工作单元
    work_units: List[Tuple[List[Dict], List[Path], int, int, int, int]] = []
    scene_ordinal = 0
    for scene_start_frame, scene_end_frame in scene_ranges:
        scene_lo = bisect_left(frame_nums, scene_start_frame)
        scene_hi = bisect_right(frame_nums, scene_end_frame)
        if scene_lo >= scene_hi:
            continue
        scene_fns = frame_nums[scene_lo:scene_hi]
        scene_set = set(scene_fns)

        # 2a. 收集与该镜头相交的所有字幕，及其在镜内的帧号
        scene_items: List[Tuple[Dict, List[int]]] = []
        for item_for_mask, item_fns in expanded_items:
            in_scene = sorted(set(item_fns) & scene_set)
            if in_scene:
                scene_items.append((item_for_mask, in_scene))
        if not scene_items:
            continue

        # 2b. 按镜内首个覆盖帧升序排序，保证先擦除靠前字幕（lookback 参考帧尽量已是擦除结果）
        scene_items.sort(key=lambda t: (t[1][0], int(t[0].get("end_frame", -1))))

        # 2c. 字幕空间分布是否过散：决定合并一次擦除，还是退回逐条擦除
        split_by_item = _should_split_scene_items(scene_items, max_merge_area_ratio)
        scene_ordinal += 1

        if split_by_item:
            for item_for_mask, in_scene in scene_items:
                work_units.extend(
                    _build_scene_segments(
                        item_list=[item_for_mask],
                        covered_fns=in_scene,
                        frame_to_idx=frame_to_idx,
                        image_paths=image_paths,
                        segment_frames=segment_frames,
                        scene_lo=scene_lo,
                        scene_hi=scene_hi,
                        scene_ordinal=scene_ordinal,
                        merge_gap_frames=gap_merge_frames,
                        max_core_frames=max_core_frames,
                    )
                )
        else:
            covered_in_scene = sorted(fn for fn in scene_fns if fn in covered_frame_nums)
            if not covered_in_scene:
                continue
            work_units.extend(
                _build_scene_segments(
                    item_list=[it for it, _ in scene_items],
                    covered_fns=covered_in_scene,
                    frame_to_idx=frame_to_idx,
                    image_paths=image_paths,
                    segment_frames=segment_frames,
                    scene_lo=scene_lo,
                    scene_hi=scene_hi,
                    scene_ordinal=scene_ordinal,
                    merge_gap_frames=gap_merge_frames,
                    max_core_frames=max_core_frames,
                )
            )

    return work_units, covered_frame_nums, num_subtitle_items


def _floor16(value: int) -> int:
    return max(16, (int(value) // CROP_GRID_PX) * CROP_GRID_PX)


def _canonical_inference_canvas(
    orig_width: int, orig_height: int, max_pixels: Optional[int]
) -> Optional[Tuple[int, int]]:
    """按素材方向把裁剪结果规整到一张固定推理画布（16 的倍数，面积不超限）。

    画布形状只由原视频方向与网关 max_pixels 决定；具体字幕/水印裁剪会按比例
    放入画布并居中，空余区域用边缘像素/零 mask 补齐。这样整条视频所有推理
    请求共享同一 (frames, height, width)，命中网关 CUDA Graph 缓存。
    """
    if not max_pixels or max_pixels <= 0:
        return None
    limit = int(max_pixels)
    if orig_width <= 0 or orig_height <= 0:
        return None
    aspect = max(0.05, min(20.0, float(orig_width) / float(orig_height)))
    width = _floor16(int((limit * aspect) ** 0.5))
    height = _floor16(limit // width)
    while width * height > limit and (width > CROP_GRID_PX or height > CROP_GRID_PX):
        if width >= height and width > CROP_GRID_PX:
            width -= CROP_GRID_PX
        elif height > CROP_GRID_PX:
            height -= CROP_GRID_PX
        else:
            break
    if width * height > limit:
        return None
    # 尽量把面积用满（补齐 16 的余量），保持接近原视频宽高比。
    while (width + CROP_GRID_PX) * height <= limit:
        width += CROP_GRID_PX
    while width * (height + CROP_GRID_PX) <= limit and abs(
        width / float(height + CROP_GRID_PX) - aspect
    ) < abs(width / float(height) - aspect):
        height += CROP_GRID_PX
    return width, height


def _canonical_frame_bucket(
    num_frames: int, max_frames: Optional[int]
) -> int:
    """返回能容纳 num_frames 的统一 4n+1 帧桶；不超过网关 max_frames。"""
    cap = int(max_frames) if max_frames and max_frames > 0 else DEFAULT_MAX_FRAMES_FALLBACK
    cap = max(1, ((cap - 1) // FRAME_BUCKET_TEMPORAL) * FRAME_BUCKET_TEMPORAL + 1)
    if num_frames > cap:
        return int(num_frames)
    return cap


def _client_positive_int(client: Any, name: str) -> Optional[int]:
    try:
        value = getattr(client, name, None)
        if isinstance(value, bool):
            return None
        if isinstance(value, (int, float)) and value > 0:
            return int(value)
    except Exception:
        return None
    return None


class _BucketLayout(NamedTuple):
    canvas_w: int
    canvas_h: int
    dst_w: int
    dst_h: int
    off_x: int
    off_y: int
    target_frames: int


def _resize_rgb_frame(frame: np.ndarray, width: int, height: int) -> np.ndarray:
    if frame.shape[1] == width and frame.shape[0] == height:
        return np.ascontiguousarray(frame)
    img = Image.fromarray(frame, mode="RGB").resize(
        (width, height), Image.Resampling.BILINEAR
    )
    return np.asarray(img, dtype=np.uint8)


def _layout_on_canvas(
    frames: np.ndarray,
    masks_u8: np.ndarray,
    canvas_w: int,
    canvas_h: int,
    target_frames: int,
) -> Tuple[np.ndarray, np.ndarray, _BucketLayout]:
    """把裁剪帧/mask 等比缩放进固定画布并补齐时间维到 target_frames。"""
    n, src_h, src_w, _ = frames.shape
    scale = min(canvas_w / float(src_w), canvas_h / float(src_h))
    dst_w = max(1, min(canvas_w, int(round(src_w * scale))))
    dst_h = max(1, min(canvas_h, int(round(src_h * scale))))
    off_x = (canvas_w - dst_w) // 2
    off_y = (canvas_h - dst_h) // 2
    pad_l, pad_r = off_x, canvas_w - off_x - dst_w
    pad_t, pad_b = off_y, canvas_h - off_y - dst_h

    resized_frames = np.empty((n, dst_h, dst_w, 3), dtype=np.uint8)
    resized_masks = np.empty((n, dst_h, dst_w), dtype=np.uint8)
    for i in range(n):
        resized_frames[i] = _resize_rgb_frame(frames[i], dst_w, dst_h)
        if dst_w == src_w and dst_h == src_h:
            resized_masks[i] = masks_u8[i]
        else:
            resized_masks[i] = np.asarray(
                Image.fromarray(masks_u8[i], mode="L").resize(
                    (dst_w, dst_h), Image.Resampling.NEAREST
                ),
                dtype=np.uint8,
            )

    frames_canvas = np.pad(
        resized_frames,
        ((0, 0), (pad_t, pad_b), (pad_l, pad_r), (0, 0)),
        mode="edge",
    )
    masks_canvas = np.pad(
        resized_masks,
        ((0, 0), (pad_t, pad_b), (pad_l, pad_r)),
        mode="constant",
        constant_values=0,
    )
    if n < target_frames:
        extra = target_frames - n
        frames_canvas = np.concatenate(
            [frames_canvas, np.repeat(frames_canvas[-1:], extra, axis=0)], axis=0
        )
        masks_canvas = np.concatenate(
            [masks_canvas, np.repeat(masks_canvas[-1:], extra, axis=0)], axis=0
        )
    elif n > target_frames:
        frames_canvas = frames_canvas[:target_frames]
        masks_canvas = masks_canvas[:target_frames]
    layout = _BucketLayout(
        canvas_w=canvas_w,
        canvas_h=canvas_h,
        dst_w=dst_w,
        dst_h=dst_h,
        off_x=off_x,
        off_y=off_y,
        target_frames=target_frames,
    )
    return frames_canvas, masks_canvas, layout


class CropPlan(NamedTuple):
    """推理裁剪区域及回填所需的尺寸信息（与原版内联计算完全一致）。"""

    x1: int
    y1: int
    x2: int
    y2: int
    crop_w: int
    crop_h: int
    subtitle_w: int
    subtitle_h: int
    pad_ph: int
    pad_pw: int
    infer_w: int
    infer_h: int
    area_ratio: float
    full_ratio: float


def _compute_crop_plan(
    masks_window: np.ndarray,
    orig_width: int,
    orig_height: int,
    crop_fixed_expansion_px: int,
    grid_px: int = CROP_GRID_PX,
) -> Optional[CropPlan]:
    """基于窗口内所有有效 mask 的并集 bbox 计算裁剪区域。

    与原版 ``_process_one_segment`` 中的内联逻辑相同：先按固定像素扩展，
    再对齐到 16 的倍数，最后对齐到 ``grid_px``（Wan VAE spatial factor 的
    2 倍）。没有任何 mask 时返回 ``None``。
    """
    masks_for_crop = masks_window[..., 0]
    ys, xs = np.where(masks_for_crop.any(axis=0))
    if len(xs) == 0 or len(ys) == 0:
        return None

    x_min_raw = int(xs.min())
    x_max_raw = int(xs.max()) + 1
    y_min_raw = int(ys.min())
    y_max_raw = int(ys.max()) + 1

    subtitle_w = x_max_raw - x_min_raw
    subtitle_h = y_max_raw - y_min_raw

    subtitle_center_x = (x_min_raw + x_max_raw) // 2
    subtitle_center_y = (y_min_raw + y_max_raw) // 2

    desired_crop_w = max(16, int(subtitle_w + 2 * crop_fixed_expansion_px))
    desired_crop_h = max(16, int(subtitle_h + 2 * crop_fixed_expansion_px))
    desired_crop_w = min(desired_crop_w, orig_width)
    desired_crop_h = min(desired_crop_h, orig_height)

    x1 = subtitle_center_x - desired_crop_w // 2
    x2 = x1 + desired_crop_w
    y1 = subtitle_center_y - desired_crop_h // 2
    y2 = y1 + desired_crop_h

    if x1 < 0:
        x1 = 0
        x2 = desired_crop_w
    if x2 > orig_width:
        x2 = orig_width
        x1 = orig_width - desired_crop_w
        if x1 < 0:
            x1 = 0

    if y1 < 0:
        y1 = 0
        y2 = desired_crop_h
    if y2 > orig_height:
        y2 = orig_height
        y1 = orig_height - desired_crop_h
        if y1 < 0:
            y1 = 0

    def align_to_multiple_16(
        x1_in: int, x2_in: int, limit: int, bb_lo: int, bb_hi: int
    ) -> Tuple[int, int]:
        w = x2_in - x1_in
        if w <= 0:
            return 0, min(limit, 16)
        if w % 16 == 0:
            return x1_in, x2_in
        target_w = ((w + 15) // 16) * 16
        delta = target_w - w
        left_extra = delta // 2
        right_extra = delta - left_extra

        new_x1 = max(0, x1_in - left_extra)
        new_x2 = min(limit, x2_in + right_extra)
        new_w = new_x2 - new_x1

        if new_w % 16 == 0 and new_w >= w:
            return new_x1, new_x2

        min_x1 = max(0, bb_hi - target_w)
        max_x1 = min(bb_lo, limit - target_w)
        if min_x1 <= max_x1:
            new_x1 = min(max(x1_in, min_x1), max_x1)
            new_x2 = new_x1 + target_w
            return new_x1, new_x2

        target_w2 = (w // 16) * 16
        if target_w2 <= 0:
            target_w2 = 16
        min_x1_2 = max(0, bb_hi - target_w2)
        max_x1_2 = min(bb_lo, limit - target_w2)
        if min_x1_2 <= max_x1_2:
            new_x1 = min(max(x1_in, min_x1_2), max_x1_2)
            new_x2 = new_x1 + target_w2
            return new_x1, new_x2

        target_w3 = min(((limit + 15) // 16) * 16, limit)
        if target_w3 <= 0:
            target_w3 = min(16, limit)
        new_x1 = max(0, min(x1_in, limit - target_w3))
        new_x2 = new_x1 + target_w3
        return new_x1, new_x2

    x1, x2 = align_to_multiple_16(x1, x2, orig_width, x_min_raw, x_max_raw)
    y1, y2 = align_to_multiple_16(y1, y2, orig_height, y_min_raw, y_max_raw)

    def _snap_crop_axis(
        a1: int, a2: int, bb_lo: int, bb_hi: int, lim: int
    ) -> Tuple[int, int]:
        """保证 [a1,a2) 仍覆盖字幕 [bb_lo,bb_hi)，且宽度为 grid_px 倍数。"""
        span = a2 - a1
        need = bb_hi - bb_lo
        if span <= 0 or need <= 0:
            return a1, a2
        if span % grid_px == 0 and a1 <= bb_lo and a2 >= bb_hi:
            return a1, a2
        tgt = max(span, need)
        target = ((tgt + grid_px - 1) // grid_px) * grid_px
        target = min(target, (lim // grid_px) * grid_px)
        if target < need or target < grid_px:
            return a1, a2
        a1_lo = max(0, bb_hi - target)
        a1_hi = min(bb_lo, lim - target)
        if a1_lo > a1_hi:
            return a1, a2
        na1 = min(max(a1, a1_lo), a1_hi)
        return na1, na1 + target

    x1, x2 = _snap_crop_axis(x1, x2, x_min_raw, x_max_raw, orig_width)
    y1, y2 = _snap_crop_axis(y1, y2, y_min_raw, y_max_raw, orig_height)

    crop_w = x2 - x1
    crop_h = y2 - y1
    if crop_w <= 0 or crop_h <= 0:
        return None

    full_area = orig_width * orig_height
    crop_area = crop_w * crop_h
    subtitle_area = max(1, subtitle_w * subtitle_h)
    area_ratio = crop_area / subtitle_area
    full_ratio = crop_area / max(1, full_area)
    pad_ph, pad_pw, infer_h, infer_w = pad_hw_to_grid_multiple(
        crop_h, crop_w, grid_px)

    return CropPlan(
        x1=x1, y1=y1, x2=x2, y2=y2, crop_w=crop_w, crop_h=crop_h,
        subtitle_w=subtitle_w, subtitle_h=subtitle_h,
        pad_ph=pad_ph, pad_pw=pad_pw, infer_w=infer_w, infer_h=infer_h,
        area_ratio=area_ratio, full_ratio=full_ratio,
    )


def _process_one_segment(
    client: ServeClient,
    image_paths: List[Path],
    seg_paths: List[Path],
    positions_for_mask: List[Dict],
    all_positions: List[Dict],
    global_start_idx: int,
    orig_width: int,
    orig_height: int,
    output_dir: Path,
    crop_fixed_expansion_px: int,
    lookback_frames: int,
    mask_dilate_iterations: int,
    feather_r: int,
    pipeline_mask_iterations: int,
    scene_idx_start: int = 0,
    scene_idx_end: Optional[int] = None,
    save_debug_inpaint: bool = False,
    debug_dir: Optional[Path] = None,
    text_mask: bool = False,
    text_mask_feather_px: int = 2,
    backfill_expansion_px: int = 0,
    num_inference_steps: int = DEFAULT_NUM_INFERENCE_STEPS,
    seed: int = DEFAULT_SEED,
    request_label: str = "",
    progress: Optional[EraseProgress] = None,
    shape_bucket: bool = DEFAULT_SHAPE_BUCKET,
) -> List[Path]:
    """
    处理单个推理段：仅用 positions_for_mask 生成核心段 mask 与裁剪框。

    模型推理通过 ``client.erase_frames`` 调用 FlashRT serve：只上传裁剪后的
    推理窗口帧和逐帧 mask，取回同样尺寸的擦除结果，再在本进程按原逻辑回填。

    推理窗口只会从当前镜头切片里取帧，再补齐到 VAE 合法的 temporal*n+1：
      - 前/后参考邻帧：若其输入仍是原图（尚未擦除）且带字幕，则按 all_positions
        给 mask，绝不把仍带字幕的帧当作 mask=0 参考送进模型（避免字幕被恢复）；
        若已被擦除（output 已有结果）保持 mask=0
      - 参考帧不超过镜头起终点；镜头内真实帧仍不足时，重复镜头内最后一帧并连同
        其 mask 一起补齐，绝不读取邻镜头文件

    Returns:
        若推理结果帧数不足，返回尚未成功写出的剩余 seg_paths；否则返回空列表。
    """
    seg_len = len(seg_paths)
    if seg_len == 0:
        return []
    phase_started = time.perf_counter()

    def _save_one_rgb(arr_u8: np.ndarray, dst_path: Path) -> None:
        Image.fromarray(arr_u8, mode="RGB").save(dst_path)

    def _copy_paths_to_output(paths: List[Path]) -> None:
        for path in paths:
            dst = output_dir / path.name
            src = _resolve_frame_input_path(path, output_dir)
            if src.resolve() != dst.resolve():
                shutil.copy2(src, dst)

    # ── 步骤 1：核心段 mask（仅当前字幕条目，含 frame-expand 后的范围） ─────
    core_masks_np, core_has_subtitle = build_masks_for_frames(
        positions_for_mask,
        seg_paths,
        orig_width,
        orig_height,
        text_mask=text_mask,
        text_mask_feather_px=text_mask_feather_px,
    )

    if not any(core_has_subtitle):
        _copy_paths_to_output(seg_paths)
        return []

    # ── 步骤 2：在当前镜头切片内构造 4n+1 推理窗口 ─────────────────────────
    temporal = VAE_SCALE_FACTOR_TEMPORAL
    n_all = len(image_paths)
    scene_lo, scene_hi = _resolve_scene_index_bounds(
        n_all, scene_idx_start, scene_idx_end
    )
    core_end_global = global_start_idx + seg_len
    if global_start_idx < scene_lo or core_end_global > scene_hi:
        print(
            "    警告: 核心段未完全落在镜头切片内，已取消镜头外前后补帧，仅送入本段"
        )
        scene_paths = list(seg_paths)
        local_core = 0
    else:
        scene_paths = image_paths[scene_lo:scene_hi]
        local_core = global_start_idx - scene_lo

    window_start, window_end, tensor_pad = _build_infer_window_indices(
        num_frames=len(scene_paths),
        core_start=local_core,
        core_len=seg_len,
        lookback_frames=lookback_frames,
        temporal=temporal,
        window_min=0,
        window_max=len(scene_paths),
    )
    # 硬约束：窗口必须包住核心段，且不能越出当前镜头切片
    window_start = max(0, min(window_start, local_core))
    window_end = min(len(scene_paths), max(window_end, local_core + seg_len))
    have = window_end - window_start
    tensor_pad = max(0, _next_vae_temporal_length(have, temporal) - have)
    window_paths = scene_paths[window_start:window_end]
    before_count = local_core - window_start
    after_count = window_end - (local_core + seg_len)
    target_len = len(window_paths) + tensor_pad

    scene_start_fn = int(scene_paths[0].stem)
    scene_end_fn = int(scene_paths[-1].stem)
    win_start_fn = int(window_paths[0].stem)
    win_end_fn = int(window_paths[-1].stem)
    print(
        f"    推理窗口: 送入帧 [{win_start_fn}, {win_end_fn}]"
        f"（镜头 [{scene_start_fn}, {scene_end_fn}]）"
        f" 前补 {before_count} + 核心 {seg_len} + 后补 {after_count}"
        f"{f' + 重复补 {tensor_pad}' if tensor_pad else ''}"
        f" = {target_len} 帧（VAE {temporal}n+1）"
    )

    # ── 步骤 3：加载窗口帧并拼 mask ─────────────────────────────────────────
    input_paths = [_resolve_frame_input_path(p, output_dir) for p in window_paths]
    frames_window, _ = load_frames(input_paths)  # (W, H, W, 3)

    masks_window = np.zeros(
        (len(window_paths), orig_height, orig_width, 1), dtype=np.float32
    )
    # 核心：当前字幕 mask
    masks_window[before_count : before_count + seg_len] = core_masks_np
    # 参考帧（前补/后补）：仅当其输入仍是原图（尚未被擦除结果覆盖）且确实带字幕时
    # 才给 mask，避免把仍带字幕的帧当作 mask=0 的参考送进模型，导致字幕被恢复。
    for wi in range(len(window_paths)):
        if before_count <= wi < before_count + seg_len:
            continue  # 核心段已处理
        ref_path = window_paths[wi]
        if _resolve_frame_input_path(ref_path, output_dir) == ref_path:
            ref_masks_np, _ = build_masks_for_frames(
                all_positions,
                [ref_path],
                orig_width,
                orig_height,
                text_mask=text_mask,
                text_mask_feather_px=text_mask_feather_px,
            )
            masks_window[wi] = ref_masks_np

    if tensor_pad > 0:
        # 视频过短：尾部重复最后一帧；mask 一并重复，避免带字幕的补帧污染参考
        pad_frames = np.repeat(frames_window[-1:], tensor_pad, axis=0)
        pad_masks = np.repeat(masks_window[-1:], tensor_pad, axis=0)
        frames_window = np.concatenate([frames_window, pad_frames], axis=0)
        masks_window = np.concatenate([masks_window, pad_masks], axis=0)

    core_frames_orig = frames_window[before_count : before_count + seg_len]

    # ── 步骤 4：基于核心（及参考帧）字幕 mask 计算裁剪区域 ────────────────────
    # 裁剪至少覆盖核心 mask；参考帧若有字幕一并纳入，避免参考区域被裁出视野
    plan = _compute_crop_plan(
        masks_window, orig_width, orig_height, crop_fixed_expansion_px
    )
    if plan is None:
        _copy_paths_to_output(seg_paths)
        return []

    x1, y1, x2, y2 = plan.x1, plan.y1, plan.x2, plan.y2
    crop_w, crop_h = plan.crop_w, plan.crop_h
    pad_ph, pad_pw = plan.pad_ph, plan.pad_pw
    infer_w, infer_h = plan.infer_w, plan.infer_h

    if pad_ph > 0 or pad_pw > 0:
        print(
            f"    字幕区域: {plan.subtitle_w}x{plan.subtitle_h}，推理裁剪区域: "
            f"{crop_w}x{crop_h}"
            f"（裁剪面积 / 字幕面积: {plan.area_ratio:.2f}，"
            f"裁剪面积 / 全图面积: {plan.full_ratio:.3f}）"
            f"；下/右填充 {pad_ph}/{pad_pw}px 至推理尺寸 {infer_w}x{infer_h}"
        )
    else:
        print(
            f"    字幕区域: {plan.subtitle_w}x{plan.subtitle_h}，推理裁剪区域: "
            f"{crop_w}x{crop_h}"
            f"（裁剪面积 / 字幕面积: {plan.area_ratio:.2f}，"
            f"裁剪面积 / 全图面积: {plan.full_ratio:.3f}）"
        )

    # ── 步骤 5：裁剪并推理（FlashRT serve） ─────────────────────────────────
    frames_crop = frames_window[:, y1:y2, x1:x2, :]
    masks_crop_np = masks_window[:, y1:y2, x1:x2, :]
    real_window_len = len(window_paths)

    max_pixels = _client_positive_int(client, "max_pixels")
    server_max_frames = _client_positive_int(client, "max_frames")
    canvas: Optional[Tuple[int, int]] = None
    if shape_bucket and max_pixels is not None:
        canvas = _canonical_inference_canvas(
            orig_width, orig_height, max_pixels
        )
        if canvas is not None:
            bucket_frames = _canonical_frame_bucket(
                real_window_len, server_max_frames
            )
            if bucket_frames < real_window_len:
                canvas = None

    layout: Optional[_BucketLayout] = None
    if canvas is not None:
        canvas_w, canvas_h = canvas
        frames_real = frames_crop[:real_window_len]
        masks_real_np = masks_crop_np[:real_window_len]
        if pad_ph > 0 or pad_pw > 0:
            frames_real = pad_frames_bottom_right(frames_real, pad_ph, pad_pw)
            masks_real_np = pad_masks_bottom_right(masks_real_np, pad_ph, pad_pw)
        masks_real_u8 = np.clip(
            np.rint(masks_real_np[..., 0] * 255.0), 0, 255
        ).astype(np.uint8)
        frames_infer, masks_infer_u8, layout = _layout_on_canvas(
            frames_real,
            masks_real_u8,
            canvas_w,
            canvas_h,
            bucket_frames,
        )
        total_len = int(frames_infer.shape[0])
        infer_w, infer_h = canvas_w, canvas_h
        req_label = request_label or (
            f"frames[{win_start_fn},{win_end_fn}] {canvas_w}x{canvas_h}"
        )
    else:
        if pad_ph > 0 or pad_pw > 0:
            frames_infer = pad_frames_bottom_right(frames_crop, pad_ph, pad_pw)
            masks_infer_np = pad_masks_bottom_right(masks_crop_np, pad_ph, pad_pw)
        else:
            frames_infer = frames_crop
            masks_infer_np = masks_crop_np
        # 原 pipeline 先做 ``mask > 0`` 再膨胀，serve 端用 mask_threshold=0 复现；
        # mask 以 0..255 灰度 PNG 上传，文字 alpha 在 0.08 以上，量化不会丢失。
        masks_infer_u8 = np.clip(
            np.rint(masks_infer_np[..., 0] * 255.0), 0, 255
        ).astype(np.uint8)
        total_len = int(frames_infer.shape[0])
        req_label = request_label or (
            f"frames[{win_start_fn},{win_end_fn}] {infer_w}x{infer_h}"
        )

    if progress is not None:
        progress.emit(
            "segment",
            frames=total_len,
            width=infer_w,
            height=infer_h,
            crop_width=crop_w,
            crop_height=crop_h,
        )

    prepare_ms = (time.perf_counter() - phase_started) * 1000.0
    serve_started = time.perf_counter()
    serve_result = client.erase_frames(
        frames_infer,
        masks_infer_u8,
        num_inference_steps=num_inference_steps,
        iterations=pipeline_mask_iterations,
        seed=seed,
        mask_threshold=0,
        label=req_label,
    )
    serve_ms = (time.perf_counter() - serve_started) * 1000.0
    returned = serve_result.frames
    if returned.shape != (total_len, infer_h, infer_w, 3):
        raise ServeError(
            f"serve returned shape {returned.shape}, expected "
            f"{(total_len, infer_h, infer_w, 3)}",
            job_id=serve_result.job_id, code="invalid_server_output",
        )
    print(f"    serve: {serve_result.summary()}")
    serve_timing = getattr(serve_result, "timing", {}) or {}
    _client_trace(
        client,
        "erase.window_timing",
        label=req_label,
        frames=total_len,
        prepare_ms=round(prepare_ms, 1),
        serve_ms=round(serve_ms, 1),
        inference_ms=serve_timing.get("inference_ms"),
        server_e2e_ms=serve_timing.get("e2e_ms"),
        upload_bytes=getattr(serve_result, "upload_bytes", None),
        download_bytes=getattr(serve_result, "download_bytes", None),
    )

    if layout is not None:
        result_real = returned[
            :real_window_len,
            layout.off_y : layout.off_y + layout.dst_h,
            layout.off_x : layout.off_x + layout.dst_w,
            :,
        ]
        if (layout.dst_w, layout.dst_h) != (crop_w, crop_h):
            inpainted_result_u8 = np.empty(
                (real_window_len, crop_h, crop_w, 3), dtype=np.uint8
            )
            for wi in range(real_window_len):
                inpainted_result_u8[wi] = _resize_rgb_frame(
                    result_real[wi], crop_w, crop_h
                )
        else:
            inpainted_result_u8 = result_real
    else:
        inpainted_result_u8 = returned

    # ── 步骤 6：回填核心段；后补若有 mask 一并写出 ───────────────────────────
    proc_len = inpainted_result_u8.shape[0]

    if save_debug_inpaint and debug_dir is not None:
        debug_dir.mkdir(parents=True, exist_ok=True)
        saved_inpaint = 0
        for wi in range(min(proc_len, len(window_paths))):
            if float(masks_window[wi].max()) <= 0:
                continue
            stem = int(window_paths[wi].stem)
            dbg_arr = inpainted_result_u8[wi, :crop_h, :crop_w, :]
            Image.fromarray(dbg_arr, mode="RGB").save(
                debug_dir / f"{stem}_inpaint.png"
            )
            mask_crop_u8 = (masks_crop_np[wi, :, :, 0] * 255.0).astype(np.uint8)
            Image.fromarray(mask_crop_u8, mode="L").save(
                debug_dir / f"{stem}_mask.png"
            )
            orig_crop = frames_window[wi][y1:y2, x1:x2, :]
            Image.fromarray(orig_crop, mode="RGB").save(
                debug_dir / f"{stem}_orig.png"
            )
            if text_mask:
                alpha_crop = build_alpha_from_mask(
                    masks_crop_np[wi, :, :, 0],
                    mask_dilate_iterations,
                    feather_r,
                )
            else:
                ramp_px = (
                    backfill_expansion_px
                    if backfill_expansion_px > 0
                    else crop_fixed_expansion_px
                )
                alpha_crop = build_blend_alpha(
                    masks_crop_np[wi, :, :, 0],
                    mask_dilate_iterations,
                    feather_r,
                    ramp_px,
                )
            alpha_u8 = (alpha_crop[..., 0] * 255.0).astype(np.uint8)
            Image.fromarray(alpha_u8, mode="L").save(
                debug_dir / f"{stem}_alpha.png"
            )
            saved_inpaint += 1
        print(
            f"    [debug] 已保存 {saved_inpaint} 帧调试文件至 {debug_dir}："
            f"*_orig.png 原图裁剪、*_inpaint.png 模型原始输出、"
            f"*_mask.png 喂给模型的 mask、*_alpha.png 回填所用 alpha"
        )

    save_workers = max(1, min(8, (os.cpu_count() or 4)))
    max_inflight = save_workers * 2
    pending = set()
    fallback_start_local = None

    # 需要写出的窗口内下标：核心全部 + 后补中有字幕的帧
    save_indices: List[int] = list(range(before_count, before_count + seg_len))
    for wi in range(before_count + seg_len, real_window_len):
        if float(masks_window[wi].max()) > 0:
            save_indices.append(wi)

    # 相邻帧常共享完全相同 mask（同一条静态字幕），复用已算好的 alpha，
    # 避免每帧对整块 crop 重复做膨胀/羽化（输出完全一致）。
    cached_alpha_mask: Optional[np.ndarray] = None
    cached_alpha: Optional[np.ndarray] = None
    save_started = time.perf_counter()

    with ThreadPoolExecutor(max_workers=save_workers) as ex:
        for wi in save_indices:
            if wi >= proc_len:
                # 映射回核心段局部下标，触发 fallback
                if before_count <= wi < before_count + seg_len:
                    fallback_start_local = wi - before_count
                    break
                continue

            src_path = window_paths[wi]
            dst_path = output_dir / src_path.name
            is_core = before_count <= wi < before_count + seg_len
            local_core = wi - before_count if is_core else -1

            if is_core and not core_has_subtitle[local_core]:
                arr_u8 = core_frames_orig[local_core]
            elif float(masks_window[wi].max()) <= 0:
                # 无 mask：保留输入（已修复/原图）
                arr_u8 = frames_window[wi]
            else:
                inpainted_crop_u8 = inpainted_result_u8[wi, :crop_h, :crop_w, :]
                arr_u8 = frames_window[wi].copy()
                mask_crop = masks_crop_np[wi, :, :, 0]
                if (
                    cached_alpha is not None
                    and cached_alpha_mask is not None
                    and np.array_equal(mask_crop, cached_alpha_mask)
                ):
                    alpha = cached_alpha
                else:
                    if text_mask:
                        alpha = build_alpha_from_mask(
                            mask_crop, mask_dilate_iterations, feather_r
                        )
                    else:
                        ramp_px = (
                            backfill_expansion_px
                            if backfill_expansion_px > 0
                            else crop_fixed_expansion_px
                        )
                        alpha = build_blend_alpha(
                            mask_crop, mask_dilate_iterations, feather_r, ramp_px
                        )
                    cached_alpha_mask = mask_crop
                    cached_alpha = alpha
                region_orig = arr_u8[y1:y2, x1:x2, :]
                arr_u8[y1:y2, x1:x2, :] = blend_inpainted_crop(
                    region_orig, inpainted_crop_u8, alpha
                )

            pending.add(ex.submit(_save_one_rgb, arr_u8, dst_path))
            if len(pending) >= max_inflight:
                done, pending = wait(pending, return_when=FIRST_COMPLETED)

        for fut in pending:
            fut.result()
    _client_trace(
        client,
        "erase.save_timing",
        label=req_label,
        frames=seg_len,
        save_ms=round((time.perf_counter() - save_started) * 1000.0, 1),
        fallback=fallback_start_local is not None,
    )

    if fallback_start_local is None:
        return []
    return seg_paths[fallback_start_local:]


def process_and_save_by_segments(
    client: ServeClient,
    image_paths: List[Path],
    positions: List[Dict],
    orig_width: int,
    orig_height: int,
    output_dir: Path,
    segment_frames: int = DEFAULT_SEGMENT_FRAMES,
    crop_fixed_expansion_px: int = 25,
    lookback_frames: int = 8,
    mask_dilate_iterations: int = 1,
    blend_feather_radius: int = 0,
    pipeline_mask_iterations: int = 1,
    frame_expand_frames: int = 0,
    scenes: Optional[Sequence[Dict]] = None,
    max_merge_area_ratio: float = 0.0,
    gap_merge_frames: int = DEFAULT_GAP_MERGE_FRAMES,
    save_debug_inpaint: bool = False,
    text_mask: bool = False,
    text_mask_feather_px: int = 2,
    backfill_expansion_px: int = 0,
    num_inference_steps: int = DEFAULT_NUM_INFERENCE_STEPS,
    seed: int = DEFAULT_SEED,
    progress: Optional[EraseProgress] = None,
    shape_bucket: bool = DEFAULT_SHAPE_BUCKET,
    checkpoint_root: Optional[Path] = None,
    checkpoint_key: str = "",
) -> None:
    """
    按镜头切分，每个镜头内出现的所有字幕合并为一次擦除（局部裁剪 + 16 倍数对齐）。
    不同帧各自使用自己的 mask；若合并裁剪区域过大，退回按字幕逐条擦除。

    关键逻辑：
    1. 先用镜头检测结果把视频分成互不重叠的镜头；每一段推理只使用同一镜头内的帧；
    2. 以镜头为处理单位：镜头内所有字幕条目默认合并为一个推理任务，每帧按其所在的
       字幕条目生成 mask；覆盖帧在镜头内按连续段切块，块内超过 segment_frames 再分块；
    3. 仅在显式设置 max_merge_area_ratio>0 时，若合并后各字幕的 bbox 并集面积 /
       各条面积之和超过该值才退回按字幕逐条擦除；默认 0（始终合并），避免把
       一条视频拆成大量不同形状的小请求导致反复重捕获 CUDA Graph；
    4. frame_expand_frames>0 时，每条字幕的帧范围前后扩展，bbox/mask 形状不变，
       扩展后仍按镜头切开，避免参考帧把字幕补回来，也不会把邻镜头帧送进同一段推理；
    5. 推理窗口自动补齐到 VAE 合法的 4n+1：前补已修复邻帧（mask=0），
       后补邻帧（有字幕则用对应 mask）；前后补帧都只从当前镜头切片取，
       镜头内不够时才重复镜头内最后一帧，不会把邻镜头文件送进模型；
    6. 裁剪区域基于窗口内所有有效 mask 的并集 bbox，固定扩展后对齐 16 倍数；
    7. 回填时按裁剪区域整体混合：mask 区域 alpha=1 完全显示修复结果，
       mask 外围的扩展区域按 crop_fixed_expansion_px 宽度平滑过渡到原图
       （边缘先显示原图、逐渐过渡到擦除后图像）；
    8. shape_bucket=True 时把窗口裁剪等比放入固定推理画布，并补齐到统一 4n+1
       帧桶（默认取网关 max_frames 内最大合法长度），使整条视频共享同一
       推理形状以复用网关 CUDA Graph；补出的画布/时间区域 mask=0，结果只回填
       真实核心帧。
    """
    output_dir.mkdir(parents=True, exist_ok=True)
    num_frames = len(image_paths)
    if num_frames == 0:
        return

    print(f"  原始分辨率: {orig_width}x{orig_height}")
    print(
        f"  擦除后端: FlashRT serve {client.config.base_url}"
        f"（steps={num_inference_steps}，mask 膨胀 {pipeline_mask_iterations} 次，"
        f"seed={seed}）"
    )
    feather_r = compute_feather_radius(orig_width, orig_height, blend_feather_radius)
    server_max_frames = 0
    try:
        candidate = getattr(client, "max_frames", None)
        if isinstance(candidate, (int, float)) and candidate > 0:
            server_max_frames = int(candidate)
    except Exception:
        server_max_frames = 0
    max_core_frames = (
        max(1, server_max_frames - max(0, int(lookback_frames)) - 3)
        if server_max_frames > 0
        else 0
    )
    effective_segment_frames = segment_frames
    if max_core_frames > 0 and (
        effective_segment_frames <= 0 or effective_segment_frames > max_core_frames
    ):
        effective_segment_frames = max_core_frames
    scene_ranges = _normalize_scene_ranges(
        scenes, [int(p.stem) for p in image_paths]
    )
    print(f"  镜头切分: 共 {len(scene_ranges)} 个镜头")
    for i, (s, e) in enumerate(scene_ranges, start=1):
        print(f"    镜头 {i}: 帧 [{s}, {e}]（{e - s + 1} 帧）")
    print(
        "  处理策略: 按镜头为单位，镜内出现的所有字幕默认合并一次擦除（各帧用自己的 mask）；"
        f"同一镜头内连续覆盖帧超过 {effective_segment_frames if effective_segment_frames > 0 else '无限'} 帧时再分块"
    )
    if gap_merge_frames > 0:
        print(
            f"  分段合并: 同镜头内相邻覆盖块间隙 <= {gap_merge_frames} 帧"
            f"且合并跨度 <= {max_core_frames if max_core_frames > 0 else (effective_segment_frames if effective_segment_frames > 0 else '无限')} 帧时合并为同一推理段；"
            "间隙帧无 mask、回填保留原帧"
        )
    if max_merge_area_ratio > 0:
        print(
            f"  合并回退: 若镜内字幕 bbox 并集面积/各条面积之和 > {max_merge_area_ratio}"
            "（裁剪区域过大），该镜头退回按字幕逐条擦除"
        )
    else:
        print(
            "  合并策略: 同镜头内所有字幕/水印合并为同一推理单元（不再按面积比拆成逐条），"
            "裁剪过大时由 max_pixels 等比缩放到统一推理画布"
        )
    if shape_bucket:
        print(
            "  形状桶: 每个推理窗口规整到统一 VAE 帧数桶与固定推理画布，"
            "复用网关 CUDA Graph（避免逐段重捕获）"
        )
    if frame_expand_frames > 0:
        print(
            f"  帧范围扩展: 每条字幕前后各 {frame_expand_frames} 帧（mask/bbox 不变）"
        )
    print(
        "  裁剪区域: 在当前字幕 bbox 基础上向外固定扩展 "
        f"{crop_fixed_expansion_px}px/每侧；前向参考/窗口补齐 lookback={lookback_frames}"
        "（不跨镜头）"
    )
    print(
        f"  回填混合: 裁剪区域整体回填，mask 区域 alpha=1，扩展区域按 "
        f"{crop_fixed_expansion_px}px 平滑过渡到原图；mask 膨胀 {mask_dilate_iterations} 次，"
        f"羽化半径 {feather_r}px（pipeline mask 膨胀 {pipeline_mask_iterations} 次）"
    )
    if text_mask:
        print(
            f"  精确 mask: 启用时间维背景估计提取文字像素级 mask"
            f"（膨胀 {TEXT_MASK_DILATE_ITERS} 次，羽化 {text_mask_feather_px}px）；"
            "回填按精确 mask（mask=1，mask 外保持原图），不做向外距离扩展"
        )

    work_units, covered_frame_nums, num_subtitle_items = _iter_subtitle_work_units(
        positions,
        image_paths,
        effective_segment_frames,
        frame_expand_frames=frame_expand_frames,
        scenes=scenes,
        max_merge_area_ratio=max_merge_area_ratio,
        gap_merge_frames=max(0, int(gap_merge_frames)),
        max_core_frames=max_core_frames
        or (effective_segment_frames if effective_segment_frames > 0 else 0),
    )
    if progress is not None:
        progress.emit(
            "plan",
            frames=num_frames,
            subtitle_items=num_subtitle_items,
            units=len(work_units),
        )

    # 无字幕帧先复制到输出
    copied = 0
    for path in image_paths:
        if int(path.stem) not in covered_frame_nums:
            shutil.copy2(path, output_dir / path.name)
            copied += 1
    if copied:
        print(f"  已复制无字幕帧 {copied} 张")

    if not work_units:
        print("  没有可处理的字幕条目")
        return

    print(
        f"  共 {num_subtitle_items} 条字幕，拆成 {len(work_units)} 个推理段"
        "（同镜头内多条字幕合并一次擦除）"
    )
    cache_enabled = checkpoint_root is not None and bool(checkpoint_key)
    # 每个 key 独立子目录，避免不同参数/源指纹互相覆盖，也让 Runner 按指纹目录清理。
    cache_root: Optional[Path] = None
    if cache_enabled and checkpoint_root is not None:
        cache_root = checkpoint_root / checkpoint_key
        try:
            cache_root.mkdir(parents=True, exist_ok=True)
        except OSError:
            cache_root = None
    reused_units = 0

    for unit_idx, (
        item_list,
        seg_paths,
        global_start_idx,
        scene_ordinal,
        scene_idx_start,
        scene_idx_end,
    ) in enumerate(work_units, start=1):
        start_fn = int(seg_paths[0].stem)
        end_fn = int(seg_paths[-1].stem)
        scene_start_fn = int(image_paths[scene_idx_start].stem)
        scene_end_fn = int(image_paths[scene_idx_end - 1].stem) if scene_idx_end > scene_idx_start else scene_start_fn
        text_previews = [str(item.get("text", ""))[:40] for item in item_list]
        text_str = ", ".join(repr(t) for t in text_previews)
        print(
            f"  [{unit_idx}/{len(work_units)}] 镜头 {scene_ordinal} 内字幕 {len(item_list)} 条"
            f"（text={text_str}）镜头 [{scene_start_fn}, {scene_end_fn}]"
            f" 擦除帧 [{start_fn}, {end_fn}]（{len(seg_paths)} 帧）..."
        )

        if progress is not None:
            progress.emit(
                "unit_start",
                index=unit_idx,
                total=len(work_units),
                frames=len(seg_paths),
            )

        unit_frame_names = [path.name for path in seg_paths]
        if cache_root is not None and _restore_cached_unit(
            cache_root,
            checkpoint_key,
            unit_idx,
            unit_frame_names,
            output_dir,
        ):
            reused_units += 1
            print(f"    [cache] 复用已完成窗口 {unit_idx}（{len(unit_frame_names)} 帧）")
            _client_trace(
                client,
                "erase.cache_hit",
                unit=unit_idx,
                total=len(work_units),
                frames=len(unit_frame_names),
            )
            if progress is not None:
                progress.emit("unit_done", index=unit_idx, total=len(work_units))
            continue

        remaining = seg_paths
        cursor_global = global_start_idx
        debug_dir = output_dir / "_debug_model_output" if save_debug_inpaint else None
        unit_fallback = False
        while remaining:
            unfinished = _process_one_segment(
                client=client,
                image_paths=image_paths,
                seg_paths=remaining,
                positions_for_mask=item_list,
                all_positions=positions,
                global_start_idx=cursor_global,
                orig_width=orig_width,
                orig_height=orig_height,
                output_dir=output_dir,
                crop_fixed_expansion_px=crop_fixed_expansion_px,
                lookback_frames=lookback_frames,
                mask_dilate_iterations=mask_dilate_iterations,
                feather_r=feather_r,
                pipeline_mask_iterations=pipeline_mask_iterations,
                scene_idx_start=scene_idx_start,
                scene_idx_end=scene_idx_end,
                save_debug_inpaint=save_debug_inpaint,
                debug_dir=debug_dir,
                text_mask=text_mask,
                text_mask_feather_px=text_mask_feather_px,
                backfill_expansion_px=backfill_expansion_px,
                num_inference_steps=num_inference_steps,
                seed=seed,
                request_label=(
                    f"unit {unit_idx}/{len(work_units)} "
                    f"scene {scene_ordinal}"
                ),
                progress=progress,
                shape_bucket=shape_bucket,
            )
            if not unfinished:
                break
            if len(unfinished) >= len(remaining):
                print("  警告: 推理结果帧数不足且未能前进，跳过本段剩余帧并直接复制。")
                unit_fallback = True
                for path in unfinished:
                    dst = output_dir / path.name
                    src = _resolve_frame_input_path(path, output_dir)
                    if src.resolve() != dst.resolve():
                        shutil.copy2(src, dst)
                break
            remaining = unfinished
            remain_fn = int(remaining[0].stem)
            cursor_global = next(
                i for i, p in enumerate(image_paths) if int(p.stem) == remain_fn
            )
            print(f"    推理输出不足，从帧 {remain_fn} 起重试剩余 {len(remaining)} 帧")
        if cache_root is not None and not unit_fallback:
            stored = _store_cached_unit(
                cache_root,
                checkpoint_key,
                unit_idx,
                unit_frame_names,
                output_dir,
            )
            if stored:
                _client_trace(
                    client,
                    "erase.cache_store",
                    unit=unit_idx,
                    total=len(work_units),
                    frames=len(unit_frame_names),
                )
        if progress is not None:
            progress.emit("unit_done", index=unit_idx, total=len(work_units))

    if cache_root is not None and reused_units:
        print(f"  [cache] 本次复用 {reused_units}/{len(work_units)} 个已完成窗口")
    summary = getattr(client, "summary", None)
    if callable(summary):
        print(f"  serve 汇总: {summary()}")


def _arg_boolean(value: str) -> bool:
    """解析命令行布尔值：'false'/'0'/'no'/'off'/'none' -> False，其余 True。"""
    if isinstance(value, bool):
        return value
    return str(value).strip().lower() not in {"0", "false", "no", "off", "none"}


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description=(
            "使用 MiniMax-Remover（FlashRT serve）对视频帧进行字幕擦除；"
            "帧/positions/裁剪/回填/输出与原 diffusers 版一致"
        )
    )
    parser.add_argument(
        "--frames-dir",
        type=str,
        required=True,
        help="输入视频帧文件夹路径（文件名为 1.png, 2.png ... 或 jpg）",
    )
    parser.add_argument(
        "--positions-file",
        type=str,
        required=True,
        help="字幕位置信息 JSON 文件（参考 positions_example.json）",
    )
    parser.add_argument(
        "--output-dir",
        type=str,
        required=True,
        help="输出帧文件夹路径",
    )
    parser.add_argument(
        "--checkpoint-root",
        type=str,
        default="",
        help="窗口级断点续跑缓存根目录（由 Runner 传入；缺省关闭缓存）",
    )
    parser.add_argument(
        "--source-fingerprint",
        type=str,
        default="",
        help="Runner 计算的源指纹（64 位小写十六进制）；与参数共同派生缓存 key",
    )
    parser.add_argument(
        "--segment-frames",
        type=int,
        default=DEFAULT_SEGMENT_FRAMES,
        help=(
            "同一镜头内单个推理窗口的最大核心帧数。未超过则整段一次擦除；超过则再按该值分块。"
            "跨镜头的字幕会先按镜头切开。默认 114（配合网关 max_frames=121）；"
            "<=0 表示同一镜头内不再分块。"
        ),
    )
    parser.add_argument(
        "--crop-fixed-expansion-px",
        type=int,
        default=50,
        help=(
            "推理裁剪区域宽高相对于当前字幕 bbox 向外固定扩展的像素数（每侧）。"
            "最终裁剪宽高 = 字幕宽高 + 2 * 扩展像素，再对齐到 16 的倍数。默认 50。"
        ),
    )
    parser.add_argument(
        "--crop-area-multiplier",
        type=float,
        default=2.0,
        help=(
            "（兼容参数，已不再生效）历史上曾用于：字幕宽高 * 倍数。"
            "当前逻辑改为固定扩展像素（使用 --crop-fixed-expansion-px）。默认 2.0。"
        ),
    )
    parser.add_argument(
        "--lookback-frames",
        type=int,
        default=4,
        help=(
            "每段推理时优先向前纳入的已修复参考帧数（mask=0）。"
            "同时会与后向邻帧一起把窗口补齐到 VAE 合法的 4n+1；"
            "前向/后向补帧都不会跨出当前镜头。默认 4；0 表示不优先前向。"
        ),
    )
    parser.add_argument(
        "--frame-expand-frames",
        type=int,
        default=4,
        help=(
            "每条字幕的 start_frame/end_frame 向前后各扩展的帧数，bbox/mask 形状不变。"
            "用于覆盖 OCR 漏检帧，避免未擦除参考帧把字幕补回。默认 4。"
        ),
    )
    parser.add_argument(
        "--max-merge-area-ratio",
        type=float,
        default=0.0,
        help=(
            "同一镜头内多条字幕/水印默认合并为同一推理单元；当合并后 bbox 并集面积 / "
            "各条面积之和 超过该值（即裁剪区域过大），该镜头退回按字幕逐条擦除。"
            "默认 0（不逐条回退，统一按 max_pixels 缩放到固定推理画布）；>0 才启用回退。"
        ),
    )
    parser.add_argument(
        "--shape-bucket",
        type=_arg_boolean,
        default=DEFAULT_SHAPE_BUCKET,
        metavar="BOOL",
        help=(
            "把每个推理窗口的帧数与裁剪画布规整到同一固定形状，复用网关 CUDA Graph。"
            "默认开启；传 --shape-bucket false 可回到旧行为（每个窗口按实际帧数/尺寸）。"
        ),
    )
    parser.add_argument(
        "--pipeline-mask-iterations",
        type=int,
        default=1,
        help=(
            "发给 FlashRT serve 的字幕 mask 膨胀次数（iterations，原版同名参数）。"
            "默认 1。"
        ),
    )
    parser.add_argument(
        "--mask-dilate-iterations",
        type=int,
        default=1,
        help=(
            "回填合成前对字幕 mask 的膨胀次数，应与 --pipeline-mask-iterations 一致。"
            "默认 1。"
        ),
    )
    parser.add_argument(
        "--blend-feather-radius",
        type=int,
        default=0,
        help=(
            "回填 alpha 的高斯羽化半径（像素）。0 表示按分辨率自动估算"
            "（480p 短边约 3px）。默认 0。"
        ),
    )
    parser.add_argument(
        "--scene-threshold",
        type=float,
        default=27.0,
        help=(
            "PySceneDetect ContentDetector 镜头切分阈值，越小越容易切镜头。"
            "默认 27.0。"
        ),
    )
    parser.add_argument(
        "--min-scene-len",
        type=int,
        default=15,
        help="镜头检测时相邻切点之间的最小帧数，用于抑制误切。默认 15。",
    )
    parser.add_argument(
        "--scene-cache-path",
        type=str,
        default="",
        help=(
            "镜头检测结果缓存 JSON 路径。若文件已存在，则直接读取其中的镜头列表"
            "（[{\"start_frame\": 1, \"end_frame\": 86}, ...]），不再执行检测；"
            "若文件不存在，则执行镜头检测并把结果写入该路径，供后续复用。"
            "默认空（每次检测）。"
        ),
    )
    parser.add_argument(
        "--save-debug-inpaint",
        action="store_true",
        help=(
            "调试用：把每个带 mask 的推理帧在回填/混合前、模型直接输出的裁剪区图像"
            "保存到 <output-dir>/_debug_model_output/，便于检查模型推理结果是否正常。"
            "默认关闭。"
        ),
    )
    parser.add_argument(
        "--text-mask",
        type=_arg_boolean,
        default=True,
        metavar="BOOL",
        help=(
            "用「时间维背景估计」提取精确到文字像素级的 mask（膨胀 + 羽化），"
            "替换默认的矩形 bbox 填充，从而消除 mask 边界产生的水平横线。默认开启；"
            "传 --text-mask false 可关闭（使用矩形 bbox 填充）。"
        ),
    )
    parser.add_argument(
        "--text-mask-feather-px",
        type=int,
        default=2,
        help=(
            "精确文字 mask 的高斯羽化半径（像素）。仅 --text-mask 生效。"
            "默认 2。"
        ),
    )
    parser.add_argument(
        "--backfill-expansion-px",
        type=int,
        default=0,
        help=(
            "回填时 alpha 从 mask 边界向外平滑过渡到原图的宽度（像素）。"
            "它与 --crop-fixed-expansion-px（给模型的裁剪上下文）分开；"
            "若模型输出横纹明显，调小到 6~10 可避免把模型输出横纹拖入字幕上下沿。"
            "0 表示沿用 --crop-fixed-expansion-px。默认 0。"
        ),
    )
    parser.add_argument(
        "--num-inference-steps",
        type=int,
        default=DEFAULT_NUM_INFERENCE_STEPS,
        help=f"去噪步数（原版固定 12）。默认 {DEFAULT_NUM_INFERENCE_STEPS}。",
    )
    parser.add_argument(
        "--seed",
        type=int,
        default=DEFAULT_SEED,
        help=f"随机种子（原版固定 {DEFAULT_SEED}）。默认 {DEFAULT_SEED}。",
    )

    server = parser.add_argument_group(
        "FlashRT serve / flashserver 网关连接",
        "模型推理在 flashcli serve 或本地 flashserver 网关执行；以下参数只影响 HTTP 连接。",
    )
    server.add_argument(
        "--server-url",
        type=str,
        default=os.environ.get(
            "FLASHCLI_SERVE_URL",
            os.environ.get("FLASHCLI_OPENAI_BASE_URL", ""),
        ),
        help=(
            "flashcli serve 或 flashserver 网关地址，如 http://127.0.0.1:8790"
            "（也可设 FLASHCLI_SERVE_URL / FLASHCLI_OPENAI_BASE_URL）。"
            "可带 /v1 后缀。没有字幕的输入不需要该参数。"
        ),
    )
    server.add_argument(
        "--model",
        type=str,
        default=os.environ.get(
            "FLASHCLI_ERASE_MODEL",
            os.environ.get("MINIMAX_REMOVER_MODEL", ""),
        ),
        help=(
            "网关模型选择器（?model=），如 zibojia/minimax-remover；直连 "
            "flashcli serve 时留空。"
        ),
    )
    server.add_argument(
        "--api-key",
        type=str,
        default=os.environ.get(
            "FLASHCLI_API_KEY",
            os.environ.get("MINIMAX_REMOVER_API_KEY", ""),
        ),
        help=(
            "serve 的 --api-key（也可设 FLASHCLI_API_KEY / "
            "MINIMAX_REMOVER_API_KEY）；未启用鉴权时留空。"
        ),
    )
    server.add_argument(
        "--request-timeout",
        type=float,
        default=300.0,
        help="单次 HTTP 上传/下载的超时秒数。默认 300。",
    )
    server.add_argument(
        "--job-timeout",
        type=float,
        default=3600.0,
        help="等待单个推理任务完成的超时秒数。默认 3600。",
    )
    server.add_argument(
        "--poll-interval",
        type=float,
        default=0.5,
        help="异步任务轮询间隔秒数。默认 0.5。",
    )
    server.add_argument(
        "--retries",
        type=int,
        default=2,
        help="GET/DELETE 以及 429/502/503/504 的重试次数。默认 2。",
    )
    server.add_argument(
        "--insecure",
        action="store_true",
        help="https 时跳过 TLS 证书校验（自签证书场景）。",
    )
    server.add_argument(
        "--keep-remote-jobs",
        action="store_true",
        help=(
            "成功后不 DELETE 服务端任务，保留在 serve 的 output-root 下便于排查。"
            "默认下载完即删除。"
        ),
    )
    return parser.parse_args()


def main() -> None:
    args = parse_args()
    progress = EraseProgress.from_env()

    frames_dir = Path(args.frames_dir)
    positions_path = Path(args.positions_file)
    output_dir = Path(args.output_dir)

    if not frames_dir.is_dir():
        raise ValueError(f"帧目录不存在: {frames_dir}")
    if not positions_path.is_file():
        raise ValueError(f"positions 文件不存在: {positions_path}")

    image_paths = collect_frame_files(frames_dir)

    # 只读取第一帧获取尺寸信息，避免一次性加载全部帧
    first_img = Image.open(image_paths[0]).convert("RGB")
    orig_width, orig_height = first_img.size
    first_img.close()

    positions = load_positions(positions_path)
    all_frame_nums = [int(p.stem) for p in image_paths]

    if not has_any_subtitle_in_frames(positions, all_frame_nums):
        print(
            "  未检测到任何字幕区域，直接复制所有原始帧到输出目录（保持原始分辨率）。"
        )
        output_dir.mkdir(parents=True, exist_ok=True)
        for src_path in image_paths:
            # 全局无字幕时，直接复制原图，完全不改变分辨率/内容
            shutil.copy2(src_path, output_dir / src_path.name)
        return

    scenes = None
    if args.scene_cache_path:
        cache_path = Path(args.scene_cache_path)
        if cache_path.is_file():
            with cache_path.open("r", encoding="utf-8") as f:
                cached_scenes = json.load(f)
            if isinstance(cached_scenes, list) and cached_scenes:
                scenes = cached_scenes
                print(f"  读取镜头检测缓存: {cache_path}（{len(scenes)} 个镜头）")
            else:
                print(f"  警告: 镜头缓存格式错误（应为非空数组），将重新检测: {cache_path}")
        else:
            print(f"  镜头缓存不存在，将执行检测并写入: {cache_path}")

    if scenes is None:
        print("  开始镜头检测（scenedetect ContentDetector）...")
        try:
            scenes = detect_scenes(
                image_paths,
                threshold=float(args.scene_threshold),
                min_scene_len=int(args.min_scene_len),
                show_progress=True,
            )
        except ImportError:
            raise
        except Exception as exc:
            print(f"  警告: 镜头检测失败（{exc}），将整段视频视为一个镜头")
            scenes = [
                {
                    "start_frame": all_frame_nums[0],
                    "end_frame": all_frame_nums[-1],
                }
            ]
        print(f"  镜头检测完成，共 {len(scenes)} 个镜头")

        if args.scene_cache_path:
            cache_path = Path(args.scene_cache_path)
            cache_path.parent.mkdir(parents=True, exist_ok=True)
            with cache_path.open("w", encoding="utf-8") as f:
                json.dump(scenes, f, ensure_ascii=False, indent=2)
            print(f"  已写入镜头检测缓存: {cache_path}")

    checkpoint_root: Optional[Path] = None
    checkpoint_key = ""
    if args.checkpoint_root:
        if not args.source_fingerprint:
            raise SystemExit("错误: --checkpoint-root 需要同时提供 --source-fingerprint")
        scenes_digest = hashlib.sha256(
            json.dumps(scenes, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode("utf-8")
        ).hexdigest()
        try:
            checkpoint_key = build_window_cache_key(
                args.source_fingerprint,
                {
                    "segment_frames": int(args.segment_frames),
                    "crop_fixed_expansion_px": int(args.crop_fixed_expansion_px),
                    "lookback_frames": int(args.lookback_frames),
                    "mask_dilate_iterations": int(args.mask_dilate_iterations),
                    "blend_feather_radius": int(args.blend_feather_radius),
                    "pipeline_mask_iterations": int(args.pipeline_mask_iterations),
                    "frame_expand_frames": int(args.frame_expand_frames),
                    "max_merge_area_ratio": float(args.max_merge_area_ratio),
                    "gap_merge_frames": DEFAULT_GAP_MERGE_FRAMES,
                    "text_mask": bool(args.text_mask),
                    "text_mask_feather_px": int(args.text_mask_feather_px),
                    "backfill_expansion_px": int(args.backfill_expansion_px),
                    "num_inference_steps": int(args.num_inference_steps),
                    "seed": int(args.seed),
                    "shape_bucket": bool(args.shape_bucket),
                    "scene_threshold": float(args.scene_threshold),
                    "min_scene_len": int(args.min_scene_len),
                    "scenes_sha256": scenes_digest,
                },
            )
        except ValueError as exc:
            raise SystemExit(f"错误: {exc}") from exc
        checkpoint_root = Path(args.checkpoint_root)
        try:
            checkpoint_root.mkdir(parents=True, exist_ok=True)
        except OSError as exc:
            print(f"  警告: 无法创建窗口缓存目录，本次关闭断点续跑: {exc}")
            checkpoint_root = None
            checkpoint_key = ""
        else:
            print(f"  窗口缓存: 已启用（key={checkpoint_key[:12]}…）")

    if not args.server_url:
        raise SystemExit(
            "错误: 输入包含需要擦除的字幕，但未提供 --server-url。\n"
            "  请先启动 FlashRT serve（flashcli serve ...），再传入 "
            "--server-url http://<host>:<port>，或设置 FLASHCLI_SERVE_URL。"
        )
    if args.num_inference_steps < 1:
        raise SystemExit("错误: --num-inference-steps 必须 >= 1")
    # 原版允许 --segment-frames <=0 表示同一镜头内不分块；serve 端有
    # max_frames 上限，客户端会在提交前给出明确错误。

    try:
        config = ServeConfig(
            base_url=args.server_url,
            api_key=args.api_key,
            model=args.model,
            request_timeout=args.request_timeout,
            job_timeout=args.job_timeout,
            poll_interval=args.poll_interval,
            retries=args.retries,
            verify_tls=not args.insecure,
            keep_jobs=args.keep_remote_jobs,
            log=lambda message: print(message, flush=True),
            progress=progress.record,
        )
    except ServeError as exc:
        raise SystemExit(f"错误: 无效的 --server-url: {exc}") from exc
    client = ServeClient(config)
    try:
        health = client.health()
        info = client.info()
    except ServeError as exc:
        progress.emit("error", code=exc.code or "gateway_unreachable")
        if exc.status_code == 401:
            raise SystemExit(
                f"错误: FlashRT serve 鉴权失败 (401): {exc}\n"
                "  请确认 --api-key 与 serve 启动时的 --api-key 一致；"
                "服务端未启用鉴权时不要传 --api-key。"
            ) from exc
        raise SystemExit(
            f"错误: 无法连接 FlashRT serve ({args.server_url}): {exc}\n"
            "  请确认 flashcli serve 已启动、端口可达、--api-key 正确。"
        ) from exc

    runtime = health.get("runtime") or info.get("runtime") or {}
    limits = info.get("limits") or {}
    print(
        f"  服务端: {client.config.base_url} "
        f"model={health.get('model') or info.get('model') or '?'} "
        f"route={runtime.get('route') or '?'} "
        f"gpu={runtime.get('gpu') or '?'}"
    )
    if limits:
        print(
            f"  服务端限制: max_frames={limits.get('max_frames')} "
            f"max_pixels={limits.get('max_pixels')} "
            f"max_archive_bytes={limits.get('max_archive_bytes')}"
        )

    try:
        process_and_save_by_segments(
            client=client,
            image_paths=image_paths,
            positions=positions,
            orig_width=orig_width,
            orig_height=orig_height,
            output_dir=output_dir,
            segment_frames=args.segment_frames,
            crop_fixed_expansion_px=args.crop_fixed_expansion_px,
            lookback_frames=args.lookback_frames,
            mask_dilate_iterations=args.mask_dilate_iterations,
            blend_feather_radius=args.blend_feather_radius,
            pipeline_mask_iterations=args.pipeline_mask_iterations,
            frame_expand_frames=args.frame_expand_frames,
            scenes=scenes,
            max_merge_area_ratio=args.max_merge_area_ratio,
            save_debug_inpaint=args.save_debug_inpaint,
            text_mask=args.text_mask,
            text_mask_feather_px=args.text_mask_feather_px,
            backfill_expansion_px=args.backfill_expansion_px,
            num_inference_steps=args.num_inference_steps,
            seed=args.seed,
            progress=progress,
            shape_bucket=args.shape_bucket,
            checkpoint_root=checkpoint_root,
            checkpoint_key=checkpoint_key,
        )
    except ServeError as exc:
        progress.emit("error", code=exc.code or "serve_error")
        print(f"\n错误: FlashRT serve 调用失败: {exc}", file=sys.stderr)
        if exc.job_id:
            print(
                f"  服务端任务: {exc.job_id}\n"
                f"  可用 curl {client.config.base_url}/v1/video/erase/jobs/"
                f"{exc.job_id} 查看；输出目录可能已写入部分帧。",
                file=sys.stderr,
            )
        raise SystemExit(1) from exc
    except KeyboardInterrupt:
        progress.emit("error", code="cancelled")
        print(
            "\n已中断。已提交到服务端的任务会继续完成并按 serve 的保留策略清理；"
            "输出目录可能只写入了部分帧。",
            file=sys.stderr,
        )
        raise SystemExit(130)


if __name__ == "__main__":
    main()
