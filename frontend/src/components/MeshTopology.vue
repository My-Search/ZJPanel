<template>
  <div ref="rootRef" class="mesh-canvas" :class="{ narrow, linking: !!linking }">
    <div class="canvas-inner" :style="{ height: height + 'px' }">
      <svg class="edges" :width="width" :height="height">
        <defs>
          <marker id="meshArrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
            <path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="var(--color-action-blue)" />
          </marker>
          <!-- 停用规则用灰色箭头，和启用中的蓝色转发区分 -->
          <marker id="meshArrowOff" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
            <path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="#94a3b8" />
          </marker>
        </defs>
        <!-- 全互联虚线隧道：两端都已连通才画实线，其余为浅色 -->
        <line
          v-for="l in tunnelLines" :key="'t' + l.key"
          :x1="l.x1" :y1="l.y1" :x2="l.x2" :y2="l.y2"
          class="tunnel" :class="l.up ? 'up' : 'idle'"
        />
        <!-- 正在拖拽的转发连线：实时指向光标（悬停在目标节点上时吸附到节点中心） -->
        <line
          v-if="linking"
          :x1="linking.x1" :y1="linking.y1" :x2="linkEnd.x" :y2="linkEnd.y"
          class="linking-line" marker-end="url(#meshArrow)"
        />
        <!-- 跨主机转发弧线：方向 = 入口主机 → 目标主机 -->
        <path
          v-for="e in forwardEdges" :key="'f' + e.id"
          :d="e.d" fill="none"
          class="forward" :class="{ active: e.active, disabled: e.disabled, hot: hoverRuleId === e.id }"
          :marker-end="e.disabled ? 'url(#meshArrowOff)' : 'url(#meshArrow)'"
          @mouseenter="hoverRuleId = e.id"
          @mouseleave="hoverRuleId = null"
          @click="$emit('select-rule', e.id)"
          @dblclick="$emit('edit-rule', e.id)"
        />
      </svg>

      <!-- 端口标签（含流向：入口 → 目标） -->
      <div
        v-for="e in forwardEdges" :key="'lbl' + e.id"
        class="port-badge"
        :class="{ active: e.active, disabled: e.disabled, hot: hoverRuleId === e.id }"
        :style="{ left: e.lx + 'px', top: e.ly + 'px' }"
        :title="e.hint"
        @mouseenter="hoverRuleId = e.id"
        @mouseleave="hoverRuleId = null"
        @click="$emit('select-rule', e.id)"
        @dblclick="$emit('edit-rule', e.id)"
      >
        <!-- 启停开关：与规则表的启用/停用一致，但拓扑上只给一个小电源图标 -->
        <a-popconfirm
          :title="e.disabled ? '启用后立即开始监听，确认？' : '停用后入口监听立即断开，确认？'"
          ok-text="确认" cancel-text="取消"
          @confirm="$emit('toggle-rule', e.id)"
        >
          <span
            class="sw" :class="{ off: e.disabled }"
            :title="e.disabled ? '启用该转发' : '停用该转发'"
            @click.stop @dblclick.stop
          >
            <PoweroffOutlined />
          </span>
        </a-popconfirm>
        <span class="from">{{ e.srcName }}</span>
        <span class="proto">{{ e.proto.toUpperCase() }}</span>
        <span class="port">:{{ e.srcPort }}</span>
        <span class="arrow">→</span>
        <span class="dst">{{ e.dstName }}</span>
        <span class="mono dport">{{ e.dstAddr }}:{{ e.dstPort }}</span>
        <span v-if="e.latencyUs" class="lat" :title="'入口与目标到面板的 RTT 之和（估算）'">
          ≈ {{ fmtRtt(e.latencyUs) }}
        </span>
      </div>

      <!-- 节点卡片 -->
      <div
        v-for="n in layout" :key="n.id"
        class="node"
        :data-node-id="n.id"
        :class="{ online: n.online, local: n.local, dragging: draggingId === n.id, 'link-target': hoverTargetId === n.id }"
        :style="{ left: n.x + 'px', top: n.y + 'px' }"
        @mousedown="startDrag($event, n)"
      >
        <div class="node-head">
          <span class="dot" :class="n.online ? 'on' : 'off'" />
          <span class="name" :title="n.name">{{ n.name }}</span>
          <span v-if="n.local" class="tag">内置</span>
        </div>
        <div class="node-ip mono">{{ n.meshIp || '未分配' }}</div>
        <div class="node-sub">
          <span class="mono">{{ n.publicIp || '—' }}</span>
          <span class="caps" :class="{ warn: !n.relayCap && !n.local }">
            {{ n.local ? '面板本机' : n.relayCap ? '中继就绪' : '需升级' }}
          </span>
        </div>
        <!-- 隧道：状态 + 开关（开关直接放在节点上，不再另设列表） -->
        <div v-if="!n.local" class="node-tunnel" :class="tunnelTone(n)" @mousedown.stop>
          <span class="tdot" />
          <span class="tlabel">{{ tunnelLabel(n) }}</span>
          <span
            class="rtt" :class="{ muted: !n.rttUs }"
            :title="n.rttUs ? '该主机到面板的控制面往返时间' : '尚未测到该主机的 RTT（旧 Agent 或链路异常）'"
          >{{ narrow ? fmtRtt(n.rttUs) : 'RTT ' + fmtRtt(n.rttUs) }}</span>
          <a-switch
            size="small"
            class="tsw"
            :checked="!!n.tunnelEnabled"
            :loading="busyId === n.id"
            :disabled="!n.online || (!n.tunnelCap && !n.tunnelEnabled)"
            :title="n.tunnelCap ? (n.tunnelEnabled ? '关闭该主机的组网隧道' : '开启该主机的组网隧道') : 'Agent 版本过旧，不支持隧道'"
            @change="(v: any) => $emit('toggle-tunnel', n.id, !!v)"
          />
        </div>
        <div v-if="!n.local && n.tunnelStatus === 'up'" class="node-tbytes mono">
          ↓{{ shortBytes(n.tunnelRx) }} ↑{{ shortBytes(n.tunnelTx) }}
          <span v-if="n.tunnelDrops" class="drops">· 丢 {{ n.tunnelDrops }}</span>
        </div>
        <div v-if="!n.local && n.tunnelEnabled && n.tunnelStatus === 'error' && n.tunnelError" class="node-err" :title="n.tunnelError">
          {{ n.tunnelError }}
        </div>
        <div v-if="ruleCountOf(n.id)" class="node-foot">
          {{ ruleCountOf(n.id) }} 条跨主机转发
        </div>
        <!-- 连线把手：从这里拖到另一台主机 = 新建一条「本机 → 对方」的转发 -->
        <span
          v-if="!n.local"
          class="link-handle"
          title="拖到另一台主机，新建一条转发（本机为入口）"
          @mousedown="startLink($event, n)"
        />
      </div>

      <div v-if="!layout.length" class="empty">暂无组网节点</div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { PoweroffOutlined } from '@ant-design/icons-vue'
import { fmtRtt } from '../utils/rtt'

const props = defineProps<{
  nodes: any[]
  rules: any[]
  narrow: boolean
  busyId?: number | null
}>()
const emit = defineEmits<{
  (e: 'select-rule', id: number): void
  (e: 'edit-rule', id: number): void
  (e: 'toggle-tunnel', id: number, enabled: boolean): void
  (e: 'toggle-rule', id: number): void
  (e: 'connect', srcId: number, dstId: number): void
}>()

const rootRef = ref<HTMLElement | null>(null)
const width = ref(880)
const height = ref(420)
const hoverRuleId = ref<number | null>(null)
const draggingId = ref<number | null>(null)

// 节点位置：用户拖拽后持久化到 localStorage（按主机 ID 记）。
const POS_KEY = 'zj.mesh.positions'
const posMap = ref<Record<string, { x: number; y: number }>>({})
try {
  const raw = localStorage.getItem(POS_KEY)
  if (raw) posMap.value = JSON.parse(raw)
} catch { /* 忽略损坏的本地缓存 */ }

const savePos = () => {
  try { localStorage.setItem(POS_KEY, JSON.stringify(posMap.value)) } catch { /* 存储满时忽略 */ }
}

// 环形自动布局：节点按顺序均布在椭圆上，避开中心区域的连线密集区。
const layout = computed(() => {
  const list = props.nodes || []
  const cx = width.value / 2
  const cy = height.value / 2
  // 节点卡片半宽约 90px、半高约 56px（含隧道开关与流量行）：留出完整边距，避免贴边被裁。
  const rx = Math.max(80, cx - 114)
  const ry = Math.max(70, cy - 80)
  // 1~2 个节点时不绕圈（单点落在顶边很别扭），横向居中排开。
  if (list.length <= 2) {
    return list.map((n, i) => {
      const saved = posMap.value[String(n.id)]
      if (saved) return { ...n, x: saved.x, y: saved.y }
      const x = list.length === 1 ? cx : cx + (i === 0 ? -Math.min(150, cx - 100) : Math.min(150, cx - 100))
      return { ...n, x, y: cy }
    })
  }
  return list.map((n, i) => {
    const saved = posMap.value[String(n.id)]
    if (saved) return { ...n, x: saved.x, y: saved.y }
    const angle = (Math.PI * 2 * i) / Math.max(list.length, 1) - Math.PI / 2
    return { ...n, x: cx + rx * Math.cos(angle), y: cy + ry * Math.sin(angle) }
  })
})

const byId = computed(() => {
  const m: Record<number, any> = {}
  for (const n of layout.value) m[n.id] = n
  return m
})

// 全互联隧道：节点不多时全连，多了会糊成一片。
// 两端都开着隧道且已连通时画实线（up），否则浅色虚线表示「可选但未建立」。
const tunnelLines = computed(() => {
  const list = layout.value.filter((n: any) => !n.local) // 内置本机不参与隧道
  const out: any[] = []
  if (list.length <= 8) {
    for (let i = 0; i < list.length; i++) {
      for (let j = i + 1; j < list.length; j++) {
        const up = list[i].tunnelStatus === 'up' && list[j].tunnelStatus === 'up'
        out.push({
          key: `${list[i].id}-${list[j].id}`,
          x1: list[i].x, y1: list[i].y, x2: list[j].x, y2: list[j].y, up,
        })
      }
    }
  }
  return out
})

// 隧道状态 → 色调 / 文案（以实际状态优先，避免 enabled 与 status 短暂不一致时自相矛盾）。
const tunnelTone = (n: any) => {
  if (n.tunnelStatus === 'up') return 'up'
  if (!n.tunnelEnabled) return 'off'
  return n.tunnelStatus === 'error' ? 'error' : 'pending'
}
const tunnelLabel = (n: any) => {
  if (n.tunnelStatus === 'up') return '隧道已连通'
  if (!n.tunnelEnabled) return n.tunnelCap ? '隧道未开启' : '不支持隧道'
  switch (n.tunnelStatus) {
    case 'error': return '隧道异常'
    case 'down': return '隧道已断开'
    default: return '隧道建立中'
  }
}
// 拓扑里空间有限：只显示一位小数的 K/M。
const shortBytes = (n: number) => {
  const v = n || 0
  if (v < 1024) return String(v)
  if (v < 1024 * 1024) return (v / 1024).toFixed(0) + 'K'
  if (v < 1024 * 1024 * 1024) return (v / 1024 / 1024).toFixed(1) + 'M'
  return (v / 1024 / 1024 / 1024).toFixed(1) + 'G'
}

// 转发弧线：同向多条规则做垂直偏移，避免完全重叠。
const forwardEdges = computed(() => {
  const counter: Record<string, number> = {}
  const out: any[] = []
  for (const r of props.rules || []) {
    const s = byId.value[r.srcHostId]
    const d = byId.value[r.dstHostId]
    if (!s || !d) continue
    const key = [s.id, d.id].sort().join('-')
    counter[key] = (counter[key] || 0) + 1
    const idx = counter[key]
    const dir = idx % 2 === 1 ? -1 : 1
    const off = dir * (56 + Math.floor((idx - 1) / 2) * 42)
    const mx = (s.x + d.x) / 2
    const my = (s.y + d.y) / 2 + off
    const active = r.status === 'active'
    // 停用规则在拓扑上降级为灰色：不是「暂时没起来」，而是用户主动关闭。
    const disabled = r.enabled === false || r.status === 'disabled'
    const dstAddr = r.dstAddr || '127.0.0.1'
    // 标签沿曲线的法线方向外移，避免宽标签压在节点卡片上（节点本身贴在弧线上）。
    const mx0 = 0.25 * s.x + 0.5 * mx + 0.25 * d.x
    const my0 = 0.25 * s.y + 0.5 * my + 0.25 * d.y
    const vx = d.x - s.x
    const vy = d.y - s.y
    const len = Math.hypot(vx, vy) || 1
    const nx = -vy / len
    const ny = vx / len
    const badge = 22
    const latencyUs = r.latencyUs || 0
    out.push({
      id: r.id, active, disabled, proto: r.protocol || 'tcp',
      srcPort: r.listenPort, dstAddr, dstPort: r.dstPort,
      latencyUs,
      srcName: s.name, dstName: d.name,
      hint: `${s.name} 监听 :${r.listenPort} → ${d.name} ${dstAddr}:${r.dstPort}`
        + (disabled ? ' · 已停用' : '')
        + (latencyUs ? ` · 中继 RTT ≈ ${fmtRtt(latencyUs)}` : '') + '（双击编辑）',
      d: `M ${s.x} ${s.y} Q ${mx} ${my} ${d.x} ${d.y}`,
      lx: mx0 + nx * badge,
      ly: my0 + ny * badge,
    })
  }
  return out
})

const ruleCountOf = (hostId: number) =>
  (props.rules || []).filter(r => r.srcHostId === hostId || r.dstHostId === hostId).length

// ---- 拖拽移动节点 ----
let dragStart = { mx: 0, my: 0, nx: 0, ny: 0 }

const startDrag = (ev: MouseEvent, n: any) => {
  if (props.narrow) return
  draggingId.value = n.id
  dragStart = { mx: ev.clientX, my: ev.clientY, nx: n.x, ny: n.y }
  window.addEventListener('mousemove', onDrag)
  window.addEventListener('mouseup', endDrag)
}
const onDrag = (ev: MouseEvent) => {
  if (draggingId.value == null) return
  const x = Math.max(80, Math.min(width.value - 80, dragStart.nx + (ev.clientX - dragStart.mx)))
  const y = Math.max(52, Math.min(height.value - 52, dragStart.ny + (ev.clientY - dragStart.my)))
  posMap.value = { ...posMap.value, [String(draggingId.value)]: { x, y } }
}
const endDrag = () => {
  if (draggingId.value != null) savePos()
  draggingId.value = null
  window.removeEventListener('mousemove', onDrag)
  window.removeEventListener('mouseup', endDrag)
}

// ---- 拖线创建转发 ----
const linking = ref<{ from: number; x1: number; y1: number } | null>(null)
const linkCursor = ref({ x: 0, y: 0 })
const hoverTargetId = ref<number | null>(null)

// 悬停在合法目标上时把线吸附到该节点中心，让落点一眼可见。
const linkEnd = computed(() => {
  const t = hoverTargetId.value != null ? byId.value[hoverTargetId.value] : null
  if (t) return { x: t.x, y: t.y }
  return linkCursor.value
})

// 按坐标命中节点卡片：用 elementsFromPoint 而不是自己算矩形，
// 卡片有 transform/圆角时更可靠，且天然忽略被其它元素遮住的情况。
const nodeAt = (clientX: number, clientY: number) => {
  for (const el of document.elementsFromPoint(clientX, clientY)) {
    const id = (el as HTMLElement)?.dataset?.nodeId
    if (id) return byId.value[Number(id)] || null
  }
  return null
}

const startLink = (ev: MouseEvent, n: any) => {
  ev.stopPropagation()
  ev.preventDefault()
  linking.value = { from: n.id, x1: n.x, y1: n.y }
  linkCursor.value = { x: n.x, y: n.y }
  hoverTargetId.value = null
  window.addEventListener('mousemove', onLinkMove)
  window.addEventListener('mouseup', endLink)
}
const onLinkMove = (ev: MouseEvent) => {
  const rect = rootRef.value?.getBoundingClientRect()
  if (!rect) return
  linkCursor.value = { x: ev.clientX - rect.left, y: ev.clientY - rect.top }
  const t = nodeAt(ev.clientX, ev.clientY)
  hoverTargetId.value = t && t.id !== linking.value?.from ? t.id : null
}
const endLink = (ev: MouseEvent) => {
  window.removeEventListener('mousemove', onLinkMove)
  window.removeEventListener('mouseup', endLink)
  const from = linking.value?.from
  const t = nodeAt(ev.clientX, ev.clientY)
  linking.value = null
  hoverTargetId.value = null
  if (from && t && t.id !== from) emit('connect', from, t.id)
}

// ---- 尺寸 ----
let ro: ResizeObserver | null = null
// 宽度量外层容器（内层高度由 width 反推，避免「量自己高度→设自己高度」的循环）。
const measure = () => {
  const el = rootRef.value
  if (!el) return
  const w = el.clientWidth
  width.value = Math.max(320, w)
  // 高度按实际可用宽度决定（嵌入右栏时窗口宽不代表画布宽）：
  // 太窄时压低高度，避免大片空白把规则表顶到屏幕外。
  // 节点卡片含隧道开关与流量行后约 118px 高，环形布局还要留上下边距。
  height.value = w < 720 ? Math.max(360, Math.round(w * 0.78)) : 430
}
onMounted(() => {
  measure()
  ro = new ResizeObserver(measure)
  if (rootRef.value) ro.observe(rootRef.value)
})
onBeforeUnmount(() => {
  ro?.disconnect()
  endDrag()
  window.removeEventListener('mousemove', onLinkMove)
  window.removeEventListener('mouseup', endLink)
})
watch(() => props.narrow, measure)
</script>

<style scoped>
.mesh-canvas {
  position: relative;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-cards);
  background: var(--surface-card);
  background-image: radial-gradient(circle at 1px 1px, rgba(59, 130, 246, 0.14) 1px, transparent 0);
  background-size: 22px 22px;
  overflow: hidden;
}
.canvas-inner { position: relative; width: 100%; }
.edges { position: absolute; inset: 0; pointer-events: none; }
.tunnel {
  stroke: var(--color-confirm-green);
  stroke-opacity: 0.28;
  stroke-width: 1.5;
  stroke-dasharray: 5 6;
}
/* 隧道已连通：加粗 + 提高不透明度，与「未建立」一眼区分 */
.tunnel.up { stroke-opacity: 0.85; stroke-width: 2.5; }
.tunnel.idle { stroke-opacity: 0.18; stroke-dasharray: 3 8; }
/* 正在拖拽的转发连线：实线 + 箭头，明确方向是「从入口指向目标」 */
.linking-line {
  stroke: var(--color-action-blue);
  stroke-width: 2;
  stroke-dasharray: 6 4;
  pointer-events: none;
}
.forward {
  stroke: var(--color-action-blue);
  stroke-width: 2;
  stroke-dasharray: 9 6;
  opacity: 0.55;
  pointer-events: stroke;
  cursor: pointer;
  transition: opacity var(--motion-fast), stroke-width var(--motion-fast);
}
.forward.active { opacity: 0.9; animation: flow 0.9s linear infinite; }
/* 已停用：整条线（含箭头）变灰，不再用蓝色暗示「正在转发」 */
.forward.disabled { stroke: #94a3b8; stroke-dasharray: 4 6; opacity: 0.5; }
.forward.disabled.hot { stroke-width: 3; opacity: 0.85; }
.forward.hot { stroke-width: 3; opacity: 1; }
@keyframes flow { to { stroke-dashoffset: -30; } }

.node {
  position: absolute;
  transform: translate(-50%, -50%);
  width: 182px;
  padding: 9px 11px;
  border: 1px solid var(--border-card);
  border-radius: 10px;
  background: var(--surface-card);
  box-shadow: var(--shadow-rest);
  cursor: grab;
  user-select: none;
  transition: box-shadow var(--motion-fast), border-color var(--motion-fast);
}
.node:hover { box-shadow: var(--shadow-hover); border-color: var(--color-action-blue); }
.node.dragging { cursor: grabbing; box-shadow: var(--shadow-hover); }
.node.online { border-color: rgba(16, 185, 129, 0.5); }
.node.local { border-style: dashed; }
/* 拖线时的合法落点 */
.node.link-target { border-color: var(--color-action-blue); box-shadow: 0 0 0 3px rgba(59, 130, 246, .18); }
.mesh-canvas.linking .node { cursor: crosshair; }

.node-head { display: flex; align-items: center; gap: 6px; }
.dot { width: 7px; height: 7px; border-radius: 999px; flex: none; }
.dot.on { background: var(--color-confirm-green); }
.dot.off { background: #94a3b8; }
.name {
  font-size: 12px; font-weight: 600; color: var(--color-ink);
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.tag {
  margin-left: auto; font-size: 10px; color: var(--color-slate);
  border: 1px solid var(--border-card); border-radius: 4px; padding: 0 4px; flex: none;
}
.node-ip {
  margin-top: 4px; font-size: 12px; font-weight: 600;
  color: var(--color-corporate-blue);
}
.node-sub {
  margin-top: 2px; display: flex; align-items: center; justify-content: space-between;
  gap: 6px; font-size: 10px; color: var(--color-slate);
}
.node-sub .mono { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.caps { flex: none; color: var(--color-confirm-green); }
.caps.warn { color: #f59e0b; }

/* 节点卡片里的隧道状态行：状态 + 开关 */
.node-tunnel {
  margin-top: 6px; display: flex; align-items: center; gap: 5px;
  font-size: 10.5px; color: var(--color-slate);
}
.node-tunnel .tdot { width: 6px; height: 6px; border-radius: 50%; background: #cbd5e1; flex: none; }
.node-tunnel .tlabel { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.node-tunnel .rtt { flex: none; font-size: 10px; color: var(--color-corporate-blue); }
.node-tunnel .rtt.muted { color: var(--color-slate); opacity: .7; }
.node-tunnel .tsw { margin-left: 0; flex: none; }
.node-tunnel.up { color: #047857; }
.node-tunnel.up .tdot { background: #10b981; }
.node-tunnel.pending { color: #b45309; }
.node-tunnel.pending .tdot { background: #f59e0b; }
.node-tunnel.error { color: #b91c1c; }
.node-tunnel.error .tdot { background: #ef4444; }
.node-tbytes { margin-top: 3px; font-size: 10px; color: var(--color-slate); opacity: .85; }
.node-tbytes .drops { color: #b45309; }
.node-err {
  margin-top: 3px; font-size: 10px; color: #b45309;
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
}
.node-foot {
  margin-top: 5px; padding-top: 4px; border-top: 1px dashed var(--border-card);
  font-size: 10px; color: var(--color-slate);
}

/* 连线把手：悬停节点时出现在右缘 */
.link-handle {
  position: absolute; right: -7px; top: 50%; width: 13px; height: 13px; margin-top: -7px;
  border-radius: 50%; border: 2px solid var(--color-action-blue);
  background: var(--surface-card); cursor: crosshair;
  opacity: 0; transition: opacity var(--motion-fast), transform var(--motion-fast);
}
.node:hover .link-handle { opacity: 1; }
.link-handle:hover { transform: scale(1.15); background: var(--color-action-blue); }

.port-badge {
  position: absolute; transform: translate(-50%, -50%);
  display: inline-flex; align-items: center; gap: 4px;
  padding: 2px 7px; border-radius: 6px;
  border: 1px solid var(--border-card);
  background: var(--surface-card);
  font-size: 10px; white-space: nowrap; cursor: pointer;
  box-shadow: var(--shadow-rest);
  transition: border-color var(--motion-fast), box-shadow var(--motion-fast);
}
.port-badge:hover, .port-badge.hot { border-color: var(--color-action-blue); box-shadow: var(--shadow-hover); }
/* 标签首位的启停图标：绿=转发中，灰=已停用，颜色跟着整条弧线走 */
.port-badge .sw {
  display: inline-flex; align-items: center; font-size: 11px;
  color: var(--color-confirm-green); flex: none;
  transition: color var(--motion-fast), transform var(--motion-fast);
}
.port-badge .sw:hover { transform: scale(1.2); color: var(--color-action-blue); }
.port-badge .sw.off { color: #94a3b8; }
.port-badge .from { color: var(--color-ink); font-weight: 500; }
.port-badge .proto {
  font-weight: 700; color: var(--color-corporate-blue);
  background: var(--bg-selected); border-radius: 3px; padding: 0 3px;
}
.port-badge .port { font-weight: 600; color: var(--color-ink); }
.port-badge .arrow { color: var(--color-slate); }
.port-badge .dst { color: var(--color-confirm-green); }
.port-badge .dport { color: var(--color-slate); }
.port-badge .lat { color: #b45309; font-weight: 600; }
.port-badge.active { border-color: rgba(16, 185, 129, 0.55); }
/* 停用规则的标签同步降级为灰色，避免和蓝色连线/绿色目标色冲突 */
.port-badge.disabled { border-color: rgba(148, 163, 184, 0.45); opacity: 0.8; }
.port-badge.disabled.hot { border-color: #94a3b8; opacity: 1; }
.port-badge.disabled .proto { color: #64748b; background: rgba(148, 163, 184, 0.16); }
.port-badge.disabled .dst { color: #64748b; }
.port-badge.disabled .lat { color: #64748b; }
.port-badge.disabled .sw { color: #94a3b8; }
.port-badge.disabled .sw:hover { color: var(--color-action-blue); }

.empty {
  position: absolute; inset: 0; display: flex; align-items: center; justify-content: center;
  color: var(--color-slate); font-size: 12px;
}
.mesh-canvas.narrow .node { width: 158px; padding: 7px 9px; }
</style>