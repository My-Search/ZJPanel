<template>
  <div class="profile-settings">
    <div class="row">
      <template v-if="!lockProfile">
        <a-select v-model:value="name" :options="profiles" :aria-label="t('edge.profiles')" />
        <a-button v-if="name !== config.default" @click="emit('useDefault', name)">{{ t('edge.useDefault') }}</a-button>
        <a-button @click="copying = !copying">{{ t('edge.copy') }}</a-button>
        <a-button danger type="text" :disabled="used" @click="remove">{{ t('common.remove') }}</a-button>
      </template>
      <strong v-else>{{ profileLabel || name }}</strong>
    </div>
    <div v-if="copying" class="row">
      <a-input v-model:value="newName" :placeholder="t('edge.nameHint')" :maxlength="48" />
      <a-button :disabled="!validName" @click="copy">{{ t('common.add') }}</a-button>
    </div>
    <p class="note">{{ t(lockProfile ? 'edge.sitePolicyHint' : name === config.default ? 'edge.globalHint' : 'edge.profileHint') }}</p>
    <template v-if="p">
      <ProfileCoreFields :profile="p" />
      <ScopeAdvancedFields :profile="p" :config="config" />
    </template>
  </div>
</template>
<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Policy } from '../edgeWaf'
import ProfileCoreFields from './ProfileCoreFields.vue'
import ScopeAdvancedFields from './ScopeAdvancedFields.vue'

const { config, lockProfile = false, profileLabel = '' } = defineProps<{ config: Policy; lockProfile?: boolean; profileLabel?: string }>()
const emit = defineEmits<{ useDefault: [name: string] }>()
const { t } = useI18n()
const name = defineModel<string>('name', { required: true })
const newName = ref(''), copying = ref(false)
const profiles = computed(() => Object.keys(config.profiles).map(value => ({ value, label: value === config.default ? `${value} · ${t('edge.defaultPolicy')}` : value })))
const p = computed(() => config.profiles[name.value]!)
const used = computed(() => name.value === config.default || Object.values(config.sites).includes(name.value) || config.routes.some(r => r.profile === name.value))
const validName = computed(() => /^[a-zA-Z0-9_-]{1,48}$/.test(newName.value) && !(newName.value in config.profiles) && profiles.value.length < 256)
function copy() {
  if (!validName.value) return
  config.profiles[newName.value] = JSON.parse(JSON.stringify(p.value))
  name.value = newName.value
  copying.value = false
  newName.value = ''
}
function remove() {
  if (used.value) return
  delete config.profiles[name.value]
  name.value = config.default
}
</script>
<style scoped>
.profile-settings { display: grid; gap: 8px; min-width: 0; }
.row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.row :deep(.ant-select), .row :deep(.ant-input) { flex: 1 1 160px; min-width: 0; }
.note { margin: 0; font-size: 12px; line-height: 1.6; color: var(--color-slate); }
</style>
