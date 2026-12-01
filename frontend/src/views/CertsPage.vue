<template>
  <a-card size="small">
    <a-tabs v-model:activeKey="tab">
      <!-- ===== 证书任务（certd 式管线列表，默认页） ===== -->
      <a-tab-pane key="tasks" tab="证书任务">
        <div class="toolbar">
          <a-button type="primary" size="large" @click="openWizard()">
            <PlusOutlined /> 申请证书
          </a-button>
          <span class="dim">
            三步完成：申请信息 → 验证方式（HTTP-01 / DNS-01 通配符）→ 部署配置（签发后自动部署、按 cron 自动续期）
          </span>
        </div>
        <a-empty v-if="!tasks.length" description="还没有证书任务" style="margin: 48px 0">
          <a-button type="primary" @click="openWizard()">立即申请第一张证书</a-button>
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
              <a-tag v-if="!record.cert" color="default">未签发</a-tag>
              <a-tag v-else-if="record.cert.daysLeft <= 10" color="red">即将到期 · 剩 {{ record.cert.daysLeft }} 天</a-tag>
              <a-tag v-else-if="record.cert.daysLeft <= 30" color="orange">剩 {{ record.cert.daysLeft }} 天</a-tag>
              <a-tag v-else color="green">有效 · 剩 {{ record.cert.daysLeft }} 天</a-tag>
            </template>
            <template v-else-if="column.key === 'targets'">
              <a-tag v-for="(dt, i) in record.deployTargets" :key="i" color="geekblue">{{ targetTitle(dt.type) }}</a-tag>
              <span v-if="!record.deployTargets?.length" class="dim">仅保存仓库</span>
            </template>
            <template v-else-if="column.key === 'enabled'">
              <a-tag :color="record.enabled ? 'green' : 'default'">{{ record.enabled ? '自动续期' : '已停用' }}</a-tag>
            </template>
            <template v-else-if="column.key === 'nextRunAt'">
              <span v-if="record.nextRunAt">{{ fmtTime(record.nextRunAt) }}</span>
              <span v-else class="dim">-</span>
            </template>
            <template v-else-if="column.key === 'action'">
              <a-space>
                <a-button size="small" type="primary" ghost @click="runTask(record)">立即执行</a-button>
                <a-button size="small" @click="openRuns(record)">日志</a-button>
                <a-button size="small" @click="openWizard(record)">编辑</a-button>
                <a-popconfirm title="删除该任务？（已签发证书保留在仓库）" @confirm="delTask(record)">
                  <a-button size="small" danger>删除</a-button>
                </a-popconfirm>
              </a-space>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <!-- ===== 证书仓库 ===== -->
      <a-tab-pane key="infos" tab="证书仓库">
        <a-table :data-source="infos" :columns="infoCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 1000 }">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'domains'">
              <a-tag v-for="d in parseDomains(record.domains)" :key="d">{{ d }}</a-tag>
            </template>
            <template v-else-if="column.key === 'daysLeft'">
              <a-tag :color="daysLeft(record) <= 10 ? 'red' : daysLeft(record) <= 30 ? 'orange' : 'green'">剩 {{ daysLeft(record) }} 天</a-tag>
            </template>
            <template v-else-if="column.key === 'status'">
              <a-tag :color="record.status === 'active' ? 'green' : 'default'">{{ record.status }}</a-tag>
            </template>
            <template v-else-if="column.key === 'certPath'">
              <a-tooltip placement="topLeft">
                <template #title>
                  <div>证书：{{ record.certPath }}</div>
                  <div style="margin-top: 4px">私钥：{{ record.keyPath }}</div>
                </template>
                <span class="path-cell" @click="copyPath(record.certPath)">{{ record.certPath || '-' }}</span>
              </a-tooltip>
            </template>
            <template v-else-if="column.key === 'action'">
              <a-space>
                <a-button size="small" @click="viewCert(record, 'cert')">证书</a-button>
                <a-button size="small" @click="viewCert(record, 'key')">私钥</a-button>
              </a-space>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <!-- ===== 运行历史 ===== -->
      <a-tab-pane key="runs" tab="运行历史">
        <a-table :data-source="runs" :columns="runCols" size="small" row-key="id" :pagination="{ pageSize: 10 }" :scroll="{ x: 640 }">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'status'">
              <a-tag :color="runColor(record.status)">{{ record.status }}</a-tag>
            </template>
            <template v-else-if="column.key === 'action'">
              <a-button size="small" @click="viewRun(record)">日志</a-button>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <!-- ===== 账户与凭证 ===== -->
      <a-tab-pane key="accounts" tab="账户与凭证">
        <a-space direction="vertical" style="width: 100%">
          <a-card title="ACME 账户" size="small">
            <template #extra><a-button size="small" type="primary" @click="editAcct = { type: 'staging' }; acctOpen = true">添加账户</a-button></template>
            <a-table :data-source="accounts" :columns="acctCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 420 }">
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'action'">
                  <a-popconfirm title="删除该账户？" @confirm="delAcct(record)"><a-button size="small" danger>删除</a-button></a-popconfirm>
                </template>
              </template>
            </a-table>
          </a-card>
          <a-card title="DNS 提供商凭证" size="small">
            <template #extra><a-button size="small" type="primary" @click="openCred()">添加凭证</a-button></template>
            <a-table :data-source="credentials" :columns="credCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 380 }">
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'action'">
                  <a-popconfirm title="删除该凭证？" @confirm="delCred(record)"><a-button size="small" danger>删除</a-button></a-popconfirm>
                </template>
              </template>
            </a-table>
          </a-card>
        </a-space>
      </a-tab-pane>
    </a-tabs>

    <!-- ============ 申请证书向导（certd 式三步） ============ -->
    <a-modal v-model:open="wizOpen" title="申请证书" :width="800" :mask-closable="false" :footer="null">
      <a-steps :current="step" size="small" :responsive="false" style="margin: 8px 0 20px"
        :items="[{ title: '申请信息' }, { title: '验证方式' }, { title: '部署配置' }]" />
      <a-form layout="vertical" style="max-height: 52vh; overflow: auto; padding: 0 4px">
        <!-- Step 1 申请信息 -->
        <div v-show="step === 0">
          <a-form-item label="任务名称" required>
            <a-input v-model:value="wiz.name" placeholder="如：主站证书" />
          </a-form-item>
          <a-form-item label="域名（回车添加，支持通配符 *.example.com）" required>
            <DomainInput v-model="wiz.domains" placeholder="example.com（回车添加，支持逗号/空格分隔多段）" />
          </a-form-item>
          <a-row :gutter="8">
            <a-col :span="12">
              <a-form-item label="ACME 账户" required>
                <a-select v-model:value="wiz.acmeAccountId" :options="acctOpts" placeholder="选择账户" />
              </a-form-item>
              <a-button size="small" style="margin-top: -18px" @click="quickAcct = { type: 'staging' }; quickAcctOpen = true">
                没有账户？快速创建
              </a-button>
            </a-col>
            <a-col :span="12">
              <a-form-item label="续期提前天数">
                <a-input-number v-model:value="wiz.renewDays" :min="1" style="width: 100%" />
              </a-form-item>
            </a-col>
          </a-row>
          <a-row :gutter="8">
            <a-col :span="12">
              <a-form-item label="检查 Cron（每日自动检查到期并续期）">
                <a-input v-model:value="wiz.cronSpec" placeholder="0 3 * * *" />
              </a-form-item>
            </a-col>
            <a-col :span="12">
              <a-form-item label="自动续期">
                <a-switch v-model:checked="wiz.enabled" />
                <span class="dim" style="margin-left: 10px">未到期自动跳过（certd SkipWhenSucceed 策略）</span>
              </a-form-item>
            </a-col>
          </a-row>
        </div>

        <!-- Step 2 验证方式 -->
        <div v-show="step === 1">
          <a-form-item label="验证方式" required>
            <div class="mode-cards">
              <div class="mode-card" :class="{ active: wiz.challenge === 'http' }" @click="wiz.challenge = 'http'">
                <div class="mode-title">HTTP-01</div>
                <div class="mode-desc">nginx 已将 /.well-known/acme-challenge 转发到面板挑战端口，无需额外配置；不支持通配符</div>
              </div>
              <div class="mode-card" :class="{ active: wiz.challenge === 'dns' }" @click="wiz.challenge = 'dns'">
                <div class="mode-title">DNS-01</div>
                <div class="mode-desc">通过 DNS 提供商 API 添加 TXT 记录验证；支持通配符证书</div>
              </div>
            </div>
          </a-form-item>
          <template v-if="wiz.challenge === 'dns'">
            <a-form-item label="DNS 凭证（提供商 + API 密钥）" required>
              <a-select v-model:value="wiz.dnsCredentialId" :options="credOpts" placeholder="选择凭证" />
            </a-form-item>
            <a-button size="small" @click="openCred()">没有凭证？添加 DNS 凭证</a-button>
          </template>
          <template v-else>
            <a-alert type="info" show-icon
              message="HTTP-01 由 nginx 自动转发挑战请求，站点 conf 已内置转发规则，无需手动配置。"
              style="margin-top: 8px" />
          </template>
        </div>

        <!-- Step 3 部署配置 -->
        <div v-show="step === 2">
          <a-alert type="info" show-icon style="margin-bottom: 12px">
            <template #message>
              签发成功后并行执行以下部署目标（可多个）；不添加则证书仅保存到仓库（<code>{{ dataDir }}/certs/&lt;任务ID&gt;/&lt;运行ID&gt;/fullchain.pem、privkey.pem</code>）。
            </template>
          </a-alert>
          <div v-for="(dt, i) in wiz.deployTargets" :key="i" class="target-card">
            <div class="target-head">
              <a-select v-model:value="dt.type" style="width: 280px" :options="targetOpts" @change="dt.config = defaultTargetConfig(dt.type)" />
              <a-button size="small" danger @click="wiz.deployTargets.splice(i, 1)">移除</a-button>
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
                  <a-button @click="openPicker(dt, f.key)">浏览</a-button>
                </a-input-group>
                <a-input v-else v-model:value="dt.config[f.key]" :placeholder="f.default" />
                <div v-if="f.optionsSource === 'hosts' && !sshHosts.length" class="host-empty">
                  <span>{{ hostsError || '暂无可用的 SSH 主机：请先到「主机」页添加主机，且必须已配置 SSH 密码或私钥。内置「本机」不在此列，本机部署请选择上方「部署到本机 Nginx 站点」。' }}</span>
                  <a-button size="small" type="link" :loading="hostsLoading" @click="refreshHosts">刷新</a-button>
                  <a-button size="small" type="link" @click="goHosts">去添加主机</a-button>
                </div>
              </a-form-item>
            </a-form>
            <!-- 本机 Nginx 站点：显示签发后的实际落地路径，方便在应用/站点配置里直接引用 -->
            <div v-if="dt.type === 'nginx_site'" class="ssl-paths">
              <div class="ssl-paths-title">签发后写入本机路径（应用/站点配置可直接引用）：</div>
              <div><code>{{ nginxPrefix }}/ssl/{{ targetDomain(dt) }}/fullchain.pem</code>（证书，对应 ssl_certificate）</div>
              <div><code>{{ nginxPrefix }}/ssl/{{ targetDomain(dt) }}/privkey.pem</code>（私钥，对应 ssl_certificate_key）</div>
            </div>
          </div>
          <a-dropdown>
            <a-button style="width: 100%; border-style: dashed">
              <PlusOutlined /> 添加部署目标
            </a-button>
            <template #overlay>
              <a-menu>
                <a-menu-item v-for="t in targets" :key="t.type" @click="wiz.deployTargets.push(newTarget(t.type))">
                  {{ t.title }}
                </a-menu-item>
              </a-menu>
            </template>
          </a-dropdown>
        </div>
      </a-form>

      <div style="margin-top: 16px; text-align: right">
        <a-space>
          <a-button v-if="step > 0" @click="step--">上一步</a-button>
          <a-button v-if="step < 2" type="primary" @click="nextStep">下一步</a-button>
          <a-button v-else type="primary" :loading="saving" @click="saveWizard">提交任务</a-button>
        </a-space>
      </div>
    </a-modal>

    <!-- 快速创建 ACME 账户 -->
    <a-modal v-model:open="quickAcctOpen" title="快速创建 ACME 账户" :width="520" @ok="saveAcctThenUse">
      <a-form layout="vertical">
        <a-form-item label="邮箱" required><a-input v-model:value="quickAcct.email" placeholder="you@example.com" /></a-form-item>
        <a-form-item label="类型">
          <a-select v-model:value="quickAcct.type" :options="[{ label: 'Let\'s Encrypt 测试（staging，推荐先测试）', value: 'staging' }, { label: 'Let\'s Encrypt 生产', value: 'prod' }, { label: '自定义 ACME 目录', value: 'custom' }]" />
        </a-form-item>
        <a-form-item v-if="quickAcct.type === 'custom'" label="目录 URL"><a-input v-model:value="quickAcct.dirUrl" /></a-form-item>
      </a-form>
    </a-modal>

    <!-- DNS 凭证 -->
    <a-modal v-model:open="credOpen" title="添加 DNS 凭证" :width="560" @ok="saveCred">
      <a-form layout="vertical">
        <a-form-item label="凭证名称" required><a-input v-model:value="credForm.name" placeholder="我的 Cloudflare" /></a-form-item>
        <a-form-item label="DNS 提供商" required>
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
    <a-modal v-model:open="acctOpen" title="ACME 账户" @ok="saveAcct">
      <a-form layout="vertical">
        <a-form-item label="邮箱"><a-input v-model:value="editAcct.email" placeholder="you@example.com" /></a-form-item>
        <a-form-item label="类型">
          <a-select v-model:value="editAcct.type" :options="[{ label: 'Let\'s Encrypt 测试（staging）', value: 'staging' }, { label: 'Let\'s Encrypt 生产', value: 'prod' }, { label: '自定义 ACME 目录', value: 'custom' }]" />
        </a-form-item>
        <a-form-item v-if="editAcct.type === 'custom'" label="目录 URL"><a-input v-model:value="editAcct.dirUrl" /></a-form-item>
        <a-form-item label="私钥 PEM（留空自动生成）"><a-textarea v-model:value="editAcct.keyPem" :rows="4" /></a-form-item>
      </a-form>
    </a-modal>

    <!-- 证书内容查看 -->
    <a-modal v-model:open="certViewOpen" :title="certViewKind === 'key' ? '私钥（PEM）' : '证书（PEM）'" :footer="null" :width="760">
      <pre class="code-block" style="max-height: 420px">{{ certViewText }}</pre>
    </a-modal>

    <!-- 部署目标路径选择（本机文件浏览） -->
    <FileBrowserModal v-model:open="pickerOpen" mode="file" title="选择证书 / 私钥文件" @picked="onPickedPath" />

    <!-- 任务运行日志（certd 式抽屉：历史 + 节点日志） -->
    <a-drawer v-model:open="runsOpen" :title="'执行记录 · ' + (runsTask?.name || '')" :width="760">
      <a-table :data-source="taskRuns" :columns="drawerRunCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 480 }">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'status'">
            <a-tag :color="runColor(record.status)">{{ record.status }}</a-tag>
          </template>
          <template v-else-if="column.key === 'action'">
            <a-button size="small" @click="viewRun(record)">查看日志</a-button>
          </template>
        </template>
      </a-table>
      <div v-if="runLog" style="margin-top: 12px">
        <a-divider style="margin: 8px 0">节点日志 #{{ viewRunId }}</a-divider>
        <pre ref="logBox" class="runlog">{{ runLog }}</pre>
      </div>
    </a-drawer>
  </a-card>
</template>

<script setup lang="ts">
import { computed, nextTick, onActivated, onDeactivated, onUnmounted, ref, watch } from 'vue'
import { message } from 'ant-design-vue'
import { useRouter } from 'vue-router'
import { get, getQuiet, post, del, wsTopic, fmtTime } from '../api'
import { PlusOutlined } from '@ant-design/icons-vue'
import DomainInput from '../components/DomainInput.vue'
import FileBrowserModal from '../components/FileBrowserModal.vue'

const router = useRouter()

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
// 可 SSH 主机清单（证书 SSH 部署 / 远程脚本目标的下拉数据源，来自 /api/ssh/hosts，已排除内置本机）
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

const taskCols: any[] = [
  { title: '任务', dataIndex: 'name', key: 'name', width: 130 },
  { title: '域名', key: 'domains' },
  { title: '验证', key: 'challenge', width: 90 },
  { title: '证书状态', key: 'cert', width: 150 },
  { title: '部署目标', key: 'targets', width: 220 },
  { title: '续期', key: 'enabled', width: 90 },
  { title: '下次执行', key: 'nextRunAt', width: 150 },
  { title: '操作', key: 'action', width: 250 },
]
const infoCols = [
  { title: '域名', key: 'domains' },
  { title: '到期', dataIndex: 'notAfter', key: 'notAfter', width: 110, customRender: (o: any) => String(o.value).slice(0, 10) },
  { title: '剩余', key: 'daysLeft', width: 100 },
  { title: '状态', key: 'status', width: 80 },
  { title: '存储路径（点击复制）', key: 'certPath', width: 280 },
  { title: '签发时间', dataIndex: 'issuedAt', key: 'issuedAt', width: 160, customRender: (o: any) => fmtTime(o.value) },
  { title: '操作', key: 'action', width: 140 },
]
const runCols = [
  { title: 'ID', dataIndex: 'id', key: 'id', width: 70 },
  { title: '任务', dataIndex: 'taskId', key: 'taskId', width: 70 },
  { title: '状态', key: 'status', width: 90 },
  { title: '开始', dataIndex: 'startedAt', key: 'startedAt', width: 160, customRender: (o: any) => fmtTime(o.value) },
  { title: '结束', dataIndex: 'finishedAt', key: 'finishedAt', width: 160, customRender: (o: any) => o.value ? fmtTime(o.value) : '-' },
  { title: '操作', key: 'action', width: 80 },
]
const drawerRunCols: any[] = [
  { title: 'ID', dataIndex: 'id', key: 'id', width: 60 },
  { title: '状态', key: 'status', width: 90 },
  { title: '开始', dataIndex: 'startedAt', key: 'startedAt', customRender: (o: any) => fmtTime(o.value) },
  { title: '操作', key: 'action', width: 100 },
]
const acctCols = [
  { title: '邮箱', dataIndex: 'email', key: 'email' },
  { title: '类型', dataIndex: 'type', key: 'type', width: 120 },
  { title: '操作', key: 'action', width: 100 },
]
const credCols = [
  { title: '名称', dataIndex: 'name', key: 'name', width: 180 },
  { title: '提供商', dataIndex: 'provider', key: 'provider' },
  { title: '操作', key: 'action', width: 100 },
]

const acctOpts = computed(() => accounts.value.map(a => ({ label: `${a.email}（${a.type}）`, value: a.id })))
const credOpts = computed(() => credentials.value.map(c => ({ label: `${c.name}（${c.provider}）`, value: c.id })))
const targetOpts = computed(() => targets.value.map(t => ({ label: t.title, value: t.type })))

const providerDef = (name: string) => providers.value.find(p => p.name === name)
const targetDef = (type: string) => targets.value.find(t => t.type === type)
const targetTitle = (type: string) => targets.value.find(t => t.type === type)?.title || type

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
const targetDomain = (dt: any) => dt.config?.domain || primaryDomain.value || '证书主域名'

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
  try {
    await navigator.clipboard.writeText(p)
    message.success('路径已复制')
  } catch { message.error('复制失败，请手动选择复制') }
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
      label: `${h.name || h.host}（${h.host}${h.port ? ':' + h.port : ''}${h.username ? ' · ' + h.username : ''}）`,
      value: String(h.id),
    }))
  }
  return f?.options || []
}
const fieldPlaceholder = (f: any) => {
  if (f?.optionsSource === 'hosts' && !sshHosts.value.length) {
    return hostsError.value ? '主机列表加载失败' : '暂无可用的 SSH 主机'
  }
  return f?.default || ('请选择' + f.title)
}

const refreshHosts = async () => {
  hostsLoading.value = true
  try {
    const list = await getQuiet<any[]>('/api/ssh/hosts')
    sshHosts.value = Array.isArray(list) ? list : []
    hostsError.value = ''
  } catch {
    hostsError.value = 'SSH 主机列表加载失败，点击刷新重试'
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
  // 第 8 路 /api/ssh/hosts 是部署目标下拉的辅助数据，失败静默（下拉为空，可去主机页添加），不计入失败提示。
  const [infosR, tasksR, runsR, acctsR, credsR, provR, targetsR, hostsR] = await Promise.allSettled([
    getQuiet<any[]>('/api/cert/infos'),
    getQuiet<any[]>('/api/cert/tasks'),
    getQuiet<any[]>('/api/cert/runs'),
    getQuiet<any[]>('/api/cert/accounts'),
    getQuiet<any[]>('/api/cert/credentials'),
    getQuiet<any[]>('/api/cert/dns-providers'),
    getQuiet<any[]>('/api/cert/targets'),
    getQuiet<any[]>('/api/ssh/hosts'),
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
    sshHosts.value = hostsR.value || []
    hostsError.value = ''
  } else if (!sshHosts.value.length) {
    hostsError.value = 'SSH 主机列表加载失败，点击刷新重试'
  }
  const failed = [infosR, tasksR, runsR, acctsR, credsR, provR, targetsR].filter(r => r.status === 'rejected').length
  if (failed) message.error(`证书数据 ${failed} 项加载失败，请稍后重试`)
}

// ---- 向导 ----
const openWizard = (t?: any) => {
  if (t) {
    wiz.value = { ...t, deployTargets: JSON.parse(JSON.stringify(t.deployTargets || [])) }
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
    if (!wiz.value.name || !wiz.value.domains?.length) { message.warning('请填写任务名称与域名'); return }
    if (!wiz.value.acmeAccountId) { message.warning('请选择或快速创建 ACME 账户'); return }
  }
  if (step.value === 1 && wiz.value.challenge === 'dns' && !wiz.value.dnsCredentialId) {
    message.warning('DNS-01 需要选择 DNS 凭证'); return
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
        message.warning(`请完善部署目标「${def.title}」的「${f.title}」`)
        return
      }
    }
  }
  saving.value = true
  try {
    await post('/api/cert/tasks', wiz.value)
    message.success('任务已保存，可点击「立即执行」签发，或等待 cron 自动续期')
    wizOpen.value = false
    loadAll()
  } finally { saving.value = false }
}

// ---- 任务操作 ----
const runTask = async (t: any) => {
  const r = await post(`/api/cert/tasks/${t.id}/run`, { force: false })
  if (r.error) { message.error(`执行失败：${r.error}`); return }
  message.success('已开始执行，正在实时输出日志…')
  // 后端异步执行：立即拿到 runId，先拉一次已有日志（覆盖提交瞬间的输出），随后由 WS 追加
  await openRuns(t)
  viewRunId.value = r.runId
  try {
    const d = await get(`/api/cert/runs/${r.runId}`)
    runLog.value = d.log || ''
  } catch { /* 运行记录可能尚未可见，忽略 */ }
  watchRun(r.runId, t)
}
const delTask = async (t: any) => { await del(`/api/cert/tasks/${t.id}`); loadAll() }

// ---- 运行日志抽屉 ----
const openRuns = async (t: any) => {
  runsTask.value = t
  runsOpen.value = true
  runLog.value = ''
  await loadTaskRuns(t)
}
const loadTaskRuns = async (t: any) => {
  taskRuns.value = await get('/api/cert/runs', { taskId: t.id })
}
const viewRun = async (r: any) => {
  viewRunId.value = r.id
  const d = await get(`/api/cert/runs/${r.id}`)
  runLog.value = d.log || '(暂无日志)'
}

// 运行中轮询兜底：WS 断线/丢帧时按 runId 补齐日志；结束后停止轮询并刷新列表
let runPollTimer: any = null
const stopRunPoll = () => { if (runPollTimer) { clearInterval(runPollTimer); runPollTimer = null } }
const watchRun = (runId: number, t: any) => {
  stopRunPoll()
  runPollTimer = setInterval(async () => {
    try {
      const d = await get(`/api/cert/runs/${runId}`)
      if (viewRunId.value === runId && d?.log && d.log !== runLog.value) runLog.value = d.log
      if (d?.status && d.status !== 'running') {
        stopRunPoll()
        loadAll()
        if (runsOpen.value && runsTask.value?.id === t.id) loadTaskRuns(t)
      }
    } catch { stopRunPoll() }
  }, 2000)
}

// ---- 账户 / 凭证 ----
const saveAcct = async (payload?: any) => {
  const r = await post('/api/cert/accounts', payload ?? editAcct.value)
  message.success('账户已保存')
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
  const r = await post('/api/cert/credentials', credForm.value)
  message.success('凭证已保存')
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

let stopRunWs: (() => void) | null = null
const logBox = ref<HTMLElement | null>(null)
const scrollLogBottom = () => { nextTick(() => { const el = logBox.value; if (el) el.scrollTop = el.scrollHeight }) }
// 首次加载交给 onActivated（证书页在 MainLayout 的 keep-alive 白名单内，挂载后必触发激活）；
// 不再 mounted+activated 各拉一遍整套数据。
onActivated(() => {
  loadAll()
  stopRunWs = wsTopic('cert-run', (m) => {
    if (m.type === 'log') {
      if (m.runId === viewRunId.value) {
        runLog.value += m.line + '\n'
        scrollLogBottom()
      }
      if (runsOpen.value) loadTaskRuns(runsTask.value)
    }
  })
})
onDeactivated(() => { stopRunWs?.(); stopRunWs = null; stopRunPoll() })
onUnmounted(() => { stopRunWs?.(); stopRunPoll() })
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
