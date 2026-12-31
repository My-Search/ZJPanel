<template>
  <a-modal
    v-model:open="ops.open"
    :width="isMobile ? '96%' : 1080"
    :footer="null"
    centered
    wrap-class-name="ops-workbench"
    :mask-closable="true"
    :keyboard="!refPickerOpen && !filePick"
  >
    <template #title>
      <div class="owm-title">
        <!-- 折叠开关与 Logo 合并为一个按钮：默认显示 Logo，悬停时表面切换为折叠图标 -->
        <button
          type="button"
          class="owm-logo owm-logo-btn"
          :title="sideOpen ? t('opsagent.session.collapse') : t('opsagent.session.expand')"
          @click="toggleSide"
        >
          <!-- 标识：中性单色方脸，不用品牌渐变 -->
          <span class="owm-logo-mark">
            <svg viewBox="0 0 24 24" aria-hidden="true" focusable="false">
              <rect x="3.8" y="2.4" width="16.4" height="15.6" rx="1.2" fill="none" stroke="currentColor" stroke-width="1.6" />
              <circle cx="8.2" cy="7.45" r="1.5" fill="currentColor" />
              <circle cx="15.8" cy="7.45" r="1.5" fill="currentColor" />
              <rect x="8.7" y="11.9" width="6.6" height="1.6" rx="0.4" fill="currentColor" />
              <rect x="3" y="21.2" width="18" height="1.8" rx="0.4" fill="currentColor" />
            </svg>
          </span>
          <MenuFoldOutlined v-if="sideOpen" class="owm-logo-fold" />
          <MenuUnfoldOutlined v-else class="owm-logo-fold" />
        </button>
        <span class="owm-name">
          <b>{{ t('opsagent.title') }}</b>
          <small>{{ t('opsagent.subtitle') }}</small>
        </span>
        <OpsRecords :session-id="ops.currentId" :last-run="ops.currentId ? ops.lastRuns[ops.currentId] : undefined" :running="!!curSession && ['running', 'waiting_confirm'].includes(curSession.status)" />
      </div>
    </template>

    <div class="om-body">
      <!-- 左栏：会话列表（可折叠；移动端以浮层展开，不挤压聊天列） -->
      <transition name="om-side">
        <aside v-if="sideOpen" class="om-side">
          <div class="om-actions">
            <template v-if="!searchOpen">
              <a-button type="primary" class="om-new" @click="startNew">
                <PlusOutlined /> {{ t('opsagent.session.new') }}
              </a-button>
              <!-- 会话列表菜单：搜索 / 全部标记已读（原独立搜索图标收进菜单，节省横向空间） -->
              <a-dropdown :trigger="['click']" placement="bottomRight">
                <a-button type="text" class="om-side-more" :title="t('opsagent.session.more')" :aria-label="t('opsagent.session.more')">
                  <MoreOutlined />
                </a-button>
                <template #overlay>
                  <a-menu class="om-side-menu" @click="onSideMenu">
                    <a-menu-item key="search">
                      <SearchOutlined class="om-side-menu-icon" /> {{ t('opsagent.session.search') }}
                    </a-menu-item>
                    <a-menu-item key="read-all">
                      <CheckOutlined class="om-side-menu-icon" /> {{ t('opsagent.session.markAllRead') }}
                    </a-menu-item>
                  </a-menu>
                </template>
              </a-dropdown>
            </template>
            <template v-else>
              <a-input
                ref="searchRef"
                v-model:value="searchInput"
                class="om-search"
                :placeholder="t('opsagent.session.searchPlaceholder')"
                allow-clear
                @press-enter="onSearchInput"
              >
                <template #prefix><SearchOutlined class="om-search-prefix" /></template>
              </a-input>
              <a-tooltip :title="t('opsagent.session.closeSearch')">
                <a-button type="text" class="om-search-close" @click="toggleSearch">
                  <CloseOutlined />
                </a-button>
              </a-tooltip>
            </template>
          </div>
          <div class="om-sessions" @scroll.passive="onListScroll">
            <div
              v-for="s in ops.sessions"
              :key="s.id"
              class="om-sess"
              :class="{ on: s.id === ops.currentId, ['st-' + s.status]: true, unread: !isRead(s) }"
              @click="pickSession(s.id)"
            >
              <div class="om-sess-top">
                <span class="om-dot" :class="dotClass(s)">
                  <LoadingOutlined v-if="s.status === 'running'" spin />
                </span>
                <span class="om-sess-title">{{ s.title || t('opsagent.session.untitled') }}</span>
                <span class="om-sess-acts">
                  <a-tooltip :title="t('opsagent.session.downloadMarkdown')">
                    <span class="om-sess-dl" :title="t('opsagent.session.download')" @click.stop="downloadSession(s)"><DownloadOutlined /></span>
                  </a-tooltip>
                  <a-popconfirm :title="t('opsagent.session.deleteConfirm')" @confirm="ops.removeSession(s.id)">
                    <span class="om-sess-del" :title="t('common.delete')" @click.stop><DeleteOutlined /></span>
                  </a-popconfirm>
                </span>
              </div>
              <div class="om-sess-meta">
                <span v-if="sourceLabel(s)" class="om-sess-src">{{ sourceLabel(s) }}</span>
                <span class="om-sess-st" :class="'tx-' + s.status">{{ statusLabel(s.status) }}</span>
                <span class="om-sess-time">{{ fmtTime(s.updatedAt) }}</span>
              </div>
            </div>
            <div v-if="!ops.sessions.length" class="om-empty">{{ ops.sessionQuery ? t('opsagent.session.notFound') : t('opsagent.session.empty') }}</div>
            <div v-else-if="ops.sessions.length < ops.sessionsTotal" class="om-more" @click="ops.loadMoreSessions()">
              {{ t('opsagent.session.loadMore', { n: ops.sessionsTotal - ops.sessions.length }) }}
            </div>
            <div v-else-if="ops.sessions.length > 20" class="om-more om-more-end">{{ t('opsagent.session.noMore') }}</div>
          </div>
        </aside>
      </transition>
      <!-- 移动端左栏展开时的遮罩（桌面 display:none），点击收起 -->
      <transition name="om-mask">
        <div v-if="sideOpen" class="om-side-mask" @click="sideOpen = false"></div>
      </transition>

      <!-- 右栏：消息流 + 输入（扁平时间线：助手全宽、用户气泡、工具轨迹折叠） -->
      <section class="om-main">
        <a-alert
          v-if="ops.settings && !ops.settings.llm.ready"
          type="warning"
          show-icon
          :message="t('opsagent.llmNotReady')"
          style="margin: 12px 16px 0"
        />
        <div v-if="curError" class="om-error"><CloseCircleOutlined /> {{ curError }}</div>

        <div :ref="setScrollEl" class="om-msgs">
          <!-- 空态：欢迎页（新会话发送首条消息前显示；输入区始终在下方，发送即创建会话） -->
          <div v-if="ops.currentId == null" class="om-guide">
            <div class="om-guide-icon"><RobotOutlined /></div>
            <h3>{{ t('opsagent.guide.title') }}</h3>
            <p class="om-guide-sub">{{ t('opsagent.guide.subtitle') }}</p>
            <div class="om-guide-cards">
              <div class="om-guide-card" @click="fillExample(t('opsagent.guide.statusPrompt'))">
                <DashboardOutlined class="om-gc-icon" />
                <span>{{ t('opsagent.guide.statusTitle') }}<br /><small>{{ t('opsagent.guide.statusHint') }}</small></span>
              </div>
              <div class="om-guide-card" @click="fillExample(t('opsagent.guide.securityPrompt'))">
                <SafetyOutlined class="om-gc-icon" />
                <span>{{ t('opsagent.guide.securityTitle') }}<br /><small>{{ t('opsagent.guide.securityHint') }}</small></span>
              </div>
              <div class="om-guide-card" @click="fillExample(t('opsagent.guide.hostsPrompt'))">
                <CloudServerOutlined class="om-gc-icon" />
                <span>{{ t('opsagent.guide.hostsTitle') }}<br /><small>{{ t('opsagent.guide.hostsHint') }}</small></span>
              </div>
            </div>
          </div>

          <template v-else>
            <div class="om-col">
              <div v-if="ops.currentId != null && ops.msgHasOlder[ops.currentId]" class="om-load-older">
                <a-button size="small" type="link" :loading="paging === 'older'" @click="loadPage('older')">{{ t('opsagent.loadOlder') }}</a-button>
              </div>
              <template v-for="u in projection.units" :key="u.type === 'turn' ? u.turn.key : 's' + u.msg.id">
                <!-- 压缩分隔条：早期上下文已压成摘要（原始记录保留在库）；
                     摘要生成失败时明确标出，并可在悬浮提示里看到缺口说明 -->
                <div v-if="u.type === 'summary'" class="om-compact"
                  :class="{ 'om-compact-degraded': isDegradedSummary(u.msg) }"
                  :title="isDegradedSummary(u.msg) ? u.msg.content : undefined">
                  <CompressOutlined />
                  {{ isDegradedSummary(u.msg)
                    ? t('opsagent.summaryDegraded', { n: summaryCount(u.msg) })
                    : t('opsagent.summary', { n: summaryCount(u.msg) }) }}
                </div>
                <!-- 回退清单：回退点之后被截断的文件变更，可一键复制给模型还原 -->
                <OpsRewindNote v-else-if="u.type === 'note'" :msg="u.msg" />
                <OpsTurnGroup v-else :data-turn="u.turn.key" :turn="u.turn" :busy="busySession" :last-id="lastMessageId" @fork="onFork" @rewind="onRewind" @edit="onEdit" @open-file="onOpenFile" />
              </template>
              <div v-if="hasNewer" class="om-load-older">
                <a-button size="small" type="link" :loading="paging === 'newer'" @click="loadPage('newer')">{{ t('opsagent.loadNewer') }}</a-button>
              </div>
              <!-- 等待首 token / 工具间隙的思考占位 -->
              <div v-if="projection.showThinking" class="om-thinking">
                <LoadingOutlined spin class="om-thinking-icon" />
                <span class="om-shimmer">{{ t('opsagent.thinking') }}</span>
              </div>
            </div>
            <transition name="om-fadeup">
              <button v-if="showBackToBottom || hasNewer" class="om-to-bottom" @click="backToLatest">
                <ArrowDownOutlined /> {{ t('opsagent.backToBottom') }}
              </button>
            </transition>
          </template>
        </div>

        <!-- ask_user：Agent 结构化提问（回答后同一轮工具调用继续执行） -->
        <OpsAskCard
          v-if="!approvalCards.length && pendingAsk && curSession?.status === 'waiting_confirm'" :key="pendingAsk.callId"
          :questions="pendingAsk.questions" :busy="asking"
          @submit="onAskSubmit" @decline="onAskDecline"
        />
        <!-- confirm 模式：待确认操作卡片 -->
        <div v-for="card in approvalCards" :key="card.messageId" class="om-confirm">
          <div class="om-confirm-title"><ExclamationCircleOutlined /> {{ t('opsagent.confirm.pending') }}</div>
          <div class="om-confirm-tool"><span class="om-confirm-name">{{ card.toolName }}</span> <span class="om-confirm-args1">{{ t('opsagent.confirm.identity', { callId: card.callId, messageId: card.messageId }) }}</span></div>
          <OpsChangeInfo v-if="card.plan" :change="card.plan" />
          <details :open="!card.plan?.diff">
            <summary>{{ t('opsRecords.args') }}</summary>
            <pre class="om-confirm-args">{{ prettyArgs(card.toolArgs) }}</pre>
          </details>
          <small>{{ t('opsagent.confirm.argsHint') }}</small>
          <div v-if="revising" class="om-revision">
            <a-textarea v-model:value="feedback" :maxlength="2000" :rows="2" :placeholder="t('opsRecords.reviseHint')" />
            <div class="om-confirm-actions">
              <a-button size="small" :disabled="deciding" @click="revising = false">{{ t('opsRecords.back') }}</a-button>
              <a-button size="small" type="primary" :disabled="deciding || !feedback.trim()" @click="decide(card, false, $event, feedback.trim())">{{ t('opsRecords.requestRevision') }}</a-button>
            </div>
          </div>
          <div v-else class="om-confirm-actions">
            <a-button size="small" :disabled="deciding" @click="revising = true">{{ t('opsRecords.revise') }}</a-button>
            <a-button size="small" :disabled="deciding" @click="decide(card, false, $event)">{{ t('opsagent.confirm.decline') }}</a-button>
            <a-button size="small" type="primary" danger :disabled="deciding" @click="decide(card, true, $event)">{{ t('opsagent.confirm.approve') }}</a-button>
          </div>
        </div>

        <!-- 后台命令：命令前台等待超时转后台后，在输入框上方展示运行中命令（可展开尾部输出/手动终止） -->
        <OpsBackgroundJobs :jobs="curJobs" @cancel="onCancelBackgroundJob" />

        <!-- 本回合子代理：输入框上方居中状态胶囊（运行中 / 已完成，参考 ZCode 状态条） -->
        <OpsSubAgentStatus
          v-if="runningSubAgents.length || completedSubAgents.length"
          :running="runningSubAgents" :completed="completedSubAgents"
        />

        <!-- 输入区：统一 composer（常驻；未选会话时发送即新建会话） -->
        <div ref="composerEl" class="om-composer" :class="{ focused: composerFocus }">
          <!-- 任务清单：仅存在未完成项时出现；默认收起，点击展开完整列表 -->
          <div v-if="openTodos.length" class="om-todo">
            <button type="button" class="om-todo-head" :aria-expanded="todoExpanded" @click="todoExpanded = !todoExpanded">
              <UnorderedListOutlined class="om-todo-icon" />
              <span class="om-todo-count">{{ t('opsagent.todo.count', { done: todoDone, total: curTodos.length }) }}</span>
              <span class="om-todo-now">{{ currentTodo?.content || '' }}</span>
              <DownOutlined class="om-todo-caret" :class="{ open: todoExpanded }" />
            </button>
            <div class="om-todo-progress"><span :style="{ width: todoPercent + '%' }"></span></div>
            <div v-if="todoExpanded" class="om-todo-list">
              <div v-for="td in curTodos" :key="td.id" class="om-todo-item" :class="'st-' + td.status">
                <CheckCircleOutlined v-if="td.status === 'completed'" class="om-todo-st done" />
                <LoadingOutlined v-else-if="td.status === 'in_progress'" class="om-todo-st doing" spin />
                <ClockCircleOutlined v-else class="om-todo-st pending" />
                <span class="om-todo-text">{{ td.content }}</span>
              </div>
            </div>
          </div>
          <!-- 排队消息：会话运行中继续输入会排到这里；服务端持久化，刷新/切后台不丢，
               当前任务结束后由后端逐条自动发送（每次只发一条） -->
          <div v-if="curQueue.length" class="om-queue">
            <div class="om-queue-head">
              <ClockCircleOutlined class="om-queue-icon" />
              <span class="om-queue-title">{{ t('opsagent.queue.count', { n: curQueue.length }) }}</span>
              <span class="om-queue-tip">{{ queueTip }}</span>
            </div>
            <div class="om-queue-list">
              <div v-for="(q, i) in curQueue" :key="q.id" class="om-queue-item">
                <span class="om-queue-idx">{{ i + 1 }}</span>
                <img
                  v-if="q.attachments?.length && isImageAttachment(q.attachments[0])"
                  class="om-queue-thumb"
                  :src="attachmentUrl(q.attachments[0].id, true)"
                  :alt="q.attachments[0].name"
                  @click="previewAttachment(q.attachments[0])"
                />
                <span class="om-queue-text" :title="q.content || t('opsagent.queue.attachmentTitle')">
                  {{ q.content || t('opsagent.queue.attachmentTitle') }}
                  <span v-if="q.attachments?.length" class="om-queue-attach">· {{ isImageAttachment(q.attachments[0]) ? t('opsagent.queue.imageCount', { n: q.attachments.length }) : t('opsagent.queue.fileCount', { n: q.attachments.length }) }}</span>
                  <span v-if="q.references?.length" class="om-queue-attach">· {{ t('opsagent.queue.refCount', { n: q.references.length }) }}</span>
                </span>
                <a-popconfirm
                  :title="t('opsagent.queue.sendNowConfirm')"
                  :ok-text="t('opsagent.queue.sendNow')"
                  :cancel-text="t('common.cancel')"
                  @confirm="promoteQueued(q)"
                >
                  <button type="button" class="om-queue-act" :title="t('opsagent.queue.sendNowTitle')"><ThunderboltOutlined /></button>
                </a-popconfirm>
                <a-tooltip :title="t('opsagent.queue.editTitle')">
                  <button type="button" class="om-queue-act" @click="editQueued(q)"><EditOutlined /></button>
                </a-tooltip>
                <a-tooltip :title="t('opsagent.queue.cancel')">
                  <button type="button" class="om-queue-act del" @click="removeQueued(q)"><CloseOutlined /></button>
                </a-tooltip>
              </div>
            </div>
          </div>
          <!-- 暂存区：内容存服务端（换一台电脑打开同一会话也能看到）。
               编辑排队消息 / 点回暂存时，输入框里已经写了的内容会自动换到这里，所以不需要覆盖确认框 -->
          <div v-if="curDrafts.length" class="om-queue om-drafts">
            <div class="om-queue-head">
              <SaveOutlined class="om-queue-icon om-draft-icon" />
              <span class="om-queue-title">{{ t('opsagent.draft.count', { n: curDrafts.length }) }}</span>
              <span class="om-queue-tip">{{ t('opsagent.draft.tip') }}</span>
            </div>
            <div class="om-queue-list">
              <div v-for="d in curDrafts" :key="d.id" class="om-queue-item">
                <img
                  v-if="d.attachments?.length && isImageAttachment(d.attachments[0])"
                  class="om-queue-thumb"
                  :src="attachmentUrl(d.attachments[0].id, true)"
                  :alt="d.attachments[0].name"
                  @click="previewAttachment(d.attachments[0])"
                />
                <span class="om-queue-text" :title="draftText(d)">
                  {{ draftText(d) }}
                  <span v-if="d.attachments?.length" class="om-queue-attach">· {{ isImageAttachment(d.attachments[0]) ? t('opsagent.queue.imageCount', { n: d.attachments.length }) : t('opsagent.queue.fileCount', { n: d.attachments.length }) }}</span>
                  <span v-if="d.references?.length" class="om-queue-attach">· {{ t('opsagent.queue.refCount', { n: d.references.length }) }}</span>
                </span>
                <a-tooltip :title="t('opsagent.draft.restoreTitle')">
                  <button type="button" class="om-queue-act" @click="restoreDraftItem(d)"><EnterOutlined /></button>
                </a-tooltip>
                <a-tooltip :title="t('opsagent.draft.deleteTitle')">
                  <button type="button" class="om-queue-act del" @click="removeDraft(d)"><CloseOutlined /></button>
                </a-tooltip>
              </div>
            </div>
          </div>
          <!-- 附件：图片/文件粘贴或选择后先上传，发送时仅携带附件 ID -->
          <div v-if="composerAttachments.length || uploading" class="om-attach-list">
            <div v-for="a in composerAttachments" :key="a.id" class="om-attach-item" :class="{ file: !isImageAttachment(a) }" :title="a.name">
              <img v-if="isImageAttachment(a)" :src="attachmentUrl(a.id, true)" :alt="a.name" @click="previewAttachment(a)" />
              <span v-else class="om-attach-file" @click="previewAttachment(a)">
                <FileOutlined class="om-attach-file-icon" />
                <span class="om-attach-file-name">{{ a.name }}</span>
                <span class="om-attach-file-size">{{ fmtBytes(a.size) }}</span>
              </span>
              <button type="button" class="om-attach-del" :title="t('opsagent.attach.remove')" @click="removeAttachment(a.id)">
                <CloseOutlined />
              </button>
            </div>
            <div v-if="uploading" class="om-attach-item om-attach-uploading">
              <LoadingOutlined spin />
              <span>{{ uploading }}</span>
            </div>
          </div>
          <!-- 资源引用 chips：@ 选择器选中的应用/网站/主机/文件或目录，随消息发送给后端解析成事实上下文 -->
          <div v-if="composerRefs.length" class="om-ref-list">
            <span
              v-for="r in composerRefs" :key="refKey(r)" class="om-ref-chip" :class="'kind-' + r.kind"
              :title="refTitle(r)"
            >
              <component :is="refIcon(r.kind)" class="om-ref-ico" />
              <span class="om-ref-label">{{ r.label }}</span>
              <button type="button" class="om-ref-del" :title="t('opsagent.ref.remove')" @click="removeRef(r)"><CloseOutlined /></button>
            </span>
          </div>
          <div class="om-input-wrap" ref="inputWrapEl">
            <!-- 资源引用选择器：@ 触发（query 为 @ 后输入）；主机文件浏览器在组件内部完成主机/路径/文件选择 -->
            <OpsRefPicker
              v-if="refPickerOpen"
              ref="refPickerRef"
              :query="refQuery"
              :hosts="hosts"
              :default-host-id="curSession?.hostId ?? hostId"
              :max-select="Math.max(0, MAX_REFS - composerRefs.length)"
              @pick="onRefPick"
              @close="closeRefPicker"
              @search="focusComposer"
            />
            <textarea
              ref="taRef"
              v-model="input"
              class="om-input"
              rows="3"
              :placeholder="t('opsagent.composer.placeholder')"
              @input="onComposerInput"
              @keydown="onComposerKeydown"
              @paste="onComposerPaste"
              @focus="composerFocus = true"
              @blur="composerFocus = false"
            ></textarea>
            <!-- 快捷键提示：贴在输入框内右下角，与占位提示同时可见；工具行因此只留操作入口 -->
            <span class="om-hint">{{ enterHint }}</span>
          </div>
          <input
            ref="fileInput"
            type="file"
            class="om-file-input"
            multiple
            @change="onPickFiles"
          />
          <div class="om-composer-bar">
            <a-tooltip :title="t('opsagent.ref.picker')">
              <button type="button" class="om-plus om-ref-btn" :class="{ on: refPickerOpen }" @click="triggerRefPicker">
                <span class="om-at-glyph">@</span>
              </button>
            </a-tooltip>
            <a-tooltip :title="t('opsagent.attach.add')">
              <button type="button" class="om-plus om-attach-btn" :disabled="uploading > 0" @click="pickFiles">
                <PaperClipOutlined />
              </button>
            </a-tooltip>
            <!-- 暂存：把当前输入存到服务端（换电脑也能找到并继续编辑），并清空输入框 -->
            <a-tooltip :title="t('opsagent.draft.saveTitle')">
              <button type="button" class="om-plus om-draft-btn" :disabled="!composerDirty || sending" @click="stashComposer">
                <SaveOutlined />
              </button>
            </a-tooltip>
            <!-- 防御模式：会话级授权级别，新建时选、空闲时可切换（运行中锁定） -->
            <a-dropdown :trigger="['click']" placement="topLeft" :disabled="modeLocked">
              <button type="button" class="om-pill om-pill-mode" :class="['om-md-' + curMode, { locked: modeLocked }]" :title="modeTip">
                <SafetyOutlined class="om-pill-icon" />
                <span class="om-pill-label">{{ modeLabel }}</span>
                <LockOutlined v-if="modeLocked" class="om-pill-caret" />
                <DownOutlined v-else class="om-pill-caret" />
              </button>
              <template #overlay>
                <a-menu class="om-pill-menu om-mode-menu" :selected-keys="[curMode]" @click="onModeMenu">
                  <a-menu-item v-for="m in OPS_MODE_OPTIONS" :key="m.value">
                    <div class="om-mode-opt">
                      <span class="om-mode-dot" :class="'dot-' + m.value"></span>
                      <span class="om-mode-txt">
                        <b>{{ m.label }}</b>
                        <small>{{ m.hint }}</small>
                      </span>
                      <CheckOutlined v-if="m.value === curMode" class="om-mode-check" />
                    </div>
                  </a-menu-item>
                </a-menu>
              </template>
            </a-dropdown>
            <!-- 思考强度：会话级 reasoning_effort；新会话取配置默认，空闲可切换 -->
            <a-dropdown :trigger="['click']" placement="topLeft" :disabled="effortLocked">
              <button type="button" class="om-pill om-pill-effort" :class="{ locked: effortLocked }" :title="effortTip">
                <RiseOutlined class="om-pill-icon" />
                <span class="om-pill-label">{{ t('opsagent.effort.pill', { name: effortLabel(effortValue) }) }}</span>
                <LockOutlined v-if="effortLocked" class="om-pill-caret" />
                <DownOutlined v-else class="om-pill-caret" />
              </button>
              <template #overlay>
                <a-menu class="om-pill-menu om-effort-menu" :selected-keys="[effortValue]" @click="onEffortMenu">
                  <a-menu-item v-for="e in effortMenu" :key="e">
                    <div class="om-effort-opt">
                      <span class="om-effort-name">{{ effortLabel(e) }}</span>
                      <small class="om-effort-raw">{{ e === EFFORT_MODEL_DEFAULT ? t('opsagent.effort.notSent') : e }}</small>
                      <CheckOutlined v-if="e === effortValue" class="om-mode-check" />
                    </div>
                  </a-menu-item>
                </a-menu>
              </template>
            </a-dropdown>
            <!-- 绑定主机：新建会话时可选的草稿，已有会话只读回显 -->
            <a-dropdown :trigger="['click']" placement="topLeft" :disabled="!!curSession">
              <button
                type="button"
                class="om-pill om-pill-host"
                :class="{ 'is-empty': !hostLabelName, locked: !!curSession }"
                :title="curSession ? t('opsagent.host.lockedTip') : t('opsagent.host.pickTip')"
              >
                <CloudServerOutlined class="om-pill-icon" />
                <span class="om-pill-label">{{ hostLabel }}</span>
                <LockOutlined v-if="curSession" class="om-pill-caret" />
                <DownOutlined v-else class="om-pill-caret" />
              </button>
              <template #overlay>
                <a-menu class="om-pill-menu om-host-menu" :selected-keys="hostSel != null ? [String(hostSel)] : ['none']" @click="onHostMenu">
                  <a-menu-item key="none"><span class="om-host-none">{{ t('opsagent.host.none') }}</span></a-menu-item>
                  <a-menu-item v-for="h in hosts" :key="String(h.id)">{{ h.name }}</a-menu-item>
                </a-menu>
              </template>
            </a-dropdown>
            <!-- 可用工具：按当前会话防御模式过滤；可搜索的悬浮清单，不额外占正文空间 -->
            <a-popover
              v-model:open="toolsOpen"
              trigger="click"
              :arrow="false"
              placement="topLeft"
              :overlay-style="{ width: isMobile ? 'min(92vw, 380px)' : '430px', zIndex: 1100 }"
              overlay-class-name="om-tools-pop"
            >
              <template #content>
                <div class="om-tools-panel">
                  <div class="om-tools-head">
                    <span class="om-tools-ico"><ToolOutlined /></span>
                    <span class="om-tools-title">{{ t('opsagent.tools.title') }}</span>
                    <span class="om-tools-count">{{ tools.length }}</span>
                    <button type="button" class="om-tools-close" :title="t('common.close')" @click.stop="toolsOpen = false">
                      <CloseOutlined />
                    </button>
                  </div>
                  <div class="om-tools-body">
                    <a-input v-model:value="toolQuery" size="small" allow-clear :placeholder="t('opsagent.tools.searchPlaceholder')" class="om-tools-search">
                      <template #prefix><SearchOutlined /></template>
                    </a-input>
                    <div class="om-tools-tip">{{ t('opsagent.tools.filtered', { mode: modeLabel }) }}</div>
                    <div v-if="unsyncedExtNames" class="om-tools-tip om-tools-warn">
                      {{ t('opsagent.tools.extUnsynced', { names: unsyncedExtNames }) }}
                    </div>
                    <a-spin :spinning="toolsLoading">
                      <div class="om-tools-scroll">
                        <template v-if="builtinTools.length">
                          <div class="om-tools-group">{{ t('opsagent.tools.groupBuiltin') }}</div>
                          <div v-for="tool in builtinTools" :key="tool.name" class="om-tool-row">
                            <div class="om-tool-name">
                              <span class="mono">{{ tool.name }}</span>
                              <a-tag v-if="tool.mutating" color="red" class="om-tool-tag">{{ t('opsagent.tools.tagMutating') }}</a-tag>
                            </div>
                            <div class="om-tool-desc">{{ tool.desc }}</div>
                          </div>
                        </template>
                        <template v-if="panelTools.length">
                          <div class="om-tools-group">{{ t('opsagent.tools.groupPanel') }}</div>
                          <div v-for="tool in panelTools" :key="tool.name" class="om-tool-row">
                            <div class="om-tool-name">
                              <span class="mono">{{ tool.name }}</span>
                              <a-tag v-if="tool.mutating" color="red" class="om-tool-tag">{{ t('opsagent.tools.tagMutating') }}</a-tag>
                            </div>
                            <div class="om-tool-desc">{{ tool.desc }}</div>
                          </div>
                        </template>
                        <template v-if="extMcpTools.length">
                          <div class="om-tools-group">{{ t('opsagent.tools.groupExt') }}</div>
                          <div v-for="tool in extMcpTools" :key="tool.name" class="om-tool-row">
                            <div class="om-tool-name">
                              <span class="mono">{{ tool.name }}</span>
                              <a-tag v-if="tool.server" class="om-tool-tag">{{ tool.server }}</a-tag>
                              <a-tag v-if="tool.mutating" color="red" class="om-tool-tag">{{ t('opsagent.tools.tagMutating') }}</a-tag>
                            </div>
                            <div class="om-tool-desc">{{ tool.desc }}</div>
                          </div>
                        </template>
                        <div v-if="!filteredTools.length && !toolsLoading" class="om-tools-empty">{{ t('opsagent.tools.empty') }}</div>
                      </div>
                    </a-spin>
                  </div>
                </div>
              </template>
              <button type="button" class="om-pill om-pill-tools" :class="{ on: toolsOpen }" :title="t('opsagent.tools.openTip')">
                <ToolOutlined class="om-pill-icon" />
                <span class="om-pill-label">{{ t('opsagent.tools.pill') }}</span>
              </button>
            </a-popover>
            <a-tooltip placement="top">
              <template #title>
                <div class="om-ctx-tip">
                  <div class="om-ctx-tip-title">{{ t('opsagent.context.title') }}</div>
                  <div class="om-ctx-tip-value">{{ ctxTipValue }}</div>
                  <div class="om-ctx-tip-sub">{{ ctxTipSub }}</div>
                </div>
              </template>
              <span class="om-ctx" :class="'lv-' + ctxLevel" role="img" :aria-label="ctxAria">
                <svg class="om-ctx-ring" viewBox="0 0 24 24" aria-hidden="true">
                  <circle class="om-ctx-track" cx="12" cy="12" r="10" />
                  <circle class="om-ctx-arc" cx="12" cy="12" r="10" transform="rotate(-90 12 12)" :stroke-dasharray="ctxDash" />
                </svg>
                <span class="om-ctx-label" v-if="ctxReady">{{ ctxPercent }}%</span>
              </span>
            </a-tooltip>
            <a-popconfirm
              v-if="curSession && curSession.status === 'running'"
              :title="t('opsagent.composer.sendNowConfirm')"
              :ok-text="t('opsagent.composer.sendNow')"
              :cancel-text="t('common.cancel')"
              @confirm="interruptSendNow"
            >
              <!-- 不在本按钮上加 loading 转圈：发送中的进度由右侧主按钮「排队/发送」统一表达，避免两个按钮同时旋转 -->
              <a-button size="small" class="om-now" :disabled="!canSend || uploading > 0 || sending" :title="t('opsagent.composer.sendNowTitle')">
                <template #icon><ThunderboltOutlined /></template>
              </a-button>
            </a-popconfirm>
            <a-tooltip v-if="curSession && curSession.status === 'running'" :title="t('opsagent.composer.stop')">
              <a-button size="small" type="primary" danger class="om-stop" @click="ops.stop(curSession.id)">
                <template #icon><PoweroffOutlined /></template>
              </a-button>
            </a-tooltip>
            <a-tooltip v-if="canContinue" placement="topRight" :title="t('opsagent.composer.continueTitle')">
              <button
                type="button" class="om-continue" :disabled="sending || uploading > 0"
                :aria-label="t('opsagent.composer.continue')" @click="continueSession"
              >
                <LoadingOutlined v-if="sending" spin />
                <svg v-else viewBox="0 0 1024 1024" aria-hidden="true" focusable="false">
                  <path d="M242.48 185.248C179.52 153.76 128 185.6 128 256v512c0 70.4 51.52 102.24 114.48 70.752l539.024-269.52c62.96-31.488 62.96-83.008 0-114.48L242.48 185.248z" />
                </svg>
              </button>
            </a-tooltip>
            <a-button v-else size="small" type="primary" class="om-send" :loading="sending" :disabled="!canSend || uploading > 0" @click="send">
              <template #icon><SendOutlined /></template>
              {{ busySession ? t('opsagent.composer.queue') : t('opsagent.composer.send') }}
            </a-button>
          </div>
        </div>
      </section>
    </div>

    <!-- 文件定位：Agent 未声明主机时先选主机（默认本次会话记住的主机），避开遮罩后按主机能力打开 -->
    <Teleport to="body">
      <div v-if="filePick" class="om-fpick-mask" @click="closeFilePick"></div>
      <div v-if="filePick" class="om-fpick" :style="filePickStyle" role="dialog" @click.stop>
        <div class="om-fpick-title">{{ t('opsagent.file.pickTitle') }}</div>
        <div class="om-fpick-path" :title="filePick.path">{{ filePick.path }}</div>
        <div class="om-fpick-list">
          <button
            v-for="h in filePickHosts" :key="h.id" type="button" class="om-fpick-item"
            :class="{ 'is-default': h.id === filePickDefault, 'is-off': !canLocate(h) }"
            @click="chooseFileHost(h)"
          >
            <CloudServerOutlined class="om-fpick-ico" />
            <span class="om-fpick-name">{{ h.name }}</span>
            <span v-if="h.id === filePickDefault" class="om-fpick-tag">{{ t('opsagent.file.defaultTag') }}</span>
            <span v-if="!canLocate(h)" class="om-fpick-off">{{ t('opsagent.file.unavailable') }}</span>
          </button>
        </div>
        <div v-if="!filePickHosts.length" class="om-fpick-empty">{{ t('opsagent.file.noHost') }}</div>
      </div>
    </Teleport>
    <!-- 纯 Agent 主机/本机没有终端文件管理：用只读目录浏览定位（受 Agent fileRoots 约束） -->
    <FileBrowserModal
      v-model:open="locateOpen" :host-id="locateHostId" :initial-path="locatePath" locate
      :title="t('opsagent.file.locateTitle')"
    />
  </a-modal>
</template>

<script setup lang="ts">
import { computed, h, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  RobotOutlined, PlusOutlined, DeleteOutlined, SendOutlined, PoweroffOutlined,
  LoadingOutlined, ExclamationCircleOutlined, SearchOutlined, CloseOutlined,
  CloseCircleOutlined, DashboardOutlined,
  SafetyOutlined, CloudServerOutlined, CompressOutlined, ArrowDownOutlined,
  MenuFoldOutlined, MenuUnfoldOutlined, DownOutlined, CheckOutlined, LockOutlined,
  UnorderedListOutlined, CheckCircleOutlined, ClockCircleOutlined, ToolOutlined,
  ThunderboltOutlined, PaperClipOutlined, DownloadOutlined, FileOutlined, MoreOutlined, RiseOutlined,
  AppstoreOutlined, GlobalOutlined, FolderOpenOutlined, EditOutlined, EnterOutlined, SaveOutlined,
} from '@ant-design/icons-vue'
import { message, Modal } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { fmtDateTime, fmtNumber } from '../utils/format'
import { useOpsAgent, OPS_MODE_OPTIONS, opsModeLabel, isSessionRead, attachmentUrl, isImageAttachment, DEFAULT_REASONING_EFFORTS, DEFAULT_REASONING_EFFORT, EFFORT_MODEL_DEFAULT, effortLabel, resolveEffort, type OpsSession, type OpsRewindResult, type OpsApproval, type OpsMode, type OpsToolInfo, type OpsQueueItem, type OpsDraft, type OpsComposerStash, type OpsAttachment, type OpsMessage, type OpsRef, type OpsRefKind, type OpsJob } from '../store/opsagent'
import { get, http, fmtBytes } from '../api'
import { usePageVisible, usePolling } from '../composables/usePolling'
import { useTimelineScroll } from '../composables/useTimelineScroll'
import { useConversationTurns } from '../composables/useConversationTurns'
import OpsRecords from './opsagent/OpsRecords.vue'
import OpsChangeInfo from './opsagent/OpsChangeInfo.vue'
import OpsTurnGroup from './opsagent/OpsTurnGroup.vue'
import OpsRewindNote from './opsagent/OpsRewindNote.vue'
import OpsRefPicker from './opsagent/OpsRefPicker.vue'
import OpsAskCard from './opsagent/OpsAskCard.vue'
import OpsSubAgentStatus from './opsagent/OpsSubAgentStatus.vue'
import OpsBackgroundJobs from './opsagent/OpsBackgroundJobs.vue'
import FileBrowserModal from './FileBrowserModal.vue'
import { requestFileLocate } from '../utils/fileLocate'
import { isPending, isDegradedSummary, summaryCount, prettyArgs, askOf, metaObj, subAgentOf } from './opsagent/meta'

const ops = useOpsAgent()
const { t } = useI18n()
const router = useRouter()
const input = ref('')
// 新会话的草稿选择（防御模式/绑定主机/思考强度）：localStorage 持久化，页面刷新后重开仍能回显上次所选
const DRAFT_KEY = 'zj.opsagent.composer'
const draft = (() => {
  try { return JSON.parse(localStorage.getItem(DRAFT_KEY) || '{}') as { mode?: OpsMode; host?: number; effort?: string; picked?: boolean } } catch { return {} }
})()
const hostId = ref<number | undefined>(draft.host && draft.host > 0 ? draft.host : undefined)
const newMode = ref<OpsMode>(OPS_MODE_OPTIONS.some(o => o.value === draft.mode) ? (draft.mode as OpsMode) : 'observe') // 新会话的防御模式（发送时随会话创建落库）
const newEffort = ref<string>(draft.picked === true && typeof draft.effort === 'string' ? draft.effort : '') // 新会话的思考强度（空 = 跟随设置里的自定义会话思考强度）
// 用户是否手动选过档：只有手动选过才落草稿。否则设置页改了「自定义会话思考强度」，
// 老草稿里的旧值会一直盖住新配置，表现为「设置不生效」。
// 兼容旧草稿：之前每次都会把默认值写进草稿（没有 picked 标记），一律视为「没手动选」，
// 让它跟随新的配置项，而不是被历史默认值锁死。
const effortPicked = ref(draft.picked === true)
watch([newMode, hostId, newEffort, effortPicked], () => {
  localStorage.setItem(DRAFT_KEY, JSON.stringify({
    mode: newMode.value, host: hostId.value ?? 0,
    effort: effortPicked.value ? newEffort.value : '', picked: effortPicked.value,
  }))
})
// 主机元信息：authType/local/online 决定路径能用哪种文件定位方式
// （SSH 主机 → 终端文件管理；纯 Agent 主机/本机 → 只读目录定位）
interface HostMeta { id: number; name: string; authType: string; local: boolean; online: boolean }
const hosts = ref<HostMeta[]>([])
const sending = ref(false)
const taRef = ref<HTMLTextAreaElement | null>(null)
const isMobile = ref(window.innerWidth < 768)
const composerFocus = ref(false)
// 附件（图片/任意文件）：粘贴或选择后立即上传，发送只带 ID；上传未完成时禁用发送，避免漏附件。
// 图片后端压缩到预算内，文本文件内联进模型上下文，二进制文件只给元数据提示。
const MAX_ATTACHMENTS = 8
const composerAttachments = ref<OpsAttachment[]>([])
const uploading = ref(0)
const fileInput = ref<HTMLInputElement | null>(null)
const canSend = computed(() => !!input.value.trim() || composerAttachments.value.length > 0)
// 暂存按钮可用性：有文字、附件或 @ 引用任一即可存进暂存区
const composerDirty = computed(() => !!input.value.trim() || composerAttachments.value.length > 0 || composerRefs.value.length > 0)

// ---- 资源引用（@ 应用/网站/主机/文件/目录）----
// 交互：输入框打 @ 打开选择器；@ 后的文字实时过滤应用/网站/主机；
// 主机行右侧文件夹按钮直接进入该主机的文件浏览器（逐层浏览），勾选文件/文件夹后统一确认引用。
const MAX_REFS = 8
const composerEl = ref<HTMLElement | null>(null)
const inputWrapEl = ref<HTMLElement | null>(null)
const composerRefs = ref<OpsRef[]>([])
const refPickerOpen = ref(false)
const refQuery = ref('')
const refPickerRef = ref<InstanceType<typeof OpsRefPicker> | null>(null)
// 当前 @ 提及在输入框中的范围（start=@ 位置，end=光标位置）；关闭/选中后据此删除触发词
let refRange: { start: number; end: number } | null = null

function refKey(r: OpsRef) {
  if (r.kind === 'dir' || r.kind === 'file') return `${r.kind}:${r.hostId}:${r.path}`
  return `${r.kind}:${r.id}`
}
function refIcon(kind: OpsRefKind) {
  if (kind === 'app') return AppstoreOutlined
  if (kind === 'site') return GlobalOutlined
  if (kind === 'dir') return FolderOpenOutlined
  if (kind === 'file') return FileOutlined
  return CloudServerOutlined
}
function refTitle(r: OpsRef) {
  if (r.kind === 'dir') return t('opsagent.ref.dirTitle', { name: r.label })
  if (r.kind === 'file') return t('opsagent.ref.fileTitle', { name: r.label })
  if (r.kind === 'app') return t('opsagent.ref.appTitle', { name: r.label })
  if (r.kind === 'site') return t('opsagent.ref.siteTitle', { name: r.label })
  return t('opsagent.ref.hostTitle', { name: r.label })
}
function removeRef(r: OpsRef) {
  const key = refKey(r)
  composerRefs.value = composerRefs.value.filter(x => refKey(x) !== key)
}
function clearRefs() {
  composerRefs.value = []
}
// 当前光标前的 @ 提及：前面必须是行首/空白/常见标点，且 @ 后不含空白（避免邮箱/URL 误触发）。
function currentMention(): { start: number; end: number; query: string } | null {
  const ta = taRef.value
  if (!ta) return null
  const caret = ta.selectionStart ?? input.value.length
  const before = input.value.slice(0, caret)
  const at = before.lastIndexOf('@')
  if (at < 0) return null
  if (at > 0 && !/[\s(（，,、;；:：>]/.test(before[at - 1])) return null
  const q = before.slice(at + 1)
  if (q.includes('\n') || q.includes(' ') || q.length > 60) return null
  return { start: at, end: caret, query: q }
}
function onComposerInput() {
  const m = currentMention()
  if (m) {
    refRange = m
    refQuery.value = m.query
    refPickerOpen.value = true
    return
  }
  // 输入把 @ 提及打断（空格/换行/长度超限）：只收面板，不改动已输入文字
  if (refPickerOpen.value && refRange) {
    refPickerOpen.value = false
    refRange = null
  }
}
// 删除触发 @xxx 片段（光标若已移动，仍按打开时记录的范围删除）
function stripMention() {
  const range = refRange
  refRange = null
  if (!range || input.value[range.start] !== '@') return
  const pos = range.start
  input.value = input.value.slice(0, range.start) + input.value.slice(range.end)
  nextTick(() => { const ta = taRef.value; if (ta) ta.selectionStart = ta.selectionEnd = pos })
}
function closeRefPicker() {
  stripMention()
  refPickerOpen.value = false
  refQuery.value = ''
  nextTick(() => taRef.value?.focus())
}
// 发送后清场：触发词随清空的输入框一起消失，不额外改动文本
function closeRefPickerSilently() {
  refPickerOpen.value = false
  refRange = null
  refQuery.value = ''
}
// 未选中资源就点了输入区外：收面板并清掉 @ 触发词（避免把半截 @xxx 发出去）
function dismissRefPickerOutside() {
  if (!refPickerOpen.value) return
  stripMention()
  refPickerOpen.value = false
  refQuery.value = ''
}
function onRefPick(refs: OpsRef[]) {
  stripMention()
  refPickerOpen.value = false
  refQuery.value = ''
  let skipped = 0
  for (const r of refs) {
    const key = refKey(r)
    if (composerRefs.value.some(x => refKey(x) === key)) continue
    if (composerRefs.value.length >= MAX_REFS) { skipped++; continue }
    composerRefs.value.push(r)
  }
  if (skipped > 0) message.warning(t('opsagent.ref.limit', { n: MAX_REFS }))
  nextTick(() => taRef.value?.focus())
}
function triggerRefPicker() {
  if (refPickerOpen.value) {
    closeRefPicker()
    return
  }
  const ta = taRef.value
  const pos = ta?.selectionStart ?? input.value.length
  const before = input.value.slice(0, pos)
  const sep = before && !/\s$/.test(before) ? ' ' : ''
  const at = before.length + sep.length
  input.value = before + sep + '@' + input.value.slice(pos)
  refRange = { start: at, end: at + 1 }
  refQuery.value = ''
  refPickerOpen.value = true
  nextTick(() => {
    const node = taRef.value
    if (!node) return
    node.focus()
    node.selectionStart = node.selectionEnd = at + 1
  })
}
function focusComposer() {
  nextTick(() => taRef.value?.focus())
}
function onDocMousedown(e: MouseEvent) {
  if (!refPickerOpen.value) return
  const target = e.target as Node
  if (inputWrapEl.value?.contains(target)) return
  // @ 按钮自己处理开关（否则 mousedown 先关、click 又开，永远关不掉）
  if ((target as Element).closest?.('.om-ref-btn')) return
  if (composerEl.value?.contains(target)) {
    // 点的是输入区其它按钮（附件/模式胶囊等）：也视为取消引用，避免 @ 残留
    dismissRefPickerOutside()
    return
  }
  dismissRefPickerOutside()
}

function pickFiles() {
  fileInput.value?.click()
}
function previewAttachment(a: OpsAttachment) {
  if (isImageAttachment(a)) {
    window.open(attachmentUrl(a.id, false), '_blank', 'noopener')
    return
  }
  window.open(`${attachmentUrl(a.id, false)}?download=1`, '_blank', 'noopener')
}
function removeAttachment(id: number) {
  composerAttachments.value = composerAttachments.value.filter(a => a.id !== id)
}
function clearAttachments() {
  composerAttachments.value = []
}
async function addFiles(files: File[]) {
  if (!files.length) return
  for (const f of files) {
    if (composerAttachments.value.length >= MAX_ATTACHMENTS) {
      message.warning(t('opsagent.attach.max', { n: MAX_ATTACHMENTS }))
      break
    }
    if (f.size > 20 * 1024 * 1024) {
      message.warning(t('opsagent.attach.tooLarge', { name: f.name }))
      continue
    }
    uploading.value++
    try {
      const a = await ops.uploadAttachment(f)
      composerAttachments.value.push(a)
    } catch (e: any) {
      message.error(e?.response?.data?.error || e?.message || t('opsagent.attach.uploadFailed', { name: f.name }))
    } finally {
      uploading.value--
    }
  }
}
function onPickFiles(e: Event) {
  const el = e.target as HTMLInputElement
  if (el.files?.length) void addFiles(Array.from(el.files))
  el.value = ''
}
function onComposerPaste(e: ClipboardEvent) {
  const items = e.clipboardData?.items || []
  const files: File[] = []
  for (const item of items) {
    if (item.kind !== 'file') continue
    const f = item.getAsFile()
    if (f) files.push(f)
  }
  if (files.length) {
    e.preventDefault()
    void addFiles(files)
  }
}

// 左栏会话列表折叠：桌面记忆用户选择（localStorage），无记录时默认展开；
// 移动端展开即浮层遮罩挡住聊天，不随记忆自动展开，每次打开默认收起
const SIDE_KEY = 'zj.opsagent.side'
const savedSide = localStorage.getItem(SIDE_KEY)
const sideOpen = ref(!isMobile.value && (savedSide == null || savedSide === '1'))
const toggleSide = () => {
  sideOpen.value = !sideOpen.value
  localStorage.setItem(SIDE_KEY, sideOpen.value ? '1' : '0')
}
// 移动端左栏是浮层：选中/新建会话后自动收起，把整幅留给聊天列
const pickSession = (id: number) => {
  void ops.selectSession(id).catch(() => message.error(t('common.loadFailed')))
  if (isMobile.value) sideOpen.value = false
}

// ---- 会话搜索（标题/消息内容，后端过滤）与触底加载更多 ----
const searchOpen = ref(false)
const searchInput = ref('')
const searchRef = ref<any>(null)
let searchTimer: ReturnType<typeof setTimeout> | null = null
const toggleSearch = () => {
  searchOpen.value = !searchOpen.value
  if (searchOpen.value) {
    nextTick(() => searchRef.value?.focus?.())
  } else {
    searchInput.value = ''
    void ops.searchSessions('') // 收起即清除过滤
  }
}
// 输入防抖过滤；回车（@search）立即生效
const onSearchInput = () => {
  if (searchTimer) { clearTimeout(searchTimer); searchTimer = null }
  void ops.searchSessions(searchInput.value)
}

// 左栏更多菜单：搜索 / 全部标记已读
async function onSideMenu(info: { key: string | number }) {
  const key = String(info.key)
  if (key === 'search') {
    if (!searchOpen.value) toggleSearch()
    return
  }
  if (key === 'read-all') {
    try {
      await ops.markAllViewed()
      message.success(t('opsagent.session.markAllReadDone'))
    } catch (e: any) {
      message.error(e?.response?.data?.error || t('errors.operationFailed'))
    }
  }
}
watch(searchInput, v => {
  if (!searchOpen.value) return
  if (searchTimer) clearTimeout(searchTimer)
  searchTimer = setTimeout(() => void ops.searchSessions(v), 300)
})
// 触底自动加载下一页（store 内有并发与到尾守卫）
const onListScroll = (e: Event) => {
  const el = e.target as HTMLElement
  if (el.scrollTop + el.clientHeight >= el.scrollHeight - 40) void ops.loadMoreSessions()
}

// 时间线滚动（底部锚定状态机）与回合投影
const { scrollRef, setScrollEl, showBackToBottom, onContentChanged, resetToBottom, holdPosition } = useTimelineScroll()

const curSession = computed(() => ops.sessions.find(s => s.id === ops.currentId) || null)
// ---- 会话任务清单：仅未完成时展示在输入框上方，默认收起 ----
const curTodos = computed(() => (ops.currentId != null ? ops.todos[ops.currentId] || [] : []))
// ---- 排队消息：运行中继续输入 → 服务端排队，当前任务结束后逐条发送 ----
const curQueue = computed(() => (ops.currentId != null ? ops.queues[ops.currentId] || [] : []))
// ---- 暂存区：服务端持久化（换电脑也能看到），点「回到输入框」继续编辑 ----
const curDrafts = computed(() => (ops.currentId != null ? ops.drafts[ops.currentId] || [] : []))
const draftText = (d: OpsDraft) => d.content || t('opsagent.queue.attachmentTitle')
// 当前会话的后台命令任务（host_exec 超时转后台后由后端推送整表）。
const curJobs = computed(() => (ops.currentId != null ? ops.jobs[ops.currentId] || [] : []))
async function onCancelBackgroundJob(job: OpsJob) {
  if (ops.currentId == null) return
  try {
    await ops.cancelJob(ops.currentId, job.id)
    message.success(t('opsagent.jobs.cancelDone', { id: job.id }))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.jobs.cancelFailed'))
  }
}
// 会话是否正忙（运行中/待确认）：此时发送走「排队」，另给「立即发送」打断入口
const busySession = computed(() => {
  const st = curSession.value?.status
  return st === 'running' || st === 'waiting_confirm'
})
// 「继续」快捷键：会话被手动停止或异常中断（含 LLM 暂不可用）且输入区为空时，
// 发送按钮不可用，改为显示圆形播放按钮，一键回填「继续」唤醒 runner。
const canContinue = computed(() => {
  const st = curSession.value?.status
  return (st === 'interrupted' || st === 'error') &&
    !input.value.trim() && composerAttachments.value.length === 0 && composerRefs.value.length === 0 &&
    uploading.value === 0
})
// 输入框内右下角的快捷键提示：随会话状态切换「发送 / 排队 / 继续」
const enterHint = computed(() => canContinue.value
  ? t('opsagent.composer.hintContinue')
  : busySession.value ? t('opsagent.composer.hintQueue') : t('opsagent.composer.hintSend'))
const queueTip = computed(() => {
  const st = curSession.value?.status
  if (st === 'interrupted' || st === 'error') return t('opsagent.queue.tipPaused')
  if (st === 'running' || st === 'waiting_confirm') return t('opsagent.queue.tipRunning')
  return t('opsagent.queue.tipSending')
})

// ---- 分叉 / 回退 ----
// 两者都以「某条消息」为切点：分叉复制该点之前的历史到新会话（原会话不动），
// 回退截断该点之后的消息并生成文件还原清单。
// 分叉允许运行中执行：切点之前已定稿的消息不会再被 runner 改写；
// 回退/编辑仍要求会话空闲，避免与 runner 抢写库。
const lastMessageId = computed(() => liveMessages.value.at(-1)?.id ?? 0)
const forking = ref(false)
// 下载会话：后端直接导出全量消息为 Markdown（与前端当前加载到哪一页无关）。
async function downloadSession(s: OpsSession) {
  try {
    const r = await http.get(`/api/opsagent/sessions/${s.id}/export`, { responseType: 'blob', timeout: 0, silent: true } as any)
    const blob = r.data instanceof Blob ? r.data : new Blob([r.data], { type: 'text/markdown;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const a = document.createElement('a')
    a.href = url
    a.download = `${(s.title || t('opsagent.session.defaultTitle')).replace(/[\\/:*?"<>|\s]+/g, '-').slice(0, 60)}.md`
    document.body.appendChild(a)
    a.click()
    a.remove()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
    message.success(t('opsagent.session.downloadStarted'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || e?.message || t('opsagent.session.downloadFailed'))
  }
}
/** 分叉：复制该点之前的会话历史到新会话，并切换过去。 */
async function onFork(msg: OpsMessage) {
  const id = ops.currentId
  if (id == null || forking.value) return
  forking.value = true
  try {
    const sess = await ops.fork(id, msg.id)
    message.success(t('opsagent.fork.done', { title: sess.title }))
    if (isMobile.value) sideOpen.value = false
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.fork.failed'))
  } finally {
    forking.value = false
  }
}

const rewinding = ref(false)
// 通用回退确认：messageId=0 表示回退到会话开头（编辑首条消息用）。
// 标题与按钮文案可定制；确认按钮用绿色（primary）而不是红色危险色——回退是可恢复操作。
function confirmRewind(opts: {
  messageId: number
  preview: string
  title: string
  okText: string
  onDone?: (r: OpsRewindResult) => void
}) {
  const id = ops.currentId
  if (id == null || busySession.value || rewinding.value) return
  Modal.confirm({
    title: opts.title,
    content: h('div', [
      h('p', { style: 'margin-bottom:8px' }, [
        opts.messageId > 0 ? t('opsagent.rewind.cutAfter') : t('opsagent.rewind.cutAll'),
      ]),
      h('p', { style: 'margin-bottom:8px;color:#909399;font-size:12px' },
        t('opsagent.rewind.point', { preview: opts.preview || t('opsagent.rewind.imageMessage') })),
      h('p', { style: 'margin:0;color:#cf1322;font-size:12px' },
        t('opsagent.rewind.filesNote')),
    ]),
    okText: opts.okText,
    cancelText: t('common.cancel'),
    // 绿色确认按钮（回退可恢复，不用红色危险色）；Modal 挂在 body 上，样式放非 scoped 块
    okButtonProps: { type: 'primary', class: 'om-rewind-ok' } as any,
    onOk: async () => {
      rewinding.value = true
      try {
        const r = await ops.rewind(id, opts.messageId)
        message.success(r.files.length
          ? t('opsagent.rewind.doneFiles', { n: r.files.length })
          : t('opsagent.rewind.noFiles'))
        if (ops.currentId === id) {
          resetToBottom()
          opts.onDone?.(r)
        }
      } catch (e: any) {
        message.error(e?.response?.data?.error || t('opsagent.rewind.failed'))
      } finally {
        rewinding.value = false
      }
    },
  })
}

function onRewind(msg: OpsMessage) {
  confirmRewind({
    messageId: msg.id,
    preview: (msg.content || '').replace(/\s+/g, ' ').slice(0, 60),
    title: t('opsagent.rewind.titleMessage'),
    okText: t('opsagent.rewind.ok'),
  })
}

// 编辑用户消息：回退到该消息之前（它本身也移出会话），把原文与附件/资源引用填回输入框。
async function onEdit(msg: OpsMessage) {
  const id = ops.currentId
  if (id == null || busySession.value) return
  let prev: number
  try {
    prev = await ops.previousMessageId(id, msg.id)
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.loadOlderFailed'))
    return
  }
  if (ops.currentId !== id || !curMessages.value.some(m => m.id === msg.id)) return
  const preview = (msg.content || '').replace(/\s+/g, ' ').slice(0, 60)
  confirmRewind({
    messageId: prev,
    preview,
    title: t('opsagent.rewind.titleEdit'),
    okText: t('opsagent.rewind.okEdit'),
    onDone: () => {
      // 回退点之后的消息已删，把原文与图片引用放回输入区
      input.value = msg.content || ''
      composerAttachments.value = (msg.attachments || []).slice()
      composerRefs.value = (msg.references || []).slice()
      nextTick(() => {
        taRef.value?.focus()
        const ta = taRef.value
        if (ta) ta.selectionStart = ta.selectionEnd = input.value.length
      })
    },
  })
}

const openTodos = computed(() => curTodos.value.filter(td => td.status !== 'completed'))
const todoDone = computed(() => curTodos.value.filter(td => td.status === 'completed').length)
const todoPercent = computed(() => curTodos.value.length ? Math.round((todoDone.value / curTodos.value.length) * 100) : 0)
const currentTodo = computed(() => curTodos.value.find(td => td.status === 'in_progress') || openTodos.value[0] || null)
const todoExpanded = ref(false)
watch(() => ops.currentId, () => { todoExpanded.value = false })
watch(() => openTodos.value.length, n => { if (!n) todoExpanded.value = false })
// 绑定主机回显：选中会话时只读展示该会话绑定的主机（数据在会话上，此前的草稿 ref 看不到它）；
// 未选会话时是待创建会话的草稿选择
const hostSel = computed<number | undefined>(() =>
  curSession.value ? curSession.value.hostId ?? undefined : hostId.value)
// 主机胶囊文案：优先显示主机名；未选/未绑定时给占位文案
const hostLabelName = computed(() => {
  const id = curSession.value ? curSession.value.hostId ?? undefined : hostId.value
  return hosts.value.find(h => h.id === id)?.name || ''
})
const hostLabel = computed(() => hostLabelName.value || (curSession.value ? t('opsagent.host.unbound') : t('opsagent.host.bind')))
// 自定义下拉（胶囊触发器 + a-menu）：模式/主机都不再依赖 a-select 的边框样式
const onModeMenu = (info: { key: string | number }) => { void onModeChange(String(info.key) as OpsMode) }
const onHostMenu = (info: { key: string | number }) => {
  if (curSession.value) return // 已有会话主机只读
  const k = String(info.key)
  hostId.value = k === 'none' ? undefined : Number(k)
}
const curMessages = computed(() => (ops.currentId != null ? ops.messages[ops.currentId] || [] : []))
const hasNewer = computed(() => ops.currentId != null && !!ops.msgTail[ops.currentId])
const liveMessages = computed(() => (ops.currentId != null && ops.msgTail[ops.currentId]) || curMessages.value)
const paging = ref<'older' | 'newer' | null>(null)
function backToLatest() {
  if (ops.currentId != null) ops.showLatest(ops.currentId)
  resetToBottom()
}
async function loadPage(direction: 'older' | 'newer') {
  const id = ops.currentId
  if (id == null || paging.value) return
  const older = direction === 'older'
  paging.value = direction
  // 两端可能同时增删行，不能靠 scrollHeight 差值定位。锚定当前边缘的回合。
  const el = scrollRef.value
  const turns = el?.querySelectorAll<HTMLElement>('[data-turn]')
  const anchor = turns?.[older ? 0 : turns.length - 1]
  const top = anchor?.getBoundingClientRect().top
  holdPosition()
  try {
    const n = await (older ? ops.fetchOlderMessages(id) : ops.fetchNewerMessages(id))
    if (ops.currentId !== id) return
    if (!n && older && !ops.msgHasOlder[id]) message.info(t('opsagent.noOlder'))
    await nextTick()
    if (n && el && anchor?.isConnected && top != null) el.scrollTop += anchor.getBoundingClientRect().top - top
  } catch (e: any) {
    message.error(e?.response?.data?.error || t(older ? 'opsagent.loadOlderFailed' : 'opsagent.loadNewerFailed'))
  } finally {
    paging.value = null
  }
}
const curError = computed(() => curSession.value?.error || '')
const projection = useConversationTurns(
  () => curMessages.value,
  () => hasNewer.value ? undefined : curSession.value?.status,
)
const curMode = computed<OpsMode>(() => curSession.value?.defenseMode || newMode.value)
const modeLocked = computed(() => {
  const st = curSession.value?.status
  return st === 'running' || st === 'waiting_confirm'
})
const modeLabel = computed(() => opsModeLabel(curMode.value))
const modeTip = computed(() => {
  if (!curSession.value) return t('opsagent.mode.newTip')
  if (modeLocked.value) return t('opsagent.mode.locked')
  return t('opsagent.mode.switchTip')
})
// ---- 思考强度（会话级 reasoning_effort）----
// 候选列表来自设置页；新会话默认用配置默认值，已有会话默认展示自身快照值。
const effortList = computed(() => {
  const list = ops.settings?.llm.reasoningEfforts
  return list && list.length ? list : DEFAULT_REASONING_EFFORTS
})
// 菜单首位固定「模型默认（不发送）」：不预设档位，交给模型/网关自身决定
const effortMenu = computed(() => [EFFORT_MODEL_DEFAULT, ...effortList.value.filter(e => e !== EFFORT_MODEL_DEFAULT)])
const defaultEffort = computed(() => ops.settings?.llm.defaultReasoningEffort || DEFAULT_REASONING_EFFORT)
const effortValue = computed(() => resolveEffort(
  effortList.value,
  curSession.value ? (curSession.value.reasoningEffort || '') : newEffort.value,
  defaultEffort.value,
))
const effortLocked = computed(() => modeLocked.value)
// 自定义会话默认档：设置页「事件与防御 → 自定义会话思考强度」（空 = 跟随模型配置默认）
const customEffort = computed(() => ops.settings?.agent?.customEffort || '')
const effortTip = computed(() => {
  if (curSession.value) {
    return effortLocked.value ? t('opsagent.effort.locked') : t('opsagent.effort.switchTip')
  }
  return t('opsagent.effort.newTip')
})
function onEffortMenu(info: { key: string | number }) {
  const v = String(info.key)
  const sess = curSession.value
  if (!sess) {
    newEffort.value = v
    effortPicked.value = true // 手动选过：之后设置页改默认值不再覆盖本次选择
    return
  }
  if (effortLocked.value || v === effortValue.value) return
  void (async () => {
    try {
      const applied = await ops.setSessionEffort(sess.id, v)
      message.success(t('opsagent.effort.switched', { name: effortLabel(applied) }))
    } catch (e: any) {
      message.error(e?.response?.data?.error || t('opsagent.effort.switchFailed'))
    }
  })()
}
// 配置加载/变更后对齐新会话草稿：优先取「自定义会话思考强度」，未配置再取模型配置默认；
// 已移除的档位按「先高后低」回落。用户手动选过（newEffort 非空）则尊重用户选择，不被配置覆盖。
watch([effortList, defaultEffort, customEffort], ([list, def, custom]) => {
  // 配置未加载时不要用内置兜底值覆盖草稿：否则首次打开会把配置默认值冲成 medium。
  if (curSession.value || !ops.settings || !def) return
  if (!effortPicked.value) {
    // 没手动选过：始终跟随「自定义会话思考强度」（改了设置立刻反映到新会话）
    newEffort.value = resolveEffort(list, custom || def, def)
  } else if (!list.includes(newEffort.value)) {
    newEffort.value = resolveEffort(list, newEffort.value, def)
  }
}, { immediate: true })
// ---- 可用工具面板：后端按当前防御模式过滤，前端做搜索与分组 ----
const toolsOpen = ref(false)
const toolsLoading = ref(false)
const tools = ref<OpsToolInfo[]>([])
const toolQuery = ref('')
const filteredTools = computed(() => {
  const q = toolQuery.value.trim().toLowerCase()
  if (!q) return tools.value
  return tools.value.filter(tool => tool.name.toLowerCase().includes(q) || (tool.desc || '').toLowerCase().includes(q))
})
const builtinTools = computed(() => filteredTools.value.filter(tool => tool.builtin))
const panelTools = computed(() => filteredTools.value.filter(tool => !tool.builtin && tool.source !== 'ext'))
const extMcpTools = computed(() => filteredTools.value.filter(tool => tool.source === 'ext'))
const unsyncedExtNames = computed(() => (ops.extmcp?.servers || [])
  .filter(s => s.enabled && (!s.status?.syncedAt || new Date(s.status.syncedAt).getFullYear() < 2000))
  .map(s => s.name || s.id)
  .join('、'))
async function loadTools() {
  toolsLoading.value = true
  try {
    const q = ops.currentId != null ? `sessionId=${ops.currentId}` : `mode=${curMode.value}`
    const r = await get<{ items: OpsToolInfo[] }>(`/api/opsagent/tools?${q}`)
    tools.value = r.items || []
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.tools.loadFailed'))
  } finally {
    toolsLoading.value = false
  }
}
watch(toolsOpen, open => { if (open) void loadTools() })
watch([curMode, () => ops.currentId], () => { if (toolsOpen.value) void loadTools() })
// 用 keyed v-for 绑定本次渲染的卡对象；点击回调不再读取可能已切换的 currentId / 活动卡。
const approvalCards = computed(() => {
  const card = ops.currentId == null ? null : ops.approvals[ops.currentId]
  return card ? [card] : []
})
const deciding = ref(false)
const revising = ref(false)
const feedback = ref('')
watch(() => approvalCards.value[0]?.messageId, () => {
  revising.value = false
  feedback.value = ''
})
async function decide(card: OpsApproval, approve: boolean, event: MouseEvent, revision?: string) {
  if (deciding.value || event.detail > 1) return
  deciding.value = true
  try {
    await ops.confirm(card, approve, revision)
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.confirm.submitFailed'))
  } finally {
    deciding.value = false
  }
}
// ask_user 独立于操作审批，后台任务或其他历史 pending 行不能遮住真正的提问。
const pendingAsk = computed(() => {
  const m = liveMessages.value.find(m => m.role === 'tool' && isPending(m) && askOf(m))
  if (!m) return null
  const ask = askOf(m)
  const callId = String(metaObj(m).callId || '')
  if (!ask || !callId) return null
  return { callId, questions: ask.questions }
})
const asking = ref(false)
// 本回合（最后一条用户消息之后）的子代理工具行：用于输入框上方的运行中/已完成状态胶囊。
// 子代理同步执行，所以同一父会话通常最多 1 个运行中；多会话/未来并行也按列表渲染。
const lastUserMsgID = computed(() => {
  for (let i = liveMessages.value.length - 1; i >= 0; i--) {
    if (liveMessages.value[i].role === 'user') return liveMessages.value[i].id
  }
  return 0
})
const turnSubAgents = computed(() => liveMessages.value
  .filter(m => m.role === 'tool' && subAgentOf(m) && m.id > lastUserMsgID.value)
  .map(m => ({ msg: m, info: subAgentOf(m)! })))
const runningSubAgents = computed(() => turnSubAgents.value.filter(a => a.info.status === 'running'))
// 只把成功完成的放进「已完成」胶囊；失败/中断仍以红色卡片留在轨迹里，避免胶囊误报成功。
const completedSubAgents = computed(() => turnSubAgents.value.filter(a => a.info.status === 'completed'))
async function onAskSubmit(answers: Record<string, string>) {
  const id = ops.currentId
  const pa = pendingAsk.value
  if (id == null || !pa || asking.value) return
  asking.value = true
  try {
    await ops.answerAsk(id, pa.callId, 'accept', answers)
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.ask.submitFailed'))
  } finally {
    asking.value = false
  }
}
async function onAskDecline() {
  const id = ops.currentId
  const pa = pendingAsk.value
  if (id == null || !pa || asking.value) return
  asking.value = true
  try {
    await ops.answerAsk(id, pa.callId, 'decline', {})
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.ask.declineFailed'))
  } finally {
    asking.value = false
  }
}

// 防御模式切换：新会话只改待创建快照；已有会话调接口（空闲才允许）
async function onModeChange(mode: OpsMode) {
  const sess = curSession.value
  if (!sess) {
    newMode.value = mode
    return
  }
  if (modeLocked.value || mode === sess.defenseMode) return
  try {
    await ops.setSessionMode(sess.id, mode)
    message.success(t('opsagent.mode.switched', { name: opsModeLabel(mode) }))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.mode.switchFailed'))
  }
}

const statusLabels = computed<Record<string, string>>(() => ({
  running: t('opsagent.status.running'),
  waiting_confirm: t('opsagent.status.waitingConfirm'),
  idle: t('opsagent.status.idle'),
  interrupted: t('opsagent.status.interrupted'),
  error: t('opsagent.status.error'),
}))
const statusLabel = (s: string) => statusLabels.value[s] || s
const sourceLabel = (s: OpsSession) =>
  s.source === 'inspect' ? t('opsagent.source.inspect')
    : s.source === 'fork' ? t('opsagent.source.fork')
      : s.source.startsWith('event:') ? t('opsagent.source.event')
        : ''
// 已查看判定统一走 store 的 isSessionRead（时间戳解析比较，兼容 Z/时区偏移两种格式）
const isRead = isSessionRead
const dotClass = (s: OpsSession) => {
  if (s.status === 'running') return 'run'
  if (s.status === 'waiting_confirm') return 'confirm'
  if (s.status === 'error') return 'err'
  if (!isRead(s)) return s.status === 'interrupted' ? 'confirm' : 'ok' // 完成未查看点亮（已读灰点）
  return ''
}

// ---- 上下文占用环形指示：实时展示「当前会话上下文 / 模型窗口」占用比 ----
// 数据来自 store 的 context map（WS context 帧每轮更新 + 会话详情回填），不挂在会话对象上，
// 避免列表防抖刷新整表替换 sessions 后把用量字段抹掉（回复完成后上下文不再显示）。
const ctx = computed(() => (curSession.value ? ops.context[curSession.value.id] : undefined))
const ctxReady = computed(() => !!(ctx.value && ctx.value.limit > 0))
const ctxRatio = computed(() => {
  const c = ctx.value
  if (!c || !c.limit) return 0
  return c.tokens / c.limit
})
const ctxPercent = computed(() => Math.round(ctxRatio.value * 100))
const ctxLevel = computed(() => (ctxRatio.value >= 0.75 ? 'high' : ctxRatio.value >= 0.5 ? 'mid' : 'low'))
const RING_CIRC = 2 * Math.PI * 10 // 与模板中 r=10 对应
const ctxDash = computed(() => {
  const filled = Math.min(1, Math.max(0, ctxRatio.value)) * RING_CIRC
  return `${filled.toFixed(2)} ${RING_CIRC.toFixed(2)}`
})
const ctxTipValue = computed(() =>
  ctxReady.value
    ? t('opsagent.context.value', {
      used: fmtTokens(ctx.value!.tokens),
      limit: fmtTokens(ctx.value!.limit),
      percent: ctxPercent.value,
    })
    : t('opsagent.context.waiting'),
)
const ctxTipSub = computed(() =>
  ctxReady.value ? t('opsagent.context.subEstimated') : t('opsagent.context.subWaiting'),
)
const ctxAria = computed(() =>
  ctxReady.value
    ? t('opsagent.context.aria', {
      percent: ctxPercent.value,
      used: fmtNumber(ctx.value!.tokens),
      limit: fmtNumber(ctx.value!.limit),
    })
    : t('opsagent.context.ariaWaiting'),
)
const fmtTokens = (n?: number) => {
  if (!n || n <= 0) return '0'
  return n >= 1000 ? (n / 1000).toFixed(n >= 100000 ? 0 : 1) + 'k' : String(n)
}
const fmtTime = (ts: string) =>
  fmtDateTime(ts, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false })

const fillExample = (example: string) => {
  input.value = example
  nextTick(() => taRef.value?.focus())
}

// 回车发送；Shift/Ctrl/Cmd+回车在光标处换行。isComposing 守卫：中文输入法里按回车是
// 确认候选词，不能当成发送（keyCode 229 = 输入法组合中的按键）。
const onComposerKeydown = (e: KeyboardEvent) => {
  // 资源选择器打开时接管导航键：上下选择、Enter 拾取/进入、Space 勾选、Ctrl+Enter 确认、Esc 收起。
  // 只消费本组件返回 true 的按键，普通文字输入（含搜索过滤）仍落在 textarea 里。
  if (refPickerOpen.value) {
    if (e.key === 'Escape') {
      // 必须 stopPropagation：否则 Ant Modal 的 Esc 关闭逻辑会顺带把整个工作台关掉
      e.preventDefault()
      e.stopPropagation()
      closeRefPicker()
      return
    }
    if (refPickerRef.value?.handleKey(e)) {
      e.preventDefault()
      e.stopPropagation()
      return
    }
  }
  if (e.key !== 'Enter' || e.isComposing || e.keyCode === 229) return
  e.preventDefault()
  if (e.shiftKey || e.ctrlKey || e.metaKey) {
    const ta = taRef.value
    if (!ta) return
    const start = ta.selectionStart ?? input.value.length
    const end = ta.selectionEnd ?? start
    input.value = input.value.slice(0, start) + '\n' + input.value.slice(end)
    nextTick(() => { ta.selectionStart = ta.selectionEnd = start + 1 })
    return
  }
  send()
}
// 新会话：回到空态引导页并聚焦输入框（输入区常驻，发送即创建会话）；先清掉搜索过滤，避免新会话被滤掉
const startNew = () => {
  if (searchOpen.value) toggleSearch()
  ops.selectSession(null)
  if (isMobile.value) sideOpen.value = false
  nextTick(() => taRef.value?.focus())
}

// 状态帧滞后（本地显示空闲、服务端已开始跑）时后端返回该错误码：不弹报错，自动改走排队。
const ERR_SESSION_RUNNING = 'opsagent.session_running'

// 「继续」：中断/异常停止后一键续跑（不污染输入框，等同发送一条「继续」）
async function continueSession() {
  const id = ops.currentId
  if (id == null || sending.value) return
  sending.value = true
  try {
    await ops.sendMessage(id, t('opsagent.composer.continue'))
    // WS 断连时状态帧可能丢，主动拉一次详情，避免继续按钮一直挂着
    void ops.fetchSessionDetail(id)
  } catch (e: any) {
    const err = String(e?.response?.data?.error || '')
    // 状态帧滞后：服务端已在运行就直接当作已继续，避免重复提示
    if (e?.response?.data?.code !== ERR_SESSION_RUNNING) message.error(err || t('opsagent.composer.continueFailed'))
    void ops.fetchSessionDetail(id)
  } finally {
    sending.value = false
    onContentChanged()
  }
}

async function send() {
  const msg = input.value.trim()
  const attachmentIds = composerAttachments.value.map(a => a.id)
  const references = composerRefs.value.slice()
  if ((!msg && !attachmentIds.length) || sending.value || uploading.value > 0) return
  sending.value = true
  try {
    if (ops.currentId == null) {
      await ops.newSession(msg, hostId.value, newMode.value, attachmentIds, effortValue.value, references)
    } else if (busySession.value) {
      // 运行中/待确认：排队（当前任务结束后由后端逐条发送，不打断）
      await ops.enqueueMessage(ops.currentId, msg, attachmentIds, references)
    } else {
      await ops.sendMessage(ops.currentId, msg, attachmentIds, references)
    }
    input.value = ''
    clearAttachments()
    clearRefs()
    closeRefPickerSilently()
  } catch (e: any) {
    const err = String(e?.response?.data?.error || '')
    // 状态帧滞后（本地显示空闲、服务端已开始跑）：不弹报错，自动改走排队
    if (ops.currentId != null && e?.response?.data?.code === ERR_SESSION_RUNNING) {
      try {
        await ops.enqueueMessage(ops.currentId, msg, attachmentIds, references)
        input.value = ''
        clearAttachments()
        clearRefs()
        closeRefPickerSilently()
        message.info(t('opsagent.queue.enqueued'))
      } catch (e2: any) {
        message.error(e2?.response?.data?.error || t('opsagent.queue.enqueueFailed'))
      }
      return
    }
    message.error(err || t('opsagent.composer.failed'))
  } finally {
    sending.value = false
    onContentChanged()
  }
}

// 立即发送（打断当前任务）：消息以优先项下发，当前工具调用结束后生效
async function interruptSendNow() {
  const msg = input.value.trim()
  const attachmentIds = composerAttachments.value.map(a => a.id)
  const references = composerRefs.value.slice()
  if ((!msg && !attachmentIds.length) || sending.value || uploading.value > 0 || ops.currentId == null) return
  sending.value = true
  try {
    const r = await ops.interruptSend(ops.currentId, msg, attachmentIds, references)
    input.value = ''
    clearAttachments()
    clearRefs()
    closeRefPickerSilently()
    if (r?.interrupted) message.success(t('opsagent.composer.interrupted'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.composer.failed'))
  } finally {
    sending.value = false
    onContentChanged()
  }
}

// 把某条排队消息改为立即发送（运行中会打断当前任务；空闲则直接开跑）
async function promoteQueued(q: OpsQueueItem) {
  if (ops.currentId == null) return
  try {
    const r = await ops.promoteQueued(ops.currentId, q.id)
    if (r?.interrupted) message.success(t('opsagent.queue.promoted'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('errors.operationFailed'))
  }
}

async function removeQueued(q: OpsQueueItem) {
  if (ops.currentId == null) return
  try {
    await ops.removeQueued(ops.currentId, q.id)
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.queue.cancelFailed'))
  }
}

// ---- 暂存区 / 编辑排队消息 ----
// 把输入框当前内容整理成暂存载荷；完全为空时返回 undefined（后端也拒绝空暂存）。
function composerStash(): OpsComposerStash | undefined {
  const text = input.value.trim()
  const attachmentIds = composerAttachments.value.map(a => a.id)
  const references = composerRefs.value.slice()
  if (!text && !attachmentIds.length && !references.length) return undefined
  return { message: text, attachmentIds, references }
}
// 把排队项/暂存项整体放回输入框：文字、附件、@ 引用一起恢复
function applyToComposer(src: { content?: string; attachments?: OpsAttachment[]; references?: OpsRef[] }) {
  input.value = src.content || ''
  composerAttachments.value = (src.attachments || []).slice()
  composerRefs.value = (src.references || []).slice()
  closeRefPickerSilently()
  void nextTick(() => {
    taRef.value?.focus()
    onContentChanged()
  })
}
// 编辑排队消息：取消这条排队并带回输入框；输入框已有内容由后端先存进暂存区，不覆盖不弹框
async function editQueued(q: OpsQueueItem) {
  if (ops.currentId == null) return
  try {
    const r = await ops.recallQueued(ops.currentId, q.id, composerStash())
    applyToComposer(r.item)
    if (r.stashed) message.info(t('opsagent.draft.autoStashed'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.queue.editFailed'))
  }
}
// 把当前输入存进暂存区并清空输入框（服务端保存，换电脑也能看到）
async function stashComposer() {
  if (ops.currentId == null) return
  const stash = composerStash()
  if (!stash) return
  try {
    await ops.saveDraft(ops.currentId, stash)
    input.value = ''
    clearAttachments()
    clearRefs()
    closeRefPickerSilently()
    message.success(t('opsagent.draft.saved'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.draft.saveFailed'))
  }
}
// 暂存项回到输入框：这条暂存被清掉，输入框已有内容自动进暂存
async function restoreDraftItem(d: OpsDraft) {
  if (ops.currentId == null) return
  try {
    const r = await ops.restoreDraft(ops.currentId, d.id, composerStash())
    applyToComposer(r.draft)
    if (r.stashed) message.info(t('opsagent.draft.autoStashed'))
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.draft.restoreFailed'))
  }
}
async function removeDraft(d: OpsDraft) {
  if (ops.currentId == null) return
  try {
    await ops.deleteDraft(ops.currentId, d.id)
  } catch (e: any) {
    message.error(e?.response?.data?.error || t('opsagent.draft.deleteFailed'))
  }
}

async function openWorkbench() {
  ops.open = true
  await Promise.all([ops.fetchSessions(), ops.loadSettings(), loadHosts()])
  if (!ops.open) return
  try {
    // 首次选中已加载队列、暂存、消息和后台任务；只有重开原会话才需要单独补齐。
    const id = ops.currentId
    if (id != null) await Promise.all([ops.fetchMessages(id), ops.fetchQueue(id), ops.fetchDrafts(id), ops.fetchJobs(id)])
    else if (ops.sessions.length) await ops.selectSession(ops.sessions[0].id, true)
  } catch { /* 回补失败保留已有消息 */ }
  backToLatest()
}

async function loadHosts() {
  if (hosts.value.length) return
  try {
    const list = await get<any[]>('/api/hosts')
    hosts.value = (list || []).map(h => ({
      id: h.id,
      // 名称由后端按界面语言本地化（内置本机为默认名，用户改名后补「本机」标记）。
      name: h.name,
      authType: String(h.authType || ''),
      local: !!h.local,
      online: !!h.online,
    }))
  } catch { /* ignore */ }
}

// ---- 文件定位：消息里的路径 → 文件管理 ----
//
// Agent 在回复里用「主机名:/路径」声明了主机时直接打开；没声明则按本次会话记住的主机（默认会话绑定主机）
// 打开；可用主机多于一个时先弹小型主机选择层，选择结果在本会话内记住，后续再点直接用。
const FILE_HOST_KEY = 'zj.opsagent.fileHost'
const isSshHost = (h: HostMeta) => !h.local && (h.authType === 'password' || h.authType === 'key' || h.online)
// 能定位的主机：终端文件管理（SSH 或 Agent 在线）、面板本机
const canLocate = (h: HostMeta) => h.local || isSshHost(h) || h.online
const locatableHosts = () => hosts.value.filter(canLocate)

const filePick = ref<{ path: string; x: number; y: number } | null>(null)
const filePickHosts = ref<HostMeta[]>([])
const filePickDefault = ref(0)
const filePickStyle = computed(() => {
  const p = filePick.value
  if (!p) return {}
  const w = 268
  const h = Math.min(360, 96 + (filePickHosts.value.length || 1) * 38)
  return {
    left: `${Math.max(8, Math.min(p.x + 10, window.innerWidth - w - 8))}px`,
    top: `${Math.max(8, Math.min(p.y + 10, window.innerHeight - h - 8))}px`,
    width: `${w}px`,
  }
})

const locateOpen = ref(false)
const locateHostId = ref<number | null>(null)
const locatePath = ref('')

function closeFilePick() {
  filePick.value = null
}
// Esc 只收选择层，不连带关闭工作台（弹框 keyboard 已临时禁用）
function onFilePickKey(e: KeyboardEvent) { if (e.key === 'Escape') closeFilePick() }
watch(filePick, v => {
  if (v) window.addEventListener('keydown', onFilePickKey)
  else window.removeEventListener('keydown', onFilePickKey)
})
onUnmounted(() => window.removeEventListener('keydown', onFilePickKey))

/** 会话里记住的文件定位主机 > 会话绑定主机 > 新建草稿主机 > 第一个可用主机 */
function defaultFileHostId(): number {
  const usable = locatableHosts()
  if (ops.currentId != null) {
    const saved = Number(localStorage.getItem(`${FILE_HOST_KEY}.${ops.currentId}`))
    if (saved > 0 && usable.some(h => h.id === saved)) return saved
  }
  const sid = curSession.value?.hostId ?? hostId.value
  if (sid && usable.some(h => h.id === sid)) return sid
  return usable[0]?.id ?? 0
}

function resolveDeclaredHost(raw: string): HostMeta | null {
  const v = (raw || '').trim()
  if (!v) return null
  const idMatch = /^#?(\d+)$/.exec(v)
  if (idMatch) return hosts.value.find(h => h.id === Number(idMatch[1])) ?? null
  const lower = v.toLowerCase()
  return hosts.value.find(h => h.name.trim().toLowerCase() === lower) ?? null
}

function rememberFileHost(h: HostMeta) {
  if (ops.currentId != null) localStorage.setItem(`${FILE_HOST_KEY}.${ops.currentId}`, String(h.id))
}

/** 打开路径：SSH 主机进入终端页文件管理，其余主机用只读目录定位（避免误导为“什么也没发生”） */
function openFileOn(h: HostMeta, path: string) {
  if (!canLocate(h)) {
    message.warning(t('opsagent.file.hostUnavailable', { name: h.name }))
    return
  }
  rememberFileHost(h)
  if (isSshHost(h)) {
    filePick.value = null
    ops.open = false
    // 已经在终端页时路由不会变化（push 相同地址是空操作），必须走即时通道，
    // 否则重复点同一路径会「没反应」；跨页才走路由 query（保留刷新/深链能力）。
    if (router.currentRoute.value.path === '/terminal') {
      requestFileLocate(h.id, path)
      return
    }
    void router.push({ path: '/terminal', query: { host: String(h.id), fm: '1', path } })
    return
  }
  // 纯 Agent 主机 / 面板本机：终端文件管理不支持，退回只读目录定位
  locateHostId.value = h.local ? null : h.id
  locatePath.value = path
  locateOpen.value = true
  filePick.value = null
}

function chooseFileHost(h: HostMeta) { openFileOn(h, filePick.value?.path || '') }

// 工作台关闭时同步收掉选择层，避免遮罩残留
watch(() => ops.open, v => { if (!v) filePick.value = null })

function onOpenFile(ev: { path: string; host: string; x: number; y: number; force?: boolean }) {
  if (!ev.path) return
  // 右键：忽略 Agent 声明的主机，强制让用户选（切换主机用）
  const declared = ev.force ? null : resolveDeclaredHost(ev.host)
  if (declared) { openFileOn(declared, ev.path); return }
  const candidates = locatableHosts()
  if (!candidates.length) { message.warning(t('opsagent.file.noHost')); return }
  // 只要求唯一可用主机且它就是会话主机（或未绑定主机）时直接打开；否则先选，避免默默开错机器
  const sessionHostId = curSession.value?.hostId ?? hostId.value
  const only = candidates.length === 1 ? candidates[0] : null
  if (only && !ev.force && (!sessionHostId || only.id === sessionHostId)) { openFileOn(only, ev.path); return }
  const def = defaultFileHostId()
  // 列出全部主机（不可用的置灰）：让用户看到“为什么打不开”，而不是它在列表里凭空消失
  filePickHosts.value = hosts.value
  filePickDefault.value = def && candidates.some(h => h.id === def) ? def : candidates[0].id
  filePick.value = { path: ev.path, x: ev.x, y: ev.y }
}

// ---- 时间线滚动联动 ----
// 切换会话：回到底部（打开会话定位最新消息）
watch(() => ops.currentId, () => resetToBottom())
// 新消息/流式增量：行集与内容长度指纹变化 → 贴底裁决（跟随中贴底，离底不拉回）
watch(
  () => {
    const arr = curMessages.value
    const last = arr[arr.length - 1]
    // O(1) 指纹：流式增量只会影响最后一行；长会话不再每帧对全部消息做字符串拼接。
    return `${arr.length}|${last?.id ?? 0}:${last?.content.length ?? 0}:${last?.reasoning?.length ?? 0}|${curSession.value?.status || ''}`
  },
  () => onContentChanged(),
)

defineExpose({ openWorkbench, resyncToLatest, resume })
// 隐藏工作台只暂停观察，角标和服务端任务不受影响。恢复首帧由下方的同步逻辑统一处理。
const workbenchVisible = usePageVisible(() => ops.open)
const fallback = { visible: workbenchVisible, immediate: false, resume: false }
const sessionRunning = () => busySession.value
const jobsRunning = () => curJobs.value.some(j => j.status === 'running')
usePolling(() => ops.fetchSessionDetail(curSession.value!.id), 30000, { ...fallback, enabled: sessionRunning })
usePolling(() => ops.fetchJobs(ops.currentId!), 5000, { ...fallback, enabled: jobsRunning })

// 长时间切到后台后，wsTopic 会重建连接。由 onOpen 补齐缺帧，连接迟迟未恢复时才走兜底。
let resumeTimer: number | undefined
function resume(reconnecting: boolean) {
  if (reconnecting) {
    window.clearTimeout(resumeTimer)
    resumeTimer = window.setTimeout(resyncToLatest, 1000)
    return
  }
  if (sessionRunning()) void ops.fetchSessionDetail(curSession.value!.id)
  if (jobsRunning()) void ops.fetchJobs(ops.currentId!)
}
watch(workbenchVisible, visible => { if (!visible) window.clearTimeout(resumeTimer) })
async function resyncToLatest() {
  window.clearTimeout(resumeTimer)
  if (!workbenchVisible.value) return
  const id = ops.currentId
  try {
    const tasks: Promise<unknown>[] = [ops.fetchSessions()]
    if (id != null) tasks.push(
      ops.fetchMessages(id), ops.fetchSessionDetail(id, 'resync'),
      ops.fetchQueue(id), ops.fetchDrafts(id), ops.fetchJobs(id),
    )
    await Promise.all(tasks)
  } catch { /* 网络失败保持现况，WS 重连后增量帧会继续补齐 */ }
  if (workbenchVisible.value && id === ops.currentId && !hasNewer.value) onContentChanged()
}
const onResize = () => { isMobile.value = window.innerWidth < 768 }
window.addEventListener('resize', onResize)
onMounted(() => {
  // 外部 MCP 同步状态：用于工具面板「尚未同步」提示（失败不打扰用户）
  void ops.loadExtMCP().catch(() => {})
  document.addEventListener('mousedown', onDocMousedown, true)
})
onUnmounted(() => {
  window.clearTimeout(resumeTimer)
  document.removeEventListener('mousedown', onDocMousedown, true)
  window.removeEventListener('resize', onResize)
})
</script>

<style scoped>
/* ---- 主体布局 ---- */
.om-body { display: flex; height: min(70vh, 640px); background: var(--surface-card, transparent); position: relative; }

/* ---- 左栏会话列表 ---- */
.om-side {
  width: 248px; flex-shrink: 0; display: flex; flex-direction: column; gap: 10px;
  padding: 14px 12px; border-right: 1px solid var(--border-card, rgba(128,128,128,.18));
  background: rgba(128,128,128,.04);
}
.om-actions { display: flex; gap: 8px; align-items: stretch; }
.om-new { flex: 1; border-radius: 8px; font-weight: 600; }
.om-search { flex: 1; }
.om-search-prefix { color: var(--color-slate); }
/* 会话列表更多入口：幽灵图标按钮，与「新会话」同高同组 */
.om-side-more {
  flex-shrink: 0; width: 32px; height: 32px; padding: 0; border-radius: 8px;
  display: inline-flex; align-items: center; justify-content: center;
  color: var(--color-ink); opacity: .78; font-size: 16px;
  transition: color .15s, background .15s, opacity .15s;
}
.om-side-more:hover { color: var(--color-ink); background: rgba(128,128,128,.14); opacity: 1; }
.om-side-menu-icon { margin-right: 2px; color: var(--color-slate); }
/* 关闭搜索：幽灵按钮，与输入框同高（32px），无底色不抢视觉；
   必须 padding:0 + flex 居中——antd 按钮默认 padding 4px 15px 会把 32px 内容盒压成 0 宽，图标溢出右偏 */
.om-search-close {
  flex-shrink: 0; width: 32px; height: 32px; padding: 0; border-radius: 8px;
  display: inline-flex; align-items: center; justify-content: center;
  color: var(--color-slate); font-size: 15px; transition: color .15s, background .15s;
}
.om-search-close:hover { color: var(--color-ink); background: rgba(128,128,128,.14); }
.om-sessions { flex: 1; overflow-y: auto; display: flex; flex-direction: column; gap: 6px; }
.om-sess {
  padding: 9px 11px; border-radius: 10px; cursor: pointer; position: relative;
  border: 1px solid transparent; transition: background .15s, border-color .15s;
}
.om-sess:hover { background: rgba(128,128,128,.1); }
.om-sess.on { background: rgba(22,119,255,.1); border-color: rgba(22,119,255,.45); }
.om-sess-top { display: flex; align-items: center; gap: 7px; min-width: 0; }
.om-dot {
  width: 8px; height: 8px; border-radius: 50%; flex-shrink: 0; background: #8c8c8c;
  display: inline-grid; place-items: center; font-size: 9px; color: #fff;
}
.om-dot.run { background: #1677ff; box-shadow: 0 0 0 3px rgba(22,119,255,.18); }
.om-dot.confirm { background: #f59e0b; box-shadow: 0 0 0 3px rgba(245,158,11,.18); }
.om-dot.err { background: #ef4444; }
.om-dot.ok { background: #22c55e; box-shadow: 0 0 0 3px rgba(34,197,94,.18); }
.om-sess-title {
  flex: 1; min-width: 0; font-size: 12.5px; color: var(--color-ink);
  white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
}
.om-sess.unread .om-sess-title { font-weight: 600; }
.om-sess-acts { display: inline-flex; align-items: center; gap: 7px; flex-shrink: 0; }
.om-sess-del, .om-sess-dl {
  flex-shrink: 0; font-size: 12px; color: var(--color-slate); opacity: 0; transition: opacity .15s;
}
.om-sess:hover .om-sess-del, .om-sess:hover .om-sess-dl { opacity: 1; }
.om-sess-del:hover { color: #ef4444; }
.om-sess-dl:hover { color: #1677ff; }
@media (hover: none) {
  .om-sess-del, .om-sess-dl { opacity: 1; }
}
.om-sess-meta { display: flex; align-items: center; gap: 8px; margin-top: 5px; padding-left: 15px; }
.om-sess-st { font-size: 11px; }
.om-sess-st.tx-running { color: #1677ff; }
.om-sess-st.tx-waiting_confirm { color: #f59e0b; }
.om-sess-st.tx-error { color: #ef4444; }
.om-sess-st.tx-idle, .om-sess-st.tx-interrupted { color: var(--color-slate); }
.om-sess-src { font-size: 10.5px; color: var(--color-slate); background: rgba(128,128,128,.14); border-radius: 4px; padding: 0 5px; }
.om-sess-time { font-size: 11px; color: var(--color-slate); }
.om-empty { text-align: center; color: var(--color-slate); font-size: 12px; padding: 28px 0; }
.om-more { text-align: center; font-size: 11px; color: var(--color-slate); padding: 6px 0; cursor: pointer; }
.om-more:hover { color: #1677ff; }
.om-more.om-more-end { cursor: default; opacity: .6; }
.om-more.om-more-end:hover { color: var(--color-slate); }
/* 左栏折叠遮罩：仅移动端浮层模式下显示（桌面隐藏） */
.om-side-mask { display: none; }

/* ---- 右栏 ---- */
.om-main { flex: 1; min-width: 0; display: flex; flex-direction: column; }
.om-error {
  margin: 12px 16px 0; padding: 8px 12px; border-radius: 8px; font-size: 12.5px;
  background: rgba(239,68,68,.1); border: 1px solid rgba(239,68,68,.35); color: #ef4444;
}

/* ---- 空态 ---- */
.om-guide { flex: 1; display: flex; flex-direction: column; align-items: center; justify-content: center; padding: 24px; }
.om-guide-icon {
  width: 64px; height: 64px; border-radius: 18px; display: grid; place-items: center;
  font-size: 30px; color: #fff; background: linear-gradient(135deg, #1677ff, #6a5cff);
  box-shadow: 0 12px 28px rgba(22,119,255,.28);
}
.om-guide h3 { margin: 16px 0 6px; font-size: 17px; color: var(--color-ink); }
.om-guide-sub { margin: 0 0 22px; font-size: 12.5px; color: var(--color-slate); }
.om-guide-cards { display: flex; gap: 12px; flex-wrap: wrap; justify-content: center; }
.om-guide-card {
  width: 190px; padding: 14px 16px; border-radius: 12px; cursor: pointer; text-align: left;
  border: 1px solid var(--border-card, rgba(128,128,128,.2)); background: var(--surface-card, transparent);
  display: flex; align-items: center; gap: 10px; font-size: 12.5px; color: var(--color-ink); line-height: 1.5;
  transition: border-color .15s, transform .15s, box-shadow .15s;
}
.om-guide-card:hover { border-color: rgba(22,119,255,.5); transform: translateY(-2px); box-shadow: 0 8px 20px rgba(0,0,0,.12); }
.om-guide-card small { color: var(--color-slate); font-size: 11px; }
.om-gc-icon { font-size: 18px; color: #1677ff; flex-shrink: 0; }

/* ---- 消息时间线（扁平布局：内容列居中限宽，助手全宽、用户气泡） ---- */
.om-msgs {
  flex: 1; overflow-y: auto; padding: 16px 18px 8px; position: relative;
  display: flex; flex-direction: column; overflow-anchor: none;
}
.om-col {
  width: 100%; max-width: 860px; margin: 0 auto;
  display: flex; flex-direction: column; gap: 18px; padding: 4px 2px 16px;
}
.om-load-older { display: flex; justify-content: center; margin: -6px 0 -4px; }
.om-compact {
  text-align: center; font-size: 11px; color: var(--color-slate); margin: 2px 0;
  display: flex; align-items: center; justify-content: center; gap: 6px;
}
.om-compact::before, .om-compact::after {
  content: ''; height: 1px; flex: 1; background: rgba(128,128,128,.2);
}
.om-compact-degraded { color: #b26a00; }
.om-compact-degraded::before, .om-compact-degraded::after { background: rgba(250,140,22,.35); }
.om-thinking { display: flex; align-items: center; gap: 8px; font-size: 12.5px; padding: 2px 2px; }
.om-thinking-icon { color: #1677ff; font-size: 13px; }

/* 回到底部悬浮按钮（sticky 贴在时间线底部） */
.om-to-bottom {
  position: sticky; bottom: 14px; align-self: center; z-index: 5;
  display: inline-flex; align-items: center; gap: 6px;
  border: 1px solid var(--border-card, rgba(128,128,128,.25)); border-radius: 999px;
  background: var(--surface-card, #fff); color: var(--color-ink, #303133);
  padding: 5px 14px; font-size: 12px; cursor: pointer;
  box-shadow: 0 6px 18px rgba(0,0,0,.14);
}
.om-to-bottom:hover { border-color: rgba(22,119,255,.5); color: #1677ff; }
.om-fadeup-enter-active, .om-fadeup-leave-active { transition: opacity .18s, transform .18s; }
.om-fadeup-enter-from, .om-fadeup-leave-to { opacity: 0; transform: translateY(8px); }

/* 确认卡 */
.om-confirm {
  max-height: 42vh; overflow: auto; flex-shrink: 0;
  margin: 0 16px 10px; border: 1px solid rgba(245,158,11,.5); border-radius: 12px;
  background: rgba(245,158,11,.07); padding: 12px 14px;
  box-shadow: 0 6px 18px rgba(245,158,11,.12);
}
.om-confirm-title { font-size: 12.5px; font-weight: 600; color: #b45309; display: flex; align-items: center; gap: 6px; }
html[data-theme='dark'] .om-confirm-title { color: #fbbf24; }
.om-confirm-tool { display: flex; gap: 8px; margin-top: 8px; align-items: baseline; min-width: 0; }
.om-confirm-name { color: #1677ff; font-weight: 600; font-family: ui-monospace, Consolas, monospace; font-size: 12px; flex-shrink: 0; }
.om-confirm-args1 {
  color: var(--color-slate); font-family: ui-monospace, Consolas, monospace; font-size: 11.5px;
  white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0;
}
.om-confirm-args {
  margin: 8px 0 10px; padding: 9px 11px; border-radius: 8px; background: rgba(128,128,128,.08);
  font-size: 12px; font-family: ui-monospace, Consolas, monospace; max-height: 130px; overflow: auto;
  white-space: pre-wrap; word-break: break-all;
}
.om-confirm-actions { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; margin-top: 6px; }

/* ---- 输入区 composer ----
   与消息列同宽（860px）居中收窄，不再撑满整栏；textarea 固定 3 行起高 */
.om-composer {
  max-width: 860px; width: calc(100% - 32px); margin: 10px auto 14px;
  border: 1px solid var(--border-card, rgba(128,128,128,.25));
  border-radius: 14px; background: var(--surface-card, rgba(128,128,128,.04));
  transition: border-color .15s, box-shadow .15s;
}
.om-composer.focused { border-color: #1677ff; box-shadow: 0 0 0 2px rgba(22,119,255,.14); }
.om-input {
  display: block; width: 100%; border: none; outline: none; resize: none;
  background: transparent; color: var(--color-ink);
  /* 底部多留一条空隙给框内的快捷键提示，正文永远不会压到它 */
  padding: 11px 14px 22px; font-size: 13px; line-height: 1.6; font-family: inherit;
  min-height: 72px; /* rows=3 起高，内容多时自行加高 */
}
.om-input::placeholder { color: var(--color-slate); }
/* 资源引用：输入框外层做选择器定位锚点（弹层贴在输入框上方） */
.om-input-wrap { position: relative; }
.om-ref-list { display: flex; flex-wrap: wrap; gap: 6px; padding: 9px 13px 0; }
.om-ref-chip {
  display: inline-flex; align-items: center; gap: 5px; max-width: 260px;
  padding: 3px 5px 3px 8px; border-radius: 999px; font-size: 11.5px; line-height: 1.5;
  color: var(--color-ink); background: rgba(22,119,255,.08); border: 1px solid rgba(22,119,255,.28);
}
.om-ref-chip.kind-site { background: rgba(34,197,94,.08); border-color: rgba(34,197,94,.3); }
.om-ref-chip.kind-host { background: rgba(245,158,11,.09); border-color: rgba(245,158,11,.32); }
.om-ref-chip.kind-dir { background: rgba(139,92,246,.09); border-color: rgba(139,92,246,.32); }
.om-ref-chip.kind-file { background: rgba(14,165,233,.09); border-color: rgba(14,165,233,.32); }
.om-ref-ico { flex-shrink: 0; font-size: 11.5px; color: #1677ff; }
.om-ref-chip.kind-site .om-ref-ico { color: #22c55e; }
.om-ref-chip.kind-host .om-ref-ico { color: #f59e0b; }
.om-ref-chip.kind-dir .om-ref-ico { color: #8b5cf6; }
.om-ref-chip.kind-file .om-ref-ico { color: #0ea5e9; }
.om-ref-label { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.om-ref-del {
  flex-shrink: 0; width: 15px; height: 15px; padding: 0; border: 0; border-radius: 50%;
  display: grid; place-items: center; cursor: pointer; font-size: 8.5px;
  color: var(--color-slate); background: transparent;
}
.om-ref-del:hover { color: #ef4444; background: rgba(239,68,68,.14); }
.om-ref-btn.on { color: #1677ff; }
.om-at-glyph { font-weight: 700; font-size: 14px; line-height: 1; }
/* 输入区附件：图片缩略图 / 文件卡片 + 上传中的占位；发送时只带附件 ID，原图走鉴权接口 */
.om-attach-list { display: flex; align-items: center; gap: 7px; padding: 9px 13px 0; flex-wrap: wrap; }
.om-attach-item {
  position: relative; width: 54px; height: 54px; border-radius: 8px; overflow: hidden;
  border: 1px solid var(--border-card, rgba(128,128,128,.22)); background: rgba(128,128,128,.08);
}
.om-attach-item img { width: 100%; height: 100%; object-fit: cover; cursor: zoom-in; display: block; }
.om-attach-item.file { width: auto; max-width: 230px; display: flex; align-items: center; }
.om-attach-file {
  display: flex; align-items: center; gap: 6px; min-width: 0; height: 100%;
  padding: 0 20px 0 10px; cursor: pointer;
}
.om-attach-file-icon { flex-shrink: 0; font-size: 17px; color: #1677ff; }
.om-attach-file-name { min-width: 0; font-size: 12px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.om-attach-file-size { flex-shrink: 0; font-size: 10px; color: var(--color-slate); }
.om-attach-del {
  position: absolute; top: 2px; right: 2px; width: 16px; height: 16px; padding: 0;
  border: 0; border-radius: 50%; background: rgba(0,0,0,.58); color: #fff;
  font-size: 9px; cursor: pointer; display: grid; place-items: center; opacity: .8;
}
.om-attach-del:hover { opacity: 1; background: rgba(239,68,68,.92); }
.om-attach-uploading { display: grid; place-items: center; color: #1677ff; font-size: 14px; gap: 2px; }
.om-attach-uploading span { font-size: 10px; color: var(--color-slate); }
.om-file-input { display: none; }
.om-attach-btn { font-size: 13px; }
.om-queue-thumb { flex-shrink: 0; width: 18px; height: 18px; border-radius: 4px; object-fit: cover; cursor: zoom-in; }
.om-queue-attach { color: var(--color-slate); font-size: 11px; }
/* 任务清单：折叠头 + 细进度条 + 展开列表；无未完成项时整块不渲染 */
.om-todo { padding: 9px 13px 7px; border-bottom: 1px dashed var(--border-card, rgba(128,128,128,.2)); }
.om-todo-head {
  width: 100%; display: flex; align-items: center; gap: 8px;
  padding: 0; border: none; background: transparent; cursor: pointer; outline: none;
  font-family: inherit; text-align: left; color: inherit;
}
.om-todo-icon { flex-shrink: 0; color: #1677ff; font-size: 13px; }
.om-todo-count { flex-shrink: 0; font-size: 12px; font-weight: 600; color: var(--color-ink); }
.om-todo-now { flex: 1; min-width: 0; font-size: 12px; color: var(--color-slate); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.om-todo-caret { flex-shrink: 0; font-size: 10px; color: var(--color-slate); transition: transform .15s; }
.om-todo-caret.open { transform: rotate(180deg); }
.om-todo-progress { height: 2px; margin-top: 7px; border-radius: 2px; overflow: hidden; background: rgba(128,128,128,.16); }
.om-todo-progress span { display: block; height: 100%; border-radius: 2px; background: linear-gradient(90deg, #1677ff, #6a5cff); transition: width .2s ease; }
.om-todo-list { display: flex; flex-direction: column; gap: 5px; margin-top: 8px; max-height: 176px; overflow-y: auto; }
.om-todo-item { display: flex; align-items: flex-start; gap: 7px; font-size: 12px; line-height: 1.5; }
.om-todo-st { flex-shrink: 0; margin-top: 2px; font-size: 12px; }
.om-todo-st.done { color: #22c55e; }
.om-todo-st.doing { color: #1677ff; }
.om-todo-st.pending { color: var(--color-slate); }
.om-todo-text { min-width: 0; word-break: break-word; color: var(--color-ink); }
.om-todo-item.st-completed .om-todo-text { color: var(--color-slate); text-decoration: line-through; }
/* 排队消息：输入框上方的待发送条（服务端持久化；逐条发送） */
.om-queue { padding: 9px 13px 7px; border-bottom: 1px dashed var(--border-card, rgba(128,128,128,.2)); }
.om-queue-head { display: flex; align-items: center; gap: 6px; font-size: 12px; min-width: 0; }
.om-queue-icon { flex-shrink: 0; color: #1677ff; font-size: 12px; }
.om-queue-title { flex-shrink: 0; font-weight: 600; color: var(--color-ink); }
.om-queue-tip { min-width: 0; font-size: 11px; color: var(--color-slate); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.om-queue-list { display: flex; flex-direction: column; gap: 4px; margin-top: 7px; max-height: 132px; overflow-y: auto; }
.om-queue-item {
  display: flex; align-items: center; gap: 6px; min-width: 0;
  padding: 3px 5px 3px 4px; border-radius: 6px; background: rgba(22,119,255,.07);
}
.om-queue-idx {
  flex-shrink: 0; width: 16px; height: 16px; border-radius: 4px;
  display: inline-grid; place-items: center;
  font-size: 10px; color: #1677ff; background: rgba(22,119,255,.14);
  font-variant-numeric: tabular-nums;
}
.om-queue-text {
  flex: 1; min-width: 0; font-size: 12px; color: var(--color-ink);
  white-space: nowrap; overflow: hidden; text-overflow: ellipsis;
}
.om-queue-act {
  flex-shrink: 0; width: 20px; height: 20px; padding: 0; border: 0; border-radius: 4px;
  background: transparent; color: var(--color-slate); font-size: 11px; cursor: pointer;
  display: inline-grid; place-items: center; transition: color .15s, background .15s;
}
.om-queue-act:hover { color: #1677ff; background: rgba(22,119,255,.14); }
.om-queue-act.del:hover { color: #ef4444; background: rgba(239,68,68,.14); }
/* 暂存区：沿用排队区骨架，用琥珀色区分（暂存 = 稍后继续编辑，不是待发送） */
.om-drafts { background: rgba(217,119,6,.05); }
.om-drafts .om-queue-item { background: rgba(217,119,6,.09); }
.om-drafts .om-queue-act:hover { color: #d97706; background: rgba(217,119,6,.16); }
.om-draft-icon { color: #d97706; }
.om-draft-btn { color: #d97706; }
.om-composer-bar { display: flex; align-items: center; gap: 2px; padding: 5px 10px 9px 8px; flex-wrap: wrap; row-gap: 6px; }

/* 左下工具行：幽灵「+」图标 + 胶囊下拉，图标/文字/箭头紧贴成组（参考 Claude 输入框） */
.om-plus {
  flex-shrink: 0; width: 28px; height: 28px; padding: 0; border: none; border-radius: 50%;
  background: transparent; color: var(--color-ink); opacity: .78; font-size: 15px; cursor: pointer;
  display: inline-grid; place-items: center; outline: none;
  transition: background .15s, color .15s, opacity .15s;
}
.om-plus:hover { background: rgba(128,128,128,.14); color: var(--color-ink); opacity: 1; }
.om-pill {
  display: inline-flex; align-items: center; gap: 6px; height: 28px; max-width: 200px;
  padding: 0 7px; border: none; border-radius: 8px; background: transparent;
  font-family: inherit; font-size: 13px; font-weight: 500; line-height: 1; cursor: pointer;
  color: var(--color-slate); outline: none;
  transition: background .15s, color .15s;
}
.om-pill:hover { background: rgba(128,128,128,.14); }
.om-pill:focus-visible, .om-plus:focus-visible { outline: 2px solid rgba(22,119,255,.45); outline-offset: 1px; }
.om-pill.locked { cursor: default; opacity: .6; }
.om-pill.locked:hover { background: transparent; }
.om-pill-icon { font-size: 13.5px; line-height: 1; }
.om-pill-label { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.om-pill-caret { font-size: 10px; opacity: .75; flex-shrink: 0; }
/* 工具浮层展开时胶囊高亮：标明这个浮卡挂在哪个入口上 */
.om-pill.om-pill-tools.on { color: var(--color-action-blue); background: rgba(59, 130, 246, .16); }
html[data-theme='light'] .om-pill.om-pill-tools.on { color: #1e40af; background: rgba(30, 64, 175, .10); }
/* 模式等级配色（唯一展示位在输入区胶囊，替代原标题栏标签）：仅观察=蓝、执行前确认=琥珀、自动处置=红 */
.om-pill.om-md-observe { color: var(--color-action-blue); }
.om-pill.om-md-confirm { color: #b45309; }
.om-pill.om-md-auto { color: #dc2626; }
html[data-theme='dark'] .om-pill.om-md-confirm { color: #fbbf24; }
html[data-theme='dark'] .om-pill.om-md-auto { color: #f87171; }
.om-pill-mode { font-weight: 600; }
.om-pill-host { color: var(--color-slate); }
.om-pill-host.is-empty .om-pill-label { opacity: .78; }
/* 快捷键提示：输入框内右下角常驻，不接收点击（不挡光标与 @ 选择器） */
.om-hint {
  position: absolute; right: 14px; bottom: 5px; pointer-events: none;
  font-size: 11px; line-height: 1.4; color: var(--color-slate); opacity: .8; white-space: nowrap;
}
/* 上下文占用环形指示：弧长 = 已用占比，颜色分级（<50% 蓝 / 50-75% 琥珀 / ≥75% 红）；
   右侧百分比可直读，悬停 tooltip 展示精确 tokens；始终占位，数据未就绪时只显示空环 */
.om-ctx {
  flex-shrink: 0; display: inline-flex; align-items: center; gap: 3px;
  margin-left: auto; cursor: default;
  color: var(--color-action-blue, #3b82f6); transition: color .2s;
}
.om-ctx.lv-mid { color: #f59e0b; }
.om-ctx.lv-high { color: #ef4444; }
.om-ctx-ring { width: 12px; height: 12px; display: block; flex-shrink: 0; }
.om-ctx-track { fill: none; stroke: rgba(128, 128, 128, .28); stroke-width: 3.2; }
.om-ctx-arc {
  fill: none; stroke: currentColor; stroke-width: 3.2; stroke-linecap: round;
  transition: stroke-dasharray .35s ease;
}
.om-ctx-label {
  font-size: 10px; font-weight: 600; line-height: 1; color: currentColor;
  font-variant-numeric: tabular-nums; white-space: nowrap;
}
.om-ctx-tip { line-height: 1.55; }
.om-ctx-tip-title { font-size: 12px; opacity: .8; }
.om-ctx-tip-value { font-family: ui-monospace, Consolas, monospace; font-size: 12px; font-weight: 600; }
.om-ctx-tip-sub { font-size: 11px; opacity: .7; }
.om-send { border-radius: 8px; font-weight: 600; margin-left: 6px; }
/* 「继续」：中断/异常停止后的圆形播放按钮（输入区为空时替代禁用的发送按钮） */
.om-continue {
  flex-shrink: 0; width: 28px; height: 28px; padding: 0; margin-left: 6px;
  border: none; border-radius: 50%; display: grid; place-items: center;
  color: #fff; background: linear-gradient(135deg, #1677ff, #4c8dff);
  box-shadow: 0 3px 10px rgba(22,119,255,.35); cursor: pointer;
  transition: transform .12s, box-shadow .12s, filter .12s;
}
.om-continue svg { width: 13px; height: 13px; fill: currentColor; display: block; }
.om-continue:not(:disabled):hover { filter: brightness(1.08); box-shadow: 0 4px 14px rgba(22,119,255,.45); transform: translateY(-1px); }
.om-continue:disabled { opacity: .55; cursor: not-allowed; }
/* 立即发送（打断当前任务）：琥珀色描边的图标按钮，与排队主按钮区分 */
.om-now {
  flex-shrink: 0; width: 24px; padding: 0; border-radius: 6px; margin-left: 6px;
  display: inline-flex; align-items: center; justify-content: center;
  color: #b45309; border-color: rgba(245,158,11,.55); background: rgba(245,158,11,.08);
}
html[data-theme='dark'] .om-now { color: #fbbf24; background: rgba(245,158,11,.12); }
.om-now:not(:disabled):hover { color: #fff !important; border-color: #f59e0b !important; background: #f59e0b !important; }
/* 停止按钮：实心红方块（24×24 + 白色电源图标），与左侧提示文字留出间距；
   padding:0 + flex 居中，避免 antd 默认内边距把内容盒压扁导致图标偏移 */
.om-stop {
  flex-shrink: 0; width: 24px; padding: 0; border-radius: 6px; margin-left: 6px;
  display: inline-flex; align-items: center; justify-content: center;
}

@media (max-width: 768px) {
  .om-side { width: 168px; padding: 10px 8px; }
  .om-guide-cards { flex-direction: column; }
  .om-guide-card { width: 100%; }
  .om-msgs { padding: 12px 10px 6px; }
  .om-hint { display: none; }
  .om-input { min-height: 56px; padding-bottom: 4px; }
  .om-composer { width: calc(100% - 20px); }
  /* 移动端左栏改为浮层：展开时不挤压聊天列，遮罩点击收起；铺不透明底防止聊天文字透出 */
  .om-body > .om-side {
    position: absolute; left: 0; top: 0; bottom: 0; z-index: 11;
    background: var(--surface-card, #1f1f1f);
    box-shadow: 8px 0 24px rgba(0, 0, 0, .28);
  }
  .om-side-mask { display: block; position: absolute; inset: 0; z-index: 10; background: rgba(0, 0, 0, .4); }
}

/* 左栏展开/收起过渡：宽度收缩 + 左移淡出（须置于 media 块之后，收起态宽度才能盖过默认宽度） */
.om-side-enter-active, .om-side-leave-active {
  transition: width .18s ease, transform .18s ease, opacity .18s ease;
  overflow: hidden;
}
.om-side-enter-from, .om-side-leave-to { width: 0; opacity: 0; transform: translateX(-16px); }
.om-mask-enter-active, .om-mask-leave-active { transition: opacity .18s ease; }
.om-mask-enter-from, .om-mask-leave-to { opacity: 0; }
</style>

<style>
@import './opsagent/chat.css';

/* 回退确认弹窗：确认按钮用绿色（回退可恢复，不用红色危险色） */
.ant-modal-confirm-btns .ant-btn.om-rewind-ok,
.ant-modal-confirm-btns .ant-btn.om-rewind-ok:hover {
  background: #16a34a; border-color: #16a34a;
}
.ant-modal-confirm-btns .ant-btn.om-rewind-ok:hover { background: #15803d; border-color: #15803d; }

/* 弹框框架样式（teleport 到 body，需全局作用域，用 wrap-class 限定） */
.ops-workbench .ant-modal-content { padding: 0; overflow: hidden; border-radius: 14px; }
.ops-workbench .ant-modal-header {
  padding: 14px 20px; margin-bottom: 0;
  border-bottom: 1px solid var(--border-card, rgba(128,128,128,.16));
  background: linear-gradient(180deg, rgba(22,119,255,.06), transparent);
}
.ops-workbench .ant-modal-close { top: 14px; right: 16px; }
.owm-title { display: flex; align-items: center; gap: 11px; padding-right: 34px; }
/* 折叠开关与 Logo 合并为一个按钮：默认显示中性标识，悬停时整体切换为折叠按钮的观感 */
.owm-logo {
  flex-shrink: 0; position: relative; overflow: hidden;
  width: 36px; height: 36px; padding: 0; cursor: pointer;
  display: inline-grid; place-items: center;
  border: 1px solid rgba(255, 255, 255, .08); border-radius: 10px;
  color: #f7f8fa; background: #17181c;
  box-shadow: inset 0 1px 0 rgba(255, 255, 255, .06), 0 4px 12px rgba(0, 0, 0, .26);
  transition: background .18s ease, color .18s ease, border-color .18s ease;
}
.owm-logo-btn:hover,
.owm-logo-btn:focus-visible {
  color: #dfe3ea;
  background: #23252c;
  border-color: rgba(255, 255, 255, .22);
}
.owm-logo-btn:focus-visible { outline: 2px solid rgba(148, 163, 184, .6); outline-offset: 2px; }
.owm-logo-mark,
.owm-logo-fold {
  position: absolute; inset: 0; display: grid; place-items: center;
  transition: opacity .16s ease, transform .16s ease;
}
.owm-logo-mark svg { width: 26px; height: 26px; display: block; }
.owm-logo-fold { opacity: 0; transform: scale(.82); font-size: 16px; }
.owm-logo-btn:hover .owm-logo-mark,
.owm-logo-btn:focus-visible .owm-logo-mark { opacity: 0; transform: scale(.8); }
.owm-logo-btn:hover .owm-logo-fold,
.owm-logo-btn:focus-visible .owm-logo-fold { opacity: 1; transform: scale(1); }
.owm-name { display: flex; flex-direction: column; gap: 1px; line-height: 1.3; min-width: 0; }
.owm-name b { font-size: 15px; color: var(--color-ink, #fff); }
.owm-name small { font-size: 11px; font-weight: 400; color: var(--color-slate, #999); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }

/* ---- 可用工具悬浮清单（teleport 到 body，需非 scoped 样式） ----
   与大弹框拉开层级：独立浮层底色 + 描边 + 深阴影 + 品牌色标题带，
   让它读起来是「从输入区弹出的小浮卡」，而不是弹框里的另一块内容 */
.om-tools-pop {
  --om-pop-bg: #ffffff;
  --om-pop-border: #d8e2f2;
  --om-pop-head: linear-gradient(180deg, #f1f6ff, #ffffff);
  --om-pop-shadow: 0 26px 56px -18px rgba(15, 23, 42, .34), 0 8px 18px rgba(15, 23, 42, .10);
}
html[data-theme='dark'] .om-tools-pop {
  --om-pop-bg: #242833;
  --om-pop-border: rgba(148, 163, 184, .34);
  --om-pop-head: linear-gradient(180deg, #2c3340, #242833);
  --om-pop-shadow: 0 30px 68px -20px rgba(0, 0, 0, .82), 0 10px 24px rgba(0, 0, 0, .5);
}
.om-tools-pop .ant-popover-inner {
  padding: 0; overflow: hidden; border-radius: 12px;
  background: var(--om-pop-bg);
  border: 1px solid var(--om-pop-border);
  box-shadow: var(--om-pop-shadow);
}
.om-tools-panel { display: flex; flex-direction: column; }
.om-tools-head {
  display: flex; align-items: center; gap: 8px;
  padding: 9px 9px 9px 13px;
  background: var(--om-pop-head);
  border-bottom: 1px solid var(--om-pop-border);
}
.om-tools-ico {
  flex-shrink: 0; width: 22px; height: 22px; border-radius: 7px;
  display: inline-grid; place-items: center; font-size: 12px; color: #fff;
  background: linear-gradient(135deg, #1677ff, #6a5cff);
  box-shadow: 0 4px 10px rgba(22, 119, 255, .28);
}
.om-tools-title { flex-shrink: 0; font-size: 13px; font-weight: 600; color: var(--color-ink, #e6e6e6); }
.om-tools-count {
  flex-shrink: 0; min-width: 24px; height: 18px; padding: 0 6px; border-radius: 999px;
  display: inline-flex; align-items: center; justify-content: center;
  font-size: 11px; font-weight: 600; font-variant-numeric: tabular-nums;
  color: #1e40af; background: rgba(30, 64, 175, .09);
}
html[data-theme='dark'] .om-tools-count { color: #93c5fd; background: rgba(96, 165, 250, .18); }
.om-tools-close {
  margin-left: auto; flex-shrink: 0; width: 24px; height: 24px; padding: 0;
  border: 0; border-radius: 50%; background: transparent; cursor: pointer;
  display: inline-grid; place-items: center; font-size: 11px; color: var(--color-slate, #94a3b8);
  transition: background .15s, color .15s;
}
.om-tools-close:hover { background: rgba(128, 128, 128, .18); color: var(--color-ink, #e6e6e6); }
.om-tools-body { padding: 10px 12px 12px; }
.om-tools-search { width: 100%; }
.om-tools-tip { margin: 7px 2px 8px; font-size: 11px; color: var(--color-slate, #94a3b8); }
.om-tools-warn { color: #d46b08; }
.om-tools-scroll { max-height: min(44vh, 336px); overflow-y: auto; padding-right: 2px; }
.om-tools-group {
  margin: 8px 0 4px; padding-top: 7px; border-top: 1px solid rgba(128,128,128,.16);
  font-size: 11px; font-weight: 600; color: var(--color-slate, #94a3b8); letter-spacing: .02em;
}
.om-tools-scroll > .om-tools-group:first-child { margin-top: 0; padding-top: 0; border-top: 0; }
.om-tool-row { padding: 5px 0; border-bottom: 1px solid rgba(128,128,128,.1); }
.om-tool-row:last-child { border-bottom: 0; }
.om-tool-name { display: flex; align-items: center; gap: 6px; }
.om-tool-name .mono { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12px; font-weight: 600; color: var(--color-ink, #e6e6e6); }
.om-tool-tag { margin: 0; font-size: 10px; line-height: 16px; }
.om-tool-desc { margin-top: 1px; font-size: 11px; line-height: 1.45; color: var(--color-slate, #94a3b8); white-space: normal; }
.om-tools-empty { padding: 26px 0; text-align: center; font-size: 12px; color: var(--color-slate, #94a3b8); }

/* ---- 输入区胶囊下拉菜单（teleport 到 body，需非 scoped 样式） ---- */
.om-pill-menu { min-width: 190px; padding: 4px; border-radius: 10px; }
.om-pill-menu .ant-menu-item,
.om-pill-menu .ant-dropdown-menu-item {
  height: auto; line-height: 1.35; margin: 0; padding: 7px 9px !important; border-radius: 8px;
}
.om-pill-menu .om-mode-opt { display: flex; align-items: center; gap: 9px; }
.om-pill-menu .om-mode-dot { width: 7px; height: 7px; border-radius: 50%; flex-shrink: 0; }
.om-mode-dot.dot-observe { background: var(--color-action-blue, #1677ff); }
.om-mode-dot.dot-confirm { background: #f59e0b; }
.om-mode-dot.dot-auto { background: #ef4444; }
.om-pill-menu .om-mode-txt { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 1px; }
.om-pill-menu .om-mode-txt b { font-size: 12.5px; font-weight: 600; color: var(--color-ink, #e6e6e6); }
.om-pill-menu .om-mode-txt small { font-size: 11px; color: var(--color-slate, #94a3b8); }
.om-pill-menu .om-mode-check { font-size: 12px; color: var(--color-action-blue, #1677ff); flex-shrink: 0; }
.om-pill-menu .ant-menu-item-selected,
.om-pill-menu .ant-dropdown-menu-item-selected { background: transparent !important; }
.om-pill-menu .ant-menu-item:hover,
.om-pill-menu .ant-dropdown-menu-item:hover { background: rgba(128,128,128,.14) !important; }
.om-host-menu { max-height: 300px; overflow-y: auto; min-width: 180px; }
/* 文件定位主机选择：轻量确认层（不打断会话阅读，选完即走） */
.om-fpick-mask { position: fixed; inset: 0; z-index: 1200; background: transparent; }
.om-fpick {
  position: fixed; z-index: 1201; box-sizing: border-box; padding: 10px;
  border: 1px solid var(--border-card); border-radius: 10px; background: var(--surface-card);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.18);
}
.om-fpick-title { font-size: 12px; color: var(--color-slate); margin-bottom: 6px; }
.om-fpick-path {
  font-family: ui-monospace, Consolas, monospace; font-size: 12px; color: var(--color-ink);
  padding: 5px 8px; margin-bottom: 8px; border-radius: 6px; background: rgba(128, 128, 128, 0.1);
  word-break: break-all; max-height: 66px; overflow-y: auto;
}
.om-fpick-list { display: flex; flex-direction: column; gap: 2px; max-height: 240px; overflow-y: auto; }
.om-fpick-item {
  display: flex; align-items: center; gap: 8px; width: 100%; padding: 7px 8px; text-align: left;
  border: none; border-radius: 6px; background: transparent; color: var(--color-ink);
  font-size: 13px; cursor: pointer;
}
.om-fpick-item:hover { background: rgba(22, 119, 255, 0.1); }
.om-fpick-item.is-default { background: rgba(22, 119, 255, 0.08); }
.om-fpick-item.is-off { opacity: 0.55; }
.om-fpick-ico { color: #f59e0b; }
.om-fpick-name { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.om-fpick-tag { font-size: 11px; color: #1677ff; background: rgba(22, 119, 255, 0.12); border-radius: 4px; padding: 0 5px; }
.om-fpick-off { font-size: 11px; color: var(--color-slate); }
.om-fpick-empty { font-size: 12px; color: var(--color-slate); padding: 6px 8px; }
.om-pill-menu .om-host-none { color: var(--color-slate, #94a3b8); }
/* 思考强度菜单：中文名 + 原始 reasoning_effort 值 */
.om-pill-menu .om-effort-opt { display: flex; align-items: baseline; gap: 8px; }
.om-pill-menu .om-effort-name { font-size: 12.5px; font-weight: 600; color: var(--color-ink, #e6e6e6); }
.om-pill-menu .om-effort-raw { font-size: 11px; color: var(--color-slate, #94a3b8); font-family: ui-monospace, Consolas, monospace; }
.om-pill-menu .om-effort-opt .om-mode-check { margin-left: auto; }
.om-pill-effort { font-weight: 600; }
</style>
