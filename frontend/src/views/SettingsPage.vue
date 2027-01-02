<template>
  <!-- fill-page：长期记忆页需要列表占满剩余高度，只有这一页才把卡片/tabs 链拉满。
       a-spin 的 inheritAttrs=false，普通 class 会被丢弃，必须用 wrapper-class-name。 -->
  <a-spin :spinning="loading" :wrapper-class-name="isMemoryPage ? 'fill-page' : ''">
  <a-card size="small" class="settings-card">
    <a-tabs :activeKey="activeTab" @update:activeKey="onTabChange">
      <a-tab-pane key="general" :tab="t('settings.tabs.general')">
        <a-card size="small" :title="t('settings.locale.title')" style="margin-bottom: 16px">
          <a-form layout="inline">
            <a-form-item :label="t('settings.locale.label')">
              <a-select
                v-model:value="localeSel"
                :options="localeOptions"
                :loading="localeSaving"
                style="width: 220px"
                @change="onLocaleChange"
              />
            </a-form-item>
          </a-form>
          <div class="dim" style="margin-top: 8px">{{ t('settings.locale.hint') }}</div>
        </a-card>
        <a-card size="small" :title="t('settings.timezone.title')" style="margin-bottom: 16px">
          <a-form layout="inline">
            <a-form-item :label="t('settings.timezone.label')">
              <a-select
                v-model:value="timezoneSel"
                :options="tzOptions"
                :loading="timezoneSaving"
                show-search
                :filter-option="filterTimezone"
                style="width: 300px"
                @change="onTimezoneChange"
              />
            </a-form-item>
          </a-form>
          <div class="dim" style="margin-top: 8px">{{ t('settings.timezone.hint') }}</div>
        </a-card>
        <a-card size="small" :title="t('settings.logs.title')" style="margin-bottom: 16px">
          <a-form layout="inline">
            <a-form-item :label="t('settings.logs.retention')">
              <a-input-number v-model:value="logRetentionDays" :min="1" :max="365" :precision="0" style="width: 120px" />
              <span class="log-unit">{{ t('settings.logs.days') }}</span>
            </a-form-item>
            <a-form-item>
              <a-button type="primary" :loading="logRetentionSaving" @click="saveLogRetention">{{ t('common.save') }}</a-button>
            </a-form-item>
          </a-form>
          <div class="dim" style="margin-top: 8px">{{ t('settings.logs.hint') }}</div>
        </a-card>
        <a-card size="small" :title="t('settings.pluginAutoUpdate.title')" style="margin-bottom: 16px">
          <a-form layout="inline">
            <a-form-item :label="t('settings.pluginAutoUpdate.label')">
              <a-switch :checked="pluginAutoUpdate" :loading="pluginAutoSaving" @change="(v: boolean) => savePluginAutoUpdate(v)" />
            </a-form-item>
          </a-form>
          <div class="dim" style="margin-top: 8px">{{ t('settings.pluginAutoUpdate.hint') }}</div>
        </a-card>
        <a-card size="small" :title="t('settings.sitecheck.title')" style="margin-bottom: 16px">
          <a-form layout="inline" class="sitecheck-form">
            <a-form-item :label="t('settings.sitecheck.enabled')">
              <a-switch v-model:checked="checkSettings.enabled" />
            </a-form-item>
            <a-form-item :label="t('settings.sitecheck.concurrency')">
              <a-input-number v-model:value="checkSettings.concurrency" :min="1" :max="20" />
            </a-form-item>
            <a-form-item :label="t('settings.sitecheck.interval')">
              <a-input-number v-model:value="checkSettings.intervalSec" :min="30" :max="3600" />
            </a-form-item>
            <a-form-item>
              <a-button type="primary" :loading="checkSaving" @click="saveCheckSettings">{{ t('common.save') }}</a-button>
            </a-form-item>
          </a-form>
          <div class="dim" style="margin-top: 8px">{{ t('settings.sitecheck.hint') }}</div>
        </a-card>
        <a-card size="small" :title="t('settings.entry.title')" style="margin-bottom: 16px">
          <a-alert type="warning" show-icon style="margin-bottom: 12px"
            :message="t('settings.entry.alert')" />
          <a-form layout="inline" class="entry-form">
            <a-form-item :label="t('settings.entry.label')">
              <div class="entry-row">
                <a-input v-model:value="entryInput" style="width: 260px" :placeholder="t('settings.entry.placeholder')" />
                <a-button type="primary" :loading="entrySaving" @click="saveEntry">{{ t('settings.entry.save') }}</a-button>
              </div>
            </a-form-item>
          </a-form>
          <div class="dim" style="margin-top: 8px">
            {{ t('settings.entry.currentStatus', { status: entryEnabled ? t('settings.entry.currentEnabled', { url: origin + entryPath }) : t('settings.entry.currentDisabled') }) }}
          </div>
        </a-card>
        <a-descriptions :column="narrow ? 1 : 2" bordered size="small">
          <a-descriptions-item :label="t('settings.general.version')">{{ fmtVer(version) || '-' }}</a-descriptions-item>
          <a-descriptions-item :label="t('settings.general.port')">{{ settings.port }}</a-descriptions-item>
          <a-descriptions-item :label="t('settings.general.dataDir')">{{ settings.dataDir }}</a-descriptions-item>
          <a-descriptions-item :label="t('settings.general.nginxConfDir')">{{ settings.nginxPrefix }}</a-descriptions-item>
          <a-descriptions-item :label="t('settings.general.nginxLogsDir')">{{ settings.nginxLogsDir }}</a-descriptions-item>
          <a-descriptions-item :label="t('settings.general.nginxHtmlDir')">{{ settings.nginxHtmlDir }}</a-descriptions-item>
          <a-descriptions-item :label="t('settings.general.composeRoot')">{{ settings.composeRoot }}</a-descriptions-item>
          <a-descriptions-item :label="t('settings.general.acmePort')">{{ settings.challengePort }}</a-descriptions-item>
          <a-descriptions-item :label="t('settings.general.updateUrl')" :span="narrow ? 1 : 2">{{ settings.updateUrl }}</a-descriptions-item>
        </a-descriptions>
      </a-tab-pane>

      <a-tab-pane key="update" :tab="t('settings.tabs.update')">
        <a-space direction="vertical" style="width: 100%">
          <a-space>
            <a-button type="primary" :loading="checking" @click="checkUpdate">{{ t('settings.update.check') }}</a-button>
            <a-button v-if="info?.updateAvailable && !isDevBuild" type="primary" danger :loading="applying" @click="applyUpdate">
              {{ info?.mode === 'container' ? t('settings.update.applyContainer') : t('settings.update.applyBinary') }}
            </a-button>
          </a-space>
          <a-alert v-if="restarting" type="info" show-icon :message="restartingMessage" />
          <!-- 上次更新的真实结果（状态文件跨重启保留）：失败必须看得见原因 -->
          <a-alert v-else-if="updateState?.state === 'failed'" type="error" show-icon closable
            :message="t('settings.update.failedAlert', { error: updateState.error || '—' })"
            :description="t('settings.update.failedHint')" @close="ackUpdateState" />
          <a-alert v-else-if="updateState?.state === 'done'" type="success" show-icon closable
            :message="t('settings.update.doneAlert', { version: fmtVer(updateState.version || updateState.target || '') })"
            @close="ackUpdateState" />
          <a-alert v-if="info" :type="info.updateAvailable ? 'warning' : 'success'" show-icon
            :message="info.updateAvailable
              ? t('settings.update.available', { latest: fmtVer(info.latest), current: fmtVer(info.current) })
              : t('settings.update.upToDate', { current: fmtVer(info.current) })" />
          <a-alert v-if="isDevBuild" type="warning" show-icon
            :message="t('settings.update.devBuild')" />
          <a-card v-if="info?.updateAvailable && changelogLoading" size="small" class="changelog-card">
            <a-spin size="small" />
            <span class="dim" style="margin-left: 8px">{{ t('settings.update.changelogLoading') }}</span>
          </a-card>
          <a-card v-else-if="info?.updateAvailable && changelog.length" size="small" class="changelog-card">
            <template #title>
              {{ t('settings.update.changelog') }}
              <span class="dim changelog-hint">{{ t('settings.update.changelogHint', { from: fmtVer(info.current), to: fmtVer(info.latest), n: changelog.length }) }}</span>
            </template>
            <template #extra>
              <a v-if="info.releaseUrl" :href="info.releaseUrl" target="_blank" rel="noopener noreferrer">{{ t('settings.update.latestRelease') }}</a>
            </template>
            <a-collapse v-model:activeKey="openVersions" ghost>
              <a-collapse-panel v-for="e in changelog" :key="e.version">
                <template #header>
                  <span class="cl-ver">{{ fmtVer(e.version) }}</span>
                  <span v-if="e.name && e.name !== e.version && e.name !== fmtVer(e.version)" class="cl-name">{{ e.name }}</span>
                  <span v-if="e.date" class="dim cl-date">{{ fmtDate(e.date) }}</span>
                </template>
                <StreamMarkdown v-if="e.notes" :text="e.notes" />
                <div v-else class="dim">{{ t('settings.update.noNotes') }}</div>
                <a v-if="e.url" :href="e.url" target="_blank" rel="noopener noreferrer" class="cl-link">{{ t('settings.update.viewOnGithub') }}</a>
              </a-collapse-panel>
            </a-collapse>
          </a-card>
          <a-alert v-else-if="info?.updateAvailable && !changelogLoading" type="info" show-icon
            :message="changelogFailed
              ? t('settings.update.changelogUnavailable')
              : info.changelogError ? t('settings.update.changelogErrorPartial', { error: info.changelogError }) : t('settings.update.noNotes')" />
          <a-alert v-if="info?.updateAvailable && changelog.length && info?.changelogError" type="warning" show-icon
            :message="t('settings.update.changelogErrorMore', { error: info.changelogError })" />
          <a-alert type="info" show-icon
            :message="info?.mode === 'container'
              ? t('settings.update.modeContainer')
              : t('settings.update.modeBinary')" />
          <a-alert v-if="settings.updateUrl?.includes('github.com')" type="warning" show-icon
            :message="t('settings.update.ghMirror')" />
        </a-space>
      </a-tab-pane>

      <a-tab-pane key="maintenance" :tab="t('settings.tabs.maintenance')">
        <div style="height: 360px; border: 1px solid var(--border-card)">
          <AceEditor v-model="maintTemplate" mode="html" />
        </div>
        <a-button type="primary" style="margin-top: 10px" @click="saveMaint">{{ t('settings.maintenance.save') }}</a-button>
        <span class="dim" style="margin-left: 10px">{{ varHint }}</span>
      </a-tab-pane>

      <a-tab-pane key="password" :tab="t('settings.tabs.password')">
        <a-form layout="vertical" style="max-width: 380px">
          <a-form-item :label="t('settings.password.currentUsername')"><a-input :value="authName" disabled /></a-form-item>
          <a-form-item :label="t('settings.password.newUsername')"><a-input v-model:value="newU" /></a-form-item>
          <a-form-item :label="t('settings.password.currentPassword')"><a-input-password v-model:value="unPw" /></a-form-item>
          <a-button type="primary" @click="changeUn">{{ t('settings.password.changeUsername') }}</a-button>
        </a-form>
        <a-divider style="max-width: 380px" />
        <a-form layout="vertical" style="max-width: 380px">
          <a-form-item :label="t('settings.password.oldPassword')"><a-input-password v-model:value="oldP" /></a-form-item>
          <a-form-item :label="t('settings.password.newPassword')"><a-input-password v-model:value="newP" /></a-form-item>
          <a-form-item :label="t('settings.password.confirmPassword')"><a-input-password v-model:value="newP2" @pressEnter="changePw" /></a-form-item>
          <a-button type="primary" @click="changePw">{{ t('settings.password.change') }}</a-button>
        </a-form>
      </a-tab-pane>

      <a-tab-pane key="audit" :tab="t('settings.tabs.audit')">
        <a-table :data-source="audit" :columns="auditCols" size="small" row-key="id" :pagination="{ pageSize: 15 }" :scroll="{ x: 760 }">
          <template #bodyCell="{ column, record }">
            <template v-if="column.key === 'time'">{{ fmtTime(record.time) }}</template>
            <template v-else-if="column.key === 'action'">
              <span :title="record.action">{{ record.actionLabel || record.action }}</span>
            </template>
          </template>
        </a-table>
      </a-tab-pane>

      <!-- 运维Agent：二级菜单为 tab 上的下拉，点它选子页；选中后子项名以 tag 形式跟在「Agent运维」后，
           菜单只列其它子页、选完收起 -->
      <a-tab-pane key="ai">
        <template #tab>
          <a-dropdown v-model:open="aiDropdownOpen" :trigger="['click']">
            <span class="ai-tab-label" @click.stop>{{ t('settings.ai.tab') }}<a-tag v-if="aiSub" class="ai-tab-tag">{{ aiSubLabel }}</a-tag><DownOutlined class="ai-tab-caret" /></span>
            <template #overlay>
              <a-menu @click="onAiMenuClick">
                <a-menu-item v-for="p in aiMenuPages" :key="p.key">{{ p.label }}</a-menu-item>
              </a-menu>
            </template>
          </a-dropdown>
        </template>
        <SettingsAiTab :page="aiSub || 'llm'" />
      </a-tab-pane>

      <a-tab-pane key="backup" :tab="t('settings.tabs.backup')">
        <a-spin :spinning="backupBusy">
          <a-row :gutter="16">
            <!-- 左：定时备份 + 备份范围 + 操作 -->
            <a-col :xs="24" :md="10">
              <a-card size="small" :title="t('settings.backup.schedule.title')" class="backup-card">
                <a-form layout="vertical">
                  <a-form-item>
                    <a-space>
                      <a-switch v-model:checked="schedule.enabled" />
                      <span>{{ t('settings.backup.schedule.enable') }}</span>
                    </a-space>
                  </a-form-item>
                  <template v-if="schedule.enabled">
                    <a-form-item :label="t('settings.backup.schedule.frequency')">
                      <a-select v-model:value="cronPreset" :options="cronPresets" style="width: 180px" @change="onCronPresetChange" />
                      <a-input v-if="cronPreset === 'custom'" v-model:value="schedule.cron"
                        :placeholder="t('settings.backup.schedule.cronPlaceholder')" style="margin-top: 8px" />
                      <div class="dim" style="margin-top: 6px">{{ t('settings.backup.schedule.nextRun', { time: schedule.nextRun ? fmtTime(schedule.nextRun) : '-' }) }}</div>
                    </a-form-item>
                    <a-form-item :label="t('settings.backup.schedule.items')">
                      <a-select v-model:value="schedule.items" mode="multiple" :options="scheduleItemOptions"
                        :placeholder="t('settings.backup.schedule.itemsPlaceholder')" allow-clear />
                    </a-form-item>
                  </template>
                  <a-form-item :label="t('settings.backup.schedule.afterPack')">
                    <a-space>
                      <a-checkbox v-model:checked="schedule.uploadRemote" :disabled="!remoteReady">{{ t('settings.backup.schedule.uploadRemote') }}</a-checkbox>
                      <span v-if="!remoteReady" class="dim">{{ t('settings.backup.schedule.remoteFirst') }}</span>
                    </a-space>
                    <div class="dim" style="margin-top: 6px">{{ t('settings.backup.schedule.remoteKeepHint') }}</div>
                  </a-form-item>
                  <a-form-item :label="t('settings.backup.schedule.keep')">
                    <a-space>
                      <a-input-number v-model:value="schedule.keep" :min="0" :max="999" style="width: 100px" />
                      <span class="dim">{{ t('settings.backup.schedule.keepHint') }}</span>
                    </a-space>
                  </a-form-item>
                  <div v-if="schedule.lastRun" class="dim" style="margin-bottom: 8px">
                    {{ t('settings.backup.schedule.lastRun', { time: fmtTime(schedule.lastRun.time) }) }} ·
                    {{ schedule.lastRun.ok ? t('common.success') : t('common.failed') + (schedule.lastRun.error ? t('settings.backup.schedule.errorSuffix', { error: schedule.lastRun.error }) : '') }}
                  </div>
                  <a-button type="primary" :loading="schedSaving" @click="saveSchedule">{{ t('settings.backup.schedule.save') }}</a-button>
                </a-form>
              </a-card>

              <a-card size="small" :title="t('settings.backup.crypt.title')" class="backup-card">
                <a-spin v-if="cryptState === 'loading'" size="small" />
                <a-alert v-else-if="cryptState !== 'ready'" type="error" show-icon
                  :message="cryptState === 'repair' ? t('settings.backup.crypt.repair') : t('settings.backup.crypt.unavailable')">
                  <template #action>
                    <a-button size="small" :disabled="cryptSaving" @click="loadCrypt">{{ t('common.retry') }}</a-button>
                  </template>
                </a-alert>
                <a-form v-if="cryptState === 'ready' || cryptState === 'repair'" layout="vertical" :disabled="cryptSaving">
                  <a-form-item>
                    <a-space>
                      <a-switch v-model:checked="crypt.enabled" :disabled="cryptState === 'repair'" />
                      <span>{{ t('settings.backup.crypt.enable') }}</span>
                    </a-space>
                    <div class="dim" style="margin-top: 6px">
                      {{ t('settings.backup.crypt.hint') }}
                      <code>{{ t('settings.backup.crypt.example') }}</code>
                    </div>
                  </a-form-item>
                  <a-form-item v-if="crypt.enabled" :label="t('settings.backup.crypt.password')">
                    <a-input-password v-model:value="crypt.password" :placeholder="crypt.passwordSet ? t('settings.backup.crypt.passwordPlaceholder') : ''" />
                  </a-form-item>
                  <a-button :loading="cryptSaving" :disabled="!canSaveCrypt" @click="saveCrypt">{{ t('settings.backup.crypt.save') }}</a-button>
                </a-form>
              </a-card>

              <a-card size="small" :title="t('settings.backup.scope.title')" class="backup-card">
                <div class="scope-head">
                  <a-checkbox :checked="allItemsChecked" @change="toggleAllItems">{{ t('settings.backup.scope.selectAll') }}</a-checkbox>
                  <span class="dim scope-save-state">{{ scopeSaving ? t('settings.backup.scope.saving') : (scopeSaved ? t('settings.backup.scope.saved') : '') }}</span>
                </div>
                <a-checkbox-group v-model:value="backupItems" class="item-group" @change="onScopeChange">
                  <div v-for="it in backupItemMetas" :key="it.key" class="item-row">
                    <a-checkbox :value="it.key">
                      <div class="item-label">{{ it.label }}</div>
                      <div class="item-desc">{{ it.desc }}</div>
                    </a-checkbox>
                  </div>
                </a-checkbox-group>
                <a-divider style="margin: 12px 0" />
                <a-space>
                  <a-button type="primary" :loading="creating" :disabled="backupItems.length === 0 || cryptState !== 'ready' || cryptSaving" @click="createBackup">{{ t('settings.backup.scope.create') }}</a-button>
                  <a-upload :show-upload-list="false" :before-upload="restoreBefore">
                    <a-button :loading="restoring">{{ t('settings.backup.scope.restore') }}</a-button>
                  </a-upload>
                </a-space>
                <div v-if="backupItems.length === 0" class="scope-empty-warning">{{ t('settings.backup.scope.emptyWarning') }}</div>
                <div class="dim" style="margin-top: 8px">{{ t('settings.backup.scope.hint') }}</div>
              </a-card>

              <a-card size="small" :title="t('settings.backup.remote.title')" class="backup-card">
                <a-form layout="vertical">
                  <a-form-item :label="t('settings.backup.remote.kind')">
                    <a-select v-model:value="remote.kind" :options="remoteKindOptions" @change="onKindChange" />
                  </a-form-item>
                  <template v-if="remote.kind === 'webdav'">
                    <a-form-item :label="t('settings.backup.remote.webdavUrl')">
                      <a-input v-model:value="remote.url" :placeholder="t('settings.backup.remote.webdavUrlPlaceholder')" />
                    </a-form-item>
                    <a-row :gutter="12">
                      <a-col :span="12">
                        <a-form-item :label="t('settings.backup.remote.username')">
                          <a-input v-model:value="remote.username" />
                        </a-form-item>
                      </a-col>
                      <a-col :span="12">
                        <a-form-item :label="t('settings.backup.remote.password')">
                          <a-input-password v-model:value="remote.password" :placeholder="remote.passwordSet ? t('settings.backup.remote.passwordPlaceholder') : ''" />
                        </a-form-item>
                      </a-col>
                    </a-row>
                    <a-form-item :label="t('settings.backup.remote.remoteDir')">
                      <a-input v-model:value="remote.remoteDir" :placeholder="t('settings.backup.remote.remoteDirPlaceholder')" />
                    </a-form-item>
                  </template>
                  <template v-if="remote.kind === 'googledrive' || remote.kind === 'onedrive'">
                    <a-alert type="info" show-icon style="margin-bottom: 12px"
                      :message="remote.kind === 'googledrive' ? t('settings.backup.remote.gdAppNeeded') : t('settings.backup.remote.azAppNeeded')"
                      :description="remote.kind === 'googledrive'
                        ? t('settings.backup.remote.gdAppDesc')
                        : t('settings.backup.remote.azAppDesc')" />
                    <a-form-item :label="t('settings.backup.remote.clientId')">
                      <a-input v-model:value="remote.clientId" :placeholder="t('settings.backup.remote.clientIdPlaceholder')" />
                    </a-form-item>
                    <a-form-item :label="t('settings.backup.remote.clientSecret')">
                      <a-input-password v-model:value="remote.clientSecret"
                        :placeholder="remote.clientSecretSet ? t('settings.backup.remote.clientSecretSetPlaceholder') : t('settings.backup.remote.clientSecretPlaceholder')" />
                    </a-form-item>
                    <a-form-item :label="t('settings.backup.remote.redirectUri')">
                      <a-input-group compact>
                        <a-input :value="oauthRedirect" readonly style="width: calc(100% - 68px)" />
                        <a-button style="width: 68px" @click="copyRedirect">{{ t('common.copy') }}</a-button>
                      </a-input-group>
                    </a-form-item>
                    <a-form-item :label="t('settings.backup.remote.remoteDir')">
                      <a-input v-model:value="remote.remoteDir" :placeholder="t('settings.backup.remote.remoteDirOauthPlaceholder')" />
                    </a-form-item>
                    <a-form-item :label="t('settings.backup.remote.authStatus')">
                      <a-space wrap>
                        <a-tag :color="remote.authorized ? 'green' : 'default'">
                          {{ remote.authorized ? t('settings.backup.remote.connected', { account: remote.account ? ' · ' + remote.account : '' }) : t('settings.backup.remote.unauthorized') }}
                        </a-tag>
                        <a-button size="small" type="primary" ghost :loading="authorizing" @click="startOAuth">
                          {{ remote.authorized ? t('settings.backup.remote.reauthorize') : t('settings.backup.remote.authorize') }}
                        </a-button>
                        <a-popconfirm v-if="remote.authorized" :title="t('settings.backup.remote.disconnectConfirm')"
                          :ok-text="t('settings.backup.remote.disconnect')" :cancel-text="t('common.cancel')" @confirm="clearOAuth">
                          <a-button size="small" danger>{{ t('settings.backup.remote.disconnect') }}</a-button>
                        </a-popconfirm>
                      </a-space>
                      <div v-if="authorizing" class="dim" style="margin-top: 6px">{{ t('settings.backup.remote.authorizing') }}</div>
                    </a-form-item>
                  </template>
                  <a-form-item v-if="remote.kind !== 'local'" :label="t('settings.backup.remote.keep')">
                    <a-space>
                      <a-input-number v-model:value="remote.remoteKeep" :min="1" :max="999" style="width: 100px" />
                      <span class="dim">{{ t('settings.backup.remote.keepHint') }}</span>
                    </a-space>
                  </a-form-item>
                  <a-space>
                    <a-button @click="testRemote">{{ t('settings.backup.remote.test') }}</a-button>
                    <a-button type="primary" @click="saveRemote">{{ t('settings.backup.remote.save') }}</a-button>
                  </a-space>
                </a-form>
              </a-card>
            </a-col>

            <!-- 右：任务进度 + 备份记录 -->
            <a-col :xs="24" :md="14">
              <a-card size="small" :title="t('settings.backup.job.title')" class="backup-card">
                <div v-if="!job" class="dim">{{ t('settings.backup.job.empty') }}</div>
                <template v-else>
                  <div style="margin-bottom: 8px">
                    <a-space wrap :size="8">
                      <a-tag :color="jobStatus === 'success' ? 'green' : jobStatus === 'error' ? 'red' : 'blue'">
                        {{ jobStatusText }}
                      </a-tag>
                      <span>{{ jobKindText(job.kind) }}</span>
                      <span class="dim">{{ jobTargetText(job.target) }}</span>
                      <span v-if="job.trigger === 'schedule'" class="dim">{{ t('settings.backup.job.scheduled') }}</span>
                      <span v-if="jobStatus === 'running'" class="dim">{{ t('settings.backup.job.elapsed', { duration: jobElapsed }) }}</span>
                      <span v-if="jobStatus === 'error'" style="color: #ef4444">{{ job.error }}</span>
                    </a-space>
                  </div>
                  <pre ref="jobLogEl" class="runlog">{{ jobLines.join('\n') || t('settings.backup.job.waiting') }}</pre>
                </template>
                <template v-if="jobHistory.length">
                  <a-divider style="margin: 10px 0" />
                  <a-table :data-source="jobHistory" :columns="jobHistCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 560 }">
                    <template #bodyCell="{ column, record }">
                      <template v-if="column.key === 'startedAt'">{{ fmtTime(record.startedAt) }}</template>
                      <template v-if="column.key === 'kind'">{{ jobKindText(record.kind) }}</template>
                      <template v-if="column.key === 'target'">{{ jobTargetText(record.target) }}</template>
                      <template v-if="column.key === 'status'">
                        <a-tag :color="record.status === 'success' ? 'green' : record.status === 'error' ? 'red' : 'blue'">
                          {{ record.status === 'success' ? t('common.success') : record.status === 'error' ? t('common.failed') : t('settings.backup.job.running') }}
                        </a-tag>
                      </template>
                      <template v-if="column.key === 'duration'">{{ jobDuration(record) }}</template>
                    </template>
                  </a-table>
                </template>
              </a-card>

              <a-card size="small" :title="t('settings.backup.records.title')">
                <a-table :data-source="backupList" :columns="backupCols" size="small" row-key="name" :pagination="{ pageSize: 10 }" :scroll="{ x: 460 }">
                  <template #bodyCell="{ column, record }">
                    <template v-if="column.key === 'createdAt'">{{ fmtTime(record.createdAt) }}</template>
                    <template v-if="column.key === 'size'">{{ fmtBytes(record.size) }}</template>
                    <template v-if="column.key === 'items'">{{ t('settings.backup.records.items', { n: (record.items || []).length }) }}{{ record.encrypted ? ' 🔒' : '' }}</template>
                    <template v-if="column.key === 'action'">
                      <a-space :size="4">
                        <a-button size="small" @click="downloadBackup(record)">{{ t('settings.backup.records.download') }}</a-button>
                        <a-button size="small" @click="uploadRemote(record)">{{ t('settings.backup.records.upload') }}</a-button>
                        <a-button size="small" danger @click="removeBackup(record)">{{ t('common.delete') }}</a-button>
                      </a-space>
                    </template>
                  </template>
                </a-table>
              </a-card>
            </a-col>
          </a-row>
        </a-spin>
      </a-tab-pane>
    </a-tabs>
  </a-card>
  </a-spin>
</template>

<script setup lang="ts">
import { useElapsedClock, usePageVisible, usePolling } from '../composables/usePolling'
import { computed, nextTick, onDeactivated, onUnmounted, ref, watch } from 'vue'
import { isAxiosError } from 'axios'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { DownOutlined } from '@ant-design/icons-vue'
import { getQuiet, put, post, del, fmtTime, fmtBytes, fmtVer, http, wsTopic } from '../api'
import { browserLocale, currentLocale, setLocale, storeLocaleMirror, type LocaleCode } from '../i18n'
import { fmtDate, fmtDuration } from '../utils/format'
import { currentTimezone, setPanelTimezone, storeTimezoneMirror, timezoneOptions } from '../utils/timezone'
import { copyText } from '../utils/clipboard'
import { useAuth } from '../store/auth'
import AceEditor from '../components/AceEditor.vue'
import SettingsAiTab from '../components/SettingsAiTab.vue'
import StreamMarkdown from '../components/StreamMarkdown.vue'

const { t } = useI18n()
const auth = useAuth()
const narrow = ref(window.matchMedia('(max-width: 767px)').matches)

const authName = computed(() => auth.username)
// 设置页 Tab：从授权回调返回时带 ?tab=backup，直接落到备份页。
// 受控 activeKey（此前 v-model:value 并非 Tabs 的受控 prop，深链 ?tab= 实际不生效）
const activeTab = ref('general')
const onTabChange = (k: string | number) => {
  // 「Agent运维」tab 点击只展开二级下拉（含 tab 边缘空白区命中），子页选择见 onAiMenuClick
  if (k === 'ai') {
    aiDropdownOpen.value = true
    return
  }
  activeTab.value = String(k)
}

// ---- 运维Agent 二级菜单：tab 本身即下拉触发器，选中子页后 tab 显示子页名 ----
const aiPages = computed(() => [
  { key: 'llm', label: t('settings.ai.pages.llm') },
  { key: 'agent', label: t('settings.ai.pages.agent') },
  { key: 'session', label: t('settings.ai.pages.session') },
  { key: 'kb', label: t('settings.ai.pages.kb') },
  { key: 'memory', label: t('settings.ai.pages.memory') },
  { key: 'inspect', label: t('settings.ai.pages.inspect') },
  { key: 'extmcp', label: t('settings.ai.pages.extmcp') },
])
const aiSub = ref('')
const aiDropdownOpen = ref(false)
const aiSubLabel = computed(() => aiPages.value.find(p => p.key === aiSub.value)?.label || '')
// 长期记忆页要撑满内容区（列表占满剩余高度）：只有这一页给卡片/tabs 链加 fill-page
const isMemoryPage = computed(() => activeTab.value === 'ai' && aiSub.value === 'memory')
// 下拉只列「可切换到的其它子页」，当前子页不出现；选中后收起菜单
const aiMenuPages = computed(() => aiPages.value.filter(p => p.key !== aiSub.value))
const onAiMenuClick = ({ key }: { key: string | number }) => {
  aiSub.value = String(key)
  activeTab.value = 'ai'
  aiDropdownOpen.value = false // 选完收起（当前 antd 版本菜单项点击不会自动收起，显式关闭）
}
const settings = ref<any>({})

// ---- 界面语言：auto = 每次打开面板跟随浏览器；zh-CN/en-US = 手动固定 ----
const localeSel = ref<string>('')
const localeSaving = ref(false)
const isLocaleCode = (v?: string): v is LocaleCode => v === 'zh-CN' || v === 'en-US'
const localeOptions = computed(() => [
  { value: 'auto', label: t('settings.locale.auto') },
  { value: 'zh-CN', label: '简体中文' },
  { value: 'en-US', label: 'English' },
])
const applyLocaleState = (st: { mode?: string; locale?: string; initialized?: boolean } | null | undefined) => {
  if (!st?.initialized) {
    localeSel.value = isLocaleCode(currentLocale()) ? currentLocale() : browserLocale()
  } else if (st.mode === 'auto') {
    localeSel.value = 'auto'
  } else {
    localeSel.value = isLocaleCode(st.locale) ? st.locale : browserLocale()
  }
}
const onLocaleChange = async (v: string | number) => {
  const value = String(v)
  localeSel.value = value
  const mode = value === 'auto' ? 'auto' : 'manual'
  const loc: LocaleCode = value === 'auto' ? browserLocale() : (value as LocaleCode)
  localeSaving.value = true
  try {
    await put('/api/settings/locale', { mode, locale: loc })
    storeLocaleMirror(mode, loc)
    await setLocale(loc)
    message.success(t('settings.locale.saved'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.locale.saveFailed'))
  } finally {
    localeSaving.value = false
  }
}

// ---- 面板时区：首次登录已按浏览器落种子，这里可手动改；定时任务与页面时间统一跟随 ----
const timezoneSel = ref<string>('')
const timezoneSaving = ref(false)
const tzOptions = computed(() => timezoneOptions())
const filterTimezone = (input: string, option: { value: string; label: string }) => {
  const q = input.toLowerCase()
  return option.value.toLowerCase().includes(q) || option.label.toLowerCase().includes(q)
}
const applyTimezoneState = (st: { timezone?: string; initialized?: boolean } | null | undefined) => {
  timezoneSel.value = st?.initialized && st.timezone ? st.timezone : currentTimezone()
}
const onTimezoneChange = async (v: string | number) => {
  const tz = String(v)
  timezoneSel.value = tz
  timezoneSaving.value = true
  try {
    await put('/api/settings/timezone', { timezone: tz })
    storeTimezoneMirror(tz)
    setPanelTimezone(tz)
    message.success(t('settings.timezone.saved'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('settings.timezone.saveFailed'))
  } finally {
    timezoneSaving.value = false
  }
}
const version = ref('')
const info = ref<any>(null)
const checking = ref(false)
const applying = ref(false)
const restarting = ref(false)
const restartPhase = ref('')
// 后端落盘的更新状态（idle/running/done/failed）；跨进程重启保留，页面开页即展示真实结果
const updateState = ref<any>(null)
const changelogLoading = ref(false)
const changelogFailed = ref(false)
const restartElapsed = ref(0)
let restartTick: number | undefined
const restartingMessage = computed(() => {
  const base = info.value?.mode === 'container'
    ? t('settings.update.restartingContainer')
    : t('settings.update.restartingBinary')
  const parts = [base]
  if (restartPhase.value) parts.push(t('settings.update.phaseHint', { phase: restartPhase.value }))
  if (restartElapsed.value > 0) parts.push(t('settings.update.restartingElapsed', { duration: fmtDuration(restartElapsed.value) }))
  return parts.join(' ')
})
// 检查更新返回的逐版本日志（新版本在前）；无更新时不展示
type ChangelogEntry = {
  version: string
  name?: string
  date?: string
  notes?: string
  url?: string
}
const changelog = computed<ChangelogEntry[]>(() =>
  Array.isArray(info.value?.changelog) ? info.value.changelog : [])
const openVersions = ref<string[]>([])
// dev 构建（本地 exe 直接运行）不支持容器式一键更新
const isDevBuild = computed(() => /dev|^0\.0\.0/.test(version.value || '') || /dev|^0\.0\.0/.test(info.value?.current || ''))
const maintTemplate = ref('')
const varHint = computed(() => `${t('settings.maintenance.varHint')} {domain} {time} {message}${t('settings.maintenance.varHintTail')}`)
const oldP = ref('')
const newP = ref('')
const newP2 = ref('')
const newU = ref('')
const unPw = ref('')
const audit = ref<any[]>([])

// ---- 日志保存：统一 WAF 全部日志的保留天数，默认 7 天 ----
const logRetentionDays = ref<number | null>(7)
const logRetentionSaving = ref(false)
const saveLogRetention = async () => {
  const days = Number(logRetentionDays.value)
  if (!Number.isInteger(days) || days < 1 || days > 365) {
    message.error(t('settings.logs.invalid'))
    return
  }
  logRetentionSaving.value = true
  try {
    const r = await put<{ days?: number }>('/api/settings/logs', { days })
    logRetentionDays.value = r?.days ?? days
    message.success(t('settings.logs.saved'))
  } catch { /* 全局拦截器已提示 */ } finally {
    logRetentionSaving.value = false
  }
}

// ---- 插件自动更新：默认开启，仅自动升级权限未增加的外部已授权插件 ----
const pluginAutoUpdate = ref(true)
const pluginAutoSaving = ref(false)
const savePluginAutoUpdate = async (checked: boolean) => {
  if (pluginAutoSaving.value) return
  pluginAutoSaving.value = true
  try {
    const r = await put<{ autoUpdate?: boolean }>('/api/settings/plugins', { autoUpdate: checked })
    pluginAutoUpdate.value = r?.autoUpdate ?? checked
    message.success(t('settings.pluginAutoUpdate.saved'))
  } catch {
    message.error(t('settings.pluginAutoUpdate.saveFailed'))
  } finally {
    pluginAutoSaving.value = false
  }
}

// ---- 安全入口 ----
const entryInput = ref('')
const entryPath = ref('')
const entryEnabled = ref(false)
const entrySaving = ref(false)
const origin = window.location.origin


const loadEntry = async () => {
  try {
    const r = await getQuiet<any>('/api/settings/entry')
    entryPath.value = r?.entryPath || ''
    entryEnabled.value = !!r?.enabled
    entryInput.value = entryPath.value
  } catch { /* 忽略：未配置时保持关闭态 */ }
}

const saveEntry = async () => {
  entrySaving.value = true
  try {
    const r = await put<{ ok: boolean; entryPath: string; enabled: boolean }>('/api/settings/entry', { entryPath: entryInput.value.trim() })
    if (!r.ok) return
    entryPath.value = r.entryPath || ''
    entryEnabled.value = !!r.enabled
    entryInput.value = entryPath.value
    if (r.enabled) {
      message.success(t('settings.entry.enabledToast', { path: r.entryPath }))
      // 启用后旧路径会 404，跳到新入口下的设置页（后端注入 base，前端路由正常）
      setTimeout(() => { window.location.href = r.entryPath + '/settings' }, 800)
    } else {
      message.success(t('settings.entry.disabledToast'))
      setTimeout(() => { window.location.href = '/settings' }, 800)
    }
  } finally { entrySaving.value = false }
}

// ---- 备份与恢复 ----
type BackupResult = { ok: boolean; error?: string }
type BackupFile = { name: string; size: number; items: string[]; createdAt: string }
type BackupJob = {
  id: string; status: string; kind: string; target: string; trigger: string; startedAt: string; error?: string
  total: number; start: number; lines?: string[]
}
const backupBusy = ref(false)
const creating = ref(false)
const restoring = ref(false)
const backupItems = ref<string[]>([])
const backupItemMetas = ref<any[]>([])
const scopeSaving = ref(false)
const scopeSaved = ref(false)
let scopeTouched = false // 用户是否已手动改过勾选（避免首次加载的异步回包覆盖用户刚做的操作）
let scopeLoaded = false
let scopePending = 0
let scopeSaveChain: Promise<void> = Promise.resolve()
let scopeSavedTimer: number | undefined
const backupList = ref<BackupFile[]>([])
const remote = ref<any>({
  enabled: false, kind: 'local', url: '', username: '', password: '', passwordSet: false, remoteDir: '',
  clientId: '', clientSecret: '', clientSecretSet: false, refreshToken: '', account: '', authorized: false, remoteKeep: 2,
})
const remoteKindOptions = computed(() => [
  { value: 'local', label: t('settings.backup.remote.kindLocal') },
  { value: 'webdav', label: 'WebDAV' },
  { value: 'googledrive', label: 'Google Drive' },
  { value: 'onedrive', label: 'OneDrive' },
])
const oauthRedirect = ref('')
const authorizing = ref(false)
let oauthTimer: number | undefined

// 回调地址按浏览器实际访问地址生成（反代/自定义域名下最可靠），并原样展示给用户去厂商后台加白名单。
const computeRedirect = () => {
  oauthRedirect.value = `${location.origin}/api/backup/oauth/callback`
}
const backupCols = computed(() => [
  { title: t('common.time'), dataIndex: 'createdAt', key: 'createdAt', width: 160 },
  { title: t('settings.backup.records.size'), dataIndex: 'size', key: 'size', width: 90 },
  { title: t('settings.backup.records.scope'), dataIndex: 'items', key: 'items', width: 80 },
  { title: t('common.actions'), key: 'action' },
])
const allItemsChecked = computed(() => backupItemMetas.value.length > 0 && backupItems.value.length === backupItemMetas.value.length)

const loadBackup = async () => {
  computeRedirect()
  void loadCrypt()
  const [itemsR, listR, remoteR, schedR, scopeR] = await Promise.allSettled([
    getQuiet<{ items: { key: string; label: string; desc: string }[] }>('/api/backup/items'),
    getQuiet<{ list: BackupFile[] }>('/api/backup/list'),
    getQuiet<{ authorized: boolean; kind: string; account: string }>('/api/backup/remote'),
    getQuiet('/api/backup/schedule'),
    getQuiet<{ items: string[] }>('/api/backup/scope'),
  ])
  if (itemsR.status === 'fulfilled') backupItemMetas.value = itemsR.value?.items || []
  if (listR.status === 'fulfilled') backupList.value = listR.value?.list || []
  if (remoteR.status === 'fulfilled' && remoteR.value) {
    remote.value = { ...remote.value, ...remoteR.value, password: '', clientSecret: '' }
  }
  if (schedR.status === 'fulfilled' && schedR.value) {
    schedule.value = { ...schedule.value, ...schedR.value }
    syncCronPreset()
  }
  // 备份范围首次加载取服务端持久化值；未保存过后端回默认全选，空数组是用户显式取消全部。
  if (!scopeLoaded && !scopeTouched && scopeR.status === 'fulfilled' && Array.isArray(scopeR.value?.items)) {
    backupItems.value = scopeR.value.items
    scopeLoaded = true
  }
}

// 勾选变化立即落库：串行队列保证快速连点时按操作顺序提交，最后显示的「已保存」只对应最新一次。
const persistScope = () => {
  const snapshot = [...backupItems.value]
  scopeTouched = true
  scopeSaved.value = false
  window.clearTimeout(scopeSavedTimer)
  scopePending += 1
  scopeSaving.value = true
  scopeSaveChain = scopeSaveChain.then(async () => {
    let ok = false
    try {
      const r = await put<BackupResult>('/api/backup/scope', { items: snapshot })
      ok = !!r?.ok
    } catch { /* 全局拦截器已提示 */ }
    scopePending -= 1
    if (scopePending === 0) {
      scopeSaving.value = false
      if (ok) {
        scopeSaved.value = true
        scopeSavedTimer = window.setTimeout(() => { scopeSaved.value = false }, 2000)
      }
    }
  })
}

const onScopeChange = (vals: any) => {
  backupItems.value = Array.isArray(vals) ? vals : []
  persistScope()
}

const toggleAllItems = (e: any) => {
  backupItems.value = e.target.checked ? backupItemMetas.value.map((i: any) => i.key) : []
  persistScope()
}

// ---- 备份任务进度（WS 实时 + 2s 快照轮询兜底，模式同 AppsPage 的 compose 任务）----
const pageVisible = usePageVisible()
const job = ref<BackupJob | null>(null)
const jobLines = ref<string[]>([])
const jobTotal = ref(0)
const jobHistory = ref<BackupJob[]>([])
const jobLogEl = ref<HTMLElement | null>(null)
let pendingJobSync = false
const backupRunning = () => job.value?.status === 'running'
const nowTick = useElapsedClock(backupRunning, pageVisible)
const backupItemLabels = computed(() => {
  const m = new Map<string, string>()
  for (const it of backupItemMetas.value) m.set(String(it.key), String(it.label || it.key))
  return m
})

// 任务对象的原始值对创建/恢复任务是勾选项键（database,certs,…），上传/下载则是包名。
// 键全部命中时按当前语言展示标签，否则原样显示包名。
const jobTargetText = (target: string) => {
  const parts = String(target || '').split(',').map((s) => s.trim()).filter(Boolean)
  if (!parts.length) return target || ''
  const labels = parts.map((p) => backupItemLabels.value.get(p))
  if (labels.some((l) => !l)) return target
  if (backupItemMetas.value.length > 0 && parts.length === backupItemMetas.value.length) {
    return t('settings.backup.job.allItems')
  }
  return labels.join(t('settings.backup.job.itemSep'))
}

const jobStatus = computed(() => job.value?.status || '')
const jobStatusText = computed(() => jobStatus.value === 'success'
  ? t('settings.backup.job.completed')
  : jobStatus.value === 'error' ? t('common.failed') : t('settings.backup.job.running'))
const jobElapsed = computed(() => {
  const st = job.value?.startedAt ? new Date(job.value.startedAt).getTime() : 0
  if (!st) return '-'
  const sec = Math.max(0, Math.floor((nowTick.value - st) / 1000))
  return fmtDuration(sec)
})
const jobHistCols = computed(() => [
  { title: t('common.time'), dataIndex: 'startedAt', key: 'startedAt', width: 160 },
  { title: t('common.type'), dataIndex: 'kind', key: 'kind', width: 90 },
  { title: t('settings.backup.job.colTarget'), dataIndex: 'target', key: 'target', ellipsis: true },
  { title: t('settings.backup.job.colResult'), key: 'status', width: 70 },
  { title: t('settings.backup.job.colDuration'), key: 'duration', width: 90 },
])
const jobKindText = (k: string) => ({
  create: t('settings.backup.job.kind.create'),
  upload: t('settings.backup.job.kind.upload'),
  download: t('settings.backup.job.kind.download'),
  restore: t('settings.backup.job.kind.restore'),
} as any)[k] || k
const jobDuration = (r: any) => {
  if (!r.startedAt || !r.endedAt) return '-'
  const sec = Math.max(1, Math.round((new Date(r.endedAt).getTime() - new Date(r.startedAt).getTime()) / 1000))
  return fmtDuration(sec)
}

// HTTP 快照在途期间，WS 可能已经追加了其中的部分行。两条通道只推进同一个游标。
const appendJobLines = (start: number, lines: string[]) => {
  const skip = Math.max(0, jobTotal.value - start)
  if (skip >= lines.length) return
  jobLines.value.push(...lines.slice(skip))
  jobTotal.value = start + lines.length
  if (jobLines.value.length > 2000) jobLines.value.splice(0, jobLines.value.length - 2000)
  nextTick(() => { const el = jobLogEl.value; if (el) el.scrollTop = el.scrollHeight })
}

let historySeq = 0
const loadJobHistory = async () => {
  const seq = ++historySeq
  try {
    const r = await getQuiet<{ jobs: BackupJob[] }>('/api/backup/jobs')
    if (seq === historySeq) jobHistory.value = r?.jobs || []
  } catch { /* ignore */ }
}

const readJob = (since: number) => getQuiet<{ job: BackupJob | null }>('/api/backup/job', { since })
const syncJob = async (initial: boolean) => {
  const since = backupRunning() ? jobTotal.value : 0
  let finished = false
  try {
    let { job: snapshot } = await readJob(since)
    // 离开期间可能换了新任务；旧任务的行号不能用于新任务。
    if (pageVisible.value && since && snapshot && snapshot.id !== job.value?.id) {
      snapshot = (await readJob(0)).job
    }
    if (pageVisible.value) {
      if (!snapshot || snapshot.id !== job.value?.id) {
        jobLines.value = []
        jobTotal.value = 0
      } else if (backupRunning() && snapshot.status !== 'running') {
        finished = true
        if (snapshot.status === 'success') message.success(t('settings.backup.job.doneToast'))
        else message.error(t('settings.backup.job.failToast', { error: snapshot.error || t('settings.backup.job.unknownError') }))
      }
      job.value = snapshot
      if (snapshot?.lines) appendJobLines(snapshot.start, snapshot.lines)
    }
  } catch { /* 轮询失败保留上一帧 */ }
  if (!pageVisible.value) { pendingJobSync = true; return }
  // 进入设置页时备份资料已独立刷新；轮询取得终态时才需要额外刷新一次。
  if (finished && !initial) void loadBackup()
  // 历史列表有独立的请求序号，不能占用进度快照的在途锁、阻塞下一次轮询和完成通知。
  if (initial || finished) void loadJobHistory()
}

// 轮询和 WS 跳号共用在途快照。创建操作必须在旧快照结束后再读取最新任务。
let jobRequest: Promise<void> | undefined
const fetchJob = (initial = false) => {
  pendingJobSync = !pageVisible.value
  if (pendingJobSync) return
  return jobRequest ??= syncJob(initial).finally(() => { jobRequest = undefined })
}
const followJob = async () => {
  if (jobRequest) await jobRequest
  await fetchJob(true)
}

// 首帧和恢复由页面统一补齐；任务由服务端执行，不靠页面定时器驱动。
usePolling(fetchJob, 2000, { visible: pageVisible, enabled: backupRunning, immediate: false, resume: false })

watch(() => pageVisible.value && backupRunning(), (active, _, cleanup) => {
  if (!active) return
  cleanup(wsTopic<{ type: string; idx: number; line: string }>('backup-job', async m => {
    if (m.type === 'log') {
      if (m.idx === jobTotal.value) appendJobLines(m.idx, [m.line])
      else if (m.idx > jobTotal.value) void fetchJob()
    } else if (m.type === 'done') {
      if (jobRequest) await jobRequest
      if (backupRunning()) void fetchJob()
    }
  }))
})

const createBackup = async () => {
  if (backupItems.value.length === 0) {
    message.warning(t('settings.backup.scope.emptyWarning'))
    return
  }
  creating.value = true
  try {
    const r = await post<BackupResult>('/api/backup/create', { items: backupItems.value })
    if (r.ok) {
      message.info(t('settings.backup.job.startedToast'))
      await followJob()
    }
  } finally { creating.value = false }
}

const downloadBackup = (record: any) => {
  window.open(`/api/backup/download?name=${encodeURIComponent(record.name)}`, '_blank')
}

const uploadRemote = async (record: any) => {
  const r = await post<BackupResult>(`/api/backup/${encodeURIComponent(record.name)}/upload-remote`)
  if (r.ok) {
    message.info(t('settings.backup.job.uploadStartedToast'))
    await followJob()
  }
}

// ---- 定时备份 ----
const schedule = ref<any>({
  enabled: false, cron: '0 3 * * *', items: [], uploadRemote: false, keep: 10, lastRun: null, nextRun: '',
})
const schedSaving = ref(false)
const cronPresets = computed(() => [
  { value: '0 3 * * *', label: t('settings.backup.schedule.presets.daily') },
  { value: '0 */6 * * *', label: t('settings.backup.schedule.presets.every6h') },
  { value: '0 4 * * 0', label: t('settings.backup.schedule.presets.weekly') },
  { value: 'custom', label: t('settings.backup.schedule.presets.custom') },
])
const cronPreset = ref('0 3 * * *')
const scheduleItemOptions = computed(() => backupItemMetas.value.map((i: any) => ({ value: i.key, label: i.label })))
const remoteReady = computed(() => {
  const k = remote.value.kind
  if (!k || k === 'local') return false
  if (k === 'googledrive' || k === 'onedrive') return !!remote.value.authorized
  return true // WebDAV 凭据在配置里即视为可用
})
const onCronPresetChange = () => {
  if (cronPreset.value !== 'custom') schedule.value.cron = cronPreset.value
}
const syncCronPreset = () => {
  const hit = cronPresets.value.find((p: any) => p.value === schedule.value.cron)
  cronPreset.value = hit ? hit.value : 'custom'
}
// ---- 备份包加密 ----
type CryptView = { enabled: boolean; passwordSet: boolean }
const cryptState = ref<'loading' | 'ready' | 'unavailable' | 'repair'>('loading')
const crypt = ref({ enabled: false, password: '', passwordSet: false })
const cryptSaving = ref(false)
const canSaveCrypt = computed(() => !cryptSaving.value && (
  cryptState.value === 'ready' || (cryptState.value === 'repair' && !!crypt.value.password.trim())
))
let cryptLoadId = 0
const loadCrypt = async () => {
  if (cryptSaving.value) return
  const id = ++cryptLoadId
  cryptState.value = 'loading'
  try {
    const data = await getQuiet<CryptView>('/api/backup/crypt')
    if (id !== cryptLoadId) return
    if (typeof data?.enabled !== 'boolean' || typeof data.passwordSet !== 'boolean' || (data.enabled && !data.passwordSet)) {
      cryptState.value = 'unavailable'
      return
    }
    crypt.value = { enabled: data.enabled, passwordSet: data.passwordSet, password: '' }
    cryptState.value = 'ready'
  } catch (err) {
    if (id !== cryptLoadId) return
    // 网络故障或数据库离线时只允许重试，不能把未知状态当作关闭，也不应提示重设密码。
    if (isAxiosError(err) && err.response?.data?.code === 'backup.crypt_invalid') {
      crypt.value = { enabled: true, passwordSet: false, password: '' }
      cryptState.value = 'repair'
    } else {
      cryptState.value = 'unavailable'
    }
  }
}
const saveCrypt = async () => {
  if (!canSaveCrypt.value) return
  cryptSaving.value = true
  try {
    const { enabled, passwordSet } = crypt.value
    const password = enabled ? crypt.value.password : ''
    const r = await put<BackupResult>('/api/backup/crypt', { enabled, password })
    if (r.ok) {
      crypt.value = { enabled, passwordSet: passwordSet || !!password, password: '' }
      cryptState.value = 'ready'
      message.success(t('settings.backup.crypt.savedToast'))
    } else {
      message.error(r.error || t('errors.saveFailed'))
    }
  } catch (err) {
    // 保存结果不确定时先重新读取；输入校验失败则保留当前表单供修正。
    if (!isAxiosError(err) || err.response?.status !== 400) {
      crypt.value.password = ''
      cryptState.value = 'unavailable'
    }
  } finally { cryptSaving.value = false }
}

const saveSchedule = async () => {
  if (!String(schedule.value.cron || '').trim()) {
    message.warning(t('settings.backup.schedule.cronRequired'))
    return
  }
  const keep = Number(schedule.value.keep)
  schedule.value.keep = Number.isFinite(keep) ? Math.min(999, Math.max(0, Math.trunc(keep))) : 0
  if (schedule.value.keep === 0 && !schedule.value.uploadRemote) {
    message.warning(t('settings.backup.schedule.keepZeroWarning'))
    return
  }
  schedSaving.value = true
  try {
    const r = await put<BackupResult & { schedule?: Record<string, unknown> }>('/api/backup/schedule', schedule.value)
    if (r.ok) {
      schedule.value = { ...schedule.value, ...r.schedule }
      syncCronPreset()
      message.success(t('settings.backup.schedule.savedToast'))
    } else {
      message.error(r.error || t('errors.saveFailed'))
    }
  } finally { schedSaving.value = false }
}

const removeBackup = async (record: any) => {
  await del(`/api/backup/${encodeURIComponent(record.name)}`)
  message.success(t('settings.backup.records.deletedToast'))
  await loadBackup()
}

const restoreBefore = (file: File) => {
  restoring.value = true
  const fd = new FormData()
  fd.append('file', file)
  fd.append('items', backupItems.value.join(','))
  // 大备份包上传可能远超全局 30s：timeout 0 不限时，仅当真失败（网络/状态码）才报错。
  // 恢复本身是后台任务，上传完成后立即返回 jobId，进度在「备份任务」卡片展示。
  http.post('/api/backup/restore', fd, { headers: { 'Content-Type': 'multipart/form-data' }, timeout: 0 } as any)
    .then((resp: any) => {
      const r = resp.data
      if (r.ok) {
        message.info(t('settings.backup.restore.startedToast'))
        followJob()
      } else message.error(r.error || t('settings.backup.restore.failedToast'))
    })
    .catch(() => message.error(t('settings.backup.restore.uploadFailedToast')))
    .finally(() => { restoring.value = false })
  return false
}

const testRemote = async () => {
  const r = await post<BackupResult>('/api/backup/remote/test', remote.value)
  if (r.ok) message.success(t('settings.backup.remote.testSuccess'))
  else message.error(r.error || t('settings.backup.remote.testFailed'))
}

const saveRemote = async () => {
  if (remote.value.kind !== 'local') {
    const k = Number(remote.value.remoteKeep)
    if (!Number.isInteger(k) || k < 1) {
      message.warning(t('settings.backup.remote.keepMinWarning'))
      return false
    }
    remote.value.remoteKeep = Math.min(999, k)
  }
  const r = await put<BackupResult>('/api/backup/remote', remote.value)
  if (r.ok) { message.success(t('settings.backup.remote.savedToast')); await loadBackup() }
  return !!r.ok
}

// 切换通道后旧通道的授权不算数，等重新授权再显示已连接。
const onKindChange = () => {
  remote.value.authorized = false
  remote.value.account = ''
}

// ---- 云盘 OAuth ----
const copyRedirect = async () => {
  if (await copyText(oauthRedirect.value)) {
    message.success(t('settings.backup.remote.redirectCopied'))
  } else {
    message.warning(t('settings.backup.remote.copyFailed'))
  }
}

// 先落库客户端凭据（授权回调要用），再打开厂商授权页，轮询授权状态。
const startOAuth = async () => {
  if (!remote.value.clientId.trim()) {
    message.warning(t('settings.backup.remote.clientIdRequired'))
    return
  }
  if (!remote.value.clientSecret.trim() && !remote.value.clientSecretSet) {
    message.warning(t('settings.backup.remote.clientSecretRequired'))
    return
  }
  if (!(await saveRemote())) return
  const r = await post<{ url?: string; error?: string }>('/api/backup/oauth/start', {
    kind: remote.value.kind,
    return: '/settings?tab=backup',
    redirectUri: oauthRedirect.value,
  })
  // 以授权地址为准：后端成功时返回 { ok, url }，个别代理/旧版本可能不带 ok。
  if (!r?.url) {
    message.error(r?.error || t('settings.backup.remote.authStartFailed'))
    return
  }
  const win = window.open(r.url, '_blank')
  if (!win) {
    // 弹窗被拦截：直接当前页跳转，回调页会自动关回设置页
    location.href = r.url
    return
  }
  authorizing.value = true
  window.clearInterval(oauthTimer)
  let tries = 0
  oauthTimer = window.setInterval(async () => {
    tries += 1
    if (tries > 150) { // 约 5 分钟未完成则停止轮询
      window.clearInterval(oauthTimer)
      authorizing.value = false
      return
    }
    const cur = await getQuiet<{ authorized: boolean; kind: string; account: string }>('/api/backup/remote')
    if (cur?.authorized && cur?.kind === remote.value.kind) {
      window.clearInterval(oauthTimer)
      authorizing.value = false
      message.success(t('settings.backup.remote.authSuccess', { account: cur.account ? ' · ' + cur.account : '' }))
      await loadBackup()
    }
  }, 2000)
}

const clearOAuth = async () => {
  const r = await post<BackupResult>('/api/backup/oauth/clear', {})
  if (r.ok) {
    message.success(t('settings.backup.remote.disconnectedToast'))
    await loadBackup()
  }
}

const auditCols = computed(() => [
  { title: t('common.time'), dataIndex: 'time', key: 'time', width: 170 },
  { title: t('common.actions'), dataIndex: 'action', key: 'action', width: 200 },
  { title: t('common.details'), dataIndex: 'detail', key: 'detail' },
  { title: 'IP', dataIndex: 'ip', key: 'ip', width: 130 },
])

const loading = ref(false)
const checkSettings = ref({ enabled: true, concurrency: 5, intervalSec: 60 })
const checkSaving = ref(false)

const saveCheckSettings = async () => {
  checkSaving.value = true
  try {
    const r = await put<typeof checkSettings.value>('/api/sites/check-settings', checkSettings.value)
    checkSettings.value = r
    message.success(t('settings.sitecheck.saved'))
  } catch { /* 全局拦截器已提示 */ } finally {
    checkSaving.value = false
  }
}

const load = async () => {
  const tab = new URLSearchParams(location.search).get('tab')
  if (tab) {
    // 兼容旧深链：站点探测已并入常规页
    activeTab.value = tab === 'sitecheck' ? 'general' : tab
    if (tab === 'ai') aiSub.value = 'llm' // 深链直达运维Agent：落到默认子页（模型）
  }
  loading.value = true
  try {
    // 六个接口互不依赖：并发拉取，避免版本/审计/维护模板逐个等前面返回。
    // quiet 拉取：单项失败只在设置主体失败时提示，避免一次刷多条 toast。
    const [setR, verR, auditR, tplR, locR, tzR, checkR, logsR, pluginR] = await Promise.allSettled([
      getQuiet<any>('/api/settings'),
      getQuiet<any>('/api/update/current'),
      getQuiet<any[]>('/api/settings/audit'),
      getQuiet<any>('/api/sites/maintenance-template'),
      getQuiet<any>('/api/settings/locale'),
      getQuiet<any>('/api/settings/timezone'),
      getQuiet<any>('/api/sites/check-settings'),
      getQuiet<any>('/api/settings/logs'),
      getQuiet<any>('/api/settings/plugins'),
    ])
    if (setR.status === 'fulfilled') settings.value = setR.value || {}
    if (verR.status === 'fulfilled') version.value = verR.value?.version || ''
    if (auditR.status === 'fulfilled') audit.value = auditR.value || []
    if (tplR.status === 'fulfilled' && tplR.value) maintTemplate.value = tplR.value.content
    if (locR.status === 'fulfilled') applyLocaleState(locR.value)
    if (tzR.status === 'fulfilled') applyTimezoneState(tzR.value)
    if (checkR.status === 'fulfilled' && checkR.value) checkSettings.value = checkR.value
    if (logsR.status === 'fulfilled' && Number(logsR.value?.days) > 0) logRetentionDays.value = Number(logsR.value.days)
    if (pluginR.status === 'fulfilled' && typeof pluginR.value?.autoUpdate === 'boolean') pluginAutoUpdate.value = pluginR.value.autoUpdate
    if (setR.status === 'rejected') message.error(t('settings.loadFailed'))
    if (!pageVisible.value) { needsSettingsLoad = true; return }
    void loadBackup()
    void fetchJob(true)
    void loadEntry()
    void loadUpdateState()
  } finally { loading.value = false }
}

const checkUpdate = async () => {
  checking.value = true
  changelogLoading.value = false
  changelogFailed.value = false
  try {
    // 检查只拉版本清单（快速返回）；逐版本日志随后异步拉取，不再让「有无更新」等日志。
    const res = await post<any>('/api/update/check', undefined, { timeout: 25000 })
    info.value = { ...res, changelog: [], changelogError: '' }
    openVersions.value = []
    if (res?.updateAvailable) await loadChangelog()
  } catch { /* ignore */ } finally {
    checking.value = false
  }
}
const loadChangelog = async () => {
  changelogLoading.value = true
  try {
    const r = await post<any>('/api/update/changelog', undefined, { timeout: 45000, silent: true })
    if (info.value) {
      info.value = {
        ...info.value,
        changelog: Array.isArray(r?.changelog) ? r.changelog : [],
        changelogError: r?.changelogError || '',
      }
      // 默认展开最新一版说明，其余版本由用户按需展开
      openVersions.value = changelog.value.length ? [changelog.value[0].version] : []
    }
  } catch {
    changelogFailed.value = true
  } finally {
    changelogLoading.value = false
  }
}
const applyUpdate = async () => {
  applying.value = true
  try {
    const r = await post<any>('/api/update/apply', {}, { timeout: 20000 })
    if (!r.ok) { message.error(r.error || t('settings.update.applyFailed')); return }
    message.success(r.message || t('settings.update.appliedToast'))
    updateState.value = { ...(updateState.value || {}), state: 'running' }
    await waitRestart()
  } catch (e: any) {
    // 无响应 = 请求发出后面板已开始重启，继续等状态；有响应则是明确拒绝（如重复点击）。
    if (!e?.response) await waitRestart()
  } finally { applying.value = false }
}
// 公开只读更新状态：更新必然重启进程，而会话是内存态重启必失效；
// 旧版轮询需登录的 /api/update/current 在重启后恒为 401，页面只能一直"更新中"到超时。
// 阶段文案由后端按面板语言生成，这里只负责取回状态。
const fetchUpdateStatus = async (): Promise<any | null> => {
  try {
    const resp = await fetch('/api/update/status', {
      credentials: 'same-origin', cache: 'no-store',
      headers: { 'X-ZJPanel-Locale': currentLocale() },
    })
    if (!resp.ok) return null
    return await resp.json()
  } catch { return null }
}
const loadUpdateState = async () => {
  const st = await fetchUpdateStatus()
  if (st) updateState.value = st
}
const ackUpdateState = async () => {
  updateState.value = null
  try { await post('/api/update/ack', {}, { silent: true }) } catch { /* ignore */ }
}
// 等待面板重启完成：以状态接口的 state/version 为准（失败立即中止，不再空等到超时）。
const waitRestart = async () => {
  const oldVersion = info.value?.current || version.value || ''
  restarting.value = true
  restartPhase.value = ''
  restartElapsed.value = 0
  restartTick = window.setInterval(() => { restartElapsed.value++ }, 1000)
  // 容器更新要先拉镜像再重建，慢网可能十几分钟；给足 30 分钟，期间有真实阶段可看。
  const deadline = Date.now() + 30 * 60 * 1000
  try {
    while (Date.now() < deadline) {
      await new Promise(r => setTimeout(r, 2000))
      const st = await fetchUpdateStatus()
      if (!st) continue // 重建/重启中，连接还未恢复
      updateState.value = st
      if (st.phase) restartPhase.value = st.phase
      if (st.state === 'failed') {
        message.error(t('settings.update.failedAlert', { error: st.error || '—' }))
        return
      }
      const v = st.version
      const changed = !!oldVersion && !!v && v !== oldVersion
      if (st.state === 'done' || changed) {
        message.success(t('settings.update.updatedToast', { version: fmtVer(v || info.value?.latest || '') }))
        setTimeout(() => location.reload(), 1200)
        return
      }
    }
    message.warning(t('settings.update.timeoutToast'))
  } finally {
    if (restartTick !== undefined) {
      window.clearInterval(restartTick)
      restartTick = undefined
    }
    restarting.value = false
  }
}
const saveMaint = async () => {
  await put('/api/sites/maintenance-template', { content: maintTemplate.value })
  message.success(t('settings.maintenance.savedToast'))
}
const changePw = async () => {
  if (newP.value.length < 8) { message.warning(t('settings.password.tooShort')); return }
  if (newP.value !== newP2.value) { message.warning(t('settings.password.mismatch')); return }
  await post('/api/auth/change-password', { old: oldP.value, new: newP.value })
  message.success(t('settings.password.changedToast'))
  oldP.value = newP.value = newP2.value = ''
}
const changeUn = async () => {
  await post('/api/auth/change-username', { username: newU.value, password: unPw.value })
  message.success(t('settings.password.usernameChangedToast'))
  newU.value = unPw.value = ''
  await auth.refresh()
}

// 重新进入页面加载一次全部资料。仅切换浏览器标签时不覆盖正在编辑的表单。
let needsSettingsLoad = true
watch(pageVisible, visible => {
  if (!visible) return
  if (needsSettingsLoad) {
    needsSettingsLoad = false
    if (!loading.value) void load()
  } else if (backupRunning() || pendingJobSync) {
    void fetchJob(!backupRunning())
  }
}, { immediate: true })
onDeactivated(() => {
  needsSettingsLoad = true
  window.clearInterval(oauthTimer)
})
onUnmounted(() => window.clearInterval(oauthTimer))
</script>

<style scoped>
.dim { color: var(--color-slate); font-size: 12px; }
.log-unit { margin-left: 6px; color: var(--color-slate); }
/* 长期记忆页：把 卡片 → tabs → 面板 整条高度链拉满内容区，列表占满剩余空白、自身滚动。
   根节点选择器带 .content 是为了压过布局层 `.content > *` 的 flex: 1 0 auto
   （basis auto 会按内容撑高，长记忆列表会把整页顶出滚动条而不是在列表内滚动）。
   全链用 flex 传递高度，不用 height:100%（父级是 flex 项时百分比高度会退化成 auto）。 */
.content > div.fill-page { flex: 1 1 0; min-height: 0; overflow: hidden; display: flex; flex-direction: column; }
.fill-page :deep(.ant-spin-container) { flex: 1 1 0; min-height: 0; display: flex; flex-direction: column; }
.fill-page .settings-card { flex: 1 1 0; min-height: 0; display: flex; flex-direction: column; }
.fill-page .settings-card :deep(.ant-card-body) { flex: 1 1 0; min-height: 0; display: flex; flex-direction: column; }
.fill-page :deep(.ant-tabs) { flex: 1 1 0; min-height: 0; display: flex; flex-direction: column; }
.fill-page :deep(.ant-tabs-nav) { flex: none; }
.fill-page :deep(.ant-tabs-content-holder) { flex: 1 1 0; min-height: 0; display: flex; flex-direction: column; overflow: hidden; }
.fill-page :deep(.ant-tabs-content) { flex: 1 1 0; min-height: 0; display: flex; }
.fill-page :deep(.ant-tabs-tabpane) { flex: 1 1 auto; width: 100%; min-height: 0; display: flex; flex-direction: column; }
/* 安全入口：输入框和保存按钮固定同一行，窄屏时输入框吃掉剩余宽度 */
.entry-row { display: flex; align-items: center; gap: 8px; max-width: 100%; }
/* 「Agent运维」下拉 tab：选中子页以 tag 形式跟在名称后 */
.ai-tab-label { display: inline-flex; align-items: center; gap: 3px; }
.ai-tab-tag { margin: 0; font-size: 11px; line-height: 18px; }
.ai-tab-caret { font-size: 10px; color: var(--color-slate); }
.backup-card { margin-bottom: 16px; }
.scope-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.scope-save-state { font-size: 12px; min-height: 18px; }
.scope-empty-warning { margin-top: 8px; font-size: 12px; color: #ef4444; }
.item-group { margin-top: 12px; }
.item-row { padding: 6px 0; }
.item-label { font-size: 13px; }
.item-desc { font-size: 12px; color: var(--color-slate); }
/* 备份任务实时日志：与 AppsPage 的 compose 输出窗同款 */
.runlog { max-height: 260px; overflow: auto; background: var(--surface-card); color: var(--color-ink); padding: 10px 12px; font-size: 12px; line-height: 1.6; white-space: pre-wrap; word-break: break-all; border: 1px solid var(--border-card); border-radius: 8px; font-family: ui-monospace, Consolas, monospace; margin: 0; }
/* 更新日志：版本折叠列表；正文长时限高内滚，避免把设置页撑得过长 */
.changelog-card { margin-bottom: 4px; }
.changelog-hint { margin-left: 8px; font-size: 12px; font-weight: 400; }
.changelog-card :deep(.ant-collapse-content-box) { max-height: 460px; overflow: auto; }
.cl-ver { font-weight: 600; }
.cl-name { margin-left: 8px; color: var(--color-slate); font-size: 12px; }
.cl-date { margin-left: 8px; font-size: 12px; }
.cl-link { display: inline-block; margin-top: 8px; font-size: 12px; }

@media (max-width: 767px) {
  /* 备份区：卡片间距收紧，日志高度降低，操作按钮更容易点到 */
  .backup-card { margin-bottom: 12px; }
  .item-row { padding: 8px 0; }
  .runlog { max-height: 220px; }
  .dim code { word-break: break-all; }
  /* 安全入口：不再把保存按钮挤到下一行，输入框占满按钮之外的剩余宽度 */
  .entry-row { width: 100%; flex-wrap: nowrap; }
  .entry-row :deep(.ant-input) { width: 100% !important; min-width: 0; }
  .entry-row :deep(.ant-btn) { flex: 0 0 auto; }
  .entry-form :deep(.ant-form-item) { margin-inline-end: 0; }
}
</style>