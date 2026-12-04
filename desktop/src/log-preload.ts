// 实时日志窗口的专用 preload：只暴露只读的日志尾部读取，其余能力一律不给。
import { contextBridge, ipcRenderer } from "electron";

contextBridge.exposeInMainWorld("logApi", {
  tail: (): Promise<string> => ipcRenderer.invoke("logs:tail"),
});
