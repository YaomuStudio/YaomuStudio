"""
镜头检测：对已抽取的视频帧调用 PySceneDetect ContentDetector。

帧号与文件名一致，从 1 开始（如 1.png、2.jpg）。返回每个镜头的闭区间
[start_frame, end_frame]，覆盖全部输入帧、无重叠、按时间排序。
"""

from __future__ import annotations

import argparse
import json
from pathlib import Path
from typing import Any, Dict, List, Optional, Sequence, Union

import cv2
import numpy as np

DEFAULT_THRESHOLD = 27.0
DEFAULT_MIN_SCENE_LEN = 15
DEFAULT_DOWNSCALE_WIDTH = 256


def collect_scene_frame_files(frames_dir: Path) -> List[Path]:
    """收集数字命名的 png/jpg 帧，按帧号排序。"""
    if not frames_dir.exists():
        raise FileNotFoundError(f"帧文件夹不存在: {frames_dir}")

    supported_patterns = ["*.png", "*.jpg", "*.jpeg", "*.PNG", "*.JPG", "*.JPEG"]
    frame_files: List[tuple] = []
    for pattern in supported_patterns:
        for file in frames_dir.glob(pattern):
            try:
                frame_num = int(file.stem)
            except ValueError:
                continue
            frame_files.append((frame_num, file))

    frame_files_dict: Dict[int, Path] = {}
    for frame_num, file_path in frame_files:
        if frame_num not in frame_files_dict:
            frame_files_dict[frame_num] = file_path

    if not frame_files_dict:
        raise ValueError(
            f"在目录 {frames_dir} 中没有找到帧图像（仅支持 png/jpg/jpeg 且文件名为数字）"
        )
    return [p for _, p in sorted(frame_files_dict.items(), key=lambda x: x[0])]


def _import_content_detector():
    try:
        from scenedetect.detectors import ContentDetector
    except ImportError as exc:
        raise ImportError(
            "未安装 scenedetect，请执行: pip install 'scenedetect>=0.6.4'"
        ) from exc
    return ContentDetector


def _normalize_cut_indices(raw: Any) -> List[int]:
    if not raw:
        return []
    if not isinstance(raw, (list, tuple)):
        raw = [raw]
    out: List[int] = []
    for item in raw:
        if isinstance(item, bool) or item is None:
            continue
        if isinstance(item, (int, np.integer)) and not isinstance(item, bool):
            out.append(int(item))
            continue
        if hasattr(item, "frame_num"):
            try:
                out.append(int(item.frame_num))
                continue
            except (TypeError, ValueError):
                pass
        if hasattr(item, "get_frames"):
            try:
                out.append(int(item.get_frames()))
                continue
            except (TypeError, ValueError):
                pass
        try:
            out.append(int(item))
        except (TypeError, ValueError):
            continue
    return out


_DETECT_FPS = 25.0
_PROCESS_FRAME_USES_TIMECODE = True


def _as_timecode(frame_index: int):
    """构造 FrameTimecode；0.6 用 fps=，0.7 可能用 frame_rate=。"""
    from scenedetect.frame_timecode import FrameTimecode

    idx = int(frame_index)
    try:
        return FrameTimecode(timecode=idx, fps=_DETECT_FPS)
    except TypeError:
        pass
    try:
        return FrameTimecode(timecode=idx, frame_rate=_DETECT_FPS)
    except TypeError:
        pass
    return FrameTimecode(idx, _DETECT_FPS)


def _feed_detector_frame(detector: Any, frame_index: int, frame_bgr: np.ndarray) -> List[int]:
    """兼容 scenedetect 0.6 (int) 与 0.7 (FrameTimecode) 的 process_frame。"""
    global _PROCESS_FRAME_USES_TIMECODE
    if _PROCESS_FRAME_USES_TIMECODE:
        try:
            return _normalize_cut_indices(
                detector.process_frame(_as_timecode(frame_index), frame_bgr)
            )
        except TypeError:
            _PROCESS_FRAME_USES_TIMECODE = False
    return _normalize_cut_indices(detector.process_frame(frame_index, frame_bgr))


def _downscale_size(orig_w: int, orig_h: int, downscale_width: int) -> tuple:
    if downscale_width <= 0 or orig_w <= downscale_width:
        return orig_w, orig_h
    scale = downscale_width / float(orig_w)
    return downscale_width, max(1, int(round(orig_h * scale)))


def _read_bgr(path: Path) -> Optional[np.ndarray]:
    frame = cv2.imread(str(path), cv2.IMREAD_COLOR)
    if frame is not None:
        return frame
    try:
        from PIL import Image

        rgb = np.array(Image.open(path).convert("RGB"), dtype=np.uint8)
        return cv2.cvtColor(rgb, cv2.COLOR_RGB2BGR)
    except Exception:
        return None


def _cuts_to_scenes(cut_indices: Sequence[int], frame_paths: Sequence[Path]) -> List[Dict[str, int]]:
    n = len(frame_paths)
    starts = [0]
    for cut in cut_indices:
        if 0 < int(cut) < n:
            starts.append(int(cut))
    starts = sorted(set(starts))
    scenes: List[Dict[str, int]] = []
    for i, start_idx in enumerate(starts):
        end_idx = starts[i + 1] - 1 if i + 1 < len(starts) else n - 1
        scenes.append(
            {
                "start_frame": int(frame_paths[start_idx].stem),
                "end_frame": int(frame_paths[end_idx].stem),
            }
        )
    return scenes


def detect_scenes(
    frame_paths: Sequence[Path],
    *,
    threshold: float = DEFAULT_THRESHOLD,
    min_scene_len: int = DEFAULT_MIN_SCENE_LEN,
    downscale_width: int = DEFAULT_DOWNSCALE_WIDTH,
    show_progress: bool = False,
) -> List[Dict[str, int]]:
    """
    对帧序列做镜头检测。

    Args:
        frame_paths: 按帧号排序的图像路径，文件名为数字且从 1 起。
        threshold: ContentDetector 内容变化阈值，越小越容易切镜头。
        min_scene_len: 相邻切点之间的最小帧数，抑制误切。
        downscale_width: 检测前缩放到的宽度（0 表示不缩放）。
        show_progress: 是否显示进度。

    Returns:
        [{"start_frame": 1, "end_frame": 86}, ...]，闭区间，覆盖全部输入帧。
    """
    if not frame_paths:
        return []
    if len(frame_paths) == 1:
        fn = int(frame_paths[0].stem)
        return [{"start_frame": fn, "end_frame": fn}]

    ContentDetector = _import_content_detector()
    min_len = max(1, int(min_scene_len))
    detector = ContentDetector(threshold=float(threshold), min_scene_len=min_len)

    first = _read_bgr(Path(frame_paths[0]))
    if first is None:
        raise ValueError(f"无法读取首帧: {frame_paths[0]}")
    target_w, target_h = _downscale_size(
        int(first.shape[1]), int(first.shape[0]), int(downscale_width)
    )

    def _prep(frame: Optional[np.ndarray], fallback: np.ndarray) -> np.ndarray:
        if frame is None:
            return fallback
        if frame.shape[1] != target_w or frame.shape[0] != target_h:
            return cv2.resize(frame, (target_w, target_h), interpolation=cv2.INTER_AREA)
        return frame

    iterator: Sequence[Path] = frame_paths
    if show_progress:
        try:
            from tqdm import tqdm

            iterator = tqdm(frame_paths, desc="镜头检测", unit="frame")
        except ImportError:
            iterator = frame_paths

    cut_indices: List[int] = []
    prev = _prep(first, np.zeros((target_h, target_w, 3), dtype=np.uint8))
    for i, path in enumerate(iterator):
        if i == 0:
            frame = prev
        else:
            frame = _prep(_read_bgr(Path(path)), prev)
            prev = frame
        cut_indices.extend(_feed_detector_frame(detector, i, frame))

    last_index = len(frame_paths) - 1
    try:
        cut_indices.extend(
            _normalize_cut_indices(detector.post_process(_as_timecode(last_index)))
        )
    except TypeError:
        cut_indices.extend(_normalize_cut_indices(detector.post_process(last_index)))

    scenes = _cuts_to_scenes(cut_indices, frame_paths)
    if not scenes:
        return [
            {
                "start_frame": int(frame_paths[0].stem),
                "end_frame": int(frame_paths[-1].stem),
            }
        ]
    return scenes


def detect_scenes_from_dir(
    frames_dir: Union[str, Path],
    **kwargs,
) -> List[Dict[str, int]]:
    """对帧目录做镜头检测，返回 start_frame/end_frame 列表。"""
    return detect_scenes(collect_scene_frame_files(Path(frames_dir)), **kwargs)


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description="对视频帧目录进行镜头检测（帧号从 1 开始）")
    parser.add_argument("--frames-dir", type=str, required=True, help="输入视频帧文件夹")
    parser.add_argument(
        "--output",
        type=str,
        default="",
        help="可选，将镜头列表写为 JSON（[{start_frame, end_frame}, ...]）",
    )
    parser.add_argument(
        "--threshold",
        type=float,
        default=DEFAULT_THRESHOLD,
        help=f"ContentDetector 阈值，默认 {DEFAULT_THRESHOLD}",
    )
    parser.add_argument(
        "--min-scene-len",
        type=int,
        default=DEFAULT_MIN_SCENE_LEN,
        help=f"最小镜头长度（帧），默认 {DEFAULT_MIN_SCENE_LEN}",
    )
    parser.add_argument(
        "--downscale-width",
        type=int,
        default=DEFAULT_DOWNSCALE_WIDTH,
        help=f"检测前缩放宽度，默认 {DEFAULT_DOWNSCALE_WIDTH}；0 表示不缩放",
    )
    return parser.parse_args()


def main() -> None:
    args = parse_args()
    scenes = detect_scenes_from_dir(
        args.frames_dir,
        threshold=args.threshold,
        min_scene_len=args.min_scene_len,
        downscale_width=args.downscale_width,
        show_progress=True,
    )
    print(f"共 {len(scenes)} 个镜头")
    for i, scene in enumerate(scenes, start=1):
        n = scene["end_frame"] - scene["start_frame"] + 1
        print(f"  镜头 {i}: 帧 [{scene['start_frame']}, {scene['end_frame']}]（{n} 帧）")
    if args.output:
        out_path = Path(args.output)
        out_path.parent.mkdir(parents=True, exist_ok=True)
        with out_path.open("w", encoding="utf-8") as f:
            json.dump(scenes, f, ensure_ascii=False, indent=2)
        print(f"已写入 {out_path}")


if __name__ == "__main__":
    main()
