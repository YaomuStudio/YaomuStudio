// 模型网关共享状态：模型页与侧边栏计数必须来自同一份 flashserver 预载数据，
// 避免「侧边栏说已安装 / 模型页显示未下载」的两套口径。
import { ref } from "vue";
import { api } from "@/api";
import type { ModelGatewayView } from "@/domain/types";

const view = ref<ModelGatewayView | null>(null);
let inflight: Promise<ModelGatewayView> | null = null;

/** 拉取一次网关视图（并发去重）。失败时抛出，调用方自行决定是否展示错误。 */
function refresh(): Promise<ModelGatewayView> {
  if (inflight) return inflight;
  inflight = api
    .getModelGateway()
    .then((next) => {
      view.value = next;
      return next;
    })
    .finally(() => {
      inflight = null;
    });
  return inflight;
}

export function useModelGatewayStore() {
  return { view, refresh };
}
