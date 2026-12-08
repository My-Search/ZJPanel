<template>
  <div ref="rootRef" class="mesh-canvas" :class="{ narrow }">
    <div class="canvas-inner" :style="{ height: height + 'px' }">
      <svg class="edges" :width="width" :height="height">
        <defs>
          <marker id="meshArrow" viewBox="0 0 10 10" refX="8" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
            <path d="M 0 1.5 L 9 5 L 0 8.5 z" fill="var(--color-action-blue)" />
          </marker>
        </defs>
        <!-- 全互联虚线隧道：开启隧道且已连通的节点之间才画实线，其余为浅色 -->
        <line
          v-for="l in tunnelLines" :key="'t' + l.key"
          :x1="l.x1" :y1="l.y1" :x2="l.x2" :y2="l.y2"
          class="tunnel" :class="l.up ? 'up' : 'idle'"
        />
        <!-- 跨主机转发弧线 -->
        <path
          v-for="e in forwardEdges" :key="'f' + e.id"
          :d="e.d" fill="none"
          class="forward" :class="{ active: e.active, hot: hoverRuleId === e.id }"
          marker-end="url(#meshArrow)"
          @mouseenter="hoverRuleId = e.id"
          @mouseleave="hoverRuleId = null"
          @click="$emit('select-rule', e.id)"
        />
      </svg>

      <!-- 端口标签 -->
      <div
        v-for="e in forwardEdges" :key="'lbl' + e.id"
        class="port-badge"
        :class="{ active: e.active, hot: hoverRuleId === e.id }"
        :style="{ left: e.lx + 'px', top: e.ly + 'px' }"
        @mouseenter="hoverRuleId = e.id"
        @mouseleave="hoverRuleId = null"
        @click="$emit('select-rule', e.id)"
      >
        <span class="proto">{{ e.proto.toUpperCase() }}</span>
        <span class="port">:{{ e.srcPort }}</span>
        <span class="arrow">→</span>
        <span class="dst">{{ e.dstAddr }}:{{ e.dstPort }}</span>
      </div>

      <!-- 节点卡片 -->
      <div
        v-for="n in layout" :key="n.id"
        class="node"
        :class="{ online: n.online, local: n.local, dragging: draggingId === n.id }"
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
        <!-- 隧道状态：开启后宿主机可直接 ping 该节点 -->
        <div v-if="!n.local" class="node-tunnel" :class="tunnelTone(n)">
          <span class="tdot" />
          <span>{{ tunnelLabel(n) }}</span>
          <span v-if="n.tunnelStatus === 'up'" class="mono tbytes">
            ↓{{ shortBytes(n.tunnelRx) }} ↑{{ shortBytes(n.tunnelTx) }}
          </span>
        </div>
        <div v-if="ruleCountOf(n.id)" class="node-foot">
          {{ ruleCountOf(n.id) }} 条跨主机转发
        </div>
      </div>

      <div v-if="!layout.length" class="empty">暂无组网节点</div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'

const props = defineProps<{
  nodes: any[]
  rules: any[]
  narrow: boolean
}>()
defineEmits<{ (e: 'select-rule', id: number): void }>()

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
  // 节点卡片半宽约 84px、半高约 50px（含隧道状态行）：留出完整边距，避免贴边被裁。
  const rx = Math.max(80, cx - 108)
  const ry = Math.max(70, cy - 72)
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
  const list = layout.value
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

// 隧道状态 → 色调 / 文案（与 MeshPage 的开关列表保持一致，以实际状态优先）。
const tunnelTone = (n: any) => {
  if (n.tunnelStatus === 'up') return 'up'
  if (!n.tunnelEnabled) return 'off'
  return n.tunnelStatus === 'error' ? 'error' : 'pending'
}
const tunnelLabel = (n: any) => {
  if (n.tunnelStatus === 'up') return '隧道已连通'
  if (!n.tunnelEnabled) return n.tunnelCap ? '隧道未开启' : 'Agent 不支持隧道'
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
    const off = dir * (52 + Math.floor((idx - 1) / 2) * 40)
    const mx = (s.x + d.x) / 2
    const my = (s.y + d.y) / 2 + off
    const active = r.status === 'active'
    out.push({
      id: r.id, active, proto: r.protocol || 'tcp',
      srcPort: r.listenPort, dstAddr: r.dstAddr || '127.0.0.1', dstPort: r.dstPort,
      d: `M ${s.x} ${s.y} Q ${mx} ${my} ${d.x} ${d.y}`,
      // 二次贝塞尔 t=0.5 处
      lx: 0.25 * s.x + 0.5 * mx + 0.25 * d.x,
      ly: 0.25 * s.y + 0.5 * my + 0.25 * d.y,
    })
  }
  return out
})

const ruleCountOf = (hostId: number) =>
  (props.rules || []).filter(r => r.srcHostId === hostId || r.dstHostId === hostId).length

// ---- 拖拽 ----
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
  const x = Math.max(70, Math.min(width.value - 70, dragStart.nx + (ev.clientX - dragStart.mx)))
  const y = Math.max(46, Math.min(height.value - 46, dragStart.ny + (ev.clientY - dragStart.my)))
  posMap.value = { ...posMap.value, [String(draggingId.value)]: { x, y } }
}
const endDrag = () => {
  if (draggingId.value != null) savePos()
  draggingId.value = null
  window.removeEventListener('mousemove', onDrag)
  window.removeEventListener('mouseup', endDrag)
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
  // 节点卡片含隧道状态行后约 100px 高，环形布局还要留上下边距。
  height.value = w < 720 ? Math.max(340, Math.round(w * 0.72)) : 400
}
onMounted(() => {
  measure()
  ro = new ResizeObserver(measure)
  if (rootRef.value) ro.observe(rootRef.value)
})
onBeforeUnmount(() => {
  ro?.disconnect()
  endDrag()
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
.forward.hot { stroke-width: 3; opacity: 1; }
@keyframes flow { to { stroke-dashoffset: -30; } }

.node {
  position: absolute;
  transform: translate(-50%, -50%);
  width: 168px;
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
/* 节点卡片里的隧道状态行 */
.node-tunnel {
  margin-top: 5px; display: flex; align-items: center; gap: 5px;
  font-size: 10.5px; color: var(--color-slate);
}
.node-tunnel .tdot { width: 6px; height: 6px; border-radius: 50%; background: #cbd5e1; flex: none; }
.node-tunnel.up { color: #047857; }
.node-tunnel.up .tdot { background: #10b981; }
.node-tunnel.pending { color: #b45309; }
.node-tunnel.pending .tdot { background: #f59e0b; }
.node-tunnel.error { color: #b91c1c; }
.node-tunnel.error .tdot { background: #ef4444; }
.node-tunnel .tbytes { margin-left: auto; font-size: 10px; opacity: .85; }
.node-foot {
  margin-top: 5px; padding-top: 4px; border-top: 1px dashed var(--border-card);
  font-size: 10px; color: var(--color-slate);
}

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
.port-badge .proto {
  font-weight: 700; color: var(--color-corporate-blue);
  background: var(--bg-selected); border-radius: 3px; padding: 0 3px;
}
.port-badge .port { font-weight: 600; color: var(--color-ink); }
.port-badge .arrow { color: var(--color-slate); }
.port-badge .dst { color: var(--color-confirm-green); }
.port-badge.active { border-color: rgba(16, 185, 129, 0.55); }

.empty {
  position: absolute; inset: 0; display: flex; align-items: center; justify-content: center;
  color: var(--color-slate); font-size: 12px;
}
.mesh-canvas.narrow .node { width: 142px; padding: 7px 9px; }
</style>
