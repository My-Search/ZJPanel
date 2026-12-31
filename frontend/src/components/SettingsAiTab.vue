<template>
  <!-- 设置页「运维Agent」下拉二级菜单选中后渲染的单页内容；
       page 由父组件（SettingsPage 的下拉菜单）决定，本组件不再自带子标签 -->
  <a-card v-if="page === 'llm'" size="small" :title="t('settings.ai.llm.title')" class="ai-card ai-card-narrow">
    <a-alert
      v-if="providers.length && activeProvider && !activeProvider.ready"
      type="warning"
      show-icon
      :message="activeProvider.hint || t('settings.ai.llm.notReady')"
      style="margin-bottom: 12px"
    />
    <div class="ai-llm-bar">
      <a-button size="small" type="primary" @click="openProvider(null)"><PlusOutlined /> {{ t('settings.ai.llm.addProvider') }}</a-button>
    </div>
    <div class="ai-llm-list">
      <div v-for="p in providers" :key="p.id" class="ai-llm-row" :class="{ active: p.active }">
        <div class="ai-llm-main">
          <div class="ai-llm-top">
            <b class="ai-llm-name">{{ p.name }}</b>
            <a-tag v-if="p.active" color="blue" style="margin-right: 0">{{ t('settings.ai.llm.inUse') }}</a-tag>
            <a-tag v-if="!p.ready" color="orange" style="margin-right: 0" :title="p.hint">{{ t('settings.ai.llm.notReady') }}</a-tag>
          </div>
          <div class="ai-llm-meta">
            <span class="ai-llm-model">{{ p.model }}</span>
            <span class="ai-llm-sep">·</span>
            <span class="ai-llm-url">{{ p.baseURL }}</span>
            <span class="ai-llm-sep">·</span>
            <span>{{ t('settings.ai.llm.contextShort', { n: p.contextTokens }) }}</span>
          </div>
        </div>
        <a-space :size="8" wrap class="ai-llm-actions">
          <a-button
            size="small"
            :type="p.active ? 'default' : 'primary'"
            :disabled="p.active"
            :loading="usingId === p.id"
            @click="useProvider(p)"
          >{{ t('settings.ai.llm.use') }}</a-button>
          <a-button size="small" :loading="testingId === p.id" @click="testProvider(p)">{{ t('settings.ai.llm.test') }}</a-button>
          <a-button size="small" @click="openProvider(p)">{{ t('common.edit') }}</a-button>
          <a-popconfirm :title="t('settings.ai.llm.deleteConfirm')" @confirm="removeProvider(p)">
            <a-button size="small" danger>{{ t('common.delete') }}</a-button>
          </a-popconfirm>
        </a-space>
      </div>
      <div v-if="!providers.length" class="ai-mem-empty">{{ t('settings.ai.llm.empty') }}</div>
    </div>
    <!-- 思考强度为全局配置（切换提供商不改变候选档位与默认档位） -->
    <a-form layout="vertical" style="margin-top: 16px">
      <a-form-item :label="t('settings.ai.llm.reasoningEffort')">
        <div class="ai-eff-tags">
          <a-tag
            v-for="e in llm.reasoningEfforts"
            :key="e"
            :closable="llm.reasoningEfforts.length > 1"
            :color="e === llm.defaultReasoningEffort ? 'blue' : undefined"
            @close="removeEffort(e)"
          >
            {{ e }}<span v-if="effortLabel(e) && effortLabel(e) !== e" class="ai-eff-cn">{{ effortLabel(e) }}</span>
          </a-tag>
        </div>
        <a-space class="ai-eff-add">
          <a-input
            v-model:value="newEffort"
            size="small"
            class="ai-eff-input"
            :placeholder="t('settings.ai.llm.effortPlaceholder')"
            @press-enter="addEffort"
          />
          <a-button size="small" @click="addEffort">{{ t('common.add') }}</a-button>
        </a-space>
        <p class="ai-hint">{{ t('settings.ai.llm.effortHint') }}</p>
        <div class="ai-eff-legend">
          <div class="ai-eff-legend-title">{{ t('settings.ai.llm.effortLegend') }}</div>
          <div v-for="d in EFFORT_DOCS" :key="d.key" class="ai-eff-legend-row">
            <span class="ai-eff-legend-key">{{ d.key }}</span>
            <span class="ai-eff-legend-name">{{ d.name }}</span>
            <span class="ai-eff-legend-desc">{{ d.desc }}</span>
          </div>
        </div>
        <div class="ai-eff-default">
          <span class="ai-eff-default-label">{{ t('settings.ai.llm.defaultEffortLabel') }}</span>
          <a-select v-model:value="llm.defaultReasoningEffort" class="ai-eff-select" :options="effortOptions" />
          <span class="ai-hint ai-eff-default-hint">{{ t('settings.ai.llm.defaultEffortHint') }}</span>
        </div>
      </a-form-item>
      <a-space>
        <a-button type="primary" :loading="savingLLM" @click="saveEfforts">{{ t('settings.ai.llm.saveEfforts') }}</a-button>
      </a-space>
      <p class="ai-hint">{{ t('settings.ai.llm.compatHint') }}</p>
    </a-form>
  </a-card>

  <a-card v-else-if="page === 'agent'" size="small" :title="t('settings.ai.pages.agent')" class="ai-card ai-card-narrow">
    <a-alert
      type="info"
      show-icon
      :message="t('settings.ai.agent.alert')"
      style="margin-bottom: 14px"
    />
    <a-form layout="vertical">
      <a-form-item :label="t('settings.ai.agent.eventEnabled')">
        <a-switch v-model:checked="agent.eventEnabled" />
        <span class="ai-switch-hint">{{ t('settings.ai.agent.eventEnabledHint') }}</span>
      </a-form-item>
      <a-form-item :label="t('settings.ai.agent.eventGroups')">
        <div class="ai-ev-list">
          <div v-for="g in eventGroups" :key="g.group" class="ai-ev-group">
            <div class="ai-ev-group-head">
              <a-checkbox
                :checked="groupChecked(g)"
                :indeterminate="groupIndeterminate(g)"
                @change="(ev: any) => toggleEventGroup(g, !!ev.target.checked)"
              >{{ g.group }}</a-checkbox>
              <span class="ai-ev-group-count">{{ groupEnabled(g) }}/{{ g.events.length }}</span>
            </div>
            <a-checkbox
              v-for="e in g.events"
              :key="e.key"
              class="ai-ev-item"
              :checked="!!agent.events[e.key]"
              @change="(ev: any) => (agent.events[e.key] = !!ev.target.checked)"
            >{{ e.desc }}<span class="ai-ev-topic">{{ e.key }}</span></a-checkbox>
          </div>
        </div>
        <p class="ai-hint">{{ t('settings.ai.agent.eventGroupsHint') }}</p>
      </a-form-item>
      <a-alert type="warning" show-icon :message="t('opsRecords.autoWarning')" style="margin-bottom: 12px" />
      <a-form-item :label="t('settings.ai.agent.defenseMode')">
        <a-radio-group v-model:value="agent.defenseMode">
          <a-radio value="observe">{{ t('settings.ai.agent.defenseObserve') }}</a-radio>
          <a-radio value="confirm">{{ t('settings.ai.agent.defenseConfirm') }}</a-radio>
          <a-radio value="auto">{{ t('settings.ai.agent.defenseAuto') }}</a-radio>
        </a-radio-group>
        <p class="ai-hint">{{ t('settings.ai.agent.defenseHint') }}</p>
      </a-form-item>
      <a-form-item :label="t('settings.ai.agent.attackMode')">
        <a-radio-group v-model:value="agent.attackMode">
          <a-radio value="auto">{{ t('settings.ai.agent.attackAuto') }}</a-radio>
          <a-radio value="confirm">{{ t('settings.ai.agent.attackConfirm') }}</a-radio>
          <a-radio value="observe">{{ t('settings.ai.agent.attackObserve') }}</a-radio>
        </a-radio-group>
        <p class="ai-hint">{{ t('settings.ai.agent.attackHint') }}</p>
      </a-form-item>
      <a-form-item :label="t('settings.ai.agent.eventEffort')">
        <a-select v-model:value="agent.reasoningEffort" class="ai-eff-select" :options="eventEffortOptions" />
        <p class="ai-hint">{{ t('settings.ai.agent.eventEffortHint') }}</p>
      </a-form-item>
      <a-form-item :label="t('settings.ai.agent.customEffort')">
        <a-select v-model:value="agent.customEffort" class="ai-eff-select" :options="eventEffortOptions" />
        <p class="ai-hint">{{ t('settings.ai.agent.customEffortHint') }}</p>
      </a-form-item>
      <a-form-item>
        <a-switch v-model:checked="agent.allowSSHExec" />
        <span class="ai-switch-hint">{{ t('settings.ai.agent.allowSshExec') }}</span>
      </a-form-item>
      <a-form-item>
        <a-switch v-model:checked="agent.allowDestructive" />
        <span class="ai-switch-hint">{{ t('settings.ai.agent.allowDestructive') }}</span>
      </a-form-item>
      <a-button type="primary" :loading="savingAgent" @click="saveAgent">{{ t('settings.ai.agent.save') }}</a-button>
    </a-form>
  </a-card>

  <a-card v-else-if="page === 'session'" size="small" :title="t('settings.ai.pages.session')" class="ai-card ai-card-narrow">
    <a-form layout="vertical">
      <a-form-item :label="t('settings.ai.session.retentionDays')">
        <a-select v-model:value="agent.sessionRetentionDays" style="max-width: 240px">
          <a-select-option :value="0">{{ t('settings.ai.session.forever') }}</a-select-option>
          <a-select-option :value="7">{{ t('settings.ai.session.days7') }}</a-select-option>
          <a-select-option :value="30">{{ t('settings.ai.session.days30') }}</a-select-option>
          <a-select-option :value="90">{{ t('settings.ai.session.days90') }}</a-select-option>
          <a-select-option :value="365">{{ t('settings.ai.session.days365') }}</a-select-option>
        </a-select>
        <p class="ai-hint">{{ t('settings.ai.session.retentionHint') }}</p>
      </a-form-item>
      <a-button type="primary" :loading="savingAgent" @click="saveAgent">{{ t('settings.ai.session.save') }}</a-button>
    </a-form>
  </a-card>

  <a-card v-else-if="page === 'kb'" size="small" :title="t('settings.ai.kb.title')" class="ai-card">
    <a-alert
      type="info"
      show-icon
      :message="t('settings.ai.kb.alert')"
      style="margin-bottom: 12px"
    />
    <div class="ai-kb-bar">
      <a-input-search v-model:value="kbQuery" :placeholder="t('settings.ai.kb.searchPlaceholder')" size="small" style="max-width: 240px" allow-clear @search="loadKnowledge(kbQuery)" />
      <a-button size="small" type="primary" @click="openKB(null)"><PlusOutlined /> {{ t('settings.ai.kb.create') }}</a-button>
    </div>
    <div class="ai-kb-list">
      <div v-for="k in knowledge" :key="k.id" class="ai-kb-row">
        <div class="ai-kb-main">
          <div class="ai-kb-top">
            <b class="ai-kb-title">{{ k.title }}</b>
            <a-tag v-if="k.persistent" color="gold" style="margin-right: 0">{{ t('settings.ai.kb.persistent') }}</a-tag>
            <a-tag v-for="tg in kbTagList(k.tags)" :key="tg" style="margin-right: 0">{{ tg }}</a-tag>
          </div>
          <div class="ai-kb-content">{{ k.content }}</div>
          <div class="ai-kb-time">{{ t('settings.ai.kb.updated', { time: fmtTime(k.updatedAt) }) }}</div>
        </div>
        <a-space size="4">
          <a-button size="small" @click="openKB(k)">{{ t('common.edit') }}</a-button>
          <a-popconfirm :title="t('settings.ai.kb.deleteConfirm')" @confirm="removeKnowledge(k.id)">
            <a-button size="small" danger>{{ t('common.delete') }}</a-button>
          </a-popconfirm>
        </a-space>
      </div>
      <div v-if="!knowledge.length" class="ai-mem-empty">{{ t('settings.ai.kb.empty') }}</div>
    </div>
  </a-card>

  <a-card v-else-if="page === 'memory'" size="small" :title="t('settings.ai.pages.memory')" class="ai-card ai-card-fill">
    <div class="ai-mem-bar">
      <a-input-search v-model:value="memQuery" :placeholder="t('settings.ai.memory.searchPlaceholder')" size="small" @search="loadMemories(memQuery)" />
    </div>
    <div class="ai-mem-list">
      <div
        v-for="m in memories"
        :key="m.id"
        class="ai-mem-row ai-mem-row-click"
        role="button"
        tabindex="0"
        :title="t('settings.ai.memory.previewTooltip')"
        @click="openMemory(m)"
        @keydown.enter="openMemory(m)"
      >
        <div class="ai-mem-main">
          <div v-if="m.kind" class="ai-kb-time">{{ t(`opsRecords.kind.${m.kind}`) }} · {{ m.source }}<span v-if="m.expiresAt"> · {{ t('opsRecords.until', { time: fmtTime(m.expiresAt) }) }}</span></div>
          <div class="ai-mem-key">{{ m.key }} <a-tag v-if="m.scope === 'host'" style="margin-right: 0">{{ t('settings.ai.memory.hostTag', { id: m.refId }) }}</a-tag></div>
          <div class="ai-mem-content">{{ m.content }}</div>
        </div>
        <!-- 删除按钮独立命中，避免点它时同时打开预览 -->
        <a-popconfirm :title="t('settings.ai.memory.deleteConfirm')" @confirm="deleteMemory(m.id)">
          <a class="ai-mem-del" @click.stop><DeleteOutlined /></a>
        </a-popconfirm>
      </div>
      <div v-if="!memories.length" class="ai-mem-empty">{{ t('settings.ai.memory.empty') }}</div>
    </div>
  </a-card>

  <a-card v-else-if="page === 'inspect'" size="small" :title="t('settings.ai.pages.inspect')" class="ai-card">
    <a-alert
      type="info"
      show-icon
      :message="t('settings.ai.inspect.alert')"
      style="margin-bottom: 12px"
    />
    <div class="ai-inspect-bar">
      <a-button size="small" type="primary" @click="openInspect(null)"><PlusOutlined /> {{ t('settings.ai.inspect.create') }}</a-button>
    </div>
    <div class="ai-inspect-list">
      <div v-for="ins in inspects" :key="ins.id" class="ai-inspect-row">
        <div class="ai-inspect-main">
          <div class="ai-inspect-top">
            <a-switch size="small" :checked="ins.enabled" @change="(v: any) => toggleInspect(ins, !!v)" />
            <b class="ai-inspect-name">{{ ins.name }}</b>
            <code class="ai-inspect-cron">{{ ins.cron }}</code>
          </div>
          <div class="ai-inspect-meta">
            <a-tag :color="modeColor(ins.defenseMode)" style="margin-right: 4px">{{ opsModeLabel(ins.defenseMode) || t('settings.ai.inspect.defaultMode') }}</a-tag>
            <a-tag v-for="k in ins.items" :key="k" style="margin-right: 4px">{{ itemTitle(k) }}</a-tag>
            <span class="ai-inspect-next">{{ t('settings.ai.inspect.next', { time: fmtNext(ins.next) }) }}</span>
          </div>
        </div>
        <a-space size="4">
          <a-tooltip :title="t('settings.ai.inspect.runTooltip')">
            <a-button size="small" :loading="runningId === ins.id" @click="runNow(ins)"><ThunderboltOutlined /></a-button>
          </a-tooltip>
          <a-button size="small" @click="openInspect(ins)">{{ t('common.edit') }}</a-button>
          <a-popconfirm :title="t('settings.ai.inspect.deleteConfirm')" @confirm="removeInspect(ins.id)">
            <a-button size="small" danger>{{ t('common.delete') }}</a-button>
          </a-popconfirm>
        </a-space>
      </div>
      <div v-if="!inspects.length" class="ai-mem-empty">{{ t('settings.ai.inspect.empty') }}</div>
    </div>
  </a-card>

  <a-card v-else-if="page === 'extmcp'" size="small" :title="t('settings.ai.extmcp.title')" class="ai-card">
    <a-alert
      type="info"
      show-icon
      :message="t('settings.ai.extmcp.alert')"
      style="margin-bottom: 12px"
    />
    <div class="ai-ext-global">
      <a-switch :checked="extAllowStdio" :loading="extStdioSaving" @change="(v: any) => toggleAllowStdio(!!v)" />
      <span class="ai-switch-hint">
        {{ t('settings.ai.extmcp.allowStdio') }}
      </span>
    </div>
    <div class="ai-ext-bar">
      <a-button size="small" type="primary" @click="openExt(null)"><PlusOutlined /> {{ t('settings.ai.extmcp.addServer') }}</a-button>
      <a-button size="small" @click="openExtImport"><ImportOutlined /> {{ t('settings.ai.extmcp.import') }}</a-button>
      <a-button size="small" :loading="extLoading" @click="loadExt">{{ t('settings.ai.extmcp.refresh') }}</a-button>
    </div>
    <div class="ai-ext-list">
      <div v-for="s in extServers" :key="s.id" class="ai-ext-row">
        <div class="ai-ext-main">
          <div class="ai-ext-top">
            <a-badge :status="extBadge(s)" />
            <b class="ai-ext-name">{{ s.name }}</b>
            <code class="ai-ext-id">{{ s.id }}</code>
            <a-tag color="blue" style="margin-right: 0">{{ extTransportLabel(s.transport) }}</a-tag>
            <a-tag v-if="!s.enabled" style="margin-right: 0">{{ t('common.disabled') }}</a-tag>
            <a-tag v-if="s.toolMode === 'readonly'" color="green" style="margin-right: 0">{{ t('settings.ai.extmcp.readOnlyTag') }}</a-tag>
            <a-tag v-if="s.allowBackgroundAuto" color="orange" style="margin-right: 0">{{ t('settings.ai.extmcp.backgroundTag') }}</a-tag>
          </div>
          <div class="ai-ext-url">{{ s.transport === 'stdio' ? [s.command, ...(s.args || [])].join(' ') : s.url }}</div>
          <div class="ai-ext-meta">
            {{ t('settings.ai.extmcp.statusSummary', { tools: s.status.toolCount, readOnly: s.status.readOnlyCount, synced: syncedText(s) }) }}
            <span v-if="s.status.protocol">{{ t('settings.ai.extmcp.protocolSuffix', { protocol: s.status.protocol }) }}</span>
          </div>
          <div v-if="s.status.stale" class="ai-ext-warn">{{ t('settings.ai.extmcp.staleWarning') }}</div>
          <div v-if="s.status.error" class="ai-ext-err">{{ t('settings.ai.extmcp.syncError', { error: s.status.error }) }}</div>
          <div v-if="s.status.lastCallError" class="ai-ext-err">{{ t('settings.ai.extmcp.lastCall', { error: s.status.lastCallError }) }}</div>
        </div>
        <a-space size="4" wrap>
          <a-button size="small" :loading="extSyncId === s.id" @click="syncExt(s.id)">{{ t('settings.ai.extmcp.syncTools') }}</a-button>
          <a-button size="small" @click="openExt(s)">{{ t('common.edit') }}</a-button>
          <a-popconfirm :title="t('settings.ai.extmcp.deleteServerConfirm')" @confirm="removeExt(s.id)">
            <a-button size="small" danger>{{ t('common.delete') }}</a-button>
          </a-popconfirm>
        </a-space>
      </div>
      <div v-if="!extServers.length" class="ai-mem-empty">
        {{ t('settings.ai.extmcp.empty') }}
      </div>
    </div>
  </a-card>

  <!-- 外部 MCP JSON 导入 -->
  <a-modal v-model:open="extImportOpen" :title="t('settings.ai.extmcp.importTitle')" :width="680" :confirm-loading="extImporting" :ok-text="t('settings.ai.extmcp.importOk')" @ok="doImportExt">
    <a-alert
      type="warning"
      show-icon
      :message="t('settings.ai.extmcp.importAlert')"
      style="margin-bottom: 10px"
    />
    <a-textarea
      v-model:value="extImportText"
      :rows="12"
      spellcheck="false"
      placeholder='{
  "mcpServers": {
    "github": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-github"],
      "env": { "GITHUB_TOKEN": "ghp_xxx" }
    },
    "github-remote": {
      "url": "https://api.githubcopilot.com/mcp/",
      "headers": { "Authorization": "Bearer ghp_xxx" }
    }
  }
}'
    />
    <div style="margin-top: 10px; display: flex; gap: 16px; align-items: center; flex-wrap: wrap">
      <a-checkbox v-model:checked="extImportOverwrite">{{ t('settings.ai.extmcp.importOverwrite') }}</a-checkbox>
      <a-checkbox v-model:checked="extImportAllowPrivate">{{ t('settings.ai.extmcp.importAllowPrivate') }}</a-checkbox>
    </div>
    <div v-if="extImportResult" class="ai-ext-import-result">
      <b>{{ t('settings.ai.extmcp.importResult', { added: extImportResult.added.length, updated: extImportResult.updated.length, skipped: extImportResult.skipped.length }) }}</b>
      <div v-if="extImportResult.added.length">{{ t('settings.ai.extmcp.importAdded', { names: extImportResult.added.join(', ') }) }}</div>
      <div v-if="extImportResult.updated.length">{{ t('settings.ai.extmcp.importUpdated', { names: extImportResult.updated.join(', ') }) }}</div>
      <div v-if="extImportResult.skipped.length">{{ t('settings.ai.extmcp.importSkipped', { names: extImportResult.skipped.join(', ') }) }}</div>
    </div>
  </a-modal>

  <!-- 外部 MCP Server 编辑弹窗 -->
  <a-modal v-model:open="extOpen" :title="extEditing ? t('settings.ai.extmcp.editTitle') : t('settings.ai.extmcp.addTitle')" :width="760" :confirm-loading="extSaving" @ok="saveExt">
    <a-form layout="vertical">
      <div class="ai-ext-grid">
        <a-form-item :label="t('settings.ai.extmcp.formId')" required>
          <a-input v-model:value="extForm.id" :disabled="extEditing" placeholder="github" />
        </a-form-item>
        <a-form-item :label="t('settings.ai.extmcp.formName')" required>
          <a-input v-model:value="extForm.name" placeholder="GitHub" />
        </a-form-item>
        <a-form-item :label="t('settings.ai.extmcp.transport')">
          <a-select v-model:value="extForm.transport" style="width: 100%">
            <a-select-option value="http">{{ t('settings.ai.extmcp.transportHttp') }}</a-select-option>
            <a-select-option value="sse">{{ t('settings.ai.extmcp.transportSse') }}</a-select-option>
            <a-select-option value="stdio">{{ t('settings.ai.extmcp.transportStdio') }}</a-select-option>
          </a-select>
        </a-form-item>
      </div>

      <template v-if="extForm.transport !== 'stdio'">
        <a-form-item :label="extForm.transport === 'sse' ? t('settings.ai.extmcp.sseEndpoint') : t('settings.ai.extmcp.httpEndpoint')" required>
          <a-input v-model:value="extForm.url" placeholder="https://api.githubcopilot.com/mcp/" />
          <p v-if="extForm.transport === 'http'" class="ai-hint">{{ t('settings.ai.extmcp.httpHint') }}</p>
          <p v-else class="ai-hint">{{ t('settings.ai.extmcp.sseHint') }}</p>
        </a-form-item>
        <div class="ai-ext-grid">
          <a-form-item :label="t('settings.ai.extmcp.authMode')">
            <a-select v-model:value="extForm.authMode" style="width: 100%">
              <a-select-option value="none">{{ t('settings.ai.extmcp.authNone') }}</a-select-option>
              <a-select-option value="bearer">Bearer Token</a-select-option>
              <a-select-option value="header">{{ t('settings.ai.extmcp.authHeader') }}</a-select-option>
            </a-select>
          </a-form-item>
          <a-form-item v-if="extForm.authMode !== 'none'" :label="extForm.authMode === 'bearer' ? t('settings.ai.extmcp.tokenLabel') : t('settings.ai.extmcp.authHeaderLabel')">
            <a-input-password
              v-if="extForm.authMode === 'bearer'"
              v-model:value="extForm.token"
              autocomplete="new-password"
              :placeholder="extEditing ? t('settings.ai.extmcp.tokenKeepPlaceholder') : 'ghp_…'"
            />
            <a-input v-else v-model:value="extForm.authHeader" placeholder="X-Api-Key" />
          </a-form-item>
          <a-form-item v-if="extForm.authMode === 'header'" :label="t('settings.ai.extmcp.authHeaderValue')">
            <a-input-password v-model:value="extForm.token" autocomplete="new-password" placeholder="••••••" />
          </a-form-item>
        </div>
        <div v-if="extEditing && extForm.authMode !== 'none'" class="ai-ext-clear">
          <a-checkbox v-model:checked="extClearToken">{{ t('settings.ai.extmcp.clearToken') }}</a-checkbox>
        </div>
      </template>

      <template v-else>
        <a-form-item :label="t('settings.ai.extmcp.command')" required>
          <a-input v-model:value="extForm.command" placeholder="npx" />
        </a-form-item>
        <a-form-item :label="t('settings.ai.extmcp.args')">
          <a-textarea v-model:value="extArgsText" :rows="3" placeholder="-y&#10;@modelcontextprotocol/server-github" />
        </a-form-item>
        <a-form-item :label="t('settings.ai.extmcp.cwd')">
          <a-input v-model:value="extForm.cwd" placeholder="/opt/mcp" />
        </a-form-item>
        <a-form-item :label="t('settings.ai.extmcp.env')">
          <a-textarea v-model:value="extEnvText" :rows="2" placeholder="LOG_LEVEL=info" />
        </a-form-item>
        <a-form-item :label="t('settings.ai.extmcp.secretEnv')">
          <a-textarea v-model:value="extSecretEnvText" :rows="2" placeholder="GITHUB_TOKEN=ghp_xxx" />
        </a-form-item>
        <a-alert type="warning" show-icon :message="t('settings.ai.extmcp.stdioAlert')" style="margin-bottom: 12px" />
      </template>

      <a-collapse ghost style="margin-bottom: 12px">
        <a-collapse-panel key="adv" :header="t('settings.ai.extmcp.advanced')">
          <template v-if="extForm.transport !== 'stdio'">
            <a-form-item :label="t('settings.ai.extmcp.headers')">
              <a-textarea v-model:value="extHeadersText" :rows="2" placeholder="X-MCP-Toolsets: repos,issues,pull_requests" />
            </a-form-item>
            <a-form-item :label="t('settings.ai.extmcp.secretHeaders')">
              <a-textarea v-model:value="extSecretText" :rows="2" placeholder="X-Api-Secret: value" />
            </a-form-item>
          </template>
          <div class="ai-ext-grid">
            <a-form-item :label="t('settings.ai.extmcp.timeout')">
              <a-input-number v-model:value="extForm.timeoutSec" :min="5" :max="120" style="width: 100%" />
            </a-form-item>
          </div>
          <template v-if="extForm.transport !== 'stdio'">
            <a-form-item :label="t('settings.ai.extmcp.proxy')">
              <a-input v-model:value="extForm.proxy" :placeholder="t('settings.ai.extmcp.proxyPlaceholder')" />
              <p class="ai-hint">{{ t('settings.ai.extmcp.proxyHint') }}</p>
            </a-form-item>
            <a-form-item>
              <a-switch v-model:checked="extForm.allowPrivate" />
              <span class="ai-switch-hint">{{ t('settings.ai.extmcp.allowPrivateHint') }}</span>
            </a-form-item>
          </template>
          <a-form-item>
            <a-switch v-model:checked="extForm.allowBackgroundAuto" />
            <span class="ai-switch-hint">{{ t('settings.ai.extmcp.allowBackgroundHint') }}</span>
          </a-form-item>
        </a-collapse-panel>
      </a-collapse>
      <a-form-item :label="t('settings.ai.extmcp.toolScope')">
        <a-radio-group v-model:value="extForm.toolMode">
          <a-radio value="all">{{ t('settings.ai.extmcp.toolScopeAll') }}</a-radio>
          <a-radio value="readonly">{{ t('settings.ai.extmcp.toolScopeReadonly') }}</a-radio>
        </a-radio-group>
        <p class="ai-hint">{{ t('settings.ai.extmcp.toolScopeHint') }}</p>
        <p v-if="extForm.toolMode === 'all' && extReadOnlySet.size === 0" class="ai-hint" style="color: #d46b08">
          {{ t('settings.ai.extmcp.noReadonlyWarning') }}
        </p>
      </a-form-item>
      <a-form-item :label="t('settings.ai.extmcp.toolSelect')">
        <a-space style="margin-bottom: 8px">
          <a-button size="small" :loading="extTesting" @click="testExt">{{ t('settings.ai.extmcp.fetchTools') }}</a-button>
          <a-button v-if="extTools.length" size="small" @click="presetReadOnly">{{ t('settings.ai.extmcp.presetReadonly') }}</a-button>
          <span v-if="extTestError" class="ai-ext-test-err">{{ extTestError }}</span>
        </a-space>
        <div v-if="extTools.length" class="ai-ext-tools">
          <div class="ai-ext-tool-head"><span>{{ t('settings.ai.extmcp.thTool') }}</span><span>{{ t('settings.ai.extmcp.thEnable') }}</span><span>{{ t('settings.ai.extmcp.thReadOnly') }}</span></div>
          <div v-for="tool in extTools" :key="tool.name" class="ai-ext-tool-row">
            <div class="ai-ext-tool-name">
              <b>{{ tool.name }}</b>
              <a-tag v-if="tool.readOnlyHint" color="green" style="margin-left: 6px">{{ t('settings.ai.extmcp.serverReadonly') }}</a-tag>
              <a-tag v-if="tool.destructiveHint" color="red" style="margin-left: 4px">{{ t('settings.ai.extmcp.destructive') }}</a-tag>
              <div class="ai-ext-tool-desc">{{ tool.description }}</div>
            </div>
            <a-checkbox :checked="extEnabledSet.has(tool.name)" @change="(e: any) => setExtEnabled(tool.name, !!e.target.checked)" />
            <a-checkbox :checked="extReadOnlySet.has(tool.name)" @change="(e: any) => setExtReadOnly(tool.name, !!e.target.checked)" />
          </div>
        </div>
        <div v-else class="ai-ext-tools-empty">
          {{ extEditing ? `${t('settings.ai.extmcp.toolsEmptyEdit')} ${extSelectionSummary}` : t('settings.ai.extmcp.toolsEmptyNew') }}
        </div>
      </a-form-item>
      <a-form-item :label="t('common.enable')">
        <a-switch v-model:checked="extForm.enabled" />
      </a-form-item>
    </a-form>
  </a-modal>

  <!-- 知识条目编辑弹窗 -->
  <a-modal v-model:open="kbOpen" :title="kbForm.id ? t('settings.ai.kb.editTitle') : t('settings.ai.kb.createTitle')" :width="640" @ok="saveKB">
    <a-form layout="vertical">
      <a-form-item :label="t('settings.ai.kb.formTitle')" required>
        <a-input v-model:value="kbForm.title" :placeholder="t('settings.ai.kb.titlePlaceholder')" />
      </a-form-item>
      <a-form-item :label="t('settings.ai.kb.tags')">
        <a-input v-model:value="kbForm.tags" :placeholder="t('settings.ai.kb.tagsPlaceholder')" />
      </a-form-item>
      <a-form-item>
        <a-switch v-model:checked="kbForm.persistent" />
        <span class="ai-switch-hint">{{ t('settings.ai.kb.persistentHint') }}</span>
      </a-form-item>
      <a-form-item :label="t('settings.ai.kb.content')" required>
        <a-textarea v-model:value="kbForm.content" :rows="14" :placeholder="t('settings.ai.kb.contentPlaceholder')" />
      </a-form-item>
    </a-form>
  </a-modal>

  <!-- 巡检任务编辑弹窗 -->
  <a-modal v-model:open="inspectOpen" :title="inspectForm.id ? t('settings.ai.inspect.editTitle') : t('settings.ai.inspect.createTitle')" :width="580" @ok="saveInspect">
    <a-form layout="vertical">
      <a-form-item :label="t('settings.ai.inspect.formName')" required>
        <a-input v-model:value="inspectForm.name" :placeholder="t('settings.ai.inspect.namePlaceholder')" />
      </a-form-item>
      <a-form-item :label="t('settings.ai.inspect.cron')" required>
        <a-input v-model:value="inspectForm.cron" placeholder="0 9 * * *" />
        <div class="ai-cron-presets">
          <button
            v-for="p in CRON_PRESETS"
            :key="p.key"
            type="button"
            class="ai-cron-preset"
            :class="{ active: sameCron(inspectForm.cron, p.cron) }"
            :aria-pressed="sameCron(inspectForm.cron, p.cron)"
            :title="p.cron"
            @click="inspectForm.cron = p.cron"
          >
            <span>{{ t(`settings.ai.inspect.cronPresets.${p.key}`) }}</span>
            <code>{{ p.cron }}</code>
          </button>
        </div>
        <p class="ai-hint">{{ t('settings.ai.inspect.cronHint') }}</p>
      </a-form-item>
      <a-form-item :label="t('settings.ai.inspect.items')">
        <div class="ai-ev-list">
          <a-checkbox
            v-for="it in inspectCatalog"
            :key="it.key"
            :checked="inspectForm.items.includes(it.key)"
            @change="(ev: any) => toggleItem(it.key, !!ev.target.checked)"
          >{{ it.title }}<span class="ai-ev-topic">{{ it.hint }}</span></a-checkbox>
        </div>
      </a-form-item>
      <a-form-item :label="t('settings.ai.inspect.customPrompt')">
        <a-textarea v-model:value="inspectForm.customPrompt" :rows="4" :placeholder="t('settings.ai.inspect.customPromptPlaceholder')" />
        <p class="ai-hint">{{ t('settings.ai.inspect.customPromptHint') }}</p>
      </a-form-item>
      <a-form-item :label="t('settings.ai.inspect.defenseMode')">
        <a-select v-model:value="inspectForm.defenseMode" style="width: 100%">
          <a-select-option v-for="m in OPS_MODE_OPTIONS" :key="m.value" :value="m.value">
            {{ t('settings.ai.inspect.modeOption', { label: m.label, hint: m.hint }) }}
          </a-select-option>
        </a-select>
        <p class="ai-hint">{{ t('settings.ai.inspect.defenseModeHint') }}</p>
      </a-form-item>
      <a-form-item :label="t('settings.ai.inspect.host')">
        <a-select v-model:value="inspectForm.hostId" allow-clear :placeholder="t('settings.ai.inspect.allHosts')" style="width: 100%">
          <a-select-option v-for="h in hosts" :key="h.id" :value="h.id">{{ h.name }}</a-select-option>
        </a-select>
        <p class="ai-hint">{{ t('settings.ai.inspect.hostHint') }}</p>
      </a-form-item>
      <a-form-item :label="t('common.enable')">
        <a-switch v-model:checked="inspectForm.enabled" />
      </a-form-item>
    </a-form>
  </a-modal>

  <!-- 模型提供商新增/编辑（API Key 不回显明文，编辑留空 = 沿用已保存的密钥） -->
  <a-modal
    v-model:open="providerOpen"
    :title="providerEditing ? t('settings.ai.llm.editProvider') : t('settings.ai.llm.addProvider')"
    :width="560"
    :confirm-loading="providerSaving"
    :ok-text="t('settings.ai.llm.save')"
    @ok="saveProvider"
  >
    <a-form layout="vertical">
      <a-form-item :label="t('settings.ai.llm.providerName')">
        <a-input v-model:value="providerForm.name" :placeholder="t('settings.ai.llm.providerNamePlaceholder')" />
      </a-form-item>
      <a-form-item :label="t('settings.ai.llm.baseUrl')">
        <a-input v-model:value="providerForm.baseURL" :placeholder="t('settings.ai.llm.baseUrlPlaceholder')" />
      </a-form-item>
      <a-form-item :label="providerForm.apiKeySet ? t('settings.ai.llm.apiKeyKeep') : 'API Key'">
        <!-- autocomplete=new-password：抑制浏览器密码管理器自动回填（保存后重开应保持为空，留空即沿用） -->
        <a-input-password v-model:value="providerApiKey" autocomplete="new-password" :placeholder="providerForm.apiKeySet ? '••••' : t('settings.ai.llm.apiKeyPlaceholder')" />
      </a-form-item>
      <a-form-item :label="t('settings.ai.llm.model')">
        <a-input v-model:value="providerForm.model" :placeholder="t('settings.ai.llm.modelPlaceholder')" />
      </a-form-item>
      <a-form-item :label="t('settings.ai.llm.contextTokens')">
        <a-input-number v-model:value="providerForm.contextTokens" :min="4096" :step="10000" style="width: 100%" />
        <p class="ai-hint">{{ t('settings.ai.llm.contextHint') }}</p>
      </a-form-item>
    </a-form>
    <template #footer>
      <a-button :loading="providerTesting" @click="testProviderForm">{{ t('settings.ai.llm.test') }}</a-button>
      <a-button @click="providerOpen = false">{{ t('common.cancel') }}</a-button>
      <a-button type="primary" :loading="providerSaving" @click="saveProvider">{{ t('settings.ai.llm.save') }}</a-button>
    </template>
  </a-modal>

  <!-- 记忆预览：列表行只做摘要，完整内容在这里看（长文本弹窗内滚动）。
       必须放在 v-if/v-else-if 链之外，否则会打断上面的条件链。 -->
  <a-modal v-model:open="memOpen" :width="760" :footer="null" :title="memPreview?.key || t('settings.ai.memory.detailTitle')">
    <div v-if="memPreview" class="ai-mem-detail">
      <div class="ai-mem-detail-bar">
        <a-tag :color="memPreview.scope === 'host' ? 'blue' : undefined" style="margin-right: 0">
          {{ memPreview.scope === 'host' ? t('settings.ai.memory.hostTag', { id: memPreview.refId }) : t('settings.ai.memory.scopeGlobal') }}
        </a-tag>
        <span class="ai-mem-detail-time">{{ t('settings.ai.memory.updatedMeta', { time: fmtTime(memPreview.updatedAt), n: memPreview.content.length }) }}</span>
        <a-button size="small" @click="copyMemory">{{ t('settings.ai.memory.copyContent') }}</a-button>
      </div>
      <div class="ai-mem-detail-body">{{ memPreview.content }}</div>
    </div>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, toRefs } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { DeleteOutlined, ImportOutlined, PlusOutlined, ThunderboltOutlined } from '@ant-design/icons-vue'
import { get, fmtTime } from '../api'
import { fmtShortClock } from '../utils/format'
import { copyText } from '../utils/clipboard'
import {
  useOpsAgent, OPS_MODE_OPTIONS, opsModeLabel,
  DEFAULT_REASONING_EFFORTS, DEFAULT_REASONING_EFFORT, EFFORT_DOCS, EFFORT_MODEL_DEFAULT, effortLabel, resolveEffort,
  type ExtMCPServerView, type ExtMCPServerDraft, type ExtMCPToolOption, type InspectTask, type LLMProviderView, type OpsEventDesc, type OpsKnowledge, type OpsMemory,
} from '../store/opsagent'

// page：当前渲染的子页（llm | agent | session | kb | memory | inspect | extmcp），由 SettingsPage 的下拉二级菜单切换
defineProps<{ page: string }>()

const { t } = useI18n()
const api = useOpsAgent()
// 模板一律消费 toRefs 拆出的顶层 ref（自动解包的类型检查路径最稳），
// store 对象只用于脚本内调方法，避免模板上下文类型退化
const { memories, knowledge, settings, inspects, inspectCatalog, extmcp } = toRefs(api)
const loadMemories = (q?: string) => api.loadMemories(q)
const deleteMemory = (id: number) => api.deleteMemory(id)
const loadKnowledge = (q?: string) => api.loadKnowledge(q)
const removeKnowledge = (id: number) => api.deleteKnowledge(id)

// ---- 模型提供商 ----
// 每个提供商独立保存地址/密钥/模型名/上下文窗口；点列表里的「使用」切换当前生效的提供商。
const providers = ref<LLMProviderView[]>([])
const activeProvider = computed(() => providers.value.find(p => p.active) || null)
const usingId = ref('')
const testingId = ref('')
const providerOpen = ref(false)
const providerEditing = ref(false)
const providerSaving = ref(false)
const providerTesting = ref(false)
const providerApiKey = ref('')
const providerForm = ref<{ id: string; name: string; baseURL: string; model: string; apiKeySet: boolean; contextTokens: number }>({
  id: '', name: '', baseURL: '', model: '', apiKeySet: false, contextTokens: 300000,
})
// 全局思考强度配置（切换提供商不改变）
const llm = ref<{ reasoningEfforts: string[]; defaultReasoningEffort: string }>({
  reasoningEfforts: [...DEFAULT_REASONING_EFFORTS], defaultReasoningEffort: DEFAULT_REASONING_EFFORT,
})
// 思考强度编辑：候选列表 + 新增输入
const newEffort = ref('')
// 默认值候选：首位是「模型默认（不发送）」，其后是用户维护的候选强度
const effortOptions = computed(() => [
  { value: EFFORT_MODEL_DEFAULT, label: t('settings.ai.llm.effortDefault') },
  ...llm.value.reasoningEfforts.filter(e => e !== EFFORT_MODEL_DEFAULT).map(e => ({ value: e, label: e })),
])
// 事件会话思考强度：空 = 跟随模型配置的默认值（不额外覆盖），其余档位与模型配置一致
const eventEffortOptions = computed(() => [
  { value: '', label: t('settings.ai.llm.effortFollowModel') },
  ...effortOptions.value,
])
function addEffort() {
  const v = newEffort.value.trim()
  if (!v) return
  if (/\s/.test(v)) { message.warning(t('settings.ai.llm.effortNoSpace')); return }
  if (v.toLowerCase() === EFFORT_MODEL_DEFAULT) { message.warning(t('settings.ai.llm.effortReserved')); return }
  if (llm.value.reasoningEfforts.includes(v)) { message.warning(t('settings.ai.llm.effortExists')); return }
  if (llm.value.reasoningEfforts.length >= 20) { message.warning(t('settings.ai.llm.effortLimit')); return }
  llm.value.reasoningEfforts.push(v)
  newEffort.value = ''
}
function removeEffort(v: string) {
  if (llm.value.reasoningEfforts.length <= 1) { message.warning(t('settings.ai.llm.effortKeepOne')); return }
  const wasDefault = llm.value.defaultReasoningEffort === v
  llm.value.reasoningEfforts = llm.value.reasoningEfforts.filter(e => e !== v)
  // 移除的是默认值：立刻按「先高后低」回落到一个有效档，保存时后端还会再兜底一次
  if (wasDefault) llm.value.defaultReasoningEffort = resolveEffort(llm.value.reasoningEfforts, '', v)
}
const agent = ref<{ defenseMode: string; attackMode: string; eventEnabled: boolean; events: Record<string, boolean>; allowSSHExec: boolean; allowDestructive: boolean; sessionRetentionDays: number; reasoningEffort: string; customEffort: string }>({
  defenseMode: 'observe', attackMode: 'auto', eventEnabled: false, events: {}, allowSSHExec: false, allowDestructive: false, sessionRetentionDays: 30, reasoningEffort: '', customEffort: '',
})
// 事件目录按 group 分组展示；组头支持全选/半选
interface EventGroup { group: string; events: OpsEventDesc[] }
const eventGroups = computed<EventGroup[]>(() => {
  const out: EventGroup[] = []
  for (const e of settings.value?.events || []) {
    let g = out.find(x => x.group === e.group)
    if (!g) { g = { group: e.group || 'Other', events: [] }; out.push(g) }
    g.events.push(e)
  }
  return out
})
const groupEnabled = (g: EventGroup) => g.events.filter(e => agent.value.events[e.key]).length
const groupChecked = (g: EventGroup) => groupEnabled(g) === g.events.length
const groupIndeterminate = (g: EventGroup) => {
  const n = groupEnabled(g)
  return n > 0 && n < g.events.length
}
const toggleEventGroup = (g: EventGroup, on: boolean) => {
  for (const e of g.events) agent.value.events[e.key] = on
}
const savingLLM = ref(false)
const savingAgent = ref(false)
const memQuery = ref('')
// 记忆预览：列表行只显示摘要，点击后在弹窗里看全文（长文本在弹窗内滚动）
const memOpen = ref(false)
const memPreview = ref<OpsMemory | null>(null)
const openMemory = (m: OpsMemory) => {
  memPreview.value = m
  memOpen.value = true
}
const copyMemory = async () => {
  const text = memPreview.value?.content || ''
  if (!text) return
  if (await copyText(text)) message.success(t('settings.ai.memory.copiedToast'))
  else message.warning(t('settings.copyFailed'))
}

// ---- 知识库 ----
const kbQuery = ref('')
const kbOpen = ref(false)
const kbForm = ref<{ id: number; title: string; tags: string; content: string; persistent: boolean }>({ id: 0, title: '', tags: '', content: '', persistent: false })
const kbTagList = (tags: string) => (tags || '').split(/[,，]/).map(tag => tag.trim()).filter(Boolean)
const openKB = (k: OpsKnowledge | null) => {
  kbForm.value = k
    ? { id: k.id, title: k.title, tags: k.tags, content: k.content, persistent: !!k.persistent }
    : { id: 0, title: '', tags: '', content: '', persistent: false }
  kbOpen.value = true
}
const saveKB = async () => {
  const f = kbForm.value
  if (!f.title.trim()) { message.warning(t('settings.ai.kb.titleRequired')); return }
  if (!f.content.trim()) { message.warning(t('settings.ai.kb.contentRequired')); return }
  try {
    await api.saveKnowledge({ ...f })
    kbOpen.value = false
    message.success(t('settings.ai.kb.savedToast'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  }
}

// ---- 定时巡检 ----
const hosts = ref<{ id: number; name: string }[]>([])
const inspectOpen = ref(false)
const runningId = ref('')
const inspectForm = ref<InspectTask>({ id: '', name: '', cron: '', items: [], customPrompt: '', hostId: null, defenseMode: 'observe', enabled: true })
// 常用巡检频率：点一下直接填入，省去记 crontab 语法
const CRON_PRESETS = [
  { key: 'daily9', cron: '0 9 * * *' },
  { key: 'every6h', cron: '0 */6 * * *' },
  { key: 'hourly', cron: '0 * * * *' },
  { key: 'weekday830', cron: '30 8 * * 1-5' },
  { key: 'weeklyMon9', cron: '0 9 * * 1' },
  { key: 'monthly1st3', cron: '0 3 1 * *' },
] as const
const sameCron = (a: string, b: string) => a.trim().replace(/\s+/g, ' ') === b

const itemTitle = (key: string) => inspectCatalog.value.find(i => i.key === key)?.title || key
const modeColor = (mode: string) => (({ observe: 'blue', confirm: 'orange', auto: 'red' }) as Record<string, string>)[mode] || 'default'
const fmtNext = (next: string) => {
  const d = new Date(next)
  if (!next || isNaN(d.getTime()) || d.getFullYear() < 2000) return '—'
  return fmtShortClock(d)
}
const openInspect = (ins: InspectTask | null) => {
  inspectForm.value = ins
    ? { id: ins.id, name: ins.name, cron: ins.cron, items: [...ins.items], customPrompt: ins.customPrompt || '', hostId: ins.hostId, defenseMode: ins.defenseMode || 'observe', enabled: ins.enabled }
    : { id: '', name: '', cron: '', items: ['security'], customPrompt: '', hostId: null, defenseMode: 'observe', enabled: true }
  inspectOpen.value = true
}
const toggleItem = (key: string, on: boolean) => {
  const set = new Set(inspectForm.value.items)
  on ? set.add(key) : set.delete(key)
  inspectForm.value.items = [...set]
}
const saveInspect = async () => {
  const f = inspectForm.value
  if (!f.name.trim()) { message.warning(t('settings.ai.inspect.nameRequired')); return }
  if (!f.cron.trim()) { message.warning(t('settings.ai.inspect.cronRequired')); return }
  if (!f.items.length && !f.customPrompt.trim()) { message.warning(t('settings.ai.inspect.itemsRequired')); return }
  try {
    await api.saveInspect({ ...f })
    inspectOpen.value = false
    message.success(t('settings.ai.inspect.savedToast'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  }
}
const toggleInspect = async (ins: InspectTask, enabled: boolean) => {
  try { await api.saveInspect({ ...ins, enabled }) } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.operationFailed'))
  }
}
const runNow = async (ins: InspectTask) => {
  runningId.value = ins.id
  try {
    await api.runInspect(ins.id)
    message.success(t('settings.ai.inspect.startedToast'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.ai.inspect.runFailed'))
  } finally { runningId.value = '' }
}
const removeInspect = async (id: string) => {
  try { await api.deleteInspect(id) } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.deleteFailed'))
  }
}
const loadHosts = async () => {
  if (hosts.value.length) return
  try {
    const list = await get<any[]>('/api/hosts')
    hosts.value = (list || []).map(h => ({ id: h.id, name: h.local ? h.name + t('settings.ai.inspect.localHostSuffix') : h.name }))
  } catch { /* ignore */ }
}

// ---- 外部 MCP ----
const extServers = ref<ExtMCPServerView[]>([])
const extAllowStdio = ref(false)
const extStdioSaving = ref(false)
const extLoading = ref(false)
const extOpen = ref(false)
const extEditing = ref(false)
const extOriginalId = ref('')
const extClearToken = ref(false)
const extSaving = ref(false)
const extTesting = ref(false)
const extTestError = ref('')
const extSyncId = ref('')
const extTools = ref<ExtMCPToolOption[]>([])
const extEnabledSet = ref<Set<string>>(new Set<string>())
const extReadOnlySet = ref<Set<string>>(new Set<string>())
const extImportOpen = ref(false)
const extImportText = ref('')
const extImportOverwrite = ref(false)
const extImportAllowPrivate = ref(false)
const extImporting = ref(false)
const extImportResult = ref<{ added: string[]; updated: string[]; skipped: string[] } | null>(null)

const extTransportLabel = (key: string) => (({ http: 'Streamable HTTP', sse: 'HTTP+SSE', stdio: 'stdio' }) as Record<string, string>)[key] || key

const blankExt = (): ExtMCPServerDraft => ({
  id: '', prevId: '', name: '', enabled: true, transport: 'http', url: '',
  command: '', args: [], cwd: '', env: {}, secretEnv: {},
  authMode: 'bearer', authHeader: '', token: '', headers: {}, secretHeaders: {},
  timeoutSec: 30, proxy: '', allowPrivate: false,
  toolMode: 'readonly', enabledTools: [], readOnlyTools: [], allowBackgroundAuto: false,
})
const extForm = ref<ExtMCPServerDraft>(blankExt())
const extHeadersText = ref('')
const extSecretText = ref('')
const extArgsText = ref('')
const extEnvText = ref('')
const extSecretEnvText = ref('')

const parseHeaderLines = (text: string): Record<string, string> => {
  const out: Record<string, string> = {}
  for (const line of (text || '').split('\n')) {
    const idx = line.indexOf(':')
    if (idx <= 0) continue
    const k = line.slice(0, idx).trim()
    if (k) out[k] = line.slice(idx + 1).trim()
  }
  return out
}
const parseEnvLines = (text: string): Record<string, string> => {
  const out: Record<string, string> = {}
  for (const line of (text || '').split('\n')) {
    const idx = line.indexOf('=')
    if (idx <= 0) continue
    const k = line.slice(0, idx).trim()
    if (k) out[k] = line.slice(idx + 1)
  }
  return out
}
const envLines = (m: Record<string, string> | undefined) =>
  Object.entries(m || {}).map(([k, v]) => `${k}=${v}`).join('\n')
const headerLines = (m: Record<string, string> | undefined) =>
  Object.entries(m || {}).map(([k, v]) => `${k}: ${v}`).join('\n')
const viewToDraft = (s: ExtMCPServerView): ExtMCPServerDraft => ({
  id: s.id, prevId: s.id, name: s.name, enabled: s.enabled, transport: (s.transport || 'http') as any, url: s.url,
  command: s.command || '', args: [...(s.args || [])], cwd: s.cwd || '',
  env: { ...(s.env || {}) }, secretEnv: {},
  authMode: s.authMode, authHeader: s.authHeader, token: '', headers: { ...(s.headers || {}) }, secretHeaders: {},
  timeoutSec: s.timeoutSec, proxy: s.proxy, allowPrivate: s.allowPrivate,
  toolMode: s.toolMode, enabledTools: [...(s.enabledTools || [])], readOnlyTools: [...(s.readOnlyTools || [])],
  allowBackgroundAuto: s.allowBackgroundAuto,
})
const setOf = (arr: string[]) => new Set<string>((arr || []).filter(Boolean))
const setExtEnabled = (name: string, on: boolean) => {
  const s = new Set(extEnabledSet.value)
  on ? s.add(name) : s.delete(name)
  extEnabledSet.value = s
}
const setExtReadOnly = (name: string, on: boolean) => {
  const s = new Set(extReadOnlySet.value)
  on ? s.add(name) : s.delete(name)
  extReadOnlySet.value = s
}
const presetReadOnly = () => {
  extReadOnlySet.value = new Set(extTools.value.filter(tool => tool.readOnlyHint).map(tool => tool.name))
}
const extSelectionSummary = computed(() => {
  const names = [...extReadOnlySet.value]
  if (!names.length) return t('settings.ai.extmcp.selectionEmpty')
  return names.slice(0, 6).join(', ') + (names.length > 6 ? t('settings.ai.extmcp.selectionMore', { n: names.length }) : '')
})
const syncedText = (s: ExtMCPServerView) => {
  const ts = s.status.syncedAt
  if (!ts || new Date(ts).getFullYear() < 2000) return t('settings.ai.extmcp.notSynced')
  return fmtTime(ts)
}
const extBadge = (s: ExtMCPServerView): 'success' | 'warning' | 'error' | 'default' => {
  if (!s.enabled) return 'default'
  const until = s.status.circuitOpenUntil ? new Date(s.status.circuitOpenUntil).getTime() : 0
  if (until > Date.now()) return 'error'
  if (s.status.error) return 'warning'
  if (s.status.stale) return 'warning'
  if (!s.status.syncedAt || new Date(s.status.syncedAt).getFullYear() < 2000) return 'default'
  return 'success'
}
const openExtImport = () => {
  extImportText.value = ''
  extImportOverwrite.value = false
  extImportAllowPrivate.value = false
  extImportResult.value = null
  extImportOpen.value = true
}
const doImportExt = async () => {
  if (!extImportText.value.trim()) { message.warning(t('settings.ai.extmcp.importRequired')); return }
  extImporting.value = true
  try {
    extImportResult.value = await api.importExtMCP(extImportText.value, extImportOverwrite.value, extImportAllowPrivate.value)
    const r = extImportResult.value
    message.success(t('settings.ai.extmcp.importResult', { added: r.added.length, updated: r.updated.length, skipped: r.skipped.length }))
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.ai.extmcp.importFailed'))
  } finally { extImporting.value = false }
}
const toggleAllowStdio = async (on: boolean) => {
  extStdioSaving.value = true
  try {
    await api.saveExtMCP(extServers.value.map(viewToDraft), on)
    extAllowStdio.value = on
    message.success(on ? t('settings.ai.extmcp.stdioAllowedToast') : t('settings.ai.extmcp.stdioDisabledToast'))
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.ai.extmcp.toggleFailed'))
    await loadExt()
  } finally { extStdioSaving.value = false }
}
const loadExt = async () => {
  extLoading.value = true
  try {
    await api.loadExtMCP()
    extServers.value = [...(extmcp.value?.servers || [])]
    extAllowStdio.value = extmcp.value?.allowStdio || false
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.ai.extmcp.loadFailed'))
  } finally { extLoading.value = false }
}
const openExt = (s: ExtMCPServerView | null) => {
  extEditing.value = !!s
  extOriginalId.value = s?.id || ''
  extForm.value = s ? viewToDraft(s) : blankExt()
  extHeadersText.value = headerLines(s?.headers)
  extSecretText.value = (s?.secretHeaderKeys || []).map(k => `${k}: `).join('\n')
  extArgsText.value = (s?.args || []).join('\n')
  extEnvText.value = envLines(s?.env)
  extSecretEnvText.value = (s?.secretEnvKeys || []).map(k => `${k}=`).join('\n')
  extClearToken.value = false
  extTools.value = []
  extTestError.value = ''
  extEnabledSet.value = setOf(s?.enabledTools || [])
  extReadOnlySet.value = setOf(s?.readOnlyTools || [])
  extOpen.value = true
}
const buildDraft = (): ExtMCPServerDraft => {
  const f = extForm.value
  const isStdio = f.transport === 'stdio'
  return {
    ...f,
    id: f.id.trim().toLowerCase(),
    name: f.name.trim(),
    url: isStdio ? '' : f.url.trim(),
    command: isStdio ? f.command.trim() : '',
    args: isStdio ? (extArgsText.value || '').split('\n').map(x => x.replace(/\r$/, '')).filter(Boolean) : [],
    cwd: isStdio ? f.cwd.trim() : '',
    env: isStdio ? parseEnvLines(extEnvText.value) : {},
    secretEnv: isStdio ? parseEnvLines(extSecretEnvText.value) : {},
    headers: isStdio ? {} : parseHeaderLines(extHeadersText.value),
    secretHeaders: isStdio ? {} : parseHeaderLines(extSecretText.value),
    proxy: isStdio ? '' : f.proxy.trim(),
    allowPrivate: isStdio ? false : f.allowPrivate,
    authMode: isStdio ? 'none' : f.authMode,
    authHeader: isStdio ? '' : f.authHeader.trim(),
    token: isStdio || extClearToken.value ? (extClearToken.value ? '__DELETE__' : '') : f.token.trim(),
    enabledTools: [...extEnabledSet.value],
    readOnlyTools: [...extReadOnlySet.value],
  }
}
const testExt = async () => {
  extTesting.value = true
  extTestError.value = ''
  try {
    const r = await api.testExtMCP(buildDraft())
    extTools.value = r.tools || []
    if (r.ok) {
      extEnabledSet.value = new Set(r.tools.filter(tool => tool.enabled).map(tool => tool.name))
      extReadOnlySet.value = new Set(r.tools.filter(tool => tool.readOnly).map(tool => tool.name))
      message.success(t('settings.ai.extmcp.testSuccess', { n: r.tools.length, protocol: r.protocol || t('common.unknown'), elapsed: r.elapsedMs }))
    } else {
      extTestError.value = r.error || t('settings.ai.extmcp.testFailed')
    }
  } catch (e: any) {
    extTestError.value = e?.response?.data?.error || e?.message || t('settings.ai.extmcp.testFailed')
  } finally { extTesting.value = false }
}
const saveExt = async () => {
  const d = buildDraft()
  if (!/^[a-z0-9_]{1,24}$/.test(d.id)) { message.warning(t('settings.ai.extmcp.idInvalid')); return }
  if (!d.name) { message.warning(t('settings.ai.extmcp.nameRequired')); return }
  if (d.transport === 'stdio') {
    if (!d.command) { message.warning(t('settings.ai.extmcp.commandRequired')); return }
    if (!extAllowStdio.value) { message.warning(t('settings.ai.extmcp.stdioRequired')); return }
  } else if (!/^http(s)?:\/\//.test(d.url)) {
    message.warning(t('settings.ai.extmcp.urlInvalid')); return
  }
  const drafts = extServers.value.map(viewToDraft)
  const idx = drafts.findIndex(x => x.id === extOriginalId.value)
  if (extEditing.value && idx >= 0) drafts[idx] = d
  else {
    if (drafts.some(x => x.id === d.id)) { message.warning(t('settings.ai.extmcp.idExists')); return }
    drafts.push(d)
  }
  extSaving.value = true
  try {
    await api.saveExtMCP(drafts, extAllowStdio.value)
    extOpen.value = false
    message.success(t('settings.ai.extmcp.savedToast'))
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  } finally { extSaving.value = false }
}
const syncExt = async (id: string) => {
  extSyncId.value = id
  try {
    const r = await api.syncExtMCP(id)
    if (r.ok) message.success(t('settings.ai.extmcp.syncedToast'))
    else message.error(r.error || t('settings.ai.extmcp.syncFailed'))
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.ai.extmcp.syncFailed'))
  } finally { extSyncId.value = '' }
}
const removeExt = async (id: string) => {
  try {
    await api.deleteExtMCP(id)
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.deleteFailed'))
  }
}

const load = async () => {
  try {
    await api.loadSettings()
    if (!settings.value) return
    syncLLMFromSettings()
    agent.value = {
      defenseMode: settings.value.agent.defenseMode || 'observe',
      attackMode: settings.value.agent.attackMode || 'auto',
      eventEnabled: !!settings.value.agent.eventEnabled,
      events: { ...(settings.value.agent.events || {}) },
      allowSSHExec: !!settings.value.agent.allowSSHExec,
      allowDestructive: !!settings.value.agent.allowDestructive,
      sessionRetentionDays: settings.value.agent.sessionRetentionDays || 0,
      reasoningEffort: settings.value.agent.reasoningEffort || '',
      customEffort: settings.value.agent.customEffort || '',
    }
    api.loadMemories()
    api.loadKnowledge()
    api.loadInspects()
    loadHosts()
    loadExt()
  } catch { /* ignore */ }
}
// ---- 模型提供商与思考强度 ----
const syncLLMFromSettings = () => {
  const s = settings.value?.llm
  if (!s) return
  providers.value = [...(s.providers || [])]
  llm.value = {
    reasoningEfforts: [...(s.reasoningEfforts?.length ? s.reasoningEfforts : DEFAULT_REASONING_EFFORTS)],
    defaultReasoningEffort: s.defaultReasoningEffort || DEFAULT_REASONING_EFFORT,
  }
}
const activeProviderId = () => providers.value.find(p => p.active)?.id || ''
// 提交给后端的提供商列表（apiKey 留空 = 沿用同 ID 已保存的密钥）
const providerInputs = (list: LLMProviderView[]) => list.map(p => ({
  id: p.id, name: p.name, baseURL: p.baseURL, model: p.model, contextTokens: p.contextTokens, apiKey: '',
}))
// 前端先按同一回落规则归一默认值，避免提交一个已被移除的档位
const normalizedEfforts = () => {
  const efforts = [...llm.value.reasoningEfforts]
  const def = resolveEffort(efforts, llm.value.defaultReasoningEffort, DEFAULT_REASONING_EFFORT)
  llm.value.defaultReasoningEffort = def
  return { efforts, def }
}
const openProvider = (p: LLMProviderView | null) => {
  providerEditing.value = !!p
  providerForm.value = p
    ? { id: p.id, name: p.name, baseURL: p.baseURL, model: p.model, apiKeySet: p.apiKeySet, contextTokens: p.contextTokens || 300000 }
    : { id: '', name: '', baseURL: '', model: '', apiKeySet: false, contextTokens: 300000 }
  providerApiKey.value = ''
  providerOpen.value = true
}
// 点「使用」立即切换当前生效的提供商（后端落盘 activeId）
const useProvider = async (p: LLMProviderView) => {
  if (p.active) return
  usingId.value = p.id
  try {
    await api.useLLMProvider(p.id)
    syncLLMFromSettings()
    message.success(t('settings.ai.llm.usedToast', { name: p.name }))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.ai.llm.useFailed'))
  } finally { usingId.value = '' }
}
const testProvider = async (p: LLMProviderView) => {
  testingId.value = p.id
  try {
    const r = await api.testLLMProvider({ id: p.id })
    r.ok ? message.success(t('settings.ai.llm.testOk')) : message.error(r.error || t('settings.ai.llm.testFailed'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.ai.llm.testFailed'))
  } finally { testingId.value = '' }
}
const testProviderForm = async () => {
  const f = providerForm.value
  if (!f.baseURL.trim() || !f.model.trim()) { message.warning(t('settings.ai.llm.baseUrlRequired')); return }
  providerTesting.value = true
  try {
    // 编辑已有提供商时带上 id：密钥留空由后端沿用已保存的密文
    const r = await api.testLLMProvider({
      id: providerEditing.value ? f.id : '',
      baseURL: f.baseURL.trim(), apiKey: providerApiKey.value, model: f.model.trim(),
    })
    r.ok ? message.success(t('settings.ai.llm.testOk')) : message.error(r.error || t('settings.ai.llm.testFailed'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.ai.llm.testFailed'))
  } finally { providerTesting.value = false }
}
const saveProvider = async () => {
  const f = providerForm.value
  if (!f.baseURL.trim() || !f.model.trim()) { message.warning(t('settings.ai.llm.baseUrlRequired')); return }
  const { efforts, def } = normalizedEfforts()
  const inputs = providerInputs(providers.value)
  const item = {
    id: f.id, name: f.name.trim(), baseURL: f.baseURL.trim(), model: f.model.trim(),
    contextTokens: f.contextTokens || 300000, apiKey: providerApiKey.value.trim(),
  }
  const idx = inputs.findIndex(x => x.id === f.id)
  if (providerEditing.value && idx >= 0) inputs[idx] = item
  else inputs.push(item)
  providerSaving.value = true
  try {
    // activeId 传当前使用项：新增提供商不会自动抢走当前使用项（首个提供商由后端自动设为使用）
    await api.saveSettings({ llm: { providers: inputs, activeId: activeProviderId(), reasoningEfforts: efforts, defaultReasoningEffort: def } })
    providerOpen.value = false
    providerApiKey.value = ''
    syncLLMFromSettings()
    message.success(t('settings.ai.llm.savedToast'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  } finally { providerSaving.value = false }
}
const removeProvider = async (p: LLMProviderView) => {
  const { efforts, def } = normalizedEfforts()
  const inputs = providerInputs(providers.value.filter(x => x.id !== p.id))
  try {
    await api.saveSettings({ llm: { providers: inputs, activeId: activeProviderId(), reasoningEfforts: efforts, defaultReasoningEffort: def } })
    syncLLMFromSettings()
    message.success(t('settings.ai.llm.deletedToast'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.deleteFailed'))
  }
}
const saveEfforts = async () => {
  const { efforts, def } = normalizedEfforts()
  savingLLM.value = true
  try {
    await api.saveSettings({ llm: { providers: providerInputs(providers.value), activeId: activeProviderId(), reasoningEfforts: efforts, defaultReasoningEffort: def } })
    syncLLMFromSettings()
    message.success(t('settings.ai.llm.savedToast'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  } finally { savingLLM.value = false }
}
const saveAgent = async () => {
  savingAgent.value = true
  try {
    await api.saveSettings({ agent: agent.value })
    message.success(t('settings.ai.agent.savedToast'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.saveFailed'))
  } finally { savingAgent.value = false }
}

onMounted(load)
</script>

<style scoped>
.ai-card { margin-bottom: 16px; }
.ai-card-narrow { max-width: 760px; }
/* 长期记忆：卡片占满设置页剩余高度，列表内部滚动（不再固定 260px 留一大片空白） */
.ai-card-fill { flex: 1 1 auto; min-height: 0; margin-bottom: 0; display: flex; flex-direction: column; }
.ai-card-fill :deep(.ant-card-body) { flex: 1 1 auto; min-height: 0; display: flex; flex-direction: column; }
.ai-hint { font-size: 12px; color: var(--color-slate); margin: 10px 0 0; }
/* crontab 常用频率：可点击的胶囊，命中当前表达式时高亮 */
.ai-cron-presets { display: flex; flex-wrap: wrap; gap: 6px; margin-top: 8px; }
.ai-cron-preset {
  display: inline-flex; align-items: center; gap: 6px; cursor: pointer;
  padding: 3px 9px; border-radius: 999px; line-height: 18px;
  border: 1px solid var(--border-input); background: transparent; color: var(--color-slate);
  font-family: inherit; font-size: 12px; transition: all var(--motion-fast);
}
.ai-cron-preset code { font-family: ui-monospace, Consolas, monospace; font-size: 11px; opacity: .85; }
.ai-cron-preset:hover { border-color: var(--color-action-blue); color: var(--color-action-blue); }
.ai-cron-preset.active { border-color: var(--color-action-blue); color: var(--color-action-blue); background: var(--bg-selected); }
.ai-switch-hint { font-size: 12px; color: var(--color-slate); margin-left: 8px; }
.ai-ev-list { display: flex; flex-direction: column; gap: 6px; border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 8px 12px; max-height: 320px; overflow: auto; }
.ai-ev-group { display: flex; flex-direction: column; gap: 6px; padding: 4px 0; }
.ai-ev-group + .ai-ev-group { border-top: 1px solid rgba(128,128,128,.16); }
.ai-ev-group-head { display: flex; align-items: center; gap: 8px; }
.ai-ev-group-head :deep(.ant-checkbox-wrapper) { font-size: 12px; font-weight: 600; color: var(--color-slate); }
.ai-ev-group-count { font-size: 11px; color: var(--color-slate); }
.ai-ev-item { padding-left: 18px; }
.ai-ev-topic { font-size: 11px; color: var(--color-slate); font-family: ui-monospace, Consolas, monospace; margin-left: 6px; }
.ai-mem-bar { margin-bottom: 8px; flex: none; }
.ai-mem-list { flex: 1 1 0; min-height: 0; overflow: auto; border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 2px 12px; }
.ai-mem-row { display: flex; align-items: flex-start; gap: 8px; padding: 7px 0; border-bottom: 1px solid rgba(128,128,128,.12); }
.ai-mem-row:last-child { border-bottom: none; }
.ai-mem-row-click { cursor: pointer; border-radius: 6px; transition: background .15s; }
.ai-mem-row-click:hover { background: rgba(128,128,128,.07); }
.ai-mem-row-click:focus-visible { outline: 2px solid var(--color-action-blue, #3b82f6); outline-offset: -2px; }
.ai-mem-main { flex: 1; min-width: 0; }
.ai-mem-key { font-size: 12.5px; font-weight: 600; font-family: ui-monospace, Consolas, monospace; }
.ai-mem-content { font-size: 12px; color: var(--color-slate); word-break: break-all; margin-top: 2px; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
.ai-mem-del { font-size: 12px; color: var(--color-slate); }
.ai-mem-del:hover { color: #ef4444; }
.ai-mem-empty { text-align: center; color: var(--color-slate); font-size: 12px; padding: 20px 0; }
/* 记忆预览弹窗 */
.ai-mem-detail-bar { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-bottom: 10px; }
.ai-mem-detail-time { font-size: 12px; color: var(--color-slate); flex: 1; min-width: 0; }
.ai-mem-detail-body {
  max-height: 62vh; overflow: auto; white-space: pre-wrap; word-break: break-word;
  font-size: 13px; line-height: 1.75; padding: 12px 14px; border-radius: 8px;
  border: 1px solid rgba(128,128,128,.2); background: rgba(128,128,128,.04);
}
/* 知识库 */
.ai-kb-bar { display: flex; justify-content: space-between; align-items: center; gap: 8px; margin-bottom: 8px; }
.ai-kb-list { max-height: 480px; overflow: auto; border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 2px 12px; }
.ai-kb-row { display: flex; align-items: flex-start; gap: 8px; padding: 9px 0; border-bottom: 1px solid rgba(128,128,128,.12); }
.ai-kb-row:last-child { border-bottom: none; }
.ai-kb-main { flex: 1; min-width: 0; }
.ai-kb-top { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.ai-kb-title { font-size: 13px; color: var(--color-ink); }
.ai-kb-content { font-size: 12px; color: var(--color-slate); margin-top: 3px; white-space: pre-wrap; word-break: break-all; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
.ai-kb-time { font-size: 11px; color: var(--color-slate); margin-top: 3px; }
/* 定时巡检 */
.ai-inspect-bar { margin-bottom: 8px; }
.ai-inspect-list { max-height: 300px; overflow: auto; border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 2px 12px; }
.ai-inspect-row { display: flex; align-items: center; gap: 10px; padding: 9px 0; border-bottom: 1px solid rgba(128,128,128,.12); }
.ai-inspect-row:last-child { border-bottom: none; }
.ai-inspect-main { flex: 1; min-width: 0; }
.ai-inspect-top { display: flex; align-items: center; gap: 8px; min-width: 0; }
.ai-inspect-name { font-size: 13px; color: var(--color-ink); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.ai-inspect-cron { font-size: 12px; font-family: ui-monospace, Consolas, monospace; color: #1677ff; background: rgba(22,119,255,.08); border-radius: 5px; padding: 1px 7px; flex-shrink: 0; }
.ai-inspect-meta { display: flex; align-items: center; gap: 6px; margin-top: 5px; flex-wrap: wrap; }
.ai-inspect-next { font-size: 11px; color: var(--color-slate); }
/* 外部 MCP */
.ai-ext-global { display: flex; align-items: flex-start; gap: 10px; margin-bottom: 12px; padding: 8px 10px; border: 1px solid rgba(250,173,20,.35); background: rgba(250,173,20,.06); border-radius: 8px; }
.ai-ext-bar { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; margin-bottom: 8px; }
.ai-ext-list { max-height: 420px; overflow: auto; border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 2px 12px; }
.ai-ext-row { display: flex; align-items: flex-start; gap: 10px; padding: 9px 0; border-bottom: 1px solid rgba(128,128,128,.12); }
.ai-ext-row:last-child { border-bottom: none; }
.ai-ext-main { flex: 1; min-width: 0; }
.ai-ext-top { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
.ai-ext-name { font-size: 13px; color: var(--color-ink); }
.ai-ext-id { font-size: 11px; color: #1677ff; background: rgba(22,119,255,.08); border-radius: 5px; padding: 1px 6px; }
.ai-ext-url { font-size: 12px; color: var(--color-slate); margin-top: 3px; word-break: break-all; }
.ai-ext-meta { font-size: 11px; color: var(--color-slate); margin-top: 3px; }
.ai-ext-err { font-size: 11px; color: #cf1322; margin-top: 3px; word-break: break-all; }
.ai-ext-warn { font-size: 11px; color: #d48806; margin-top: 3px; word-break: break-all; }
.ai-ext-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 12px; }
.ai-ext-grid :deep(.ant-form-item) { margin-bottom: 12px; }
.ai-ext-clear { margin: -4px 0 12px; }
.ai-ext-test-err { font-size: 12px; color: #cf1322; }
.ai-ext-tools { border: 1px solid rgba(128,128,128,.2); border-radius: 8px; max-height: 260px; overflow: auto; }
.ai-ext-tool-head { display: grid; grid-template-columns: 1fr 48px 48px; gap: 4px; padding: 6px 10px; font-size: 12px; color: var(--color-slate); background: rgba(128,128,128,.06); position: sticky; top: 0; }
.ai-ext-tool-row { display: grid; grid-template-columns: 1fr 48px 48px; gap: 4px; align-items: center; padding: 6px 10px; border-bottom: 1px solid rgba(128,128,128,.1); }
.ai-ext-tool-row:last-child { border-bottom: none; }
.ai-ext-tool-name { min-width: 0; font-size: 12px; }
.ai-ext-tool-desc { font-size: 11px; color: var(--color-slate); margin-top: 2px; overflow: hidden; text-overflow: ellipsis; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; }
.ai-ext-tools-empty { font-size: 12px; color: var(--color-slate); padding: 10px 0; }
.ai-ext-import-result { margin-top: 12px; padding: 8px 10px; border-radius: 8px; background: rgba(82,196,26,.08); border: 1px solid rgba(82,196,26,.25); font-size: 12px; line-height: 1.7; }
/* 模型提供商列表 */
.ai-llm-bar { margin-bottom: 8px; }
.ai-llm-list { max-height: 320px; overflow: auto; border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 2px 12px; }
.ai-llm-row { display: flex; align-items: center; gap: 10px; padding: 10px 0; border-bottom: 1px solid rgba(128,128,128,.12); }
.ai-llm-row:last-child { border-bottom: none; }
.ai-llm-row.active .ai-llm-name { color: #1677ff; }
.ai-llm-main { flex: 1; min-width: 0; }
.ai-llm-top { display: flex; align-items: center; gap: 7px; flex-wrap: wrap; }
.ai-llm-name { font-size: 13px; color: var(--color-ink); }
.ai-llm-meta { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; margin-top: 4px; font-size: 12px; color: var(--color-slate); }
.ai-llm-sep { opacity: .5; }
.ai-llm-url { font-family: ui-monospace, Consolas, monospace; font-size: 11px; word-break: break-all; }
/* 思考强度编辑 */
.ai-eff-tags { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 8px; min-height: 24px; }
.ai-eff-cn { margin-left: 5px; opacity: .65; font-size: 11px; }
.ai-eff-add { margin-bottom: 2px; }
.ai-eff-input { width: 220px; }
.ai-eff-default { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; margin-top: 6px; }
.ai-eff-default-label { font-size: 13px; color: var(--color-ink); }
.ai-eff-select { width: 180px; }
.ai-eff-default-hint { margin: 0; flex: 1; min-width: 200px; }
.ai-eff-legend { margin: 2px 0 10px; border: 1px solid rgba(128,128,128,.18); border-radius: 8px; padding: 8px 10px; }
.ai-eff-legend-title { font-size: 12px; color: var(--color-slate); margin-bottom: 6px; }
.ai-eff-legend-row { display: flex; gap: 8px; align-items: baseline; font-size: 12px; line-height: 1.7; }
.ai-eff-legend-key { width: 62px; flex-shrink: 0; font-family: ui-monospace, Consolas, monospace; color: #1677ff; }
.ai-eff-legend-name { width: 76px; flex-shrink: 0; color: var(--color-ink); }
.ai-eff-legend-desc { color: var(--color-slate); }

/* 窄屏适配：模型提供商列表改为横向滑动卡片，卡片不再被视口宽度压扁；思考强度区同步收窄 */
@media (max-width: 767px) {
  .ai-llm-list {
    display: flex;
    gap: 10px;
    max-height: none;
    overflow-x: auto;
    overflow-y: hidden;
    border: none;
    border-radius: 0;
    padding: 2px 2px 8px;
    scroll-snap-type: x proximity;
    -webkit-overflow-scrolling: touch;
  }
  .ai-llm-row {
    flex: 0 0 auto;
    width: min(300px, 86%);
    flex-direction: column;
    align-items: stretch;
    gap: 10px;
    padding: 10px 12px;
    border: 1px solid rgba(128,128,128,.2);
    border-radius: 8px;
    scroll-snap-align: start;
  }
  .ai-llm-row:last-child { border-bottom: 1px solid rgba(128,128,128,.2); }
  .ai-llm-row:only-child { width: 100%; }
  .ai-llm-name, .ai-llm-model, .ai-llm-url { overflow-wrap: anywhere; }
  /* 元信息逐行排列：隐藏分隔点，避免换行后「·」落在行首 */
  .ai-llm-meta { flex-direction: column; align-items: flex-start; gap: 2px; }
  .ai-llm-sep { display: none; }
  .ai-llm-actions { width: 100%; }
  /* 按钮间距放大后收紧字号与左右内边距，保证四个操作在窄屏卡片内仍排成一行 */
  .ai-llm-actions :deep(.ant-btn-sm) { font-size: 12px; padding-inline: 5px; }
  /* 新增强度：输入框吃掉按钮之外的剩余宽度 */
  .ai-eff-add { display: flex; width: 100%; }
  .ai-eff-add :deep(.ant-space-item:first-child) { flex: 1 1 auto; min-width: 0; }
  .ai-eff-input { width: 100%; min-width: 0; }
  /* 默认强度说明独占一行，避免和下拉框挤在一起 */
  .ai-eff-default { align-items: flex-start; }
  .ai-eff-default-hint { flex: 1 1 100%; min-width: 0; }
  /* 档位说明：key + 中文名一行，长说明另起一行占满宽度 */
  .ai-eff-legend { padding: 8px; }
  .ai-eff-legend-row {
    display: grid;
    grid-template-columns: 62px minmax(0, 1fr);
    column-gap: 8px;
    row-gap: 1px;
    padding: 3px 0;
  }
  .ai-eff-legend-key, .ai-eff-legend-name { width: auto; }
  .ai-eff-legend-desc { grid-column: 1 / -1; line-height: 1.55; }
}
</style>