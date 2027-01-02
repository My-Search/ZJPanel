<template>
  <div class="hosts-page">
    <!-- 左：主机列表 -->
    <a-card size="small" class="list-card" :body-style="listBodyStyle">
      <div class="list-head">
        <div class="search-wrap">
          <a-input v-model:value="kw" class="host-search" :placeholder="t('hosts.list.searchPlaceholder')" allow-clear>
            <template #prefix><SearchOutlined class="search-icon" /></template>
          </a-input>
        </div>
        <div class="add-host-wrap">
          <a-dropdown>
            <a-button type="primary" block class="add-host-btn">
              <PlusOutlined /> {{ t('hosts.list.addHost') }}
            </a-button>
            <template #overlay>
              <a-menu @click="({ key }: any) => key === 'ssh' ? openAdd() : openRegister()">
                <a-menu-item key="ssh">{{ t('hosts.list.addViaSsh') }}</a-menu-item>
                <a-menu-item key="cmd">{{ t('hosts.list.addViaCommand') }}</a-menu-item>
              </a-menu>
            </template>
          </a-dropdown>
        </div>
        <a-button class="transfer-btn" @click="transferOpen = true">
          <SwapOutlined /> {{ t('hosts.list.transfer') }}
        </a-button>
        <a-button class="mesh-btn" :type="hostView === 'mesh' ? 'primary' : 'default'" @click="toggleMeshView">
          <ApartmentOutlined /> {{ t('hosts.list.mesh') }}
        </a-button>
      </div>
      <div class="list-body">
        <div
          v-for="h in filtered" :key="h.id"
          class="host-item" :class="{ active: h.id === current?.id }"
          @click="select(h, true)"
        >
          <div class="host-top">
            <span class="dot" :class="statusClass(h)" />
            <div class="host-name" :title="h.name">
              {{ h.name }}
              <a-tag v-if="h.local" class="mini-tag">{{ t('hosts.list.builtIn') }}</a-tag>
              <a-tag v-else-if="!h.claimed" class="mini-tag" color="orange">{{ t('hosts.list.unclaimed') }}</a-tag>
              <a-tag
                v-if="h.onPanelHost && !h.local" class="mini-tag"
                :color="h.browserReachable ? 'blue' : 'default'"
                :title="h.browserReachable ? t('hosts.list.panelHostBadgeTitle') : t('hosts.list.containerHostBadgeTitle')"
              >{{ h.browserReachable ? t('hosts.list.panelHost') : t('hosts.list.containerHost') }}</a-tag>
            </div>
            <div class="host-right">
              <a-tag v-if="h.online && ['stale', 'degraded'].includes(h.defenseStatus)" color="warning" class="mini-tag">{{ t('defense.healthAlert') }}</a-tag>
              <a-tag v-if="h.outdated" color="orange" class="mini-tag">{{ t('hosts.list.upgradable') }}</a-tag>
              <span v-else-if="h.agentVersion && !h.local" class="ver">{{ fmtVer(h.agentVersion) }}</span>
            </div>
          </div>
          <div class="host-addr mono" :title="addrText(h)">{{ addrText(h) }}</div>
          <div v-if="h.meshIp" class="host-mesh mono" :title="t('hosts.list.meshIpTitle')">
            <ApartmentOutlined /> {{ h.meshIp }}
          </div>
        </div>
        <a-empty v-if="!filtered.length" :image="simpleImage" :description="t('hosts.list.empty')" />
      </div>
    </a-card>

    <!-- 右：主机详情 / 组网视图 -->
    <a-card v-if="hostView === 'mesh'" size="small" class="detail-card mesh-detail" :body-style="{ padding: '16px 18px' }">
      <MeshPanel :active="true" :embedded="true" />
    </a-card>
    <a-card v-else size="small" class="detail-card" :body-style="{ padding: '0' }">
      <template v-if="current">
        <div class="detail-head">
          <div class="dh-left">
            <div class="dh-title">
              {{ current.name }}
              <span class="status-pill" :class="'sp-' + statusTone(current)">{{ statusText(current) }}</span>
              <span v-if="current.outdated" class="status-pill sp-warn">{{ t('hosts.list.agentBehind', { from: fmtVer(current.agentVersion), to: fmtVer(current.panelVersion) }) }}</span>
              <span
                v-if="current.onPanelHost && !current.local" class="status-pill"
                :class="current.browserReachable ? 'sp-info' : 'sp-off'"
                :title="current.browserReachable ? t('hosts.list.panelHostBadgeTitle') : t('hosts.list.containerHostBadgeTitle')"
              >{{ current.browserReachable ? t('hosts.list.panelHostPill') : t('hosts.list.containerHost') }}</span>
              <span v-if="current.meshIp" class="status-pill sp-info mesh-pill" :title="meshPillTitle(current)">
                <ApartmentOutlined /> {{ current.meshIp }}
              </span>
            </div>
            <div class="dh-sub">
              <span class="mono">{{ detailAddr }}</span>
              <template v-if="current.remoteIp"><span class="sep">|</span><span>{{ t('hosts.list.remoteIp') }} <span class="mono">{{ current.remoteIp }}</span></span></template>
              <template v-if="current.lastSeen"><span class="sep">|</span><span>{{ t('hosts.list.lastSeen', { time: fmtDateTime(current.lastSeen) }) }}</span></template>
            </div>
          </div>
          <a-space wrap class="dh-actions">
            <a-button class="pill-btn" v-if="!current.local" @click="testHost" :loading="testing"><LinkOutlined /> {{ t('hosts.list.testConnection') }}</a-button>
            <a-button v-if="canInstall" class="pill-btn" type="primary" :loading="installing" @click="installAgent">{{ t('hosts.list.installAgent') }}</a-button>
            <a-button v-if="current.online && !current.local && current.outdated && tab !== 'settings'" class="pill-btn" @click="upgradeAgent" :loading="upgrading"><ReloadOutlined /> {{ t('hosts.list.upgradeAgent') }}</a-button>
          </a-space>
        </div>

        <a-tabs :active-key="tab" size="small" class="detail-tabs" @update:activeKey="onHostTabChange">
          <a-tab-pane key="overview">
            <template #tab><DashboardOutlined /><span class="tab-text">{{ t('hosts.list.tabOverview') }}</span></template>
            <div class="pane">
              <a-alert
                v-if="current.local" type="info" show-icon
                :message="t('hosts.list.localHint')"
              />
              <div v-if="!current.local" class="metric-row">
                <MetricCard v-for="metric in metrics" :key="metric.label" :metric="metric" :loading="metricPhase === 'loading'" />
              </div>
              <div v-if="!current.local" class="overview-meta">
                <DataState v-if="metricPhase !== 'loading'" :phase="metricPhase" retry
                  :label="metricPhase === 'error' ? t('uiState.metricsError') : undefined" @retry="loadMetrics()" />
                <span>{{ t('hosts.overview.meta', { time: sample?.t ? fmtDateTime(sample.t) : t('hosts.overview.waitingReport') }) }}</span>
                <a-button type="link" size="small" class="trend-btn" @click="trendOpen = true">
                  <LineChartOutlined /> {{ t('hosts.overview.trend') }}
                </a-button>
              </div>

              <a-row :gutter="12" style="margin-top: 12px">
                <a-col :xs="24" :lg="14">
                  <a-card size="small" :title="t('hosts.overview.listeningPorts')" :body-style="{ padding: '0 8px 8px' }">
                    <a-table
                      :data-source="ports" :columns="portCols" row-key="key" size="small"
                      :scroll="narrow ? undefined : { x: 380 }"
                      :pagination="{ pageSize: 8, size: 'small' }" :locale="{ emptyText: t('hosts.overview.noPorts') }"
                    />
                  </a-card>
                </a-col>
                <a-col :xs="24" :lg="10">
                  <a-card size="small" title="Agent" style="height: 100%">
                    <a-descriptions :column="1" size="small">
                      <a-descriptions-item :label="t('common.status')">{{ statusText(current) }}</a-descriptions-item>
                      <a-descriptions-item :label="t('common.version')">{{ fmtVer(current.agentVersion) || '-' }}{{ t('hosts.overview.panelVersion', { ver: fmtVer(current.panelVersion) || '-' }) }}</a-descriptions-item>
                      <a-descriptions-item :label="t('hosts.overview.protocol')">{{ current.agentProto || '-' }}</a-descriptions-item>
                      <a-descriptions-item :label="t('hosts.overview.os')">{{ osText }}</a-descriptions-item>
                      <a-descriptions-item v-if="current.kernel" :label="t('hosts.overview.kernel')">{{ current.kernel }}</a-descriptions-item>
                      <a-descriptions-item v-if="current.deviceModel" :label="t('hosts.overview.deviceModel')">{{ current.deviceModel }}</a-descriptions-item>
                      <a-descriptions-item v-if="current.cpuModel" label="CPU">
                        {{ current.cpuModel }}<template v-if="current.cores">{{ t('hosts.overview.cores', { n: current.cores }) }}</template>
                      </a-descriptions-item>
                      <a-descriptions-item v-if="current.hostname" :label="t('hosts.overview.hostname')">{{ current.hostname }}</a-descriptions-item>
                      <a-descriptions-item :label="t('hosts.list.group')">{{ current.group || '-' }}</a-descriptions-item>
                      <a-descriptions-item :label="t('hosts.overview.lastHeartbeat')">{{ current.lastSeen ? fmtDateTime(current.lastSeen) : '-' }}</a-descriptions-item>
                    </a-descriptions>
                  </a-card>
                </a-col>
              </a-row>
            </div>
          </a-tab-pane>

          <a-tab-pane key="processes">
            <template #tab><ProfileOutlined /><span class="tab-text">{{ t('monitor.process.title') }}</span></template>
            <div class="pane">
              <ProcessTable
                :host-id="current.local ? undefined : current.id"
                :active="tab === 'processes'"
                :os="current.os"
                :refresh-ms="5000"
              />
            </div>
          </a-tab-pane>

          <a-tab-pane key="defense">
            <template #tab>
              <!-- 「防御」页签即子分区入口：直接点名称进概览，点右侧箭头展开其余分区的菜单 -->
              <span class="def-tab-label" data-testid="def-tab" @click.stop="goDefense('overview')">
                <SafetyCertificateOutlined />
                <span class="def-tab-line">
                  <span class="tab-text">{{ t('hosts.list.tabDefense') }}</span>
                  <a-tag v-if="defSectionLabel" class="def-tab-tag">{{ defSectionLabel }}</a-tag>
                  <a-dropdown v-model:open="defDropdownOpen" :trigger="['click']">
                    <span class="def-tab-caret" @click.stop><DownOutlined /></span>
                    <template #overlay>
                      <a-menu @click="onDefMenuClick">
                        <a-menu-item v-for="p in defMenuPages" :key="p.key" :data-section="p.key">{{ p.label }}</a-menu-item>
                      </a-menu>
                    </template>
                  </a-dropdown>
                </span>
              </span>
            </template>
            <div class="pane defense-pane">
              <a-alert
                v-if="!current.local && !defenseSupported" type="warning" show-icon
                :message="t('hosts.defense.unsupported')"
              />
              <a-alert
                v-else-if="!current.online || current.local" type="warning" show-icon
                :message="current.local ? t('hosts.defense.localNoAgent') : defenseOfflineMessage"
              >
                <template v-if="!current.local" #action>
                  <a-button size="small" :loading="agentChecking" @click="refreshAgentStatus">{{ t('hosts.list.refreshStatus') }}</a-button>
                </template>
              </a-alert>
              <a-alert
                v-else-if="current.outdated" type="warning" show-icon
                :message="t('hosts.defense.outdated', { from: fmtVer(current.agentVersion) || '-', to: fmtVer(current.panelVersion) })"
                style="margin-bottom: 12px"
              >
                <template #action>
                  <a-button size="small" type="primary" ghost :loading="upgrading" @click="upgradeAgent"><ReloadOutlined /> {{ t('hosts.list.upgradeAgent') }}</a-button>
                </template>
              </a-alert>

              <DefensePanel
                v-if="tab === 'defense' && !current.local" :key="`${current.id}:${current.group || ''}`"
                v-model:section="defenseSection"
                :host-id="current.id" :group="current.group || ''" :online="!!current.online && defenseSupported"
                :supported="defenseSupported" :honeypot-supported="honeypotSupported"
                @firewall="tab = 'firewall'"
              />
            </div>
          </a-tab-pane>

          <a-tab-pane key="firewall">
            <template #tab><SafetyOutlined /><span class="tab-text">{{ t('hosts.list.tabFirewall') }}</span></template>
            <div class="pane fw-pane">
              <HostFirewall
                v-if="firewallSupported"
                :host-id="current.id" :local="!!current.local" :online="!!current.online"
                :active="tab === 'firewall'"
              />
              <a-empty v-else :image="simpleImage" :description="t('hosts.defense.firewallUnsupported')" />
            </div>
          </a-tab-pane>

          <a-tab-pane key="portforward">
            <template #tab><SwapOutlined /><span class="tab-text">{{ t('hosts.list.tabPortForward') }}</span></template>
            <div class="pane">
              <HostPortForward
                v-if="portfwdSupported"
                :host-id="current.id" :local="!!current.local" :online="!!current.online"
                :active="tab === 'portforward'"
                @go-mesh="openMeshView"
              />
              <a-empty v-else :image="simpleImage">
                <template #description>
                  <div v-if="current.online && missingCaps.length">
                    {{ t('hosts.portForward.missingCaps', { caps: missingCaps.join(t('hosts.common.listSep')) }) }}
                  </div>
                  <div v-else>{{ t('hosts.portForward.unsupported') }}</div>
                </template>
                <a-button
                  v-if="current.online && !current.local" size="small" :loading="reinstalling"
                  @click="reinstallAgent"
                >
                  <SyncOutlined /> {{ t('hosts.list.reinstallAgent') }}
                </a-button>
              </a-empty>
            </div>
          </a-tab-pane>

          <a-tab-pane key="events">
            <template #tab><AlertOutlined /><span class="tab-text">{{ t('hosts.list.tabEvents') }}</span></template>
            <div class="pane">
              <a-table
                :data-source="events" :columns="eventCols" row-key="id" size="small"
                :pagination="false" :scroll="{ x: 560 }" :locale="{ emptyText: t('hosts.events.empty') }"
              >
                <template #bodyCell="{ column, record }">
                  <template v-if="column.key === 'time'">{{ fmtDateTime(record.time) }}</template>
                  <template v-else-if="column.key === 'severity'">
                    <a-tag :color="record.severity === 'critical' ? 'red' : record.severity === 'warn' ? 'orange' : 'blue'">
                      {{ record.severity === 'critical' ? t('hosts.events.critical') : record.severity === 'warn' ? t('hosts.events.warn') : t('hosts.events.info') }}
                    </a-tag>
                  </template>
                </template>
              </a-table>
            </div>
          </a-tab-pane>

          <a-tab-pane key="terminal">
            <template #tab><CodeOutlined /><span class="tab-text">{{ t('hosts.list.tabTerminal') }}</span></template>
            <div class="pane term-pane">
              <HostTerminal
                :host-id="current.local ? null : current.id"
                :local="current.local"
                :transport="useSshTerminal(current) ? 'ssh' : 'agent'"
                :os="current.os"
                :name="current.name"
                :active="tab === 'terminal'"
              />
            </div>
          </a-tab-pane>

          <a-tab-pane key="settings">
            <template #tab><SettingOutlined /><span class="tab-text">{{ t('hosts.list.tabSettings') }}</span></template>
            <div class="pane">
              <a-form layout="vertical" style="max-width: 720px">
                <a-row :gutter="12">
                  <a-col :xs="24" :sm="12"><a-form-item :label="t('common.name')"><a-input v-model:value="edit.name" /></a-form-item></a-col>
                  <a-col :xs="24" :sm="12"><a-form-item :label="t('hosts.list.group')"><a-input v-model:value="edit.group" :placeholder="t('hosts.list.groupPlaceholder')" /></a-form-item></a-col>
                </a-row>
                <a-form-item :label="t('hosts.list.panelHostLabel')">
                  <a-radio-group
                    :value="current.panelHostOverride ?? 0"
                    @change="(e: any) => setPanelHost(Number(e.target.value))"
                  >
                    <a-radio-button :value="0">{{ t('hosts.list.panelHostAuto') }}</a-radio-button>
                    <a-radio-button :value="1">{{ t('hosts.list.panelHostYes') }}</a-radio-button>
                    <a-radio-button :value="-1">{{ t('hosts.list.panelHostNo') }}</a-radio-button>
                  </a-radio-group>
                  <div class="hint">{{ t('hosts.list.panelHostHint') }}</div>
                </a-form-item>
                <a-form-item :label="t('hosts.list.panelUrlLabel')">
                  <a-input v-model:value="panelUrl" placeholder="https://panel.example.com" />
                  <div class="hint">{{ t('hosts.list.panelUrlHint') }}</div>
                </a-form-item>
                <a-space>
                  <a-button type="primary" :loading="saving" @click="saveHost">{{ t('common.save') }}</a-button>
                  <template v-if="!current.local && current.online">
                    <a-button v-if="current.outdated" :loading="upgrading" @click="upgradeAgent"><ReloadOutlined /> {{ t('hosts.list.upgradeAgent') }}</a-button>
                    <a-button v-else :loading="reinstalling" @click="reinstallAgent"><SyncOutlined /> {{ t('hosts.list.reinstallAgent') }}</a-button>
                  </template>
                  <a-button v-if="!current.local" @click="openRebind">{{ t('hosts.list.rebind') }}</a-button>
                  <a-popconfirm
                    v-if="!current.local" :title="t('hosts.list.uninstallConfirm')"
                    :ok-text="t('common.confirm')" :cancel-text="t('common.cancel')"
                    @confirm="uninstallAgent"
                  >
                    <a-button danger :disabled="!current.online">{{ t('hosts.list.uninstallAgent') }}</a-button>
                  </a-popconfirm>
                  <a-popconfirm v-if="!current.local" :title="t('hosts.list.removeConfirm')" :ok-text="t('common.delete')" :cancel-text="t('common.cancel')" @confirm="removeHost">
                    <a-button danger type="text" :disabled="current.online">{{ t('hosts.list.removeRecord') }}</a-button>
                  </a-popconfirm>
                </a-space>
                <div v-if="!current.local && current.online" class="hint">
                  {{ current.outdated ? t('hosts.list.upgradeHint') : t('hosts.list.latestHint') }}
                </div>
                <div v-if="!current.local" class="hint">
                  {{ t('hosts.list.rebindHint') }}
                </div>
              </a-form>
            </div>
          </a-tab-pane>
        </a-tabs>
      </template>
      <a-empty v-else :description="narrow ? t('hosts.list.selectHostMobile') : t('hosts.list.selectHost')" style="padding: 80px 0">
        <a-button @click="$router.push('/terminal')"><CodeOutlined /> {{ t('hosts.terminal.fullTerminal') }}</a-button>
      </a-empty>
    </a-card>

    <!-- 添加主机：与终端页共用同一个弹框组件 -->
    <HostEditorModal v-model:open="addOpen" @saved="onHostSaved" />

    <!-- 命令安装 -->
    <a-modal v-model:open="regOpen" :title="t('hosts.list.cmdInstallTitle')" :footer="null" :width="narrow ? '94vw' : 720">
      <a-form layout="vertical">
        <a-row :gutter="12">
          <a-col :xs="24" :sm="12"><a-form-item :label="t('hosts.list.nameOptional')"><a-input v-model:value="reg.name" /></a-form-item></a-col>
          <a-col :xs="24" :sm="12"><a-form-item :label="t('hosts.list.groupOptional')"><a-input v-model:value="reg.group" /></a-form-item></a-col>
        </a-row>
        <a-form-item :label="t('hosts.list.panelUrlLabel')">
          <a-input v-model:value="reg.panelUrl" :placeholder="defaultPanelUrl" />
        </a-form-item>
        <a-button type="primary" :loading="regLoading" @click="genCommand">{{ t('hosts.list.genCommand') }}</a-button>
        <InstallCommandBox
          v-if="regReady" v-model:active-key="regOS"
          :commands="regCommands" :script-url="regScriptUrl" :ps-script-url="regPsScriptUrl"
        >
          <a-button size="small" type="link" @click="regOpen = false; load()">{{ t('hosts.list.doneWaitCallback') }}</a-button>
        </InstallCommandBox>
      </a-form>
    </a-modal>

    <!-- 换绑：同一条主机记录改由另一台机器接管 -->
    <a-modal v-model:open="rebindOpen" :title="t('hosts.list.rebindTitle')" :footer="null" :width="narrow ? '94vw' : 720">
      <a-alert type="warning" show-icon :message="t('hosts.list.rebindAlert', { name: rebindHostName })">
        <template #description>
          <ul class="rebind-tips">
            <li>{{ t('hosts.list.rebindTip1') }}</li>
            <li>{{ t('hosts.list.rebindTip2') }}</li>
            <li>{{ t('hosts.list.rebindTip3') }}</li>
            <li>{{ t('hosts.list.rebindTip4') }}</li>
          </ul>
        </template>
      </a-alert>
      <a-form layout="vertical" style="margin-top: 14px">
        <a-form-item :label="t('hosts.list.rebindPanelUrl')">
          <a-input v-model:value="rebindPanelUrl" :placeholder="defaultPanelUrl" />
        </a-form-item>
        <a-button type="primary" :loading="rebindLoading" @click="genRebind">{{ t('hosts.list.genRebindCommand') }}</a-button>
        <InstallCommandBox
          v-if="rebindReady" v-model:active-key="rebindOS"
          :commands="rebindCommands" :script-url="rebindScriptUrl" :ps-script-url="rebindPsScriptUrl"
        >
          <a-button size="small" type="link" @click="rebindOpen = false; load()">{{ t('hosts.list.rebindDoneTip') }}</a-button>
        </InstallCommandBox>
      </a-form>
    </a-modal>

    <!-- 安装输出 -->
    <a-modal v-model:open="outOpen" :title="t('hosts.list.installOutput')" :footer="null" :width="narrow ? '94vw' : 760">
      <pre class="out-box mono">{{ output }}</pre>
    </a-modal>

    <!-- 跨主机文件传输（面板中转，不开入站端口） -->
    <HostTransfer v-model:open="transferOpen" :hosts="hosts" @changed="load" />
    <!-- 走势监控：最近 15 分钟历史采样（_host_metric_samples） -->
    <HostTrendModal v-model:open="trendOpen" :host-id="current?.id" :host-name="current?.name" />
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { Empty, message } from 'ant-design-vue'
import {
  PlusOutlined, LinkOutlined, ReloadOutlined, SyncOutlined, SearchOutlined,
  DashboardOutlined, SafetyCertificateOutlined, SafetyOutlined, SwapOutlined, AlertOutlined,
  CodeOutlined, SettingOutlined, DownOutlined,
  ApartmentOutlined,
  ProfileOutlined, LineChartOutlined,
} from '@ant-design/icons-vue'
import HostTerminal from '../components/HostTerminal.vue'
import DefensePanel from '../features/defense/DefensePanel.vue'
import { defenseSections, type DefenseSection } from '../features/defense/types'
import HostFirewall from '../components/HostFirewall.vue'
import HostPortForward from '../components/HostPortForward.vue'
import HostTransfer from '../components/HostTransfer.vue'
import InstallCommandBox from '../components/InstallCommandBox.vue'
import ProcessTable from '../components/ProcessTable.vue'
import HostTrendModal from '../components/HostTrendModal.vue'
import HostEditorModal from '../features/hosts/HostEditorModal.vue'
import MeshPanel from './MeshPage.vue'
import { usePolling } from '../composables/usePolling'
import { getQuiet, post, del, wsTopic } from '../api'
import { hostApi, type Host } from '../api/resources'
import { useHostMetrics } from '../features/hosts/useHostMetrics'
import DataState from '../shared/ui/DataState.vue'
import MetricCard from '../shared/ui/MetricCard.vue'
import { fmtDateTime, fmtVer } from '../utils/format'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'

const { t } = useI18n()
const simpleImage = Empty.PRESENTED_IMAGE_SIMPLE

// meshPillTitle 组网地址的说明：开了隧道才能 ping 通，否则只是转发目标标识。
// 直接写在 tooltip 里，避免用户 ping 不通时以为是故障。
const meshPillTitle = (h: any) => {
  if (!h) return ''
  if (h.tunnelStatus === 'up') return t('hosts.mesh.tunnelUp', { ip: h.meshIp })
  if (h.tunnelEnabled) return t('hosts.mesh.tunnelPending', { ip: h.meshIp, reason: h.tunnelError || h.tunnelStatus || t('hosts.mesh.waitAgent') })
  return t('hosts.mesh.noTunnel', { ip: h.meshIp })
}

// 终端通道：没有 SSH 凭据一律走 Agent 交互终端。
// Windows 主机默认不开 SSH 服务，Agent 在线时优先 ConPTY（更可靠）；
// 只有 Windows + Agent 不在线时才退回用户自己填的 SSH 凭据。
const useSshTerminal = (h: any) => {
  if (!h || h.local) return false
  // Agent 在线时优先走 Agent 终端（不依赖 SSH 密码/密钥，主机改密码或换密钥后仍可用）；
  // Agent 离线时才优先 SSH（后端 CreatePreferred 也会做同样的优选与回退兜底）。
  if (h.online) return false
  return h.authType === 'password' || h.authType === 'key'
}

const hosts = ref<Host[]>([])
const current = ref<any>(null)
const kw = ref('')
const tab = ref('overview')
const trendOpen = ref(false)
// 刷新/从菜单返回时回到上次的主机与标签：终端会话按主机常驻，恢复后直接 attach
const HOST_KEY = 'zj.hosts.current'
const TAB_KEY = 'zj.hosts.tab'
const TABS = ['overview', 'defense', 'firewall', 'portforward', 'events', 'terminal', 'settings']
const { sample, phase: metricPhase, metrics, ports, loadMetrics } = useHostMetrics(() => current.value)
const events = ref<any[]>([])
const installing = ref(false)
const upgrading = ref(false)
const reinstalling = ref(false)
const testing = ref(false)
const saving = ref(false)
const output = ref('')
const outOpen = ref(false)
const transferOpen = ref(false)
// 组网视图并入主机页：右侧详情区在「单机详情」与「组网总览」间切换。
const route = useRoute()
const router = useRouter()
const hostView = ref<'host' | 'mesh'>(route.hash === '#mesh' ? 'mesh' : 'host')
// hash 与视图状态双向同步：端口转发 Tab 的「在组网中管理」、顶部按钮、
// 浏览器前进/后退都能落到正确右栏，而不是只靠挂载时读一次 hash。
const setHostView = (v: 'host' | 'mesh') => {
  hostView.value = v
  const hash = v === 'mesh' ? '#mesh' : ''
  if (route.hash !== hash) router.replace({ hash })
}
const openMeshView = () => setHostView('mesh')
const toggleMeshView = () => setHostView(hostView.value === 'mesh' ? 'host' : 'mesh')
watch(() => route.hash, (h) => {
  if (h === '#mesh') hostView.value = 'mesh'
  else if (hostView.value === 'mesh') hostView.value = 'host'
})

// 用户主动点选主机时回到单机详情；#mesh 进入后不被首次加载的默认选中踢回。
let skipNextHostWatch = route.hash === '#mesh'
watch(() => current.value?.id, () => {
  if (skipNextHostWatch) { skipNextHostWatch = false; return }
  setHostView('host')
})

const addOpen = ref(false)
const edit = reactive<any>({ name: '', group: '' })
const panelUrl = ref('')

const regOpen = ref(false)
const regLoading = ref(false)
const reg = reactive<any>({ name: '', group: '', panelUrl: '' })
const regReady = ref(false)
const regCommands = ref<Record<string, string>>({})
const regOS = ref('linux')
const regScriptUrl = ref('')
const regPsScriptUrl = ref('')

// 换绑：同一条主机记录改由另一台机器接管（保留组网/转发/防火墙等管理态）。
const rebindOpen = ref(false)
const rebindLoading = ref(false)
const rebindHostId = ref(0)
const rebindHostName = ref('')
const rebindPanelUrl = ref('')
const rebindReady = ref(false)
const rebindCommands = ref<Record<string, string>>({})
const rebindOS = ref('linux')
const rebindScriptUrl = ref('')
const rebindPsScriptUrl = ref('')

const defaultPanelUrl = `${location.protocol}//${location.host}`

const filtered = computed(() => {
  const q = kw.value.trim().toLowerCase()
  if (!q) return hosts.value
  return hosts.value.filter(h => [h.name, h.host, h.group].some(v => String(v || '').toLowerCase().includes(q)))
})

const canInstall = computed(() => current.value && !current.value.local && !current.value.online && current.value.agentStatus !== 'online')

// 能力位：新 Agent 上报 caps；旧 Linux Agent 无 caps，按 legacy 能力兜底。
const capsOf = (h: any) => String(h?.caps || '').split(',').map(s => s.trim()).filter(Boolean)
const hostOS = (h: any) => String(h?.os || h?.osArch || '').split('/')[0].toLowerCase()
const legacyLinux = (h: any) => capsOf(h).length === 0 && (hostOS(h) === 'linux' || hostOS(h) === '')
const defenseSupported = computed(() => !!current.value && !current.value.local &&
  capsOf(current.value).includes('defense_v2'))
const honeypotSupported = computed(() => !!current.value && !current.value.local && capsOf(current.value).includes('honeypot'))
const firewallSupported = computed(() => !!current.value && !current.value.local &&
  (capsOf(current.value).includes('firewall') || legacyLinux(current.value)))
const portfwdSupported = computed(() => !!current.value && !current.value.local &&
  (capsOf(current.value).includes('portfwd') || legacyLinux(current.value)))

// ---- 「防御」下拉页签：点名称直接进概览（默认页），点箭头展开其它子分区；当前子分区以 tag 跟在名称后 ----
const defenseSection = ref<DefenseSection>('overview')
const defDropdownOpen = ref(false)
const defensePages = computed(() => defenseSections
  .filter(s => s !== 'honeypot' || honeypotSupported.value)
  .map(key => ({ key, label: t(`defense.tabs.${key}`) })))
// 下拉只列可切换的其它子分区，当前子分区不出现；选完收起菜单
const defMenuPages = computed(() => defensePages.value.filter(p => p.key !== defenseSection.value))
const defSectionLabel = computed(() => defenseSection.value === 'overview' ? '' : t(`defense.tabs.${defenseSection.value}`))
const goDefense = (target: DefenseSection) => {
  defenseSection.value = target
  defDropdownOpen.value = false
  tab.value = 'defense'
}
const onDefMenuClick = ({ key }: { key: string | number }) => {
  const target = defensePages.value.find(p => p.key === key)?.key
  if (target) goDefense(target)
}
const onHostTabChange = (k: string | number) => {
  const key = String(k)
  // 直接点「防御」页签（非箭头区域的原生点击）按默认进概览
  if (key === 'defense') defenseSection.value = 'overview'
  tab.value = key
}
// Agent 不支持蜜罐时回落概览，避免停留在已不可用的分区
watch(honeypotSupported, ok => { if (!ok && defenseSection.value === 'honeypot') defenseSection.value = 'overview' })
// 缺能力位：Agent 在线但没上报 portfwd/shell（典型是升级前面板时装的旧 Agent）。
// 这种情况「重新安装 Agent」就能修好，UI 要明确给入口，而不是只说「当前系统暂不支持」。
const missingCaps = computed(() => {
  const h = current.value
  if (!h || h.local || !h.online) return [] as string[]
  const caps = capsOf(h)
  if (!caps.length) return [] as string[] // 无 caps = 旧 Linux Agent，按 legacy 兜底
  const out: string[] = []
  if (!caps.includes('portfwd')) out.push(t('hosts.list.capPortForward'))
  if (!caps.includes('shell')) out.push(t('hosts.list.capShell'))
  return out
})
const osText = computed(() => {
  const h = current.value
  if (!h) return '-'
  const parts: string[] = []
  if (h.osName) parts.push(h.osName)
  if (h.osVersion) parts.push(h.osVersion)
  if (h.osArch) parts.push(h.osArch)
  return parts.join(' · ') || '-'
})

const statusClass = (h: any) => h.local ? 'dot-local' : h.online ? 'dot-on' : h.agentStatus === 'pending' ? 'dot-pending' : h.agentStatus === 'uninstalled' ? 'dot-off' : 'dot-off'
const statusText = (h: any) => h.local || h.agentStatus === 'local'
  ? t('hosts.list.builtIn')
  : h.online
    ? t('hosts.list.statusOnline')
    : h.agentStatus === 'pending'
      ? t('hosts.list.statusPending')
      : h.agentStatus === 'uninstalled'
        ? t('hosts.list.statusUninstalled')
        : h.agentStatus === 'none' || !h.agentStatus
          ? t('hosts.list.statusNotInstalled')
          : t('hosts.list.statusOffline')
const statusTone = (h: any) => h.local ? 'info' : h.online ? 'ok' : h.agentStatus === 'pending' ? 'warn' : 'off'

// 主机地址展示：SSH 主机显示 user@host:port；命令安装（无 SSH 地址）显示 Agent 回连上报的
// hostname 与回连 IP，而不是永远一句「待回连，地址未上报」——Windows 命令安装的主机从来
// 没有 host 字段，用户因此以为 Agent 没连上。
const addrText = (h: any) => {
  if (h.local) return t('hosts.list.statusPanelMachine')
  if (h.host) return `${h.username ? h.username + '@' : ''}${h.host}${h.port ? ':' + h.port : ''}`
  const parts: string[] = []
  if (h.hostname) parts.push(h.hostname)
  if (h.remoteIp) parts.push(h.remoteIp)
  if (parts.length) return parts.join(' · ')
  return h.agentStatus === 'pending' ? t('hosts.list.addrWaitAgent') : t('hosts.list.addrNotReported')
}
// 详情页头部地址：内置主机是容器内 127.0.0.1，其余优先 SSH 地址，其次 Agent 上报的机器名/IP
const detailAddr = computed(() => {
  const h = current.value
  if (!h) return ''
  if (h.local) return t('hosts.list.localAddr')
  if (h.host) return `${h.username ? h.username + '@' : ''}${h.host}${h.port ? ':' + h.port : ''}`
  if (h.hostname) return h.hostname + (h.remoteIp ? ' · ' + h.remoteIp : '')
  return t('hosts.list.waitAgentAddr')
})
// 防御页离线提示：最后心跳存在时把时间一并说明，避免用户以为页面卡在旧的在线态
const defenseOfflineMessage = computed(() => current.value?.lastSeen
  ? t('hosts.defense.needOnlineLastSeen', { time: fmtDateTime(current.value.lastSeen) })
  : t('hosts.defense.needOnline'))

const portCols = computed(() => [
  { title: t('hosts.overview.colProto'), dataIndex: 'proto', key: 'proto', width: 70 },
  { title: t('hosts.overview.colAddr'), dataIndex: 'addr', key: 'addr', width: 140 },
  { title: t('hosts.overview.colPort'), dataIndex: 'port', key: 'port', width: 80 },
])
const eventCols = computed(() => [
  { title: t('common.time'), key: 'time', width: 160 },
  { title: t('hosts.events.severity'), key: 'severity', width: 80 },
  { title: t('common.type'), dataIndex: 'kind', key: 'kind', width: 160 },
  { title: t('common.details'), dataIndex: 'detail', key: 'detail', ellipsis: true },
])
// quiet=true：5s 轮询 / host-event 自动刷新 / 后台回补用，失败静默（getQuiet）；
// 用户操作触发的刷新保持默认请求，失败有全局提示。
const load = async (quiet = false) => {
  if (quiet && !pageVisible.value) return
  const raw = await hostApi.list(quiet)
  // 列表请求返回时页面可能已缓存，不能再通过默认选中主机触发整套详情请求。
  if (!pageVisible.value) return
  // 内置的「本机」不在列表展示，本地 Shell 从完整终端打开。
  // 本机蜜罐在「蜜罐」页单独管理，记录本身保留（插件/AI 仍可用）。
  const list = raw.filter(h => !h.local)
  hosts.value = list
  if (!current.value || current.value.local) {
    const savedId = Number(localStorage.getItem(HOST_KEY))
    const saved = list.find(x => x.id === savedId)
    if (saved || list.length) {
      const detail = select(saved || list[0])
      const savedTab = localStorage.getItem(TAB_KEY) || ''
      if (saved && TABS.includes(savedTab)) tab.value = savedTab
      await detail // 详情慢于 5 秒时，轮询也要等待本次初始化完成
    } else {
      current.value = null
      localStorage.removeItem(HOST_KEY)
    }
  } else {
    const h = list.find(x => x.id === current.value.id)
    if (h) current.value = h
  }
}

const agentChecking = ref(false)
// 手动刷新一次主机列表与指标，避免防御页停留在旧的在线态
const refreshAgentStatus = async () => {
  agentChecking.value = true
  try {
    await load(true)
    await loadMetrics()
    if (current.value) message.success(current.value.online ? t('hosts.list.agentOnline') : t('hosts.list.agentStillOffline'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('hosts.list.refreshFailed'))
  } finally {
    agentChecking.value = false
  }
}

const select = async (h: any, userClick = false) => {
  current.value = h
  localStorage.setItem(HOST_KEY, String(h.id))
  tab.value = 'overview'
  defenseSection.value = 'overview'
  trendOpen.value = false
  edit.name = h.name
  edit.group = h.group || ''
  await loadDetail()
  // 移动端：详情在主机胶囊下方，用户点选后自动滚到详情；首次进页面不滚，避免跳过主机列表
  if (narrow.value && userClick) {
    nextTick(() => document.querySelector('.detail-card')?.scrollIntoView({ behavior: 'smooth', block: 'start' }))
  }
}

const loadEvents = async () => {
  const hostId = current.value?.id
  if (!hostId) return
  try {
    const result = await getQuiet<any[]>(`/api/hosts/${hostId}/events?limit=50`)
    if (current.value?.id === hostId) events.value = result
  } catch { /* ignore */ }
}

const loadDetail = async () => {
  if (!current.value) return
  events.value = []
  await Promise.all([loadMetrics(true), loadEvents()])
}

// 首次选中由 select 加载详情。轮询和事件共用一轮刷新，事件撞上在途轮询时
// 只补一次，避免丢掉这段时间内新发生的上下线变化。
let refreshing = false
let eventPending = false
const refresh = async (withEvents = false, quiet = true) => {
  if (refreshing) { eventPending ||= withEvents; return }
  refreshing = true
  const id = current.value?.id
  try {
    try { await load(quiet) } catch { /* 首次错误由拦截器提示，后续静默重试 */ }
    if (!pageVisible.value || !id || current.value?.id !== id) return
    await Promise.all([
      loadMetrics(),
      withEvents && loadEvents(),
    ])
  } finally {
    refreshing = false
    if (eventPending && pageVisible.value) scheduleHostRefresh()
    eventPending = false
  }
}

// host-event 合并刷新：一次动作（装 Agent/同步端口转发）会连发多条事件，
// 逐条刷新会让列表、指标、事件三个请求成倍放大。600ms 内的连续事件只刷一次。
let hostEventTimer: any = null
const scheduleHostRefresh = () => {
  if (hostEventTimer) return
  hostEventTimer = setTimeout(() => {
    hostEventTimer = null
    if (pageVisible.value) void refresh(true)
  }, 600)
}

const testHost = async () => {
  testing.value = true
  try {
    const r = await post<any>(`/api/hosts/${current.value.id}/test`)
    message[r.ok ? 'success' : 'error'](r.ok ? t('hosts.list.sshOk') : (r.error || t('hosts.list.connectFailed')))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('hosts.list.connectFailed'))
  } finally { testing.value = false }
}

const installAgent = async () => {
  installing.value = true
  try {
    const r = await post<any>(`/api/hosts/${current.value.id}/agent/install`, { panelUrl: panelUrl.value || '' }, { timeout: 300000 })
    output.value = r.output || ''
    outOpen.value = true
    message.success(t('hosts.list.installStarted'))
    setTimeout(() => { void load(true) }, 3000) // 延迟补拉：后台自动刷新，失败静默
  } catch (e: any) {
    output.value = e?.response?.data?.output || ''
    outOpen.value = !!output.value
    message.error(e?.response?.data?.error || t('hosts.list.installFailed'))
  } finally { installing.value = false }
}

// 升级 Agent：后端要等 Agent 下载二进制、校验、切换、重启，正常 30s~3min。
// axios 全局 timeout 是 30s，沿用默认值会在 Agent 还没重启完时先判失败，
// 用户看到的就是「点了升级没反应 / 报超时」。这里显式放宽到 5 分钟，
// 并在下发后轮询版本变化确认结果，而不是只凭 HTTP 200 就说成功。
const upgradeAgent = async () => {
  if (!current.value) return
  const hostId = current.value.id
  const fromVer = current.value.agentVersion || ''
  upgrading.value = true
  try {
    const r = await post<any>(`/api/hosts/${hostId}/agent/upgrade`, undefined, { timeout: 300000 })
    output.value = r.output || t('hosts.list.upgradeDispatched')
    outOpen.value = true
    message.success(t('hosts.list.upgradeWaiting'))
    // Agent 会主动断开重连，回连时 hello 上报新版本；轮询到版本变化再提示，
    // 避免「提示成功但实际没升级」。最多等 90s，超时给出可操作的排查提示。
    void waitAgentVersion(hostId, fromVer)
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('hosts.list.upgradeFailed'))
  } finally { upgrading.value = false }
}

// waitAgentVersion 轮询主机版本，直到与升级前不同或超时。
const waitAgentVersion = async (hostId: number, fromVer: string) => {
  const deadline = Date.now() + 90000
  while (Date.now() < deadline) {
    await new Promise(r => setTimeout(r, 3000))
    try {
      const list = await getQuiet<any[]>('/api/hosts')
      const h = (list || []).find((x: any) => x.id === hostId)
      if (!h) return
      if (h.agentVersion && h.agentVersion !== fromVer) {
        message.success(t('hosts.list.upgradedTo', { ver: fmtVer(h.agentVersion) }))
        await load(true)
        return
      }
    } catch { /* 网络抖动继续等 */ }
  }
  message.warning(t('hosts.list.upgradeTimeout'), 8)
}

// 重新安装 Agent（已是最新版本时用）：SSH 主机走幂等注入脚本（校正配置 + 重装二进制 + 重启），
// 命令注册（无 SSH 地址）的主机退回 Agent 自更新，仅刷新二进制并重启。
const reinstallAgent = async () => {
  if (!current.value) return
  const id = current.value.id
  const hasSsh = !!current.value.host
  reinstalling.value = true
  try {
    // SSH 注入要走一次 SSH 会话 + 脚本下载，同样可能超过 30s 默认超时
    const r = hasSsh
      ? await post<any>(`/api/hosts/${id}/agent/install`, { panelUrl: panelUrl.value || '' }, { timeout: 300000 })
      : await post<any>(`/api/hosts/${id}/agent/upgrade`, undefined, { timeout: 300000 })
    output.value = r.output || t('hosts.list.reinstallDispatched')
    outOpen.value = true
    message.success(hasSsh ? t('hosts.list.reinstallStartedSsh') : t('hosts.list.reinstallStartedAgent'))
    setTimeout(() => { void load(true) }, 3000) // 延迟补拉：后台自动刷新，失败静默
  } catch (e: any) {
    output.value = e?.response?.data?.output || ''
    outOpen.value = !!output.value
    message.error(e?.response?.data?.error || t('hosts.list.reinstallFailed'))
  } finally { reinstalling.value = false }
}

const uninstallAgent = async () => {
  try {
    const r = await post<{ warning?: string }>(`/api/hosts/${current.value.id}/agent/uninstall`)
    if (r.warning) message.warning(r.warning, 6)
    else message.success(t('hosts.list.uninstalled'))
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('hosts.list.uninstallFailed'))
  }
}

const removeHost = async () => {
  try {
    await del(`/api/hosts/${current.value.id}`)
    message.success(t('hosts.common.deleted'))
    current.value = null
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.deleteFailed'))
  }
}

// 「面板定位」人工改判：0 自动、1 同机、-1 不同机。
// 结论决定 AI 能否用内置浏览器直连 127.0.0.1，保存后立即刷新列表。
const setPanelHost = async (override: number) => {
  if (!current.value) return
  try {
    const r = await post<any>(`/api/hosts/${current.value.id}/panel-host`, { override })
    current.value.panelHostOverride = override
    current.value.onPanelHost = r.onPanelHost
    current.value.browserReachable = r.browserReachable
    message.success(t('hosts.list.panelHostSaved'))
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  }
}

const saveHost = async () => {
  saving.value = true
  try {
    await post('/api/hosts', {
      id: current.value.id, name: edit.name, group: edit.group,
      host: current.value.host, port: current.value.port, username: current.value.username,
      authType: current.value.authType,
    })
    message.success(t('hosts.list.saved'))
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  } finally { saving.value = false }
}

const openAdd = () => { addOpen.value = true }
const onHostSaved = async (r: any) => {
  if (r?.browserReachable) message.info(t('hosts.list.addDetectedHost'), 6)
  await load()
}

const openRegister = () => {
  reg.name = ''
  reg.group = ''
  reg.panelUrl = ''
  regReady.value = false
  regCommands.value = {}
  regOS.value = 'linux'
  regScriptUrl.value = ''
  regPsScriptUrl.value = ''
  regOpen.value = true
}
const genCommand = async () => {
  regLoading.value = true
  try {
    const r = await post<any>('/api/agent/register', reg)
    regCommands.value = r.commands || {}
    regOS.value = r.defaultOS || 'linux'
    regReady.value = true
    regScriptUrl.value = r.scriptUrl || ''
    regPsScriptUrl.value = r.psScriptUrl || ''
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('hosts.list.genFailed'))
  } finally { regLoading.value = false }
}

const openRebind = () => {
  if (!current.value || current.value.local) return
  rebindHostId.value = current.value.id
  rebindHostName.value = current.value.name || `#${current.value.id}`
  rebindPanelUrl.value = ''
  rebindReady.value = false
  rebindCommands.value = {}
  rebindOS.value = 'linux'
  rebindScriptUrl.value = ''
  rebindPsScriptUrl.value = ''
  rebindOpen.value = true
}
// genRebind 生成命令的同时后端已经完成换绑（作废旧凭据、清机器字段），
// 所以必须由用户显式点按钮，不能随弹窗打开自动执行。
const genRebind = async () => {
  rebindLoading.value = true
  try {
    const r = await post<any>(`/api/hosts/${rebindHostId.value}/agent/rebind`, { panelUrl: rebindPanelUrl.value })
    rebindCommands.value = r.commands || {}
    rebindOS.value = r.defaultOS || 'linux'
    rebindReady.value = true
    rebindScriptUrl.value = r.scriptUrl || ''
    rebindPsScriptUrl.value = r.psScriptUrl || ''
    message.success(t('hosts.list.rebindCredentialDone'))
    await load()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('hosts.list.rebindFailed'))
  } finally { rebindLoading.value = false }
}

const pageVisible = usePolling(() => refresh(), 5000, { immediate: false })
// 移动端（<768）与桌面共用一套模板：只把弹窗宽度、列表形态和留白降级。
const narrow = ref(false)
const mq = window.matchMedia('(max-width: 767px)')
const syncNarrow = () => { narrow.value = mq.matches }
// 移动端列表卡内边距收紧，把纵向空间让给主机胶囊与详情
const listBodyStyle = computed(() => narrow.value ? { padding: '10px 10px 8px' } : { padding: '14px 12px' })

onMounted(() => {
  syncNarrow()
  mq.addEventListener('change', syncNarrow)
})
onUnmounted(() => mq.removeEventListener('change', syncNarrow))

// 首次进入只由 select 初始化详情；恢复时轮询已更新列表和指标，只补回事件。
let initialized = false
watch(pageVisible, (visible, _, cleanup) => {
  if (!visible) return
  if (!initialized) {
    initialized = true
    void refresh(false, false)
  } else {
    void loadEvents()
  }
  const unsubscribe = wsTopic('host-event', scheduleHostRefresh)
  cleanup(() => {
    unsubscribe()
    clearTimeout(hostEventTimer)
    hostEventTimer = null
  })
}, { immediate: true })
watch(tab, (v) => {
  localStorage.setItem(TAB_KEY, v)
})
</script>

<style scoped>
.hosts-page { display: flex; gap: 14px; height: 100%; min-height: 0; }
.list-card { width: 302px; flex: none; display: flex; flex-direction: column; border-radius: 14px; }
.list-card :deep(.ant-card-body) { display: flex; flex-direction: column; min-height: 0; flex: 1; }
/* 桌面：搜索占满一行；添加主机占满一行；跨主机传输/组网并排一行。
   用 grid 布局而不是块级 + margin：窄屏只需要把列数改成 3，三个按钮就能同排。 */
.list-head { flex: none; display: grid; grid-template-columns: 1fr 1fr; gap: 12px 8px; }
.search-wrap, .add-host-wrap { grid-column: 1 / -1; }
.add-host-wrap { min-width: 0; display: flex; }
.add-host-wrap :deep(.ant-dropdown-trigger) { width: 100%; }
.host-search :deep(.ant-input-affix-wrapper) { height: 40px; padding: 0 12px; border-radius: 10px; border-color: #e2e8f0; background: var(--surface-card); }
.host-search :deep(.ant-input-affix-wrapper-focused) { box-shadow: 0 0 0 3px rgba(59, 130, 246, .12); }
.host-search :deep(input) { font-size: 13px; }
.search-icon { color: #94a3b8; }
.add-host-btn { width: 100%; height: 42px; font-size: 14px; font-weight: 600; border-radius: 10px; }
.transfer-btn, .mesh-btn { height: 36px; width: 100%; border-radius: 10px; padding: 0 6px; }
.transfer-btn :deep(.anticon), .mesh-btn :deep(.anticon) { margin-inline-end: 4px; }
/* 「跨主机传输」与「虚拟组网」未选中时保持同一默认外观，
   只有进入组网视图时组网按钮才切成主色实底（:type="primary"）。 */

/* 组网视图：内容自己撑开，卡片不再限高滚动 */
.mesh-detail { overflow-y: auto; }
.mesh-detail :deep(.ant-card-body) { min-height: 100%; }
.mesh-pill { display: inline-flex; align-items: center; gap: 4px; }
.host-mesh {
  margin-top: 3px; display: inline-flex; align-items: center; gap: 4px;
  font-size: 11px; color: var(--color-corporate-blue);
  background: var(--bg-selected); border-radius: 4px; padding: 1px 5px;
}
.list-body { flex: 1; min-height: 0; overflow-y: auto; margin-top: 12px; display: flex; flex-direction: column; gap: 8px; }
.host-item {
  /* 主行（状态点/名称/版本）与次行（连接地址、组网 IP）上下分开：
     地址独占整行宽度，只有真正超出卡片时才截断，不再被右侧版本号提前挤成省略号。 */
  display: flex; flex-direction: column; gap: 4px; padding: 10px 12px;
  border-radius: 12px; cursor: pointer;
  border: 1px solid var(--border-card);
  background: var(--surface-card);
  box-shadow: var(--shadow-rest);
  transition: background .15s, border-color .15s, box-shadow .15s;
}
.host-item:hover { border-color: #c7d2fe; box-shadow: var(--shadow-hover); }
.host-item.active { background: var(--bg-selected); border-color: rgba(30, 64, 175, .38); }
.dot { width: 8px; height: 8px; border-radius: 50%; flex: none; background: #94a3b8; box-shadow: 0 0 0 3px rgba(148, 163, 184, .16); }
.dot-on { background: #10b981; box-shadow: 0 0 0 3px rgba(16, 185, 129, .16); }
.dot-pending { background: #f59e0b; box-shadow: 0 0 0 3px rgba(245, 158, 11, .16); }
.dot-local { background: #3b82f6; box-shadow: 0 0 0 3px rgba(59, 130, 246, .16); }
.dot-off { background: #cbd5e1; }
.host-top { display: flex; align-items: center; gap: 10px; min-width: 0; }
.host-name { display: flex; align-items: center; flex: 1; min-width: 0; font-size: 13.5px; font-weight: 600; color: var(--color-ink); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.host-addr { font-size: 11.5px; color: var(--color-slate); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; margin-top: 1px; padding-left: 18px; }
.host-right { flex: none; }
.mini-tag { font-size: 10px; line-height: 16px; padding: 0 5px; margin-left: 4px; border-radius: 6px; border: none; }
.ver { font-size: 11px; color: var(--color-slate); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.detail-card { flex: 1; min-width: 0; display: flex; flex-direction: column; border-radius: 14px; }
.detail-card :deep(.ant-card-body) { display: flex; flex-direction: column; min-height: 0; flex: 1; }
.detail-head { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 16px 20px 12px; flex-wrap: wrap; }
.dh-title { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; font-size: 20px; font-weight: 700; letter-spacing: -.2px; color: var(--color-ink); }
.dh-sub { display: flex; align-items: center; flex-wrap: wrap; font-size: 12.5px; color: var(--color-slate); margin-top: 6px; }
.sep { margin: 0 9px; color: #cbd5e1; }
.status-pill { display: inline-flex; align-items: center; height: 21px; padding: 0 9px; border-radius: 999px; font-size: 11px; font-weight: 600; line-height: 1; white-space: nowrap; }
.sp-ok { color: #047857; background: rgba(16, 185, 129, .13); }
.sp-info { color: #1e40af; background: rgba(59, 130, 246, .13); }
.sp-warn { color: #b45309; background: rgba(245, 158, 11, .14); font-weight: 500; }
.sp-off { color: #64748b; background: rgba(100, 116, 139, .13); }
.pill-btn { border-radius: 999px; height: 32px; padding: 0 15px; font-size: 13px; }
.detail-tabs { flex: 1; min-height: 0; padding: 0 20px; display: flex; flex-direction: column; }
.detail-tabs :deep(.ant-tabs-nav) { margin-bottom: 14px; }
.detail-tabs :deep(.ant-tabs-tab) { padding: 8px 2px; font-size: 13px; }
.detail-tabs :deep(.ant-tabs-tab + .ant-tabs-tab) { margin-left: 26px; }
/* Ant 默认给页签图标 12px 右外边距，再叠加 .tab-text 的 6px 会拉出近 18px 的间隙；
   这里统一收成 6px，图标与标签只留一点呼吸距离。 */
.detail-tabs :deep(.ant-tabs-tab .anticon) { font-size: 14px; color: #94a3b8; margin-inline-end: 6px; transition: color .15s; }
.detail-tabs :deep(.ant-tabs-tab-active .anticon) { color: inherit; }
.tab-text { margin-left: 0; }
/* 「防御」下拉页签：名称即默认入口（概览），箭头单独展开其它子分区；当前子分区以 tag 跟在名称后 */
.def-tab-label { display: inline-flex; align-items: center; gap: 3px; }
.def-tab-line { display: inline-flex; align-items: center; gap: 3px; }
.def-tab-tag { margin: 0; font-size: 11px; line-height: 18px; }
.def-tab-caret { display: inline-flex; align-items: center; padding: 3px 4px; margin-inline-start: -1px; cursor: pointer; }
.detail-tabs :deep(.ant-tabs-tab .def-tab-caret .anticon) { font-size: 10px; margin-inline-end: 0; color: var(--color-slate); }
/* 让 tabs 内容区成为可伸缩容器，终端 tab 才能填满卡片剩余高度（而不是固定 62vh 后留白）。
   overflow-x 显式 hidden：只设 overflow-y 时另一轴按规范计算为 auto，gutter 负边距等
   几像素横向溢出就会顶出一条无意义的水平滚动条。 */
.detail-tabs :deep(.ant-tabs-content-holder) {
  overflow-x: hidden; overflow-y: auto; display: flex; flex-direction: column; min-height: 0;
}
.detail-tabs :deep(.ant-tabs-content) { flex: 1; min-height: 0; }
.detail-tabs :deep(.ant-tabs-tabpane) { height: 100%; }
/* 水平内边距 ≥ gutter/2：a-row 的负外边距不再超出容器（避免横向溢出） */
.pane { padding: 4px 8px 16px; }
.term-pane {
  height: 100%; min-height: clamp(380px, 62vh, 760px); box-sizing: border-box;
  display: flex; padding: 2px 2px 12px;
}
.term-pane > * { flex: 1; min-height: 0; min-width: 0; }
.overview-meta { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 8px; font-size: 12px; color: var(--color-slate); }
.overview-meta .trend-btn { padding: 0 2px; height: auto; font-size: 12px; }
.hint { font-size: 12px; color: var(--color-slate); margin-top: 2px; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.out-box { max-height: 60vh; overflow: auto; padding: 10px; border-radius: 8px; background: rgba(15,23,42,.06); font-size: 12px; white-space: pre-wrap; }
.rebind-tips { margin: 0; padding-left: 16px; line-height: 1.7; }
html[data-theme='dark'] .sp-ok { color: #6ee7b7; background: rgba(16, 185, 129, .16); }
html[data-theme='dark'] .sp-info { color: #93c5fd; background: rgba(59, 130, 246, .16); }
html[data-theme='dark'] .sp-warn { color: #fcd34d; background: rgba(245, 158, 11, .16); }
html[data-theme='dark'] .sp-off { color: #94a3b8; background: rgba(148, 163, 184, .14); }
html[data-theme='dark'] .sep { color: #475569; }
@media (max-width: 900px) {
  .hosts-page { flex-direction: column; height: auto; gap: 10px; }
  .list-card { width: 100%; max-height: none; flex: none; border-radius: 12px; }
  /* 搜索独占一行；三个动作按钮同排（等宽），不再把搜索框挤成 0 宽。 */
  .list-head { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; }
  .search-wrap { grid-column: 1 / -1; min-width: 0; display: flex; }
  .search-wrap .host-search { width: 100%; }
  .host-search :deep(.ant-input-affix-wrapper) { height: 38px; }
  .add-host-wrap { grid-column: auto; min-width: 0; }
  /* 三颗按钮同排：字号和左右内边距必须收一点，否则 320~375px 下「跨主机传输」
     的最小内容宽度会顶破 1fr 轨道、溢出到卡片外。 */
  .add-host-btn { width: 100%; height: 38px; padding: 0 4px; font-size: 12.5px; }
  .transfer-btn, .mesh-btn { width: 100%; height: 38px; padding: 0 4px; font-size: 12.5px; }
  /* 列表降级为横向滑动的「主机胶囊」：不占纵向空间，也不会把详情挤到屏幕外 */
  .list-body {
    flex-direction: row; overflow-x: auto; overflow-y: hidden;
    padding-bottom: 4px; margin-top: 8px; gap: 8px;
    scroll-snap-type: x proximity;
    /* 主机胶囊靠「半露的下一颗」提示可横滑，不显示原生滚动条 */
    scrollbar-width: none; -ms-overflow-style: none;
  }
  .list-body::-webkit-scrollbar { display: none; }
  .list-body :deep(.ant-empty) { margin: 4px auto; }
  .host-item { flex: 0 0 auto; max-width: 72vw; padding: 8px 12px; min-height: 44px; scroll-snap-align: start; }
  .host-name { font-size: 13px; }
  .host-addr { display: none; }
  .detail-card { width: 100%; min-width: 0; min-height: 0; overflow: hidden; border-radius: 12px; }
  .detail-head { flex-direction: column; align-items: stretch; gap: 10px; padding: 14px 12px 12px; }
  .dh-title { font-size: 17px; line-height: 1.5; overflow-wrap: anywhere; }
  .dh-sub { font-size: 11.5px; overflow-wrap: anywhere; margin-top: 4px; }
  .dh-sub .sep { margin: 0 6px; }
  /* 操作按钮按内容宽度换行排列：只有一颗时不至于拉成一整条 */
  .dh-actions { width: 100%; display: flex; flex-wrap: wrap; gap: 8px; }
  .dh-actions :deep(.ant-space-item) { flex: 0 1 auto; }
  .dh-actions .pill-btn { height: 36px; padding: 0 14px; }
  .detail-tabs { padding: 0 10px; }
  .detail-tabs :deep(.ant-tabs-nav) { margin-bottom: 10px; }
  /* 页签整体居中：图标+小字等宽排布，两侧留白一致，避免贴左/右侧留一大块空 */
  .detail-tabs :deep(.ant-tabs-nav-list) { width: 100%; justify-content: flex-start; gap: 2px; }
  .detail-tabs :deep(.ant-tabs-nav-list .ant-tabs-tab) { flex: 1 1 0; min-width: 0; justify-content: center; margin: 0 !important; padding: 6px 0 8px; font-size: 13px; }
  .detail-tabs :deep(.ant-tabs-tab-btn) { min-width: 0; max-width: 100%; }
  .detail-tabs .tab-text { white-space: nowrap; }
  .def-tab-label { flex-direction: column; gap: 2px; }
  .def-tab-line { justify-content: center; }
  /* 8 个页签用「图标在上、小字在下」的竖排样式：全部标签都可见，一行放得下 */
  .detail-tabs :deep(.ant-tabs-tab-btn) { display: flex; flex-direction: column; align-items: center; gap: 2px; }
  /* 去掉 antd 给图标预留的右外边距，否则竖排后图标会相对文字偏左 */
  .detail-tabs :deep(.ant-tabs-tab-btn .anticon) { margin: 0 !important; }
  .detail-tabs .tab-text { font-size: 11px; line-height: 1.3; margin-left: 0; }
  /* 竖排小字页签一行放满 8 个：子分区 tag 让位给内容区，不占窄屏页签宽度 */
  .def-tab-tag { display: none; }
  .def-tab-caret { padding: 4px 2px; }
  .term-pane { height: clamp(340px, 56vh, 580px); min-height: 0; }
  .pane { padding: 4px 0 12px; }
}
@media (max-width: 767px) {
  .out-box { font-size: 11px; }
  .detail-head { padding-top: 10px; }
  .detail-tabs :deep(.ant-tabs-nav) { margin: 2px 0 10px; }
  .detail-tabs :deep(.ant-tabs-nav-list) { flex-wrap: nowrap; }
  .detail-tabs :deep(.ant-tabs-tab) { padding: 5px 0 7px; font-size: 13px; }
}
/* 340px 以下的超窄屏：三颗动作按钮同排会超出 1fr 轨道，
   退回「添加主机独占一行、下面两个动作并排」的两列布局。 */
@media (max-width: 340px) {
  .list-head { grid-template-columns: 1fr 1fr; }
  .search-wrap, .add-host-wrap { grid-column: 1 / -1; }
  .detail-tabs :deep(.ant-tabs-nav-list) { gap: 6px; }
  .detail-tabs .tab-text { font-size: 10.5px; }
}
</style>
