<template>
  <!-- 设置页「运维Agent」下拉二级菜单选中后渲染的单页内容；
       page 由父组件（SettingsPage 的下拉菜单）决定，本组件不再自带子标签 -->
  <a-card v-if="page === 'llm'" size="small" title="模型配置（OpenAI 兼容）" class="ai-card ai-card-narrow">
    <a-form layout="vertical">
      <a-form-item label="API 地址 BaseURL">
        <a-input v-model:value="llm.baseURL" placeholder="https://api.deepseek.com" />
      </a-form-item>
      <a-form-item :label="llm.apiKeySet ? 'API Key（留空沿用）' : 'API Key'">
        <!-- autocomplete=new-password：抑制浏览器密码管理器自动回填（保存后重开应保持为空，留空即沿用） -->
        <a-input-password v-model:value="llmApiKey" autocomplete="new-password" :placeholder="llm.apiKeySet ? '••••••' : 'sk-…（本地模型如 Ollama 可留空）'" />
      </a-form-item>
      <a-form-item label="模型名">
        <a-input v-model:value="llm.model" placeholder="deepseek-chat / qwen-plus / glm-4-flash …" />
      </a-form-item>
      <a-form-item label="上下文窗口（tokens）">
        <a-input-number v-model:value="llm.contextTokens" :min="4096" :step="10000" style="width: 100%" />
        <p class="ai-hint">用于估算上下文占用与自动压缩时机（超过 75% 触发压缩；超限时强制压缩后重试）。默认 300000</p>
      </a-form-item>
      <!-- 思考强度：可增删的候选列表 + 默认值；默认值被移除时保存自动回落（先高后低） -->
      <a-form-item label="思考强度">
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
            placeholder="新增强度（如 xhigh / none）"
            @press-enter="addEffort"
          />
          <a-button size="small" @click="addEffort">添加</a-button>
        </a-space>
        <p class="ai-hint">
          按 OpenAI 兼容的 reasoning_effort 字段原样发送。内置档位强度固定
          （none &lt; minimal &lt; low &lt; medium &lt; high &lt; xhigh &lt; max），自定义值排在预设之后、按添加顺序（越靠后越强）；
          可移除任意档位，也可添加网关支持的自定义值。
        </p>
        <div class="ai-eff-legend">
          <div class="ai-eff-legend-title">档位说明</div>
          <div v-for="d in EFFORT_DOCS" :key="d.key" class="ai-eff-legend-row">
            <span class="ai-eff-legend-key">{{ d.key }}</span>
            <span class="ai-eff-legend-name">{{ d.name }}</span>
            <span class="ai-eff-legend-desc">{{ d.desc }}</span>
          </div>
        </div>
        <div class="ai-eff-default">
          <span class="ai-eff-default-label">默认思考强度</span>
          <a-select v-model:value="llm.defaultReasoningEffort" class="ai-eff-select" :options="effortOptions" />
          <span class="ai-hint ai-eff-default-hint">新会话、事件与巡检默认使用；默认「模型默认」不发送 reasoning_effort，由模型/网关自身决定。该值被移除时自动落到更高档，没有更高再落到更低档。</span>
        </div>
      </a-form-item>
      <a-space>
        <a-button :loading="testing" @click="doTest">测试连通</a-button>
        <a-button type="primary" :loading="savingLLM" @click="saveLLM">保存模型配置</a-button>
      </a-space>
      <p class="ai-hint">兼容 DeepSeek / 通义 / GLM / Kimi / OpenRouter / one-api / Ollama 等 OpenAI 协议服务；带版本路径请填完整（如 GLM 填 https://open.bigmodel.cn/api/paas/v4）。</p>
    </a-form>
  </a-card>

  <a-card v-else-if="page === 'agent'" size="small" title="事件与防御" class="ai-card ai-card-narrow">
    <a-alert
      type="info"
      show-icon
      message="事件触发：勾选的事件发生时，Agent 会自动创建会话分析并按「事件会话防御模式」行动。主动防御默认关闭，请按需开启。"
      style="margin-bottom: 14px"
    />
    <a-form layout="vertical">
      <a-form-item label="事件自动分析">
        <a-switch v-model:checked="agent.eventEnabled" />
        <span class="ai-switch-hint">开启后按下方勾选的事件自动创建会话</span>
      </a-form-item>
      <a-form-item label="监听事件">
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
        <p class="ai-hint">主机安全与 Web 攻击已按具体事件细分（SSH 爆破 / SSH 疑似爆破成功 / 敏感路径扫描 / Web 暴力破解 / CC / L4 / 面板登录爆破 / 站点失血等），可单独勾选；「主机安全」「Web 攻击」组使用下方「攻击事件防御模式」，「站点异常」与其他事件使用「事件会话防御模式」。</p>
      </a-form-item>
      <a-form-item label="事件会话防御模式">
        <a-radio-group v-model:value="agent.defenseMode">
          <a-radio value="observe">仅观察（分析+通知+建议）</a-radio>
          <a-radio value="confirm">执行前确认（处置需人工确认）</a-radio>
          <a-radio value="auto">自动处置（全程审计）</a-radio>
        </a-radio-group>
        <p class="ai-hint">防御模式是会话级设置，这里只决定事件自动创建的会话；手动会话在工作台创建时选择（空闲可切换），定时巡检任务在任务里各自指定。</p>
      </a-form-item>
      <a-form-item label="攻击事件防御模式">
        <a-radio-group v-model:value="agent.attackMode">
          <a-radio value="auto">自动处置（推荐）</a-radio>
          <a-radio value="confirm">执行前确认</a-radio>
          <a-radio value="observe">仅观察</a-radio>
        </a-radio-group>
        <p class="ai-hint">攻击类事件（SSH 爆破、web 爆破/CC、面板登录爆破等）时效性强，默认单独用「自动处置」：Agent 直接执行封禁延长、基线排查等动作并全程留痕，不受上方「事件会话防御模式」影响。</p>
      </a-form-item>
      <a-form-item label="事件会话思考强度">
        <a-select v-model:value="agent.reasoningEffort" class="ai-eff-select" :options="eventEffortOptions" />
        <p class="ai-hint">
          事件自动创建的会话（含攻击事件）使用的模型思考强度：「跟随模型配置默认」取上方模型配置的默认值；
          选「模型默认」则不发送 reasoning_effort，由模型自身决定。手动会话用下方「自定义会话思考强度」作默认，仍可在工作台逐个切换。
        </p>
      </a-form-item>
      <a-form-item label="自定义会话思考强度">
        <a-select v-model:value="agent.customEffort" class="ai-eff-select" :options="eventEffortOptions" />
        <p class="ai-hint">
          工作台手动新建会话的默认思考强度（在输入框上方仍可逐个切换）：「跟随模型配置默认」= 用上方模型配置的默认值；
          选「模型默认」则不发送 reasoning_effort。与事件会话分开配：事件是无人值守的自动响应，手动会话是人工排查场景。
        </p>
      </a-form-item>
      <a-form-item>
        <a-switch v-model:checked="agent.allowSSHExec" />
        <span class="ai-switch-hint">允许 Agent 通过 SSH 在主机上执行任意命令（高危总开关，默认关闭；仍受会话防御模式约束：仅观察不提供该工具，执行前确认需人工放行）</span>
      </a-form-item>
      <a-form-item>
        <a-switch v-model:checked="agent.allowDestructive" />
        <span class="ai-switch-hint">允许「自动处置」模式执行危险动作（删除/恢复/防火墙 apply/panic 等，默认关闭；关闭时这些动作只能在「执行前确认」模式由人工确认）</span>
      </a-form-item>
      <a-button type="primary" :loading="savingAgent" @click="saveAgent">保存事件与防御配置</a-button>
    </a-form>
  </a-card>

  <a-card v-else-if="page === 'session'" size="small" title="会话配置" class="ai-card ai-card-narrow">
    <a-form layout="vertical">
      <a-form-item label="会话保留时长">
        <a-select v-model:value="agent.sessionRetentionDays" style="max-width: 240px">
          <a-select-option :value="0">永久保留</a-select-option>
          <a-select-option :value="7">保留 7 天</a-select-option>
          <a-select-option :value="30">保留 30 天</a-select-option>
          <a-select-option :value="90">保留 90 天</a-select-option>
          <a-select-option :value="365">保留 365 天</a-select-option>
        </a-select>
        <p class="ai-hint">会话与消息长期积累会占用存储：超过保留期的会话由全局定时清理任务每天自动删除（进行中/待确认的会话不受影响）。默认永久保留。</p>
      </a-form-item>
      <a-button type="primary" :loading="savingAgent" @click="saveAgent">保存会话配置</a-button>
    </a-form>
  </a-card>

  <a-card v-else-if="page === 'kb'" size="small" title="运维知识库" class="ai-card">
    <a-alert
      type="info"
      show-icon
      message="人工维护的操作规范/手册/约定（区别于 Agent 自动积累的长期记忆）。Agent 会话中可用 kb_search 检索、kb_read 查看全文；勾选「常驻」的条目会在每次会话（含事件与巡检会话）自动注入系统提示词，常驻总量上限 2 万字符，超出部分 Agent 仍可通过工具查询。"
      style="margin-bottom: 12px"
    />
    <div class="ai-kb-bar">
      <a-input-search v-model:value="kbQuery" placeholder="搜索标题 / 标签 / 内容" size="small" style="max-width: 240px" allow-clear @search="loadKnowledge(kbQuery)" />
      <a-button size="small" type="primary" @click="openKB(null)"><PlusOutlined /> 新建知识</a-button>
    </div>
    <div class="ai-kb-list">
      <div v-for="k in knowledge" :key="k.id" class="ai-kb-row">
        <div class="ai-kb-main">
          <div class="ai-kb-top">
            <b class="ai-kb-title">{{ k.title }}</b>
            <a-tag v-if="k.persistent" color="gold" style="margin-right: 0">常驻</a-tag>
            <a-tag v-for="t in kbTagList(k.tags)" :key="t" style="margin-right: 0">{{ t }}</a-tag>
          </div>
          <div class="ai-kb-content">{{ k.content }}</div>
          <div class="ai-kb-time">更新：{{ fmtTime(k.updatedAt) }}</div>
        </div>
        <a-space size="4">
          <a-button size="small" @click="openKB(k)">编辑</a-button>
          <a-popconfirm title="删除该知识条目？" @confirm="removeKnowledge(k.id)">
            <a-button size="small" danger>删除</a-button>
          </a-popconfirm>
        </a-space>
      </div>
      <div v-if="!knowledge.length" class="ai-mem-empty">暂无知识条目。可添加操作规范、故障处理手册、面板使用约定等，供 Agent 会话中查阅</div>
    </div>
  </a-card>

  <a-card v-else-if="page === 'memory'" size="small" title="长期记忆" class="ai-card ai-card-fill">
    <div class="ai-mem-bar">
      <a-input-search v-model:value="memQuery" placeholder="搜索记忆" size="small" @search="loadMemories(memQuery)" />
    </div>
    <div class="ai-mem-list">
      <div
        v-for="m in memories"
        :key="m.id"
        class="ai-mem-row ai-mem-row-click"
        role="button"
        tabindex="0"
        title="点击预览完整记忆"
        @click="openMemory(m)"
        @keydown.enter="openMemory(m)"
      >
        <div class="ai-mem-main">
          <div class="ai-mem-key">{{ m.key }} <a-tag v-if="m.scope === 'host'" style="margin-right: 0">主机#{{ m.refId }}</a-tag></div>
          <div class="ai-mem-content">{{ m.content }}</div>
        </div>
        <!-- 删除按钮独立命中，避免点它时同时打开预览 -->
        <a-popconfirm title="删除这条记忆？" @confirm="deleteMemory(m.id)">
          <a class="ai-mem-del" @click.stop><DeleteOutlined /></a>
        </a-popconfirm>
      </div>
      <div v-if="!memories.length" class="ai-mem-empty">暂无记忆（Agent 会话中会自动积累）</div>
    </div>
  </a-card>

  <a-card v-else-if="page === 'inspect'" size="small" title="定时巡检" class="ai-card">
    <a-alert
      type="info"
      show-icon
      message="到点自动创建巡检会话：Agent 按勾选的巡检项自查并输出报告（含摘要通知）。巡检走智能体能力，需先配置好模型；每个任务可单独指定防御模式。"
      style="margin-bottom: 12px"
    />
    <div class="ai-inspect-bar">
      <a-button size="small" type="primary" @click="openInspect(null)"><PlusOutlined /> 新建巡检任务</a-button>
    </div>
    <div class="ai-inspect-list">
      <div v-for="t in inspects" :key="t.id" class="ai-inspect-row">
        <div class="ai-inspect-main">
          <div class="ai-inspect-top">
            <a-switch size="small" :checked="t.enabled" @change="(v: any) => toggleInspect(t, !!v)" />
            <b class="ai-inspect-name">{{ t.name }}</b>
            <code class="ai-inspect-cron">{{ t.cron }}</code>
          </div>
          <div class="ai-inspect-meta">
            <a-tag :color="modeColor(t.defenseMode)" style="margin-right: 4px">{{ opsModeLabel(t.defenseMode) || '默认模式' }}</a-tag>
            <a-tag v-for="k in t.items" :key="k" style="margin-right: 4px">{{ itemTitle(k) }}</a-tag>
            <span class="ai-inspect-next">下次：{{ fmtNext(t.next) }}</span>
          </div>
        </div>
        <a-space size="4">
          <a-tooltip title="立即执行一次">
            <a-button size="small" :loading="runningId === t.id" @click="runNow(t)"><ThunderboltOutlined /></a-button>
          </a-tooltip>
          <a-button size="small" @click="openInspect(t)">编辑</a-button>
          <a-popconfirm title="删除该巡检任务？" @confirm="removeInspect(t.id)">
            <a-button size="small" danger>删除</a-button>
          </a-popconfirm>
        </a-space>
      </div>
      <div v-if="!inspects.length" class="ai-mem-empty">暂无巡检任务</div>
    </div>
  </a-card>

  <a-card v-else-if="page === 'extmcp'" size="small" title="外部 MCP（第三方工具）" class="ai-card">
    <a-alert
      type="info"
      show-icon
      message="接入第三方 MCP Server（GitHub、文件系统、数据库等），其工具只在运维 Agent 会话内可用，不会暴露到面板对外 /mcp 端点。支持 Streamable HTTP、旧版 HTTP+SSE 与本机 stdio 命令。工具数量不设上限，同步到的工具会全部注入 Agent；外部工具默认按处置类处理：只有人工标记为「只读」的工具才允许在仅观察模式使用；巡检/事件等后台会话默认禁用外部处置类工具。"
      style="margin-bottom: 12px"
    />
    <div class="ai-ext-global">
      <a-switch :checked="extAllowStdio" :loading="extStdioSaving" @change="(v: any) => toggleAllowStdio(!!v)" />
      <span class="ai-switch-hint">
        允许 stdio（本机进程）MCP。开启后 Agent 可在面板容器内执行任意配置的命令，属高风险能力，仅在你信任配置来源时开启。
      </span>
    </div>
    <div class="ai-ext-bar">
      <a-button size="small" type="primary" @click="openExt(null)"><PlusOutlined /> 添加 Server</a-button>
      <a-button size="small" @click="openExtImport"><ImportOutlined /> JSON 导入</a-button>
      <a-button size="small" :loading="extLoading" @click="loadExt">刷新状态</a-button>
    </div>
    <div class="ai-ext-list">
      <div v-for="s in extServers" :key="s.id" class="ai-ext-row">
        <div class="ai-ext-main">
          <div class="ai-ext-top">
            <a-badge :status="extBadge(s)" />
            <b class="ai-ext-name">{{ s.name }}</b>
            <code class="ai-ext-id">{{ s.id }}</code>
            <a-tag color="blue" style="margin-right: 0">{{ extTransportLabel(s.transport) }}</a-tag>
            <a-tag v-if="!s.enabled" style="margin-right: 0">已停用</a-tag>
            <a-tag v-if="s.toolMode === 'readonly'" color="green" style="margin-right: 0">只读白名单</a-tag>
            <a-tag v-if="s.allowBackgroundAuto" color="orange" style="margin-right: 0">后台可执行处置</a-tag>
          </div>
          <div class="ai-ext-url">{{ s.transport === 'stdio' ? [s.command, ...(s.args || [])].join(' ') : s.url }}</div>
          <div class="ai-ext-meta">
            工具 {{ s.status.toolCount }} 个 · 只读 {{ s.status.readOnlyCount }} 个 · 同步 {{ syncedText(s) }}
            <span v-if="s.status.protocol"> · 协议 {{ s.status.protocol }}</span>
          </div>
          <div v-if="s.status.error" class="ai-ext-err">同步错误：{{ s.status.error }}</div>
          <div v-if="s.status.lastCallError" class="ai-ext-err">最近调用：{{ s.status.lastCallError }}</div>
        </div>
        <a-space size="4" wrap>
          <a-button size="small" :loading="extSyncId === s.id" @click="syncExt(s.id)">同步工具</a-button>
          <a-button size="small" @click="openExt(s)">编辑</a-button>
          <a-popconfirm title="删除该 Server？" @confirm="removeExt(s.id)">
            <a-button size="small" danger>删除</a-button>
          </a-popconfirm>
        </a-space>
      </div>
      <div v-if="!extServers.length" class="ai-mem-empty">
        尚未配置外部 MCP Server。可点「JSON 导入」粘贴 Claude/Cursor/VS Code 的 MCP 配置，或手动添加。
      </div>
    </div>
  </a-card>

  <!-- 外部 MCP JSON 导入 -->
  <a-modal v-model:open="extImportOpen" title="从 JSON 导入 MCP" :width="680" :confirm-loading="extImporting" ok-text="导入" @ok="doImportExt">
    <a-alert
      type="warning"
      show-icon
      message="支持 mcpServers / servers / mcp 包装，或直接粘贴单个 Server 对象、name→对象映射。含 token/secret/password 等键名的 Header/Env 会自动加密保存；stdio Server 需先在上方开启「允许 stdio」。"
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
      <a-checkbox v-model:checked="extImportOverwrite">覆盖同 ID 的已有 Server</a-checkbox>
      <a-checkbox v-model:checked="extImportAllowPrivate">允许导入私网/回环 URL</a-checkbox>
    </div>
    <div v-if="extImportResult" class="ai-ext-import-result">
      <b>导入完成</b>：新增 {{ extImportResult.added.length }}，更新 {{ extImportResult.updated.length }}，跳过 {{ extImportResult.skipped.length }}。
      <div v-if="extImportResult.added.length">新增：{{ extImportResult.added.join('、') }}</div>
      <div v-if="extImportResult.updated.length">更新：{{ extImportResult.updated.join('、') }}</div>
      <div v-if="extImportResult.skipped.length">跳过：{{ extImportResult.skipped.join('、') }}</div>
    </div>
  </a-modal>

  <!-- 外部 MCP Server 编辑弹窗 -->
  <a-modal v-model:open="extOpen" :title="extEditing ? '编辑外部 MCP Server' : '添加外部 MCP Server'" :width="760" :confirm-loading="extSaving" @ok="saveExt">
    <a-form layout="vertical">
      <div class="ai-ext-grid">
        <a-form-item label="Server ID（工具前缀，创建后不可改）" required>
          <a-input v-model:value="extForm.id" :disabled="extEditing" placeholder="github" />
        </a-form-item>
        <a-form-item label="显示名称" required>
          <a-input v-model:value="extForm.name" placeholder="GitHub" />
        </a-form-item>
        <a-form-item label="传输类型">
          <a-select v-model:value="extForm.transport" style="width: 100%">
            <a-select-option value="http">Streamable HTTP（推荐）</a-select-option>
            <a-select-option value="sse">HTTP+SSE（旧版）</a-select-option>
            <a-select-option value="stdio">stdio（本机命令）</a-select-option>
          </a-select>
        </a-form-item>
      </div>

      <template v-if="extForm.transport !== 'stdio'">
        <a-form-item :label="extForm.transport === 'sse' ? 'SSE 端点（旧版 HTTP+SSE）' : 'MCP 端点（Streamable HTTP）'" required>
          <a-input v-model:value="extForm.url" placeholder="https://api.githubcopilot.com/mcp/" />
          <p v-if="extForm.transport === 'http'" class="ai-hint">Streamable HTTP：单端点，支持会话恢复与 JSON/SSE 响应。</p>
          <p v-else class="ai-hint">旧版 HTTP+SSE：先 GET 建立事件流，服务端下发 endpoint 后再 POST 消息。</p>
        </a-form-item>
        <div class="ai-ext-grid">
          <a-form-item label="鉴权方式">
            <a-select v-model:value="extForm.authMode" style="width: 100%">
              <a-select-option value="none">无需鉴权</a-select-option>
              <a-select-option value="bearer">Bearer Token</a-select-option>
              <a-select-option value="header">自定义请求头</a-select-option>
            </a-select>
          </a-form-item>
          <a-form-item v-if="extForm.authMode !== 'none'" :label="extForm.authMode === 'bearer' ? 'Token（留空沿用）' : '鉴权头名'">
            <a-input-password
              v-if="extForm.authMode === 'bearer'"
              v-model:value="extForm.token"
              autocomplete="new-password"
              :placeholder="extEditing ? '••••••（留空沿用）' : 'ghp_…'"
            />
            <a-input v-else v-model:value="extForm.authHeader" placeholder="X-Api-Key" />
          </a-form-item>
          <a-form-item v-if="extForm.authMode === 'header'" label="鉴权头值（留空沿用）">
            <a-input-password v-model:value="extForm.token" autocomplete="new-password" placeholder="••••••" />
          </a-form-item>
        </div>
        <div v-if="extEditing && extForm.authMode !== 'none'" class="ai-ext-clear">
          <a-checkbox v-model:checked="extClearToken">清除已保存的鉴权值</a-checkbox>
        </div>
      </template>

      <template v-else>
        <a-form-item label="命令（直接 exec，不经 shell）" required>
          <a-input v-model:value="extForm.command" placeholder="npx" />
        </a-form-item>
        <a-form-item label="参数（每行一个；含空格也按单参数传递）">
          <a-textarea v-model:value="extArgsText" :rows="3" placeholder="-y&#10;@modelcontextprotocol/server-github" />
        </a-form-item>
        <a-form-item label="工作目录（可选）">
          <a-input v-model:value="extForm.cwd" placeholder="/opt/mcp" />
        </a-form-item>
        <a-form-item label="环境变量（每行 KEY=VALUE；普通变量）">
          <a-textarea v-model:value="extEnvText" :rows="2" placeholder="LOG_LEVEL=info" />
        </a-form-item>
        <a-form-item label="敏感环境变量（每行 KEY=VALUE；已有值留空=沿用，删除整行=移除）">
          <a-textarea v-model:value="extSecretEnvText" :rows="2" placeholder="GITHUB_TOKEN=ghp_xxx" />
        </a-form-item>
        <a-alert type="warning" show-icon message="stdio 子进程仅继承 PATH/HOME/TMP 等基础环境，不传 ZJPANEL_SECRET_KEY 等面板环境变量；命令本身仍以面板进程权限运行。" style="margin-bottom: 12px" />
      </template>

      <a-collapse ghost style="margin-bottom: 12px">
        <a-collapse-panel key="adv" header="高级：请求头 / 超时 / 代理 / 工具范围">
          <template v-if="extForm.transport !== 'stdio'">
            <a-form-item label="普通请求头（每行 Key: Value，如 X-MCP-Toolsets: repos,issues）">
              <a-textarea v-model:value="extHeadersText" :rows="2" placeholder="X-MCP-Toolsets: repos,issues,pull_requests" />
            </a-form-item>
            <a-form-item label="敏感请求头（每行 Key: Value；已有值留空=沿用，删除整行=移除）">
              <a-textarea v-model:value="extSecretText" :rows="2" placeholder="X-Api-Secret: 值" />
            </a-form-item>
          </template>
          <div class="ai-ext-grid">
            <a-form-item label="单次调用超时（秒）">
              <a-input-number v-model:value="extForm.timeoutSec" :min="5" :max="120" style="width: 100%" />
            </a-form-item>
          </div>
          <template v-if="extForm.transport !== 'stdio'">
            <a-form-item label="出站代理（可选）">
              <a-input v-model:value="extForm.proxy" placeholder="http://127.0.0.1:7890（境内访问 GitHub 远端通常需要）" />
              <p class="ai-hint">仅支持 http/https 代理；配置代理后目标域名解析交给代理，但目标 host 字面量仍做私网校验。</p>
            </a-form-item>
            <a-form-item>
              <a-switch v-model:checked="extForm.allowPrivate" />
              <span class="ai-switch-hint">允许访问私网/回环地址（自建内网 MCP 才打开；默认禁止，防 SSRF）</span>
            </a-form-item>
          </template>
          <a-form-item>
            <a-switch v-model:checked="extForm.allowBackgroundAuto" />
            <span class="ai-switch-hint">允许后台任务（巡检/事件）直接执行该 Server 的处置类工具（默认关闭）</span>
          </a-form-item>
        </a-collapse-panel>
      </a-collapse>
      <a-form-item label="工具范围">
        <a-radio-group v-model:value="extForm.toolMode">
          <a-radio value="all">全部工具（未标记只读的按处置类）</a-radio>
          <a-radio value="readonly">只注入「只读」工具</a-radio>
        </a-radio-group>
        <p class="ai-hint">「只读」是唯一授权依据；服务端 annotations 仅用于预填建议，不能直接决定权限。</p>
        <p v-if="extForm.toolMode === 'all' && extReadOnlySet.size === 0" class="ai-hint" style="color: #d46b08">
          当前没有标记任何只读工具：全部按处置类，仅观察模式下不可用。
        </p>
      </a-form-item>
      <a-form-item label="工具选择（先拉取，再勾选启用/只读）">
        <a-space style="margin-bottom: 8px">
          <a-button size="small" :loading="extTesting" @click="testExt">拉取工具 / 测试连通</a-button>
          <a-button v-if="extTools.length" size="small" @click="presetReadOnly">按 annotations 预选只读</a-button>
          <span v-if="extTestError" class="ai-ext-test-err">{{ extTestError }}</span>
        </a-space>
        <div v-if="extTools.length" class="ai-ext-tools">
          <div class="ai-ext-tool-head"><span>工具</span><span>启用</span><span>只读</span></div>
          <div v-for="t in extTools" :key="t.name" class="ai-ext-tool-row">
            <div class="ai-ext-tool-name">
              <b>{{ t.name }}</b>
              <a-tag v-if="t.readOnlyHint" color="green" style="margin-left: 6px">服务端称只读</a-tag>
              <a-tag v-if="t.destructiveHint" color="red" style="margin-left: 4px">破坏性</a-tag>
              <div class="ai-ext-tool-desc">{{ t.description }}</div>
            </div>
            <a-checkbox :checked="extEnabledSet.has(t.name)" @change="(e: any) => setExtEnabled(t.name, !!e.target.checked)" />
            <a-checkbox :checked="extReadOnlySet.has(t.name)" @change="(e: any) => setExtReadOnly(t.name, !!e.target.checked)" />
          </div>
        </div>
        <div v-else class="ai-ext-tools-empty">
          {{ extEditing ? '点击「拉取工具」加载远端工具清单；已选：' + extSelectionSummary : '先填写端点/命令与鉴权，再拉取工具清单' }}
        </div>
      </a-form-item>
      <a-form-item label="启用">
        <a-switch v-model:checked="extForm.enabled" />
      </a-form-item>
    </a-form>
  </a-modal>

  <!-- 知识条目编辑弹窗 -->
  <a-modal v-model:open="kbOpen" :title="kbForm.id ? '编辑知识条目' : '新建知识条目'" :width="640" @ok="saveKB">
    <a-form layout="vertical">
      <a-form-item label="标题" required>
        <a-input v-model:value="kbForm.title" placeholder="如：nginx 变更操作规范" />
      </a-form-item>
      <a-form-item label="标签（逗号分隔，便于 Agent 检索）">
        <a-input v-model:value="kbForm.tags" placeholder="nginx, 证书" />
      </a-form-item>
      <a-form-item>
        <a-switch v-model:checked="kbForm.persistent" />
        <span class="ai-switch-hint">常驻知识：每次会话自动注入；请控制常驻条目总量，避免占用过多模型上下文</span>
      </a-form-item>
      <a-form-item label="内容" required>
        <a-textarea v-model:value="kbForm.content" :rows="14" placeholder="支持 Markdown。如操作步骤、故障处理流程、面板使用约定等" />
      </a-form-item>
    </a-form>
  </a-modal>

  <!-- 巡检任务编辑弹窗 -->
  <a-modal v-model:open="inspectOpen" :title="inspectForm.id ? '编辑巡检任务' : '新建巡检任务'" :width="580" @ok="saveInspect">
    <a-form layout="vertical">
      <a-form-item label="任务名称" required>
        <a-input v-model:value="inspectForm.name" placeholder="如：每日安全巡检" />
      </a-form-item>
      <a-form-item label="执行频率（crontab）" required>
        <a-input v-model:value="inspectForm.cron" placeholder="0 9 * * *" />
        <p class="ai-hint">5 段标准 crontab。示例：0 9 * * *（每天 9 点）· 0 */6 * * *（每 6 小时）· 30 8 * * 1-5（工作日 8:30）</p>
      </a-form-item>
      <a-form-item label="巡检项">
        <div class="ai-ev-list">
          <a-checkbox
            v-for="it in inspectCatalog"
            :key="it.key"
            :checked="inspectForm.items.includes(it.key)"
            @change="(ev: any) => toggleItem(it.key, !!ev.target.checked)"
          >{{ it.title }}<span class="ai-ev-topic">{{ it.hint }}</span></a-checkbox>
        </div>
      </a-form-item>
      <a-form-item label="自定义巡检指令（可选）">
        <a-textarea v-model:value="inspectForm.customPrompt" :rows="4" placeholder="如：检查 nginx 日志中 5xx 状态码占比，超过 10% 标记风险" />
        <p class="ai-hint">作为额外巡检要求写进 Agent 指令，可与固定巡检项搭配；只填此项也能创建纯自定义巡检任务</p>
      </a-form-item>
      <a-form-item label="防御模式">
        <a-select v-model:value="inspectForm.defenseMode" style="width: 100%">
          <a-select-option v-for="m in OPS_MODE_OPTIONS" :key="m.value" :value="m.value">
            {{ m.label }}（{{ m.hint }}）
          </a-select-option>
        </a-select>
        <p class="ai-hint">该任务创建的巡检会话使用的授权级别，与其他会话相互独立</p>
      </a-form-item>
      <a-form-item label="绑定主机（可选）">
        <a-select v-model:value="inspectForm.hostId" allow-clear placeholder="全部主机" style="width: 100%">
          <a-select-option v-for="h in hosts" :key="h.id" :value="h.id">{{ h.name }}</a-select-option>
        </a-select>
        <p class="ai-hint">绑定后，主机类巡检项（防御基线/资源水位）只巡检这台主机</p>
      </a-form-item>
      <a-form-item label="启用">
        <a-switch v-model:checked="inspectForm.enabled" />
      </a-form-item>
    </a-form>
  </a-modal>

  <!-- 记忆预览：列表行只做摘要，完整内容在这里看（长文本弹窗内滚动）。
       必须放在 v-if/v-else-if 链之外，否则会打断上面的条件链。 -->
  <a-modal v-model:open="memOpen" :width="760" :footer="null" :title="memPreview?.key || '记忆详情'">
    <div v-if="memPreview" class="ai-mem-detail">
      <div class="ai-mem-detail-bar">
        <a-tag :color="memPreview.scope === 'host' ? 'blue' : undefined" style="margin-right: 0">
          {{ memPreview.scope === 'host' ? `主机#${memPreview.refId}` : '全局' }}
        </a-tag>
        <span class="ai-mem-detail-time">更新：{{ fmtTime(memPreview.updatedAt) }} · {{ memPreview.content.length }} 字符</span>
        <a-button size="small" @click="copyMemory">复制内容</a-button>
      </div>
      <div class="ai-mem-detail-body">{{ memPreview.content }}</div>
    </div>
  </a-modal>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, toRefs } from 'vue'
import { message } from 'ant-design-vue'
import { DeleteOutlined, ImportOutlined, PlusOutlined, ThunderboltOutlined } from '@ant-design/icons-vue'
import { get, fmtTime } from '../api'
import {
  useOpsAgent, OPS_MODE_OPTIONS, opsModeLabel,
  DEFAULT_REASONING_EFFORTS, DEFAULT_REASONING_EFFORT, EFFORT_DOCS, EFFORT_MODEL_DEFAULT, effortLabel, resolveEffort,
  type ExtMCPServerView, type ExtMCPServerDraft, type ExtMCPToolOption, type InspectTask, type OpsEventDesc, type OpsKnowledge, type OpsMemory,
} from '../store/opsagent'

// page：当前渲染的子页（llm | agent | session | kb | memory | inspect | extmcp），由 SettingsPage 的下拉二级菜单切换
defineProps<{ page: string }>()

const api = useOpsAgent()
// 模板一律消费 toRefs 拆出的顶层 ref（自动解包的类型检查路径最稳），
// store 对象只用于脚本内调方法，避免模板上下文类型退化
const { memories, knowledge, settings, inspects, inspectCatalog, extmcp } = toRefs(api)
const loadMemories = (q?: string) => api.loadMemories(q)
const deleteMemory = (id: number) => api.deleteMemory(id)
const loadKnowledge = (q?: string) => api.loadKnowledge(q)
const removeKnowledge = (id: number) => api.deleteKnowledge(id)

const llm = ref<{
  baseURL: string; model: string; apiKeySet: boolean; contextTokens: number
  reasoningEfforts: string[]; defaultReasoningEffort: string
}>({
  baseURL: '', model: '', apiKeySet: false, contextTokens: 300000,
  reasoningEfforts: [...DEFAULT_REASONING_EFFORTS], defaultReasoningEffort: DEFAULT_REASONING_EFFORT,
})
const llmApiKey = ref('')
// 思考强度编辑：候选列表 + 新增输入
const newEffort = ref('')
// 默认值候选：首位是「模型默认（不发送）」，其后是用户维护的候选强度
const effortOptions = computed(() => [
  { value: EFFORT_MODEL_DEFAULT, label: '模型默认（不发送）' },
  ...llm.value.reasoningEfforts.filter(e => e !== EFFORT_MODEL_DEFAULT).map(e => ({ value: e, label: e })),
])
// 事件会话思考强度：空 = 跟随模型配置的默认值（不额外覆盖），其余档位与模型配置一致
const eventEffortOptions = computed(() => [
  { value: '', label: '跟随模型配置默认' },
  ...effortOptions.value,
])
function addEffort() {
  const v = newEffort.value.trim()
  if (!v) return
  if (/\s/.test(v)) { message.warning('思考强度不能包含空白'); return }
  if (v.toLowerCase() === EFFORT_MODEL_DEFAULT) { message.warning('default 为保留值（模型默认），无需添加'); return }
  if (llm.value.reasoningEfforts.includes(v)) { message.warning('该思考强度已存在'); return }
  if (llm.value.reasoningEfforts.length >= 20) { message.warning('最多 20 个思考强度'); return }
  llm.value.reasoningEfforts.push(v)
  newEffort.value = ''
}
function removeEffort(v: string) {
  if (llm.value.reasoningEfforts.length <= 1) { message.warning('至少保留一个思考强度'); return }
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
    if (!g) { g = { group: e.group || '其它', events: [] }; out.push(g) }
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
const testing = ref(false)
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
  try {
    await navigator.clipboard.writeText(text)
    message.success('已复制记忆内容')
  } catch {
    message.warning('复制失败，请手动选择复制')
  }
}

// ---- 知识库 ----
const kbQuery = ref('')
const kbOpen = ref(false)
const kbForm = ref<{ id: number; title: string; tags: string; content: string; persistent: boolean }>({ id: 0, title: '', tags: '', content: '', persistent: false })
const kbTagList = (tags: string) => (tags || '').split(/[,，]/).map(t => t.trim()).filter(Boolean)
const openKB = (k: OpsKnowledge | null) => {
  kbForm.value = k
    ? { id: k.id, title: k.title, tags: k.tags, content: k.content, persistent: !!k.persistent }
    : { id: 0, title: '', tags: '', content: '', persistent: false }
  kbOpen.value = true
}
const saveKB = async () => {
  const f = kbForm.value
  if (!f.title.trim()) { message.warning('标题必填'); return }
  if (!f.content.trim()) { message.warning('内容必填'); return }
  try {
    await api.saveKnowledge({ ...f })
    kbOpen.value = false
    message.success('知识条目已保存')
  } catch (e: any) {
    message.error(e?.response?.data?.error || '保存失败')
  }
}

// ---- 定时巡检 ----
const hosts = ref<{ id: number; name: string }[]>([])
const inspectOpen = ref(false)
const runningId = ref('')
const inspectForm = ref<InspectTask>({ id: '', name: '', cron: '', items: [], customPrompt: '', hostId: null, defenseMode: 'observe', enabled: true })

const itemTitle = (key: string) => inspectCatalog.value.find(i => i.key === key)?.title || key
const modeColor = (mode: string) => (({ observe: 'blue', confirm: 'orange', auto: 'red' }) as Record<string, string>)[mode] || 'default'
const fmtNext = (next: string) => {
  const d = new Date(next)
  if (!next || isNaN(d.getTime()) || d.getFullYear() < 2000) return '—'
  return `${d.getMonth() + 1}-${d.getDate()} ${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}
const openInspect = (t: InspectTask | null) => {
  inspectForm.value = t
    ? { id: t.id, name: t.name, cron: t.cron, items: [...t.items], customPrompt: t.customPrompt || '', hostId: t.hostId, defenseMode: t.defenseMode || 'observe', enabled: t.enabled }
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
  if (!f.name.trim()) { message.warning('任务名称必填'); return }
  if (!f.cron.trim()) { message.warning('cron 表达式必填'); return }
  if (!f.items.length && !f.customPrompt.trim()) { message.warning('至少勾选一个巡检项或填写自定义巡检指令'); return }
  try {
    await api.saveInspect({ ...f })
    inspectOpen.value = false
    message.success('巡检任务已保存')
  } catch (e: any) {
    message.error(e?.response?.data?.error || '保存失败')
  }
}
const toggleInspect = async (t: InspectTask, enabled: boolean) => {
  try { await api.saveInspect({ ...t, enabled }) } catch (e: any) {
    message.error(e?.response?.data?.error || '操作失败')
  }
}
const runNow = async (t: InspectTask) => {
  runningId.value = t.id
  try {
    await api.runInspect(t.id)
    message.success('巡检已启动，可在顶栏「运维Agent」查看会话进度')
  } catch (e: any) {
    message.error(e?.response?.data?.error || '执行失败')
  } finally { runningId.value = '' }
}
const removeInspect = async (id: string) => {
  try { await api.deleteInspect(id) } catch (e: any) {
    message.error(e?.response?.data?.error || '删除失败')
  }
}
const loadHosts = async () => {
  if (hosts.value.length) return
  try {
    const list = await get<any[]>('/api/hosts')
    hosts.value = (list || []).map(h => ({ id: h.id, name: h.local ? h.name + '（本机）' : h.name }))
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

const extTransportLabel = (t: string) => ({ http: 'Streamable HTTP', sse: 'HTTP+SSE', stdio: 'stdio' } as Record<string, string>)[t] || t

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
const setOf = (arr: string[] | undefined) => new Set<string>((arr || []).filter(Boolean))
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
  extReadOnlySet.value = new Set(extTools.value.filter(t => t.readOnlyHint).map(t => t.name))
}
const extSelectionSummary = computed(() => {
  const names = [...extReadOnlySet.value]
  if (!names.length) return '未选择只读工具（全部按处置类）'
  return names.slice(0, 6).join('、') + (names.length > 6 ? ` 等 ${names.length} 个` : '')
})
const syncedText = (s: ExtMCPServerView) => {
  const t = s.status.syncedAt
  if (!t || new Date(t).getFullYear() < 2000) return '未同步'
  return fmtTime(t)
}
const extBadge = (s: ExtMCPServerView): 'success' | 'warning' | 'error' | 'default' => {
  if (!s.enabled) return 'default'
  const until = s.status.circuitOpenUntil ? new Date(s.status.circuitOpenUntil).getTime() : 0
  if (until > Date.now()) return 'error'
  if (s.status.error) return 'warning'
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
  if (!extImportText.value.trim()) { message.warning('请先粘贴 MCP 配置 JSON'); return }
  extImporting.value = true
  try {
    extImportResult.value = await api.importExtMCP(extImportText.value, extImportOverwrite.value, extImportAllowPrivate.value)
    const r = extImportResult.value
    message.success(`导入完成：新增 ${r.added.length}，更新 ${r.updated.length}，跳过 ${r.skipped.length}`)
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '导入失败')
  } finally { extImporting.value = false }
}
const toggleAllowStdio = async (on: boolean) => {
  extStdioSaving.value = true
  try {
    await api.saveExtMCP(extServers.value.map(viewToDraft), on)
    extAllowStdio.value = on
    message.success(on ? '已允许 stdio MCP（请只添加可信命令）' : '已关闭 stdio MCP')
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '切换失败')
    await loadExt()
  } finally { extStdioSaving.value = false }
}
const loadExt = async () => {
  extLoading.value = true
  try {
    await api.loadExtMCP()
    extServers.value = [...(extmcp.value?.servers || [])]
    extAllowStdio.value = !!extmcp.value?.allowStdio
  } catch (e: any) {
    message.error(e?.response?.data?.error || '加载外部 MCP 配置失败')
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
  extEnabledSet.value = setOf(s?.enabledTools)
  extReadOnlySet.value = setOf(s?.readOnlyTools)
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
      extEnabledSet.value = new Set(r.tools.filter(t => t.enabled).map(t => t.name))
      extReadOnlySet.value = new Set(r.tools.filter(t => t.readOnly).map(t => t.name))
      message.success(`连接成功：${r.tools.length} 个工具（${r.protocol || '协议未知'}，${r.elapsedMs}ms）`)
    } else {
      extTestError.value = r.error || '连接失败'
    }
  } catch (e: any) {
    extTestError.value = e?.response?.data?.error || e?.message || '连接失败'
  } finally { extTesting.value = false }
}
const saveExt = async () => {
  const d = buildDraft()
  if (!/^[a-z0-9_]{1,24}$/.test(d.id)) { message.warning('Server ID 只允许小写字母、数字、下划线（1-24 位）'); return }
  if (!d.name) { message.warning('显示名称必填'); return }
  if (d.transport === 'stdio') {
    if (!d.command) { message.warning('stdio 型必须填写启动命令'); return }
    if (!extAllowStdio.value) { message.warning('请先在上方开启「允许 stdio」'); return }
  } else if (!/^http(s)?:\/\//.test(d.url)) {
    message.warning('MCP 端点必须是 http/https URL'); return
  }
  const drafts = extServers.value.map(viewToDraft)
  const idx = drafts.findIndex(x => x.id === extOriginalId.value)
  if (extEditing.value && idx >= 0) drafts[idx] = d
  else {
    if (drafts.some(x => x.id === d.id)) { message.warning('Server ID 已存在'); return }
    drafts.push(d)
  }
  extSaving.value = true
  try {
    await api.saveExtMCP(drafts, extAllowStdio.value)
    extOpen.value = false
    message.success('外部 MCP 配置已保存，启用的 Server 正在同步工具清单')
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '保存失败')
  } finally { extSaving.value = false }
}
const syncExt = async (id: string) => {
  extSyncId.value = id
  try {
    const r = await api.syncExtMCP(id)
    if (r.ok) message.success('工具清单已同步')
    else message.error(r.error || '同步失败')
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '同步失败')
  } finally { extSyncId.value = '' }
}
const removeExt = async (id: string) => {
  try {
    await api.deleteExtMCP(id)
    await loadExt()
  } catch (e: any) {
    message.error(e?.response?.data?.error || '删除失败')
  }
}

const load = async () => {
  try {
    await api.loadSettings()
    if (!settings.value) return
    llm.value = {
      baseURL: settings.value.llm.baseURL, model: settings.value.llm.model, apiKeySet: settings.value.llm.apiKeySet,
      contextTokens: settings.value.llm.contextTokens || 300000,
      reasoningEfforts: [...(settings.value.llm.reasoningEfforts?.length ? settings.value.llm.reasoningEfforts : DEFAULT_REASONING_EFFORTS)],
      defaultReasoningEffort: settings.value.llm.defaultReasoningEffort || DEFAULT_REASONING_EFFORT,
    }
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
const saveLLM = async () => {
  if (!llm.value.baseURL.trim() || !llm.value.model.trim()) {
    message.warning('BaseURL 与模型名必填'); return
  }
  // 前端先按同一回落规则归一默认值，避免提交一个已被移除的档位
  const efforts = [...llm.value.reasoningEfforts]
  const def = resolveEffort(efforts, llm.value.defaultReasoningEffort, DEFAULT_REASONING_EFFORT)
  llm.value.defaultReasoningEffort = def
  savingLLM.value = true
  try {
    await api.saveSettings({ llm: {
      baseURL: llm.value.baseURL, apiKey: llmApiKey.value, model: llm.value.model,
      contextTokens: llm.value.contextTokens || 300000,
      reasoningEfforts: efforts, defaultReasoningEffort: def,
    } })
    llmApiKey.value = ''
    // 回读服务端归一后的配置（列表去重/默认回落以后端为准）
    if (settings.value?.llm) {
      llm.value.reasoningEfforts = [...(settings.value.llm.reasoningEfforts || efforts)]
      llm.value.defaultReasoningEffort = settings.value.llm.defaultReasoningEffort || def
    }
    message.success('模型配置已保存')
  } catch (e: any) {
    message.error(e?.response?.data?.error || '保存失败')
  } finally { savingLLM.value = false }
}
const saveAgent = async () => {
  savingAgent.value = true
  try {
    await api.saveSettings({ agent: agent.value })
    message.success('事件与防御配置已保存')
  } catch (e: any) {
    message.error(e?.response?.data?.error || '保存失败')
  } finally { savingAgent.value = false }
}
const doTest = async () => {
  testing.value = true
  try {
    const r = await api.testLLM()
    r.ok ? message.success('模型连接正常') : message.error(r.error || '连接失败')
  } catch (e: any) {
    message.error(e?.response?.data?.error || '连接失败')
  } finally { testing.value = false }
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
.ai-switch-hint { font-size: 12px; color: var(--color-slate); margin-left: 8px; }
.ai-ev-list { display: flex; flex-direction: column; gap: 6px; border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 8px 12px; max-height: 320px; overflow: auto; }
.ai-ev-group { display: flex; flex-direction: column; gap: 6px; padding: 4px 0; }
.ai-ev-group + .ai-ev-group { border-top: 1px dashed rgba(128,128,128,.16); }
.ai-ev-group-head { display: flex; align-items: center; gap: 8px; }
.ai-ev-group-head :deep(.ant-checkbox-wrapper) { font-size: 12px; font-weight: 600; color: var(--color-slate); }
.ai-ev-group-count { font-size: 11px; color: var(--color-slate); }
.ai-ev-item { padding-left: 18px; }
.ai-ev-topic { font-size: 11px; color: var(--color-slate); font-family: ui-monospace, Consolas, monospace; margin-left: 6px; }
.ai-mem-bar { margin-bottom: 8px; flex: none; }
.ai-mem-list { flex: 1 1 auto; min-height: 0; overflow: auto; border: 1px solid rgba(128,128,128,.2); border-radius: 8px; padding: 2px 12px; }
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
.ai-ext-bar { display: flex; align-items: center; gap: 8px; margin-bottom: 8px; }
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
.ai-ext-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 0 12px; }
.ai-ext-grid :deep(.ant-form-item) { margin-bottom: 12px; }
.ai-ext-clear { margin: -4px 0 10px; }
.ai-ext-test-err { font-size: 12px; color: #cf1322; }
.ai-ext-tools { border: 1px solid rgba(128,128,128,.2); border-radius: 8px; max-height: 260px; overflow: auto; }
.ai-ext-tool-head { display: grid; grid-template-columns: 1fr 48px 48px; gap: 4px; padding: 6px 10px; font-size: 12px; color: var(--color-slate); background: rgba(128,128,128,.06); position: sticky; top: 0; }
.ai-ext-tool-row { display: grid; grid-template-columns: 1fr 48px 48px; gap: 4px; align-items: center; padding: 6px 10px; border-bottom: 1px solid rgba(128,128,128,.1); }
.ai-ext-tool-row:last-child { border-bottom: none; }
.ai-ext-tool-name { min-width: 0; font-size: 12px; }
.ai-ext-tool-desc { font-size: 11px; color: var(--color-slate); margin-top: 2px; overflow: hidden; text-overflow: ellipsis; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; }
.ai-ext-tools-empty { font-size: 12px; color: var(--color-slate); padding: 10px 0; }
.ai-ext-import-result { margin-top: 12px; padding: 8px 10px; border-radius: 8px; background: rgba(82,196,26,.08); border: 1px solid rgba(82,196,26,.25); font-size: 12px; line-height: 1.7; }
/* 思考强度编辑 */
.ai-eff-tags { display: flex; flex-wrap: wrap; gap: 6px; margin-bottom: 8px; min-height: 24px; }
.ai-eff-cn { margin-left: 3px; opacity: .65; font-size: 11px; }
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
</style>
