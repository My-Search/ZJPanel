<template>
  <a-card size="small">
    <a-spin :spinning="scanning" size="small">
    <a-tabs v-model:activeKey="tab">
      <!-- ============ Compose 应用（主视图） ============ -->
      <a-tab-pane key="compose" tab="Compose 应用">
        <div class="toolbar">
          <a-button type="primary" @click="openImport"><PlusOutlined /> 通过 docker-compose.yml 文件导入</a-button>
          <a-button @click="scan"><SyncOutlined /> 重新扫描</a-button>
          <a-tooltip title="现场探测全部网站：所有网站都不可用的应用标记停用，有网站可用的应用恢复正常（需确认）">
            <a-button :loading="allGoodBusy" @click="declareAllGood"><CheckCircleOutlined /> 一切安好？</a-button>
          </a-tooltip>
          <a-button v-if="hiddenList.length" type="link" size="small" @click="hiddenOpen = true">已删除 {{ hiddenList.length }}</a-button>
          <a-tooltip placement="topRight" :overlay-style="{ maxWidth: '560px' }">
            <template #title>
              <div class="toolbar-hint-tip">
                宿主机目录经挂载映射进容器（默认 <code>/opt:/opt</code>），在向导中选择含 compose 文件（<code>docker-compose.yml</code> 或 <code>docker-compose.&lt;name&gt;.yml</code>）的目录导入；
                每个项目一个/多个网站，站点声明写入目录下 <code>zjpanel.json</code>（导入时优先读取，面板变化自动写回，可迁移恢复）
              </div>
            </template>
            <QuestionCircleOutlined class="toolbar-hint" />
          </a-tooltip>
        </div>

        <a-row :gutter="12" class="apps-layout">
          <!-- 项目列表 -->
          <a-col :span="7" class="proj-col">
            <a-empty v-if="!projects.length" description="未发现 compose 项目" />
            <div v-for="p in sortedProjects" :key="p.dir || p.id" class="proj-card" :class="{ active: selected?.dir === p.dir, disabled: p.disabled }" @click="select(p)">
              <div class="proj-name">
                {{ p.name }}
                <a-tag v-if="p.hasDecl" color="purple">声明</a-tag>
                <a-tag v-if="p.disabled" color="default">已停用</a-tag>
              </div>
              <div class="proj-sub" v-if="p.disabled">人工停用 · {{ siteCount(p) }} 网站（掉线不告警）{{ p.imported ? ' · 已导入' : '' }}</div>
              <div class="proj-sub" v-else>{{ runningCount(p) }}/{{ serviceTotal(p) }} 服务运行 · {{ siteCount(p) }} 网站 {{ p.imported ? '· 已导入' : '' }}</div>
              <div class="proj-res" v-if="projCpu(p) !== null">CPU {{ projCpu(p) }}% · 内存 {{ projMem(p) }}</div>
              <div class="proj-res dim-res" v-else-if="runningCount(p) === 0 && !p.disabled">未运行 · 点「up」启动</div>
              <!-- 同目录其它 compose 文件（二级）：默认收纳，点开逐个列出，点击切到该文件 -->
              <div v-if="(p.files?.length || 0) > 1" class="proj-files">
                <div class="proj-files-toggle" @click.stop="toggleFiles(p)">
                  <CaretRightOutlined class="domain-caret" :class="{ open: filesOpen(p) }" />
                  {{ p.files.length - 1 }} 个二级文件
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
              <a-card size="small" :title="'项目：' + selected.name" style="margin-bottom: 12px">
                <template #extra>
                  <a-space>
                    <a-tag v-if="selected.disabled" color="default" title="人工停用：关联网站掉线不告警，安全中心不计入">已停用</a-tag>
                    <a-button size="small" type="primary" ghost :disabled="projBusy" @click="projAction('up')">up</a-button>
                    <a-button size="small" :disabled="projBusy" @click="projAction('down')">down</a-button>
                    <a-button size="small" :disabled="projBusy" @click="projAction('restart')">restart</a-button>
                    <a-dropdown>
                      <a-button size="small">更多 <DownOutlined /></a-button>
                      <template #overlay>
                        <a-menu>
                          <a-menu-item key="refresh" @click="refreshProj">刷新服务解析</a-menu-item>
                          <a-menu-item key="decl" @click="showDecl">查看 zjpanel.json</a-menu-item>
                          <a-menu-item key="sync" @click="syncDecl">按声明同步站点</a-menu-item>
                          <a-menu-item key="write" @click="writeDecl">立即写出声明文件</a-menu-item>
                          <a-menu-divider />
                          <a-menu-item key="status" @click="toggleProjDisabled">
                            {{ selected.disabled ? '恢复正常（重新告警）' : '标记停用（站点掉线不告警）' }}
                          </a-menu-item>
                          <a-menu-item key="delete" danger :disabled="projAnyBusy" @click="removeProj">删除</a-menu-item>
                        </a-menu>
                      </template>
                    </a-dropdown>
                  </a-space>
                </template>
                <!-- 一级/二级文件切换：同目录多份 compose 文件时出现，二级与一级共用下方站点/声明 -->
                <div v-if="projFiles.length > 1" class="file-tabs">
                  <span class="dim">compose 文件</span>
                  <a-radio-group v-model:value="activeFile" size="small" button-style="solid">
                    <a-radio-button v-for="f in projFiles" :key="f.file" :value="f.file">
                      {{ f.file }}<span v-if="f.primary" class="file-role">一级</span>
                    </a-radio-button>
                  </a-radio-group>
                </div>
                <a-space wrap>
                  <a-tag v-for="sv in curServices" :key="sv.name" color="blue">
                    {{ sv.name }}{{ sv.ports?.length ? ' · ' + sv.ports.join(', ') : '' }}
                  </a-tag>
                </a-space>
              </a-card>

              <!-- 关联网站 -->
              <a-card size="small" :title="projFiles.length > 1 ? `网站 · ${curFile}` : '网站'" style="margin-bottom: 12px">
                <template #extra>
                  <a-space :size="6">
                    <!-- 疑似项一键关联：不再只是提示角标，直接作为按钮把疑似网站全部挂到本项目 -->
                    <a-button v-if="adoptHint" size="small" :loading="quickAdopting" @click="quickAdopt">
                      快速添加（疑似有 {{ adoptHint }} 个）
                    </a-button>
                    <a-button size="small" type="primary" @click="openAddSite"><PlusOutlined /> 添加网站</a-button>
                  </a-space>
                </template>
                <a-alert v-if="orphanList.length" type="warning" show-icon style="margin-bottom: 8px"
                  :message="`面板存在但声明文件未包含：${orphanList.join('、')}（点击「按声明同步」或「立即写出声明文件」可修复）`" />
                <a-table :data-source="projSites" :columns="siteCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 990 }"
                  :expanded-row-keys="expandedKeys" :show-expand-column="false" :expand-icon="() => null" @expandedRowsChange="onExpandedRowsChange">
                  <template #emptyText>
                    <a-empty :description="selected?.disabled ? '应用已停用：其站点掉线不告警、不计入安全中心（探测仍按常规进行）' : runningCount(selected) === 0 ? '项目未运行，暂无关联网站数据（点上方「up」启动）' : projFiles.length > 1 ? `「${curFile}」还没有关联网站（上方可切换其它文件）` : '该项目还没有关联网站'" style="margin: 24px 0" />
                  </template>
                  <!-- 行内展开：该网站最近请求树（最近 24 小时，数据懒加载 + 30s 静默刷新） -->
                  <template #expandedRowRender="{ record }">
                    <div v-if="!reqSummary" style="padding: 4px 0"><a-spin size="small" /></div>
                    <div v-else-if="!siteReqTree(record.domain).length" class="dim" style="padding: 2px 0">最近 24 小时暂无请求</div>
                    <template v-else>
                      <div class="dim" style="margin-bottom: 6px">
                        最近 24 小时 · {{ siteReq(record.domain).count }} 次请求 · {{ siteReq(record.domain).pathCount }} 种路径 · {{ fmtBytes(siteReq(record.domain).bytes) }}
                      </div>
                      <a-tree :tree-data="siteReqTree(record.domain)" block-node :selectable="false" :height="260" />
                    </template>
                  </template>
                  <template #bodyCell="{ column, record }">
                    <template v-if="column.key === 'domain'">
                      <!-- 域名可点击展开该网站最近请求树；行首自带展开图标已隐藏（expand-icon 置空），
                           仅域名前保留小箭头，域名保持文本色；打开网站走右侧独立外链图标，避免歧义 -->
                      <span class="domain-toggle"
                        :title="expandedKeys.includes(record.id) ? '点击收起最近请求' : '点击展开最近 24 小时请求'"
                        @click="toggleSiteReq(record)">
                        <CaretRightOutlined class="domain-caret" :class="{ open: expandedKeys.includes(record.id) }" />
                        {{ record.domain }}
                      </span>
                      <a-tooltip title="新标签打开网站">
                        <span class="site-open" @click.stop="openSite(record)">
                          <svg viewBox="0 0 1024 1024" xmlns="http://www.w3.org/2000/svg" aria-label="打开网站">
                            <path d="M398.912 106.688c15.36 0 27.776 12.416 27.776 27.712v29.888c0 15.296-12.416 27.712-27.776 27.712H170.688v661.312H832V625.088c0-15.36 12.416-27.776 27.712-27.776H889.6c15.36 0 27.712 12.416 27.712 27.776V896c0 22.464-17.408 40.96-39.488 42.56l-3.2 0.128H128A42.688 42.688 0 0 1 85.44 899.2l-0.128-3.2V149.312c0-22.464 17.408-40.96 39.488-42.56l3.2-0.064h270.912z m475.776 0c22.464 0 40.96 17.408 42.56 39.488l0.064 3.2v249.6c0 15.296-12.416 27.712-27.712 27.712h-29.888A27.712 27.712 0 0 1 832 398.912v-146.56L539.968 544.32a27.712 27.712 0 0 1-39.232 0l-21.12-21.12a27.712 27.712 0 0 1 0-39.232L771.584 192h-146.56a27.712 27.712 0 0 1-27.712-27.712V134.4c0-15.36 12.416-27.712 27.776-27.712h249.6z" />
                          </svg>
                        </span>
                      </a-tooltip>
                    </template>
                    <template v-else-if="column.key === 'ssl'">
                      <a-tag v-if="record.ssl" color="green">HTTPS</a-tag><a-tag v-else>HTTP</a-tag>
                    </template>
                    <template v-else-if="column.key === 'maint'">
                      <a-tag v-if="record.disabled" color="default">应用停用</a-tag>
                      <a-tag v-else-if="record.maintenance" color="orange">维护中</a-tag>
                      <a-tag v-else color="blue">运行</a-tag>
                    </template>
                    <template v-else-if="column.key === 'check'">
                      <template v-if="record.check">
                        <a-tag v-if="record.disabled && record.check.status !== 'online'" color="default">不告警</a-tag>
                        <a-tag v-else :color="record.check.status === 'online' ? 'green' : record.check.status === 'offline' ? 'red' : 'orange'">
                          {{ record.check.status === 'online' ? '正常' : record.check.status === 'offline' ? '离线' : '异常' }}
                        </a-tag>
                        <span v-if="record.check.status === 'online'" class="dim">{{ record.check.latencyMs }}ms</span>
                      </template>
                      <span v-else class="dim">-</span>
                    </template>
                    <template v-else-if="column.key === 'action'">
                      <!-- 与「全部网站」页同一套操作 + 取消关联，由 SiteActions 组件提供 -->
                      <SiteActions :site="record" :compose-project-id="selected.id" @changed="scan" />
                    </template>
                  </template>
                </a-table>
              </a-card>

              <!-- 项目容器 -->
              <a-card size="small" :title="projFiles.length > 1 ? `容器 · ${curFile}` : '容器'">
                <a-table :data-source="projContainers" :columns="containerCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 1080 }">
                  <template #emptyText>
                    <a-empty :description="runningCount(selected) === 0 ? '项目未启动（点上方「up」启动 compose 服务）' : projFiles.length > 1 ? `「${curFile}」未找到对应容器（上方可切换其它文件）` : '未找到带该项目标签的容器'" style="margin: 24px 0" />
                  </template>
                  <template #bodyCell="{ column, record }">
                    <template v-if="column.key === 'name'">{{ (record.name || '').replace('/', '') }}</template>
                    <template v-else-if="column.key === 'state'">
                      <a-tag :color="record.state === 'running' ? 'green' : 'red'">{{ record.status }}</a-tag>
                    </template>
                    <template v-else-if="column.key === 'ports'">
                      <div class="ports-cell">
                        <span v-for="p in dockerPortLabels(record.ports)" :key="p.key">{{ p.label }}</span>
                        <span v-if="!record.ports?.length" class="dim">—</span>
                      </div>
                    </template>
                    <template v-else-if="column.key === 'action'">
                      <a-space>
                        <a-button v-if="record.state !== 'running'" size="small" type="primary" ghost @click="cAction(record, 'start')">启动</a-button>
                        <a-button v-else size="small" @click="cAction(record, 'stop')">停止</a-button>
                        <a-button size="small" @click="cAction(record, 'restart')">重启</a-button>
                        <a-button size="small" @click="openLogs(record)">日志</a-button>
                        <a-button size="small" @click="openExec(record)">终端</a-button>
                      </a-space>
                    </template>
                  </template>
                </a-table>
              </a-card>
            </template>
            <a-empty v-else :description="isMobile ? '选择上方项目查看详情' : '选择左侧项目查看详情'" style="margin-top: 60px" />
          </a-col>
        </a-row>
      </a-tab-pane>

      <!-- 全部网站 -->
      <a-tab-pane key="sites" tab="全部网站">
        <Sites />
      </a-tab-pane>

      <!-- Docker 全局 -->
      <a-tab-pane key="docker" tab="Docker 全局">
        <DockerPage :active="tab === 'docker'" />
      </a-tab-pane>
    </a-tabs>
    </a-spin>

    <!-- 通过 docker-compose.yml 文件导入（文件夹选择向导） -->
    <a-modal v-model:open="importOpen" title="通过 docker-compose.yml 文件导入" :width="680" :footer="null">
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
          <div v-if="!browseDirs.length" class="dim" style="padding: 16px; text-align: center">该目录下没有子目录</div>
          <div v-for="d in browseDirs" :key="d.path" class="dir-item" @click="browseDir(d.path)">
            <FolderOutlined style="color: var(--color-corporate-blue)" />
            <span style="margin-left: 8px">{{ d.name }}</span>
            <a-tag v-if="d.hasCompose" color="green" style="margin-left: auto">{{ d.primaryFile || 'compose' }}</a-tag>
          </div>
        </div>
        <div style="margin-top: 12px; display: flex; gap: 8px">
          <a-input v-model:value="manualPath" placeholder="或直接输入目录路径（容器内路径，默认映射 /opt:/opt）" size="small" />
          <a-button size="small" @click="browseDir(manualPath)">前往</a-button>
        </div>
        <div style="margin-top: 14px; text-align: right">
          <a-button type="primary" :disabled="!browseCurrent.hasCompose" @click="pickDir(browseCurrent)">
            导入此目录{{ browseCurrent.name ? `（${browseCurrent.name}）` : '' }}
          </a-button>
        </div>
        <p class="dim" style="margin-top: 8px">
          提示：进入含 compose 文件（docker-compose.yml 或 docker-compose.&lt;name&gt;.yml）的目录后点击「导入此目录」。目录需已挂载进容器——宿主机 /opt 下放置的应用在容器内同为 /opt。
        </p>
      </template>

      <!-- 第二步：选择服务与域名 -->
      <template v-else>
        <!-- 目录里已有 zjpanel.json：删除/迁移后重新导入，可直接按声明恢复全部站点 -->
        <a-alert v-if="declSites.length" type="info" show-icon style="margin-bottom: 14px">
          <template #message>检测到 zjpanel.json：{{ declSites.length }} 个站点声明</template>
          <template #description>
            <div>{{ declSites.map(s => s.domain + (s.file ? `（${s.file}）` : '')).join('、') }}</div>
            <div style="margin-top: 6px">按声明恢复后，域名、反代端口、HTTPS 均以声明为准，无需重新填写；二级文件站点按声明归属恢复。</div>
            <a-button size="small" type="primary" style="margin-top: 8px" :loading="declImporting" @click="doImportDecl">
              按声明恢复（{{ declSites.length }} 个站点）
            </a-button>
          </template>
        </a-alert>
        <a-divider v-if="declSites.length" style="margin: 4px 0 14px">或新增一个站点</a-divider>
        <a-form layout="vertical">
          <a-form-item label="应用目录"><a-input :value="importForm.dir" disabled /></a-form-item>
          <a-form-item v-if="(importForm.files?.length || 0) > 1" label="compose 文件">
            <a-select v-model:value="importForm.file" :options="importFileOpts" @change="onImportFileChange" />
          </a-form-item>
          <a-form-item label="服务">
            <a-select v-model:value="importForm.service" :options="importServiceOpts" @change="importForm.port = firstImportPort" />
          </a-form-item>
          <a-form-item label="反代端口（服务发布到宿主机的端口）">
            <a-select v-model:value="importForm.port" :options="importPortOpts" />
          </a-form-item>
          <a-form-item label="站点域名"><a-input v-model:value="importForm.domain" placeholder="app.example.com" /></a-form-item>
          <a-form-item label="HTTPS"><a-switch v-model:checked="importForm.ssl" /></a-form-item>
        </a-form>
        <div style="text-align: right">
          <a-space>
            <a-button @click="importForm.parsed = false">上一步</a-button>
            <a-button type="primary" @click="doImport">导入</a-button>
          </a-space>
        </div>
      </template>
    </a-modal>

    <!-- 添加网站：新建 / 关联面板里已有的网站。
         「关联已有网站」页签固定 58vh 高度、内容区内部滚动：候选网站多时表格不会把弹框顶出屏幕；
         新建页签内容本来就短，用自适应高度，避免留一大片空白。 -->
    <a-modal v-model:open="addOpen" :title="'添加网站 · ' + (selected?.name || '')" :width="addMode === 'adopt' ? 780 : 520"
      :body-style="{ height: addMode === 'adopt' ? '58vh' : 'auto', overflowY: 'auto', overflowX: 'hidden' }"
      wrap-class-name="add-site-modal"
      :ok-text="addMode === 'adopt' ? `关联所选（${adoptSelected.length}）` : '添加'"
      :ok-button-props="{ disabled: addMode === 'adopt' && !adoptSelected.length }"
      @ok="addMode === 'adopt' ? doAdopt() : doAddSite()">
      <a-tabs v-model:activeKey="addMode" size="small">
        <a-tab-pane key="new" tab="新建网站">
          <!-- 端口建议：本项目已发布到宿主机但还没有网站指向的端口，点一下自动填入表单 -->
          <div v-if="uncoveredPorts.length" class="port-hints">
            <div class="dim" style="margin-bottom: 4px">尚未绑定网站的发布端口（点选自动填入服务/端口）</div>
            <a-space wrap :size="[6, 6]">
              <a-tag v-for="p in uncoveredPorts" :key="p.hostPort + (p.file || '')" color="blue"
                style="cursor: pointer; margin: 0" :title="p.container ? `容器 ${p.container} → ${p.containerPort}` : ''"
                @click="pickPort(p)">
                {{ p.hostPort }}{{ p.service ? ' · ' + p.service : '' }}{{ p.running ? ' · 运行中' : '' }}
              </a-tag>
            </a-space>
          </div>
          <a-form layout="vertical">
            <a-form-item v-if="projFiles.length > 1" label="compose 文件">
              <a-select v-model:value="addForm.file" :options="fileOpts" @change="onAddFileChange" />
            </a-form-item>
            <a-form-item label="服务">
              <a-select v-model:value="addForm.service" :options="serviceOpts" @change="addForm.port = firstPort" />
            </a-form-item>
            <a-form-item label="反代端口（服务发布到宿主机的端口）">
              <a-select v-model:value="addForm.port" :options="portOpts" />
            </a-form-item>
            <a-form-item label="域名"><a-input v-model:value="addForm.domain" placeholder="app.example.com" /></a-form-item>
            <a-form-item label="HTTPS"><a-switch v-model:checked="addForm.ssl" /></a-form-item>
          </a-form>
        </a-tab-pane>
        <a-tab-pane key="adopt" :tab="adoptTabTitle">
          <a-alert type="info" show-icon style="margin-bottom: 10px"
            message="把面板里还没有应用归属的网站直接挂到本项目：只补归属并写回 zjpanel.json，不改反代目标 / SSL / 维护状态"
            description="按反代端口（compose 发布端口 / 运行中容器端口）与静态目录自动判断疑似项，疑似网站排在最前并带「疑似」标记" />
          <a-spin :spinning="adoptLoading" size="small">
            <a-table :data-source="adoptList" :columns="adoptCols" size="small" row-key="siteId" :pagination="false"
              :scroll="{ x: 680 }"
              :row-selection="{ selectedRowKeys: adoptSelected, onChange: onAdoptSelect }">
              <template #emptyText>
                <a-empty description="面板里没有未归属任何应用的网站（可在「全部网站」新建）" style="margin: 20px 0" />
              </template>
              <template #bodyCell="{ column, record }">
                <template v-if="column.key === 'domain'">
                  <a-tag v-if="record.suspected" color="orange" style="margin-right: 6px">疑似</a-tag>
                  <span>{{ record.domain }}</span>
                  <div v-if="record.reasons?.length" class="dim adopt-reason">{{ record.reasons.join('；') }}</div>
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
            <span class="dim">归属到 compose 文件</span>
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
    <a-modal v-model:open="allGoodOpen" title="一切安好 · 应用状态变更" :footer="null" :width="580">
      <a-alert v-if="allGoodResult" type="info" show-icon :message="allGoodResult.message" style="margin-bottom: 12px" />
      <a-table v-if="allGoodResult?.changes?.length" :data-source="allGoodResult.changes" :columns="allGoodCols"
        size="small" row-key="id" :pagination="false">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'change'">
            <a-tag color="default">{{ record.from }}</a-tag>
            <span style="margin: 0 6px">→</span>
            <a-tag :color="record.to === '正常' ? 'green' : 'default'">{{ record.to }}</a-tag>
          </template>
        </template>
      </a-table>
      <a-empty v-else description="本次探测没有应用发生状态变化" style="margin: 16px 0" />
    </a-modal>

    <!-- 已删除的项目（恢复入口） -->
    <a-modal v-model:open="hiddenOpen" title="已删除的项目" :footer="null" :width="660">
      <a-table :data-source="hiddenList" :columns="hiddenCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 560 }">
        <template #emptyText><a-empty description="没有已删除的项目" /></template>
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'action'">
            <a-button size="small" type="primary" ghost :disabled="!record.exists" @click="restoreProj(record)">恢复</a-button>
          </template>
        </template>
      </a-table>
      <p class="dim" style="margin-top: 10px">
        删除只解除面板关联：项目目录、compose 文件、容器与 zjpanel.json 均保留。恢复后回到列表（未导入状态），可点「按声明同步站点」或用导入向导按声明恢复站点。
      </p>
    </a-modal>

    <!-- 操作输出 -->
    <a-modal v-model:open="outOpen" :footer="null" :width="720">
      <template #title>
        <a-space :size="8">
          <span>{{ outTitle }}</span>
          <a-tag v-if="outStatus === 'running'" color="processing" style="margin: 0"><LoadingOutlined spin /> 执行中 · {{ outElapsed }}s</a-tag>
          <a-tag v-else-if="outStatus === 'success'" color="success" style="margin: 0">完成 · {{ outElapsed }}s</a-tag>
          <a-tag v-else-if="outStatus === 'error'" color="error" style="margin: 0">失败 · {{ outElapsed }}s</a-tag>
        </a-space>
      </template>
      <pre ref="outBox" class="runlog" @scroll="onOutScroll">{{ outText || '（等待输出…）' }}</pre>
      <a-alert v-if="outStatus === 'error' && outError" type="error" show-icon style="margin-top: 10px" :message="outError" />
    </a-modal>

    <!-- 容器日志 -->
    <a-modal v-model:open="logsOpen" :title="'日志 · ' + logsName" :footer="null" :width="860">
      <pre class="runlog">{{ logsText }}</pre>
    </a-modal>

    <!-- 容器终端 -->
    <a-modal v-model:open="execOpen" :title="'终端 · ' + execName" :footer="null" :width="860" @cancel="closeExec" @after-close="closeExec">
      <div ref="execBox" class="exec-box" :style="{ background: boxBg() }"></div>
      <StatusStrip :stats="execStats" :unavailable="execStatsUnavailable" container />
    </a-modal>
  </a-card>
</template>

<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, onUnmounted, ref, nextTick, watch } from 'vue'
import { message, Modal } from 'ant-design-vue'
import { get, getQuiet, post, del, fmtBytes, wsTopic } from '../api'
import { useTermTheme } from '../utils/termTheme'
import { wsMessageToText } from '../utils/wsMessage'
import { dockerPortLabels } from '../utils/dockerPorts'
import Sites from './Sites.vue'
import SiteActions from '../components/SiteActions.vue'
import DockerPage from './DockerPage.vue'
import StatusStrip from '../components/StatusStrip.vue'
import { PlusOutlined, SyncOutlined, DownOutlined, FolderOutlined, CaretRightOutlined, LoadingOutlined, CheckCircleOutlined, QuestionCircleOutlined } from '@ant-design/icons-vue'

const { ui, current: termTheme, boxBg } = useTermTheme()
const tab = ref('compose')
const composeRoot = ref('/compose')
const projects = ref<any[]>([])
const sites = ref<any[]>([])
const containers = ref<any[]>([])
const selected = ref<any>(null)
// 当前查看的 compose 文件（一级/二级文件名）：空 = 一级。详情区各区块按它切分。
const activeFile = ref('')
// 左侧卡片「二级文件」展开状态：默认全部收纳，键为项目目录
const filesOpenDirs = ref<Set<string>>(new Set())
const isMobile = ref(window.matchMedia('(max-width: 767px)').matches)
const scanning = ref(true)
// 已从面板删除的项目（hidden）：列表不展示，工具栏「已删除 N」提供恢复入口
const hiddenList = ref<any[]>([])
const hiddenOpen = ref(false)
const hiddenCols = [
  { title: '名称', dataIndex: 'name', key: 'name', width: 160 },
  { title: '目录', dataIndex: 'dir', key: 'dir', ellipsis: true },
  { title: '操作', key: 'action', width: 90 },
]

const addOpen = ref(false)
const addForm = ref<any>({})

// ---- 导入向导（文件夹选择组件） ----
const importOpen = ref(false)
const importForm = ref<any>({})
const browseRoot = ref('/opt')
const browsePath = ref('/opt')
const browseDirs = ref<any[]>([])
const browseError = ref('')
const browseCurrent = ref<any>({})
const manualPath = ref('')
// 导入向导：当前解析出的 compose 文件清单（一级在前），服务/端口选项随所选文件切换
const importFileOpts = computed<any[]>(() =>
  (importForm.value.files || []).map((f: any) => ({ label: f.file + (f.primary ? '（一级）' : ''), value: f.file }))
)
const importFileServices = computed<any[]>(() => {
  const files = importForm.value.files || []
  return (files.find((f: any) => f.file === importForm.value.file) || files[0])?.services || []
})
const importServiceOpts = computed<any[]>(() => importFileServices.value.map((s: any) => ({ label: s.name, value: s.name })))
const importPortOpts = computed<any[]>(() => {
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
    const r = await get<any>('/api/compose/browse', { path })
    browsePath.value = r.path
    browseDirs.value = r.dirs || []
    // 当前目录自身含 compose 文件则可作为导入目标
    browseCurrent.value = r.hasCompose
      ? { name: r.path.split(/[\\/]/).pop(), path: r.path, hasCompose: true }
      : {}
    manualPath.value = r.path
  } catch (e: any) {
    browseError.value = e?.response?.data?.error || '目录读取失败'
  }
}

const pickDir = async (d: any) => {
  if (!d?.path) return
  const r = await get<any>('/api/compose/parse', { dir: d.path })
  const files: any[] = r.files || []
  const primaryFile = r.primaryFile || files[0]?.file || ''
  const first = files.find((f: any) => f.file === primaryFile) || files[0]
  importForm.value = {
    dir: d.path, parsed: true, name: r.name, files, file: primaryFile,
    service: first?.services?.[0]?.name,
    port: first?.services?.[0]?.ports?.[0]?.split(':')[0],
    domain: '', ssl: false, decl: r.decl || null,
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
  message.success('已导入并创建网站（zjpanel.json 已写出）')
  importOpen.value = false
  scan()
}
// 目录里已有 zjpanel.json（删除/迁移后重新导入）：直接按声明恢复全部站点
const declSites = computed<any[]>(() => importForm.value?.decl?.sites || [])
const declImporting = ref(false)
const doImportDecl = async () => {
  declImporting.value = true
  try {
    const r = await post<any>('/api/compose/import-decl', { dir: importForm.value.dir })
    message.success(r?.message || '已按声明恢复')
    importOpen.value = false
    await scan()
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
let outNext = 0 // 已消费的全局行号（后端 \r/\n 切行的单调序号），WS 与快照据此去重
let outStopWs: (() => void) | null = null
let outElapsedTimer: any = null
let outPollTimer: any = null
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

const logsOpen = ref(false)
const logsName = ref('')
const logsText = ref('')
let logsWs: WebSocket | null = null

const execOpen = ref(false)
const execName = ref('')
const execBox = ref<HTMLElement | null>(null)
const execStats = ref<any>(null)
const execStatsUnavailable = ref(false)
let execWs: WebSocket | null = null
let execTerm: any = null
let execFit: any = null
let execStatsTimer: any = null

const siteCols = [
  { title: '域名', dataIndex: 'domain', key: 'domain' },
  { title: '目标', dataIndex: 'upstream', key: 'upstream', width: 160 },
  { title: 'SSL', key: 'ssl', width: 90 },
  { title: '状态', key: 'maint', width: 100 },
  { title: '探测', key: 'check', width: 110 },
  // 操作列容纳全部按钮一行（含「取消关联」），超出视口时整表横向滚动而非折行
  { title: '操作', key: 'action', width: 360 },
]
const containerCols = [
  { title: '名称', key: 'name', width: 200 },
  { title: '镜像', dataIndex: 'image', key: 'image' },
  { title: '状态', key: 'state', width: 150 },
  { title: '端口', key: 'ports', width: 220 },
  { title: '操作', key: 'action', width: 320 },
]

// ---- compose 文件维度：一级（primaryFile）+ 二级变体，详情区按 activeFile 切换 ----
const projFiles = computed<any[]>(() => selected.value?.files || [])
const primaryFile = computed(() => selected.value?.primaryFile || projFiles.value[0]?.file || '')
const curFile = computed(() => activeFile.value || primaryFile.value)
// 任务/主题里的文件标识：一级统一用空串（与后端任务键一致），二级用文件名
const curActionFile = computed(() => (curFile.value && curFile.value !== primaryFile.value ? curFile.value : ''))
const curFileInfo = computed<any>(() =>
  projFiles.value.find((f: any) => f.file === curFile.value) || projFiles.value[0] || null
)
const curServices = computed<any[]>(() => curFileInfo.value?.services || selected.value?.services || [])
const fileOpts = computed<any[]>(() => projFiles.value.map((f: any) => ({ label: f.file + (f.primary ? '（一级）' : ''), value: f.file })))
const filesOpen = (p: any) => filesOpenDirs.value.has(p.dir)
const toggleFiles = (p: any) => {
  const next = new Set(filesOpenDirs.value)
  if (next.has(p.dir)) next.delete(p.dir)
  else next.add(p.dir)
  filesOpenDirs.value = next
}

const serviceOpts = computed(() => curServices.value.map((s: any) => ({ label: s.name, value: s.name })))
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
  return allProjSites.value.filter((s: any) => (s.composeFile || primary) === curFile.value)
})
const siteCount = (p: any) => sites.value.filter(s => s.composeProjectId === p.id).length
// compose 项目 label 一律为目录小写，而面板项目名可能含大写（如 AgentsWorkStudio），统一按小写比对
const sameProject = (a?: string, b?: string) => !!a && !!b && a.toLowerCase() === b.toLowerCase()
// 同目录多文件：变体若自带 name: 会换项目 label，此时按 compose 的 working_dir 标签归回同一应用
const normPath = (v?: string) => String(v || '').replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase()
const sameDir = (a?: string, b?: string) => !!a && !!b && normPath(a) === normPath(b)
const belongsToProject = (c: any, p: any) =>
  sameProject(c.labels?.['com.docker.compose.project'], p?.name) ||
  sameDir(c.labels?.['com.docker.compose.project.working_dir'], p?.dir)
// 容器所属 compose 文件：docker compose 的 config_files 标签记录实际 -f 的绝对路径（单文件）。
// 取最后一段路径的 basename；override 等非执行文件或标签缺失时归到一级。
const containerFile = (c: any) => {
  const raw = c.labels?.['com.docker.compose.project.config_files'] || ''
  const parts = String(raw).split(',').map((s: string) => s.trim()).filter(Boolean)
  if (!parts.length) return ''
  return parts[parts.length - 1].split(/[\\/]/).pop() || ''
}
// 容器归属到项目里的哪个文件：只有落在项目已知文件集合里才算，否则回落一级
const containerFileOf = (c: any, p: any) => {
  const name = containerFile(c)
  return (p?.files || []).some((f: any) => f.file === name) ? name : (p?.primaryFile || '')
}
const projContainers = computed(() => {
  const p = selected.value
  if (!p?.name) return []
  return containers.value.filter(c => belongsToProject(c, p) && containerFileOf(c, p) === curFile.value)
})

// ---- 资源占用（compose 项目聚合，来自 /api/docker/containers/stats） ----
const stats = ref<any[]>([])
const projectStats = (p: any) => stats.value.filter(s => sameProject(s.project, p.name) || sameDir(s.projectDir, p.dir))
const runningCount = (p: any) =>
  containers.value.filter(c => belongsToProject(c, p) && c.state === 'running').length
// 卡片分母：项目全部文件的服务名去重数（一级/二级同目录，覆盖同名列不重复计）
const serviceTotal = (p: any) => {
  const names = new Set<string>()
  for (const f of p?.files || []) for (const s of f.services || []) names.add(s.name)
  if (!names.size) for (const s of p?.services || []) names.add(s.name)
  return names.size
}
// 单个文件（一级/二级）的运行容器数：容器能按 config_files 归属时按文件统计
const fileRunningCount = (p: any, file: string) =>
  containers.value.filter(c => belongsToProject(c, p) && containerFileOf(c, p) === file && c.state === 'running').length
// 项目列表排序：运行中的排前面（组内保持原顺序），未运行的排后面（用户反馈）
const sortedProjects = computed(() => {
  const running: any[] = [], stopped: any[] = []
  for (const p of projects.value) (runningCount(p) > 0 ? running : stopped).push(p)
  return [...running, ...stopped]
})
const projCpu = (p: any) => {
  const list = projectStats(p)
  if (!list.length) return null
  return Math.round(list.reduce((a, s) => a + (s.cpuPct || 0), 0) * 10) / 10
}
const projMem = (p: any) => {
  const total = projectStats(p).reduce((a, s) => a + (s.memBytes || 0), 0)
  if (!total) return '0MB'
  return total >= 1073741824 ? (total / 1073741824).toFixed(2) + 'GB' : Math.round(total / 1048576) + 'MB'
}
let statsPromise: Promise<void> | null = null
const loadStats = () => {
  if (statsPromise) return statsPromise // 首屏补帧与 10s 轮询撞车时复用同一请求
  statsPromise = getQuiet('/api/docker/containers/stats')
    .then(v => { stats.value = (v as any) || [] })
    .catch(() => { /* 保留上一帧，等下一轮轮询 */ })
    .finally(() => { statsPromise = null })
  return statsPromise
}
/** 运行时数据（容器列表 + 资源占用）定时刷新：两路并发，单路失败保留上一帧。 */
let runtimePromise: Promise<void> | null = null
const refreshRuntime = () => {
  if (runtimePromise) return runtimePromise // 定时刷新与其它触发撞车时复用同一批请求
  runtimePromise = (async () => {
    // 两个接口互不依赖：并发拉取，避免 stats 等 containers 返回后才开始第二跳。
    await Promise.all([
      getQuiet('/api/docker/containers')
        .then(v => { containers.value = (v as any) || [] })
        .catch(() => { /* 保留上一帧，避免瞬时失败把列表清空 */ }),
      loadStats(),
    ])
  })().finally(() => { runtimePromise = null })
  return runtimePromise
}

// 并发去重：应用页在 keep-alive 内，首次进入时 onMounted 与 onActivated 会在同一 tick
// 各调一次 scan；不合并会重复扫描 compose 目录并重复 SyncDB（dir 唯一索引还会让后一次 500）。
let scanPromise: Promise<void> | null = null
const scan = () => {
  if (scanPromise) return scanPromise
  scanPromise = (async () => {
    scanning.value = true
    try {
      // 资源占用是慢腿，只影响卡片上的 CPU/内存小字：现在起跑，但不挡首屏。
      void loadStats()
      // 四路首屏数据互不依赖，全部并发：等待 ≈ 最慢一路，而不是四路串行之和。
      // allSettled 而非 all：Docker 不可用时仍要展示项目/站点，反之亦然。
      const [projRes, sitesRes, ctrRes, setRes, hiddenRes] = await Promise.allSettled([
        get('/api/compose/scan'),
        get('/api/sites'),
        getQuiet<any>('/api/docker/containers'),
        getQuiet<any>('/api/settings'),
        getQuiet<any>('/api/compose/hidden'),
      ])
      if (projRes.status === 'fulfilled') projects.value = (projRes.value as any[]) || []
      if (sitesRes.status === 'fulfilled') sites.value = (sitesRes.value as any[]) || []
      if (ctrRes.status === 'fulfilled') containers.value = (ctrRes.value as any[]) || []
      if (setRes.status === 'fulfilled') composeRoot.value = setRes.value?.composeRoot || composeRoot.value
      if (hiddenRes.status === 'fulfilled') hiddenList.value = (hiddenRes.value as any[]) || []
      // 选中项依赖项目列表，必须等并发结果落地后再对齐
      if (projRes.status === 'fulfilled') {
        if (selected.value) {
          const dir = selected.value.dir
          const next = projects.value.find(p => p.dir === dir) || null
          selected.value = next
          // 刷新后保持当前文件；该文件已不存在则退回一级
          if (next) {
            const keep = activeFile.value
            const exists = (next.files || []).some((f: any) => f.file === keep)
            activeFile.value = exists ? keep : (next.primaryFile || '')
          } else {
            activeFile.value = ''
          }
        }
        // 默认选中列表第一项（按展示排序：运行中优先），而非后端扫描顺序
        if (projects.value.length && !selected.value) select(sortedProjects.value[0] || projects.value[0])
      }
    } finally {
      scanning.value = false
      scanPromise = null
    }
  })()
  return scanPromise
}

const select = async (p: any, file?: string) => {
  selected.value = p
  // 点一级卡片 = 一级文件；点二级条目 = 该文件
  activeFile.value = file || p.primaryFile || p.files?.[0]?.file || ''
  orphanList.value = []
  // 已导入项目：检查声明文件与面板的差异（孤儿站点，全项目口径）
  if (p.id && p.hasDecl) {
    try {
      const content = await get<any>(`/api/compose/${p.id}/decl`)
      const decl = JSON.parse(content.content)
      const declared = (decl.sites || []).map((s: any) => s.domain)
      orphanList.value = siteCount(p) ? allProjSites.value.filter(s => !declared.includes(s.domain)).map(s => s.domain) : []
    } catch { /* ignore */ }
  }
  // 该项目当前文件有仍在执行的操作任务（如刚刷新过页面）则自动恢复实时视图
  if (p.id) resumeOutJob(p.id, p.name, activeFile.value)
  // 疑似可关联网站数（角标提示）：切换项目时刷新一次
  if (p.id) void refreshAdoptHint(p.id)
}

const stopOutWatch = () => {
  outStopWs?.(); outStopWs = null
  clearInterval(outElapsedTimer); outElapsedTimer = null
  clearInterval(outPollTimer); outPollTimer = null
}

// 快照对齐：按全局行号去重追加；同时同步起点时间与终态（轮询兜底/补齐共用）
const applySnapshot = (r: any) => {
  if (!r?.found || !r.job) return
  const job = r.job
  if (!outStartedAt.value && job.startedAt) outStartedAt.value = new Date(job.startedAt).getTime() || Date.now()
  const start: number = job.start ?? 0
  const lines: string[] = job.lines || []
  for (let i = 0; i < lines.length; i++) {
    const idx = start + i
    if (idx < outNext) continue
    if (idx > outNext) outText.value += `…（缓冲已裁剪，跳过 ${idx - outNext} 行）\n`
    outText.value += lines[i] + '\n'
    outNext = idx + 1
  }
  if (job.status && job.status !== 'running') markFinished(job.status, job.error || '', job.endedAt)
}

let outPolling = false
const pollOnce = async () => {
  if (outPolling || outStatus.value !== 'running' || outJobProjectId.value == null) return
  outPolling = true
  try {
    applySnapshot(await get(`/api/compose/${outJobProjectId.value}/job`, { since: outNext, file: outJobFile.value }))
  } catch { /* 下轮重试 */ } finally { outPolling = false }
}

const markFinished = (status: 'success' | 'error', error: string, endedAt: string | null) => {
  if (outStatus.value !== 'running') return
  outStatus.value = status
  outError.value = error
  outEndedAt.value = endedAt ? new Date(endedAt).getTime() : Date.now()
  stopOutWatch()
  if (status === 'success') message.success(`${outTitle.value} 完成（${outElapsed.value}s）`)
  else message.error(`${outTitle.value} 失败：${outError.value || '请查看输出'}`)
  scan()
}

// 订阅 WS 实时帧 + 引导快照 + 3s 轮询兜底（WS 断连丢帧/终帧丢失时由快照补齐）
const trackRunningJob = (projectId: number, file: string) => {
  outJobProjectId.value = projectId
  outJobFile.value = file || ''
  const topic = file ? `compose-act-${projectId}-${file}` : `compose-act-${projectId}`
  outStopWs = wsTopic(topic, (m: any) => {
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

const projAction = async (action: string) => {
  if (!selected.value?.id) { message.warning('项目尚未导入（扫描后点击「按声明同步站点」或添加网站完成导入）'); return }
  if (projBusy.value) { outOpen.value = true; return }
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
  try {
    await post(`/api/compose/${selected.value.id}/action`, { action, file })
  } catch {
    outOpen.value = false // 启动失败（拦截器已提示），收起空窗
    outStatus.value = 'idle'
    return
  }
  trackRunningJob(selected.value.id, file)
}

// 页面刷新/切换项目后恢复仍在执行的任务视图（快照发现 running 即接管）
const resumeOutJob = async (projectId: number, projectName: string, file: string) => {
  if (outStatus.value === 'running') return
  const af = file && file !== primaryFile.value ? file : ''
  let r: any
  try { r = await get(`/api/compose/${projectId}/job`, { since: 0, file: af }) } catch { return }
  if (!r?.found || r.job?.status !== 'running') return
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
  const res = await post(`/api/compose/${selected.value.id}/refresh`, {})
  if (res.error) message.error(res.error); else message.success(res.message || '已刷新')
  scan()
}
const showDecl = async () => {
  const d = await get<any>(`/api/compose/${selected.value.id}/decl`)
  declContent.value = d.content
  declOpen.value = true
}
const syncDecl = async () => {
  const res = await post(`/api/compose/${selected.value.id}/sync-decl`, {})
  if (res.error) { message.error(res.error); return }
  message.success(res.message)
  if (res.orphans?.length) message.warning(`声明未包含的面板站点：${res.orphans.join('、')}`)
  scan()
}
const writeDecl = async () => {
  await post(`/api/compose/${selected.value.id}/write-decl`, {})
  message.success('zjpanel.json 已写出')
  scan()
}
// 应用运维状态：正常/停用。停用只做声明（不碰容器/配置），其站点掉线不告警、不计入安全中心。
const setProjDisabled = async (p: any, value: boolean) => {
  await post(`/api/compose/${p.id}/disabled`, { value })
  message.success(value ? '已标记停用：关联网站掉线不再告警' : '已恢复正常：关联网站掉线照常告警')
  await scan()
}
const toggleProjDisabled = () => {
  const p = selected.value
  if (!p?.id) { message.warning('项目尚未登记，先点「重新扫描」'); return }
  if (p.disabled) { void setProjDisabled(p, false); return }
  Modal.confirm({
    title: `标记「${p.name}」为停用？`,
    content: '停用是面板声明，不会停止容器或修改配置。其关联网站掉线不再通知，也不计入安全中心；探测仍按常规频率进行。',
    okText: '标记停用',
    cancelText: '取消',
    async onOk() { await setProjDisabled(p, true) },
  })
}

// 「一切安好？」：确认后现场探测全部网站，再按结果批量修正应用状态——
// 全部网站 down → 停用；有网站 online → 正常。完成后回显变化清单与方向。
const allGoodBusy = ref(false)
const allGoodOpen = ref(false)
const allGoodResult = ref<any>(null)
const allGoodCols = [
  { title: '应用', dataIndex: 'name', key: 'name' },
  { title: '网站数', dataIndex: 'sites', key: 'sites', width: 80 },
  { title: '状态变化', key: 'change', width: 170 },
]
const runAllGood = async () => {
  allGoodBusy.value = true
  try {
    const res = await post<any>('/api/compose/all-good', {})
    allGoodResult.value = res
    await scan()
    if (res?.changes?.length) {
      allGoodOpen.value = true
    } else {
      message.success(res?.message || '一切安好：没有应用需要变更状态')
    }
  } finally {
    allGoodBusy.value = false
  }
}
const declareAllGood = () => {
  if (allGoodBusy.value) return
  Modal.confirm({
    title: '执行「一切安好？」',
    content: '将现场探测全部网站：所有网站都不可用的应用标记为「停用」（掉线不告警、不计入安全中心）；只要有网站可用的应用恢复「正常」。探测需要几秒，容器与配置不受影响。',
    okText: '开始探测',
    cancelText: '取消',
    async onOk() { await runAllGood() },
  })
}
// 删除项目：解除导入并从列表移除（关联网站 + zjpanel.json 一并删除），目录与容器保持原样。
// 破坏性操作走二次确认；确认文案写清「不动容器/目录」，可经「已删除」恢复。
const removeProj = () => {
  const p = selected.value
  if (!p?.id) { message.warning('项目尚未登记，先点「重新扫描」'); return }
  const count = siteCount(p)
  const parts: string[] = []
  if (count) parts.push(`删除 ${count} 个关联网站（nginx 配置一并移除）`)
  parts.push('把项目从列表移除')
  Modal.confirm({
    title: `删除「${p.name}」？`,
    content: `将${parts.join('、')}；容器照常运行，目录与 compose 文件不受影响。`
      + (p.hasDecl ? ' zjpanel.json 保留在目录里，下次导入可按它恢复站点管理。' : '')
      + ' 也可在「已删除」里恢复。',
    okText: '删除',
    okType: 'danger',
    cancelText: '取消',
    async onOk() {
      const res = await del<any>(`/api/compose/${p.id}`)
      message.success(res?.message || '已删除')
      orphanList.value = []
      await scan()
    },
  })
}
const restoreProj = async (p: any) => {
  try {
    await post(`/api/compose/${p.id}/restore`, {})
    message.success('已恢复到项目列表（未导入状态）')
    hiddenOpen.value = false
    await scan()
  } catch { /* 失败提示已由 axios 拦截器输出 */ }
}

// ---- 添加网站：新建 / 关联已有网站 ----
const addMode = ref<'new' | 'adopt'>('new')
const adoptLoading = ref(false)
const adoptList = ref<any[]>([])
const adoptSelected = ref<number[]>([])
const adoptFile = ref('')
const adoptCols = [
  { title: '域名', key: 'domain' },
  { title: '目标', key: 'target', width: 200 },
  { title: 'SSL', key: 'ssl', width: 80 },
]
// 端口建议（新建网站页签顶部）：还没有网站指向的发布端口
const portSuggestions = ref<any[]>([])
const uncoveredPorts = computed(() => portSuggestions.value.filter((p: any) => !p.siteCount))
// 点选端口建议：带文件/服务/端口填入新建表单（切文件会重置服务与端口，故最后再设）
const pickPort = (p: any) => {
  if (p.file && projFiles.value.some((f: any) => f.file === p.file) && addForm.value.file !== p.file) {
    addForm.value.file = p.file
    onAddFileChange()
  }
  if (p.service && serviceOpts.value.some((o: any) => o.value === p.service)) {
    addForm.value.service = p.service
  }
  if (portOpts.value.some((o: any) => o.value === p.hostPort)) addForm.value.port = p.hostPort
}
const adoptSuspectedCount = computed(() => adoptList.value.filter((s: any) => s.suspected).length)
// 疑似可关联提示（项目卡片/网站区角标）：按项目缓存，选中项目时刷新，Docker 不可用等失败静默
const adoptHintMap = ref<Record<number, number>>({})
const adoptHint = computed(() => {
  const n = selected.value?.id ? adoptHintMap.value[selected.value.id] : 0
  return n ? String(n) : ''
})
const refreshAdoptHint = async (projectId: number) => {
  try {
    const r = await getQuiet<any>(`/api/compose/${projectId}/adoptable`)
    const n = (r?.sites || []).filter((s: any) => s.suspected).length
    adoptHintMap.value = { ...adoptHintMap.value, [projectId]: n }
  } catch { /* 静默：只是提示，不影响主流程 */ }
}
const adoptTabTitle = computed(() => `关联已有网站${adoptSuspectedCount.value ? `（疑似 ${adoptSuspectedCount.value}）` : ''}`)
const loadAdoptable = async () => {
  if (!selected.value?.id) return
  adoptLoading.value = true
  try {
    const r = await get<any>(`/api/compose/${selected.value.id}/adoptable`)
    adoptList.value = r?.sites || []
    portSuggestions.value = r?.ports || []
    // 默认勾选疑似项，用户可直接点「关联所选」
    adoptSelected.value = adoptList.value.filter((s: any) => s.suspected).map((s: any) => s.siteId)
  } catch { /* 拦截器提示 */ } finally {
    adoptLoading.value = false
  }
}
const onAdoptSelect = (keys: (string | number)[]) => { adoptSelected.value = keys.map(Number) }
const doAdopt = async () => {
  if (!adoptSelected.value.length) return
  const r = await post<any>(`/api/compose/${selected.value.id}/adopt`, {
    siteIds: adoptSelected.value, file: projFiles.value.length > 1 ? adoptFile.value : '',
  })
  message.success(r?.message || '已关联网站（zjpanel.json 已写出）')
  if (r?.skipped?.length) message.warning(`已跳过归属其它应用的网站：${r.skipped.join('、')}`)
  addOpen.value = false
  scan()
  if (selected.value?.id) void refreshAdoptHint(selected.value.id)
}

// 快速添加（疑似有 N 个）：把面板里疑似属于本项目、但还没有应用归属的网站一次性挂过来，
// 不打开弹窗、不用逐个勾选。仍走 adoptable → adopt 两步，保持与弹窗里的关联逻辑一致。
const quickAdopting = ref(false)
const quickAdopt = async () => {
  if (!selected.value?.id) return
  quickAdopting.value = true
  try {
    const r = await get<any>(`/api/compose/${selected.value.id}/adoptable`)
    const suspects = (r?.sites || []).filter((s: any) => s.suspected)
    const ids = suspects.map((s: any) => s.siteId)
    if (!ids.length) {
      message.info('当前没有可快速添加的疑似网站')
      await refreshAdoptHint(selected.value.id)
      return
    }
    // 多 compose 文件的项目：归属写进「该网站端口所在文件」更合理，但 adopt 接口一次只能指定一个文件。
    // 这里按当前选中文件写入（与网站卡片上下文一致），跳过的部分会由后端在 skipped 里返回。
    const res = await post<any>(`/api/compose/${selected.value.id}/adopt`, {
      siteIds: ids, file: projFiles.value.length > 1 ? curFile.value : '',
    })
    const adopted = Number(res?.adopted) || 0
    message.success(res?.message || `已快速关联 ${adopted} 个疑似网站（zjpanel.json 已写出）`)
    if (res?.skipped?.length) message.warning(`已跳过归属其它应用的网站：${res.skipped.join('、')}`)
    scan()
    await refreshAdoptHint(selected.value.id)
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
  adoptList.value = []
  adoptSelected.value = []
  addOpen.value = true
  if (selected.value?.id) void loadAdoptable() // 预取候选，切页签时不用等
}
// 添加网站弹窗里切换 compose 文件：服务/端口选项跟着换
const onAddFileChange = () => {
  activeFile.value = addForm.value.file
  addForm.value.service = serviceOpts.value[0]?.value
  addForm.value.port = firstPort.value
}
// 切到「关联已有网站」时若候选为空（首次打开失败或已关联过）再拉一次
watch(addMode, (m) => { if (m === 'adopt' && !adoptList.value.length && selected.value?.id) void loadAdoptable() })

const doAddSite = async () => {
  await post('/api/compose/import', {
    dir: selected.value.dir, file: addForm.value.file, service: addForm.value.service,
    port: addForm.value.port, domain: addForm.value.domain, ssl: addForm.value.ssl,
  })
  message.success('已添加网站（nginx 已重载，zjpanel.json 已写出）')
  addOpen.value = false
  scan()
  if (selected.value?.id) void refreshAdoptHint(selected.value.id)
}

// ---- 站点最近请求：完整地图页「站点请求树」的单站点行内展开视图。数据同源 /api/logmap/summary?paths=1，
//      前端按域名过滤（logmap 的 site 键 = nginx server_name = 站点域名）。
//      首次展开拉取，存在展开行时每 30s 静默刷新，全部收起即停止 ----
const expandedKeys = ref<(string | number)[]>([])
const reqSummary = ref<any>(null)
let reqSummaryAt = 0
let reqTimer: any = null
const loadSiteReq = async (force = false) => {
  if (!force && Date.now() - reqSummaryAt < 30000) return // 30s 内展开过其它行直接复用缓存
  try {
    reqSummary.value = await get('/api/logmap/summary', { minutes: 1440, recent: 0, paths: 1 })
    reqSummaryAt = Date.now()
  } catch { /* 拦截器提示 */ }
}
const siteReq = (domain: string) => (reqSummary.value?.sites || []).find((s: any) => s.site === domain) || null
// 树结构：路径（·次数），节点样式与完整地图页请求树一致
const siteReqTree = (domain: string) =>
  (siteReq(domain)?.paths || []).map((p: any) => ({ key: p.path, title: `${p.path} · ${p.count} 次`, selectable: false, isLeaf: true }))
const ensureReqPolling = () => {
  loadSiteReq()
  if (!reqTimer) reqTimer = setInterval(() => { if (expandedKeys.value.length) loadSiteReq(true) }, 30000)
}
const stopReqPolling = () => { clearInterval(reqTimer); reqTimer = null }
const toggleSiteReq = (r: any) => {
  const has = expandedKeys.value.includes(r.id)
  expandedKeys.value = has ? expandedKeys.value.filter(k => k !== r.id) : [...expandedKeys.value, r.id]
  if (!has) ensureReqPolling()
  else if (!expandedKeys.value.length) stopReqPolling()
}
// 新标签打开该站点（按 SSL 标记决定协议）
const openSite = (r: any) => {
  window.open(`${r.ssl ? 'https' : 'http'}://${r.domain}`, '_blank', 'noopener')
}
// 展开图标切换与域名点击走同一份受控 expandedRowKeys
const onExpandedRowsChange = (keys: (string | number)[]) => {
  expandedKeys.value = keys
  if (keys.length) ensureReqPolling()
  else stopReqPolling()
}

// ---- 项目容器操作 ----
const cAction = async (r: any, action: string) => {
  await post(`/api/docker/containers/${r.id}/action`, { action })
  message.success(`已${action}`)
  containers.value = await get('/api/docker/containers')
}
const openLogs = (r: any) => {
  logsName.value = r.name || r.id
  logsText.value = ''
  logsOpen.value = true
  const proto = location.protocol === 'https:' ? 'wss' : 'ws'
  logsWs = new WebSocket(`${proto}://${location.host}/api/ws/docker/logs/${r.id}`)
  logsWs.onmessage = (ev) => { wsMessageToText(ev.data).then(t => { logsText.value += t }) }
  logsWs.onclose = () => { logsWs = null }
}
const openExec = async (r: any) => {
  execName.value = r.name || r.id
  execOpen.value = true
  execStats.value = null
  execStatsUnavailable.value = false
  await nextTick()
  const xterm = await import('@xterm/xterm')
  const fitAddon = await import('@xterm/addon-fit')
  execTerm = new xterm.Terminal({ fontSize: 13, cursorBlink: true, theme: termTheme() })
  execFit = new fitAddon.FitAddon()
  execTerm.loadAddon(execFit)
  execTerm.open(execBox.value!)
  execFit.fit()
  const proto = location.protocol === 'https:' ? 'wss' : 'ws'
  execWs = new WebSocket(`${proto}://${location.host}/api/ws/docker/exec/${r.id}`)
  execWs.onopen = () => {
    execTerm.onData((d: string) => execWs?.send(new TextEncoder().encode(d)))
    // 资源条：连上后立即采一帧建立基线，之后每 3s 请求一次
    pullExecStats()
    execStatsTimer = setInterval(pullExecStats, 3000)
  }
  execWs.onmessage = (ev) => {
    // 文本帧是控制消息（stats 等），二进制帧才是 PTY 输出
    if (typeof ev.data === 'string') {
      try {
        const msg = JSON.parse(ev.data)
        if (msg.type === 'stats') {
          execStatsUnavailable.value = !msg.ok
          execStats.value = msg.ok ? msg.stats : null
          return
        }
      } catch { /* 非 JSON 文本按终端输出处理 */ }
      execTerm?.write(ev.data)
      return
    }
    wsMessageToText(ev.data).then(t => execTerm?.write(t))
  }
  execWs.onclose = () => {
    if (execStatsTimer) { clearInterval(execStatsTimer); execStatsTimer = null }
    execTerm?.write('\r\n\x1b[31m[会话结束]\x1b[0m')
  }
}
// pullExecStats 请求一帧容器资源占用（后端按需现采，无请求即不采样）；后台标签页不发，避免无意义采样
const pullExecStats = () => {
  if (document.hidden) return
  if (execWs && execWs.readyState === 1) execWs.send(JSON.stringify({ type: 'stats' }))
}
watch(() => ui.isDark, () => { if (execTerm) execTerm.options.theme = termTheme() })
const closeExec = () => {
  if (execStatsTimer) { clearInterval(execStatsTimer); execStatsTimer = null }
  execStats.value = null
  execStatsUnavailable.value = false
  execWs?.close(); execWs = null
  execTerm?.dispose(); execTerm = null
}

let timer: any = null
onMounted(() => { scan() })

// 保活生命周期：激活重新扫描并恢复运行中任务的实时视图与展开行轮询；切走时全部暂停。
// （此前 outPollTimer/reqTimer 切走不清理：compose 任务运行中或站点行展开状态下离开页面，
// 3s/30s 轮询在后台持续打接口）
onActivated(() => {
  scan()
  timer = setInterval(refreshRuntime, 10000)
  // compose 任务运行中：切走时已停 WS/兜底轮询，回来接上（输出文本保留，续传不重放）
  if (outStatus.value === 'running' && outJobProjectId.value != null && !outPollTimer) {
    trackRunningJob(outJobProjectId.value, outJobFile.value)
  }
  if (expandedKeys.value.length) ensureReqPolling()
})
onDeactivated(() => {
  clearInterval(timer); timer = null
  if (outStatus.value === 'running') stopOutWatch() // WS 订阅与兜底轮询停掉，返回时 trackRunningJob 恢复
  stopReqPolling()
})
onUnmounted(() => { clearInterval(timer); stopReqPolling(); stopOutWatch(); logsWs?.close(); closeExec() })
</script>

<style scoped>
.toolbar { display: flex; align-items: center; gap: 12px; margin-bottom: 14px; }
.dim { color: var(--color-slate); font-size: 12px; }
.toolbar-hint { color: var(--color-slate); font-size: 15px; cursor: help; }
.toolbar-hint:hover { color: var(--color-corporate-blue); }
.toolbar-hint-tip code { background: rgba(255, 255, 255, .14); padding: 0 3px; border-radius: 3px; font-size: 12px; }
.ports-cell { display: flex; flex-wrap: wrap; gap: 2px 10px; color: var(--color-slate); font-size: 12px; line-height: 20px; }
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
.proj-res { margin-top: 4px; font-size: 12px; color: #10b981; }
.dim-res { color: var(--color-slate); }
.proj-sub { font-size: 12px; color: var(--color-slate); margin: 4px 0; }
.proj-dir { font-size: 11px; color: #aaa; word-break: break-all; }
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
.domain-toggle { cursor: pointer; user-select: none; }
.domain-caret { font-size: 10px; margin-right: 6px; color: var(--color-slate); display: inline-block; transition: transform var(--motion-fast); }
.domain-caret.open { transform: rotate(90deg); }
.domain-toggle:hover .domain-caret { color: var(--color-corporate-blue); }
/* 域名右侧「新标签打开网站」外链图标按钮 */
.site-open {
  display: inline-flex; align-items: center; justify-content: center;
  width: 20px; height: 20px; margin-left: 6px; padding: 3px;
  border-radius: 4px; color: var(--color-slate); cursor: pointer;
  vertical-align: middle; transition: color var(--motion-fast), background var(--motion-fast);
}
.site-open svg { width: 1em; height: 1em; fill: currentColor; font-size: 12px; }
.site-open:hover { color: var(--color-corporate-blue); background: rgba(59, 130, 246, .1); }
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
.exec-box { height: 420px; }
@media (max-width: 767px) {
  .apps-layout { display: block; }
  .proj-col { width: 100%; max-width: 100%; display: flex; gap: 8px; overflow-x: auto; padding-bottom: 6px; }
  .proj-col .proj-card { flex: 0 0 74%; max-width: 74%; margin-bottom: 0; }
  .proj-col .ant-empty { flex: 0 0 100%; }
  .detail-col { width: 100%; max-width: 100%; margin-top: 10px; }
  /* 容器终端按视口取高，避免弹窗超出屏幕 */
  .exec-box { height: 58vh; }
}
</style>
