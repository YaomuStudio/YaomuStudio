/**
 * 底部状态栏的 CPU/GPU 采样（Main 进程）。
 * CPU 来自 Node os.cpus() 的累计时间差；GPU 仅探测本机 nvidia-smi，缺失时返回 null，
 * 不伪造 0，也不因 GPU 不支持阻断界面。
 */
import { execFile } from "node:child_process";
import os from "node:os";
import { promisify } from "node:util";

const execFileAsync = promisify(execFile);
const DEFAULT_INTERVAL_MS = 2_000;
const GPU_REFRESH_MS = 5_000;
const GPU_TIMEOUT_MS = 1_500;

export interface GpuMetrics {
  utilizationPercent: number | null;
  memoryUsedBytes?: number;
  memoryTotalBytes?: number;
}

export interface SystemMetricsSnapshot {
  cpuPercent: number | null;
  gpu: GpuMetrics | null;
  sampledAt: string;
}

interface CpuTimes {
  idle: number;
  total: number;
}

function readCpuTimes(): CpuTimes {
  let idle = 0;
  let total = 0;
  for (const cpu of os.cpus()) {
    const times = cpu.times;
    idle += times.idle;
    total += times.user + times.nice + times.sys + times.irq + times.idle;
  }
  return { idle, total };
}

export function computeCpuPercent(previous: CpuTimes, current: CpuTimes): number | null {
  const total = current.total - previous.total;
  const idle = current.idle - previous.idle;
  if (total <= 0) return null;
  return Math.max(0, Math.min(100, ((total - idle) / total) * 100));
}

export function parseAppleGpuMetrics(output: string): GpuMetrics | null {
  const match = output.match(/"PerformanceStatistics"\s*=\s*\{([\s\S]*?)\}/);
  if (!match) return null;
  const stats = match[1] ?? "";
  const values = [
    Number(/"Device Utilization %"\s*=\s*(\d+)/.exec(stats)?.[1]),
    Number(/"Renderer Utilization %"\s*=\s*(\d+)/.exec(stats)?.[1]),
    Number(/"Tiler Utilization %"\s*=\s*(\d+)/.exec(stats)?.[1]),
  ].filter((value) => Number.isFinite(value));
  if (values.length === 0) return null;
  return { utilizationPercent: Math.max(0, Math.min(100, Math.max(...values))) };
}

export function parseNvidiaSmiMetrics(output: string): GpuMetrics | null {
  const line = output.trim().split(/\r?\n/)[0]?.trim();
  if (!line) return null;
  const fields = line.split(",").map((item) => item.trim());
  if (fields.length < 3) return null;
  const utilization = Number(fields[0]);
  const usedMiB = Number(fields[1]);
  const totalMiB = Number(fields[2]);
  if (!Number.isFinite(utilization) || !Number.isFinite(usedMiB) || !Number.isFinite(totalMiB)) {
    return null;
  }
  return {
    utilizationPercent: Math.max(0, Math.min(100, utilization)),
    memoryUsedBytes: Math.max(0, usedMiB) * 1024 * 1024,
    memoryTotalBytes: Math.max(0, totalMiB) * 1024 * 1024,
  };
}

async function readAppleGpu(): Promise<GpuMetrics | null> {
  try {
    const { stdout } = await execFileAsync(
      "ioreg",
      ["-r", "-d", "1", "-c", "IOAccelerator", "-w0"],
      { timeout: GPU_TIMEOUT_MS, maxBuffer: 512 * 1024 },
    );
    return parseAppleGpuMetrics(stdout);
  } catch {
    return null;
  }
}

async function readNvidiaGpu(): Promise<GpuMetrics | null> {
  try {
    const { stdout } = await execFileAsync(
      "nvidia-smi",
      [
        "--query-gpu=utilization.gpu,memory.used,memory.total",
        "--format=csv,noheader,nounits",
      ],
      { timeout: GPU_TIMEOUT_MS, windowsHide: true, maxBuffer: 64 * 1024 },
    );
    return parseNvidiaSmiMetrics(stdout);
  } catch {
    return null;
  }
}

export interface SystemMetricsSamplerOptions {
  intervalMs?: number;
  readCpu?: () => CpuTimes;
  readGpu?: () => Promise<GpuMetrics | null>;
  onSnapshot?: (snapshot: SystemMetricsSnapshot) => void;
}

export class SystemMetricsSampler {
  private readonly intervalMs: number;
  private readonly readCpu: () => CpuTimes;
  private readonly readGpu: () => Promise<GpuMetrics | null>;
  private listener?: (snapshot: SystemMetricsSnapshot) => void;
  private previous = readCpuTimes();
  private timer: NodeJS.Timeout | null = null;
  private gpu: GpuMetrics | null = null;
  private gpuInFlight = false;
  private lastGpuAt = 0;

  constructor(options: SystemMetricsSamplerOptions = {}) {
    this.intervalMs = options.intervalMs ?? DEFAULT_INTERVAL_MS;
    this.readCpu = options.readCpu ?? readCpuTimes;
    this.readGpu =
      options.readGpu ??
      (process.platform === "darwin" ? readAppleGpu : readNvidiaGpu);
    this.listener = options.onSnapshot;
  }

  onSnapshot(listener: (snapshot: SystemMetricsSnapshot) => void): void {
    this.listener = listener;
  }

  start(): void {
    if (this.timer) return;
    this.previous = this.readCpu();
    this.timer = setInterval(() => void this.tick(), this.intervalMs);
    void this.tick();
  }

  stop(): void {
    if (this.timer) clearInterval(this.timer);
    this.timer = null;
  }

  private async tick(): Promise<void> {
    const current = this.readCpu();
    const cpuPercent = computeCpuPercent(this.previous, current);
    this.previous = current;
    const now = Date.now();
    if (!this.gpuInFlight && now - this.lastGpuAt >= GPU_REFRESH_MS) {
      this.gpuInFlight = true;
      try {
        this.gpu = await this.readGpu();
      } finally {
        this.gpuInFlight = false;
        this.lastGpuAt = Date.now();
      }
    }
    this.listener?.({
      cpuPercent,
      gpu: this.gpu,
      sampledAt: new Date().toISOString(),
    });
  }
}
