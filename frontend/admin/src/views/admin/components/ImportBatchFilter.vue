<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { ChevronDown } from 'lucide-vue-next'
import { adminAPI } from '@/api/admin'
import type { ImportBatchOption } from '@/api/types'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { formatDate } from '@/utils/format'

defineProps<{ modelValue: string }>()
const emit = defineEmits<{ 'update:modelValue': [id: string] }>()
const { t } = useI18n()
const open = ref(false)
const prefix = ref('')
const page = ref(1)
const pages = ref(0)
const options = ref<ImportBatchOption[]>([])
const loading = ref(false)
const failed = ref(false)
const refreshKey = ref(0)

watch(open, () => {
  prefix.value = ''
  page.value = 1
})
watch([open, prefix, page, refreshKey], ([visible, search, current], _, onCleanup) => {
  if (!visible) return
  options.value = []
  pages.value = 0
  failed.value = false
  const query = search.trim().toLowerCase()
  loading.value = /^[a-f0-9-]{0,36}$/.test(query)
  if (!loading.value) return
  let active = true
  const timer = setTimeout(async () => {
    try {
      const { data } = await adminAPI.getProductImportBatches({ page: current, page_size: 15, prefix: query || undefined })
      if (!active) return
      options.value = data.data ?? []
      pages.value = data.pagination?.total_page ?? 0
    } catch {
      if (active) failed.value = true
    } finally {
      if (active) loading.value = false
    }
  }, query ? 200 : 0)
  onCleanup(() => { active = false; clearTimeout(timer) })
})

function select(id: string) {
  emit('update:modelValue', id)
  open.value = false
}
</script>

<template>
  <Popover v-model:open="open">
    <PopoverTrigger as-child>
      <Button variant="outline" class="h-9 justify-between gap-2" :title="modelValue || undefined">
        {{ modelValue ? t('productMappings.import.batchLabel') + ' ' + modelValue.slice(0, 8) : t('productMappings.filter.allBatches') }}
        <ChevronDown class="size-4 opacity-60" />
      </Button>
    </PopoverTrigger>
    <PopoverContent align="start" class="w-80 space-y-2 p-2">
      <Input :model-value="prefix" type="search" :placeholder="t('productMappings.filter.searchBatch')"
        :aria-label="t('productMappings.filter.searchBatch')" @update:model-value="value => { prefix = String(value); page = 1 }" />
      <Button variant="ghost" class="w-full justify-start" @click="select('')">{{ t('productMappings.filter.allBatches') }}</Button>
      <div class="max-h-64 space-y-1 overflow-y-auto">
        <p v-if="loading" role="status" class="p-2 text-sm text-muted-foreground">{{ t('admin.common.loading') }}</p>
        <Button v-else-if="failed" variant="outline" @click="refreshKey++">{{ t('admin.common.refresh') }}</Button>
        <p v-else-if="!options.length" role="status" class="p-2 text-sm text-muted-foreground">{{ t('productMappings.filter.emptyBatches') }}</p>
        <button v-for="batch in options" :key="batch.id" type="button" :aria-pressed="batch.id === modelValue"
          class="block w-full rounded px-2 py-1.5 text-left text-sm hover:bg-accent focus-visible:bg-accent aria-pressed:bg-accent"
          @click="select(batch.id)">
          <span class="flex justify-between gap-2"><span>{{ formatDate(batch.created_at) }}</span><span>{{ t('productMappings.filter.batchSize', { count: batch.created_count }) }}</span></span>
          <span class="font-mono text-xs text-muted-foreground">{{ batch.id }}</span>
        </button>
      </div>
      <div v-if="pages > 1" class="flex items-center justify-between border-t pt-2">
        <Button size="sm" variant="ghost" :disabled="page === 1" @click="page--">{{ t('admin.common.prevPage') }}</Button>
        <span class="text-xs text-muted-foreground">{{ page }} / {{ pages }}</span>
        <Button size="sm" variant="ghost" :disabled="page >= pages" @click="page++">{{ t('admin.common.nextPage') }}</Button>
      </div>
    </PopoverContent>
  </Popover>
</template>
