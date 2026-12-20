<script setup lang="ts">
import { onMounted } from "vue";
import { t } from "@/i18n";
import { useExportsStore } from "@/stores/exports";
import { useProjectsStore } from "@/stores/projects";
import PageHeader from "@/components/layout/PageHeader.vue";
import ExportRecordList from "@/components/ExportRecordList.vue";
import YmButton from "@/components/ui/YmButton.vue";
import YmCard from "@/components/ui/YmCard.vue";

const store = useExportsStore();
const projects = useProjectsStore();

async function load(): Promise<void> {
  await store.refresh();
  if (projects.items.length === 0) await projects.load().catch(() => undefined);
}

onMounted(() => {
  void load();
});
</script>

<template>
  <div class="page">
    <PageHeader
      :title="t('common.export')"
      :description="t('pipeline.export.outputDirHint')"
      icon="download"
    >
      <template #actions>
        <YmButton
          size="sm"
          variant="secondary"
          icon="refresh"
          :loading="store.loading"
          @click="load"
        >
          {{ t("common.refresh") }}
        </YmButton>
      </template>
    </PageHeader>

    <YmCard>
      <ExportRecordList
        :records="store.items"
        :loading="store.loading"
        :error="store.error"
      />
    </YmCard>
  </div>
</template>
