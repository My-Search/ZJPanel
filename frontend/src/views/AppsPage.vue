<template>
  <a-card size="small" class="apps-page">
    <a-tabs :active-key="tab" @change="changeTab">
      <!-- ============ Compose 应用（主视图） ============ -->
      <a-tab-pane key="compose" :tab="t('apps.tabs.compose')">
        <div class="toolbar">
          <a-button type="primary" @click="openImport"><PlusOutlined /> {{ t('apps.importWizard.title') }}</a-button>
          <a-button :loading="scanning" @click="scan()"><SyncOutlined /> {{ t('apps.rescan') }}</a-button>
          <a-tooltip :title="t('apps.allGood.tip')">
            <a-button :loading="allGoodBusy" @click="declareAllGood"><CheckCircleOutlined /> {{ t('apps.allGood.button') }}</a-button>
          </a-tooltip>
          <a-button v-if="hiddenList.length" type="link" size="small" @click="hiddenOpen = true">{{ t('apps.hidden.deletedCount', { n: hiddenList.length }) }}</a-button>
          <a-tooltip placement="topRight" :overlay-style="{ maxWidth: '560px' }">
            <template #title>
              <div class="toolbar-hint-tip">
                {{ t('apps.help.mountPrefix') }}<code>/opt:/opt</code>{{ t('apps.help.mountSuffix') }}<code>docker-compose.yml</code>{{ t('apps.help.or') }}<code>docker-compose.&lt;name&gt;.yml</code>{{ t('apps.help.mountTail') }}
                {{ t('apps.help.declPrefix') }}<code>zjpanel.json</code>{{ t('apps.help.declSuffix') }}
              </div>
            </template>
            <QuestionCircleOutlined class="toolbar-hint" />
          </a-tooltip>
        </div>

        <a-row :gutter="12" class="apps-layout">
          <!-- 项目列表 -->
          <a-col :span="7" class="proj-col">
            <DataState v-if="projectList.phase !== 'empty'" :phase="projectList.phase" retry @retry="scan" />
            <a-empty v-if="projectList.phase === 'empty'" :description="t('apps.projects.empty')" />
            <div v-for="p in sortedProjects" :key="p.dir || p.id" class="proj-card" :class="{ active: selected?.dir === p.dir, disabled: p.disabled }" @click="select(p)">
              <div class="proj-name">
                {{ p.name }}
                <a-tag v-if="p.hasDecl" color="purple">{{ t('apps.projects.declared') }}</a-tag>
                <a-tag v-if="p.disabled" color="default">{{ t('common.disabled') }}</a-tag>
              </div>
              <div class="proj-sub" v-if="p.disabled">{{ t('apps.projects.disabledMeta', { sites: siteCount(p) }) }}{{ p.imported ? ' · ' + t('apps.imported') : '' }}</div>
              <div v-else-if="!containerList.data || !siteList.data" class="proj-sub">{{ t('common.unknown') }}</div>
              <div class="proj-sub" v-else>{{ t('apps.projects.runningMeta', { running: runningCount(p), total: serviceTotal(p), sites: siteCount(p) }) }} {{ p.imported ? '· ' + t('apps.imported') : '' }}</div>
              <div class="proj-res" v-if="projCpu(p) !== null">{{ t('apps.projects.resources', { cpu: projCpu(p), mem: projMem(p) }) }}</div>
              <div class="proj-res dim-res" v-else-if="containerList.data && runningCount(p) === 0 && !p.disabled">{{ t('apps.projects.notRunning') }}</div>
              <!-- 同目录其它 compose 文件（二级）：默认收纳，点开逐个列出，点击切到该文件 -->
              <div v-if="p.files && p.files.length > 1" class="proj-files">
                <div class="proj-files-toggle" @click.stop="toggleFiles(p)">
                  <CaretRightOutlined class="domain-caret" :class="{ open: filesOpen(p) }" />
                  {{ t('apps.projects.extraFiles', { n: p.files.length - 1 }) }}
                </div>
                <div v-if="filesOpen(p)" class="proj-file-list">
                  <div v-for="f in p.files.slice(1)" :key="f.file" class="proj-file-item"
                    :class="{ active: selected?.dir === p.dir && curFile === f.file }"
                    @click.stop="select(p, f.file)">
                    <span class="proj-file-name" :title="f.file">{{ f.file }}</span>
                    <span class="proj-file-meta">{{ fileRunningCount(p, f.file) }}/{{ f.services?.length || 0 }}</span>
                  </div>
                </div>
              </div>
              <div class="proj-dir">{{ p.dir }}</div>
            </div>
          </a-col>

          <!-- 项目详情 -->
          <a-col :span="17" class="detail-col">
            <template v-if="selected">
              <PanelSection :title="t('apps.projects.title', { name: selected.name })">
                <template #extra>
                  <a-space wrap>
                    <a-tag v-if="selected.disabled" color="default" :title="t('apps.projects.disabledTip')">{{ t('common.disabled') }}</a-tag>
                    <a-button size="small" type="primary" ghost :disabled="projBusy" @click="projAction('up')">up</a-button>
                    <a-button size="small" :disabled="projBusy" @click="projAction('down')">down</a-button>
                    <a-button size="small" :disabled="projBusy" @click="projAction('restart')">restart</a-button>
                    <a-dropdown :trigger="['click']">
                      <a-button size="small">{{ t('common.more') }} <DownOutlined /></a-button>
                      <template #overlay>
                        <a-menu>
                          <a-menu-item key="refresh" @click="refreshProj">{{ t('apps.projects.refreshParsing') }}</a-menu-item>
                          <a-menu-item key="decl" @click="showDecl">{{ t('apps.projects.viewDecl') }}</a-menu-item>
                          <a-menu-item key="sync" @click="syncDecl">{{ t('apps.projects.syncDecl') }}</a-menu-item>
                          <a-menu-item key="write" @click="writeDecl">{{ t('apps.projects.writeDecl') }}</a-menu-item>
                          <a-menu-divider />
                          <a-menu-item key="status" @click="toggleProjDisabled">
                            {{ selected.disabled ? t('apps.projects.restoreWarnings') : t('apps.projects.markDisabled') }}
                          </a-menu-item>
                          <a-menu-item key="delete" danger :disabled="projAnyBusy" @click="removeProj">{{ t('common.delete') }}</a-menu-item>
                        </a-menu>
                      </template>
                    </a-dropdown>
                  </a-space>
                </template>
                <!-- 一级/二级文件切换：同目录多份 compose 文件时出现，二级与一级共用下方站点/声明 -->
                <div v-if="projFiles.length > 1" class="file-tabs">
                  <span class="dim">{{ t('apps.fields.composeFile') }}</span>
                  <a-radio-group v-model:value="activeFile" size="small" button-style="solid">
                    <a-radio-button v-for="f in projFiles" :key="f.file" :value="f.file">
                      {{ f.file }}<span v-if="f.primary" class="file-role">{{ t('apps.projects.primary') }}</span>
                    </a-radio-button>
                  </a-radio-group>
                </div>
                <a-space wrap>
                  <a-tag v-for="sv in curServices" :key="sv.name" color="blue">
                    {{ sv.name }}{{ sv.ports?.length ? ' · ' + sv.ports.join(', ') : '' }}
                  </a-tag>
                </a-space>
              </PanelSection>

              <!-- 关联网站 -->
              <PanelSection :title="projFiles.length > 1 ? t('apps.sites.titleWithFile', { file: curFile }) : t('apps.sites.title')">
                <template #extra>
                  <a-space wrap :size="6">
                    <!-- 疑似项一键关联：不再只是提示角标，直接作为按钮把疑似网站全部挂到本项目 -->
                    <a-button v-if="adoptHint" size="small" :loading="quickAdopting" @click="quickAdopt">
                      {{ t('apps.adopt.quick', { n: adoptHint }) }}
                    </a-button>
                    <a-button size="small" type="primary" @click="openAddSite"><PlusOutlined /> {{ t('apps.addSite.button') }}</a-button>
                  </a-space>
                </template>
                <DataState v-if="siteList.phase !== 'empty'" :phase="siteList.phase" retry @retry="siteList.refresh" />
                <a-alert v-if="siteList.data && !allProjSites.length && runningCount(selected) > 0 && !selected.disabled" type="warning" show-icon style="margin-bottom: 8px"
                  :message="t('apps.sites.emptyRunning')" />
                <a-alert v-if="orphanList.length" type="warning" show-icon style="margin-bottom: 8px"
                  :message="t('apps.projects.orphanAlert', { sites: orphanList.join(t('apps.joiner')) })" />
                <SiteTable v-if="siteList.data" :rows="projSites" :project-id="selected.id" :active="tab === 'compose'"
                  :empty="selected.disabled ? t('apps.sites.emptyDisabled') : runningCount(selected) === 0 ? t('apps.sites.emptyStopped') : projFiles.length > 1 ? t('apps.sites.emptyFile', { file: curFile }) : t('apps.sites.empty')"
                  @changed="rescanAfterChange" />
              </PanelSection>

              <PanelSection :title="projFiles.length > 1 ? t('apps.containers.titleWithFile', { file: curFile }) : t('apps.containers.title')">
                <DataState v-if="containerList.phase !== 'empty'" :phase="containerList.phase" retry @retry="containerList.refresh" />
                <ContainerTable v-if="containerList.data" :rows="projContainers" :active="tab === 'compose'"
                  :empty="runningCount(selected) === 0 ? t('apps.containers.emptyStopped') : projFiles.length > 1 ? t('apps.containers.emptyFile', { file: curFile }) : t('apps.containers.empty')"
                  @changed="containerList.reload" />
              </PanelSection>
            </template>
            <a-empty v-else-if="projectList.data" :description="isMobile ? t('apps.projects.selectMobile') : t('apps.projects.selectDesktop')" style="margin-top: 60px" />
          </a-col>
        </a-row>
      </a-tab-pane>

      <!-- 全部网站 -->
      <a-tab-pane key="sites" :tab="t('apps.tabs.sites')">
        <Sites :active="tab === 'sites'" />
      </a-tab-pane>

      <!-- Docker 全局 -->
      <a-tab-pane key="docker" :tab="t('apps.tabs.docker')">
        <DockerPage :active="tab === 'docker'" />
      </a-tab-pane>
    </a-tabs>

    <!-- 通过 docker-compose.yml 文件导入（文件夹选择向导） -->
    <a-modal v-model:open="importOpen" :title="t('apps.importWizard.title')" :width="680" :footer="null">
      <!-- 第一步：选择目录 -->
      <template v-if="!importForm.parsed">
        <a-breadcrumb style="margin-bottom: 10px">
          <a-breadcrumb-item>
            <a @click="browseDir(browseRoot)">{{ browseRoot }}</a>
          </a-breadcrumb-item>
          <a-breadcrumb-item v-for="(seg, i) in browseSegments" :key="i">
            <a @click="browseDir(seg.path)">{{ seg.name }}</a>
          </a-breadcrumb-item>
        </a-breadcrumb>
        <a-alert v-if="browseError" type="warning" show-icon :message="browseError" style="margin-bottom: 10px" />
        <div class="dir-list">
          <div v-if="!browseDirs.length" class="dim" style="padding: 16px; text-align: center">{{ t('apps.importWizard.noSubdirs') }}</div>
          <div v-for="d in browseDirs" :key="d.path" class="dir-item" @click="browseDir(d.path)">
            <FolderOutlined style="color: var(--color-corporate-blue)" />
            <span style="margin-left: 8px">{{ d.name }}</span>
            <a-tag v-if="d.hasCompose" color="green" style="margin-left: auto">{{ d.primaryFile || 'compose' }}</a-tag>
          </div>
        </div>
        <div style="margin-top: 12px; display: flex; gap: 8px">
          <a-input v-model:value="manualPath" :placeholder="t('apps.importWizard.pathPlaceholder')" size="small" />
          <a-button size="small" @click="browseDir(manualPath)">{{ t('apps.importWizard.go') }}</a-button>
        </div>
        <div style="margin-top: 14px; text-align: right">
          <a-button type="primary" :disabled="!browseCurrent.hasCompose" @click="pickDir(browseCurrent)">
            {{ browseCurrent.name ? t('apps.importWizard.importDirNamed', { name: browseCurrent.name }) : t('apps.importWizard.importDir') }}
          </a-button>
        </div>
        <p class="dim" style="margin-top: 8px">
          {{ t('apps.importWizard.hint') }}
        </p>
      </template>

      <!-- 第二步：选择服务与域名 -->
      <template v-else>
        <!-- 目录里已有 zjpanel.json：删除/迁移后重新导入，可直接按声明恢复全部站点 -->
        <a-alert v-if="declSites.length" type="info" show-icon style="margin-bottom: 14px">
          <template #message>{{ t('apps.importWizard.declDetected', { n: declSites.length }) }}</template>
          <template #description>
            <div>{{ declSites.map(s => s.domain + (s.file ? t('apps.parentheses', { text: s.file }) : '')).join(t('apps.joiner')) }}</div>
            <div style="margin-top: 6px">{{ t('apps.importWizard.declRestoreHint') }}</div>
            <a-button size="small" type="primary" style="margin-top: 8px" :loading="declImporting" @click="doImportDecl">
              {{ t('apps.importWizard.restoreByDecl', { n: declSites.length }) }}
            </a-button>
          </template>
        </a-alert>
        <a-divider v-if="declSites.length" style="margin: 4px 0 14px">{{ t('apps.importWizard.orAddSite') }}</a-divider>
        <a-form layout="vertical">
          <a-form-item :label="t('apps.fields.appDir')"><a-input :value="importForm.dir" disabled /></a-form-item>
          <a-form-item v-if="(importForm.files?.length || 0) > 1" :label="t('apps.fields.composeFile')">
            <a-select v-model:value="importForm.file" :options="importFileOpts" @change="onImportFileChange" />
          </a-form-item>
          <a-form-item :label="t('apps.fields.service')">
            <a-select v-model:value="importForm.service" :options="importServiceOpts" @change="importForm.port = firstImportPort" />
          </a-form-item>
          <a-form-item :label="t('apps.fields.proxyPort')">
            <a-select v-model:value="importForm.port" :options="importPortOpts" />
          </a-form-item>
          <a-form-item :label="t('apps.fields.siteDomain')"><a-input v-model:value="importForm.domain" placeholder="app.example.com" /></a-form-item>
          <a-form-item label="HTTPS"><a-switch v-model:checked="importForm.ssl" /></a-form-item>
        </a-form>
        <div style="text-align: right">
          <a-space>
            <a-button @click="importForm.parsed = false">{{ t('apps.importWizard.prev') }}</a-button>
            <a-button type="primary" @click="doImport">{{ t('apps.importWizard.doImport') }}</a-button>
          </a-space>
        </div>
      </template>
    </a-modal>

    <!-- 添加网站：新建 / 关联面板里已有的网站。
         「关联已有网站」页签固定 58vh 高度、内容区内部滚动：候选网站多时表格不会把弹框顶出屏幕；
         新建页签内容本来就短，用自适应高度，避免留一大片空白。 -->
    <a-modal v-model:open="addOpen" :title="t('apps.addSite.title', { name: selected?.name || '' })" :width="addMode === 'adopt' ? 780 : 520"
      :body-style="{ height: addMode === 'adopt' ? '58vh' : 'auto', overflowY: 'auto', overflowX: 'hidden' }"
      wrap-class-name="add-site-modal"
      :ok-text="addMode === 'adopt' ? t('apps.adopt.adoptSelected', { n: adoptSelected.length }) : t('common.add')"
      :ok-button-props="{ disabled: addMode === 'adopt' && !adoptSelected.length }"
      @ok="addMode === 'adopt' ? doAdopt() : doAddSite()">
      <a-tabs v-model:activeKey="addMode" size="small">
        <a-tab-pane key="new" :tab="t('apps.addSite.newTab')">
          <!-- 端口建议：本项目已发布到宿主机但还没有网站指向的端口，点一下自动填入表单 -->
          <div v-if="uncoveredPorts.length" class="port-hints">
            <div class="dim" style="margin-bottom: 4px">{{ t('apps.addSite.uncoveredPorts') }}</div>
            <a-space wrap :size="[6, 6]">
              <a-tag v-for="p in uncoveredPorts" :key="p.hostPort + (p.file || '')" color="blue"
                style="cursor: pointer; margin: 0" :title="p.container ? t('apps.addSite.containerTarget', { container: p.container, port: p.containerPort }) : ''"
                @click="pickPort(p)">
                {{ p.hostPort }}{{ p.service ? ' · ' + p.service : '' }}{{ p.running ? ' · ' + t('apps.status.running') : '' }}
              </a-tag>
            </a-space>
          </div>
          <a-form layout="vertical">
            <a-form-item v-if="projFiles.length > 1" :label="t('apps.fields.composeFile')">
              <a-select v-model:value="addForm.file" :options="fileOpts" @change="onAddFileChange" />
            </a-form-item>
            <a-form-item :label="t('apps.fields.service')">
              <a-select v-model:value="addForm.service" :options="serviceOpts" @change="addForm.port = firstPort" />
            </a-form-item>
            <a-form-item :label="t('apps.fields.proxyPort')">
              <a-select v-model:value="addForm.port" :options="portOpts" />
            </a-form-item>
            <a-form-item :label="t('apps.fields.domain')"><a-input v-model:value="addForm.domain" placeholder="app.example.com" /></a-form-item>
            <a-form-item label="HTTPS"><a-switch v-model:checked="addForm.ssl" /></a-form-item>
          </a-form>
        </a-tab-pane>
        <a-tab-pane key="adopt" :tab="adoptTabTitle">
          <a-alert type="info" show-icon style="margin-bottom: 10px"
            :message="t('apps.adopt.intro')"
            :description="t('apps.adopt.introDesc')" />
          <a-spin :spinning="adoptLoading" size="small">
            <a-table :data-source="adoptList" :columns="adoptCols" size="small" row-key="siteId" :pagination="false"
              :scroll="{ x: 680 }"
              :row-selection="{ selectedRowKeys: adoptSelected, onChange: onAdoptSelect }">
              <template #emptyText>
                <a-empty :description="t('apps.adopt.empty')" style="margin: 20px 0" />
              </template>
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'domain'">
                  <a-tag v-if="record.suspected" color="orange" style="margin-right: 6px">{{ t('apps.adopt.suspected') }}</a-tag>
                  <span>{{ record.domain }}</span>
                  <div v-if="record.reasons?.length" class="dim adopt-reason">{{ record.reasons.join(t('apps.reasonJoiner')) }}</div>
                </template>
                <template v-else-if="column.key === 'target'">
                  <span v-if="record.type === 'static'" class="dim">{{ record.root || '-' }}</span>
                  <span v-else>{{ record.upstream }}</span>
                </template>
                <template v-else-if="column.key === 'ssl'">
                  <a-tag v-if="record.ssl" color="green">HTTPS</a-tag><a-tag v-else>HTTP</a-tag>
                </template>
              </template>
            </a-table>
          </a-spin>
          <div v-if="projFiles.length > 1" class="adopt-file">
            <span class="dim">{{ t('apps.adopt.belongsToFile') }}</span>
            <a-select v-model:value="adoptFile" size="small" :options="fileOpts" style="width: 240px" />
          </div>
        </a-tab-pane>
      </a-tabs>
    </a-modal>

    <!-- zjpanel.json 查看 -->
    <a-modal v-model:open="declOpen" :title="'zjpanel.json · ' + (selected?.name || '')" :footer="null" :width="680">
      <pre class="decl">{{ declContent }}</pre>
    </a-modal>

    <!-- 一切安好：批量对账后的状态变更回显 -->
    <a-modal v-model:open="allGoodOpen" :title="t('apps.allGood.resultTitle')" :footer="null" :width="580">
      <a-alert v-if="allGoodResult" type="info" show-icon :message="allGoodResult.message" style="margin-bottom: 12px" />
      <a-table v-if="allGoodResult?.changes?.length" :data-source="allGoodResult.changes" :columns="allGoodCols"
        size="small" row-key="id" :pagination="false">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'containers'">
            {{ record.running }}/{{ record.containers }}
          </template>
          <template v-else-if="column.key === 'change'">
            <a-tag color="default">{{ allGoodStatusLabel(record.from) }}</a-tag>
            <span style="margin: 0 6px">→</span>
            <a-tag :color="record.to === '正常' ? 'green' : 'default'">{{ allGoodStatusLabel(record.to) }}</a-tag>
          </template>
        </template>
      </a-table>
      <a-empty v-else :description="t('apps.allGood.noChanges')" style="margin: 16px 0" />
    </a-modal>

    <!-- 已删除的项目（恢复入口） -->
    <a-modal v-model:open="hiddenOpen" :title="t('apps.hidden.title')" :footer="null" :width="660">
      <a-table :data-source="hiddenList" :columns="hiddenCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 560 }">
        <template #emptyText><a-empty :description="t('apps.hidden.empty')" /></template>
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'action'">
            <a-button size="small" type="primary" ghost :disabled="!record.exists" @click="restoreProj(record)">{{ t('apps.hidden.restore') }}</a-button>
          </template>
        </template>
      </a-table>
      <p class="dim" style="margin-top: 10px">
        {{ t('apps.hidden.hint') }}
      </p>
    </a-modal>

    <!-- 操作输出 -->
    <a-modal v-model:open="outOpen" :footer="null" :width="720">
      <template #title>
        <a-space :size="8">
          <span>{{ outTitle }}</span>
          <a-tag v-if="outStatus === 'running'" color="processing" style="margin: 0"><LoadingOutlined spin /> {{ t('apps.job.running', { seconds: outElapsed }) }}</a-tag>
          <a-tag v-else-if="outStatus === 'success'" color="success" style="margin: 0">{{ t('apps.job.done', { seconds: outElapsed }) }}</a-tag>
          <a-tag v-else-if="outStatus === 'error'" color="error" style="margin: 0">{{ t('apps.job.failed', { seconds: outElapsed }) }}</a-tag>
          <a-button
            v-if="outStatus === 'running'"
            size="small"
            danger
            :loading="outStopping"
            @click="stopOutJob"
          >{{ t('apps.job.stop') }}</a-button>
        </a-space>
      </template>
      <pre ref="outBox" class="runlog" @scroll="onOutScroll">{{ outText || t('apps.job.waiting') }}</pre>
      <a-alert v-if="outStatus === 'error' && outError" type="error" show-icon style="margin-top: 10px" :message="outError" />
    </a-modal>
  </a-card>
</template>

<script setup lang="ts">
import { computed, onDeactivated, ref, nextTick, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { message, Modal } from 'ant-design-vue'
import { useRoute, useRouter } from 'vue-router'
import { get, getQuiet, post, del, wsTopic } from '../api'
import { appApi, siteApi, type Container } from '../api/resources'
import type { AdoptCandidate, AllGoodResult, DeclFile, JobView, PortSuggestion, ProjectInfo } from '../api/generated'
import { usePolling } from '../composables/usePolling'
import { useResource } from '../composables/useResource'
import ContainerTable from '../features/apps/ContainerTable.vue'
import SiteTable from '../features/apps/SiteTable.vue'
import DataState from '../shared/ui/DataState.vue'
import PanelSection from '../shared/ui/PanelSection.vue'
import Sites from './Sites.vue'
import DockerPage from './DockerPage.vue'
import { PlusOutlined, SyncOutlined, DownOutlined, FolderOutlined, CaretRightOutlined, LoadingOutlined, CheckCircleOutlined, QuestionCircleOutlined } from '@ant-design/icons-vue'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const tab = ref('compose')
// 保活时同一路径的 query 改变不会重新挂载；其它页面的 tab 不能改变本页。
watch(() => route.fullPath, () => {
  if (route.path !== '/apps') return
  const key = route.query.tab
  tab.value = key === 'sites' || key === 'docker' ? key : 'compose'
}, { immediate: true })
function changeTab(key: string | number) {
  void router.replace({ query: { ...route.query, tab: key === 'compose' ? undefined : String(key) }, hash: route.hash })
}

const projectList = useResource(() => appApi.projects(true))
const siteList = useResource(() => siteApi.list(true))
const containerList = useResource(() => appApi.containers(true))
const stats = useResource(appApi.stats)
const projects = computed(() => projectList.data ?? [])
const sites = computed(() => siteList.data ?? [])
const containers = computed(() => containerList.data ?? [])
const selected = ref<ProjectInfo | null>(null)
// 当前查看的 compose 文件（一级/二级文件名）：空 = 一级。详情区各区块按它切分。
const activeFile = ref('')
// 左侧卡片「二级文件」展开状态：默认全部收纳，键为项目目录
const filesOpenDirs = ref<Set<string>>(new Set())
const isMobile = ref(window.matchMedia('(max-width: 767px)').matches)
const scanning = ref(false)
// 已从面板删除的项目（hidden）：列表不展示，工具栏「已删除 N」提供恢复入口
const hiddenList = ref<{ id: number; name: string; dir: string; exists: boolean }[]>([])
const hiddenOpen = ref(false)
const hiddenCols = computed(() => [
  { title: t('common.name'), dataIndex: 'name', key: 'name', width: 160 },
  { title: t('apps.fields.dir'), dataIndex: 'dir', key: 'dir', ellipsis: true },
  { title: t('common.actions'), key: 'action', width: 90 },
])

const addOpen = ref(false)
interface SiteBinding { file?: string; service?: string; port?: string; domain?: string; ssl?: boolean }
interface Directory { path?: string; name?: string; hasCompose?: boolean; primaryFile?: string }
const addForm = ref<SiteBinding>({})

// ---- 导入向导（文件夹选择组件） ----
const importOpen = ref(false)
type ImportForm = SiteBinding & Partial<Pick<ProjectInfo, 'name' | 'files' | 'dir' | 'decl'>> & { parsed?: boolean }
const importForm = ref<ImportForm>({})
const browseRoot = ref('/opt')
const browsePath = ref('/opt')
const browseDirs = ref<(Directory & { path: string })[]>([])
const browseError = ref('')
const browseCurrent = ref<Directory>({})
const manualPath = ref('')
// 导入向导：当前解析出的 compose 文件清单（一级在前），服务/端口选项随所选文件切换
const importFileOpts = computed(() =>
  (importForm.value.files || []).map(f => ({ label: f.file + (f.primary ? t('apps.parentheses', { text: t('apps.projects.primary') }) : ''), value: f.file }))
)
const importFileServices = computed(() => {
  const files = importForm.value.files || []
  return (files.find(f => f.file === importForm.value.file) || files[0])?.services || []
})
const importServiceOpts = computed(() => importFileServices.value.map(s => ({ label: s.name, value: s.name })))
const importPortOpts = computed(() => {
  const ports: string[] = []
  for (const s of importFileServices.value) for (const p of s.ports || []) ports.push(p)
  return [...new Set(ports)].map(p => ({ label: p, value: p.split(':')[0] }))
})
const firstImportPort = computed(() => importPortOpts.value[0]?.value || '')

const browseSegments = computed(() => {
  const segs: { name: string; path: string }[] = []
  const parts = browsePath.value.split('/').filter(Boolean)
  let acc = ''
  for (const p of parts) {
    acc += '/' + p
    segs.push({ name: p, path: acc })
  }
  return segs
})

const browseDir = async (path: string) => {
  browseError.value = ''
  try {
    const r = await get<{ path: string; hasCompose: boolean; dirs: typeof browseDirs.value | null }>('/api/compose/browse', { path })
    browsePath.value = r.path
    browseDirs.value = r.dirs || []
    // 当前目录自身含 compose 文件则可作为导入目标
    browseCurrent.value = r.hasCompose
      ? { name: r.path.split(/[\\/]/).pop(), path: r.path, hasCompose: true }
      : {}
    manualPath.value = r.path
  } catch (e: any) {
    browseError.value = e?.response?.data?.error || t('apps.importWizard.browseFailed')
  }
}

const pickDir = async (d: Directory) => {
  if (!d?.path) return
  const r = await get<Pick<ProjectInfo, 'files' | 'primaryFile' | 'name' | 'decl'>>('/api/compose/parse', { dir: d.path })
  const files = r.files || []
  const primaryFile = r.primaryFile || files[0]?.file || ''
  const first = files.find(f => f.file === primaryFile) || files[0]
  importForm.value = {
    dir: d.path, parsed: true, name: r.name, files, file: primaryFile,
    service: first?.services?.[0]?.name,
    port: first?.services?.[0]?.ports?.[0]?.split(':')[0],
    domain: '', ssl: false, decl: r.decl,
  }
  if (!importForm.value.port) importForm.value.port = firstImportPort.value
}

// 向导里切换 compose 文件：服务/端口选项跟着换，默认选该文件第一个服务
const onImportFileChange = () => {
  const first = importFileServices.value[0]
  importForm.value.service = first?.name
  importForm.value.port = first?.ports?.[0]?.split(':')[0] || firstImportPort.value
}

const openImport = async () => {
  importOpen.value = true
  importForm.value = { parsed: false }
  await browseDir(browseRoot.value)
}

const doImport = async () => {
  await post('/api/compose/import', {
    dir: importForm.value.dir, file: importForm.value.file, service: importForm.value.service,
    port: importForm.value.port, domain: importForm.value.domain, ssl: importForm.value.ssl,
  })
  message.success(t('apps.importWizard.success'))
  importOpen.value = false
  void rescanAfterChange()
}
// 目录里已有 zjpanel.json（删除/迁移后重新导入）：直接按声明恢复全部站点
const declSites = computed(() => importForm.value?.decl?.sites || [])
const declImporting = ref(false)
const doImportDecl = async () => {
  declImporting.value = true
  try {
    const r = await post<{ message?: string }>('/api/compose/import-decl', { dir: importForm.value.dir })
    message.success(r?.message || t('apps.importWizard.restoreSuccess'))
    importOpen.value = false
    await rescanAfterChange()
  } finally { declImporting.value = false }
}
const declOpen = ref(false)
const declContent = ref('')
const orphanList = ref<string[]>([])

// ---- Compose 项目操作实时输出：点击 up/down/restart 立即开窗，WS 主题 compose-act-<id>-<file>
//      逐行推送（含拉镜像 \r 进度帧），快照接口引导/补齐（订阅前已产生的行、WS 断连丢帧），
//      3s 轮询兜底终帧丢失；结束后自动 scan() 刷新项目与容器状态 ----
const outOpen = ref(false)
const outTitle = ref('')
const outText = ref('')
const outStatus = ref<'idle' | 'running' | 'success' | 'error'>('idle')
const outError = ref('')
const outStartedAt = ref(0)
const outEndedAt = ref(0)
const outJobProjectId = ref<number | null>(null)
const outJobFile = ref('') // 任务作用的 compose 文件（空 = 一级）
const outBox = ref<HTMLElement | null>(null)
const outStopping = ref(false) // 已请求停止，等待任务真正的终帧回来
let outNext = 0 // 已消费的全局行号（后端 \r/\n 切行的单调序号），WS 与快照据此去重
let outStopWs: (() => void) | null = null
let outElapsedTimer: ReturnType<typeof setInterval> | undefined
let outPollTimer: ReturnType<typeof setInterval> | undefined
let outAutoScroll = true // 用户上滑离开底部时暂停自动滚动

const nowTick = ref(0)
const outElapsed = computed(() => {
  void nowTick.value // running 时由秒级定时器驱动重算
  if (!outStartedAt.value) return 0
  const end = outStatus.value === 'running' ? Date.now() : (outEndedAt.value || Date.now())
  return Math.max(0, Math.round((end - outStartedAt.value) / 1000))
})
const projAnyBusy = computed(() => outStatus.value === 'running' && outJobProjectId.value === selected.value?.id)
const projBusy = computed(() =>
  projAnyBusy.value && outJobFile.value === curActionFile.value
)

// ---- compose 文件维度：一级（primaryFile）+ 二级变体，详情区按 activeFile 切换 ----
const projFiles = computed(() => selected.value?.files || [])
const primaryFile = computed(() => selected.value?.primaryFile || projFiles.value[0]?.file || '')
const curFile = computed(() => activeFile.value || primaryFile.value)
// 任务/主题里的文件标识：一级统一用空串（与后端任务键一致），二级用文件名
const curActionFile = computed(() => (curFile.value && curFile.value !== primaryFile.value ? curFile.value : ''))
const curFileInfo = computed(() =>
  projFiles.value.find(f => f.file === curFile.value) || projFiles.value[0] || null
)
const curServices = computed(() => curFileInfo.value?.services || selected.value?.services || [])
const fileOpts = computed(() => projFiles.value.map(f => ({ label: f.file + (f.primary ? t('apps.parentheses', { text: t('apps.projects.primary') }) : ''), value: f.file })))
const filesOpen = (p: ProjectInfo) => filesOpenDirs.value.has(p.dir)
const toggleFiles = (p: ProjectInfo) => {
  const next = new Set(filesOpenDirs.value)
  if (next.has(p.dir)) next.delete(p.dir)
  else next.add(p.dir)
  filesOpenDirs.value = next
}

const serviceOpts = computed(() => curServices.value.map(s => ({ label: s.name, value: s.name })))
const portOpts = computed(() => {
  const ports: string[] = []
  for (const s of curServices.value) for (const p of s.ports || []) ports.push(p)
  return [...new Set(ports)].map(p => ({ label: p, value: p.split(':')[0] }))
})
const firstPort = computed(() => portOpts.value[0]?.value || '')

// 全部站点用于计数/孤儿提示；表格按当前文件过滤
const allProjSites = computed(() => sites.value.filter(s => s.composeProjectId === selected.value?.id))
const projSites = computed(() => {
  const primary = primaryFile.value
  return allProjSites.value.filter(s => (s.composeFile || primary) === curFile.value)
})
const siteCount = (p: ProjectInfo) => sites.value.filter(s => s.composeProjectId === p.id).length
// compose 项目 label 一律为目录小写，而面板项目名可能含大写（如 AgentsWorkStudio），统一按小写比对
const sameProject = (a?: string, b?: string) => !!a && !!b && a.toLowerCase() === b.toLowerCase()
// 同目录多文件：变体若自带 name: 会换项目 label，此时按 compose 的 working_dir 标签归回同一应用
const normPath = (v?: string) => String(v || '').replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase()
const sameDir = (a?: string, b?: string) => !!a && !!b && normPath(a) === normPath(b)
const belongsToProject = (c: Container, p: ProjectInfo) =>
  sameProject(c.labels?.['com.docker.compose.project'], p?.name) ||
  sameDir(c.labels?.['com.docker.compose.project.working_dir'], p?.dir)
// 容器所属 compose 文件：docker compose 的 config_files 标签记录实际 -f 的绝对路径（单文件）。
// 取最后一段路径的 basename；override 等非执行文件或标签缺失时归到一级。
const containerFile = (c: Container) => {
  const raw = c.labels?.['com.docker.compose.project.config_files'] || ''
  const parts = String(raw).split(',').map((s: string) => s.trim()).filter(Boolean)
  if (!parts.length) return ''
  return parts[parts.length - 1].split(/[\\/]/).pop() || ''
}
// 容器归属到项目里的哪个文件：只有落在项目已知文件集合里才算，否则回落一级
const containerFileOf = (c: Container, p: ProjectInfo) => {
  const name = containerFile(c)
  return (p?.files || []).some(f => f.file === name) ? name : (p?.primaryFile || '')
}
const projContainers = computed(() => {
  const p = selected.value
  if (!p?.name) return []
  return containers.value.filter(c => belongsToProject(c, p) && containerFileOf(c, p) === curFile.value)
})
// 文件是否有内容：详情区按当前文件切分，服务标签 / 关联网站 / 容器三块任一非空即算有内容。
const fileHasContent = (p: ProjectInfo, file: string) => {
  if (!file) return false
  if ((p?.files || []).some(f => f.file === file && (f.services?.length || 0) > 0)) return true
  const primary = p?.primaryFile || p?.files?.[0]?.file || ''
  if (sites.value.some(s => s.composeProjectId === p?.id && (s.composeFile || primary) === file)) return true
  return containers.value.some(c => belongsToProject(c, p) && containerFileOf(c, p) === file)
}
// 默认显示的 compose 文件：一级有内容就显示一级；一级没有任何内容时，
// 默认显示第一个有内容的文件；所有文件都没内容时仍回落到一级。
const defaultFile = (p: ProjectInfo) => {
  const files = p?.files || []
  const primary = p?.primaryFile || files[0]?.file || ''
  if (!files.length || fileHasContent(p, primary)) return primary
  const hit = files.find(f => fileHasContent(p, f.file))
  return hit ? hit.file : primary
}

// ---- 资源占用（compose 项目聚合，来自 /api/docker/containers/stats） ----
const projectStats = (p: ProjectInfo) => (stats.data ?? []).filter(s => sameProject(s.project, p.name) || sameDir(s.projectDir, p.dir))
const runningCount = (p: ProjectInfo) =>
  containers.value.filter(c => belongsToProject(c, p) && c.state === 'running').length
// 卡片分母：项目全部文件的服务名去重数（一级/二级同目录，覆盖同名列不重复计）
const serviceTotal = (p: ProjectInfo) => {
  const names = new Set<string>()
  for (const f of p?.files || []) for (const s of f.services || []) names.add(s.name)
  if (!names.size) for (const s of p?.services || []) names.add(s.name)
  return names.size
}
// 单个文件（一级/二级）的运行容器数：容器能按 config_files 归属时按文件统计
const fileRunningCount = (p: ProjectInfo, file: string) =>
  containers.value.filter(c => belongsToProject(c, p) && containerFileOf(c, p) === file && c.state === 'running').length
// 项目列表排序：运行中的排前面（组内保持原顺序），未运行的排后面（用户反馈）
const sortedProjects = computed(() => {
  const running: ProjectInfo[] = [], stopped: ProjectInfo[] = []
  for (const p of projects.value) (runningCount(p) > 0 ? running : stopped).push(p)
  return [...running, ...stopped]
})
const projCpu = (p: ProjectInfo) => {
  const list = projectStats(p)
  if (stats.phase !== 'ready' || !list.length) return null
  return Math.round(list.reduce((a, s) => a + (s.cpuPct || 0), 0) * 10) / 10
}
const projMem = (p: ProjectInfo) => {
  const total = projectStats(p).reduce((a, s) => a + (s.memBytes || 0), 0)
  if (!total) return '0MB'
  return total >= 1073741824 ? (total / 1073741824).toFixed(2) + 'GB' : Math.round(total / 1048576) + 'MB'
}
// 任务结束与页面激活可能同时触发扫描，复用同一次 SyncDB。资源采样慢，不阻挡项目渲染。
let scanPromise: Promise<void> | undefined
function scan() {
  if (scanPromise) return scanPromise
  scanning.value = true
  void stats.refresh()
  void getQuiet<typeof hiddenList.value | null>('/api/compose/hidden')
    .then(list => { hiddenList.value = list ?? [] }).catch(() => { /* 保留上次列表 */ })
  scanPromise = Promise.all([projectList.refresh(), siteList.refresh(), containerList.refresh()]).then(() => {
    if (!pageVisible.value || tab.value !== 'compose') { needsScan = true; return }
    if (!projectList.data || projectList.phase === 'stale') return
    const dir = selected.value?.dir
    const next = projects.value.find(p => p.dir === dir)
    if (next) {
      selected.value = next
      if (!next.files?.some(f => f.file === activeFile.value)) activeFile.value = defaultFile(next)
      return
    }
    const first = sortedProjects.value[0]
    if (first) void select(first)
    else { selected.value = null; activeFile.value = '' }
  }).finally(() => {
    scanning.value = false
    scanPromise = undefined
  })
  return scanPromise
}

// 写操作可以在自动扫描尚未结束时完成，旧请求不能作为写入后的刷新结果。
async function rescanAfterChange() {
  if (scanPromise) await scanPromise
  if (!pageVisible.value || tab.value !== 'compose') { needsScan = true; return }
  await scan()
}

const select = async (p: ProjectInfo, file?: string) => {
  selected.value = p
  // 点一级卡片 = 默认文件（一级有内容用一级，否则用第一个有内容的文件）；点二级条目 = 该文件
  activeFile.value = file || defaultFile(p)
  orphanList.value = []
  // 已导入项目：检查声明文件与面板的差异（孤儿站点，全项目口径）
  if (p.id && p.hasDecl) {
    try {
      const content = await get<{ content: string }>(`/api/compose/${p.id}/decl`)
      if (selected.value?.id !== p.id) return
      const decl = JSON.parse(content.content) as DeclFile
      const declared = (decl.sites || []).map(s => s.domain)
      orphanList.value = siteCount(p) ? allProjSites.value.filter(s => !declared.includes(s.domain)).map(s => s.domain) : []
    } catch { /* ignore */ }
  }
  if (!pageVisible.value || tab.value !== 'compose' || selected.value?.id !== p.id) return
  // 该项目当前文件有仍在执行的操作任务（如刚刷新过页面）则自动恢复实时视图
  if (p.id) resumeOutJob(p.id, p.name, activeFile.value)
  // 疑似可关联网站数（角标提示）：切换项目时刷新一次
  if (p.id) void refreshAdoptHint(p.id)
}

const stopOutWatch = () => {
  outStopWs?.(); outStopWs = null
  clearInterval(outElapsedTimer); outElapsedTimer = undefined
  clearInterval(outPollTimer); outPollTimer = undefined
}

// 快照对齐：按全局行号去重追加；同时同步起点时间与终态（轮询兜底/补齐共用）
type JobSnapshot = { found: boolean; job?: JobView }
const applySnapshot = (r: JobSnapshot) => {
  if (!r?.found || !r.job) return
  const job = r.job
  if (!outStartedAt.value && job.startedAt) outStartedAt.value = new Date(job.startedAt).getTime() || Date.now()
  const start: number = job.start ?? 0
  const lines: string[] = job.lines || []
  for (let i = 0; i < lines.length; i++) {
    const idx = start + i
    if (idx < outNext) continue
    if (idx > outNext) outText.value += t('apps.job.trimmed', { n: idx - outNext }) + '\n'
    outText.value += lines[i] + '\n'
    outNext = idx + 1
  }
  if (job.status === 'success' || job.status === 'error') markFinished(job.status, job.error || '', job.endedAt ?? null)
}

let outPolling = false
const pollOnce = async () => {
  if (!pageVisible.value || outPolling || outStatus.value !== 'running' || outJobProjectId.value == null) return
  outPolling = true
  try {
    applySnapshot(await getQuiet(`/api/compose/${outJobProjectId.value}/job`, { since: outNext, file: outJobFile.value }))
  } catch { /* 下轮重试 */ } finally { outPolling = false }
}

const markFinished = (status: 'success' | 'error', error: string, endedAt: string | null) => {
  if (outStatus.value !== 'running') return
  outStatus.value = status
  outError.value = error
  outEndedAt.value = endedAt ? new Date(endedAt).getTime() : Date.now()
  stopOutWatch()
  if (status === 'success') message.success(t('apps.job.successToast', { title: outTitle.value, seconds: outElapsed.value }))
  else message.error(t('apps.job.errorToast', { title: outTitle.value, error: outError.value || t('apps.job.checkOutput') }))
  if (pageVisible.value && tab.value === 'compose') void rescanAfterChange()
}

// 订阅 WS 实时帧 + 引导快照 + 3s 轮询兜底（WS 断连丢帧/终帧丢失时由快照补齐）
const trackRunningJob = (projectId: number, file: string) => {
  outJobProjectId.value = projectId
  outJobFile.value = file || ''
  // POST 或恢复快照可能晚于切页返回。仅保留任务标识，回到页面再续接。
  if (!pageVisible.value || outPollTimer) return
  const topic = file ? `compose-act-${projectId}-${file}` : `compose-act-${projectId}`
  type JobEvent = { type: 'log'; idx: number; line: string } | { type: 'done'; ok: boolean; error?: string }
  outStopWs = wsTopic<JobEvent>(topic, m => {
    if (outStatus.value !== 'running') return
    if (m.type === 'log') {
      if (m.idx === outNext) { outText.value += m.line + '\n'; outNext++ }
      else if (m.idx > outNext) pollOnce() // 漏帧：立即定向补拉
    } else if (m.type === 'done') {
      markFinished(m.ok ? 'success' : 'error', m.error || '', null)
    }
  })
  outElapsedTimer = setInterval(() => { nowTick.value++ }, 1000)
  outPollTimer = setInterval(pollOnce, 3000)
  pollOnce()
}

// 手动终止任务：后端发 cancel 终止 docker compose 进程，任务的终帧仍由 WS/snapshot 下发
const stopOutJob = async () => {
  if (outStatus.value !== 'running' || outJobProjectId.value == null) return
  outStopping.value = true
  try {
    await post(`/api/compose/${outJobProjectId.value}/stop`, { file: outJobFile.value })
  } catch { /* 拦截器已提示；任务可能刚好自己结束 */ }
  // 进程被杀后还需等输出管道排空、终帧到达，故不在响应里直接改状态
  setTimeout(() => { outStopping.value = false }, 3000)
}

const projAction = async (action: string) => {
  if (!selected.value?.id) { message.warning(t('apps.projects.notImported')); return }
  if (projBusy.value) { outOpen.value = true; return }
  const projectId = selected.value.id
  const file = curActionFile.value
  const fileLabel = curFile.value && curFile.value !== primaryFile.value ? ' · ' + curFile.value : ''
  // 乐观开窗：POST 立即返回 jobId，输出随后经 WS 实时推送
  stopOutWatch()
  outText.value = ''
  outNext = 0
  outStartedAt.value = 0
  outEndedAt.value = 0
  outError.value = ''
  outStatus.value = 'running'
  outTitle.value = `${selected.value.name}${fileLabel} · ${action}`
  outOpen.value = true
  outAutoScroll = true
  outStopping.value = false
  outJobProjectId.value = null // 启动确认前切回页面，不能续接上一条任务
  try {
    await post(`/api/compose/${projectId}/action`, { action, file })
  } catch {
    outOpen.value = false // 启动失败（拦截器已提示），收起空窗
    outStatus.value = 'idle'
    return
  }
  trackRunningJob(projectId, file)
}

// 页面刷新/切换项目后恢复仍在执行的任务视图（快照发现 running 即接管）
const resumeOutJob = async (projectId: number, projectName: string, file: string) => {
  const canResume = () => outStatus.value !== 'running' && selected.value?.id === projectId && activeFile.value === file
  if (!canResume()) return
  const af = file && file !== primaryFile.value ? file : ''
  let r: JobSnapshot
  try { r = await getQuiet(`/api/compose/${projectId}/job`, { since: 0, file: af }) } catch { return }
  if (!canResume() || !r?.found || r.job?.status !== 'running') return
  stopOutWatch()
  outText.value = ''
  outNext = 0
  outStartedAt.value = 0
  outEndedAt.value = 0
  outError.value = ''
  outStatus.value = 'running'
  outTitle.value = `${projectName || r.job.project}${af ? ' · ' + af : ''} · ${r.job.action}`
  outOpen.value = true
  outAutoScroll = true
  outStopping.value = false
  trackRunningJob(projectId, af)
}

// 自动滚动到底部；用户上滑离开底部（>40px）即暂停，回到底部自动恢复
watch(outText, () => {
  if (!outOpen.value || !outAutoScroll) return
  nextTick(() => { const el = outBox.value; if (el) el.scrollTop = el.scrollHeight })
})
const onOutScroll = () => {
  const el = outBox.value
  if (!el) return
  outAutoScroll = el.scrollHeight - el.scrollTop - el.clientHeight < 40
}
const refreshProj = async () => {
  if (!selected.value) return
  const res = await post<{ message: string; error?: string }>(`/api/compose/${selected.value.id}/refresh`, {})
  if (res.error) message.error(res.error); else message.success(res.message || t('apps.projects.refreshed'))
  void rescanAfterChange()
}
const showDecl = async () => {
  if (!selected.value) return
  const d = await get<{ content: string }>(`/api/compose/${selected.value.id}/decl`)
  declContent.value = d.content
  declOpen.value = true
}
const syncDecl = async () => {
  if (!selected.value) return
  const res = await post<{ message: string; error?: string; orphans?: string[] | null }>(`/api/compose/${selected.value.id}/sync-decl`, {})
  if (res.error) { message.error(res.error); return }
  message.success(res.message)
  if (res.orphans?.length) message.warning(t('apps.projects.orphanSites', { sites: res.orphans.join(t('apps.joiner')) }))
  void rescanAfterChange()
}
const writeDecl = async () => {
  if (!selected.value) return
  await post(`/api/compose/${selected.value.id}/write-decl`, {})
  message.success(t('apps.decl.written'))
  void rescanAfterChange()
}
// 应用运维状态：正常/停用。停用只做状态标记（不碰容器/配置），也不影响网站状态通知。
const setProjDisabled = async (p: ProjectInfo, value: boolean) => {
  await post(`/api/compose/${p.id}/disabled`, { value })
  message.success(value ? t('apps.projects.disabledMarked') : t('apps.projects.enabledRestored'))
  await rescanAfterChange()
}
const toggleProjDisabled = () => {
  const p = selected.value
  if (!p?.id) { message.warning(t('apps.projects.notRegistered')); return }
  if (p.disabled) { void setProjDisabled(p, false); return }
  Modal.confirm({
    title: t('apps.projects.markDisabledTitle', { name: p.name }),
    content: t('apps.projects.markDisabledContent'),
    okText: t('apps.projects.markDisabledAction'),
    cancelText: t('common.cancel'),
    async onOk() { await setProjDisabled(p, true) },
  })
}

// 「一切安好？」：确认后检查每个应用自己的容器，按容器是否全部停止批量修正停用标记——
// 没有运行中的容器（含没有容器）→ 停用；有容器运行 → 正常。只改状态标记，不影响通知。
const allGoodBusy = ref(false)
const allGoodOpen = ref(false)
type ReconcileResult = AllGoodResult & { message: string }
const allGoodResult = ref<ReconcileResult>()
const allGoodCols = computed(() => [
  { title: t('apps.allGood.colApp'), dataIndex: 'name', key: 'name' },
  { title: t('apps.allGood.colContainers'), key: 'containers', width: 150 },
  { title: t('apps.allGood.colChange'), key: 'change', width: 170 },
])
// 后端用「正常 / 停用」回传状态名，展示层按当前语言映射
const allGoodStatusLabel = (status: string) =>
  status === '正常' ? t('apps.status.online') : t('apps.status.disabled')
const runAllGood = async () => {
  allGoodBusy.value = true
  try {
    const res = await post<ReconcileResult>('/api/compose/all-good', {})
    allGoodResult.value = res
    await rescanAfterChange()
    if (res?.changes?.length) {
      allGoodOpen.value = true
    } else {
      message.success(res?.message || t('apps.allGood.noChangesToast'))
    }
  } finally {
    allGoodBusy.value = false
  }
}
const declareAllGood = () => {
  if (allGoodBusy.value) return
  Modal.confirm({
    title: t('apps.allGood.confirmTitle'),
    content: t('apps.allGood.confirmContent'),
    okText: t('apps.allGood.start'),
    cancelText: t('common.cancel'),
    async onOk() { await runAllGood() },
  })
}
// 删除项目：解除导入并从列表移除（关联网站 + zjpanel.json 一并删除），目录与容器保持原样。
// 破坏性操作走二次确认；确认文案写清「不动容器/目录」，可经「已删除」恢复。
const removeProj = () => {
  const p = selected.value
  if (!p?.id) { message.warning(t('apps.projects.notRegistered')); return }
  const count = siteCount(p)
  const parts: string[] = []
  if (count) parts.push(t('apps.projects.deleteSites', { n: count }))
  parts.push(t('apps.projects.deleteFromList'))
  Modal.confirm({
    title: t('apps.projects.deleteTitle', { name: p.name }),
    content: t('apps.projects.deleteContent', { parts: parts.join(t('apps.joiner')) })
      + (p.hasDecl ? t('apps.projects.deleteContentDecl') : '')
      + t('apps.projects.deleteContentRestore'),
    okText: t('common.delete'),
    okType: 'danger',
    cancelText: t('common.cancel'),
    async onOk() {
      const res = await del<{ message?: string }>(`/api/compose/${p.id}`)
      message.success(res?.message || t('apps.deleted'))
      orphanList.value = []
      await rescanAfterChange()
    },
  })
}
const restoreProj = async (p: { id: number }) => {
  try {
    await post(`/api/compose/${p.id}/restore`, {})
    message.success(t('apps.hidden.restored'))
    hiddenOpen.value = false
    await rescanAfterChange()
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}

// ---- 添加网站：新建 / 关联已有网站 ----
const addMode = ref<'new' | 'adopt'>('new')
const adoptLoading = ref(false)
type Adoptable = { sites: AdoptCandidate[] | null; ports: PortSuggestion[] | null }
type AdoptResult = { message: string; adopted: number; skipped: string[] | null }
const adoptList = ref<AdoptCandidate[]>([])
const adoptSelected = ref<number[]>([])
const adoptFile = ref('')
const adoptCols = computed(() => [
  { title: t('apps.fields.domain'), key: 'domain' },
  { title: t('apps.fields.target'), key: 'target', width: 200 },
  { title: 'SSL', key: 'ssl', width: 80 },
])
// 端口建议（新建网站页签顶部）：还没有网站指向的发布端口
const portSuggestions = ref<PortSuggestion[]>([])
const uncoveredPorts = computed(() => portSuggestions.value.filter(p => !p.siteCount))
// 点选端口建议：带文件/服务/端口填入新建表单（切文件会重置服务与端口，故最后再设）
const pickPort = (p: PortSuggestion) => {
  if (p.file && projFiles.value.some(f => f.file === p.file) && addForm.value.file !== p.file) {
    addForm.value.file = p.file
    onAddFileChange()
  }
  if (p.service && serviceOpts.value.some(o => o.value === p.service)) {
    addForm.value.service = p.service
  }
  if (portOpts.value.some(o => o.value === p.hostPort)) addForm.value.port = p.hostPort
}
const adoptSuspectedCount = computed(() => adoptList.value.filter(s => s.suspected).length)
// 疑似可关联提示（项目卡片/网站区角标）：按项目缓存，选中项目时刷新，Docker 不可用等失败静默
const adoptHintMap = ref<Record<number, number>>({})
const adoptHint = computed(() => {
  const n = selected.value?.id ? adoptHintMap.value[selected.value.id] : 0
  return n ? String(n) : ''
})
const refreshAdoptHint = async (projectId: number) => {
  try {
    const r = await getQuiet<Adoptable>(`/api/compose/${projectId}/adoptable`)
    const n = (r?.sites || []).filter(s => s.suspected).length
    adoptHintMap.value = { ...adoptHintMap.value, [projectId]: n }
  } catch { /* 静默：只是提示，不影响主流程 */ }
}
const adoptTabTitle = computed(() => adoptSuspectedCount.value
  ? t('apps.adopt.tabWithSuspected', { n: adoptSuspectedCount.value })
  : t('apps.adopt.tab'))
let adoptRequest = 0
const loadAdoptable = async () => {
  if (!selected.value?.id || adoptLoading.value) return
  const projectId = selected.value.id
  const request = ++adoptRequest
  adoptLoading.value = true
  try {
    const r = await get<Adoptable>(`/api/compose/${projectId}/adoptable`)
    if (request !== adoptRequest || selected.value?.id !== projectId) return
    adoptList.value = r?.sites || []
    portSuggestions.value = r?.ports || []
    // 默认勾选疑似项，用户可直接点「关联所选」
    adoptSelected.value = adoptList.value.filter(s => s.suspected).map(s => s.siteId)
  } catch { /* 拦截器提示 */ } finally {
    if (request === adoptRequest) adoptLoading.value = false
  }
}
const onAdoptSelect = (keys: (string | number)[]) => { adoptSelected.value = keys.map(Number) }
const doAdopt = async () => {
  if (!selected.value) return
  if (!adoptSelected.value.length) return
  const r = await post<AdoptResult>(`/api/compose/${selected.value.id}/adopt`, {
    siteIds: adoptSelected.value, file: projFiles.value.length > 1 ? adoptFile.value : '',
  })
  message.success(r?.message || t('apps.adopt.success'))
  if (r?.skipped?.length) message.warning(t('apps.adopt.skipped', { sites: r.skipped.join(t('apps.joiner')) }))
  addOpen.value = false
  void rescanAfterChange()
  if (selected.value?.id) void refreshAdoptHint(selected.value.id)
}

// 快速添加（疑似有 N 个）：把面板里疑似属于本项目、但还没有应用归属的网站一次性挂过来，
// 不打开弹窗、不用逐个勾选。仍走 adoptable → adopt 两步，保持与弹窗里的关联逻辑一致。
const quickAdopting = ref(false)
const quickAdopt = async () => {
  if (!selected.value?.id) return
  const projectId = selected.value.id
  const file = projFiles.value.length > 1 ? curFile.value : ''
  quickAdopting.value = true
  try {
    const r = await get<Adoptable>(`/api/compose/${projectId}/adoptable`)
    const suspects = (r?.sites || []).filter(s => s.suspected)
    const ids = suspects.map(s => s.siteId)
    if (!ids.length) {
      message.info(t('apps.adopt.noSuspected'))
      await refreshAdoptHint(projectId)
      return
    }
    // 多 compose 文件的项目：归属写进「该网站端口所在文件」更合理，但 adopt 接口一次只能指定一个文件。
    // 这里按当前选中文件写入（与网站卡片上下文一致），跳过的部分会由后端在 skipped 里返回。
    const res = await post<AdoptResult>(`/api/compose/${projectId}/adopt`, {
      siteIds: ids, file,
    })
    const adopted = Number(res?.adopted) || 0
    message.success(res?.message || t('apps.adopt.quickSuccess', { n: adopted }))
    if (res?.skipped?.length) message.warning(t('apps.adopt.skipped', { sites: res.skipped.join(t('apps.joiner')) }))
    void rescanAfterChange()
    await refreshAdoptHint(projectId)
  } catch { /* 拦截器提示 */ } finally {
    quickAdopting.value = false
  }
}

const openAddSite = () => {
  addForm.value = {
    file: curFile.value, service: serviceOpts.value[0]?.value, port: firstPort.value, domain: '', ssl: false,
  }
  addMode.value = 'new'
  adoptFile.value = curFile.value
  // 重开弹窗时使上一次的预取失效，即便前后选的是同一个项目。
  adoptRequest++
  adoptLoading.value = false
  adoptList.value = []
  portSuggestions.value = []
  adoptSelected.value = []
  addOpen.value = true
  if (selected.value?.id) void loadAdoptable() // 预取候选，切页签时不用等
}
// 添加网站弹窗里切换 compose 文件：服务/端口选项跟着换
const onAddFileChange = () => {
  activeFile.value = addForm.value.file ?? ''
  addForm.value.service = serviceOpts.value[0]?.value
  addForm.value.port = firstPort.value
}
// 切到「关联已有网站」时若候选为空（首次打开失败或已关联过）再拉一次
watch(addMode, (m) => { if (m === 'adopt' && !adoptList.value.length && selected.value?.id) void loadAdoptable() })

const doAddSite = async () => {
  if (!selected.value) return
  await post('/api/compose/import', {
    dir: selected.value.dir, file: addForm.value.file, service: addForm.value.service,
    port: addForm.value.port, domain: addForm.value.domain, ssl: addForm.value.ssl,
  })
  message.success(t('apps.addSite.success'))
  addOpen.value = false
  void rescanAfterChange()
  if (selected.value?.id) void refreshAdoptHint(selected.value.id)
}

// 切回 Compose 需要重新对齐项目与网站；普通周期只更新运行信息，不触发目录扫描。
const pageVisible = usePolling(() => scanPromise ?? Promise.all([containerList.refresh(), stats.refresh()]), 10000, {
  immediate: false, enabled: () => tab.value === 'compose',
})
// 先启动扫描，使同一轮恢复的运行时刷新能复用 scanPromise。短暂切窗不扫描目录。
let needsScan = true
onDeactivated(() => { needsScan = true })
watch([pageVisible, tab], ([visible, key]) => {
  if (key !== 'compose') needsScan = true
  else if (visible && needsScan) {
    needsScan = false
    void scan()
  }
}, { immediate: true, flush: 'sync' })

// 只暂停观察，后台任务不断，切回时按行号续接。
watch(pageVisible, (visible, _, cleanup) => {
  if (!visible) return
  if (outStatus.value === 'running' && outJobProjectId.value != null) {
    trackRunningJob(outJobProjectId.value, outJobFile.value)
  }
  cleanup(stopOutWatch)
}, { immediate: true })
</script>

<style scoped>
.toolbar { display: flex; flex-wrap: wrap; align-items: center; gap: 12px; margin-bottom: 14px; }
.dim { color: var(--color-slate); font-size: 12px; }
.detail-col { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; }
.detail-col :deep(h2), .proj-name, .detail-col :deep(.ant-tag) { overflow-wrap: anywhere; white-space: normal; }
.detail-col :deep(.ant-space-item) { min-width: 0; max-width: 100%; }
.file-tabs :deep(.ant-radio-button-wrapper) { max-width: 100%; height: auto; overflow-wrap: anywhere; }
.toolbar-hint { color: var(--color-slate); font-size: 15px; cursor: help; }
.toolbar-hint:hover { color: var(--color-corporate-blue); }
.toolbar-hint-tip code { background: rgba(255, 255, 255, .14); padding: 0 3px; border-radius: 3px; font-size: 12px; }
.proj-card { border: 1px solid var(--border-card); border-radius: 8px; padding: 12px; margin-bottom: 10px; cursor: pointer; transition: all var(--motion-fast); }
.proj-card.active { border-color: var(--color-corporate-blue); background: var(--bg-selected); }
.proj-card.disabled .proj-name { color: var(--text-secondary); }
/* 桌面端：左右两栏各自独立滚动（左列表/右详情最大高度 = 视口 - 页头/工具条占用） */
@media (min-width: 768px) {
  .apps-layout { align-items: flex-start; }
  .proj-col, .detail-col {
    max-height: calc(100vh - 230px);
    overflow-y: auto;
    padding-right: 4px;
  }
  .proj-col::-webkit-scrollbar, .detail-col::-webkit-scrollbar { width: 6px; }
  .proj-col::-webkit-scrollbar-thumb, .detail-col::-webkit-scrollbar-thumb {
    background: rgba(128,128,128,.3); border-radius: 3px;
  }
  .proj-col::-webkit-scrollbar-thumb:hover, .detail-col::-webkit-scrollbar-thumb:hover { background: rgba(128,128,128,.5); }
}
.proj-name { font-weight: 600; font-size: 14px; }
.proj-res { margin-top: 4px; font-size: 12px; color: var(--status-ok); }
.dim-res { color: var(--color-slate); }
.proj-sub { font-size: 12px; color: var(--color-slate); margin: 4px 0; }
.proj-dir { font-size: 11px; color: var(--color-slate); word-break: break-all; }
/* 二级 compose 文件：默认收纳，点开逐行列出 */
.proj-files { margin: 2px 0 4px; }
.proj-files-toggle { display: inline-flex; align-items: center; gap: 4px; font-size: 12px; color: var(--color-slate); cursor: pointer; user-select: none; }
.proj-files-toggle:hover { color: var(--color-corporate-blue); }
.proj-file-list { margin: 4px 0 2px 14px; border-left: 1px solid var(--border-card); padding-left: 8px; }
.proj-file-item { display: flex; align-items: center; gap: 8px; padding: 3px 6px; border-radius: 4px; cursor: pointer; transition: background var(--motion-fast); }
.proj-file-item:hover { background: var(--bg-selected); }
.proj-file-item.active { background: var(--bg-selected); color: var(--color-corporate-blue); }
.proj-file-name { font-size: 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.proj-file-meta { margin-left: auto; font-size: 11px; color: var(--color-slate); font-variant-numeric: tabular-nums; }
/* 详情区一级/二级文件切换 */
.file-tabs { display: flex; align-items: center; gap: 10px; margin-bottom: 10px; flex-wrap: wrap; }
.file-role { margin-left: 4px; opacity: .65; font-size: 11px; }
.domain-caret { font-size: 10px; margin-right: 6px; color: var(--color-slate); display: inline-block; transition: transform var(--motion-fast); }
.domain-caret.open { transform: rotate(90deg); }
/* 「关联已有网站」候选表：疑似判定理由小字 */
.adopt-reason { margin-top: 2px; line-height: 16px; }
.adopt-file { display: flex; align-items: center; gap: 8px; margin-top: 12px; }
/* 新建网站页签的端口建议条 */
.port-hints { margin-bottom: 12px; padding: 8px 10px; border: 1px dashed var(--border-card); border-radius: 8px; }
.decl, .runlog { max-height: 440px; overflow: auto; background: var(--surface-card); color: var(--color-ink); padding: 12px; font-size: 12px; white-space: pre-wrap; border: 1px solid var(--border-card); border-radius: 8px; font-family: ui-monospace, Consolas, monospace; }
.dir-list { max-height: 300px; overflow: auto; border: 1px solid var(--border-card); border-radius: 8px; }
.dir-item { display: flex; align-items: center; padding: 9px 14px; cursor: pointer; border-bottom: 1px solid var(--border-card); }
.dir-item:hover { background: var(--bg-selected); }
/* 移动端：项目列表压缩成横向滑动的卡片带，详情占满宽度（上下布局，不出横向溢出） */
@media (max-width: 767px) {
  .apps-page :deep(.ant-card-body) { padding-inline: 10px; }
  .apps-layout { display: block; }
  .proj-col { width: 100%; max-width: 100%; display: flex; gap: 8px; overflow-x: auto; padding-bottom: 6px; }
  .proj-col .proj-card { flex: 0 0 74%; max-width: 74%; margin-bottom: 0; }
  .proj-col .ant-empty { flex: 0 0 100%; }
  .detail-col { width: 100%; max-width: 100%; margin-top: 10px; }
}
</style>
