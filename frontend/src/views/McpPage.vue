<template>
  <a-spin :spinning="loading">
  <a-card size="small">
    <a-alert type="info" show-icon style="margin-bottom: 12px"
      :message="`MCP 端点（核心工具 + 插件工具按组收纳）：POST ${origin}/mcp`"
      description="鉴权：请求头 X-Api-Key 或 Authorization: Bearer <API Key>。协议：Streamable HTTP（JSON-RPC 2.0，支持 initialize / tools/list / tools/call）。插件工具默认收纳，先 expand_tools 取定义再用 call_tool 调用。" />

    <a-card title="API Keys" size="small" style="margin-bottom: 12px">
      <template #extra>
        <a-select v-model:value="newScope" size="small" style="width: 110px; margin-right: 8px">
          <a-select-option value="read">只读 read</a-select-option>
          <a-select-option value="write">可写 write</a-select-option>
          <a-select-option value="admin">管理 admin</a-select-option>
        </a-select>
        <a-button type="primary" size="small" @click="createKey">生成新 Key</a-button>
      </template>
      <a-alert type="info" show-icon style="margin-bottom: 12px"
        message="Key 作用域：read 只能查询；write 可执行普通变更；admin 才能执行删除/恢复/防火墙 apply 等危险动作（危险动作还需传 confirm=true）。旧 Key 未设置作用域时按 admin 兼容。" />
      <a-alert v-if="newKey" type="success" show-icon style="margin-bottom: 12px"
        :message="`新 Key（仅展示一次，请立即保存）：${newKey}`" />
      <a-table :data-source="keys" :columns="keyCols" size="small" row-key="id" :pagination="false" :scroll="{ x: 760 }">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'prefix'"><code>{{ record.prefix }}…</code></template>
          <template v-else-if="column.key === 'scope'">
            <a-tag :color="record.scope === 'admin' ? 'red' : record.scope === 'write' ? 'orange' : 'green'">{{ record.scope || 'admin' }}</a-tag>
          </template>
          <template v-else-if="column.key === 'action'">
            <a-popconfirm title="吊销该 Key？" @confirm="revoke(record)"><a-button size="small" danger>吊销</a-button></a-popconfirm>
          </template>
        </template>
      </a-table>
    </a-card>

    <a-card title="工具清单" size="small" style="margin-bottom: 12px">
      <a-alert type="info" show-icon style="margin-bottom: 12px"
        message="v1.2 起核心能力收敛为 8 个域级工具（action 参数选择动作），另含只读 browser_screenshot 图片工具；旧工具标记 legacy 仅供外部客户端兼容，内置 AI 运维默认不再注入。插件工具默认按 plugin:<插件ID> 组收纳：先 expand_tools 取得定义，再用 call_tool 调用。" />
      <a-table :data-source="tools" :columns="toolCols" size="small" row-key="name" :pagination="false" :scroll="{ x: 1000 }">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'owner'">
            <a-tag :color="record.owner === 'core' ? 'blue' : 'purple'">{{ record.owner === 'core' ? '核心' : '插件 ' + record.owner }}</a-tag>
          </template>
          <template v-else-if="column.key === 'group'">
            <a-tag v-if="record.group" color="orange">{{ record.group }}</a-tag>
            <a-tag v-else color="default">始终可见</a-tag>
          </template>
          <template v-else-if="column.key === 'category'">
            <a-tag>{{ record.category || '通用' }}</a-tag>
            <a-tag v-if="record.legacy" color="default">legacy</a-tag>
          </template>
          <template v-else-if="column.key === 'actions'">
            <span v-if="record.actions && Object.keys(record.actions).length">
              {{ Object.keys(record.actions).length }} 个动作
              <a-popover title="动作与风险">
                <template #content>
                  <div v-for="(spec, name) in record.actions" :key="name" style="max-width: 360px">
                    <b>{{ name }}</b>
                    <a-tag v-if="spec.destructive" color="red" style="margin-left: 4px">危险</a-tag>
                    <a-tag v-else-if="spec.mutating" color="orange" style="margin-left: 4px">写</a-tag>
                    <a-tag v-else color="green" style="margin-left: 4px">读</a-tag>
                    <span v-if="spec.desc" style="color: #888"> {{ spec.desc }}</span>
                  </div>
                </template>
                <a>详情</a>
              </a-popover>
            </span>
            <span v-else>—</span>
          </template>
        </template>
      </a-table>
    </a-card>

    <a-card v-if="groups.length" title="插件工具组（默认收纳）" size="small" style="margin-bottom: 12px">
      <a-alert type="info" show-icon style="margin-bottom: 12px"
        message="插件启用后其 MCP 工具自动归入 plugin:<插件ID> 组并默认收纳，不出现在 /mcp tools/list。调用方先 expand_tools 取得工具定义，再用 call_tool 执行；插件停用后组自动消失。组说明只描述真正注册成 MCP 工具的能力，插件页里更完整的功能（如数据库行编辑、DDL）不在此列。" />
      <a-table :data-source="groups" :columns="groupCols" size="small" row-key="key" :pagination="false">
        <template #bodyCell="{ column }">
          <template v-if="column.key === 'state'"><a-tag color="orange">收纳中</a-tag></template>
        </template>
      </a-table>
    </a-card>

    <a-card title="快速接入（Claude / 任意 MCP 客户端）" size="small">
      <pre class="code-block">{
  "mcpServers": {
    "zjpanel": {
      "url": "{{ origin }}/mcp",
      "headers": { "X-Api-Key": "<你的 API Key>" }
    }
  }
}</pre>
      <a-typography-paragraph style="margin-top: 12px; margin-bottom: 0">
        插件工具默认收纳：先 <code>expand_tools({ "group": "plugin:&lt;插件ID&gt;" })</code> 取得定义，再
        <code>call_tool({ "name": "&lt;插件ID&gt;_&lt;工具名&gt;", "arguments": { ... } })</code> 调用。
      </a-typography-paragraph>
    </a-card>
  </a-card>
  </a-spin>
</template>

<script setup lang="ts">
import { computed, onActivated, onMounted, ref } from 'vue'
import { message } from 'ant-design-vue'
import { get, post, del, fmtTime } from '../api'

const keys = ref<any[]>([])
const tools = ref<any[]>([])
const newKey = ref('')
const newScope = ref('read')
const origin = location.origin

const keyCols = [
  { title: '名称', dataIndex: 'name', key: 'name', width: 160 },
  { title: '作用域', key: 'scope', width: 100 },
  { title: '前缀', key: 'prefix', width: 150 },
  { title: '创建时间', dataIndex: 'createdAt', key: 'createdAt', width: 170, customRender: (o: any) => fmtTime(o.value) },
  { title: '最近使用', dataIndex: 'lastUsedAt', key: 'lastUsedAt', width: 170, customRender: (o: any) => o.value ? fmtTime(o.value) : '未使用' },
  { title: '操作', key: 'action', width: 80 },
]
const toolCols = [
  { title: '工具名', dataIndex: 'name', key: 'name', width: 200 },
  { title: '所属组', key: 'group', width: 190 },
  { title: '来源', key: 'owner', width: 100 },
  { title: '分类', key: 'category', width: 130 },
  { title: '动作', key: 'actions', width: 110 },
  { title: '说明', dataIndex: 'description', key: 'description' },
]
const groupCols = [
  { title: '组 key', dataIndex: 'key', key: 'key', width: 240 },
  { title: '插件', dataIndex: 'label', key: 'label', width: 180 },
  { title: '工具数', dataIndex: 'toolCount', key: 'toolCount', width: 90 },
  { title: '状态', key: 'state', width: 100 },
  { title: '说明', dataIndex: 'summary', key: 'summary' },
]

// 前端从全量工具目录归并组清单（/api/mcp/tools 仍返回全量，包含收纳组工具）。
const groups = computed(() => {
  const byKey = new Map<string, any>()
  for (const t of tools.value) {
    if (!t.group) continue
    const g = byKey.get(t.group) || {
      key: t.group,
      label: t.groupLabel || t.group,
      summary: t.groupSummary || '',
      toolCount: 0,
    }
    g.toolCount++
    byKey.set(t.group, g)
  }
  return [...byKey.values()].sort((a, b) => String(a.key).localeCompare(String(b.key)))
})

const loading = ref(false)

const load = async () => {
  loading.value = true
  try {
    keys.value = await get('/api/mcp/keys')
    tools.value = await get('/api/mcp/tools')
  } finally { loading.value = false }
}
const createKey = async () => {
  const r = await post('/api/mcp/keys', { name: 'key-' + new Date().toISOString().slice(0, 10), scope: newScope.value })
  newKey.value = r.key
  message.success('Key 已生成（' + newScope.value + '）')
  load()
}
const revoke = async (k: any) => { await del(`/api/mcp/keys/${k.id}`); load() }

onMounted(load)
onActivated(load)
</script>

<style scoped>
@media (max-width: 767px) {
  /* 快速接入 JSON 在窄屏缩小字号，尽量一屏看到完整结构 */
  .code-block { padding: 8px; font-size: 11px; line-height: 1.5; }
}
</style>
