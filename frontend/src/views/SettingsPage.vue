<template>
  <!-- fill-page：长期记忆页需要列表占满剩余高度，只有这一页才把整条高度链拉满。
       a-spin 的 inheritAttrs=false，普通 class 会被丢弃，必须用 wrapper-class-name。
       企业级设置页：顶部标题 + 左侧分组导航 + 右侧统一「设置分组卡片」。 -->
  <a-spin :spinning="loading" :wrapper-class-name="isMemoryPage ? 'fill-page' : ''">
    <div class="settings-page">
      <header class="settings-hero">
        <h1>{{ t('settings.page.title') }}</h1>
        <p>{{ t('settings.page.desc') }}</p>
      </header>

      <div class="settings-shell">
        <nav class="settings-nav" :aria-label="t('settings.page.title')">
          <div v-for="g in navGroups" :key="g.key" class="nav-group">
            <div class="nav-group-title">{{ g.label }}</div>
            <button
              v-for="it in g.items"
              :key="it.key"
              type="button"
              class="nav-item"
              :class="{ active: isNavActive(it.key) }"
              :aria-current="isNavActive(it.key) ? 'page' : undefined"
              @click="selectNav(it.key)"
            >{{ it.label }}</button>
          </div>
        </nav>

        <main class="settings-main">
          <!-- ==================== 常规 ==================== -->
          <div v-if="activeTab === 'general'" class="page-pane">
            <div class="page-head">
              <h2>{{ t('settings.tabs.general') }}</h2>
              <p>{{ t('settings.page.generalDesc') }}</p>
            </div>

            <section class="sec">
              <div class="sec-head"><h3>{{ t('settings.general.preferences') }}</h3></div>
              <div class="sec-body">
                <div class="row">
                  <div class="row-main">
                    <div class="row-title">{{ t('settings.locale.title') }}</div>
                    <p class="row-desc">{{ t('settings.locale.hint') }}</p>
                  </div>
                  <div class="row-ctl">
                    <a-select
                      v-model:value="localeSel"
                      :options="localeOptions"
                      :loading="localeSaving"
                      class="ctl-select"
                      @change="onLocaleChange"
                    />
                  </div>
                </div>
                <div class="row">
                  <div class="row-main">
                    <div class="row-title">{{ t('settings.timezone.title') }}</div>
                    <p class="row-desc">{{ t('settings.timezone.hint') }}</p>
                  </div>
                  <div class="row-ctl">
                    <a-select
                      v-model:value="timezoneSel"
                      :options="tzOptions"
                      :loading="timezoneSaving"
                      show-search
                      :filter-option="filterTimezone"
                      class="ctl-select ctl-select-wide"
                      @change="onTimezoneChange"
                    />
                  </div>
                </div>
              </div>
            </section>

            <section class="sec">
              <div class="sec-head"><h3>{{ t('settings.entry.title') }}</h3></div>
              <div class="sec-body">
                <a-alert type="warning" show-icon :message="t('settings.entry.alert')" />
                <div class="row">
                  <div class="row-main">
                    <div class="row-title">{{ t('settings.entry.label') }}</div>
                    <p class="row-desc">
                      {{ t('settings.entry.currentStatus', { status: entryEnabled ? t('settings.entry.currentEnabled', { url: origin + entryPath }) : t('settings.entry.currentDisabled') }) }}
                    </p>
                  </div>
                  <div class="row-ctl entry-row">
                    <a-input v-model:value="entryInput" :placeholder="t('settings.entry.placeholder')" />
                    <a-button type="primary" :loading="entrySaving" @click="saveEntry">{{ t('settings.entry.save') }}</a-button>
                  </div>
                </div>
              </div>
            </section>

            <section class="sec">
              <div class="sec-head"><h3>{{ t('settings.general.systemInfo') }}</h3></div>
              <div class="sec-body">
                <div class="info-grid">
                  <div class="info-item"><span class="info-k">{{ t('settings.general.version') }}</span><span class="info-v">{{ fmtVer(version) || '-' }}</span></div>
                  <div class="info-item"><span class="info-k">{{ t('settings.general.port') }}</span><span class="info-v">{{ settings.port }}</span></div>
                  <div class="info-item"><span class="info-k">{{ t('settings.general.dataDir') }}</span><span class="info-v">{{ settings.dataDir }}</span></div>
                  <div class="info-item"><span class="info-k">{{ t('settings.general.nginxConfDir') }}</span><span class="info-v">{{ settings.nginxPrefix }}</span></div>
                  <div class="info-item"><span class="info-k">{{ t('settings.general.nginxLogsDir') }}</span><span class="info-v">{{ settings.nginxLogsDir }}</span></div>
                  <div class="info-item"><span class="info-k">{{ t('settings.general.nginxHtmlDir') }}</span><span class="info-v">{{ settings.nginxHtmlDir }}</span></div>
                  <div class="info-item"><span class="info-k">{{ t('settings.general.composeRoot') }}</span><span class="info-v">{{ settings.composeRoot }}</span></div>
                  <div class="info-item"><span class="info-k">{{ t('settings.general.acmePort') }}</span><span class="info-v">{{ settings.challengePort }}</span></div>
                  <div class="info-item span-2"><span class="info-k">{{ t('settings.general.updateUrl') }}</span><span class="info-v">{{ settings.updateUrl }}</span></div>
                </div>
              </div>
            </section>
          </div>

          <!-- ==================== 站点探测 ==================== -->
          <div v-else-if="activeTab === 'sitecheck'" class="page-pane">
            <div class="page-head">
              <h2>{{ t('settings.tabs.sitecheck') }}</h2>
              <p>{{ t('settings.sitecheck.hint') }}</p>
            </div>
            <section class="sec">
              <div class="sec-body">
                <div class="row">
                  <div class="row-main">
                    <div class="row-title">{{ t('settings.sitecheck.enabled') }}</div>
                  </div>
                  <div class="row-ctl">
                    <a-switch v-model:checked="checkSettings.enabled" />
                  </div>
                </div>
                <div class="row">
                  <div class="row-main">
                    <div class="row-title">{{ t('settings.sitecheck.concurrency') }}</div>
                  </div>
                  <div class="row-ctl">
                    <a-input-number v-model:value="checkSettings.concurrency" :min="1" :max="20" class="ctl-number" />
                  </div>
                </div>
                <div class="row">
                  <div class="row-main">
                    <div class="row-title">{{ t('settings.sitecheck.interval') }}</div>
                  </div>
                  <div class="row-ctl">
                    <a-input-number v-model:value="checkSettings.intervalSec" :min="30" :max="3600" class="ctl-number" />
                  </div>
                </div>
              </div>
              <div class="sec-foot">
                <a-button type="primary" :loading="checkSaving" @click="saveCheckSettings">{{ t('common.save') }}</a-button>
              </div>
            </section>
          </div>

          <!-- ==================== 检查更新 ==================== -->
          <div v-else-if="activeTab === 'update'" class="page-pane">
            <div class="page-head">
              <h2>{{ t('settings.tabs.update') }}</h2>
              <p>{{ t('settings.page.updateDesc') }}</p>
            </div>

            <section class="sec">
              <div class="sec-body">
                <div class="row">
                  <div class="row-main">
                    <div class="row-title">{{ t('settings.update.currentVersion') }} · {{ fmtVer(version) || '-' }}</div>
                    <p class="row-desc">{{ t('settings.update.currentVersionHint') }}</p>
                  </div>
                  <div class="row-ctl">
                    <a-button type="primary" :loading="checking" @click="checkUpdate">{{ t('settings.update.check') }}</a-button>
                    <a-button v-if="info?.updateAvailable && !isDevBuild" type="primary" danger :loading="applying" @click="applyUpdate">
                      {{ info?.mode === 'container' ? t('settings.update.applyContainer') : t('settings.update.applyBinary') }}
                    </a-button>
                  </div>
                </div>
                <div v-if="restarting || updateState?.state === 'failed' || updateState?.state === 'done' || info || isDevBuild" class="alert-stack">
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
                </div>
              </div>
            </section>

            <section v-if="info?.updateAvailable" class="sec">
              <div v-if="info?.updateAvailable && changelogLoading" class="sec-body changelog-loading">
                <a-spin size="small" />
                <span class="dim">{{ t('settings.update.changelogLoading') }}</span>
              </div>
              <template v-else-if="info?.updateAvailable && changelog.length">
                <div class="sec-head sec-head-row">
                  <div>
                    <h3>{{ t('settings.update.changelog') }}</h3>
                    <p>{{ t('settings.update.changelogHint', { from: fmtVer(info.current), to: fmtVer(info.latest), n: changelog.length }) }}</p>
                  </div>
                  <a v-if="info.releaseUrl" :href="info.releaseUrl" target="_blank" rel="noopener noreferrer" class="sec-link">{{ t('settings.update.latestRelease') }}</a>
                </div>
                <div class="sec-body">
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
                </div>
              </template>
              <div v-else-if="info?.updateAvailable && !changelogLoading" class="sec-body">
                <a-alert type="info" show-icon
                  :message="changelogFailed
                    ? t('settings.update.changelogUnavailable')
                    : info.changelogError ? t('settings.update.changelogErrorPartial', { error: info.changelogError }) : t('settings.update.noNotes')" />
              </div>
              <div v-if="info?.updateAvailable && changelog.length && info?.changelogError" class="sec-body sec-body-gap">
                <a-alert type="warning" show-icon
                  :message="t('settings.update.changelogErrorMore', { error: info.changelogError })" />
              </div>
            </section>

            <section class="sec">
              <div class="sec-body">
                <div class="alert-stack">
                  <a-alert type="info" show-icon
                    :message="info?.mode === 'container'
                      ? t('settings.update.modeContainer')
                      : t('settings.update.modeBinary')" />
                  <a-alert v-if="settings.updateUrl?.includes('github.com')" type="warning" show-icon
                    :message="t('settings.update.ghMirror')" />
                </div>
              </div>
            </section>
          </div>

          <!-- ==================== 全局维护页模板 ==================== -->
          <div v-else-if="activeTab === 'maintenance'" class="page-pane">
            <div class="page-head">
              <h2>{{ t('settings.tabs.maintenance') }}</h2>
              <p>{{ t('settings.page.maintenanceDesc') }}</p>
            </div>
            <section class="sec">
              <div class="sec-body">
                <div class="editor-wrap">
                  <AceEditor v-model="maintTemplate" mode="html" />
                </div>
                <div class="sec-foot-inline">
                  <span class="dim">{{ varHint }}</span>
                  <a-button type="primary" @click="saveMaint">{{ t('settings.maintenance.save') }}</a-button>
                </div>
              </div>
            </section>
          </div>

          <!-- ==================== 账号安全 ==================== -->
          <div v-else-if="activeTab === 'password'" class="page-pane">
            <div class="page-head">
              <h2>{{ t('settings.tabs.password') }}</h2>
              <p>{{ t('settings.page.passwordDesc') }}</p>
            </div>
            <div class="grid-2">
              <section class="sec">
                <div class="sec-head">
                  <h3>{{ t('settings.password.usernameSection') }}</h3>
                  <p>{{ t('settings.password.usernameSectionDesc') }}</p>
                </div>
                <div class="sec-body">
                  <a-form layout="vertical" class="stack-form">
                    <a-form-item :label="t('settings.password.currentUsername')"><a-input :value="authName" disabled /></a-form-item>
                    <a-form-item :label="t('settings.password.newUsername')"><a-input v-model:value="newU" /></a-form-item>
                    <a-form-item :label="t('settings.password.currentPassword')"><a-input-password v-model:value="unPw" /></a-form-item>
                    <a-button type="primary" @click="changeUn">{{ t('settings.password.changeUsername') }}</a-button>
                  </a-form>
                </div>
              </section>
              <section class="sec">
                <div class="sec-head">
                  <h3>{{ t('settings.password.passwordSection') }}</h3>
                  <p>{{ t('settings.password.passwordSectionDesc') }}</p>
                </div>
                <div class="sec-body">
                  <a-form layout="vertical" class="stack-form">
                    <a-form-item :label="t('settings.password.oldPassword')"><a-input-password v-model:value="oldP" /></a-form-item>
                    <a-form-item :label="t('settings.password.newPassword')"><a-input-password v-model:value="newP" /></a-form-item>
                    <a-form-item :label="t('settings.password.confirmPassword')"><a-input-password v-model:value="newP2" @pressEnter="changePw" /></a-form-item>
                    <a-button type="primary" @click="changePw">{{ t('settings.password.change') }}</a-button>
                  </a-form>
                </div>
              </section>
            </div>
          </div>

          <!-- ==================== 审计日志 ==================== -->
          <div v-else-if="activeTab === 'audit'" class="page-pane">
            <div class="page-head">
              <h2>{{ t('settings.tabs.audit') }}</h2>
              <p>{{ t('settings.page.auditDesc') }}</p>
            </div>
            <section class="sec">
              <div class="sec-body sec-body-table">
                <a-table :data-source="audit" :columns="auditCols" size="small" row-key="id" :pagination="{ pageSize: 15 }" :scroll="{ x: 760 }">
                  <template #bodyCell="{ column, record }">
                    <template v-if="column.key === 'time'">{{ fmtTime(record.time) }}</template>
                    <template v-else-if="column.key === 'action'">
                      <span :title="record.action">{{ record.actionLabel || record.action }}</span>
                    </template>
                  </template>
                </a-table>
              </div>
            </section>
          </div>

          <!-- ==================== 运维智能体 ==================== -->
          <div v-else-if="activeTab === 'ai'" class="page-pane page-ai">
            <SettingsAiTab :page="aiSub || 'llm'" />
          </div>

          <!-- ==================== 备份与恢复 ==================== -->
          <div v-else-if="activeTab === 'backup'" class="page-pane">
            <div class="page-head">
              <h2>{{ t('settings.tabs.backup') }}</h2>
              <p>{{ t('settings.page.backupDesc') }}</p>
            </div>
            <a-spin :spinning="backupBusy">
              <!-- 用 CSS Grid 排两列：antd a-row 的负外边距会顶出 .content 的横向滚动条 -->
              <div class="backup-grid">
                <!-- 左：定时备份 + 加密 + 备份范围 + 远程存储 -->
                <div class="backup-col">
                  <section class="sec backup-card">
                    <div class="sec-head"><h3>{{ t('settings.backup.schedule.title') }}</h3></div>
                    <div class="sec-body">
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
                    </div>
                  </section>

                  <section class="sec backup-card">
                    <div class="sec-head"><h3>{{ t('settings.backup.crypt.title') }}</h3></div>
                    <div class="sec-body">
                      <a-form layout="vertical">
                        <a-form-item>
                          <a-space>
                            <a-switch v-model:checked="crypt.enabled" />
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
                        <a-button :loading="cryptSaving" @click="saveCrypt">{{ t('settings.backup.crypt.save') }}</a-button>
                      </a-form>
                    </div>
                  </section>

                  <section class="sec backup-card">
                    <div class="sec-head"><h3>{{ t('settings.backup.scope.title') }}</h3></div>
                    <div class="sec-body">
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
                        <a-button type="primary" :loading="creating" :disabled="backupItems.length === 0" @click="createBackup">{{ t('settings.backup.scope.create') }}</a-button>
                        <a-upload :show-upload-list="false" :before-upload="restoreBefore">
                          <a-button :loading="restoring">{{ t('settings.backup.scope.restore') }}</a-button>
                        </a-upload>
                      </a-space>
                      <div v-if="backupItems.length === 0" class="scope-empty-warning">{{ t('settings.backup.scope.emptyWarning') }}</div>
                      <div class="dim" style="margin-top: 8px">{{ t('settings.backup.scope.hint') }}</div>
                    </div>
                  </section>

                  <section class="sec backup-card">
                    <div class="sec-head"><h3>{{ t('settings.backup.remote.title') }}</h3></div>
                    <div class="sec-body">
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
                    </div>
                  </section>
                </div>

                <!-- 右：任务进度 + 备份记录 -->
                <div class="backup-col">
                  <section class="sec backup-card">
                    <div class="sec-head"><h3>{{ t('settings.backup.job.title') }}</h3></div>
                    <div class="sec-body">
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
                    </div>
                  </section>

                  <section class="sec">
                    <div class="sec-head"><h3>{{ t('settings.backup.records.title') }}</h3></div>
                    <div class="sec-body sec-body-table">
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
                    </div>
                  </section>
                </div>
              </div>
            </a-spin>
          </div>
        </main>
      </div>
    </div>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, nextTick, onActivated, onDeactivated, onUnmounted, ref } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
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

const authName = computed(() => auth.username)
// 设置页当前页签：从授权回调返回时带 ?tab=backup，直接落到备份页。
const activeTab = ref('general')

// ---- 运维智能体子页：左侧导航直接列出二级项（模型 / 事件与防御 / …）----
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
// 长期记忆页要撑满内容区（列表占满剩余高度）：只有这一页给整条高度链加 fill-page
const isMemoryPage = computed(() => activeTab.value === 'ai' && aiSub.value === 'memory')

// ---- 左侧设置导航：按用途分组，运维智能体的子页作为该组的二级项 ----
const navGroups = computed(() => [
  {
    key: 'basic',
    label: t('settings.nav.basic'),
    items: [
      { key: 'general', label: t('settings.tabs.general') },
      { key: 'sitecheck', label: t('settings.tabs.sitecheck') },
    ],
  },
  {
    key: 'maintain',
    label: t('settings.nav.maintain'),
    items: [
      { key: 'update', label: t('settings.tabs.update') },
      { key: 'maintenance', label: t('settings.tabs.maintenance') },
    ],
  },
  {
    key: 'security',
    label: t('settings.nav.security'),
    items: [
      { key: 'password', label: t('settings.tabs.password') },
      { key: 'audit', label: t('settings.tabs.audit') },
    ],
  },
  {
    key: 'agent',
    label: t('settings.ai.tab'),
    items: aiPages.value.map(p => ({ key: `ai:${p.key}`, label: p.label })),
  },
  {
    key: 'data',
    label: t('settings.nav.data'),
    items: [{ key: 'backup', label: t('settings.tabs.backup') }],
  },
])
const selectNav = (key: string) => {
  if (key.startsWith('ai:')) {
    aiSub.value = key.slice(3)
    activeTab.value = 'ai'
  } else {
    activeTab.value = key
  }
}
const isNavActive = (key: string) =>
  key.startsWith('ai:')
    ? activeTab.value === 'ai' && (aiSub.value || 'llm') === key.slice(3)
    : activeTab.value === key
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
    setLocale(loc)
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
    const r = await put('/api/settings/entry', { entryPath: entryInput.value.trim() })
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
const backupList = ref<any[]>([])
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
  const [itemsR, listR, remoteR, schedR, cryptR, scopeR] = await Promise.allSettled([
    getQuiet('/api/backup/items'),
    getQuiet('/api/backup/list'),
    getQuiet('/api/backup/remote'),
    getQuiet('/api/backup/schedule'),
    getQuiet('/api/backup/crypt'),
    getQuiet('/api/backup/scope'),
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
  if (cryptR.status === 'fulfilled' && cryptR.value) {
    crypt.value = { ...crypt.value, ...cryptR.value, password: '' }
  }
  // 备份范围首次加载取服务端持久化值；未保存过后端回默认全选，空数组是用户显式取消全部。
  if (!scopeLoaded && !scopeTouched && scopeR.status === 'fulfilled' && Array.isArray(scopeR.value?.items)) {
    backupItems.value = scopeR.value.items
    scopeLoaded = true
  }
  await fetchJob()
  await loadJobHistory()
  if (job.value?.status === 'running') startJobWatch()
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
      const r = await put('/api/backup/scope', { items: snapshot })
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
const job = ref<any>(null)
const jobLines = ref<string[]>([])
const jobTotal = ref(0)
const jobHistory = ref<any[]>([])
const jobLogEl = ref<HTMLElement | null>(null)
const nowTick = ref(Date.now())
let jobWsOff: (() => void) | null = null
let jobTimer: number | undefined
let tickTimer: number | undefined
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

const mergeJob = (v: any) => {
  if (!v) return
  const wasRunning = job.value?.status === 'running' && job.value?.id === v.id
  if (!job.value || v.id !== job.value.id) jobLines.value = []
  job.value = v
  jobTotal.value = v.total || 0
  if (v.lines?.length) jobLines.value.push(...v.lines)
  if (jobLines.value.length > 2000) jobLines.value.splice(0, jobLines.value.length - 2000)
  nextTick(() => { const el = jobLogEl.value; if (el) el.scrollTop = el.scrollHeight })
  if (wasRunning && v.status && v.status !== 'running') {
    if (v.status === 'success') message.success(t('settings.backup.job.doneToast'))
    else message.error(t('settings.backup.job.failToast', { error: v.error || t('settings.backup.job.unknownError') }))
    loadBackup()
  }
}

const fetchJob = async () => {
  try {
    const r = await getQuiet('/api/backup/job', { since: jobTotal.value })
    if (r?.job) mergeJob(r.job)
  } catch { /* 忽略：轮询失败下次再试 */ }
}

const loadJobHistory = async () => {
  try {
    const r = await getQuiet('/api/backup/jobs')
    jobHistory.value = r?.jobs || []
  } catch { /* ignore */ }
}

const stopJobWatch = () => {
  if (jobWsOff) { jobWsOff(); jobWsOff = null }
  window.clearInterval(jobTimer)
  window.clearInterval(tickTimer)
  jobTimer = tickTimer = undefined
}

const startJobWatch = () => {
  if (jobWsOff) return
  jobWsOff = wsTopic('backup-job', (m: any) => {
    if (m.type === 'log') {
      // 按全局行号去重：跳号说明漏帧，定向补拉快照
      if (m.idx === jobTotal.value) {
        jobLines.value.push(m.line)
        jobTotal.value = m.idx + 1
        nextTick(() => { const el = jobLogEl.value; if (el) el.scrollTop = el.scrollHeight })
      } else fetchJob()
    } else if (m.type === 'done') {
      fetchJob().then(() => loadJobHistory())
    }
  })
  jobTimer = window.setInterval(async () => {
    if (job.value?.status !== 'running') { window.clearInterval(jobTimer); jobTimer = undefined; return }
    await fetchJob()
  }, 2000)
  tickTimer = window.setInterval(() => { nowTick.value = Date.now() }, 1000)
}

// 任务化触发统一收尾：立即拉一次任务并开始监听。
const followJob = async () => {
  await fetchJob()
  startJobWatch()
  await loadJobHistory()
}

const createBackup = async () => {
  if (backupItems.value.length === 0) {
    message.warning(t('settings.backup.scope.emptyWarning'))
    return
  }
  creating.value = true
  try {
    const r = await post('/api/backup/create', { items: backupItems.value })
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
  const r = await post(`/api/backup/${encodeURIComponent(record.name)}/upload-remote`)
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
const crypt = ref<any>({ enabled: false, password: '', passwordSet: false })
const cryptSaving = ref(false)
const saveCrypt = async () => {
  cryptSaving.value = true
  try {
    const r = await put('/api/backup/crypt', crypt.value)
    if (r.ok) {
      // 回拉脱敏视图，避免把明文密码留在前端状态里。
      const v = await getQuiet('/api/backup/crypt')
      crypt.value = { ...crypt.value, ...(v || {}), password: '' }
      message.success(t('settings.backup.crypt.savedToast'))
    } else {
      message.error(r.error || t('errors.saveFailed'))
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
    const r = await put('/api/backup/schedule', schedule.value)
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
  const r = await post('/api/backup/remote/test', remote.value)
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
  const r = await put('/api/backup/remote', remote.value)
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
  const r = await post('/api/backup/oauth/start', {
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
    const cur = await getQuiet('/api/backup/remote')
    if (cur?.authorized && cur?.kind === remote.value.kind) {
      window.clearInterval(oauthTimer)
      authorizing.value = false
      message.success(t('settings.backup.remote.authSuccess', { account: cur.account ? ' · ' + cur.account : '' }))
      await loadBackup()
    }
  }, 2000)
}

const clearOAuth = async () => {
  const r = await post('/api/backup/oauth/clear', {})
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
    const r = await put('/api/sites/check-settings', checkSettings.value)
    checkSettings.value = r
    message.success(t('settings.sitecheck.saved'))
  } catch { /* 全局拦截器已提示 */ } finally {
    checkSaving.value = false
  }
}

const load = async () => {
  const tab = new URLSearchParams(location.search).get('tab')
  if (tab) {
    activeTab.value = tab
    if (tab === 'ai') aiSub.value = 'llm' // 深链直达运维Agent：落到默认子页（模型）
  }
  loading.value = true
  try {
    // 六个接口互不依赖：并发拉取，避免版本/审计/维护模板逐个等前面返回。
    // quiet 拉取：单项失败只在设置主体失败时提示，避免一次刷多条 toast。
    const [setR, verR, auditR, tplR, locR, tzR, checkR] = await Promise.allSettled([
      getQuiet<any>('/api/settings'),
      getQuiet<any>('/api/update/current'),
      getQuiet<any[]>('/api/settings/audit'),
      getQuiet<any>('/api/sites/maintenance-template'),
      getQuiet<any>('/api/settings/locale'),
      getQuiet<any>('/api/settings/timezone'),
      getQuiet<any>('/api/sites/check-settings'),
    ])
    if (setR.status === 'fulfilled') settings.value = setR.value || {}
    if (verR.status === 'fulfilled') version.value = verR.value?.version || ''
    if (auditR.status === 'fulfilled') audit.value = auditR.value || []
    if (tplR.status === 'fulfilled' && tplR.value) maintTemplate.value = tplR.value.content
    if (locR.status === 'fulfilled') applyLocaleState(locR.value)
    if (tzR.status === 'fulfilled') applyTimezoneState(tzR.value)
    if (checkR.status === 'fulfilled' && checkR.value) checkSettings.value = checkR.value
    if (setR.status === 'rejected') message.error(t('settings.loadFailed'))
    loadBackup()
    loadEntry()
    loadUpdateState()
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

// 首次加载交给 onActivated（设置页在 keep-alive 白名单内），避免 mounted+activated 双请求
onActivated(load)
// 离开设置页停掉备份任务监听（回来 onActivated 会自动恢复），OAuth 轮询一并清理。
onDeactivated(() => {
  stopJobWatch()
  window.clearInterval(oauthTimer)
})
onUnmounted(() => {
  stopJobWatch()
  window.clearInterval(oauthTimer)
})
</script>

<style scoped>
.dim { color: var(--color-slate); font-size: 12px; }

/* ============ 页面骨架：顶部标题 + 左侧分组导航 + 右侧内容 ============ */
.settings-page {
  --sep: rgba(15, 23, 42, .07);
  width: 100%;
  max-width: 1280px;
  margin: 0 auto;
}
html[data-theme='dark'] .settings-page { --sep: rgba(255, 255, 255, .08); }
.settings-hero { margin: 0 2px 18px; }
.settings-hero h1 { margin: 0; font-size: 22px; font-weight: 600; line-height: 1.35; color: var(--color-ink); }
.settings-hero p { margin: 4px 0 0; font-size: 13px; line-height: 1.6; color: var(--color-slate); }

.settings-shell { display: flex; align-items: flex-start; gap: 24px; }
.settings-nav {
  flex: 0 0 208px; width: 208px;
  position: sticky; top: 0;
  display: flex; flex-direction: column; gap: 18px;
  max-height: calc(100vh - 64px - 48px);
  overflow-y: auto;
  padding: 2px 0 4px;
  scrollbar-width: thin;
}
.nav-group { display: flex; flex-direction: column; gap: 2px; }
.nav-group-title {
  padding: 0 10px 4px;
  font-size: 12px; line-height: 18px; color: var(--color-slate);
  letter-spacing: .02em;
}
.nav-item {
  display: block; width: 100%;
  padding: 7px 10px; border: 0; border-radius: 8px;
  background: transparent; color: var(--color-ink);
  font-family: inherit; font-size: 13.5px; line-height: 20px; text-align: left;
  cursor: pointer; transition: background var(--motion-fast), color var(--motion-fast);
}
.nav-item:hover { background: rgba(148, 163, 184, .16); }
html[data-theme='dark'] .nav-item:hover { background: rgba(255, 255, 255, .07); }
.nav-item.active { background: var(--bg-selected); color: var(--color-corporate-blue); font-weight: 500; }
.nav-item:focus-visible { outline: 2px solid var(--color-action-blue); outline-offset: 1px; }

.settings-main { flex: 1 1 auto; min-width: 0; display: flex; flex-direction: column; }
.page-pane { display: flex; flex-direction: column; gap: 16px; min-width: 0; }
.page-head h2 { margin: 0; font-size: 17px; font-weight: 600; line-height: 1.4; color: var(--color-ink); }
.page-head p { margin: 4px 0 0; font-size: 12.5px; line-height: 1.65; color: var(--color-slate); }

/* ============ 设置分组卡片与「标题 + 说明 / 控件」行 ============ */
.sec {
  background: var(--surface-card);
  border: 1px solid var(--border-card);
  border-radius: var(--radius-cards);
  box-shadow: var(--shadow-rest);
  min-width: 0;
}
.sec-head { padding: 16px 22px 0; }
.sec-head h3 { margin: 0; font-size: 14.5px; font-weight: 600; line-height: 1.5; color: var(--color-ink); }
.sec-head p { margin: 3px 0 0; font-size: 12.5px; line-height: 1.6; color: var(--color-slate); }
.sec-head-row { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; }
.sec-link { flex: none; font-size: 12.5px; line-height: 22px; }
.sec-body { padding: 14px 22px 18px; }
.sec-body-table { padding: 8px 10px 10px; }
.sec-body-gap { padding-top: 0; }
.sec-foot {
  display: flex; align-items: center; justify-content: flex-end; gap: 10px;
  padding: 12px 22px; border-top: 1px solid var(--sep);
}
.sec-foot-inline { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-top: 12px; flex-wrap: wrap; }
.sec-foot-inline .dim { flex: 1 1 auto; min-width: 200px; }

.row { display: flex; align-items: center; justify-content: space-between; gap: 32px; padding: 14px 0; }
.row + .row { border-top: 1px solid var(--sep); }
.sec-body > .row:first-child { padding-top: 2px; }
.sec-body > .row:last-child { padding-bottom: 2px; }
.row-main { flex: 1 1 auto; min-width: 0; }
.row-title { font-size: 13.5px; font-weight: 500; line-height: 22px; color: var(--color-ink); }
.row-desc { margin: 3px 0 0; font-size: 12.5px; line-height: 1.65; color: var(--color-slate); }
.row-ctl { flex: 0 0 auto; display: flex; align-items: center; gap: 8px; max-width: 100%; }
.ctl-select { width: 220px; }
.ctl-select-wide { width: 300px; }
.ctl-number { width: 160px; }

/* 卡片内不再有磁盘卡片的悬浮上移：设置页是静态表单，不是可点击入口 */
.settings-page :deep(.ant-card:hover) { transform: none; box-shadow: var(--shadow-rest); }

/* 访问安全入口：输入框 + 保存按钮同一行 */
.entry-row { width: 360px; max-width: 100%; }
.entry-row :deep(.ant-input) { flex: 1 1 auto; min-width: 0; }

/* 运行环境信息：2 列键值网格（1px 细线由 gap + 底色画出） */
.info-grid {
  display: grid; grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 1px; background: var(--sep);
  border: 1px solid var(--border-card); border-radius: 10px; overflow: hidden;
}
.info-item { display: flex; align-items: baseline; gap: 14px; padding: 10px 14px; background: var(--surface-card); min-width: 0; }
.info-item.span-2 { grid-column: 1 / -1; }
.info-k { flex: 0 0 104px; font-size: 12px; line-height: 20px; color: var(--color-slate); }
.info-v { flex: 1 1 auto; min-width: 0; font-size: 13px; line-height: 20px; color: var(--color-ink); word-break: break-all; }

/* 检查更新：提示条纵向堆叠 */
.alert-stack { display: flex; flex-direction: column; gap: 8px; }
.sec-body > .row + .alert-stack { margin-top: 14px; }
.changelog-loading { display: flex; align-items: center; gap: 10px; }
.cl-ver { font-weight: 600; }
.cl-name { margin-left: 8px; color: var(--color-slate); font-size: 12px; }
.cl-date { margin-left: 8px; font-size: 12px; }
.cl-link { display: inline-block; margin-top: 8px; font-size: 12px; }

/* 全局维护页模板：代码编辑器 */
.editor-wrap { height: 420px; border: 1px solid var(--border-card); border-radius: 8px; overflow: hidden; }

/* 账号安全：用户名与密码两张卡片并排 */
.grid-2 { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 16px; align-items: start; }
.stack-form :deep(.ant-form-item) { margin-bottom: 14px; }

/* 备份与恢复（原有布局细节） */
.backup-grid { display: grid; grid-template-columns: minmax(0, 10fr) minmax(0, 14fr); gap: 16px; align-items: start; }
.backup-col { min-width: 0; }
.backup-card { margin-bottom: 16px; }
.backup-card:last-child { margin-bottom: 0; }
.scope-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.scope-save-state { font-size: 12px; min-height: 18px; }
.scope-empty-warning { margin-top: 8px; font-size: 12px; color: #ef4444; }
/* antd 的 a-checkbox-group 默认是 inline-flex + nowrap，长描述会把整组撑成一行宽、
   在窄屏把页面顶出横向滚动条；这里改成纵向整宽列表，文字正常换行 */
.item-group { margin-top: 12px; display: flex; flex-direction: column; align-items: stretch; gap: 2px; white-space: normal; }
.item-group :deep(.ant-checkbox-wrapper) { display: flex; align-items: flex-start; margin-right: 0; white-space: normal; }
.item-group :deep(.ant-checkbox-wrapper > span:last-child) { flex: 1 1 auto; min-width: 0; }
.item-row { padding: 6px 0; }
.item-label { font-size: 13px; line-height: 20px; color: var(--color-ink); }
.item-desc { font-size: 12px; line-height: 18px; color: var(--color-slate); word-break: break-word; }
/* 备份任务实时日志：与 AppsPage 的 compose 输出窗同款 */
.runlog { max-height: 260px; overflow: auto; background: var(--surface-card); color: var(--color-ink); padding: 10px 12px; font-size: 12px; line-height: 1.6; white-space: pre-wrap; word-break: break-all; border: 1px solid var(--border-card); border-radius: 8px; font-family: ui-monospace, Consolas, monospace; margin: 0; }

/* 长期记忆页：把 页面 → 导航 → 内容 → 面板 整条高度链拉满内容区，列表占满剩余空白、自身滚动。
   根节点选择器带 .content 是为了压过布局层 `.content > *` 的 flex: 1 0 auto
   （basis auto 会按内容撑高，长记忆列表会把整页顶出滚动条而不是在列表内滚动）。
   全链用 flex 传递高度，不用 height:100%（父级是 flex 项时百分比高度会退化成 auto）。 */
.content > div.fill-page { flex: 1 1 0; min-height: 0; overflow: hidden; display: flex; flex-direction: column; }
.fill-page :deep(.ant-spin-container) { flex: 1 1 0; min-height: 0; display: flex; flex-direction: column; }
.fill-page .settings-page { flex: 1 1 0; min-height: 0; display: flex; flex-direction: column; }
.fill-page .settings-hero { flex: none; }
.fill-page .settings-shell { flex: 1 1 0; min-height: 0; display: flex; align-items: stretch; }
.fill-page .settings-nav { overflow-y: auto; }
.fill-page .settings-main { flex: 1 1 0; min-height: 0; }
.fill-page .page-ai { flex: 1 1 0; min-height: 0; display: flex; flex-direction: column; }
.fill-page .page-ai :deep(.ai-card-fill) { flex: 1 1 auto; min-height: 0; margin-bottom: 0; }

@media (max-width: 991px) {
  /* 窄屏：左侧导航变为顶部横向滑动的胶囊标签 */
  .settings-shell { flex-direction: column; align-items: stretch; gap: 14px; }
  .settings-nav {
    flex: none; width: 100%; max-height: none; position: static;
    flex-direction: row; align-items: center; gap: 6px;
    overflow-x: auto; overflow-y: hidden;
    padding: 2px 2px 6px;
    -webkit-overflow-scrolling: touch; scrollbar-width: none;
  }
  .settings-nav::-webkit-scrollbar { display: none; }
  .nav-group { flex-direction: row; align-items: center; gap: 6px; flex: 0 0 auto; }
  .nav-group-title { display: none; }
  .nav-item {
    width: auto; white-space: nowrap; padding: 5px 12px;
    border: 1px solid var(--border-card); background: var(--surface-card);
    border-radius: 999px; font-size: 13px;
  }
  .nav-item:hover, html[data-theme='dark'] .nav-item:hover { background: var(--surface-card); }
  .nav-item.active { border-color: var(--color-action-blue); background: var(--bg-selected); }
  .grid-2 { grid-template-columns: 1fr; }
  .info-grid { grid-template-columns: 1fr; }
  .info-item.span-2 { grid-column: auto; }
  /* 平板段（768–991）侧栏还在、内容区只剩 ~500px：表单行与备份两列都改为纵向堆叠 */
  .row { flex-direction: column; align-items: stretch; gap: 10px; }
  .row-ctl { justify-content: flex-start; }
  .row-ctl :deep(.ant-select), .row-ctl :deep(.ant-input-number) { width: 100%; }
  .entry-row { width: 100%; }
  .entry-row :deep(.ant-input) { width: 100%; min-width: 0; }
  .backup-grid { grid-template-columns: minmax(0, 1fr); gap: 12px; }
}

@media (max-width: 767px) {
  .settings-hero { margin-bottom: 12px; }
  .settings-hero h1 { font-size: 19px; }
  .page-head h2 { font-size: 16px; }
  .sec-head { padding: 14px 16px 0; }
  .sec-body { padding: 12px 16px 14px; }
  .sec-foot { padding: 10px 16px; }
  .row { gap: 8px; padding: 12px 0; }
  .info-item { padding: 9px 12px; gap: 10px; }
  .info-k { flex-basis: 92px; }
  .backup-card { margin-bottom: 12px; }
  .item-row { padding: 8px 0; }
  .runlog { max-height: 220px; }
  .dim code { word-break: break-all; }
  .editor-wrap { height: 360px; }
  .grid-2 { gap: 12px; }
}
</style>
