<template>
  <a-spin :spinning="loading">
    <div class="waf-page">
      <!-- 顶部告警：流量风险优先；风险正常时提示防护链路是否有环节未生效 -->
      <a-alert
        v-if="snap.level === 'critical'"
        type="error" show-icon banner class="banner"
        :message="t('waf.banner.highRisk', { health: snap.health, active: snap.active })"
      >
        <template #action>
          <a-button size="small" @click="tab = 'overview'">{{ t('waf.tab.overview') }}</a-button>
        </template>
      </a-alert>
      <a-alert
        v-else-if="snap.level === 'warn'"
        type="warning" show-icon banner class="banner"
        :message="t('waf.banner.warn', { health: snap.health })"
      />
      <a-alert
        v-else-if="blockReason && tab === 'policy'"
        type="warning" show-icon banner class="banner"
        :message="t('waf.banner.blockReason', { reason: blockReason })"
      >
      </a-alert>

      <!-- 指标条：态势与规则数据合成同一行，两个来源共用一套卡片规格 -->
      <a-row :gutter="12">
        <a-col :xs="12" :md="6">
          <a-card size="small" class="stat">
            <div class="stat-label">{{ t('waf.stat.health') }}</div>
            <div class="stat-value" :style="{ color: healthColor }">{{ snap.health ?? '—' }}<span class="unit">/100</span></div>
            <div class="stat-sub">{{ levelText }}</div>
          </a-card>
        </a-col>
        <a-col :xs="12" :md="6">
          <a-card size="small" class="stat">
            <div class="stat-label">{{ t('waf.stat.rps') }}</div>
            <div class="stat-value">{{ fmtNum(snap.rps) }}<span class="unit">req/s</span></div>
            <div class="stat-sub">{{ t('waf.stat.baseline', { rps: fmtNum(snap.baselineRps) }) }}</div>
          </a-card>
        </a-col>
        <a-col :xs="12" :md="6">
          <a-card size="small" class="stat">
            <div class="stat-label">{{ t('waf.stat.httpErrors') }}</div>
            <div class="stat-value">
              {{ fmtNum(snap.status?.['4xx']) }}<span class="unit">/</span><span :style="{ color: (snap.status?.['5xx'] || 0) > 0 ? '#ef4444' : undefined }">{{ fmtNum(snap.status?.['5xx']) }}</span>
            </div>
            <div class="stat-sub">{{ t('waf.stat.errRate', { rate: snap.errRate ?? 0 }) }}</div>
          </a-card>
        </a-col>
        <a-col :xs="12" :md="6">
          <a-card size="small" class="stat">
            <div class="stat-label">{{ t('waf.stat.hits') }}</div>
            <div class="stat-value">{{ fmtNum(stats.lastHour) }}<span class="unit">{{ t('waf.stat.hitsUnit') }}</span></div>
            <div class="stat-sub">{{ t('waf.stat.rulesMeta', { enabled: enabledRules, total: cfg.rules.length, mode: hitModeText }) }}</div>
          </a-card>
        </a-col>
      </a-row>

      <a-tabs :activeKey="tab" class="waf-tabs" @update:activeKey="onTabChange">
        <a-tab-pane key="overview" :tab="t('waf.tab.overview')">
          <div class="tab-body">
            <WafCoverage :active="tab === 'overview'" @configure="tab = 'edge'" @proxy="openProxy" />
            <a-row :gutter="12">
              <a-col :xs="24" :lg="16">
                <a-card size="small" :title="t('waf.overview.rpsChart')">
                  <div ref="rpsBox" class="chart"></div>
                </a-card>
              </a-col>
              <a-col :xs="24" :lg="8">
                <a-card size="small" :title="t('waf.overview.kernel')" style="height: 100%">
                  <a-descriptions :column="1" size="small">
                    <a-descriptions-item label="ESTABLISHED">{{ fmtNum(l4.conn) }}</a-descriptions-item>
                    <a-descriptions-item label="SYN_RECV">{{ fmtNum(l4.synRecv) }}</a-descriptions-item>
                    <a-descriptions-item label="TIME_WAIT">{{ fmtNum(l4.timeWait) }}</a-descriptions-item>
                    <a-descriptions-item :label="t('waf.overview.inBandwidth')">{{ fmtBps(l4.rxBps) }}</a-descriptions-item>
                    <a-descriptions-item :label="t('waf.overview.acceptOverflow')">{{ fmtNum(l4.overflows) }}</a-descriptions-item>
                  </a-descriptions>
                </a-card>
              </a-col>
            </a-row>

            <a-row :gutter="12">
              <a-col :xs="24" :lg="14">
                <a-card size="small" :title="t('waf.overview.events')" :body-style="{ padding: '0 8px 8px' }">
                  <a-table
                    :data-source="snap.events || []" :columns="eventCols" row-key="id"
                    size="small" :pagination="false" :scroll="{ x: 560, y: 260 }"
                    :locale="{ emptyText: t('waf.overview.eventsEmpty') }"
                  >
                    <template #bodyCell="{ column, record }">
                      <template v-if="column.key === 'time'">{{ fmtClock(record.time) }}</template>
                      <template v-else-if="column.key === 'severity'">
                        <a-tag :color="record.severity === 'critical' ? 'red' : record.severity === 'warn' ? 'orange' : 'blue'">
                          {{ record.severity === 'critical' ? t('waf.eventSeverity.critical') : record.severity === 'warn' ? t('waf.eventSeverity.warn') : t('waf.eventSeverity.info') }}
                        </a-tag>
                      </template>
                      <template v-else-if="column.key === 'kind'">{{ record.kind }}</template>
                      <template v-else-if="column.key === 'source'">
                        <div v-if="record.site" class="mono" :title="record.site">{{ record.site }}</div>
                        <div v-if="record.ip">
                          <span class="mono">{{ record.ip }}</span>
                          <a-tag v-if="record.country" class="cc">{{ record.country }}</a-tag>
                        </div>
                        <span v-if="!record.site && !record.ip && !record.country" class="dim">-</span>
                      </template>
                      <template v-else-if="column.key === 'detail'">
                        <span class="detail">{{ record.detail }}</span>
                        <a v-if="record.ip" class="mini-act" @click="askBlockIp(record.ip, record.kind)">{{ t('waf.action.block') }}</a>
                      </template>
                    </template>
                  </a-table>
                </a-card>
              </a-col>
              <a-col :xs="24" :lg="10">
                <a-card size="small" :title="t('waf.overview.countries')" :body-style="{ padding: '0 8px 8px' }">
                  <div v-if="!snap.geoLoaded" class="hint" style="padding: 2px 4px 6px">
                    {{ t('waf.overview.geoMissing') }}
                  </div>
                  <a-table
                    :data-source="snap.topCountries || []" :columns="countryCols" row-key="name"
                    size="small" :pagination="false" :scroll="{ x: 320, y: 260 }"
                    :locale="{ emptyText: t('common.empty') }"
                  >
                    <template #bodyCell="{ column, record }">
                      <template v-if="column.key === 'name'">
                        <span class="mono">{{ record.name }}</span>
                      </template>
                      <template v-else-if="column.key === 'count'">{{ fmtNum(record.count) }} <span class="pct">{{ record.pct }}%</span></template>
                      <template v-else-if="column.key === 'act'">
                        <a-button size="small" danger type="text" :disabled="!snap.geoLoaded" @click="askBlockCountry(record.name)">{{ t('waf.action.block') }}</a-button>
                      </template>
                    </template>
                  </a-table>
                </a-card>
              </a-col>
            </a-row>

            <a-row :gutter="12">
              <a-col :xs="24" :lg="12">
                <a-card size="small">
                  <template #title>
                    {{ t('waf.manual.title') }}
                    <HelpTip :text="t('waf.manual.hint')" />
                  </template>
                  <a-input-group compact>
                    <a-input v-model:value="ipInput" :placeholder="t('waf.manual.ipPlaceholder')" style="width: calc(100% - 180px)" />
                    <a-select v-model:value="ipMinutes" style="width: 90px">
                      <a-select-option v-for="o in durationOptions" :key="o.value" :value="o.value">{{ o.label }}</a-select-option>
                    </a-select>
                    <a-button type="primary" danger @click="askBlockIp(ipInput, t('waf.reason.manual'), ipMinutes, manualSite)" style="width: 90px">{{ t('waf.action.block') }}</a-button>
                  </a-input-group>
                  <a-select v-model:value="manualSite" class="ban-scope" :aria-label="t('edge.banScope')" :options="[{ value: '', label: t('edge.globalScope') }, ...domainNames]" show-search @dropdown-visible-change="(visible: boolean) => visible && ensureLoaded()" />
                </a-card>
              </a-col>
              <a-col :xs="24" :lg="12">
                <a-card size="small" :title="t('waf.blocked.title')">
                  <div v-if="!blockedRows.length" class="hint">{{ t('waf.blocked.empty') }}</div>
                  <a-table
                    v-else :data-source="blockedRows" :columns="blockCols" row-key="key"
                    size="small" :pagination="false" :scroll="{ x: 400, y: 160 }"
                  >
                    <template #bodyCell="{ column, record }">
                      <template v-if="column.key === 'kind'">
                        <a-tag :color="record.kind === 'country' ? 'blue' : 'default'">{{ record.kind === 'country' ? t('waf.blocked.country') : 'IP' }}</a-tag>
                      </template>
                      <template v-else-if="column.key === 'value'">{{ record.value }}<div class="dim">{{ record.site || t('edge.globalScope') }}</div></template>
                      <template v-else-if="column.key === 'until'">{{ record.until ? fmtTime(record.until) : t('waf.duration.permanent') }}</template>
                      <template v-else-if="column.key === 'act'">
                        <a-button size="small" type="link" @click="unblock(record)">{{ t('waf.blocked.unblock') }}</a-button>
                      </template>
                    </template>
                  </a-table>
                </a-card>
              </a-col>
            </a-row>
          </div>
        </a-tab-pane>

        <a-tab-pane key="edge" :tab="t('waf.tab.edge')">
          <WafInline :active="tab === 'edge'" />
        </a-tab-pane>

        <a-tab-pane key="policy" :tab="t('waf.tab.policy')">
          <div class="tab-body">
            <div class="pipeline">
              <span class="pipe-title">{{ t('waf.pipeline.title') }}</span>
              <template v-for="(node, i) in pipeline" :key="node.label">
                <span v-if="i > 0" class="pipe-arrow">→</span>
                <span class="pipe-node" :class="node.state"><i class="pipe-dot"></i>{{ node.label }} · {{ node.text }}</span>
              </template>
              <HelpTip :text="t('waf.pipeline.hint')" />
            </div>

            <a-row :gutter="12">
              <a-col :xs="24" :lg="12">
                <a-card size="small" :title="t('waf.settings.title')" :body-style="{ paddingTop: '12px' }">
                  <template #extra>
                    <a-tag :color="cfg.settings.enabled ? 'green' : 'default'">{{ cfg.settings.enabled ? t('waf.mode.detecting') : t('waf.mode.closed') }}</a-tag>
                  </template>
                  <a-form layout="vertical" :model="form">
                    <div class="form-grid">
                      <a-form-item :label="t('waf.settings.enabled')">
                        <a-switch v-model:checked="form.enabled" :checked-children="t('waf.pipeline.on')" :un-checked-children="t('waf.pipeline.off')" />
                      </a-form-item>
                      <a-form-item>
                        <template #label>{{ t('waf.settings.hitMode') }}<HelpTip :text="t('waf.settings.observeHint')" /></template>
                        <a-radio-group v-model:value="form.blockMode">
                          <a-radio-button value="observe">{{ t('waf.mode.observe') }}</a-radio-button>
                          <a-radio-button value="block">{{ t('waf.mode.block') }}</a-radio-button>
                        </a-radio-group>
                      </a-form-item>
                    </div>
                    <a-collapse ghost class="sub-collapse">
                      <a-collapse-panel key="adv" :header="t('waf.settings.advanced')">
                        <div class="form-grid">
                          <a-form-item>
                            <template #label>{{ t('waf.settings.banResetHours') }}<HelpTip :text="t('waf.settings.banResetHoursHint')" /></template>
                            <a-input-number v-model:value="form.banResetHours" :min="1" :max="720" style="width: 100%" />
                          </a-form-item>
                          <a-form-item>
                            <template #label>{{ t('waf.settings.banLadder') }}<HelpTip :text="t('waf.settings.banLadderHint')" /></template>
                            <a-input v-model:value="ladderText" placeholder="10,60,1440" />
                          </a-form-item>
                        </div>
                        <a-form-item>
                          <template #label>{{ t('waf.settings.exempt') }}<HelpTip :text="t('waf.settings.exemptHint')" /></template>
                          <a-textarea v-model:value="exemptText" :rows="3" placeholder="127.0.0.1&#10;::1&#10;10.0.0.0/8" />
                        </a-form-item>
                      </a-collapse-panel>
                    </a-collapse>
                    <a-button type="primary" :loading="savingWaf" @click="saveSettings">{{ t('waf.settings.save') }}</a-button>
                  </a-form>
                </a-card>
              </a-col>

              <a-col :xs="24" :lg="12">
                <a-card size="small" :title="t('waf.enforce.title')" :body-style="{ paddingTop: '12px' }">
                  <template #extra>
                    <a-tag :color="!pol.enabled ? 'default' : pol.observe ? 'orange' : 'red'">{{ enforceText }}</a-tag>
                  </template>
                  <a-form layout="vertical">
                    <div class="form-grid four">
                      <a-form-item>
                        <template #label>{{ t('waf.enforce.enable') }}<HelpTip :text="t('waf.enforce.enableHint')" /></template>
                        <a-switch v-model:checked="pol.enabled" />
                      </a-form-item>
                      <a-form-item>
                        <template #label>{{ t('waf.enforce.observe') }}<HelpTip :text="t('waf.enforce.observeHint')" /></template>
                        <a-switch v-model:checked="pol.observe" />
                      </a-form-item>
                      <a-form-item>
                        <template #label>{{ t('waf.enforce.autoBan') }}<HelpTip :text="t('waf.enforce.autoBanHint')" /></template>
                        <a-switch v-model:checked="pol.autoBan" />
                      </a-form-item>
                      <a-form-item>
                        <template #label>{{ t('waf.enforce.cc') }}<HelpTip :text="t('waf.enforce.ccHint')" /></template>
                        <a-switch v-model:checked="pol.ccEnabled" />
                      </a-form-item>
                      <a-form-item :label="t('waf.enforce.ccRate')">
                        <a-input-number v-model:value="pol.ccRate" :min="1" :max="2000" style="width: 100%" />
                      </a-form-item>
                      <a-form-item :label="t('waf.enforce.ccBurst')">
                        <a-input-number v-model:value="pol.ccBurst" :min="0" :max="2000" style="width: 100%" />
                      </a-form-item>
                    </div>
                    <a-collapse ghost class="sub-collapse">
                      <a-collapse-panel key="wl" :header="t('waf.enforce.advanced')">
                        <a-form-item :label="t('edge.siteBan')">
                          <a-switch v-model:checked="pol.siteAutoBan" />
                          <div class="dim">{{ t('edge.siteBanHint') }}</div>
                        </a-form-item>
                        <a-form-item>
                          <template #label>{{ t('waf.enforce.whitelist') }}<HelpTip :text="t('waf.enforce.saveHint')" /></template>
                          <a-textarea v-model:value="whitelistText" :rows="3" placeholder="127.0.0.1&#10;192.168.0.0/16" />
                        </a-form-item>
                      </a-collapse-panel>
                    </a-collapse>
                    <a-button type="primary" :loading="savingPolicy" @click="savePolicy">{{ t('waf.enforce.save') }}</a-button>
                  </a-form>
                </a-card>
              </a-col>
            </a-row>

            <a-collapse v-model:activeKey="policyOpen" class="mod-collapse">
              <a-collapse-panel key="realip">
                <template #header>
                  {{ t('waf.realIp.title') }}
                  <a-tag v-if="!pol.realIpEnabled" color="default" class="tag-inline">{{ t('waf.mode.closed') }}</a-tag>
                  <a-tag v-else-if="realIpSupported === false" color="red" class="tag-inline">{{ t('waf.realIp.unsupported') }}</a-tag>
                  <a-tag v-else-if="realIpSupported === true" color="green" class="tag-inline">{{ t('waf.realIp.supported') }}</a-tag>
                  <a-tag v-else color="default" class="tag-inline">{{ t('waf.realIp.probing') }}</a-tag>
                </template>
                <a-alert
                  v-if="pol.realIpEnabled && realIpSupported === false"
                  type="warning" show-icon style="margin-bottom: 12px"
                  :message="t('waf.realIp.unsupportedMsg')"
                />
                <a-form layout="vertical">
                  <div class="form-grid">
                    <a-form-item>
                      <template #label>{{ t('waf.realIp.enable') }}<HelpTip :text="t('waf.realIp.enableHint')" /></template>
                      <a-switch v-model:checked="pol.realIpEnabled" />
                    </a-form-item>
                    <a-form-item>
                      <template #label>{{ t('waf.realIp.header') }}<HelpTip :text="t('waf.realIp.headerHint')" /></template>
                      <a-input v-model:value="pol.realIpHeader" placeholder="CF-Connecting-IP" />
                    </a-form-item>
                    <a-form-item>
                      <template #label>{{ t('waf.realIp.cidrs') }}<HelpTip :text="t('waf.realIp.cidrsHint')" /></template>
                      <a-textarea v-model:value="realIpFromText" :rows="2" placeholder="173.245.48.0/20&#10;104.16.0.0/13" />
                    </a-form-item>
                  </div>
                  <a-button type="primary" :loading="savingPolicy" @click="savePolicy">{{ t('waf.enforce.save') }}</a-button>
                </a-form>
              </a-collapse-panel>
            </a-collapse>

            <a-card size="small" :title="t('waf.rules.title', { n: cfg.rules.length })" :body-style="{ padding: '0 8px 8px' }">
              <template #extra>
                <a-space>
                  <a-button size="small" @click="openTest">{{ t('waf.rules.test') }}</a-button>
                  <a-button size="small" type="primary" @click="openAdd">{{ t('waf.rules.add') }}</a-button>
                </a-space>
              </template>
              <a-table
                :data-source="cfg.rules" :columns="ruleCols" row-key="id"
                size="small" :pagination="false" :scroll="{ x: 760, y: 420 }"
              >
                <template #bodyCell="{ column, record }">
                  <template v-if="column.key === 'name'">
                    <div class="rule-name">{{ record.name }}</div>
                    <div class="rule-desc">{{ record.builtin ? record.desc : record.pattern }}</div>
                  </template>
                  <template v-else-if="column.key === 'category'">
                    <a-tag :color="catColor(record.category)">{{ catText(record.category) }}</a-tag>
                  </template>
                  <template v-else-if="column.key === 'severity'">
                    <a-tag :color="record.severity === 'high' ? 'red' : record.severity === 'medium' ? 'orange' : 'default'">
                      {{ record.severity === 'high' ? t('waf.ruleSeverity.high') : record.severity === 'medium' ? t('waf.ruleSeverity.medium') : t('waf.ruleSeverity.low') }}
                    </a-tag>
                  </template>
                  <template v-else-if="column.key === 'action'">
                    <a-select
                      :value="record.action" size="small" style="width: 92px"
                      :options="actionOptions"
                      @change="(v: any) => updateRule(record, record.enabled, v)"
                    />
                  </template>
                  <template v-else-if="column.key === 'enabled'">
                    <a-switch size="small" :checked="record.enabled" @change="(v: any) => updateRule(record, !!v, record.action)" />
                  </template>
                  <template v-else-if="column.key === 'act'">
                    <a-button v-if="!record.builtin" size="small" danger type="text" @click="removeRule(record)">{{ t('common.delete') }}</a-button>
                    <span v-else class="dim">{{ t('waf.rules.builtin') }}</span>
                  </template>
                </template>
              </a-table>
            </a-card>
          </div>
        </a-tab-pane>

        <a-tab-pane key="logs">
          <template #tab>
            <a-dropdown v-model:open="logsDropdownOpen" :trigger="['click']">
              <span class="logs-tab-label" @click.stop>
                {{ t('waf.tab.logs') }}
                <a-tag v-if="logsSubLabel" class="logs-tab-tag">{{ logsSubLabel }}</a-tag>
                <DownOutlined class="logs-tab-caret" />
              </span>
              <template #overlay>
                <a-menu @click="onLogsMenuClick">
                  <a-menu-item v-for="p in logsMenuPages" :key="p.key">{{ p.label }}</a-menu-item>
                </a-menu>
              </template>
            </a-dropdown>
          </template>
          <div v-if="logsSub === 'timeline' && tab === 'logs'" class="tab-body"><WafTimeline /></div>
          <div v-else-if="logsSub === 'edge'" class="tab-body">
            <WafEdgeLogs :active="tab === 'logs' && logsSub === 'edge'" />
          </div>
          <div v-else-if="logsSub === 'hits'" class="tab-body">
            <a-card size="small" :body-style="{ padding: '8px 8px 8px' }">
              <div class="hits-bar">
                <a-select v-model:value="filter.category" :options="catOptions" style="width: 150px" allow-clear :placeholder="t('waf.hits.categoryAll')" @change="loadHits(true)" />
                <a-input v-model:value="filter.ip" :placeholder="t('waf.hits.ipFilter')" style="width: 180px" allow-clear @press-enter="loadHits(true)" />
                <a-button @click="loadHits(true)">{{ t('waf.hits.query') }}</a-button>
                <HelpTip :text="t('waf.hits.hint')" />
                <span v-if="stats.hits > HITS_LIMIT" class="dim cap-hint">
                  {{ t('waf.hits.capHint', { total: fmtCount(stats.hits), limit: HITS_LIMIT }) }}
                </span>
              </div>
              <a-table
                :data-source="hits" :columns="hitCols" row-key="_k"
                size="small" :loading="hitsLoading"
                :pagination="{ pageSize: 20, size: 'small' }" :scroll="{ x: 820, y: 460 }"
                :locale="{ emptyText: t('waf.hits.empty') }"
              >
                <template #bodyCell="{ column, record }">
                  <template v-if="column.key === 'time'">{{ fmtTime(record.time) }}</template>
                  <template v-else-if="column.key === 'rule'">
                    <div>{{ record.ruleName }}</div>
                    <a-tag :color="catColor(record.category)">{{ catText(record.category) }}</a-tag>
                    <a-tag v-if="record.count > 1" color="purple">×{{ record.count }}</a-tag>
                  </template>
                  <template v-else-if="column.key === 'source'">
                    <div class="mono">{{ record.ip }}</div>
                    <div class="dim">{{ record.site }}{{ record.country ? ' · ' + record.country : '' }}</div>
                  </template>
                  <template v-else-if="column.key === 'path'">
                    <div class="mono ellipsis" :title="record.path">{{ record.method }} {{ record.path }}</div>
                    <div v-if="record.snippet" class="snippet" :title="record.snippet">{{ record.snippet }}</div>
                  </template>
                  <template v-else-if="column.key === 'action'">
                    <a-tag :color="record.outcome === 'failed' ? 'error' : 'default'">{{ t('edge.outcome.' + (record.outcome || 'unknown')) }}</a-tag>
                    <a v-if="record.ip" class="mini-act" @click="askBlockIp(record.ip, t('waf.reason.wafManual'), 1440)">{{ t('waf.action.block') }}</a>
                  </template>
                </template>
              </a-table>
            </a-card>
          </div>
        </a-tab-pane>
      </a-tabs>

      <a-modal v-model:open="testOpen" :title="t('waf.test.title')" :footer="null" width="760px">
        <div class="hint" style="margin-bottom: 12px">{{ t('waf.test.hint') }}</div>
        <a-form layout="vertical">
          <a-row :gutter="12">
            <a-col :xs="24" :md="3">
              <a-form-item :label="t('waf.test.method')">
                <a-input v-model:value="test.method" />
              </a-form-item>
            </a-col>
            <a-col :xs="24" :md="12">
              <a-form-item :label="t('waf.test.path')">
                <a-input v-model:value="test.path" placeholder="/search?q=1%27%20OR%201%3D1--" />
              </a-form-item>
            </a-col>
            <a-col :xs="24" :md="9">
              <a-form-item label="User-Agent">
                <a-input v-model:value="test.ua" placeholder="sqlmap/1.7.2" />
              </a-form-item>
            </a-col>
          </a-row>
          <a-space wrap>
            <a-button type="primary" :loading="testing" @click="runTest">{{ t('waf.test.run') }}</a-button>
            <a-button @click="fillSample('sqli')">{{ t('waf.test.sampleSqli') }}</a-button>
            <a-button @click="fillSample('xss')">{{ t('waf.test.sampleXss') }}</a-button>
            <a-button @click="fillSample('lfi')">{{ t('waf.test.sampleLfi') }}</a-button>
            <a-button @click="fillSample('scanner')">{{ t('waf.test.sampleScanner') }}</a-button>
          </a-space>
        </a-form>
        <a-alert
          v-if="testDone"
          class="test-result"
          :type="testHits.length ? 'error' : 'success'"
          show-icon
          :message="testHits.length ? t('waf.test.hitCount', { n: testHits.length }) : t('waf.test.noHit')"
        >
          <div v-for="h in testHits" :key="h.ruleId" class="test-hit">
            <b>{{ h.ruleName }}</b>
            <a-tag :color="h.action === 'block' ? 'red' : 'orange'">{{ h.action === 'block' ? t('waf.mode.block') : t('waf.mode.observe') }}</a-tag>
            <span class="mono">{{ h.snippet }}</span>
          </div>
        </a-alert>
      </a-modal>

      <a-modal v-model:open="addOpen" :title="t('waf.add.title')" :confirm-loading="adding" @ok="submitRule">
        <a-form layout="vertical">
          <a-form-item :label="t('waf.add.name')">
            <a-input v-model:value="draft.name" :placeholder="t('waf.add.namePlaceholder')" :maxlength="40" />
          </a-form-item>
          <a-form-item :label="t('waf.add.pattern')">
            <a-input v-model:value="draft.pattern" :placeholder="t('waf.add.patternPlaceholder')" />
          </a-form-item>
          <a-form-item :label="t('waf.add.scope')">
            <a-checkbox-group v-model:value="draft.scope" :options="scopeOptions" />
          </a-form-item>
          <a-row :gutter="12">
            <a-col :span="12">
              <a-form-item :label="t('waf.add.action')">
                <a-select v-model:value="draft.action" :options="actionOptions" />
              </a-form-item>
            </a-col>
            <a-col :span="12">
              <a-form-item :label="t('waf.add.severity')">
                <a-select v-model:value="draft.severity" :options="severityOptions" />
              </a-form-item>
            </a-col>
          </a-row>
        </a-form>
      </a-modal>
    </div>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { Modal, message } from 'ant-design-vue'
import { DownOutlined } from '@ant-design/icons-vue'
import WafInline from '../components/WafInline.vue'
import WafCoverage from '../components/WafCoverage.vue'
import WafTimeline from '../components/waf/WafTimeline.vue'
import { useEdgeWaf } from '../composables/useEdgeWaf'
import { edgeURL } from '../components/edgeWaf'
import WafEdgeLogs from '../components/WafEdgeLogs.vue'
import HelpTip from '../shared/ui/HelpTip.vue'
import { useI18n } from 'vue-i18n'
import { del, fmtBytes, getQuiet, post, put, wsTopic } from '../api'
import { usePolling } from '../composables/usePolling'
import { fmtDateTime, fmtNumber } from '../utils/format'
import { intlLocale } from '../i18n'
import { timezoneOption } from '../utils/timezone'

type PageTab = 'overview' | 'edge' | 'policy' | 'logs'

const { t } = useI18n()

interface Rule { id: string; name: string; category: string; severity: string; action: string; scope?: string[]; pattern?: string; enabled: boolean; builtin: boolean; desc?: string }
interface Settings { enabled: boolean; blockMode: string; banLadder: number[]; banResetHours: number; exempt: string[] }
interface LogHit { time: string; ruleId?: string; ruleName: string; category: string; ip: string; site?: string; country?: string; method?: string; path: string; snippet?: string; count: number; outcome?: string }

// ---- 安全中心（nginx 侧态势与封禁下发） ----
const snap = ref<any>({ status: {}, events: [], topCountries: [], topIps: [], l4: {}, policy: {} })
const pol = reactive<any>({
  enabled: true, observe: false, autoBan: false, ccEnabled: false, ccRate: 20, ccBurst: 30, status: 444,
  realIpEnabled: true, realIpHeader: 'CF-Connecting-IP', realIpFrom: [] as string[],
})
const blocks = reactive<{ blockIps: any[]; blockCountries: any[] }>({ blockIps: [], blockCountries: [] })
const whitelistText = ref('')
const realIpFromText = ref('')
const { domainNames, ensureLoaded } = useEdgeWaf()
const manualSite = ref(''), policyOpen = ref<string[]>([])
function openProxy() { tab.value = 'policy'; policyOpen.value = ['realip'] }
const ipInput = ref('')
const ipMinutes = ref(60)
const savingPolicy = ref(false)

// ---- WAF 规则引擎（日志侧检测与命中日志） ----
const cfg = reactive<{ settings: Settings; rules: Rule[] }>({
  settings: { enabled: true, blockMode: 'observe', banLadder: [10, 60, 1440], banResetHours: 24, exempt: [] },
  rules: [],
})
const stats = reactive<any>({ hits: 0, lastHour: 0, byAction: {}, topIps: [] })
const form = reactive<Settings>({ enabled: true, blockMode: 'observe', banLadder: [10, 60, 1440], banResetHours: 24, exempt: [] })
const ladderText = ref('10,60,1440')
const exemptText = ref('')
const savingWaf = ref(false)
const hits = ref<any[]>([])
const hitsLoading = ref(false)
// 攻击日志单次拉取上限：标签上的数量取库表总数（stats.hits），与列表窗口解耦
const HITS_LIMIT = 200
const filter = reactive<{ category?: string; ip: string }>({ category: undefined, ip: '' })

// ---- 页面状态 ----
const loading = ref(true)
const ready = ref(false)
const tab = ref<PageTab>('overview')
const rpsBox = ref<HTMLElement | null>(null)

// ---- 「防护日志」下拉 Tab：事件时间线 / 实时防护日志 / 访问日志命中，行为对齐设置里的「Agent运维」 ----
const logsSub = ref<'' | 'edge' | 'hits' | 'timeline'>('')
const logsDropdownOpen = ref(false)
const logCounts = reactive({ timeline: 0, edge: 0 })
const logsPages = computed(() => [
  { key: 'timeline', label: t('waf.tab.timeline', { n: fmtCount(logCounts.timeline) }) },
  { key: 'edge', label: t('waf.tab.edgeLogs', { n: fmtCount(logCounts.edge) }) },
  { key: 'hits', label: t('waf.tab.hits', { n: fmtCount(stats.hits) }) },
])
const loadLogCounts = async () => {
  const r = await getQuiet<any>(edgeURL + '/log-counts')
  if (!r) return
  logCounts.timeline = Number(r.timeline) || 0
  logCounts.edge = Number(r.edge) || 0
}
const logsSubLabel = computed(() => logsPages.value.find(p => p.key === logsSub.value)?.label || '')
// 仅在日志页内隐藏当前子页；从策略页返回时仍可直接查看上次的日志和发布状态。
const logsMenuPages = computed(() => logsPages.value.filter(p => tab.value !== 'logs' || p.key !== logsSub.value))
const onTabChange = (k: string | number) => {
  if (k === 'logs') { logsDropdownOpen.value = true; return }
  tab.value = String(k) as PageTab
}
const onLogsMenuClick = ({ key }: { key: string | number }) => {
  logsSub.value = String(key) as 'edge' | 'hits' | 'timeline'
  tab.value = 'logs'
  logsDropdownOpen.value = false
}

// ---- 规则测试 / 新增规则 ----
const testOpen = ref(false)
const testing = ref(false)
const testDone = ref(false)
const testHits = ref<any[]>([])
const test = reactive({ method: 'GET', path: '', ua: '' })
const addOpen = ref(false)
const adding = ref(false)
const draft = reactive<{ name: string; pattern: string; scope: string[]; action: string; severity: string }>({
  name: '', pattern: '', scope: ['query'], action: 'observe', severity: 'medium',
})

// 选项文案随语言切换，派生为 computed 而不是模块级常量
const catOptions = computed(() => [
  { value: 'sqli', label: t('waf.category.sqli') },
  { value: 'xss', label: t('waf.category.xss') },
  { value: 'rce', label: t('waf.category.rce') },
  { value: 'lfi', label: t('waf.category.lfi') },
  { value: 'webshell', label: t('waf.category.webshell') },
  { value: 'scanner', label: t('waf.category.scanner') },
  { value: 'sensitive', label: t('waf.category.sensitive') },
  { value: 'custom', label: t('waf.category.custom') },
])
const scopeOptions = computed(() => [
  { value: 'url', label: t('waf.scope.url') },
  { value: 'query', label: t('waf.scope.query') },
  { value: 'ua', label: t('waf.scope.ua') },
  { value: 'referer', label: t('waf.scope.referer') },
  { value: 'any', label: t('waf.scope.any') },
])
const actionOptions = computed(() => [
  { value: 'observe', label: t('waf.mode.observe') },
  { value: 'block', label: t('waf.mode.block') },
])
const severityOptions = computed(() => [
  { value: 'high', label: t('waf.ruleSeverity.high') },
  { value: 'medium', label: t('waf.ruleSeverity.medium') },
  { value: 'low', label: t('waf.ruleSeverity.low') },
])
// 处置时长：分钟数 > 0 取分钟，0 表示永久
const durationOptions = computed(() => [
  { value: 60, label: t('waf.duration.minutes', { n: 60 }) },
  { value: 360, label: t('waf.duration.hours', { n: 6 }) },
  { value: 1440, label: t('waf.duration.days', { n: 1 }) },
  { value: 0, label: t('waf.duration.permanent') },
])

const eventCols = computed(() => [
  { title: t('waf.column.time'), key: 'time', width: 86 },
  { title: t('waf.column.severity'), key: 'severity', width: 76 },
  { title: t('waf.column.kind'), key: 'kind', width: 96 },
  { title: t('waf.column.source'), key: 'source', width: 150 },
  { title: t('waf.column.detail'), key: 'detail', ellipsis: true },
])
const countryCols = computed(() => [
  { title: t('waf.column.country'), key: 'name', width: 90 },
  { title: t('waf.column.count'), key: 'count', ellipsis: true },
  { title: '', key: 'act', width: 64 },
])
const blockCols = computed(() => [
  { title: t('waf.column.kind'), key: 'kind', width: 72 },
  { title: t('waf.column.value'), key: 'value', dataIndex: 'value', ellipsis: true },
  { title: t('waf.column.until'), key: 'until', width: 150 },
  { title: '', key: 'act', width: 60 },
])
const ruleCols = computed(() => [
  { title: t('waf.column.rule'), key: 'name', ellipsis: true },
  { title: t('waf.column.category'), key: 'category', width: 108 },
  { title: t('waf.column.severity'), key: 'severity', width: 68 },
  { title: t('waf.column.action'), key: 'action', width: 104 },
  { title: t('waf.column.enabled'), key: 'enabled', width: 68 },
  { title: '', key: 'act', width: 68 },
])
const hitCols = computed(() => [
  { title: t('waf.column.time'), key: 'time', width: 150 },
  { title: t('waf.column.hitRule'), key: 'rule', width: 200 },
  { title: t('waf.column.source'), key: 'source', width: 150 },
  { title: t('waf.column.request'), key: 'path', ellipsis: true },
  { title: t('waf.column.disposal'), key: 'action', width: 196 },
])

const l4 = computed(() => snap.value.l4 || {})
const healthColor = computed(() => {
  const h = snap.value.health
  if (h == null) return undefined
  return h >= 80 ? '#10b981' : h >= 50 ? '#f59e0b' : '#ef4444'
})
const levelText = computed(() => {
  const l = snap.value.level
  if (!l) return '—'
  return l === 'critical' ? t('waf.level.critical') : l === 'warn' ? t('waf.level.warn') : t('waf.level.normal')
})
const enabledRules = computed(() => cfg.rules.filter(r => r.enabled).length)
const hitModeText = computed(() => (cfg.settings.blockMode === 'block' ? t('waf.mode.block') : t('waf.mode.observe')))
const enforceText = computed(() => (!pol.enabled ? t('waf.mode.closed') : pol.observe ? t('waf.mode.observe') : t('waf.mode.block')))
const realIpSupported = computed(() => snap.value.policy?.realIpSupported)

// 未能真正封禁的原因：按「下发 → 检测」的拦截面从外到内归因，只提示最早挡住的一层
const blockReason = computed(() => {
  if (!pol.enabled) return t('waf.blockReason.enforceOff')
  if (pol.observe) return t('waf.blockReason.observe')
  if (!pol.autoBan) return t('waf.blockReason.autoBanOff')
  if (!cfg.settings.enabled) return t('waf.blockReason.wafOff')
  if (cfg.settings.blockMode !== 'block') return t('waf.blockReason.modeObserve')
  return ''
})

// 生效链路三节点：检测 → 自动封禁 → 下发，颜色只表达「生效 / 降级 / 关闭」
const pipeline = computed(() => {
  const s = cfg.settings
  const detect = !s.enabled
    ? { label: t('waf.pipeline.detect'), text: t('waf.mode.closed'), state: 'off' }
    : { label: t('waf.pipeline.detect'), text: s.blockMode === 'block' ? t('waf.mode.block') : t('waf.mode.observe'), state: s.blockMode === 'block' ? 'on' : 'warn' }
  const auto = !pol.autoBan
    ? { label: t('waf.pipeline.autoBan'), text: t('waf.pipeline.off'), state: 'off' }
    : { label: t('waf.pipeline.autoBan'), text: t('waf.pipeline.on'), state: s.enabled && s.blockMode === 'block' && pol.enabled && !pol.observe ? 'on' : 'warn' }
  const enforce = !pol.enabled
    ? { label: t('waf.pipeline.enforce'), text: t('waf.mode.closed'), state: 'off' }
    : { label: t('waf.pipeline.enforce'), text: pol.observe ? t('waf.mode.observe') : t('waf.mode.block'), state: pol.observe ? 'warn' : 'on' }
  return [detect, auto, enforce]
})

const blockedRows = computed(() => {
  const rows: any[] = []
  const norm = (t: any) => (t && !String(t).startsWith('0001') ? t : '')
  for (const b of blocks.blockIps || []) rows.push({ key: 'ip:' + (b.site || '') + ':' + b.value, site: b.site, kind: 'ip', value: b.value, until: norm(b.until), reason: b.reason })
  for (const b of blocks.blockCountries || []) rows.push({ key: 'cc:' + b.value, kind: 'country', value: b.value, until: norm(b.until), reason: b.reason })
  return rows
})

const catText = (c: string) => catOptions.value.find(o => o.value === c)?.label || c
const catColor = (c: string) => ({ sqli: 'red', xss: 'volcano', rce: 'magenta', lfi: 'orange', webshell: 'red', scanner: 'blue', sensitive: 'gold', custom: 'purple' } as any)[c] || 'default'
const fmtNum = (v: any) => (v === undefined || v === null ? '—' : Number(v) >= 1000 ? (Number(v) / 1000).toFixed(1) + 'k' : fmtNumber(Number(v)))
// 计数类数字不做 k 压缩：标签上的日志条数要能精确对账
const fmtCount = (v: any) => fmtNumber(Number(v || 0))
const fmtBps = (v: any) => fmtBytes(Math.round(Number(v) || 0)) + '/s'
const fmtClock = (v: any) => (v ? new Date(v).toLocaleTimeString(intlLocale(), { hour12: false, ...timezoneOption() }) : '-')
const fmtTime = (v: any) => (v ? fmtDateTime(v) : '-')

// ---- 实时速率图（快照每秒推一帧，只保留近 2 分钟） ----
let chart: any = null
let ro: ResizeObserver | null = null
const series: any[] = [[], []]

const updateChart = () => {
  if (!chart) return
  chart.setOption({
    grid: { left: 44, right: 16, top: 16, bottom: 24 },
    xAxis: { type: 'time', axisLabel: { fontSize: 10, formatter: (v: number) => new Date(v).toLocaleTimeString(intlLocale(), { hour12: false, ...timezoneOption() }) } },
    yAxis: { type: 'value', axisLabel: { fontSize: 10 } },
    series: [
      { name: t('waf.chart.rps'), type: 'line', data: series[0], showSymbol: false, smooth: true, areaStyle: { opacity: 0.12 }, lineStyle: { color: '#3b82f6' }, itemStyle: { color: '#3b82f6' } },
      { name: t('waf.chart.baseline'), type: 'line', data: series[1], showSymbol: false, smooth: true, lineStyle: { color: '#94a3b8', type: 'dashed', width: 1 }, itemStyle: { color: '#94a3b8' } },
    ],
    tooltip: { trigger: 'axis' },
    legend: { show: false },
  })
}

const pushPoint = (rps: number, base: number) => {
  const t = Date.now()
  series[0].push([t, +rps || 0])
  series[1].push([t, +base || 0])
  for (const s of series) if (s.length > 120) s.shift()
  updateChart()
}

const ensureChart = async () => {
  if (chart || !rpsBox.value) return
  const echarts = await import('../utils/trendCharts')
  chart = echarts.init(rpsBox.value)
  ro = new ResizeObserver(() => {
    if (rpsBox.value && rpsBox.value.clientWidth > 0) chart?.resize()
  })
  ro.observe(rpsBox.value)
  updateChart()
}

// ---- 数据加载 ----
const applyBlocks = (p: any) => {
  if (!p) return
  blocks.blockIps = p.blockIps || []
  blocks.blockCountries = p.blockCountries || []
}
// 策略读取：首屏/激活刷新失败保持默认值或旧值（调用方统一兜底），静默不弹全局提示
const loadPolicy = async (withDraft = false) => {
  const p = await getQuiet<any>('/api/security/policy')
  applyBlocks(p)
  Object.assign(pol, {
    enabled: p.enabled, observe: p.observe, autoBan: p.autoBan, siteAutoBan: !!p.siteAutoBan,
    ccEnabled: p.ccEnabled, ccRate: p.ccRate, ccBurst: p.ccBurst, status: p.status,
    realIpEnabled: p.realIpEnabled !== false, realIpHeader: p.realIpHeader || 'CF-Connecting-IP',
    realIpFrom: p.realIpFrom || [],
  })
  if (withDraft) {
    whitelistText.value = (p.whitelist || []).join('\n')
    realIpFromText.value = (p.realIpFrom || []).join('\n')
  }
}
// 自动封禁/到期回收频繁发生：只同步封禁列表，不动用户正在编辑的策略开关
// （WS 快照 / 首屏快照都会触发，属后台自动刷新 → 静默）
const refreshBlocks = async () => {
  applyBlocks(await getQuiet<any>('/api/security/policy'))
}

const syncForm = () => {
  Object.assign(form, {
    enabled: cfg.settings.enabled,
    blockMode: cfg.settings.blockMode,
    banLadder: [...(cfg.settings.banLadder || [])],
    banResetHours: cfg.settings.banResetHours,
    exempt: [...(cfg.settings.exempt || [])],
  })
  ladderText.value = (cfg.settings.banLadder || []).join(',')
  exemptText.value = (cfg.settings.exempt || []).join('\n')
}

// 轮询只刷新统计与规则表，不覆盖正在编辑的策略草稿（编辑中的值以表单为准）
const loadWaf = async (withDraft = false) => {
  const r = await getQuiet<any>('/api/waf/view')
  if (!r?.config) return
  Object.assign(cfg.settings, r.config.settings || {})
  cfg.rules = r.config.rules || []
  Object.assign(stats, r.stats || {})
  if (withDraft) syncForm()
}

const loadHits = async (showSpin = false) => {
  if (showSpin) hitsLoading.value = true
  const q: any = { limit: HITS_LIMIT }
  if (filter.category) q.category = filter.category
  if (filter.ip.trim()) q.ip = filter.ip.trim()
  try {
    const r = await getQuiet<any>('/api/waf/hits', q)
    hits.value = (r || []).map((h: LogHit, i: number) => ({ ...h, _k: h.time + '-' + h.ruleId + '-' + i }))
  } finally {
    if (showSpin) hitsLoading.value = false
  }
}

// 自动封禁 / 到期回收都发生在后端：快照里的计数变了就同步一次封禁列表（限 3s 一次）
let lastPolicySync = 0
const onSnap = (m: any) => {
  if (!m || !m.time) return
  snap.value = m
  pushPoint(m.rps, m.baselineRps)
  const pv = m.policy || {}
  const want = (pv.blockedIps || 0) + (pv.blockedCountries || 0)
  const have = blocks.blockIps.length + blocks.blockCountries.length
  if (want !== have && Date.now() - lastPolicySync > 3000) {
    lastPolicySync = Date.now()
    refreshBlocks().catch(() => { /* 下一轮快照再试 */ })
  }
}

// 轮询：统计与规则 10s 一次；攻击日志只在日志标签页激活时刷
const pollTick = () => Promise.allSettled([
  loadWaf(false),
  loadLogCounts(),
  ...(tab.value === 'logs' && logsSub.value === 'hits' ? [loadHits()] : []),
])
const pageVisible = usePolling(pollTick, 10000, { immediate: false, enabled: () => ready.value })

const firstLoad = async () => {
  await Promise.all([
    loadPolicy(true).catch(() => { /* 首屏失败保持默认 */ }),
    loadWaf(true).catch(() => { /* 首屏失败保持默认 */ }),
    loadLogCounts().catch(() => { /* 首屏失败保持 0，轮询重试 */ }),
    getQuiet<any>('/api/security/overview').then(m => { if (m?.time) onSnap(m) }).catch(() => { /* 由 ws 兜底 */ }),
  ])
  loading.value = false
  ready.value = true
}

// 首帧请求慢时切走再回来，复用在途加载；旧的回调不能重新建立订阅。
let initialLoad: Promise<void> | undefined
onMounted(() => { ensureChart().catch(() => { /* 图表初始化失败不影响数据 */ }) })
watch(pageVisible, async (visible, _, cleanup) => {
  if (!visible) return
  let disposed = false
  let stopWs: (() => void) | undefined
  cleanup(() => { disposed = true; stopWs?.() })
  if (!ready.value) {
    await (initialLoad ??= firstLoad())
  } else {
    loadPolicy(false).catch(() => { /* 静默 */ })
    getQuiet<any>('/api/security/overview').then(m => { if (m?.time) onSnap(m) }).catch(() => { /* 静默 */ })
  }
  if (disposed) return
  stopWs = wsTopic('security', onSnap)
  await nextTick()
  if (!disposed && tab.value === 'overview') chart?.resize()
}, { immediate: true })

onUnmounted(() => {
  ro?.disconnect()
  chart?.dispose()
  chart = null
})

watch([tab, logsSub], ([key, sub]) => {
  if (key === 'overview') {
    ensureChart().then(() => nextTick(() => chart?.resize())).catch(() => { /* 忽略 */ })
  } else if (key === 'logs') {
    loadLogCounts().catch(() => { /* 静默，轮询重试 */ })
    if (sub === 'hits') loadHits(true).catch(() => { /* 已在表格内提示 */ })
  }
})

// ---- 处置动作 ----
const askBlockIp = async (ip: string, reason: string, minutes = ipMinutes.value, site = '') => {
  if (!ip) { message.warning(t('waf.toast.ipRequired')); return }
  let warn = ''
  try {
    const r = await post<any>('/api/security/dryrun', { kind: 'ip', value: ip, site })
    warn = t('edge.dryrun', { requests: r.requests, ips: r.ips, pct: Number(r.okPct).toFixed(1) }) + ' ' + (r.warning || '')
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('waf.toast.dryrunFailed')); return
  }
  const duration = minutes ? t('waf.duration.minutes', { n: minutes }) : t('waf.duration.permanent')
  Modal.confirm({
    title: t('waf.modal.blockIpTitle', { ip }) + ' · ' + (site || t('edge.globalScope')),
    content: (warn ? t('waf.modal.dryrunWarning', { warning: warn }) : '') + t('waf.modal.blockIpContent', { duration }),
    okText: t('waf.modal.confirmBlock'), okType: 'danger', cancelText: t('common.cancel'),
    onOk: async () => {
      await post('/api/security/block/ip', { value: ip, minutes, reason, site })
      message.success(t('waf.toast.blocked'))
      ipInput.value = ''
      await refreshBlocks()
    },
  })
}

const askBlockCountry = async (code: string) => {
  let r: any = {}
  try {
    r = await post<any>('/api/security/dryrun', { kind: 'country', value: code })
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('waf.toast.dryrunFailed')); return
  }
  Modal.confirm({
    title: t('waf.modal.blockCountryTitle', { code }),
    content: t('waf.modal.blockCountryContent', {
      requests: r.requests || 0,
      okPct: (r.okPct || 0).toFixed(1),
      cidrs: r.matchedCidrs || 0,
      warning: r.warning || '',
    }),
    okText: t('waf.modal.confirmBlock'), okType: 'danger', cancelText: t('common.cancel'),
    onOk: async () => {
      await post('/api/security/block/country', { value: code, minutes: 60, reason: t('waf.reason.manualCountry') })
      message.success(t('waf.toast.blockedCountry', { code }))
      await refreshBlocks()
    },
  })
}

const unblock = async (row: any) => {
  const url = row.kind === 'country' ? '/api/security/unblock/country' : '/api/security/unblock/ip'
  await post(url, { value: row.value, site: row.site })
  message.success(t('waf.toast.unblocked'))
  await refreshBlocks()
}

const savePolicy = async () => {
  savingPolicy.value = true
  try {
    const wl = whitelistText.value.split('\n').map(s => s.trim()).filter(Boolean)
    const realIpFrom = realIpFromText.value.split('\n').map(s => s.trim()).filter(Boolean)
    await put('/api/security/policy', {
      ...pol,
      whitelist: wl,
      realIpFrom,
    })
    message.success(t('waf.toast.policyApplied'))
    await loadPolicy(true)
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('waf.toast.applyFailed'))
  } finally {
    savingPolicy.value = false
  }
}

// ---- 规则与检测策略 ----
const saveSettings = async () => {
  const ladder = ladderText.value.split(',').map(s => parseInt(s.trim(), 10)).filter(n => !isNaN(n))
  const payload: Settings = {
    ...form,
    banLadder: ladder.length ? ladder : [10, 60, 1440],
    exempt: exemptText.value.split(/[\n,]/).map(s => s.trim()).filter(Boolean),
  }
  savingWaf.value = true
  try {
    await put('/api/waf/settings', payload)
    message.success(t('waf.toast.settingsSaved'))
    await loadWaf(true)
  } catch { /* 拦截器已提示 */ } finally { savingWaf.value = false }
}

const updateRule = async (r: Rule, enabled: boolean, action: string) => {
  try {
    await put('/api/waf/rule', { id: r.id, enabled, action })
    await loadWaf(false)
  } catch { /* 已提示 */ }
}

const openAdd = () => {
  draft.name = ''
  draft.pattern = ''
  draft.scope = ['query']
  draft.action = 'observe'
  draft.severity = 'medium'
  addOpen.value = true
}

const submitRule = async () => {
  if (!draft.name.trim() || !draft.pattern.trim()) { message.warning(t('waf.toast.nameRequired')); return }
  if (!draft.scope.length) { message.warning(t('waf.toast.scopeRequired')); return }
  adding.value = true
  try {
    await post('/api/waf/rule', draft)
    message.success(t('waf.toast.ruleAdded'))
    addOpen.value = false
    await loadWaf(false)
  } catch { /* 已提示 */ } finally { adding.value = false }
}

const removeRule = (r: Rule) => {
  Modal.confirm({
    title: t('waf.modal.deleteRuleTitle', { name: r.name }), okType: 'danger', okText: t('common.delete'), cancelText: t('common.cancel'),
    onOk: async () => {
      await del('/api/waf/rule/' + encodeURIComponent(r.id))
      message.success(t('waf.toast.deleted'))
      await loadWaf(false)
    },
  })
}

// ---- 规则测试 ----
const openTest = () => {
  testDone.value = false
  testHits.value = []
  testOpen.value = true
}

const fillSample = (kind: string) => {
  const samples: any = {
    sqli: { method: 'GET', path: "/search?q=1%27%20OR%201%3D1--", ua: 'Mozilla/5.0' },
    xss: { method: 'GET', path: '/search?q=%3Cscript%3Ealert(1)%3C/script%3E', ua: 'Mozilla/5.0' },
    lfi: { method: 'GET', path: '/download?file=../../../../etc/passwd', ua: 'Mozilla/5.0' },
    scanner: { method: 'GET', path: '/', ua: 'sqlmap/1.7.2#stable (https://sqlmap.org)' },
  }
  Object.assign(test, samples[kind])
}

const runTest = async () => {
  if (!test.path.trim()) { message.warning(t('waf.toast.pathRequired')); return }
  testing.value = true
  try {
    const r = await post<any>('/api/waf/test', test)
    testHits.value = r.hits || []
    testDone.value = true
  } catch { /* 已提示 */ } finally { testing.value = false }
}
</script>

<style scoped>
.waf-page { display: flex; flex-direction: column; gap: 12px; }
.banner { margin-bottom: 0; }
.ban-scope { width: 100%; margin-top: 10px; }
/* 指标卡沿用主机页规格：全站同一套字号/高度，合并后两侧数据看起来是一套系统 */
.stat { height: 86px; }
.stat-label { font-size: 12px; color: var(--color-slate); }
.stat-value { font-size: 24px; font-weight: 600; line-height: 1.25; color: var(--color-ink); font-variant-numeric: tabular-nums; }
.unit { font-size: 12px; font-weight: 400; color: var(--color-slate); margin-left: 3px; }
.stat-sub { font-size: 12px; color: var(--color-slate); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.waf-tabs :deep(.ant-tabs-nav) { margin-bottom: 8px; }
.logs-tab-label { display: inline-flex; align-items: center; gap: 3px; }
.logs-tab-tag { margin: 0; font-size: 11px; line-height: 18px; }
.logs-tab-caret { font-size: 10px; color: var(--color-slate); }
.tab-body { display: flex; flex-direction: column; gap: 12px; }
.chart { height: 240px; }
.hint { color: var(--color-slate); font-size: 12px; margin-top: 4px; }
.dim { color: var(--color-slate); font-size: 12px; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12px; }
.cc { margin-left: 4px; }
.pct { color: var(--color-slate); font-size: 12px; }
.detail { margin-right: 8px; }
.mini-act { font-size: 12px; }
.rule-name { font-size: 13px; }
.rule-desc { font-size: 12px; color: var(--color-slate); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 420px; }
.snippet { font-size: 12px; color: #ef4444; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 460px; }
.ellipsis { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.hits-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-bottom: 8px; }
.hits-bar .cap-hint { flex-basis: 100%; margin: 0; }
.test-result { margin-top: 16px; }
.test-hit { margin-top: 6px; font-size: 12px; display: flex; gap: 6px; align-items: center; }
.form-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(180px, 100%), 1fr)); gap: 0 14px; }
.form-grid.four { grid-template-columns: repeat(auto-fit, minmax(min(140px, 100%), 1fr)); }
.sub-collapse { margin-bottom: 8px; }
.sub-collapse :deep(.ant-collapse-header) { padding-inline: 0 !important; color: var(--color-slate); font-size: 12px; }
.sub-collapse :deep(.ant-collapse-content-box) { padding-inline: 0 !important; }
.mod-collapse { background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards); }
.mod-collapse :deep(.ant-collapse-header) { font-weight: 500; }
.tag-inline { margin-inline-start: 8px; }

/* 生效链路条：把「检测 → 自动封禁 → nginx 下发」画成一条可见的线 */
.pipeline {
  display: flex; align-items: center; flex-wrap: wrap; gap: 8px;
  padding: 10px 12px; font-size: 12px;
  background: var(--surface-card); border: 1px solid var(--border-card); border-radius: var(--radius-cards);
}
.pipe-title { color: var(--color-slate); font-weight: 500; }
.pipe-node { display: inline-flex; align-items: center; gap: 6px; padding: 2px 9px; border-radius: 999px; background: rgba(128, 128, 128, 0.09); color: var(--color-ink); }
.pipe-dot { width: 6px; height: 6px; border-radius: 50%; background: #94a3b8; display: inline-block; }
.pipe-node.on .pipe-dot { background: #10b981; }
.pipe-node.warn .pipe-dot { background: #f59e0b; }
.pipe-node.off { color: var(--color-slate); }
.pipe-arrow { color: var(--color-slate); }

@media (max-width: 767px) {
  /* 观察模式横幅在窄屏把操作按钮放到正文下方，避免挤压说明文字 */
  .banner { flex-wrap: wrap; }
  .banner :deep(.ant-alert-action) { margin-inline-start: 0; width: 100%; margin-top: 8px; }
  .banner :deep(.ant-alert-action .ant-btn) { width: 100%; }
  .stat { height: auto; min-height: 76px; }
  .stat-value { font-size: 20px; }
  .chart { height: 200px; }
  /* 手动处置：IP 输入独占一行，时长与封禁按钮各半，避免整组输入被压扁 */
  .waf-page :deep(.ant-input-group-compact) { display: flex; flex-wrap: wrap; gap: 8px; }
  .waf-page :deep(.ant-input-group-compact > .ant-input) { flex: 1 1 100%; width: 100% !important; border-radius: 8px !important; }
  .waf-page :deep(.ant-input-group-compact > .ant-select) { flex: 1 1 calc(50% - 4px); width: auto !important; }
  .waf-page :deep(.ant-input-group-compact > .ant-btn) { flex: 1 1 calc(50% - 4px); width: auto !important; border-radius: 8px !important; }
}
</style>
