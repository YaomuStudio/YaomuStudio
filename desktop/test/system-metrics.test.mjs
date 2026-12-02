import assert from "node:assert/strict";
import test from "node:test";
import {
  computeCpuPercent,
  parseNvidiaSmiMetrics,
  parseAppleGpuMetrics,
} from "../dist/system-metrics.js";

test("computes CPU utilization from cumulative idle/total deltas", () => {
  const percent = computeCpuPercent({ idle: 100, total: 200 }, { idle: 120, total: 400 });
  assert.equal(percent, 90);
  assert.equal(computeCpuPercent({ idle: 1, total: 2 }, { idle: 1, total: 2 }), null);
});

test("parses nvidia-smi utilization and memory without inventing values", () => {
  const metrics = parseNvidiaSmiMetrics("37, 1024, 8192\n");
  assert.deepEqual(metrics, {
    utilizationPercent: 37,
    memoryUsedBytes: 1024 * 1024 * 1024,
    memoryTotalBytes: 8192 * 1024 * 1024,
  });
  assert.equal(parseNvidiaSmiMetrics("[N/A], [N/A], [N/A]\n"), null);
});

test("parses Apple GPU utilization from IOAccelerator performance statistics", () => {
  const output = `  | "PerformanceStatistics" = {"Device Utilization %"=42,"Renderer Utilization %"=40,"Tiler Utilization %"=38}`;
  assert.deepEqual(parseAppleGpuMetrics(output), { utilizationPercent: 42 });
  assert.equal(parseAppleGpuMetrics("no stats"), null);
});
