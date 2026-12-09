<template>
  <div
    ref="rootRef" class="mesh-canvas"
    :class="{ narrow, linking: !!linking, panning }"
    :style="gridStyle"
    @pointerdown="onPointerDown"
    @wheel="onWheel"
  >
    <!-- 世界层：所有节点/连线都用世界坐标，靠 translate + scale 呈现。
         画布本身是无界的，节点可以被拖到任意方向。 -->
    <div class="canvas-world" :style="worldStyle">
      <!-- 扩大视口并左移/上移，让世界坐标的正负区间都有绘制空间 -->
      <svg class="edges" width="8000" height="8000" viewBox="-4000 -4000 8000 8000">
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
          :title="e.disabled ? t('mesh.confirm.start') : t('mesh.confirm.stop')"
          :ok-text="t('common.confirm')" :cancel-text="t('common.cancel')"
          @confirm="$emit('toggle-rule', e.id)"
        >
          <span
            class="sw" :class="{ off: e.disabled }"
            :title="e.disabled ? t('mesh.topo.enableRule') : t('mesh.topo.stopRule')"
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
        <span v-if="e.latencyUs" class="lat" :title="t('mesh.topo.rttSum')">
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
      >
        <div class="node-head">
          <span class="dot" :class="n.online ? 'on' : 'off'" />
          <span class="name" :title="n.name">{{ n.name }}</span>
          <span v-if="n.local" class="tag">{{ t('mesh.topo.builtin') }}</span>
        </div>
        <div class="node-ip mono">{{ n.meshIp || t('mesh.topo.unassigned') }}</div>
        <div class="node-sub">
          <span class="mono">{{ n.publicIp || '—' }}</span>
          <span class="caps" :class="{ warn: !n.relayCap && !n.local }">
            {{ n.local ? t('mesh.topo.localPanel') : n.relayCap ? t('mesh.topo.relayReady') : t('mesh.topo.upgradeNeeded') }}
          </span>
        </div>
        <!-- 隧道：状态 + 开关（开关直接放在节点上，不再另设列表） -->
        <div v-if="!n.local" class="node-tunnel" :class="tunnelTone(n)">
          <span class="tdot" />
          <span class="tlabel">{{ tunnelLabel(n) }}</span>
          <span
            class="rtt" :class="{ muted: !n.rttUs }"
            :title="n.rttUs ? t('mesh.topo.rttTitle') : t('mesh.topo.rttUnknown')"
          >{{ narrow ? fmtRtt(n.rttUs) : 'RTT ' + fmtRtt(n.rttUs) }}</span>
          <a-switch
            size="small"
            class="tsw"
            :checked="!!n.tunnelEnabled"
            :loading="busyId === n.id"
            :disabled="!n.online || (!n.tunnelCap && !n.tunnelEnabled)"
            :title="n.tunnelCap ? (n.tunnelEnabled ? t('mesh.topo.tunnelSwitchOff') : t('mesh.topo.tunnelSwitchOn')) : t('mesh.topo.tunnelTooOld')"
            @change="(v: any) => $emit('toggle-tunnel', n.id, !!v)"
          />
        </div>
        <div v-if="!n.local && n.tunnelStatus === 'up'" class="node-tbytes mono">
          ↓{{ shortBytes(n.tunnelRx) }} ↑{{ shortBytes(n.tunnelTx) }}
          <span v-if="n.tunnelDrops" class="drops">{{ t('mesh.topo.tunnelDrops', { n: n.tunnelDrops }) }}</span>
        </div>
        <div v-if="!n.local && n.tunnelEnabled && n.tunnelStatus === 'error' && n.tunnelError" class="node-err" :title="n.tunnelError">
          {{ n.tunnelError }}
        </div>
        <div v-if="ruleCountOf(n.id)" class="node-foot">
          {{ t('mesh.topo.ruleCount', { n: ruleCountOf(n.id) }) }}
        </div>
        <!-- 连线把手：从这里拖到另一台主机 = 新建一条「本机 → 对方」的转发 -->
        <span
          v-if="!n.local"
          class="link-handle"
          :title="t('mesh.topo.linkHandle')"
        />
      </div>
    </div>

    <div v-if="!layout.length" class="empty">{{ t('mesh.topo.empty') }}</div>

    <!-- 画布工具：缩放 / 适应 / 重置，移动端也能用 -->
    <div class="hud" @pointerdown.stop @wheel.stop>
      <button class="hud-btn" :title="t('mesh.topo.zoomIn')" @click="zoomBy(1.25)"><PlusOutlined /></button>
      <span class="hud-zoom">{{ zoomLabel }}</span>
      <button class="hud-btn" :title="t('mesh.topo.zoomOut')" @click="zoomBy(1 / 1.25)"><MinusOutlined /></button>
      <span class="hud-sep" />
      <button class="hud-btn" :title="t('mesh.topo.fit')" @click="fit"><CompressOutlined /></button>
      <a-popconfirm :title="t('mesh.topo.resetConfirm')" :ok-text="t('common.reset')" :cancel-text="t('common.cancel')" @confirm="resetLayout">
        <button class="hud-btn" :title="t('mesh.topo.resetPos')"><ReloadOutlined /></button>
      </a-popconfirm>
    </div>

    <div class="canvas-hint">{{ t('mesh.topo.hint') }}</div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  CompressOutlined, MinusOutlined, PlusOutlined, PoweroffOutlined, ReloadOutlined,
} from '@ant-design/icons-vue'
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
const { t } = useI18n()

const rootRef = ref<HTMLElement | null>(null)
const vw = ref(0)
const vh = ref(0)
const hoverRuleId = ref<number | null>(null)
const draggingId = ref<number | null>(null)
const panning = ref(false)

// ===== 无限画布：世界坐标系 + 平移 / 缩放 =====
const MIN_SCALE = 0.3
const MAX_SCALE = 2.2
const scale = ref(1)
const pan = ref({ x: 0, y: 0 })
const clamp = (v: number, lo: number, hi: number) => Math.min(hi, Math.max(lo, v))

const worldStyle = computed(() => ({
  transform: `translate3d(${pan.value.x}px, ${pan.value.y}px, 0) scale(${scale.value})`,
}))
// 网格跟着画布一起平移/缩放，避免「世界动了但底图没动」的错觉。
const gridStyle = computed(() => ({
  backgroundPosition: `${pan.value.x}px ${pan.value.y}px`,
  backgroundSize: `${22 * scale.value}px ${22 * scale.value}px`,
}))
const zoomLabel = computed(() => `${Math.round(scale.value * 100)}%`)

const toWorld = (clientX: number, clientY: number) => {
  const r = rootRef.value?.getBoundingClientRect()
  if (!r) return { x: 0, y: 0 }
  return {
    x: (clientX - r.left - pan.value.x) / scale.value,
    y: (clientY - r.top - pan.value.y) / scale.value,
  }
}

const zoomAt = (sx: number, sy: number, factor: number) => {
  const s = clamp(scale.value * factor, MIN_SCALE, MAX_SCALE)
  if (s === scale.value) return
  // 保持缩放锚点（屏幕坐标）下的世界点不动
  const wx = (sx - pan.value.x) / scale.value
  const wy = (sy - pan.value.y) / scale.value
  scale.value = s
  pan.value = { x: sx - wx * s, y: sy - wy * s }
}
const zoomBy = (factor: number) => zoomAt(vw.value / 2, vh.value / 2, factor)

const onWheel = (ev: WheelEvent) => {
  // 画布嵌在可滚动页面里：普通滚轮交给页面，Ctrl/⌘ + 滚轮（含触控板双指捏合）才缩放
  if (!ev.ctrlKey && !ev.metaKey) return
  ev.preventDefault()
  const r = rootRef.value?.getBoundingClientRect()
  if (!r) return
  const factor = Math.exp(-ev.deltaY * (ev.deltaMode === 1 ? 0.05 : 0.0015))
  zoomAt(ev.clientX - r.left, ev.clientY - r.top, factor)
}

// ===== 节点位置 =====
// 位置持久化到 localStorage（按主机 ID 记），现在存的是世界坐标，允许负值。
const POS_KEY = 'zj.mesh.positions'
const posMap = ref<Record<string, { x: number; y: number }>>({})
try {
  const raw = localStorage.getItem(POS_KEY)
  if (raw) posMap.value = JSON.parse(raw)
} catch { /* 忽略损坏的本地缓存 */ }

const savePos = () => {
  try { localStorage.setItem(POS_KEY, JSON.stringify(posMap.value)) } catch { /* 存储满时忽略 */ }
}

// 自动布局：宽屏环形、窄屏（移动端/右栏）竖排，都能在无限画布上自由拖动。
const autoPos = (i: number, total: number) => {
  if (props.narrow) {
    const gap = 190
    return { x: 0, y: (i - (total - 1) / 2) * gap }
  }
  if (total <= 2) {
    const dx = total === 1 ? 0 : 170
    return { x: i === 0 ? -dx : dx, y: 0 }
  }
  const rx = Math.max(230, 70 * total)
  const ry = Math.max(150, 50 * total)
  const angle = (Math.PI * 2 * i) / total - Math.PI / 2
  return { x: rx * Math.cos(angle), y: ry * Math.sin(angle) }
}

const layout = computed(() => {
  const list = props.nodes || []
  return list.map((n, i) => {
    const saved = posMap.value[String(n.id)]
    const p = saved || autoPos(i, list.length)
    return { ...n, x: p.x, y: p.y }
  })
})

const byId = computed(() => {
  const m: Record<number, any> = {}
  for (const n of layout.value) m[n.id] = n
  return m
})

let positioned = false
const fit = () => {
  const list = layout.value
  if (!list.length || !vw.value || !vh.value) return
  let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity
  for (const n of list) {
    minX = Math.min(minX, n.x); maxX = Math.max(maxX, n.x)
    minY = Math.min(minY, n.y); maxY = Math.max(maxY, n.y)
  }
  // 节点卡片半宽约 90、半高约 80，再留一圈呼吸空间
  const bw = maxX - minX + 240
  const bh = maxY - minY + 210
  const s = clamp(Math.min((vw.value - 16) / bw, (vh.value - 16) / bh, 1), MIN_SCALE, MAX_SCALE)
  scale.value = s
  pan.value = {
    x: vw.value / 2 - ((minX + maxX) / 2) * s,
    y: vh.value / 2 - ((minY + maxY) / 2) * s,
  }
  positioned = true
}

const resetLayout = () => {
  posMap.value = {}
  savePos()
  nextTick(fit)
}

// ===== 隧道 / 转发几何（世界坐标） =====
// 全互联隧道：节点不多时全连，多了会糊成一片。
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
const TUNNEL_LABELS = computed<Record<string, string>>(() => ({
  up: t('mesh.tunnel.up'),
  off: t('mesh.tunnel.off'),
  unsupported: t('mesh.tunnel.unsupported'),
  error: t('mesh.tunnel.error'),
  down: t('mesh.tunnel.down'),
  pending: t('mesh.tunnel.pending'),
}))
const tunnelLabel = (n: any) => {
  if (n.tunnelStatus === 'up') return TUNNEL_LABELS.value.up
  if (!n.tunnelEnabled) return n.tunnelCap ? TUNNEL_LABELS.value.off : TUNNEL_LABELS.value.unsupported
  switch (n.tunnelStatus) {
    case 'error': return TUNNEL_LABELS.value.error
    case 'down': return TUNNEL_LABELS.value.down
    default: return TUNNEL_LABELS.value.pending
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
      hint: t('mesh.topo.hintListen', {
        src: s.name, port: r.listenPort, dst: d.name, addr: dstAddr, dport: r.dstPort,
      })
        + (disabled ? t('mesh.topo.hintDisabled') : '')
        + (latencyUs ? t('mesh.topo.hintRelayRtt', { rtt: fmtRtt(latencyUs) }) : '')
        + t('mesh.topo.hintEdit'),
      d: `M ${s.x} ${s.y} Q ${mx} ${my} ${d.x} ${d.y}`,
      lx: mx0 + nx * badge,
      ly: my0 + ny * badge,
    })
  }
  return out
})

const ruleCountOf = (hostId: number) =>
  (props.rules || []).filter(r => r.srcHostId === hostId || r.dstHostId === hostId).length

// ===== 指针手势：单指平移 / 双指缩放 / 拖节点 / 拖线建规则 =====
type Mode = 'idle' | 'pan' | 'node' | 'link' | 'pinch'
let mode: Mode = 'idle'
const pointers = new Map<number, { x: number; y: number }>()
let windowBound = false

let panStart = { sx: 0, sy: 0, px: 0, py: 0 }
let panActive = false
let dragStart = { id: 0, wx: 0, wy: 0, nx: 0, ny: 0 }
let pinchStart = { dist: 1, scale: 1, ax: 0, ay: 0 }
let lastTap: { t: number; x: number; y: number } | null = null

const bindWindow = () => {
  if (windowBound) return
  windowBound = true
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', onPointerUp)
  window.addEventListener('pointercancel', onPointerCancel)
}
const unbindWindow = () => {
  if (!windowBound) return
  windowBound = false
  window.removeEventListener('pointermove', onPointerMove)
  window.removeEventListener('pointerup', onPointerUp)
  window.removeEventListener('pointercancel', onPointerCancel)
}

const beginPan = (ev: PointerEvent) => {
  mode = 'pan'
  panActive = false
  panStart = { sx: ev.clientX, sy: ev.clientY, px: pan.value.x, py: pan.value.y }
}

const beginNodeDrag = (ev: PointerEvent, id: number) => {
  const n = byId.value[id]
  if (!n) return
  mode = 'node'
  draggingId.value = id
  const w = toWorld(ev.clientX, ev.clientY)
  dragStart = { id, wx: w.x, wy: w.y, nx: n.x, ny: n.y }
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

const beginLink = (ev: PointerEvent, el: Element) => {
  const nodeEl = el.closest('.node') as HTMLElement | null
  const n = nodeEl ? byId.value[Number(nodeEl.dataset.nodeId)] : null
  if (!n) return
  mode = 'link'
  linking.value = { from: n.id, x1: n.x, y1: n.y }
  linkCursor.value = { x: n.x, y: n.y }
  hoverTargetId.value = null
  onPointerMove(ev)
}
const cancelLink = () => {
  linking.value = null
  hoverTargetId.value = null
}
const finishLink = (cx: number, cy: number) => {
  const from = linking.value?.from
  const t = nodeAt(cx, cy)
  cancelLink()
  if (from && t && t.id !== from) emit('connect', from, t.id)
}

// ---- 双指缩放 ----
const beginPinch = () => {
  if (mode === 'node') savePos()
  mode = 'pinch'
  draggingId.value = null
  cancelLink()
  panning.value = false
  panActive = false
  const pts = [...pointers.values()]
  if (pts.length < 2) { mode = 'idle'; return }
  const [a, b] = pts
  const mid = { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 }
  const anchor = toWorld(mid.x, mid.y)
  pinchStart = {
    dist: Math.max(1, Math.hypot(a.x - b.x, a.y - b.y)),
    scale: scale.value, ax: anchor.x, ay: anchor.y,
  }
}
const updatePinch = () => {
  const pts = [...pointers.values()]
  if (pts.length < 2) return
  const [a, b] = pts
  const dist = Math.max(1, Math.hypot(a.x - b.x, a.y - b.y))
  const s = clamp(pinchStart.scale * (dist / pinchStart.dist), MIN_SCALE, MAX_SCALE)
  const mid = { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 }
  const r = rootRef.value?.getBoundingClientRect()
  if (!r) return
  scale.value = s
  pan.value = {
    x: mid.x - r.left - pinchStart.ax * s,
    y: mid.y - r.top - pinchStart.ay * s,
  }
}

const onPointerDown = (ev: PointerEvent) => {
  if (ev.pointerType === 'mouse' && ev.button !== 0) return
  const el = ev.target as Element | null
  if (el?.closest('.hud')) return
  pointers.set(ev.pointerId, { x: ev.clientX, y: ev.clientY })
  bindWindow()
  // 第二根手指落下 = 双指缩放，无论第一根在拖节点还是平移
  if (pointers.size >= 2) { beginPinch(); return }
  if (el?.closest('.link-handle')) { beginLink(ev, el); return }
  // 节点内的交互控件（开关、规则标签）交给原生点击
  if (el?.closest('.port-badge') || el?.closest('.ant-switch')) return
  const nodeEl = el?.closest('.node') as HTMLElement | null
  const id = Number(nodeEl?.dataset?.nodeId || 0)
  if (nodeEl && id) { beginNodeDrag(ev, id); return }
  beginPan(ev)
}

const onPointerMove = (ev: PointerEvent) => {
  const p = pointers.get(ev.pointerId)
  if (!p) return
  p.x = ev.clientX
  p.y = ev.clientY
  if (mode === 'pinch') { updatePinch(); return }
  if (mode === 'pan') {
    if (!panActive) {
      // 先过 4px 阈值再算拖动，保留背景上的普通点击（点连线选中规则）
      if (Math.hypot(ev.clientX - panStart.sx, ev.clientY - panStart.sy) < 4) return
      panActive = true
      panning.value = true
    }
    pan.value = { x: panStart.px + ev.clientX - panStart.sx, y: panStart.py + ev.clientY - panStart.sy }
    return
  }
  if (mode === 'node') {
    const w = toWorld(ev.clientX, ev.clientY)
    const x = dragStart.nx + (w.x - dragStart.wx)
    const y = dragStart.ny + (w.y - dragStart.wy)
    posMap.value = { ...posMap.value, [String(dragStart.id)]: { x, y } }
    return
  }
  if (mode === 'link') {
    const w = toWorld(ev.clientX, ev.clientY)
    linkCursor.value = { x: w.x, y: w.y }
    const t = nodeAt(ev.clientX, ev.clientY)
    hoverTargetId.value = t && t.id !== linking.value?.from ? t.id : null
  }
}

// 移动端双击背景放大一档，符合地图类画布的操作习惯
const detectDoubleTap = (ev: PointerEvent) => {
  if (ev.pointerType === 'mouse') return
  const now = Date.now()
  if (lastTap && now - lastTap.t < 320 && Math.hypot(ev.clientX - lastTap.x, ev.clientY - lastTap.y) < 32) {
    lastTap = null
    const r = rootRef.value?.getBoundingClientRect()
    if (r) zoomAt(ev.clientX - r.left, ev.clientY - r.top, 1.8)
  } else {
    lastTap = { t: now, x: ev.clientX, y: ev.clientY }
  }
}

const onPointerUp = (ev: PointerEvent, cancelled = false) => {
  if (!pointers.has(ev.pointerId)) return
  const ended = mode
  if (ended === 'link') {
    if (cancelled) cancelLink()
    else finishLink(ev.clientX, ev.clientY)
  } else if (ended === 'node') {
    savePos()
  } else if (ended === 'pan') {
    if (!panActive) detectDoubleTap(ev)
    panning.value = false
  }
  pointers.delete(ev.pointerId)

  if (ended === 'pinch') {
    if (pointers.size >= 2) { beginPinch(); return }
    // 少了一根手指：剩下的那根继续平移，手感不断档
    if (pointers.size === 1) {
      const [, p] = [...pointers.entries()][0]
      mode = 'pan'
      panActive = true
      panning.value = true
      panStart = { sx: p.x, sy: p.y, px: pan.value.x, py: pan.value.y }
      return
    }
  }
  if (!pointers.size) {
    mode = 'idle'
    panning.value = false
    draggingId.value = null
    hoverTargetId.value = null
    unbindWindow()
  }
}
const onPointerCancel = (ev: PointerEvent) => onPointerUp(ev, true)

// ===== 尺寸：视口固定高，内部世界无界 =====
let ro: ResizeObserver | null = null
const measure = () => {
  const el = rootRef.value
  if (!el) return
  const w = el.clientWidth
  const h = el.clientHeight
  // 容器还没真正显示（后台标签页/动画中）：等 RO 报到真实尺寸再定位
  if (!w || !h) { vw.value = w; vh.value = h; return }
  if (!vw.value || !vh.value) {
    vw.value = w
    vh.value = h
    if (!positioned) nextTick(fit)
    return
  }
  if (w === vw.value && h === vh.value) return
  // 视口尺寸变化时保持画布中心的世界点不动，不打断用户正在看的位置
  pan.value = {
    x: pan.value.x + (w - vw.value) / 2,
    y: pan.value.y + (h - vh.value) / 2,
  }
  vw.value = w
  vh.value = h
}

onMounted(() => {
  measure()
  ro = new ResizeObserver(measure)
  if (rootRef.value) ro.observe(rootRef.value)
  if (props.nodes?.length) nextTick(fit)
})

// 节点数据异步到达（或画布刚拿到有效尺寸）：第一次出现节点时自动适应画布
watch(() => (props.nodes || []).map((n: any) => n.id).join(','), () => {
  if (positioned || !props.nodes?.length) return
  nextTick(fit)
})

onBeforeUnmount(() => {
  ro?.disconnect()
  unbindWindow()
})
</script>

<style scoped>
.mesh-canvas {
  position: relative;
  height: 430px;
  border: 1px solid var(--border-card);
  border-radius: var(--radius-cards);
  background: var(--surface-card);
  background-image: radial-gradient(circle at 1px 1px, rgba(59, 130, 246, 0.14) 1px, transparent 0);
  background-size: 22px 22px;
  overflow: hidden;
  touch-action: none;
  user-select: none;
  cursor: grab;
}
/* 窄屏（移动端 / 嵌入右栏）：高度跟随视口，不再用固定像素框死 */
.mesh-canvas.narrow { height: clamp(320px, 58vh, 460px); }
.mesh-canvas.panning { cursor: grabbing; }

.canvas-world {
  position: absolute;
  left: 0;
  top: 0;
  width: 0;
  height: 0;
  transform-origin: 0 0;
  will-change: transform;
}

.edges {
  position: absolute;
  left: -4000px;
  top: -4000px;
  overflow: visible;
  pointer-events: none;
  z-index: 0;
}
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
  z-index: 3;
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

/* 连线把手：悬停节点时出现在右缘（触屏设备常驻，方便拖线） */
.link-handle {
  position: absolute; right: -7px; top: 50%; width: 13px; height: 13px; margin-top: -7px;
  border-radius: 50%; border: 2px solid var(--color-action-blue);
  background: var(--surface-card); cursor: crosshair;
  opacity: 0; pointer-events: none;
  transition: opacity var(--motion-fast), transform var(--motion-fast);
}
.node:hover .link-handle { opacity: 1; pointer-events: auto; }
.link-handle:hover { transform: scale(1.15); background: var(--color-action-blue); }

.port-badge {
  position: absolute; transform: translate(-50%, -50%);
  display: inline-flex; align-items: center; gap: 4px;
  padding: 2px 7px; border-radius: 6px;
  border: 1px solid var(--border-card);
  background: var(--surface-card);
  font-size: 10px; white-space: nowrap; cursor: pointer;
  box-shadow: var(--shadow-rest);
  z-index: 2;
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
  color: var(--color-slate); font-size: 12px; pointer-events: none;
}

/* 画布工具条 */
.hud {
  position: absolute; top: 10px; right: 10px; z-index: 6;
  display: flex; flex-direction: column; align-items: center; gap: 3px;
  padding: 4px; border: 1px solid var(--border-card); border-radius: 8px;
  background: var(--surface-card); box-shadow: var(--shadow-rest);
}
.hud-btn {
  width: 26px; height: 26px; border: none; border-radius: 6px;
  background: transparent; color: var(--color-slate); cursor: pointer;
  display: inline-flex; align-items: center; justify-content: center; font-size: 13px;
  transition: background var(--motion-fast), color var(--motion-fast);
}
.hud-btn:hover { background: var(--bg-selected); color: var(--color-action-blue); }
.hud-zoom {
  font-size: 9.5px; line-height: 1; color: var(--color-slate);
  font-variant-numeric: tabular-nums; padding: 2px 0;
}
.hud-sep { width: 18px; height: 1px; background: var(--border-card); }

.canvas-hint {
  position: absolute; left: 12px; bottom: 10px; z-index: 5;
  font-size: 11px; color: var(--color-slate); opacity: 0.75;
  pointer-events: none;
  text-shadow: 0 1px 2px var(--surface-card);
}

.mesh-canvas.narrow .node { width: 158px; padding: 7px 9px; }

/* 触屏设备没有 hover：连线把手常驻并放大命中区域 */
@media (hover: none) {
  .node .link-handle {
    opacity: .9; pointer-events: auto;
    width: 24px; height: 24px; right: -12px; margin-top: -12px;
    border-width: 3px;
  }
}
/* 移动端隐藏冗长提示，把空间留给画布 */
@media (max-width: 767px) {
  .canvas-hint { font-size: 10px; opacity: .65; }
}
</style>
