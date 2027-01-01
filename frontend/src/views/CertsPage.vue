<template>
  <a-card size="small">
    <a-tabs v-model:activeKey="tab">
      <!-- ===== 证书任务（certd 式管线列表，默认页） ===== -->
      <a-tab-pane key="tasks" :tab="t('certs.tab.tasks')">
        <div class="toolbar">
          <a-button type="primary" size="large" @click="openWizard()">
            <PlusOutlined /> {{ t('certs.task.apply') }}
          </a-button>
          <span class="dim">
            {{ t('certs.task.toolbarHint') }}
          </span>
        </div>
        <a-empty v-if="!tasks.length" :description="t('certs.task.empty')" style="margin: 48px 0">
          <a-button type="primary" @click="openWizard()">{{ t('certs.task.applyFirst') }}</a-button>
        </a-empty>
        <a-table v-else :data-source="tasks" :columns="taskCols" size="small" row-key="id" :pagination="false" :scroll="narrow ? { x: 1260 } : undefined">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'domains'">
              <a-tag v-for="d in record.domains" :key="d" color="blue">{{ d }}</a-tag>
            </template>
            <template v-else-if="column.key === 'challenge'">
              <a-tag :color="record.challenge === 'dns' ? 'purple' : 'cyan'">{{ record.challenge === 'dns' ? 'DNS-01' : 'HTTP-01' }}</a-tag>
            </template>
            <template v-else-if="column.key === 'cert'">
              <a-tag v-if="!record.cert" color="default">{{ t('certs.task.cert.none') }}</a-tag>
              <a-tag v-else-if="record.cert.daysLeft <= 10" color="red">{{ t('certs.task.cert.expiring', { days: record.cert.daysLeft }) }}</a-tag>
              <a-tag v-else-if="record.cert.daysLeft <= 30" color="orange">{{ t('certs.task.cert.daysLeft', { days: record.cert.daysLeft }) }}</a-tag>
              <a-tag v-else color="green">{{ t('certs.task.cert.valid', { days: record.cert.daysLeft }) }}</a-tag>
            </template>
            <template v-else-if="column.key === 'targets'">
              <a-tag v-for="(dt, i) in record.deployTargets" :key="i" color="geekblue">{{ targetTitle(dt.type) }}</a-tag>
              <span v-if="!record.deployTargets?.length" class="dim">{{ t('certs.task.repoOnly') }}</span>
            </template>
            <template v-else-if="column.key === 'enabled'">
              <a-tag :color="record.enabled ? 'green' : 'default'">{{ record.enabled ? t('certs.task.autoRenew') : t('certs.task.disabled') }}</a-tag>
            </template>
            <template v-else-if="column.key === 'nextRunAt'">
              <span v-if="record.nextRunAt">{{ fmtTime(record.nextRunAt) }}</span>
              <span v-else class="dim">-</span>
            </template>
            <template v-else-if="column.key === 'action'">
              <a-space>
                <a-button size="small" type="primary" ghost @click="runTask(record)">{{ t('certs.task.run') }}</a-button>
                <a-button size="small" @click="openRuns(record)">{{ t('certs.task.logs') }}</a-button>
                <a-button size="small" @click="openWizard(record)">{{ t('common.edit') }}</a-button>
                <a-popconfirm :title="t('certs.task.deleteConfirm')" @confirm="delTask(record)">
                  <a-button size="small" danger>{{ t('common.delete') }}</a-button>
                </a-popconfirm>
              </a-space>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <!-- ===== 证书仓库 ===== -->
      <a-tab-pane key="infos" :tab="t('certs.tab.infos')">
        <a-table :data-source="infos" :columns="infoCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 1000 }">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'domains'">
              <a-tag v-for="d in parseDomains(record.domains)" :key="d">{{ d }}</a-tag>
            </template>
            <template v-else-if="column.key === 'daysLeft'">
              <a-tag :color="daysLeft(record) <= 10 ? 'red' : daysLeft(record) <= 30 ? 'orange' : 'green'">{{ t('certs.info.daysLeft', { days: daysLeft(record) }) }}</a-tag>
            </template>
            <template v-else-if="column.key === 'status'">
              <a-tag :color="record.status === 'active' ? 'green' : 'default'">{{ infoStatusText(record.status) }}</a-tag>
            </template>
            <template v-else-if="column.key === 'certPath'">
              <a-tooltip placement="topLeft">
                <template #title>
                  <div>{{ t('certs.info.certPath', { path: record.certPath }) }}</div>
                  <div style="margin-top: 4px">{{ t('certs.info.keyPath', { path: record.keyPath }) }}</div>
                </template>
                <span class="path-cell" @click="copyPath(record.certPath)">{{ record.certPath || '-' }}</span>
              </a-tooltip>
            </template>
            <template v-else-if="column.key === 'action'">
              <a-space>
                <a-button size="small" @click="viewCert(record, 'cert')">{{ t('certs.info.viewCert') }}</a-button>
                <a-button size="small" @click="viewCert(record, 'key')">{{ t('certs.info.viewKey') }}</a-button>
              </a-space>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <!-- ===== 运行历史 ===== -->
      <a-tab-pane key="runs" :tab="t('certs.tab.runs')">
        <a-table :data-source="runs" :columns="runCols" size="small" row-key="id" :pagination="{ pageSize: 10 }" :scroll="{ x: 640 }">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'status'">
              <a-tag :color="runColor(record.status)">{{ runStatusText(record.status) }}</a-tag>
            </template>
            <template v-else-if="column.key === 'action'">
              <a-button size="small" @click="viewRun(record)">{{ t('certs.task.logs') }}</a-button>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <!-- ===== 账户与凭证 ===== -->
      <a-tab-pane key="accounts" :tab="t('certs.tab.accounts')">
        <a-space direction="vertical" style="width: 100%">
          <a-card :title="t('certs.accounts.acme')" size="small">
            <template #extra><a-button size="small" type="primary" @click="editAcct = { type: 'staging' }; acctOpen = true">{{ t('certs.accounts.addAcme') }}</a-button></template>
            <a-table :data-source="accounts" :columns="acctCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 420 }">
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'action'">
                  <a-popconfirm :title="t('certs.accounts.deleteAcme')" @confirm="delAcct(record)"><a-button size="small" danger>{{ t('common.delete') }}</a-button></a-popconfirm>
                </template>
              </template>
            </a-table>
          </a-card>
          <a-card :title="t('certs.accounts.dnsProviders')" size="small">
            <template #extra><a-button size="small" type="primary" @click="openCred()">{{ t('certs.accounts.addCred') }}</a-button></template>
            <a-table :data-source="credentials" :columns="credCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 380 }">
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'action'">
                  <a-popconfirm :title="t('certs.accounts.deleteCred')" @confirm="delCred(record)"><a-button size="small" danger>{{ t('common.delete') }}</a-button></a-popconfirm>
                </template>
              </template>
            </a-table>
          </a-card>
        </a-space>
      </a-tab-pane>
    </a-tabs>

    <!-- ============ 申请证书向导（certd 式三步） ============ -->
    <a-modal v-model:open="wizOpen" :title="t('certs.wizard.title')" :width="800" :mask-closable="false" :footer="null">
      <a-steps :current="step" size="small" :responsive="false" style="margin: 8px 0 20px"
        :items="stepItems" />
      <a-form layout="vertical" style="max-height: 52vh; overflow: auto; padding: 0 4px">
        <!-- Step 1 申请信息 -->
        <div v-show="step === 0">
          <a-form-item :label="t('certs.wizard.taskName')" required>
            <a-input v-model:value="wiz.name" :placeholder="t('certs.wizard.taskNamePlaceholder')" />
          </a-form-item>
          <a-form-item :label="t('certs.wizard.domains')" required>
            <DomainInput v-model="wiz.domains" :placeholder="t('certs.wizard.domainsPlaceholder')" />
          </a-form-item>
          <a-row :gutter="8">
            <a-col :span="12">
              <a-form-item :label="t('certs.wizard.acmeAccount')" required>
                <a-select v-model:value="wiz.acmeAccountId" :options="acctOpts" :placeholder="t('certs.wizard.acmePlaceholder')" />
              </a-form-item>
              <a-button size="small" style="margin-top: -18px" @click="quickAcct = { type: 'staging' }; quickAcctOpen = true">
                {{ t('certs.wizard.noAccount') }}
              </a-button>
            </a-col>
            <a-col :span="12">
              <a-form-item :label="t('certs.wizard.renewDays')">
                <a-input-number v-model:value="wiz.renewDays" :min="1" style="width: 100%" />
              </a-form-item>
            </a-col>
          </a-row>
          <a-row :gutter="8">
            <a-col :span="12">
              <a-form-item :label="t('certs.wizard.cron')">
                <a-input v-model:value="wiz.cronSpec" placeholder="0 3 * * *" />
              </a-form-item>
            </a-col>
            <a-col :span="12">
              <a-form-item :label="t('certs.wizard.autoRenew')">
                <a-switch v-model:checked="wiz.enabled" />
                <span class="dim" style="margin-left: 10px">{{ t('certs.wizard.autoRenewHint') }}</span>
              </a-form-item>
            </a-col>
          </a-row>
        </div>

        <!-- Step 2 验证方式 -->
        <div v-show="step === 1">
          <a-form-item :label="t('certs.wizard.challenge')" required>
            <div class="mode-cards">
              <div class="mode-card" :class="{ active: wiz.challenge === 'http' }" @click="wiz.challenge = 'http'">
                <div class="mode-title">HTTP-01</div>
                <div class="mode-desc">{{ t('certs.wizard.httpDesc') }}</div>
              </div>
              <div class="mode-card" :class="{ active: wiz.challenge === 'dns' }" @click="wiz.challenge = 'dns'">
                <div class="mode-title">DNS-01</div>
                <div class="mode-desc">{{ t('certs.wizard.dnsDesc') }}</div>
              </div>
            </div>
          </a-form-item>
          <template v-if="wiz.challenge === 'dns'">
            <a-form-item :label="t('certs.wizard.dnsCred')" required>
              <a-select v-model:value="wiz.dnsCredentialId" :options="credOpts" :placeholder="t('certs.wizard.dnsCredPlaceholder')" />
            </a-form-item>
            <a-button size="small" @click="openCred()">{{ t('certs.wizard.noCred') }}</a-button>
          </template>
          <template v-else>
            <a-alert type="info" show-icon
              :message="t('certs.wizard.httpAlert')"
              style="margin-top: 8px" />
          </template>
        </div>

        <!-- Step 3 部署配置 -->
        <div v-show="step === 2">
          <a-alert type="info" show-icon style="margin-bottom: 12px">
            <template #message>
              {{ t('certs.wizard.deployAlert') }}<code>{{ deployRepoPath }}</code>{{ t('certs.wizard.deployAlertSuffix') }}
            </template>
          </a-alert>
          <div v-for="(dt, i) in wiz.deployTargets" :key="i" class="target-card">
            <div class="target-head">
              <a-select v-model:value="dt.type" style="width: 280px" :options="targetOpts" @change="dt.config = defaultTargetConfig(dt.type)" />
              <a-button size="small" danger @click="wiz.deployTargets.splice(i, 1)">{{ t('certs.wizard.targetRemove') }}</a-button>
            </div>
            <a-form v-if="targetDef(dt.type)" layout="vertical" style="margin: 0">
              <a-form-item v-for="f in targetDef(dt.type).fields" :key="f.key" :label="f.title" style="margin-bottom: 8px" :help="f.help">
                <a-textarea v-if="f.type === 'textarea'" v-model:value="dt.config[f.key]" :rows="2" />
                <a-input-password v-else-if="f.type === 'password'" v-model:value="dt.config[f.key]" :placeholder="f.default" />
                <a-select
                  v-else-if="f.type === 'select'"
                  v-model:value="dt.config[f.key]"
                  :options="fieldOptions(f)"
                  :placeholder="fieldPlaceholder(f)"
                  :show-search="f.optionsSource === 'hosts'"
                  :filter-option="filterHostOption"
                  :disabled="f.optionsSource === 'hosts' && !sshHosts.length"
                  allow-clear
                  style="width: 100%"
                />
                <a-input-group v-else-if="f.type === 'path'" compact class="path-input-group">
                  <a-input v-model:value="dt.config[f.key]" :placeholder="f.default" />
                  <a-button @click="openPicker(dt, f.key)">{{ t('certs.wizard.browse') }}</a-button>
                </a-input-group>
                <a-input v-else v-model:value="dt.config[f.key]" :placeholder="f.default" />
                <div v-if="f.optionsSource === 'hosts' && !sshHosts.length" class="host-empty">
                  <span>{{ hostsError || t('certs.wizard.hostsEmpty') }}</span>
                  <a-button size="small" type="link" :loading="hostsLoading" @click="refreshHosts">{{ t('common.refresh') }}</a-button>
                  <a-button size="small" type="link" @click="goHosts">{{ t('certs.wizard.goHosts') }}</a-button>
                </div>
              </a-form-item>
            </a-form>
            <!-- 本机 Nginx 站点：显示签发后的实际落地路径，方便在应用/站点配置里直接引用 -->
            <div v-if="dt.type === 'nginx_site'" class="ssl-paths">
              <div class="ssl-paths-title">{{ t('certs.wizard.sslPathsTitle') }}</div>
              <div><code>{{ nginxPrefix }}/ssl/{{ targetDomain(dt) }}/fullchain.pem</code>{{ t('certs.wizard.sslCertLabel') }}</div>
              <div><code>{{ nginxPrefix }}/ssl/{{ targetDomain(dt) }}/privkey.pem</code>{{ t('certs.wizard.sslKeyLabel') }}</div>
            </div>
          </div>
          <a-dropdown>
            <a-button style="width: 100%; border-style: dashed">
              <PlusOutlined /> {{ t('certs.wizard.addTarget') }}
            </a-button>
            <template #overlay>
              <a-menu>
                <a-menu-item v-for="tgt in targets" :key="tgt.type" @click="wiz.deployTargets.push(newTarget(tgt.type))">
                  {{ tgt.title }}
                </a-menu-item>
              </a-menu>
            </template>
          </a-dropdown>
        </div>
      </a-form>

      <div style="margin-top: 16px; text-align: right">
        <a-space>
          <a-button v-if="step > 0" @click="step--">{{ t('certs.wizard.prev') }}</a-button>
          <a-button v-if="step < 2" type="primary" @click="nextStep">{{ t('certs.wizard.next') }}</a-button>
          <a-button v-else type="primary" :loading="saving" @click="saveWizard">{{ t('certs.wizard.submit') }}</a-button>
        </a-space>
      </div>
    </a-modal>

    <!-- 快速创建 ACME 账户 -->
    <a-modal v-model:open="quickAcctOpen" :title="t('certs.acct.quickTitle')" :width="520" @ok="saveAcctThenUse">
      <a-form layout="vertical">
        <a-form-item :label="t('certs.acct.email')" required><a-input v-model:value="quickAcct.email" placeholder="you@example.com" /></a-form-item>
        <a-form-item :label="t('certs.acct.type')">
          <a-select v-model:value="quickAcct.type" :options="acctTypeOptions" />
        </a-form-item>
        <a-form-item v-if="quickAcct.type === 'custom'" :label="t('certs.acct.dirUrl')"><a-input v-model:value="quickAcct.dirUrl" /></a-form-item>
      </a-form>
    </a-modal>

    <!-- DNS 凭证 -->
    <a-modal v-model:open="credOpen" :title="t('certs.cred.title')" :width="560" @ok="saveCred">
      <a-form layout="vertical">
        <a-form-item :label="t('certs.cred.name')" required><a-input v-model:value="credForm.name" :placeholder="t('certs.cred.namePlaceholder')" /></a-form-item>
        <a-form-item :label="t('certs.cred.provider')" required>
          <div class="provider-grid">
            <div v-for="p in providers" :key="p.name" class="provider-card" :class="{ active: credForm.provider === p.name }" @click="credForm.provider = p.name; credForm.config = {}">
              <div class="provider-title">{{ p.title }}</div>
              <div class="provider-name">{{ p.name }}</div>
            </div>
          </div>
        </a-form-item>
        <a-form-item v-for="f in providerDef(credForm.provider)?.fields || []" :key="f.key" :label="f.title" :help="f.help">
          <a-input-password v-if="f.type === 'password'" v-model:value="credForm.config[f.key]" />
          <a-input v-else v-model:value="credForm.config[f.key]" />
        </a-form-item>
      </a-form>
    </a-modal>

    <!-- ACME 账户（账户与凭证 tab 用） -->
    <a-modal v-model:open="acctOpen" :title="t('certs.acct.title')" @ok="saveAcct">
      <a-form layout="vertical">
        <a-form-item :label="t('certs.acct.email')"><a-input v-model:value="editAcct.email" placeholder="you@example.com" /></a-form-item>
        <a-form-item :label="t('certs.acct.type')">
          <a-select v-model:value="editAcct.type" :options="acctTypeOptionsEdit" />
        </a-form-item>
        <a-form-item v-if="editAcct.type === 'custom'" :label="t('certs.acct.dirUrl')"><a-input v-model:value="editAcct.dirUrl" /></a-form-item>
        <a-form-item :label="t('certs.acct.keyPem')"><a-textarea v-model:value="editAcct.keyPem" :rows="4" /></a-form-item>
      </a-form>
    </a-modal>

    <!-- 证书内容查看 -->
    <a-modal v-model:open="certViewOpen" :title="certViewKind === 'key' ? t('certs.view.keyTitle') : t('certs.view.certTitle')" :footer="null" :width="760">
      <pre class="code-block" style="max-height: 420px">{{ certViewText }}</pre>
    </a-modal>

    <!-- 部署目标路径选择（本机文件浏览） -->
    <FileBrowserModal v-model:open="pickerOpen" mode="file" :title="t('certs.picker.title')" @picked="onPickedPath" />

    <!-- 任务运行日志（certd 式抽屉：历史 + 节点日志） -->
    <a-drawer v-model:open="runsOpen" :title="t('certs.runs.drawerTitle', { name: runsTask?.name || '' })" :width="760">
      <a-table :data-source="taskRuns" :columns="drawerRunCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 480 }">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'status'">
            <a-tag :color="runColor(record.status)">{{ runStatusText(record.status) }}</a-tag>
          </template>
          <template v-else-if="column.key === 'action'">
            <a-button size="small" @click="viewRun(record)">{{ t('certs.runs.viewLog') }}</a-button>
          </template>
        </template>
      </a-table>
      <div v-if="runLog" style="margin-top: 12px">
        <a-divider style="margin: 8px 0">{{ t('certs.runs.nodeLog', { id: viewRunId }) }}</a-divider>
        <pre ref="logBox" class="runlog">{{ runLog }}</pre>
      </div>
    </a-drawer>
  </a-card>
</template>

<script setup lang="ts">
import type { CertRun } from '../api/generated'
import { computed, nextTick, onActivated, ref, watch } from 'vue'
import { usePolling } from '../composables/usePolling'
import { message } from 'ant-design-vue'
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { get, getQuiet, post, del, wsTopic } from '../api'
import { fmtDateTime } from '../utils/format'
import { copyText } from '../utils/clipboard'
import { PlusOutlined } from '@ant-design/icons-vue'
import DomainInput from '../components/DomainInput.vue'
import FileBrowserModal from '../components/FileBrowserModal.vue'
import { terminalHosts } from '../features/hosts/hostList'

const router = useRouter()
const { t } = useI18n()

const fmtTime = (v: any) => (v ? fmtDateTime(v) : '-')

// 窄屏：宽表锁定最小宽度触发横向滚动，避免列被压扁换行；桌面保持自适应
const narrow = ref(window.matchMedia('(max-width: 767px)').matches)
const tab = ref('tasks')
const step = ref(0)
const wizOpen = ref(false)
const saving = ref(false)
const wiz = ref<any>({})

const infos = ref<any[]>([])
const tasks = ref<any[]>([])
const runs = ref<any[]>([])
const accounts = ref<any[]>([])
const credentials = ref<any[]>([])
const providers = ref<any[]>([])
const targets = ref<any[]>([])
// 可 SSH 主机清单（证书 SSH 部署 / 远程脚本目标的下拉数据源，来自 /api/hosts，已排除内置本机）
const sshHosts = ref<any[]>([])
const hostsLoading = ref(false)
const hostsError = ref('')

// 面板路径配置（/api/settings）：向导第 3 步显示证书真实落地路径用，加载失败回退默认值
const settings = ref<any>({})
const nginxPrefix = computed(() => settings.value?.nginxPrefix || '/etc/nginx')
const dataDir = computed(() => settings.value?.dataDir || '/data')

const quickAcctOpen = ref(false)
const quickAcct = ref<any>({})
const credOpen = ref(false)
const credForm = ref<any>({})
const acctOpen = ref(false)
const editAcct = ref<any>({})

const runsOpen = ref(false)
const runsTask = ref<any>(null)
const taskRuns = ref<any[]>([])
const runLog = ref('')
const viewRunId = ref(0)
const certViewOpen = ref(false)
const certViewText = ref('')
const certViewKind = ref('cert')

const taskCols = computed(() => [
  { title: t('certs.column.task'), dataIndex: 'name', key: 'name', width: 130 },
  { title: t('certs.column.domains'), key: 'domains' },
  { title: t('certs.column.challenge'), key: 'challenge', width: 90 },
  { title: t('certs.column.certStatus'), key: 'cert', width: 150 },
  { title: t('certs.column.targets'), key: 'targets', width: 220 },
  { title: t('certs.column.renew'), key: 'enabled', width: 90 },
  { title: t('certs.column.nextRun'), key: 'nextRunAt', width: 150 },
  { title: t('certs.column.actions'), key: 'action', width: 250 },
])
const infoCols = computed(() => [
  { title: t('certs.column.domains'), key: 'domains' },
  { title: t('certs.column.expiry'), dataIndex: 'notAfter', key: 'notAfter', width: 110, customRender: (o: any) => String(o.value).slice(0, 10) },
  { title: t('certs.column.daysLeft'), key: 'daysLeft', width: 100 },
  { title: t('certs.column.status'), key: 'status', width: 80 },
  { title: t('certs.column.path'), key: 'certPath', width: 280 },
  { title: t('certs.column.issuedAt'), dataIndex: 'issuedAt', key: 'issuedAt', width: 160, customRender: (o: any) => fmtTime(o.value) },
  { title: t('certs.column.actions'), key: 'action', width: 140 },
])
const runCols = computed(() => [
  { title: t('certs.column.id'), dataIndex: 'id', key: 'id', width: 70 },
  { title: t('certs.column.task'), dataIndex: 'taskId', key: 'taskId', width: 70 },
  { title: t('certs.column.status'), key: 'status', width: 90 },
  { title: t('certs.column.startedAt'), dataIndex: 'startedAt', key: 'startedAt', width: 160, customRender: (o: any) => fmtTime(o.value) },
  { title: t('certs.column.finishedAt'), dataIndex: 'finishedAt', key: 'finishedAt', width: 160, customRender: (o: any) => o.value ? fmtTime(o.value) : '-' },
  { title: t('certs.column.actions'), key: 'action', width: 80 },
])
const drawerRunCols = computed(() => [
  { title: t('certs.column.id'), dataIndex: 'id', key: 'id', width: 60 },
  { title: t('certs.column.status'), key: 'status', width: 90 },
  { title: t('certs.column.startedAt'), dataIndex: 'startedAt', key: 'startedAt', customRender: (o: any) => fmtTime(o.value) },
  { title: t('certs.column.actions'), key: 'action', width: 100 },
])
const acctCols = computed(() => [
  { title: t('certs.column.email'), dataIndex: 'email', key: 'email' },
  { title: t('certs.column.type'), dataIndex: 'type', key: 'type', width: 120 },
  { title: t('certs.column.actions'), key: 'action', width: 100 },
])
const credCols = computed(() => [
  { title: t('certs.column.name'), dataIndex: 'name', key: 'name', width: 180 },
  { title: t('certs.column.provider'), dataIndex: 'provider', key: 'provider' },
  { title: t('certs.column.actions'), key: 'action', width: 100 },
])
const stepItems = computed(() => [
  { title: t('certs.wizard.step.info') },
  { title: t('certs.wizard.step.challenge') },
  { title: t('certs.wizard.step.deploy') },
])

const acctOpts = computed(() => accounts.value.map(a => ({ label: t('certs.option.account', { email: a.email, type: a.type }), value: a.id })))
const credOpts = computed(() => credentials.value.map(c => ({ label: t('certs.option.credential', { name: c.name, provider: c.provider }), value: c.id })))
const targetOpts = computed(() => targets.value.map(tgt => ({ label: tgt.title, value: tgt.type })))
const acctTypeOptions = computed(() => [
  { label: t('certs.acct.leStagingQuick'), value: 'staging' },
  { label: t('certs.acct.leProd'), value: 'prod' },
  { label: t('certs.acct.customDir'), value: 'custom' },
])
const acctTypeOptionsEdit = computed(() => [
  { label: t('certs.acct.leStaging'), value: 'staging' },
  { label: t('certs.acct.leProd'), value: 'prod' },
  { label: t('certs.acct.customDir'), value: 'custom' },
])
const providerDef = (name: string) => providers.value.find(p => p.name === name)
const targetDef = (type: string) => targets.value.find(tgt => tgt.type === type)
const targetTitle = (type: string) => targets.value.find(tgt => tgt.type === type)?.title || type

const infoStatusText = (s: string) => s === 'active' ? t('certs.info.status.active') : s === 'expired' ? t('certs.info.status.expired') : s === 'revoked' ? t('certs.info.status.revoked') : s
const runStatusText = (s: string) => s === 'success' ? t('certs.runStatus.success') : s === 'error' ? t('certs.runStatus.error') : s === 'skip' ? t('certs.runStatus.skip') : s === 'running' ? t('certs.runStatus.running') : s

// 证书仓库路径模板：任务ID/运行ID 为目录命名口径，随语言说明
const deployRepoPath = computed(() =>
  `${dataDir.value}/certs/<${t('certs.wizard.taskId')}>/<${t('certs.wizard.runId')}>/fullchain.pem${t('certs.wizard.fileSeparator')}privkey.pem`)

// 证书主域名：优先第一个非通配符域名，用于远程证书路径默认值
const primaryDomain = computed(() => {
  const list = (wiz.value?.domains || []).map((d: any) => String(d).trim()).filter(Boolean)
  const normal = list.find((d: string) => !d.startsWith('*.'))
  return (normal || list[0] || '').replace(/^\*\./, '')
})

// 后端默认值里用 {domain} 占位，新建目标时替换成当前申请的主域名；
// 域名还没填时用 example.com 提示用户，后续修改域名会自动跟着换路径。
const fillDomain = (s: string) => String(s).replaceAll('{domain}', primaryDomain.value || 'example.com')

// 新建/切换部署目标时预填后端声明的默认值（如 SSH 证书路径、nginx -s reload），
// 字段直接可见，不需要用户猜默认值是什么。
const defaultTargetConfig = (type: string) => {
  const cfg: any = {}
  for (const f of targetDef(type)?.fields || []) {
    if (f.default) cfg[f.key] = fillDomain(f.default)
  }
  // 只有一台可用 SSH 主机时直接选中，避免用户以为下拉坏了
  if (type === 'ssh_upload' && sshHosts.value.length === 1) {
    cfg.hostId = String(sshHosts.value[0].id)
  }
  return cfg
}
const newTarget = (type: string) => ({ type, config: defaultTargetConfig(type) })

// nginx_site 目标卡片显示的落地路径域名：优先目标卡里填的域名，默认取证书主域名
const targetDomain = (dt: any) => dt.config?.domain || primaryDomain.value || t('certs.wizard.domainFallback')

// ---- 部署目标路径选择器（本机文件浏览） ----
const pickerOpen = ref(false)
const pickerCtx = ref<{ dt: any; key: string } | null>(null)
const openPicker = (dt: any, key: string) => {
  pickerCtx.value = { dt, key }
  pickerOpen.value = true
}
const onPickedPath = (path: string) => {
  if (pickerCtx.value) pickerCtx.value.dt.config[pickerCtx.value.key] = path
}
const copyPath = async (p: string) => {
  if (!p) return
  if (await copyText(p)) message.success(t('certs.toast.pathCopied'))
  else message.error(t('certs.toast.copyFailed'))
}

// 修改申请域名后，同步仍停留在旧域名默认值上的远程证书路径（手动改过的不动）
watch(primaryDomain, (newDomain, oldDomain) => {
  if (!newDomain || newDomain === oldDomain) return
  const oldExp = oldDomain || 'example.com'
  for (const dt of wiz.value?.deployTargets || []) {
    if (dt.type !== 'ssh_upload') continue
    for (const key of ['certPath', 'keyPath']) {
      const cur = dt.config?.[key]
      if (typeof cur !== 'string' || !cur) continue
      if (cur.includes('{domain}')) dt.config[key] = cur.replaceAll('{domain}', newDomain)
      else {
        const oldPath = `/etc/nginx/ssl/${oldExp}/`
        if (cur.includes(oldPath)) dt.config[key] = cur.replace(oldPath, `/etc/nginx/ssl/${newDomain}/`)
      }
    }
  }
})

// 动态字段下拉选项：optionsSource=hosts 时用已加载的 SSH 主机清单，否则用后端静态 options。
// value 统一用字符串 ID，保证提交到后端的 hostId 是 string（后端 anyToUint 也兼容数字）。
const fieldOptions = (f: any) => {
  if (f?.optionsSource === 'hosts') {
    return sshHosts.value.map((h: any) => ({
      label: t('certs.option.host', { name: h.name || h.host, endpoint: `${h.host}${h.port ? ':' + h.port : ''}${h.username ? ' · ' + h.username : ''}` }),
      value: String(h.id),
    }))
  }
  return f?.options || []
}
const fieldPlaceholder = (f: any) => {
  if (f?.optionsSource === 'hosts' && !sshHosts.value.length) {
    return hostsError.value ? t('certs.hosts.loadFailed') : t('certs.hosts.none')
  }
  return f?.default || t('certs.field.select', { title: f.title })
}

const refreshHosts = async () => {
  hostsLoading.value = true
  try {
    const list = await getQuiet<any[]>('/api/hosts')
    sshHosts.value = terminalHosts(list)
    hostsError.value = ''
  } catch {
    hostsError.value = t('certs.toast.hostsLoadFailed')
  } finally {
    hostsLoading.value = false
  }
}

// 只有一台主机时帮用户补选，已有选择绝不覆盖
const ensureHostSelection = () => {
  if (sshHosts.value.length !== 1) return
  const hostId = String(sshHosts.value[0].id)
  for (const dt of wiz.value?.deployTargets || []) {
    if (dt.type !== 'ssh_upload') continue
    if (!dt.config) dt.config = {}
    if (!dt.config.hostId) dt.config.hostId = hostId
  }
}

const goHosts = () => {
  wizOpen.value = false
  router.push('/hosts')
}
// 主机下拉支持按名称 / 地址 / 用户名模糊搜索
const filterHostOption = (input: string, option: any) =>
  String(option?.label ?? '').toLowerCase().includes(input.toLowerCase())
const runColor = (s: string) => s === 'success' ? 'green' : s === 'error' ? 'red' : s === 'skip' ? 'orange' : 'blue'

const parseDomains = (s: string) => { try { return JSON.parse(s) } catch { return [s] } }
const daysLeft = (r: any) => Math.max(0, Math.floor((new Date(r.notAfter).getTime() - Date.now()) / 86400000))

let loadSeq = 0
const loadAll = async () => {
  const seq = ++loadSeq
  // 核心 7 个接口互不依赖：并发拉取，首屏等待 ≈ 最慢一路，而不是七跳串行之和。
  // quiet + 末尾统一提示：并发失败逐条弹会一次刷多条 toast。
  // 第 8 路 /api/hosts 是部署目标下拉的辅助数据，失败静默（下拉为空，可去主机页添加），不计入失败提示。
  const [infosR, tasksR, runsR, acctsR, credsR, provR, targetsR, hostsR] = await Promise.allSettled([
    getQuiet<any[]>('/api/cert/infos'),
    getQuiet<any[]>('/api/cert/tasks'),
    getQuiet<any[]>('/api/cert/runs'),
    getQuiet<any[]>('/api/cert/accounts'),
    getQuiet<any[]>('/api/cert/credentials'),
    getQuiet<any[]>('/api/cert/dns-providers'),
    getQuiet<any[]>('/api/cert/targets'),
    getQuiet<any[]>('/api/hosts'),
  ])
  if (seq !== loadSeq) return // 期间已有更新的一轮加载，丢弃本轮旧结果
  if (infosR.status === 'fulfilled') infos.value = infosR.value || []
  if (tasksR.status === 'fulfilled') tasks.value = tasksR.value || []
  if (runsR.status === 'fulfilled') runs.value = runsR.value || []
  if (acctsR.status === 'fulfilled') accounts.value = acctsR.value || []
  if (credsR.status === 'fulfilled') credentials.value = credsR.value || []
  if (provR.status === 'fulfilled') providers.value = provR.value || []
  if (targetsR.status === 'fulfilled') targets.value = targetsR.value || []
  if (hostsR.status === 'fulfilled') {
    sshHosts.value = terminalHosts(hostsR.value)
    hostsError.value = ''
  } else if (!sshHosts.value.length) {
    hostsError.value = t('certs.toast.hostsLoadFailed')
  }
  const failed = [infosR, tasksR, runsR, acctsR, credsR, provR, targetsR].filter(r => r.status === 'rejected').length
  if (failed) message.error(t('certs.toast.dataLoadFailed', { failed }))
}

// ---- 向导 ----
const openWizard = (task?: any) => {
  if (task) {
    wiz.value = { ...task, deployTargets: JSON.parse(JSON.stringify(task.deployTargets || [])) }
  } else {
    wiz.value = {
      name: '', domains: [], challenge: 'http',
      acmeAccountId: accounts.value[0]?.id, dnsCredentialId: null,
      renewDays: 20, cronSpec: '0 3 * * *', enabled: true,
      deployTargets: [newTarget('nginx_site')],
    }
  }
  step.value = 0
  wizOpen.value = true
  // 每次打开都刷新主机清单：用户可能刚在「主机」页加完机器，不能依赖上次加载的旧列表
  refreshHosts().then(ensureHostSelection)
  // 第 3 步显示证书落地路径需要真实 dataDir/nginxPrefix，失败静默（前端有回退默认值）
  getQuiet<any>('/api/settings').then(s => { settings.value = s || {} }).catch(() => {})
}

const nextStep = async () => {
  if (step.value === 0) {
    if (!wiz.value.name || !wiz.value.domains?.length) { message.warning(t('certs.toast.nameRequired')); return }
    if (!wiz.value.acmeAccountId) { message.warning(t('certs.toast.accountRequired')); return }
  }
  if (step.value === 1 && wiz.value.challenge === 'dns' && !wiz.value.dnsCredentialId) {
    message.warning(t('certs.toast.credRequired')); return
  }
  step.value++
  if (step.value === 2) {
    // 进入部署步骤时再刷一次主机清单，并给唯一的 SSH 主机补上默认选择
    refreshHosts().then(ensureHostSelection)
  }
}

const saveWizard = async () => {
  // 提交前校验部署目标必填项（如 SSH 主机、脚本内容），避免等到签发执行才报错
  for (const dt of wiz.value.deployTargets || []) {
    const def = targetDef(dt.type)
    if (!def) continue
    for (const f of def.fields || []) {
      if (!f.required) continue
      const v = dt.config?.[f.key]
      if (v === undefined || v === null || String(v).trim() === '') {
        message.warning(t('certs.toast.targetFieldRequired', { target: def.title, field: f.title }))
        return
      }
    }
  }
  saving.value = true
  try {
    await post('/api/cert/tasks', wiz.value)
    message.success(t('certs.toast.taskSaved'))
    wizOpen.value = false
    loadAll()
  } finally { saving.value = false }
}

// ---- 任务操作 ----
const runTask = async (task: any) => {
  const r = await post<{ runId: number; error?: string }>(`/api/cert/tasks/${task.id}/run`, { force: false })
  if (r.error) { message.error(t('certs.toast.runFailed', { error: r.error })); return }
  message.success(t('certs.toast.runStarted'))
  // 后端异步执行：立即拿到 runId，先拉一次已有日志（覆盖提交瞬间的输出），随后由 WS 追加
  const replacing = !!trackedRun.value
  trackedRun.value = { runId: r.runId, taskId: task.id }
  viewRunId.value = r.runId
  if (!pageVisible.value) return
  // 首次启用由轮询立即补帧；切换到另一任务时 enabled 不变，需要显式刷新。
  if (replacing) void refreshRun().catch(() => { /* 等下一轮 */ })
  await openRuns(task)
}
const delTask = async (task: any) => { await del(`/api/cert/tasks/${task.id}`); loadAll() }

// ---- 运行日志抽屉 ----
const openRuns = async (task: any) => {
  runsTask.value = task
  runsOpen.value = true
  runLog.value = ''
  await loadTaskRuns(task)
}
// quiet=true：WS 日志帧 / 轮询收尾的自动刷新，失败不弹全局提示；用户点开抽屉用默认请求
let taskRunsSeq = 0
const loadTaskRuns = async (task: any, quiet = false) => {
  const seq = ++taskRunsSeq
  const request = quiet ? getQuiet : get
  try {
    const items = await request<CertRun[]>('/api/cert/runs', { taskId: task.id })
    if (seq === taskRunsSeq && runsTask.value?.id === task.id) taskRuns.value = items
  } catch { /* 手动请求由全局拦截器提示，自动刷新保留上次结果 */ }
}
const viewRun = async (r: any) => {
  viewRunId.value = r.id
  const d = await get<CertRun>(`/api/cert/runs/${r.id}`)
  runLog.value = d.log || t('certs.runs.noLog')
}

// 切走只暂停观察，保留运行编号；回到页面补齐漏掉的日志和终态。
const trackedRun = ref<{ runId: number; taskId: number }>()
let fetchingRun: number | undefined
const refreshRun = async () => {
  const run = trackedRun.value
  if (!run || fetchingRun === run.runId) return
  fetchingRun = run.runId
  try {
    const d = await getQuiet<CertRun>(`/api/cert/runs/${run.runId}`)
    if (!pageVisible.value || trackedRun.value !== run) return
    // 后端先广播，再落库。已显示的 WS 行不能被在途的旧快照截短。
    if (viewRunId.value === run.runId && d?.log && !runLog.value.startsWith(d.log)) runLog.value = d.log
    if (d?.status && d.status !== 'running') {
      trackedRun.value = undefined
      void loadAll()
      if (runsOpen.value && runsTask.value?.id === run.taskId) void loadTaskRuns(runsTask.value, true)
    }
  } finally {
    if (fetchingRun === run.runId) fetchingRun = undefined
  }
}
const pageVisible = usePolling(refreshRun, 2000, { enabled: () => !!trackedRun.value })

// ---- 账户 / 凭证 ----
const saveAcct = async (payload?: any) => {
  const r = await post<{ id: number }>('/api/cert/accounts', payload ?? editAcct.value)
  message.success(t('certs.toast.accountSaved'))
  acctOpen.value = false
  loadAll()
  return r
}
const saveAcctThenUse = async () => {
  const r = await saveAcct(quickAcct.value)
  quickAcctOpen.value = false
  if (r?.id) wiz.value.acmeAccountId = r.id
}
const delAcct = async (a: any) => { await del(`/api/cert/accounts/${a.id}`); loadAll() }
const openCred = () => {
  credForm.value = { name: '', provider: providers.value[0]?.name, config: {} }
  credOpen.value = true
}
const saveCred = async () => {
  const r = await post<{ id: number }>('/api/cert/credentials', credForm.value)
  message.success(t('certs.toast.credSaved'))
  credOpen.value = false
  loadAll()
  if (r?.id && wizOpen.value) wiz.value.dnsCredentialId = r.id
}
const delCred = async (c: any) => { await del(`/api/cert/credentials/${c.id}`); loadAll() }

// ---- 证书查看 ----
const viewCert = async (r: any, kind: string) => {
  certViewKind.value = kind
  certViewText.value = await get(`/api/cert/infos/${r.id}/file?kind=${kind}`)
  certViewOpen.value = true
}

const logBox = ref<HTMLElement | null>(null)
const scrollLogBottom = () => { nextTick(() => { const el = logBox.value; if (el) el.scrollTop = el.scrollHeight }) }
// 首次加载交给 onActivated（证书页在 MainLayout 的 keep-alive 白名单内，挂载后必触发激活）；
// 不再 mounted+activated 各拉一遍整套数据。
onActivated(loadAll)
watch(() => pageVisible.value && runsOpen.value, (visible, _, cleanup) => {
  if (!visible) return
  let refreshTimer: number | undefined
  const stop = wsTopic<{ type: string; runId: number; line: string }>('cert-run', m => {
    if (m.type !== 'log') return
    if (m.runId === viewRunId.value) {
      runLog.value += m.line + '\n'
      scrollLogBottom()
    }
    // 本页启动的任务已在打开抽屉和到达终态时刷新列表。其他来源的任务
    // （如自动续签）没有对应轮询，合并同一批日志引发的列表刷新。
    if (m.runId === trackedRun.value?.runId || refreshTimer !== undefined) return
    refreshTimer = window.setTimeout(() => {
      refreshTimer = undefined
      void loadTaskRuns(runsTask.value, true)
    }, 1000)
  })
  cleanup(() => { stop(); window.clearTimeout(refreshTimer) })
})
</script>

<style scoped>
.toolbar { display: flex; align-items: center; gap: 16px; margin-bottom: 16px; }
.dim { color: var(--color-slate); font-size: 12px; }
.mode-cards { display: flex; gap: 12px; }
.mode-card { flex: 1; border: 1px solid var(--border-card); border-radius: 8px; padding: 14px; cursor: pointer; transition: all var(--motion-fast); }
.mode-card.active { border-color: var(--color-corporate-blue); background: var(--bg-selected); }
.mode-title { font-weight: 600; margin-bottom: 6px; }
.mode-desc { font-size: 12px; color: var(--color-slate); line-height: 1.6; }
.provider-grid { display: grid; grid-template-columns: repeat(3, 1fr); gap: 8px; }
.provider-card { border: 1px solid var(--border-card); border-radius: 8px; padding: 10px; cursor: pointer; text-align: center; transition: all var(--motion-fast); }
.provider-card.active { border-color: var(--color-corporate-blue); background: var(--bg-selected); }
.provider-title { font-weight: 600; font-size: 13px; }
.provider-name { font-size: 11px; color: var(--color-slate); }
.target-card { border: 1px dashed var(--border-input); border-radius: 8px; padding: 12px; margin-bottom: 10px; }
.target-head { display: flex; justify-content: space-between; margin-bottom: 10px; }
/* nginx_site 目标的落地路径提示：用户据此在应用/站点配置里填证书位置 */
.ssl-paths { margin-top: 4px; padding: 8px 10px; background: var(--surface-canvas); border: 1px solid var(--border-card); border-radius: 6px; font-size: 12px; line-height: 1.9; color: var(--color-slate); word-break: break-all; }
.ssl-paths-title { font-weight: 600; }
.ssl-paths code { padding: 1px 4px; border-radius: 4px; background: var(--bg-selected); color: var(--color-corporate-blue); }
/* path 类型字段：输入框 + 浏览按钮贴合为一组 */
.path-input-group { display: flex; width: 100%; }
.path-input-group .ant-input { flex: 1; }
/* 证书仓库存储路径列：单行省略，点击复制 */
.path-cell { display: inline-block; max-width: 250px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; vertical-align: bottom; cursor: copy; }
/* 主机下拉的空状态：说明为什么为空，并给出刷新 / 去主机页的出口 */
.host-empty { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 8px; margin-top: 4px; font-size: 12px; line-height: 1.6; color: var(--color-slate); }
.host-empty span { flex: 1 1 100%; }
.runlog { max-height: 420px; overflow: auto; background: var(--surface-canvas); color: var(--color-ink); padding: 12px; font-size: 12px; white-space: pre-wrap; border: 1px solid var(--border-card); border-radius: 8px; font-family: ui-monospace, Consolas, monospace; }

@media (max-width: 767px) {
  /* 申请证书工具条：按钮独占一行，长说明换行显示 */
  .toolbar { flex-direction: column; align-items: stretch; gap: 8px; }
  .toolbar > .ant-btn { width: 100%; }
  /* 验证方式两张卡片改上下排列，说明可完整阅读 */
  .mode-cards { flex-direction: column; }
  .provider-grid { grid-template-columns: repeat(2, 1fr); }
  .target-card { padding: 10px; }
  .target-head { flex-wrap: wrap; gap: 8px; }
  .target-head :deep(.ant-select) { width: 100% !important; }
  .path-cell { max-width: 100%; }
  .ssl-paths { font-size: 11.5px; }
  .runlog { max-height: 280px; }
}
</style>
