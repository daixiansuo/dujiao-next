<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Button } from '@/components/ui/button'
import { copyText } from '@/utils/clipboard'
import { notifyError, notifySuccess } from '@/utils/notify'

const props = defineProps<{ id: string; created: number; existing: number; failed: number; uncertain: number }>()
const { t } = useI18n()
async function copyBatch() {
  try {
    await copyText(props.id)
    notifySuccess(t('productMappings.import.copiedBatch'))
  } catch {
    notifyError(t('productMappings.import.copyFailed'))
  }
}
</script>

<template>
  <div class="flex flex-wrap items-center gap-3 rounded-lg border p-3 text-sm" role="status">
    <span>{{ t('productMappings.import.batchCounts', { created, existing, failed }) }}</span>
    <span v-if="uncertain">{{ t('productMappings.import.uncertain') }}</span>
    <template v-if="created || uncertain">
      <RouterLink class="underline" :to="{ path: '/products', query: { import_batch_id: id } }">{{ t('productMappings.import.viewBatch') }}</RouterLink>
      <Button size="sm" variant="outline" @click="copyBatch">{{ t('productMappings.import.copyBatch') }}</Button>
    </template>
    <span v-else>{{ t('productMappings.import.noNew') }}</span>
  </div>
</template>
