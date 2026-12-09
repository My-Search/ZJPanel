<template>
  <template v-if="form.ssl">
    <a-form-item :label="t('certs.site.ssl.title')">
      <a-radio-group v-model:value="source">
        <a-radio value="auto">{{ t('certs.site.ssl.sourceAuto') }}</a-radio>
        <a-radio value="repo">{{ t('certs.site.ssl.sourceRepo') }}</a-radio>
        <a-radio value="custom">{{ t('certs.site.ssl.sourceCustom') }}</a-radio>
      </a-radio-group>
    </a-form-item>
    <a-form-item v-if="source === 'repo'" :label="t('certs.site.ssl.selectCert')" required>
      <a-select
        v-model:value="form.sslCertInfoId"
        :options="certOpts"
        :loading="certsLoading"
        :placeholder="t('certs.site.ssl.selectCertPlaceholder')"
        show-search
        option-filter-prop="label"
      />
      <div class="ssl-hint">
        {{ t('certs.site.ssl.repoHint', { prefix: nginxPrefix, domain: form.domain || t('certs.site.ssl.siteDomain') }) }}
      </div>
    </a-form-item>
    <template v-if="source === 'custom'">
      <a-form-item :label="t('certs.site.ssl.certFile')" required>
        <a-input-group compact class="path-input-group">
          <a-input v-model:value="form.sslCertPath" :placeholder="t('certs.site.ssl.certFilePathPlaceholder')" />
          <a-button @click="pick('sslCertPath')">{{ t('certs.site.ssl.browse') }}</a-button>
        </a-input-group>
      </a-form-item>
      <a-form-item :label="t('certs.site.ssl.keyFile')" required>
        <a-input-group compact class="path-input-group">
          <a-input v-model:value="form.sslKeyPath" :placeholder="t('certs.site.ssl.keyFilePathPlaceholder')" />
          <a-button @click="pick('sslKeyPath')">{{ t('certs.site.ssl.browse') }}</a-button>
        </a-input-group>
      </a-form-item>
      <div class="ssl-hint">
        {{ t('certs.site.ssl.customHint') }}
      </div>
    </template>
    <div v-else-if="source === 'auto'" class="ssl-hint">
      {{ t('certs.site.ssl.autoHint', { prefix: nginxPrefix, domain: form.domain || t('certs.site.ssl.siteDomain') }) }}
    </div>
    <FileBrowserModal v-model:open="pickerOpen" mode="file" :title="t('certs.site.ssl.pickerTitle')" @picked="onPicked" />
  </template>
</template>

<script setup lang="ts">
// SiteSSLSource 站点 HTTPS 证书来源选择块（新建/编辑站点共用）。
// 直接操作父组件传入的响应式 form 对象（ssl/sslCertPath/sslKeyPath/sslCertInfoId）；
// sslSource 为纯前端状态，提交前经 utils/siteSSL.buildSiteSavePayload 转换为后端字段。
import { ref, computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getQuiet } from '../api'
import FileBrowserModal from './FileBrowserModal.vue'

const props = defineProps<{ form: any }>()
const { t } = useI18n()

// 证书来源持久记在 form.sslSource 上（提交时由 utils/siteSSL 转换为后端字段）；
// 未初始化时回填：手动路径已存在 → custom，否则 auto。
const source = computed({
  get: () => props.form.sslSource || (props.form.sslCertPath ? 'custom' : 'auto'),
  set: (v: string) => { props.form.sslSource = v },
})

// 提示里的约定路径前缀取真实配置（/api/settings），失败回退默认值
const nginxPrefix = ref('/etc/nginx')
getQuiet<any>('/api/settings').then((s) => { if (s?.nginxPrefix) nginxPrefix.value = s.nginxPrefix }).catch(() => {})

// 证书仓库下拉：首次切到「仓库选择」时懒加载，仅 active 证书
const certInfos = ref<any[]>([])
const certsLoading = ref(false)
const certsLoaded = ref(false)
const loadCerts = async () => {
  if (certsLoaded.value) return
  certsLoading.value = true
  try {
    const list = await getQuiet<any[]>('/api/cert/infos')
    certInfos.value = (list || []).filter((c) => c.status === 'active')
    certsLoaded.value = true
  } finally {
    certsLoading.value = false
  }
}
const parseDomains = (s: string) => { try { return JSON.parse(s) } catch { return [s] } }
const certOpts = computed(() => certInfos.value.map((c) => ({
  label: t('certs.option.certificate', { domains: parseDomains(c.domains).join(', '), date: String(c.notAfter).slice(0, 10) }),
  value: c.id,
})))

// 切换来源时联动清理字段：非 repo 清空证书选择，非 custom 清空手动路径
watch(source, (v) => {
  if (v === 'repo') loadCerts()
  else props.form.sslCertInfoId = null
  if (v !== 'custom') {
    props.form.sslCertPath = ''
    props.form.sslKeyPath = ''
  }
})

// 本机文件浏览（证书/私钥路径选择）
const pickerOpen = ref(false)
const pickerKey = ref('sslCertPath')
const pick = (key: 'sslCertPath' | 'sslKeyPath') => {
  pickerKey.value = key
  pickerOpen.value = true
}
const onPicked = (path: string) => { props.form[pickerKey.value] = path }
</script>

<style scoped>
.ssl-hint { font-size: 12px; line-height: 1.7; color: var(--color-slate); margin-top: -6px; margin-bottom: 8px; word-break: break-all; }
.path-input-group { display: flex; width: 100%; }
.path-input-group .ant-input { flex: 1; }
</style>
