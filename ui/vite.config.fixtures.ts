import { defineConfig, type ConfigEnv } from "vite";
import base from "./vite.config";

// 临时验证配置：容器内 inotify 实例耗尽，改用轮询避免 EMFILE。
export default defineConfig((env: ConfigEnv) => {
  const resolved = typeof base === "function" ? base(env) : base;
  return {
    ...resolved,
    server: {
      ...resolved.server,
      watch: { usePolling: true, interval: 800 },
    },
  };
});
