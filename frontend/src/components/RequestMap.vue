<template>
  <div class="request-map" :class="{ fill }">
    <a-space class="map-toolbar" wrap>
      <!-- GeoIP 管理：状态标签即入口，统一收纳数据库下载/上传与服务器位置校准；
           compact（仪表盘卡片）只留只读标签，不提供管理操作 -->
      <a-popover v-if="!compact && geoLoaded !== null" v-model:open="geoPopOpen" trigger="click" placement="bottomLeft">
        <a-tag :color="geoLoaded ? 'green' : 'orange'" class="geo-tag-trigger">
          {{ geoLoaded ? t('map.geo.loaded') : t('map.geo.notLoaded') }}<span class="geo-tag-caret">▾</span>
        </a-tag>
        <template #content>
          <div class="geo-pop">
            <div class="dim">{{ t('map.geo.dbLabel', { status: geoLoaded ? t('map.geo.dbLoaded') : t('map.geo.dbMissing') }) }}</div>
            <a-space style="margin-top: 8px" wrap>
              <a-button size="small" @click="downloadGeo">{{ t('map.geo.download') }}</a-button>
              <a-upload :show-upload-list="false" :custom-request="uploadGeo"><a-button size="small">{{ t('map.geo.upload') }}</a-button></a-upload>
            </a-space>
            <!-- 服务器位置：显示当前来源/精度，可手动指定坐标校准（GeoLite2 对服务器 IP 常只有国家级精度） -->
            <a-divider style="margin: 10px 0" />
            <div class="dim">{{ t('map.geo.serverLoc', { value: serverLocText }) }}</div>
            <div class="loc-inputs">
              <a-input-number v-model:value="manualLon" :placeholder="t('map.geo.lon')" :min="-180" :max="180" :step="0.0001" />
              <a-input-number v-model:value="manualLat" :placeholder="t('map.geo.lat')" :min="-90" :max="90" :step="0.0001" />
            </div>
            <a-space style="margin-top: 8px">
              <a-button size="small" type="primary" :disabled="manualLon == null || manualLat == null" @click="saveServerLoc">{{ t('map.geo.locate') }}</a-button>
              <a-button size="small" :disabled="!hasManual" @click="clearServerLoc">{{ t('map.geo.clearLocate') }}</a-button>
            </a-space>
            <div class="dim" style="margin-top: 8px">
              {{ t('map.geo.autoHint') }}
            </div>
          </div>
        </template>
      </a-popover>
      <a-tag v-else-if="geoLoaded !== null" :color="geoLoaded ? 'green' : 'orange'">{{ geoLoaded ? t('map.geo.loaded') : t('map.geo.notLoaded') }}</a-tag>
      <a-tag color="blue">{{ t('map.rate', { rate: fmtNumber(rate) }) }}</a-tag>
      <template v-if="!compact">
        <!-- 地区屏蔽/开放：按国家/矩形/多边形隐藏或放行某地区（只影响地图显示与统计口径，不拦截请求） -->
        <a-popover v-model:open="maskPopOpen" trigger="click" placement="bottomLeft">
          <a-button size="small" :type="maskMode === 'off' ? 'default' : 'primary'" :danger="maskMode === 'block'">
            {{ maskMode === 'allow' ? t('map.mask.allow') : t('map.mask.block') }}<span v-if="maskActive" class="mask-count"> · {{ fmtNumber(maskCount) }}</span>
            <span v-if="maskActive && maskEnforceWanted" class="mask-state" :class="{ warn: !maskEnforced }">{{ maskEnforced ? t('map.mask.enforcing') : t('map.mask.notEnforced') }}</span>
          </a-button>
          <template #content>
            <div class="mask-pop">
              <!-- 模式切换：off=不使用（规则保留），block/allow 各存一套规则，切换不丢数据 -->
              <a-radio-group v-model:value="maskModeDraft" size="small" button-style="solid" class="mask-mode">
                <a-radio-button value="off">{{ t('map.mask.modeOff') }}</a-radio-button>
                <a-radio-button value="block">{{ t('map.mask.modeBlock') }}</a-radio-button>
                <a-radio-button value="allow">{{ t('map.mask.modeAllow') }}</a-radio-button>
              </a-radio-group>
              <div class="dim mask-mode-tip">
                <template v-if="maskModeDraft === 'off'">
                  {{ t('map.mask.tipOff') }}
                </template>
                <template v-else-if="maskModeDraft === 'block'">
                  {{ t('map.mask.tipBlockPrefix') }}<span class="mask-red">{{ t('map.mask.red') }}</span>{{ t('map.mask.tipBlockSuffix') }}
                </template>
                <template v-else>
                  {{ t('map.mask.tipAllowPrefix') }}<span class="mask-green">{{ t('map.mask.green') }}</span>{{ t('map.mask.tipAllowSuffix') }}
                </template>
              </div>
              <template v-if="maskModeDraft !== 'off'">
                <div class="mask-section">
                  <div class="mask-label">{{ t('map.mask.byCountry') }}</div>
                  <a-select
                    v-model:value="maskCountries"
                    mode="multiple"
                    allow-clear
                    style="width: 100%"
                    :placeholder="maskModeDraft === 'allow' ? t('map.mask.allowPlaceholder') : t('map.mask.blockPlaceholder')"
                    :options="countryOptions"
                    :filter-option="filterCountry"
                  />
                  <!-- 地图点选：比在下拉里翻 200 个国家直观，点一下就加入当前模式的列表 -->
                  <a-button size="small" block :type="countryPick ? 'primary' : 'default'" style="margin-top: 6px" @click="toggleCountryPick">
                    {{ countryPick ? t('map.mask.pickActive') : t('map.mask.pickStart') }}
                  </a-button>
                </div>
                <div class="mask-section">
                  <div class="mask-label">{{ t('map.mask.byArea') }}</div>
                  <div v-for="(r, i) in maskRects" :key="'r' + i" class="mask-shape-row">
                    <span class="mask-shape-text">
                      {{ t('map.mask.rectItem', { index: i + 1, west: r.west ?? '?', south: r.south ?? '?', east: r.east ?? '?', north: r.north ?? '?' }) }}
                    </span>
                    <a-button type="text" size="small" danger @click="maskRects.splice(i, 1)">{{ t('common.delete') }}</a-button>
                  </div>
                  <div v-for="(p, i) in maskPolys" :key="'p' + i" class="mask-shape-row">
                    <span class="mask-shape-text">{{ t('map.mask.polyItem', { index: i + 1, count: p.points.length }) }}</span>
                    <a-button type="text" size="small" danger @click="maskPolys.splice(i, 1)">{{ t('common.delete') }}</a-button>
                  </div>
                  <a-button size="small" block type="dashed" @click="openDrawTool">
                    {{ (maskRects.length + maskPolys.length) ? t('map.mask.continueDraw') : t('map.mask.startDraw') }}
                  </a-button>
                  <div class="dim" style="margin-top: 4px">
                    {{ t('map.mask.drawHint') }}
                  </div>
                </div>
              </template>
              <a-space style="margin-top: 10px" wrap>
                <a-button size="small" type="primary" :loading="maskSaving" @click="saveMask">{{ t('common.save') }}</a-button>
                <a-button size="small" :disabled="!maskActive" @click="clearMask">{{ t('map.mask.clearCurrent') }}</a-button>
              </a-space>
              <div v-if="maskModeDraft !== 'off'" class="mask-enforce">
                <a-checkbox v-model:checked="maskEnforceDraft">{{ t('map.mask.enforce') }}</a-checkbox>
                <div class="dim">
                  {{ t('map.mask.enforceHint') }}
                  <template v-if="maskModeDraft === 'allow'">{{ t('map.mask.allowWarn') }}</template>
                </div>
              </div>
              <div class="dim mask-pop-note">
                {{ t('map.mask.note') }}
              </div>
              <a-alert
                v-if="maskWarn" type="warning" show-icon style="margin-top: 8px"
                :message="t('map.mask.warnMessage', { msg: maskWarn })"
              />
            </div>
          </template>
        </a-popover>
        <span class="dim">{{ t('map.tools.logHint') }}</span>
      </template>
    </a-space>

    <div class="map-wrap" @mouseleave="onMapLeave">
      <div
        ref="mapBox"
        class="map-box"
        :class="{ 'box-selecting': boxSelecting || polyDrawing }"
        :style="{ '--map-height': height + 'px' }"
      ></div>
      <!-- 绘制遮罩：矩形工具拖拽框选；多点成形工具单击加点。独占鼠标事件，zrender 收不到拖动就不会平移地图。
           按住 Ctrl（或 Cmd）时不拦截事件：滚轮缩放、拖拽平移交给地图自己处理，方便先放大再画。 -->
      <div
        v-if="drawOpen && drawTool === 'rect'"
        class="box-select-mask"
        :class="{ 'nav-mode': drawNavMode }"
        @mousedown="onBoxDown"
      ></div>
      <!-- 多点成形遮罩：单击加点、双击/回车闭合；SVG 覆盖层实时画顶点、已连线与到鼠标的虚线预览 -->
      <div
        v-if="drawOpen && drawTool === 'poly'"
        class="box-select-mask"
        :class="{ 'nav-mode': drawNavMode }"
        @click="onPolyClick"
        @dblclick="onPolyDblClick"
        @mousemove="onPolyHover"
        @mouseleave="polyHover = null"
      >
        <svg class="poly-preview" width="100%" height="100%">
          <polyline
            v-if="polyScreenPts.length > 1"
            :points="polySvgPoints"
            fill="none" :stroke="drawColor" stroke-width="1.6"
          />
          <line
            v-if="polyHover && polyScreenPts.length"
            :x1="polyScreenPts[polyScreenPts.length - 1].x" :y1="polyScreenPts[polyScreenPts.length - 1].y"
            :x2="polyHover.x" :y2="polyHover.y"
            :stroke="drawColor" stroke-width="1" stroke-dasharray="4 3"
          />
          <circle
            v-for="(p, i) in polyScreenPts" :key="i"
            :cx="p.x" :cy="p.y" r="4.5"
            :fill="drawColor" stroke="#fff" stroke-width="1.5"
          />
        </svg>
      </div>
      <!-- 底图未就绪提示：只兜底 echarts/底图数据本身的加载窗口（摘要数据未到底图也会先画出来） -->
      <div v-if="!mapReady && !geoFailed" class="map-hint"><a-spin size="small" /><span>{{ t('map.tools.mapLoading') }}</span></div>
      <div v-else-if="geoFailed" class="map-hint"><span>{{ t('map.tools.mapFailed') }}</span></div>
      <!-- 绘制工具条（仿截图工具）：左侧工具切换（矩形 / 多点成形），中间进度提示，右侧取消 + 保存 -->
      <div v-if="drawOpen" class="draw-bar">
        <a-radio-group v-model:value="drawTool" size="small" button-style="solid" class="draw-tools">
          <a-radio-button value="rect">{{ t('map.draw.rect') }}</a-radio-button>
          <a-radio-button value="poly">{{ t('map.draw.poly') }}</a-radio-button>
        </a-radio-group>
        <span class="bsh-text">
          <template v-if="drawTool === 'rect'">
            <template v-if="boxLive">{{ t('map.draw.boxLive', { west: boxLive.west, south: boxLive.south, east: boxLive.east, north: boxLive.north }) }}</template>
            <template v-else>{{ t('map.draw.boxHint') }}</template>
          </template>
          <template v-else>
            {{ t('map.draw.points', { count: fmtNumber(polyScreenPts.length) }) }}{{ polyScreenPts.length >= 3 ? t('map.draw.pointsClose') : t('map.draw.pointsNeed') }}
          </template>
          <span v-if="drawDirty" class="bsh-added">{{ t('map.draw.added', { count: fmtNumber(drawAddedRects + drawAddedPolys) }) }}</span>
          <span class="bsh-nav">{{ drawNavMode ? t('map.draw.navOn') : t('map.draw.navOff') }}</span>
        </span>
        <span class="draw-actions">
          <a-button type="link" size="small" @click="cancelDraw">{{ t('map.draw.cancel') }}</a-button>
          <a-button type="primary" size="small" :loading="maskSaving" :disabled="!drawDirty" @click="saveAndExitDraw">{{ t('common.save') }}</a-button>
        </span>
      </div>

      <!-- 地图点选国家工具条：点选期间弹层已收起，用这条浮条提示进度并可直接回到弹层保存 -->
      <div v-if="countryPick" class="draw-bar">
        <span class="bsh-text">
          {{ t('map.draw.pickPrefix') }}<span :class="maskModeDraft === 'allow' ? 'mask-green' : 'mask-red'">{{ maskModeDraft === 'allow' ? t('map.mask.allowTag') : t('map.mask.blockTag') }}</span>{{ t('map.draw.pickSuffix') }}
          {{ t('map.draw.pickCount', { count: fmtNumber(maskCountries.length) }) }}
        </span>
        <span class="draw-actions">
          <a-button type="link" size="small" @click="exitCountryPick">{{ t('map.draw.done') }}</a-button>
        </span>
      </div>

      <!-- 悬停流向 → 冻结画面 + 实时请求树。数据只来自本页 SSE 内存缓冲，不落库 -->
      <div v-if="inspectRoute" class="flow-inspect">
        <div class="fi-head">
          <div class="fi-title">
            <span class="fi-pulse"></span>
            <span class="fi-city">{{ inspectRoute.label }}</span>
            <a-tag color="gold" class="fi-tag">{{ t('map.inspect.paused') }}</a-tag>
          </div>
          <a-button type="text" size="small" @click="closeInspect">{{ t('map.inspect.resume') }}</a-button>
        </div>
        <div class="fi-meta">
          {{ t('map.inspect.meta', { sites: fmtNumber(inspectSiteCount), paths: fmtNumber(inspectPathCount), requests: fmtNumber(inspectEntries.length) }) }}
          <span v-if="inspectLiveTotal" class="fi-live">{{ t('map.inspect.live', { count: fmtNumber(inspectLiveTotal) }) }}</span>
        </div>
        <div class="fi-tip">{{ t('map.inspect.tip', { cap: fmtNumber(captureCap) }) }}</div>
        <div class="fi-tree">
          <a-tree
            v-if="inspectTree.length"
            :tree-data="inspectTree"
            :expanded-keys="inspectExpanded"
            :selectable="true"
            block-node
            @expand="(keys: any) => (inspectExpanded = keys)"
            @select="onInspectSelect"
          />
          <a-empty v-else :description="t('map.inspect.waiting')" :image-style="{ height: '40px' }" />
        </div>
      </div>
    </div>

    <!-- 统计时间范围放在地图下方（与详细统计同区），避免误读为地图实时数据的过滤条件；compact 模式已并入上方工具条 -->
    <div v-if="!compact" class="stats-range">
      <a-select v-model:value="minutes" style="width: 140px" :options="minuteOpts" @change="load" />
      <span class="dim">{{ t('map.stats.range') }}</span>
    </div>

    <!-- 站点请求树：各网站 → 请求路径 → 次数。固定最近 24 小时窗口（与地图统计窗口无关），独立 60s 轮询 -->
    <a-collapse v-if="!compact" v-model:activeKey="treeOpen" :bordered="false" class="details-collapse">
      <a-collapse-panel key="tree">
        <template #header>
          <span class="details-title">{{ t('map.stats.treeTitle') }}</span>
          <span class="dim details-hint">{{ t('map.stats.treeHint', { total: fmtNumber(treeTotal) }) }}</span>
        </template>
        <a-tree
          v-if="treeData.length"
          :tree-data="treeData"
          :expanded-keys="treeExpanded"
          block-node
          :selectable="false"
          :height="380"
          @expand="(keys: any) => (treeExpanded = keys)"
        />
        <a-empty v-else :description="t('map.stats.treeEmpty')" :image-style="{ height: '48px' }" />
      </a-collapse-panel>
    </a-collapse>

    <!-- 地图下方详细信息：默认收纳，点击标题展开（完整地图页专属，仪表盘 compact 模式不渲染） -->
    <a-collapse v-if="!compact" v-model:activeKey="detailsOpen" :bordered="false" class="details-collapse">
      <a-collapse-panel key="details">
        <template #header>
          <span class="details-title">{{ t('map.stats.detailsTitle') }}</span>
          <span class="dim details-hint">{{ detailsOpen.length ? t('map.stats.collapse') : t('map.stats.expand') }}</span>
        </template>
        <a-row :gutter="12" style="margin-bottom: 12px">
          <a-col :span="24">
            <a-card :title="t('map.stats.cities')" size="small">
              <a-table :data-source="summary.cities" :columns="cityCols" size="small" :row-key="(r: any) => r.country + '|' + r.city + '|' + r.lat + ',' + r.lon" :pagination="false" :scroll="{ x: 520, y: 240 }">
                <template #bodyCell="{ column, record }">
                  <template v-if="column.key === 'city'">
                    <template v-if="record.city">{{ record.city }}</template>
                    <span class="dim" v-else>{{ t('map.stats.countryLevel') }}</span>
                  </template>
                  <template v-else-if="column.key === 'country'">{{ countryName(record.country) }} ({{ record.country }})</template>
                  <template v-else-if="column.key === 'bytes'">{{ fmtBytes(record.bytes) }}</template>
                </template>
              </a-table>
            </a-card>
          </a-col>
        </a-row>
        <a-row :gutter="12">
          <a-col :span="8">
            <a-card :title="t('map.stats.countries')" size="small">
              <a-table :data-source="summary.countries" :columns="countryCols" size="small" row-key="country" :pagination="false" :scroll="{ x: 420, y: 240 }">
                <template #bodyCell="{ column, record }">
                  <template v-if="column.key === 'country'">{{ countryName(record.country) }} ({{ record.country }})</template>
                  <template v-else-if="column.key === 'bytes'">{{ fmtBytes(record.bytes) }}</template>
                </template>
              </a-table>
            </a-card>
          </a-col>
          <a-col :span="8">
            <a-card :title="t('map.stats.sites')" size="small">
              <a-table :data-source="summary.sites" :columns="siteCols" size="small" row-key="site" :pagination="false" :scroll="{ x: 360, y: 240 }">
                <template #bodyCell="{ column, record }">
                  <template v-if="column.key === 'bytes'">{{ fmtBytes(record.bytes) }}</template>
                </template>
              </a-table>
            </a-card>
          </a-col>
          <a-col :span="8">
            <a-card :title="t('map.stats.statuses')" size="small">
              <a-space wrap>
                <a-tag v-for="(v, k) in summary.statuses" :key="k" :color="statusColor(k)">{{ k }}: {{ fmtNumber(v) }}</a-tag>
              </a-space>
              <a-descriptions v-if="summary.total != null" :column="1" size="small" style="margin-top: 12px">
                <a-descriptions-item :label="t('map.stats.totalRequests')">{{ fmtNumber(summary.total) }}</a-descriptions-item>
                <a-descriptions-item :label="t('map.stats.errors')">{{ summary.errors == null ? '-' : fmtNumber(summary.errors) }}</a-descriptions-item>
                <a-descriptions-item :label="t('map.stats.totalBytes')">{{ fmtBytes(summary.bytes) }}</a-descriptions-item>
                <a-descriptions-item v-if="summary.maskedTotal" :label="t('map.stats.masked')">
                  <span class="mask-red">{{ fmtNumber(summary.maskedTotal) }}</span>
                  <span class="dim"> · {{ fmtBytes(summary.maskedBytes) }}{{ t('map.stats.maskedExcluded') }}</span>
                </a-descriptions-item>
              </a-descriptions>
            </a-card>
          </a-col>
        </a-row>
      </a-collapse-panel>
    </a-collapse>

    <!-- 请求详情：字段全部来自 SSE 推送，不查库 -->
    <a-drawer v-model:open="detailOpen" :title="t('map.detail.title')" placement="right" :width="460">
      <template v-if="detailEntry">
        <div class="det-line">
          <a-tag :color="statusColor(Math.floor(detailEntry.status / 100) + 'xx')">{{ detailEntry.status }}</a-tag>
          <span class="det-method">{{ detailEntry.method || '-' }}</span>
          <span class="det-path">{{ detailEntry.path || '-' }}</span>
          <a-tag v-if="detailEntry.masked" color="red">{{ t('map.detail.maskedArea') }}</a-tag>
        </div>
        <a-descriptions :column="1" size="small" bordered class="det-desc">
          <a-descriptions-item :label="t('map.detail.time')">{{ fmtTime(detailEntry.time) }}</a-descriptions-item>
          <a-descriptions-item :label="t('map.detail.ip')">{{ detailEntry.ip || '-' }}</a-descriptions-item>
          <a-descriptions-item :label="t('map.detail.region')">{{ detailEntry.city ? detailEntry.city + ', ' : '' }}{{ countryName(detailEntry.country) }}</a-descriptions-item>
          <a-descriptions-item :label="t('map.detail.site')">{{ detailEntry.site }}</a-descriptions-item>
          <a-descriptions-item :label="t('map.detail.method')">{{ detailEntry.method || '-' }}</a-descriptions-item>
          <a-descriptions-item :label="t('map.detail.path')">
            <a-typography-text copyable class="det-path-full">{{ detailEntry.path || '-' }}</a-typography-text>
          </a-descriptions-item>
          <a-descriptions-item :label="t('map.detail.status')">{{ detailEntry.status }}</a-descriptions-item>
          <a-descriptions-item :label="t('map.detail.bytes')">{{ fmtBytes(detailEntry.bytes) }}</a-descriptions-item>
          <a-descriptions-item :label="t('map.detail.flow')">{{ inspectRoute ? inspectRoute.label : '-' }}</a-descriptions-item>
        </a-descriptions>
        <div class="det-block">
          <div class="det-label">Referer</div>
          <a-typography-text v-if="detailEntry.referer" copyable class="det-value">{{ detailEntry.referer }}</a-typography-text>
          <span v-else class="dim">{{ t('map.detail.notRecorded') }}</span>
        </div>
        <div class="det-block">
          <div class="det-label">User-Agent</div>
          <a-typography-text v-if="detailEntry.ua" copyable class="det-value">{{ detailEntry.ua }}</a-typography-text>
          <span v-else class="dim">{{ t('map.detail.notRecorded') }}</span>
        </div>
      </template>
    </a-drawer>
  </div>
</template>

<script setup lang="ts">
import { computed, onActivated, onDeactivated, onMounted, onUnmounted, ref, nextTick, watch } from 'vue'
import { message } from 'ant-design-vue'
import { useI18n } from 'vue-i18n'
import { get, getQuiet, post, sseTopic, upload } from '../api'
import { fmtBytes, fmtNumber, fmtTime } from '../utils/format'
import { intlLocale } from '../i18n'
import { timezoneOption } from '../utils/timezone'
import { useTheme } from '../store/theme'
import { countryName, mapNameOf, COUNTRY_CENTROIDS, COUNTRY_ZH, isoOfMapName } from '../utils/countries'
import { countriesInMask } from '../utils/maskEnforce'

/** 请求地图（地图 + 流向 + 详细统计）。仪表盘与「请求地图」页共用，避免两套逻辑。 */
const props = withDefaults(defineProps<{ compact?: boolean; height?: number; fill?: boolean }>(), { compact: false, height: 480 })

const { t } = useI18n()
const ui = useTheme()
const minuteOpts = computed(() => [
  { label: t('map.stats.minutes10'), value: 10 }, { label: t('map.stats.minutes60'), value: 60 },
  { label: t('map.stats.hours6'), value: 360 }, { label: t('map.stats.hours24'), value: 1440 },
])
const statusColor = (k: string | number) => (String(k) === '2xx' ? 'green' : String(k) === '5xx' ? 'red' : String(k) === '4xx' ? 'orange' : 'blue')

const minutes = ref(60)
const summary = ref<any>({ countries: [], sites: [], statuses: {}, recent: [] })

// 站点请求树：固定最近 24 小时窗口（与地图统计窗口无关），独立 60s 轮询（仅完整地图页）
const treeOpen = ref<string[]>(['tree'])
const treeSummary = ref<any>(null)
const treeExpanded = ref<(string | number)[]>([])
const treeTotal = computed(() => treeSummary.value?.total ?? 0)
// 树结构：站点（·总次数）→ 路径（·次数），站点默认全部展开
const treeData = computed(() =>
  (treeSummary.value?.sites || []).map((s: any) => ({
    key: 'site:' + s.site,
    title: t('map.stats.treeSite', { site: s.site, count: fmtNumber(s.count) }),
    selectable: false,
    children: (s.paths || []).map((p: any) => ({
      key: `path:${s.site}:${p.path}`,
      title: t('map.stats.treePath', { path: p.path, count: fmtNumber(p.count) }),
      selectable: false,
      isLeaf: true,
    })),
  })),
)
watch(treeData, (d) => { treeExpanded.value = d.map((n: any) => n.key) })
const loadTree = async () => {
  // 60s 轮询 + 首屏加载：摘要树失败静默，等下一轮/SSE 流补齐
  try { treeSummary.value = await getQuiet('/api/logmap/summary', { minutes: 1440, recent: 0, paths: 1 }) } catch { /* 后台刷新失败静默 */ }
}
let treeTimer: any = null

const geoLoaded = ref<boolean | null>(null) // null=未探测（不渲染徽标），true/false=已确认加载状态
const chartReady = ref(false)
const mapReady = ref(false) // 底图（世界地图）已画出：摘要数据未到也先显示底图，不等数据
const geoFailed = ref(false) // world.json 拉取失败：地图区提示，后续渲染时自动重试
let geoReady = false // 底图数据是否已注册进 echarts（未注册就 setOption geo.map 会报错）
const mapBox = ref<HTMLElement | null>(null)
const detailsOpen = ref<string[]>([]) // 默认收纳详细信息
let chart: any = null
let initPromise: Promise<void> | null = null
let active = false
let stopStream: (() => void) | null = null
let timer: any = null
let sweepTimer: any = null
let resizeObserver: ResizeObserver | null = null
// 增量渲染用：只在底图/暂停态变化时重建，其余帧只换 series 数据。
// 这样缩放/拖拽后的视角和点线锚点不会被 setOption(notMerge) 冲掉。
let lastPaused: boolean | null = null
let lastGeoKey = ''

const countryCols = computed(() => [
  { title: t('map.cols.country'), key: 'country' },
  { title: t('map.cols.count'), dataIndex: 'count', key: 'count', width: 80 },
  { title: t('map.cols.percent'), dataIndex: 'percent', key: 'percent', width: 70, customRender: (o: any) => o.value == null ? '-' : fmtNumber(o.value, { minimumFractionDigits: 1, maximumFractionDigits: 1 }) + '%' },
  { title: t('map.cols.bytes'), key: 'bytes', width: 90 },
])
const cityCols = computed(() => [
  { title: t('map.cols.city'), key: 'city' },
  { title: t('map.cols.country'), key: 'country', width: 150 },
  { title: t('map.cols.count'), dataIndex: 'count', key: 'count', width: 80 },
  { title: t('map.cols.bytes'), key: 'bytes', width: 100 },
])
const siteCols = computed(() => [
  { title: t('map.cols.site'), dataIndex: 'site', key: 'site' },
  { title: t('map.cols.count'), dataIndex: 'count', key: 'count', width: 80 },
  { title: t('map.cols.bytes'), key: 'bytes', width: 100 },
])

// 国家/地区展示名与地图地区名统一走 utils/countries（242 个国家/地区，与后端 Centroids 对齐）；
// 展示名由 ICU 按当前界面语言本地化，地图着色仍按 world.json 的英文地区名匹配。
const mapName = (c: string) => mapNameOf(c)

// 国家质心：与后端同一份数据（utils/countries），GeoIP 缺坐标时回退
const centroids: Record<string, [number, number]> = COUNTRY_CENTROIDS

// ---- 地区屏蔽/开放（展示层）：命中规则的请求不进地图统计，实时流里以红色标出 ----
// 与「安全中心按国家封禁」不同：这里不拦截请求，只影响地图显示与统计口径。
// 三种模式（off 不使用 / block 屏蔽 / allow 开放）：两套规则独立保存，切换/关闭都不丢数据。
type MaskMode = 'off' | 'block' | 'allow'
type MaskRectForm = { west: number | null; south: number | null; east: number | null; north: number | null }
type MaskPoly = { points: { lon: number; lat: number }[] }
const maskPopOpen = ref(false)
// 点选国家/绘制期间弹层必须收起来（遮住地图就没法点选了）。antd Popover 在内容区按钮点击后
// 会再 emit 一次 open=true，同步赋值与 requestAnimationFrame 都压不住，这里延后一小段时间关第二次。
const closeMaskPopoverSoon = () => {
  maskPopOpen.value = false
  setTimeout(() => { maskPopOpen.value = false }, 60)
  requestAnimationFrame(() => { maskPopOpen.value = false })
}
// GeoIP 管理弹层（状态标签即入口）：与地区屏蔽弹层互斥，避免两个面板同时挂在触发按钮下方互相盖住
const geoPopOpen = ref(false)
const maskSaving = ref(false)
const maskModeDraft = ref<MaskMode>('off')
const maskEnforceDraft = ref(false)
const maskCountries = ref<string[]>([])
const maskRects = ref<MaskRectForm[]>([])
const maskPolys = ref<MaskPoly[]>([])
const emptyMaskRule = () => ({ countries: [], rects: [], polygons: [] })
// 生效中的配置（来自 summary.mask）：{ mode, block:{...}, allow:{...} }；无配置时 = off
const activeMaskCfg = computed(() => summary.value.mask || { mode: 'off', block: emptyMaskRule(), allow: emptyMaskRule() })
const maskMode = computed<MaskMode>(() => {
  const m = activeMaskCfg.value.mode
  return m === 'allow' ? 'allow' : m === 'block' ? 'block' : 'off'
})
// 当前模式生效的规则（渲染用）；off 不使用任何规则
const activeMask = computed<any>(() => {
  if (maskMode.value === 'off') return {}
  return (maskMode.value === 'allow' ? activeMaskCfg.value.allow : activeMaskCfg.value.block) || {}
})
const maskRuleCount = (r: any) => (r?.countries?.length || 0) + (r?.rects?.length || 0) + (r?.polygons?.length || 0)
const maskActive = computed(() => maskMode.value !== 'off' && maskRuleCount(activeMask.value) > 0)
// 勾选了「真实拦截」且模式生效。注意：勾选≠一定生效——GeoIP 缺失/图形未覆盖任何国家时后端会返回
// maskWarning，前端据此显示「拦截未生效」，避免用户以为已经拦住了。
const maskWarn = computed(() => String(summary.value?.maskWarning || ''))
const maskEnforceWanted = computed(() => !!activeMaskCfg.value.enforce && maskMode.value !== 'off')
const maskEnforced = computed(() => maskEnforceWanted.value && !maskWarn.value)
const maskCount = computed(() => (maskMode.value === 'off' ? 0 : maskRuleCount(activeMask.value)))
// 国家下拉选项：全部国家（与 GeoIP/质心表同一集合）+ 当前统计里出现过的国家，去重后按本地化名称排序。
// 以前只列内置十几个国家，其它国家的请求明明在统计里，下拉却选不到——只能靠画区域。
const countryOptions = computed(() => {
  const set = new Set<string>(Object.keys(COUNTRY_ZH).filter((c) => c !== 'unknown'))
  for (const c of summary.value.countries || []) if (c.country && c.country !== 'unknown') set.add(c.country)
  for (const c of activeMask.value.countries || []) set.add(c)
  const locale = intlLocale()
  return [...set]
    .map((code) => ({ value: code, label: `${countryName(code)} (${code})` }))
    .sort((a, b) => a.label.localeCompare(b.label, locale))
})
const filterCountry = (input: string, option: any) => {
  const q = (input || '').toLowerCase()
  return String(option?.label || '').toLowerCase().includes(q) || String(option?.value || '').toLowerCase().includes(q)
}
// 把某个模式的规则灌进表单
const fillForm = (rule: any) => {
  maskCountries.value = [...(rule?.countries || [])]
  maskRects.value = (rule?.rects || []).map((r: any) => ({ west: r.west, south: r.south, east: r.east, north: r.north }))
  maskPolys.value = (rule?.polygons || []).map((p: any[]) => ({ points: p.map((pt) => ({ lon: pt.lon, lat: pt.lat })) }))
}
// 弹窗打开时用当前模式规则回填表单（关闭时不重置框选状态：框选期间弹窗必须收起才能拖拽）。
// keepFormOnOpen：框选/绘制完成后自动重开弹窗，此时必须保留表单里刚画的图形，不能被回填覆盖。
let keepFormOnOpen = false
watch(maskPopOpen, (v) => {
  if (!v) return
  geoPopOpen.value = false
  countryPick.value = false // 重新打开弹层即结束地图点选（避免遮罩状态残留）
  if (keepFormOnOpen) { keepFormOnOpen = false; return }
  maskModeDraft.value = maskMode.value
  maskEnforceDraft.value = !!activeMaskCfg.value.enforce
  fillForm(activeMask.value)
})
// 切换模式草稿：立即用该模式已存的规则回填表单（两套规则独立，切换不丢）；off 不使用任何规则
watch(maskModeDraft, (m) => {
  if (m === 'off') { fillForm({}); return }
  const rule = m === 'allow' ? activeMaskCfg.value.allow : activeMaskCfg.value.block
  fillForm(rule || {})
})
const saveMask = async () => {
  maskSaving.value = true
  try {
    const off = maskModeDraft.value === 'off'
    const empty = emptyMaskRule()
    const rects = maskRects.value
      .filter((r) => r.west != null && r.south != null && r.east != null && r.north != null)
      .map((r) => ({ west: r.west!, south: r.south!, east: r.east!, north: r.north! }))
    const polygons = maskPolys.value.map((p) => p.points).filter((p) => p.length >= 3)
    // 真实拦截只有国家级精度：把画出的图形与 world.json 国界求交，得到要拦截的国家集合，
    // 一起提交给后端（否则后端只能按「国家质心落在图形内」近似，画了区域却漏拦/误拦）。
    let enforceCountries: string[] = []
    if (!off && maskEnforceDraft.value) {
      const geo = preloadGeo ? await preloadGeo.catch(() => null) : null
      enforceCountries = countriesInMask(geo, { countries: maskCountries.value, rects, polygons })
      if (!enforceCountries.length) {
        // 图形没有与任何国家相交（或底图数据没加载到）：提前拦下，避免「保存成功但实际不拦截」。
        message.warning(t('map.mask.noCountry'))
        maskEnforceDraft.value = false
      }
    }
    const rule = { countries: maskCountries.value, rects, polygons, enforceCountries }
    // 只更新当前模式的规则，另一模式的规则原样保留；off 只改模式，两套规则全部保留
    const cfg = off
      ? { mode: 'off', enforce: false, block: activeMaskCfg.value.block || empty, allow: activeMaskCfg.value.allow || empty }
      : {
          mode: maskModeDraft.value,
          enforce: !!maskEnforceDraft.value,
          block: maskModeDraft.value === 'block' ? rule : (activeMaskCfg.value.block || empty),
          allow: maskModeDraft.value === 'allow' ? rule : (activeMaskCfg.value.allow || empty),
        }
    await post('/api/logmap/mask', cfg)
    message.success(t(off ? 'map.mask.savedOff' : maskModeDraft.value === 'allow' ? 'map.mask.savedAllow' : 'map.mask.savedBlock'))
    await load()
    return true
  } catch { /* 拦截器提示 */ return false } finally {
    maskSaving.value = false
  }
}

// ---- 绘制会话（仿截图工具）：一个工具条内切换矩形/多点成形，右侧取消+保存 ----
// drawOpen 打开绘制模式；drawTool 决定当前用哪种图形（默认矩形）
const drawOpen = ref(false)
const drawTool = ref<'rect' | 'poly'>('rect')
// 兼容既有逻辑：按工具推导当前是否处于某类绘制
const boxSelecting = computed(() => drawOpen.value && drawTool.value === 'rect')
const polyDrawing = computed(() => drawOpen.value && drawTool.value === 'poly')
// 本次绘制会话里新增的矩形/多边形数量（「保存」按钮据此启用；取消则丢弃这些新增项）
const drawAddedRects = ref(0)
const drawAddedPolys = ref(0)
const drawDirty = computed(() => drawAddedRects.value + drawAddedPolys.value > 0)
// 框选拖拽中的实时经纬度范围
const boxLive = ref<{ west: string; east: string; south: string; north: string } | null>(null)
// 绘制配色跟随模式：屏蔽红、开放绿
const drawColor = computed(() => (maskModeDraft.value === 'allow' ? '#22c55e' : '#ef4444'))
// 绘制期间的「导航模式」：按住 Ctrl/Cmd 时遮罩让出鼠标事件，滚轮缩放 + 拖拽平移交给地图自己处理，
// 否则遮罩独占 mousedown 后地图永远动不了，区域稍大就没法精细框选。
const drawNavMode = ref(false)
const syncNavMode = (ev: KeyboardEvent | MouseEvent) => {
  drawNavMode.value = !!ev.ctrlKey || !!ev.metaKey
}
// 地图点选国家：开启后在地图上单击某个国家即把它加入当前模式的规则列表。
const countryPick = ref(false)
const toggleCountryPick = () => {
  countryPick.value = !countryPick.value
  if (countryPick.value) {
    closeMaskPopoverSoon() // 收起弹层，露出地图（延后一帧，避免被 antd 内部的 open=true 覆盖）
    renderMap(true) // 进入草稿态：按表单规则渲染，点选结果立即着色
    message.info(t('map.mask.pickInfo'))
  } else {
    renderMap(true)
  }
}
// 记录会话开始时的表单快照：取消时还原到快照，丢弃本次新增
let sessionRects: MaskRectForm[] = []
let sessionPolys: MaskPoly[] = []
const resetDrawSession = () => {
  sessionRects = maskRects.value.map((r) => ({ ...r }))
  sessionPolys = maskPolys.value.map((p) => ({ points: p.points.map((pt) => ({ ...pt })) }))
  drawAddedRects.value = 0
  drawAddedPolys.value = 0
  boxLive.value = null
}
// 打开绘制工具：收起弹窗露出地图，默认矩形工具
const openDrawTool = () => {
  closeMaskPopoverSoon()
  resetDrawSession()
  polyPoints.value = []
  polyScreenPts.value = []
  polyHover.value = null
  drawTool.value = 'rect'
  drawOpen.value = true
  renderMap(true) // 进入草稿态：用表单里的现有规则渲染（与保存后的服务端配置一致）
}
// 切换工具时丢弃未闭合的多边形，避免残留
watch(drawTool, (t) => {
  if (t !== 'poly') { polyPoints.value = []; polyScreenPts.value = []; polyHover.value = null }
  cleanupBox()
})
// 取消绘制：丢弃本次新增的矩形/多边形，还原到会话开始前的表单，回到弹窗
const cancelDraw = () => {
  drawOpen.value = false
  stopPolyDraw()
  maskRects.value = sessionRects.map((r) => ({ ...r }))
  maskPolys.value = sessionPolys.map((p) => ({ points: p.points.map((pt) => ({ ...pt })) }))
  drawAddedRects.value = 0
  drawAddedPolys.value = 0
  boxLive.value = null
  keepFormOnOpen = true
  maskPopOpen.value = true
  renderMap(true) // 丢弃草稿后按还原后的规则重绘
}
// 保存并退出绘制：先闭合未完成的多边形，再保存当前模式规则，回到弹窗
const saveAndExitDraw = async () => {
  if (drawTool.value === 'poly' && polyPoints.value.length >= 3) closePolygon()
  const ok = await saveMask()
  if (!ok) return
  drawOpen.value = false
  stopPolyDraw()
  drawAddedRects.value = 0
  drawAddedPolys.value = 0
  boxLive.value = null
  keepFormOnOpen = true
  maskPopOpen.value = true
}
// 清空「当前草稿模式」的规则（另一模式保留）
const clearMask = async () => {
  try {
    const empty = emptyMaskRule()
    const cfg = {
      mode: maskModeDraft.value,
      enforce: !!activeMaskCfg.value.enforce,
      block: maskModeDraft.value === 'block' ? empty : (activeMaskCfg.value.block || empty),
      allow: maskModeDraft.value === 'allow' ? empty : (activeMaskCfg.value.allow || empty),
    }
    await post('/api/logmap/mask', cfg)
    message.success(t('map.mask.cleared'))
    maskCountries.value = []
    maskRects.value = []
    maskPolys.value = []
    await load()
  } catch { /* 拦截器提示 */ }
}
// 地图绘制：矩形工具拖拽框选（boxSelecting 由 drawOpen+drawTool 派生）
let boxStartPx: [number, number] | null = null
let boxRectEl: HTMLDivElement | null = null
// 鼠标事件坐标 → ECharts 容器内像素坐标（offsetX 相对事件目标，canvas 内层会偏，必须用 rect 换算）
const localPx = (ev: MouseEvent): [number, number] | null => {
  const host = mapBox.value
  if (!host) return null
  const r = host.getBoundingClientRect()
  return [ev.clientX - r.left, ev.clientY - r.top]
}
// 像素坐标 → 经纬度
const pxToGeo = (px: number, py: number): [number, number] | null => {
  if (!chart) return null
  const g = chart.convertFromPixel({ geoIndex: 0 }, [px, py]) as [number, number]
  return g && Number.isFinite(g[0]) && Number.isFinite(g[1]) ? g : null
}
const onBoxDown = (ev: MouseEvent) => {
  if (!boxSelecting.value || !chart || !mapBox.value) return
  const p = localPx(ev)
  if (!p) return
  ev.preventDefault() // 防止拖拽选中页面文字/触发画布默认行为
  boxStartPx = p
  boxRectEl = document.createElement('div')
  boxRectEl.className = 'box-select-rect'
  // 动态创建的元素不带 scoped 的 data-v 属性，<style scoped> 不会命中，必须内联样式
  const c = drawColor.value
  Object.assign(boxRectEl.style, {
    position: 'absolute', zIndex: '8', pointerEvents: 'none',
    left: p[0] + 'px', top: p[1] + 'px',
    border: `1px dashed ${c}`, background: `${c}1f`,
  })
  // 选择框挂在 map-box 的定位父容器（.map-wrap）里，覆盖在画布之上
  const host = mapBox.value.parentElement || mapBox.value
  host.appendChild(boxRectEl)
}
const onBoxMove = (ev: MouseEvent) => {
  if (!boxStartPx || !boxRectEl) return
  const p = localPx(ev)
  if (!p) return
  const [sx, sy] = boxStartPx
  boxRectEl.style.left = Math.min(p[0], sx) + 'px'
  boxRectEl.style.top = Math.min(p[1], sy) + 'px'
  boxRectEl.style.width = Math.abs(p[0] - sx) + 'px'
  boxRectEl.style.height = Math.abs(p[1] - sy) + 'px'
  // 实时显示经纬度范围（截图工具式反馈）
  const a = pxToGeo(sx, sy), b = pxToGeo(p[0], p[1])
  if (a && b) {
    boxLive.value = {
      west: Math.min(a[0], b[0]).toFixed(2), east: Math.max(a[0], b[0]).toFixed(2),
      south: Math.min(a[1], b[1]).toFixed(2), north: Math.max(a[1], b[1]).toFixed(2),
    }
  }
}
const onBoxUp = (ev: MouseEvent) => {
  const start = boxStartPx
  cleanupBox()
  if (!start) return
  const p = localPx(ev)
  if (!p) return
  const a = pxToGeo(start[0], start[1])
  const b = pxToGeo(p[0], p[1])
  if (!a || !b) return
  const west = Math.min(a[0], b[0]), east = Math.max(a[0], b[0])
  const south = Math.min(a[1], b[1]), north = Math.max(a[1], b[1])
  if (east - west < 0.5 || north - south < 0.5) return // 误触/太小忽略
  maskRects.value.push({ west: +west.toFixed(2), south: +south.toFixed(2), east: +east.toFixed(2), north: +north.toFixed(2) })
  drawAddedRects.value++
  boxLive.value = null
  renderMap(true) // 立刻把刚框的矩形画到地图上（草稿态渲染），不用等保存
  // 不退出框选：可继续框选多个矩形，点「保存」一次生效（截图工具式连续框选）
}
const cleanupBox = () => {
  boxStartPx = null
  boxLive.value = null
  if (boxRectEl) { boxRectEl.remove(); boxRectEl = null }
}
// 框选期间：mousemove/mouseup 挂 window，保证鼠标移出地图容器也能正常完成框选；Esc 取消。
// 不需要改 geo.roam——遮罩层已独占鼠标事件，zrender 收不到拖动，地图自然不会平移
// （改 roam 还会被 renderMap 的 geo 配置覆盖，不可靠）。
const onBoxEsc = (ev: KeyboardEvent) => { if (ev.key === 'Escape') cancelDraw() }
watch(boxSelecting, (v) => {
  if (v) {
    window.addEventListener('mousemove', onBoxMove)
    window.addEventListener('mouseup', onBoxUp)
    window.addEventListener('keydown', onBoxEsc)
  } else {
    window.removeEventListener('mousemove', onBoxMove)
    window.removeEventListener('mouseup', onBoxUp)
    window.removeEventListener('keydown', onBoxEsc)
    cleanupBox()
  }
})
// 绘制期间按住 Ctrl/Cmd = 导航模式：遮罩设 pointer-events:none 让事件穿透到画布，
// 滚轮缩放、按住拖动平移都交给 ECharts 的 geo roam 自己处理（否则遮罩独占事件，地图动不了）。
// 用 keydown/keyup 同步而非只在 mousedown 判断：按住 Ctrl 的瞬间就要让出事件，
// 否则滚轮事件先被遮罩吃掉，缩放没反应。
watch(drawOpen, (v) => {
  if (v) {
    window.addEventListener('keydown', syncNavMode)
    window.addEventListener('keyup', syncNavMode)
  } else {
    window.removeEventListener('keydown', syncNavMode)
    window.removeEventListener('keyup', syncNavMode)
    drawNavMode.value = false
  }
})
// 点选国家期间：Esc 退出；鼠标按下时清掉 Ctrl 状态，避免遮罩仍处于导航模式
const onPickKey = (ev: KeyboardEvent) => { if (ev.key === 'Escape') exitCountryPick() }
const exitCountryPick = () => {
  if (!countryPick.value) return
  countryPick.value = false
  keepFormOnOpen = true
  maskPopOpen.value = true // 回到弹层，可直接点保存
}
watch(countryPick, (v) => {
  if (v) window.addEventListener('keydown', onPickKey)
  else window.removeEventListener('keydown', onPickKey)
})

// ---- 多边形绘制（多点成形）：逐点单击加点，双击/回车闭合 ----
const polyPoints = ref<{ lon: number; lat: number }[]>([])
const polyHover = ref<{ x: number; y: number } | null>(null)
// 已加顶点在屏幕上的像素坐标（每帧由 polyPoints 换算，供 SVG 预览与实时连线）
const polyScreenPts = ref<{ x: number; y: number }[]>([])
const polySvgPoints = computed(() => polyScreenPts.value.map((p) => `${p.x},${p.y}`).join(' '))
const refreshPolyScreen = () => {
  if (!chart) { polyScreenPts.value = []; return }
  const out: { x: number; y: number }[] = []
  for (const pt of polyPoints.value) {
    const px = chart.convertToPixel({ geoIndex: 0 }, [pt.lon, pt.lat]) as [number, number]
    if (px && Number.isFinite(px[0])) out.push({ x: px[0], y: px[1] })
  }
  polyScreenPts.value = out
}
const stopPolyDraw = () => {
  polyPoints.value = []
  polyScreenPts.value = []
  polyHover.value = null
}
// 多点成形工具激活时挂 Enter 闭合快捷键；切换工具/退出绘制时清理并重绘
watch(polyDrawing, (v) => {
  if (v) {
    window.addEventListener('keydown', onPolyKey)
  } else {
    window.removeEventListener('keydown', onPolyKey)
    polyPoints.value = []
    polyScreenPts.value = []
    polyHover.value = null
    renderMap(true)
  }
})
const onPolyKey = (ev: KeyboardEvent) => {
  if (ev.key === 'Escape') cancelDraw()
  else if (ev.key === 'Enter') closePolygon()
}
const onPolyClick = (ev: MouseEvent) => {
  if (!polyDrawing.value) return
  const p = localPx(ev)
  if (!p) return
  const g = pxToGeo(p[0], p[1])
  if (!g) return
  polyPoints.value.push({ lon: +g[0].toFixed(2), lat: +g[1].toFixed(2) })
  refreshPolyScreen()
}
const onPolyHover = (ev: MouseEvent) => {
  if (!polyDrawing.value) return
  const p = localPx(ev)
  if (!p) return
  polyHover.value = { x: p[0], y: p[1] }
}
const onPolyDblClick = (ev: MouseEvent) => {
  if (!polyDrawing.value) return
  ev.preventDefault()
  // 双击时浏览器已先派发两次 click：末点会被重复加入，这里去掉与倒数第二个重合的点
  closePolygon()
}
// 闭合多边形：顶点 ≥3 才收下，追加到表单；不退出绘制，可继续画下一个（点「保存」一次生效）
const closePolygon = () => {
  const pts = polyPoints.value
  // 去掉双击产生的重复末点
  if (pts.length >= 2) {
    const a = pts[pts.length - 1], b = pts[pts.length - 2]
    if (Math.abs(a.lon - b.lon) < 0.01 && Math.abs(a.lat - b.lat) < 0.01) pts.pop()
  }
  if (pts.length < 3) {
    message.warning(t('map.draw.minPoints'))
    return
  }
  maskPolys.value.push({ points: pts.slice() })
  drawAddedPolys.value++
  polyPoints.value = []
  polyScreenPts.value = []
  polyHover.value = null
  renderMap(true) // 闭合后立即画出该多边形（草稿态渲染）
}

// 服务器位置：后端探测的出口 IP 坐标优先（[lon,lat]），回退本地缓存；从未探测到则不渲染红点
// （兜底画一个假位置会被误读成访客/首都标记，探测失败时宁可不显示）
const cachedServerLoc: [number, number] | null = JSON.parse(localStorage.getItem('zjp_server_loc') || 'null')
const serverPoint = ref<[number, number]>(cachedServerLoc || [116.4, 39.9])
const serverLocKnown = ref<boolean>(!!cachedServerLoc)
// 位置来源与城市名（后端 serverLocSource：manual=手动指定 online=在线反查 geoip=GeoIP 反查）。
// geoip 且无城市 = 仅国家级精度（落点是国家质心），标注里说明，避免误读为机房真实位置
const serverLocSource = ref<string>('')
const serverLocCity = ref<string>('')
const serverLabel = computed(() => {
  if (serverLocCity.value) return t('map.server.labelCity', { city: serverLocCity.value })
  if (serverLocSource.value === 'manual') return t('map.server.manual')
  if (serverLocSource.value === 'geoip') return t('map.server.geoip')
  return t('map.server.label')
})

/**
 * 悬停明细的数据链路（全部只在前端内存，不写数据库）：
 * SSE entry → captureRing（去重环形缓冲，含 UA/Referer 明细）→ 悬停某条流向时按 routeKey
 * 截取该来源的历史请求 + 悬停后新请求，按「站点 → 路径 → 请求」组装成树；点叶子看详情。
 * routeKey 用来源坐标 2 位小数的 bucket（与后端城市聚合一致），同一城市的多条流星归为一条流向。
 */
type LiveEntry = {
  id: number
  ip: string
  country: string
  city: string
  lat: number
  lon: number
  site: string
  status: number
  bytes: number
  method: string
  path: string
  time: string
  ua: string
  referer: string
  ts: number
  key: string
  point: [number, number] | null
  dedupe: string
  masked: boolean
}

type LiveFlow = {
  id: number
  key: string
  label: string
  coords: [number, number][]
  ts: number
  masked: boolean
}

type InspectNode = {
  key: string
  title: string
  selectable?: boolean
  isLeaf?: boolean
  reqId?: number
  children?: InspectNode[]
}

const CAPTURE_MAX = 2000
const INSPECT_SEED_CAP = 300 // 悬停瞬间回溯的请求条数上限（新→旧取最近）
const INSPECT_MAX = 500 // 悬停期间面板最多保留的请求条数（防长时间悬停无上限增长）
const captureCap = CAPTURE_MAX

let nextEntryId = 1
const pointOf = (e: any): [number, number] | null => (e.lat || e.lon) ? [e.lon, e.lat] : (centroids[e.country] || null)
const routeKeyOf = (e: any, pt: [number, number] | null) =>
  pt ? `${e.country || 'unknown'}|${e.city || ''}|${pt[0].toFixed(2)},${pt[1].toFixed(2)}` : ''
const labelOf = (e: any) => e.city ? `${e.city}, ${countryName(e.country)}` : countryName(e.country)
const clockOf = (v: string) => {
  const d = new Date(v)
  return Number.isNaN(d.getTime()) ? '-' : d.toLocaleTimeString(intlLocale(), { hour12: false, ...timezoneOption() })
}
// live=true：实时 SSE 条目，ts 用接收时刻驱动流星寿命；false：摘要回填，ts 用日志时间。
const normalizeEntry = (raw: any, live: boolean): LiveEntry => {
  const pt = pointOf(raw)
  const parsed = raw.time ? new Date(raw.time).getTime() : NaN
  return {
    id: nextEntryId++,
    ip: raw.ip || '',
    country: raw.country || 'unknown',
    city: raw.city || '',
    lat: raw.lat || 0,
    lon: raw.lon || 0,
    site: raw.site || 'default',
    status: raw.status || 0,
    bytes: raw.bytes || 0,
    method: raw.method || '',
    path: raw.path || '',
    time: raw.time || new Date().toISOString(),
    ua: raw.ua || '',
    referer: raw.referer || '',
    ts: live || !Number.isFinite(parsed) ? Date.now() : parsed,
    key: routeKeyOf(raw, pt),
    point: pt,
    dedupe: `${raw.ip}|${raw.time}|${raw.status}|${raw.method}|${raw.path}|${raw.bytes}`,
    masked: !!raw.masked,
  }
}

// 捕获环形缓冲：页面打开期间收到的全部请求（含摘要回填），按 ip+时间+路径去重。
const captureRing: (LiveEntry | null)[] = new Array(CAPTURE_MAX).fill(null)
const captureKeys = new Set<string>()
let captureHead = 0
let captureCount = 0
const pushCapture = (e: LiveEntry) => {
  if (!e.key || captureKeys.has(e.dedupe)) return
  const old = captureRing[captureHead]
  if (old) captureKeys.delete(old.dedupe)
  captureRing[captureHead] = e
  captureHead = (captureHead + 1) % CAPTURE_MAX
  if (captureCount < CAPTURE_MAX) captureCount++
}
// 新→旧
const captureSnapshot = (): LiveEntry[] => {
  const out: LiveEntry[] = []
  for (let i = 0; i < captureCount; i++) {
    out.push(captureRing[(captureHead - 1 - i + CAPTURE_MAX) % CAPTURE_MAX]!)
  }
  return out
}
// 摘要回填：页面刚打开/SSE 断线期间的历史请求也能被悬停面板看到（按去重键合并）
const seedCapture = (list: any[] | undefined) => {
  if (!list?.length) return
  for (let i = list.length - 1; i >= 0; i--) {
    const e = normalizeEntry(list[i], false)
    if (e.key) pushCapture(e)
  }
}

const liveFlows = ref<LiveFlow[]>([])
const inspectRoute = ref<{ key: string; label: string; coords: [number, number][] } | null>(null)
const inspectEntries = ref<LiveEntry[]>([])
const frozenFlows = ref<LiveFlow[]>([])
const inspectFocusId = ref(0)
const inspectLiveTotal = ref(0)
const inspectExpanded = ref<(string | number)[]>([])
const detailOpen = ref(false)
const detailEntry = ref<LiveEntry | null>(null)
let inspectPending: LiveEntry[] = []
const expandedSeen = new Set<string>()

const flowFromEntry = (e: LiveEntry, ts = Date.now()): LiveFlow | null =>
  e.point ? { id: e.id, key: e.key, label: labelOf(e), coords: [e.point, serverPoint.value], ts, masked: e.masked } : null

const inspectTree = computed<InspectNode[]>(() => {
  const sites = new Map<string, { count: number; paths: Map<string, { method: string; path: string; count: number; reqs: LiveEntry[] }> }>()
  for (const e of inspectEntries.value) {
    let s = sites.get(e.site)
    if (!s) { s = { count: 0, paths: new Map() }; sites.set(e.site, s) }
    s.count++
    const clean = (e.path || '-').split('?')[0] || '/'
    const pk = `${e.method} ${clean}`
    let p = s.paths.get(pk)
    if (!p) { p = { method: e.method || '-', path: clean, count: 0, reqs: [] }; s.paths.set(pk, p) }
    p.count++
    p.reqs.push(e)
  }
  const focus = inspectEntries.value.find((e) => e.id === inspectFocusId.value)
  const focusSite = focus?.site || ''
  const focusPathKey = focus
    ? `path:${focus.site}:${focus.method || '-'}:${(focus.path || '-').split('?')[0] || '/'}`
    : ''
  return [...sites.entries()]
    // 悬停请求所属站点置顶：先让用户看到“这条线对应的请求”，其余站点按量排序
    .sort((a, b) => {
      if (focusSite) {
        if (a[0] === focusSite && b[0] !== focusSite) return -1
        if (b[0] === focusSite && a[0] !== focusSite) return 1
      }
      return b[1].count - a[1].count
    })
    .map(([site, s]) => ({
      key: 'site:' + site,
      title: t('map.stats.treeSite', { site, count: fmtNumber(s.count) }),
      selectable: false,
      children: [...s.paths.values()]
        // 悬停请求所在路径置顶，保证首屏直接看到悬停那一刻的请求
        .sort((a, b) => {
          if (focusPathKey) {
            const ak = `path:${site}:${a.method}:${a.path}`
            const bk = `path:${site}:${b.method}:${b.path}`
            if (ak === focusPathKey && bk !== focusPathKey) return -1
            if (bk === focusPathKey && ak !== focusPathKey) return 1
          }
          return b.count - a.count
        })
        .map((p) => ({
          key: `path:${site}:${p.method}:${p.path}`,
          title: t('map.inspect.pathLine', { method: p.method, path: p.path, count: fmtNumber(p.count) }),
          selectable: false,
          children: (() => {
            const pathReqs = [...p.reqs].reverse()
            const shown = pathReqs.slice(0, 50)
            // 悬停那一条如果被单路径 50 条上限挤出，补回末尾，保证首屏能看到「悬停请求」
            const focusReq = pathReqs.find((e) => e.id === inspectFocusId.value)
            if (focusReq && !shown.some((e) => e.id === focusReq.id)) {
              if (shown.length >= 50) shown[shown.length - 1] = focusReq
              else shown.push(focusReq)
            }
            return shown.map((e) => ({
              key: 'req:' + e.id,
              title: t(e.id === inspectFocusId.value ? 'map.inspect.reqLineFocus' : 'map.inspect.reqLine', {
                time: clockOf(e.time), status: e.status, ip: e.ip,
              }),
              isLeaf: true,
              selectable: true,
              reqId: e.id,
            }))
          })(),
        })),
    }))
})
const inspectSiteCount = computed(() => inspectTree.value.length)
const inspectPathCount = computed(() => inspectTree.value.reduce((n, s) => n + (s.children?.length || 0), 0))

// 默认只展开站点和「悬停请求所在路径」，其余路径折叠；用户手动折叠后不反复弹开。
// 这样首屏就能看到悬停那一刻的请求，同时保留站点/路径的总次数作为分类索引。
watch(inspectTree, (nodes) => {
  const focus = inspectEntries.value.find((e) => e.id === inspectFocusId.value)
  const focusPathKey = focus
    ? `path:${focus.site}:${focus.method || '-'}:${(focus.path || '-').split('?')[0] || '/'}`
    : ''
  const added: string[] = []
  let focusFound = false
  const walk = (list: InspectNode[], depth: number) => {
    for (const n of list) {
      if (!n.children?.length) continue
      if (n.key === focusPathKey) focusFound = true
      if (!expandedSeen.has(n.key)) {
        expandedSeen.add(n.key)
        // 站点层全展开；路径层只弹悬停请求所在的那一条
        if (depth === 0 || (depth === 1 && n.key === focusPathKey)) added.push(n.key)
      }
      walk(n.children, depth + 1)
    }
  }
  walk(nodes, 0)
  // 悬停请求被单路径 50 条上限截掉时，至少展开第一条路径，避免首屏空树
  if (!focusFound) {
    const fallback = nodes[0]?.children?.[0]?.key
    if (fallback && !inspectExpanded.value.includes(fallback)) added.push(fallback)
  }
  if (added.length) inspectExpanded.value = [...new Set([...inspectExpanded.value, ...added])]
})

const onInspectSelect = (_keys: any, info: any) => {
  const id = info?.node?.reqId
  if (!id) return
  const e = inspectEntries.value.find((x) => x.id === id)
  if (e) { detailEntry.value = e; detailOpen.value = true }
}

// 实时速率：记录每条请求的到达时间，近 5s 滑窗计数 ÷ 5（req/s）。
// 统计走全部请求（含无地理信息的），不用流星列表——它有 120 条封顶且寿命 4.3s，拿它算速率会低估。
const entryTimes = ref<number[]>([])
const rate = ref(0) // 近 5s 请求速率（req/s）
// 实时流向：一次请求 = 一条「来源黄点 → 服务器」的流星（飞一次后消散）。
// SSE 逐条推送，每个请求即刻生成一条流星；请求频率由流星出现的密集程度表达，
// 不做合并计数，也不按次数缩放线宽/光点大小。总量上限防高 QPS 爆量。
const LIVE_FLOW_CAP = 72

const handleEntry = (e: any) => {
  const entry = normalizeEntry(e, true)
  pushCapture(entry) // SSE 到达即进本地缓冲（悬停明细的数据源）
  entryTimes.value.push(Date.now())
  if (inspectRoute.value) {
    // 悬停期间画面冻结：不新增流星，保证悬停目标稳定；该流向的新请求实时追加进树
    if (entry.key && entry.key === inspectRoute.value.key) {
      inspectPending.push(entry)
      inspectLiveTotal.value++
    }
  } else {
    const f = flowFromEntry(entry)
    if (f) {
      liveFlows.value.push(f)
      // 超出上限时丢弃最早的流星（高 QPS 下视觉密度封顶，避免渲染爆炸）
      if (liveFlows.value.length > LIVE_FLOW_CAP) {
        liveFlows.value = liveFlows.value.slice(-LIVE_FLOW_CAP)
      }
    }
  }
  // 实时 entry 已直接写入 captureRing（悬停明细数据源）；summary.recent 仅在 load/SSE summary 时由后端填充，
  // 这里不再每条请求都重建响应式数组，避免高 QPS 下的额外 Vue 开销。
  if (!inspectRoute.value) scheduleRender()
}

// 高 QPS 下逐条 setOption 会卡顿：实时增量按最小间隔批量渲染（而非每帧一次）。
// ECharts lines 的流星粒子动画由其内部 rAF 驱动，两次 setOption 之间会连续播放；
// 若每帧都 setOption，effect 会被反复重建/重置，表现为流星抖动、掉帧。节流到 ~160ms
// 既把数据更新合并成批，又给特效动画留出连续播放窗口。强制渲染（load/冻结/恢复/主题）走 renderMap 不受此限。
const RENDER_MIN_INTERVAL = 160
let renderQueued = false
let renderTimer: any = null
let lastRenderAt = 0
const scheduleRender = () => {
  if (renderQueued) return
  renderQueued = true
  const wait = Math.max(0, RENDER_MIN_INTERVAL - (Date.now() - lastRenderAt))
  renderTimer = setTimeout(() => {
    renderQueued = false
    renderTimer = null
    lastRenderAt = Date.now()
    if (active) renderMap()
  }, wait)
}

// 飞线寿命清扫：超过一个动画周期的线移除（一个请求只飞一次），顺带更新请求速率；
// 悬停冻结期间不清理流星、不重绘地图，只把新请求批量灌进明细树（500ms 一帧，防高 QPS 重渲染）。
const FLOW_LIFETIME = 4300
const startSweep = () => {
  sweepTimer = setInterval(() => {
    const now = Date.now()
    if (inspectRoute.value) {
      if (inspectPending.length) {
        const merged = inspectEntries.value.concat(inspectPending)
        inspectPending = []
        if (merged.length > INSPECT_MAX) merged.splice(0, merged.length - INSPECT_MAX)
        inspectEntries.value = merged
      }
    } else {
      const len = liveFlows.value.length
      if (len) {
        const cut = now - FLOW_LIFETIME
        const keep = liveFlows.value.filter(f => f.ts > cut)
        if (keep.length !== len) { liveFlows.value = keep; scheduleRender() }
      }
    }
    // 速率统计基于 entryTimes（全部请求），流星列表有封顶且寿命只有 4.3s，不能拿来算速率
    if (entryTimes.value.length) entryTimes.value = entryTimes.value.filter(t => t > now - 5000)
    rate.value = Math.round((entryTimes.value.length / 5) * 10) / 10
  }, 500)
}


// 预加载：echarts（1.1MB chunk）与世界地图数据（1MB）在模块加载时即并行拉起，
// 不等组件挂载——串行懒加载是「地图迟迟不出来」的另一根因。结果缓存复用。
let preloadEcharts: Promise<any> | null = null
let preloadGeo: Promise<any> | null = null
const preload = () => {
  if (!preloadEcharts) preloadEcharts = import('echarts')
  if (!preloadGeo) {
    preloadGeo = fetch('/map/world.json').then(r => r.json())
      .then((geo) => { return geo })
      .catch(() => { preloadGeo = null; return null }) // 失败允许重试
  }
}
preload()

// 当前视角是否已偏离默认全球视角：zoom 不等于 1 或设置了 center。默认 center 为 null。
const isGeoRoamed = () => {
  const g = (chart?.getOption() as any)?.geo?.[0]
  const z = Number(g?.zoom)
  return (Number.isFinite(z) && Math.abs(z - 1) > 0.001) || (Array.isArray(g?.center) && g.center.length === 2)
}

const ensureChart = async () => {
  if (chart) {
    // 图表已存在但底图数据缺失（world.json 此前拉取失败）：重拉并补注册
    if (!geoReady) {
      if (!preloadGeo) preload()
      const geo = preloadGeo ? await preloadGeo : null
      if (geo) {
        const echarts = await preloadEcharts
        echarts.registerMap('world', geo as any)
        geoReady = true
        geoFailed.value = false
      } else {
        geoFailed.value = true
      }
    }
    return
  }
  if (initPromise) return initPromise
  initPromise = (async () => {
    const [echarts, geo] = await Promise.all([preloadEcharts, preloadGeo])
    if (!mapBox.value || !active) return // 初始化期间页面已被切走
    // 容器宽度为 0 时 echarts.init 会创建退化坐标系（getWidth()=0），之后 setOption/resize
    // 在 zrender 内部 copy 拿 null 矩阵抛错，画布永远出不来。等布局给出真实宽度再初始化，
    // 由 ResizeObserver / 定时 load 再次触发 renderMap。
    if (mapBox.value.clientWidth <= 0) return
    if (geo) { echarts.registerMap('world', geo as any); geoReady = true }
    geoFailed.value = !geo
    // 限制 devicePixelRatio≤2：4K/Retina 屏默认 DPR=3 会让 canvas 像素量翻 9 倍，
    // 流星粒子动画填充率压力大；2 倍在地图线条/圆点上清晰度与性能更平衡。
    chart = echarts.init(mapBox.value, null, { renderer: 'canvas', devicePixelRatio: Math.min(window.devicePixelRatio || 1, 2) })
    // 悬停流星线 → 暂停流向并展开该来源的请求树（点击空处/继续按钮恢复）
    chart.on('mouseover', onChartOver)
    // 地图点选国家：geo 的点击事件带 name（world.json 里的地区名），换回 ISO 码加入规则
    chart.on('click', onGeoClick)
    // 绘制期间的 Ctrl+滚轮/拖动会改变 geo 视窗：把多边形预览的像素坐标重算一遍，
    // 否则顶点还停在缩放前的屏幕位置上（画着画着就和地图形变对不上）。
    chart.on('georoam', () => {
      if (polyDrawing.value) refreshPolyScreen()
      if (boxLive.value) boxLive.value = null // 缩放中旧的经纬度读数已失效
    })
  })().finally(() => { initPromise = null })
  return initPromise
}

const renderMap = async (force = false, reset = false) => {
  if (!mapBox.value || !active) return
  if (inspectRoute.value && !force) return // 冻结期间其余刷新（摘要/定时 load/主题）一律不重绘，悬停目标不丢
  await ensureChart()
  if (!chart || !active) return
  if (!geoReady) return // 底图数据不可用：暂不渲染（模板已提示，后续渲染时自动重试）
  const countries = (summary.value.countries || []).filter((c: any) => c.country !== 'unknown')
  const maxCount = Math.max(1, ...countries.map((c: any) => c.count))
  const shades = ['#dbe9ff', '#9dbdff', '#5c8dff', '#2f5fe0', '#1c3fd6']
  const colorFor = (n: number) => shades[Math.min(shades.length - 1, Math.floor((n / maxCount) * shades.length))]
  // 实时流向：统一线宽/亮度，频率感来自「流星出现的密集程度」本身（一次请求一条流星）。
  // 悬停冻结时切到静态快照：目标流速高亮、其余压暗，effect 关掉 = 画面真正停住。
  // 屏蔽区域（命中 mask 规则）的请求单独成一条红色流线系列：表示「来自屏蔽区域」。
  const paused = !!inspectRoute.value
  const flowSrc = paused ? frozenFlows.value : liveFlows.value
  const flowKey = inspectRoute.value?.key
  const mkFlowLine = (f: LiveFlow) =>
    f.key === flowKey
      ? { name: f.label, coords: f.coords, lineStyle: { color: '#fbbf24', width: 2.6, opacity: 1, shadowBlur: 10, shadowColor: 'rgba(251,191,36,.5)' } }
      : { name: f.label, coords: f.coords }
  const normalFlows = flowSrc.filter((f: LiveFlow) => !f.masked)
  // 屏蔽模式：命中规则的请求以红色流线单独呈现，表示「来自屏蔽区域」。
  // 开放模式：只显示白名单内的流向，白名单外的请求不显示（与模式说明一致）。
  const maskedFlows = maskMode.value === 'block' ? flowSrc.filter((f: LiveFlow) => f.masked) : []
  const flows = normalFlows.map(mkFlowLine)
  const maskedFlowData = maskedFlows.map(mkFlowLine)
  // 来源点按「国家|城市|坐标桶」聚合：同一来源城市的一批请求只留一个点/一圈涟漪。
  // 之前一次请求一个 effectScatter 点，同城几十条请求的涟漪叠在一起就成了黄色光斑。
  // 屏蔽区域的来源点用红色，与正常黄色来源点区分。
  const mkSrcMap = (flows: LiveFlow[]) => {
    const map = new Map<string, { value: [number, number]; name: string; flowCount: number; focus: boolean }>()
    for (const f of flows) {
      let p = map.get(f.key)
      if (!p) {
        p = { value: f.coords[0], name: f.label, flowCount: 0, focus: false }
        map.set(f.key, p)
      }
      p.flowCount++
      if (f.key === flowKey) p.focus = true
    }
    return [...map.values()]
  }
  const srcNormal = mkSrcMap(normalFlows)
  const srcMasked = mkSrcMap(maskedFlows)
  const mkSrcPoint = (p: { value: [number, number]; name: string; flowCount: number; focus: boolean }, color: string, focusColor: string) => ({
    value: p.value,
    name: p.name,
    flowCount: p.flowCount,
    symbolSize: p.focus ? 8 : 6,
    itemStyle: { color: p.focus ? focusColor : color },
  })
  const srcPoints = srcNormal.map((p) => mkSrcPoint(p, '#ffd54d', '#fbbf24'))
  const srcMaskedPoints = srcMasked.map((p) => mkSrcPoint(p, '#ef4444', '#dc2626'))
  // 城市级聚合点（统计窗口内）：统一尺寸的标记点（数量信息放 tooltip，不用大小表达）
  const cities = (summary.value.cities || []).filter((c: any) => (c.lat || c.lon))
  const cityLabel = (c: any) => c.city ? `${c.city}, ${countryName(c.country)}` : countryName(c.country)
  const cityPoints = cities.map((c: any) => ({
    value: [c.lon, c.lat],
    name: cityLabel(c),
    cityLabel: cityLabel(c),
    count: c.count,
    bytes: c.bytes,
    symbolSize: 7,
    itemStyle: { color: '#5c8dff', opacity: 0.85, borderColor: 'rgba(255,255,255,.7)', borderWidth: 1 },
  }))
  const tooltip = {
    show: true,
    formatter: (p: any) => {
      if (p.data?.cityLabel !== undefined) {
        return `${p.data.cityLabel}<br/>${t('map.tooltip.city', { count: fmtNumber(p.data.count), bytes: fmtBytes(p.data.bytes) })}`
      }
      if (p.data?.flowCount != null) {
        return `${p.name}<br/>${t('map.tooltip.flow', { count: fmtNumber(p.data.flowCount) })}`
      }
      return p.name || ''
    },
  }
  // 当前生效规则与模式：block=命中即屏蔽（红），allow=命中即放行（绿，其余不显示）
  // 草稿优先：弹层/绘制/点选进行中时，用「正在编辑的表单」渲染（刚画的矩形、刚点的国家立刻可见），
  // 否则要等保存后刷新才能看到，用户会以为「画了没反应」。未编辑时用服务端生效配置。
  const editing = maskPopOpen.value || drawOpen.value || countryPick.value
  const curRule = editing
    ? { countries: maskCountries.value, rects: maskRects.value, polygons: maskPolys.value.map((p) => p.points) }
    : (activeMask.value || {})
  const allowMode = editing ? maskModeDraft.value === 'allow' : maskMode.value === 'allow'
  const markColor = allowMode ? '#22c55e' : '#ef4444'
  const markAreaDark = allowMode ? 'rgba(22,101,52,.5)' : 'rgba(153,35,35,.55)'
  const markAreaLight = allowMode ? 'rgba(34,197,94,.35)' : 'rgba(239,68,68,.4)'
  const geo = {
    map: 'world', roam: true,
    itemStyle: { areaColor: ui.isDark ? '#26303f' : '#eef2f7', borderColor: ui.isDark ? '#3b4757' : '#c0cdd8' },
    emphasis: { label: { show: false }, itemStyle: { areaColor: ui.isDark ? '#3d5680' : '#7c9cff' } },
    regions: [
      // 规则内的国家从热度着色里排除（ECharts regions 按 name 取首个匹配，不能靠后覆盖）
      ...countries.filter((c: any) => !(curRule.countries || []).includes(c.country))
        .map((c: any) => ({ name: mapName(c.country), itemStyle: { areaColor: colorFor(c.count) } })),
      // 规则里的国家：屏蔽模式红色（不显示）、开放模式绿色（放行）
      ...(curRule.countries || []).filter((c: string) => c !== 'unknown').map((c: string) => ({
        name: mapName(c),
        itemStyle: { areaColor: ui.isDark ? markAreaDark : markAreaLight, borderColor: markColor, borderWidth: 1 },
      })),
    ],
  }
  // 矩形/多边形覆盖层：用 custom series 画在 geo 坐标系上（markArea 在 geo 下会调不存在的
  // getAxis 而失效，故不用）。block 模式红、allow 模式绿。
  const rectData = (curRule.rects || []).map((r: any) => ({ value: [r.west, r.south, r.east, r.north] }))
  // 多边形渲染项：已保存的多边形 + 绘制中的未闭合多边形（虚线预览）。
  // 只渲染已保存的多边形；绘制中的多边形由 SVG 覆盖层实时预览（更跟手，不用每帧 setOption）
  const polyRenderItems: { points: [number, number][]; drawing: boolean }[] = [
    ...(curRule.polygons || []).map((p: any[]) => ({ points: p.map((pt) => [pt.lon, pt.lat] as [number, number]), drawing: false })),
  ]
  const polyData = polyRenderItems.map((_, i) => ({ value: [i] }))
  const series = [
    {
      id: 'flows',
      // 数据流：沿线流动的圆形光点带短拖尾（数据流点效果）；悬停冻结时关闭 effect，留下静态高亮线
      type: 'lines', coordinateSystem: 'geo', zlevel: 2, silent: paused,
      // 关闭数据更新补间：高频换数据时线条不做形变过渡，避免抖动；流动感由 effect 粒子动画承担
      animationDurationUpdate: 0,
      effect: { show: !paused, period: 3.5, trailLength: 0.15, symbol: 'circle', symbolSize: 5, color: '#ffd54d' },
      lineStyle: { color: '#3b82f6', width: 1.2, opacity: 0.35, curveness: 0.35 },
      emphasis: { disabled: true }, // 高亮由数据项 lineStyle 控制，避免 hover 过渡与冻结渲染互相打架
      data: flows,
    },
    {
      id: 'flowsMasked',
      // 屏蔽区域请求的红色流线：与正常蓝色流线分开成系列，用红色粒子与红色线
      type: 'lines', coordinateSystem: 'geo', zlevel: 3, silent: paused,
      animationDurationUpdate: 0,
      effect: { show: !paused, period: 3.5, trailLength: 0.15, symbol: 'circle', symbolSize: 5, color: '#ff7875' },
      lineStyle: { color: '#dc2626', width: 1.2, opacity: 0.55, curveness: 0.35 },
      emphasis: { disabled: true },
      data: maskedFlowData,
    },
    {
      id: 'cities',
      // 城市级聚合点：统计窗口内各城市请求量（静态蓝点，大小 = 请求量）
      type: 'scatter', coordinateSystem: 'geo', zlevel: 2,
      data: cityPoints,
    },
    {
      id: 'sources',
      // 请求来源点：同一来源城市只画一个；涟漪收敛到 1.7 屏，避免同城叠成光斑
      type: paused ? 'scatter' : 'effectScatter', coordinateSystem: 'geo', zlevel: 3,
      ...(paused ? {} : { rippleEffect: { scale: 1.5, brushType: 'stroke', number: 2 } }),
      itemStyle: { color: '#ffd54d' },
      data: srcPoints,
    },
    {
      id: 'sourcesMasked',
      // 屏蔽区域来源点：红色
      type: paused ? 'scatter' : 'effectScatter', coordinateSystem: 'geo', zlevel: 3,
      ...(paused ? {} : { rippleEffect: { scale: 1.5, brushType: 'stroke', number: 2 } }),
      itemStyle: { color: '#ef4444' },
      data: srcMaskedPoints,
    },
    {
      id: 'maskRects',
      // 矩形框：半透明填充 + 虚线边。用 z 而非 zlevel，避免多开一张 canvas 图层。
      type: 'custom', coordinateSystem: 'geo', z: 1, silent: true, clip: false,
      renderItem: (_params: any, api: any) => {
        const emptyGroup = { type: 'group', children: [] as any[] }
        // value = [west, south, east, north]
        const w = api.value(0), s = api.value(1), e = api.value(2), n = api.value(3)
        if ([w, s, e, n].some((x) => typeof x !== 'number' || Number.isNaN(x))) return emptyGroup
        // geo 尚未完成布局时 api.coord 可能返回 null：返回空组，避免抛错拖垮整帧 setOption
        const lt = api.coord([w, n])
        const rb = api.coord([e, s])
        if (!lt || !rb) return emptyGroup
        return {
          type: 'rect',
          shape: {
            x: Math.min(lt[0], rb[0]), y: Math.min(lt[1], rb[1]),
            width: Math.abs(rb[0] - lt[0]), height: Math.abs(rb[1] - lt[1]),
          },
          style: { fill: allowMode ? 'rgba(34,197,94,.08)' : 'rgba(239,68,68,.08)', stroke: markColor, lineWidth: 1, lineDash: [4, 4] },
        }
      },
      data: rectData,
    },
    {
      id: 'maskPolys',
      // 多边形（含绘制中的未闭合多边形）：custom 画多边形路径。
      // 数据项形如 { points: [[lon,lat],...], drawing: bool }，用 dataIndex 从闭包数组取原始项，
      // 避免把嵌套数组塞进 value 导致维度解析不稳定。
      type: 'custom', coordinateSystem: 'geo', z: 1, silent: true, clip: false,
      renderItem: (params: any) => {
        const item = polyRenderItems[params.dataIndex]
        if (!item) return { type: 'group', children: [] }
        const screen = item.points.map((pt) => chart.convertToPixel({ geoIndex: 0 }, pt)).filter((p: any) => p)
        if (screen.length < 2) return { type: 'group', children: [] }
        return {
          type: 'polygon',
          shape: { points: screen },
          style: {
            fill: item.drawing ? 'transparent' : (allowMode ? 'rgba(34,197,94,.10)' : 'rgba(239,68,68,.10)'),
            stroke: markColor,
            lineWidth: item.drawing ? 1.5 : 1.2,
            lineDash: item.drawing ? [3, 3] : [5, 4],
          },
        }
      },
      data: polyData,
    },
    {
      id: 'server',
      // 服务器位置：红色小点（缩小，避免喧宾夺主）；探测不到位置时不渲染
      type: paused ? 'scatter' : 'effectScatter', coordinateSystem: 'geo', zlevel: 3,
      symbolSize: 7,
      ...(paused ? {} : { rippleEffect: { scale: 1.5, brushType: 'stroke', number: 2 } }),
      itemStyle: { color: '#ff5722' },
      data: serverLocKnown.value ? [{ value: serverPoint.value, name: serverLabel.value }] : [],
    },
  ]
  // geoKey 要把草稿模式与规则国家一起算进去：否则点选/切换模式后 regions 不刷新（着色停在旧规则）
  const geoKey = `${ui.isDark ? 'd' : 'l'}|${countries.map((c: any) => `${c.country}:${c.count}`).join(',')}|m:${allowMode ? 'allow' : 'block'}:${(curRule.countries || []).join(',')}`
  if (!chartReady.value || reset) {
    // 首次/手动复位：整图替换（不带 center/zoom）回到默认全球视角
    chart.setOption({ tooltip, geo, series }, { notMerge: true })
    chartReady.value = true
  } else {
    if (paused !== lastPaused) {
      // 冻结态要切换 series 类型（effectScatter → scatter），只替换 series，不动 geo/视角
      chart.setOption({ series }, { replaceMerge: ['series'] })
    } else {
      // 常规刷新只换数据：ECharts 合并更新，保留当前缩放/拖拽视角，点线锚点不漂移
      chart.setOption({ series })
    }
    if (geoKey !== lastGeoKey) {
      // 只更新底图配色/地区热度，不带 map/roam/center/zoom，避免把当前视角顶回默认
      chart.setOption({ geo: { itemStyle: geo.itemStyle, emphasis: geo.emphasis, regions: geo.regions } })
    }
  }
  lastPaused = paused
  lastGeoKey = geoKey
  if (!mapReady.value) mapReady.value = true // 底图已出，撤掉加载中提示
}

// 鼠标移出地图后自动回到全球视角；没有偏移时不重绘，避免无谓闪烁
const resetView = () => {
  if (!chartReady.value) return
  renderMap(true, true)
}
const onMapLeave = () => {
  if (!chartReady.value) return
  if (drawOpen.value) return // 绘制期间鼠标离开地图（拖到容器外）不能重置视角，否则基准错位
  if (isGeoRoamed()) resetView()
}

// 悬停一条流星线：冻结当前画面（快照），回溯该来源的历史请求，并开始接收后续新请求。
const openInspect = (f: LiveFlow) => {
  if (inspectRoute.value?.key === f.key) return
  if (!inspectRoute.value) frozenFlows.value = liveFlows.value.slice()
  const matching = captureSnapshot().filter(e => e.key === f.key).slice(0, INSPECT_SEED_CAP).reverse()
  inspectEntries.value = matching
  inspectPending = []
  inspectLiveTotal.value = 0
  inspectFocusId.value = f.id
  inspectRoute.value = { key: f.key, label: f.label, coords: f.coords }
  inspectExpanded.value = []
  expandedSeen.clear()
  renderMap(true)
}

const resetInspect = () => {
  inspectRoute.value = null
  inspectEntries.value = []
  inspectPending = []
  inspectLiveTotal.value = 0
  inspectFocusId.value = 0
  frozenFlows.value = []
  detailOpen.value = false
  detailEntry.value = null
}

// 恢复流动：用本地缓冲里仍应「活着」的请求重建流星，暂停期间到达的请求不会凭空消失。
const closeInspect = () => {
  if (!inspectRoute.value) return
  resetInspect()
  const now = Date.now()
  liveFlows.value = captureSnapshot()
    .filter(e => e.point && now - e.ts < FLOW_LIFETIME)
    .slice(0, LIVE_FLOW_CAP)
    .map(e => flowFromEntry(e, e.ts))
    .filter((f): f is LiveFlow => !!f)
  renderMap()
}

// ECharts 的 lines 系列可命中（默认非 silent）：params.dataIndex 对应当前渲染数组（实时/冻结快照二选一）
const onChartOver = (p: any) => {
  if (countryPick.value || drawOpen.value) return // 点选/绘制期间不触发悬停冻结，否则鼠标扫过流向就冻住画面
  if (p?.seriesType !== 'lines') return
  const list = inspectRoute.value ? frozenFlows.value : liveFlows.value
  const f = list[p.dataIndex]
  if (f?.key) openInspect(f)
}

// 15s 轮询 + 首屏兜底拉摘要：后台自动请求，失败静默保留上一帧（SSE 流与下一轮定时器会补上）
const load = async () => {
  let next: any
  try {
    next = await getQuiet('/api/logmap/summary', {
      minutes: minutes.value,
      recent: 50,
      detail: 1, // 仪表盘与地图页都要能悬停查看请求明细（UA/Referer 随 recent 返回）
    })
  } catch { return }
  summary.value = next
  seedCapture(summary.value.recent)
  geoLoaded.value = summary.value.geoLoaded
  if (summary.value.serverLoc?.length === 2) {
    const [lon, lat] = summary.value.serverLoc
    serverLocKnown.value = true
    serverLocSource.value = summary.value.serverLocSource || 'geoip'
    serverLocCity.value = summary.value.serverLocCity || ''
    const cur = serverPoint.value
    if (cur[0] !== lon || cur[1] !== lat) {
      serverPoint.value = [lon, lat]
      localStorage.setItem('zjp_server_loc', JSON.stringify(serverPoint.value))
      renderMap()
    }
  } else if (summary.value.serverLocSource === '') {
    // 后端明确说「未探测到」：清掉本地过期缓存并隐藏红点（后端探测失败宁可不显示）
    if (serverLocKnown.value) {
      serverLocKnown.value = false
      serverLocSource.value = ''
      serverLocCity.value = ''
      localStorage.removeItem('zjp_server_loc')
      renderMap()
    }
  }
  renderMap()
}
const downloadGeo = async () => {
  try { await post('/api/logmap/geoip/download', {}); message.success(t('map.geo.downloadDone')); load() } catch { /* 拦截器提示 */ }
}
const uploadGeo = async (opt: any) => {
  try { await upload('/api/logmap/geoip/upload', opt.file); message.success(t('map.geo.uploadDone')); load() } catch { /* ignore */ }
}

// 地图点选国家：geo 的 click 事件给出 world.json 地区名（如 "United States"），换回 ISO 后加入规则。
// 点选期间不打开弹层（弹层会盖住地图），点完可再打开弹层确认/保存。
const onGeoClick = (p: any) => {
  if (!countryPick.value) return
  if (p?.componentType !== 'geo') return // 只认底图区域，忽略点在线/点上的点击
  const iso = isoOfMapName(p.name || '')
  if (!iso) { message.warning(t('map.pick.unknownRegion', { name: p.name || t('common.unknown') })); return }
  const list = maskCountries.value
  const idx = list.indexOf(iso)
  if (idx >= 0) {
    list.splice(idx, 1)
    message.info(t('map.pick.removed', { name: countryName(iso), code: iso }))
  } else {
    list.push(iso)
    message.success(t('map.pick.added', { name: countryName(iso), code: iso }))
  }
  renderMap(true) // 立即重绘：规则国家变红/绿，点选结果当场可见
}

// 服务器位置手动指定：GeoIP 弹层打开时拉取当前配置（手动值 + 实际生效值/来源），保存/清除后刷新摘要
const hasManual = ref(false)
const manualLon = ref<number | null>(null)
const manualLat = ref<number | null>(null)
const serverLocText = ref(t('map.geo.probing'))
const sourceText = (s: string) =>
  s === 'manual' ? t('map.geo.source.manual') : s === 'online' ? t('map.geo.source.online') : s === 'geoip' ? t('map.geo.source.geoip') : (s || '-')
const loadServerLocInfo = async () => {
  try {
    const info = await get('/api/logmap/serverloc')
    hasManual.value = !!info.manual
    if (info.manual) { manualLon.value = info.manual.lon; manualLat.value = info.manual.lat }
    if (info.loc) {
      const lat = fmtNumber(info.loc.lat, { minimumFractionDigits: 3, maximumFractionDigits: 3 })
      const lon = fmtNumber(info.loc.lon, { minimumFractionDigits: 3, maximumFractionDigits: 3 })
      serverLocText.value = t('map.geo.locValue', { lat, lon, source: sourceText(info.source) }) + (info.city ? ' · ' + info.city : '')
    } else {
      serverLocText.value = t('map.geo.notDetected')
    }
  } catch { /* 拦截器提示 */ }
}
// 打开 GeoIP 弹层：收起地区屏蔽弹层，并拉取服务器位置当前生效值
watch(geoPopOpen, (v) => {
  if (!v) return
  maskPopOpen.value = false
  loadServerLocInfo()
})
const saveServerLoc = async () => {
  if (manualLon.value == null || manualLat.value == null) return
  try {
    await post('/api/logmap/serverloc', { lon: manualLon.value, lat: manualLat.value })
    message.success(t('map.geo.saved')); hasManual.value = true; load()
  } catch { /* 拦截器提示 */ }
}
const clearServerLoc = async () => {
  try {
    await post('/api/logmap/serverloc', { clear: true })
    message.success(t('map.geo.cleared')); hasManual.value = false; load()
  } catch { /* 拦截器提示 */ }
}
watch(() => ui.isDark, () => renderMap())
watch(() => props.height, () => chart?.resize())

/**
 * 生命周期统一收敛到幂等 start/stop：组件既可能挂在普通页面，也可能作为
 * keep-alive 缓存页（仪表盘/请求地图页）的后代，onMounted 与 onActivated 都会触发。
 */
// SSE 实时流：entry 逐条即时推送；summary 推送跟随所选统计窗口，窗口切换时重连。
// 仪表盘与地图页都带 detail=1：悬停流向后的请求树/详情抽屉需要 UA/Referer。
const onStreamMsg = (m: any) => {
  if (m.type === 'summary') {
    summary.value = m.data
    seedCapture(m.data.recent) // 断线重连/页面刚打开时补齐历史请求
    renderMap()
  } else if (m.type === 'entry') handleEntry(m.data)
}
const connectStream = () => sseTopic(
  `/api/logmap/stream?minutes=${minutes.value}&detail=1`,
  onStreamMsg,
)
watch(minutes, () => { if (active) { stopStream?.(); stopStream = connectStream() } })

const start = () => {
  if (active) return
  active = true
  renderMap() // 底图先行：不等摘要数据先把世界地图画出来，摘要/SSE 到达后再叠加数据
  load()
  stopStream = connectStream()
  timer = setInterval(load, 15000)
  if (!props.compact) { loadTree(); treeTimer = setInterval(loadTree, 60000) }
  startSweep()
  nextTick(() => {
    if (mapBox.value && !resizeObserver) {
      resizeObserver = new ResizeObserver((entries) => {
        // keep-alive 切走时组件 DOM 脱离文档、容器瞬间 0 尺寸，此时 resize 会把
        // echarts 画布缩到 0×0，返回页面后画布保持空白（canvas width=0）。
        // 只在容器恢复真实尺寸后才 resize，0 尺寸一律忽略。
        const r = entries[entries.length - 1]?.contentRect
        if (r && r.width > 0 && r.height > 0) {
          // chart 尚未创建（此前容器 0 宽导致 ensureChart 跳过初始化）：尺寸恢复后补建并渲染
          if (!chart) renderMap()
          else chart.resize()
        }
      })
      resizeObserver.observe(mapBox.value)
    }
    // 返回 keep-alive 缓存页时 RO 可能不再触发（离开时已按 0 尺寸收缩），
    // 双 rAF 等布局完成后再手动恢复一次画布尺寸；chart 尚未建（首次在 0 宽容器上跳过）则补建渲染
    requestAnimationFrame(() => requestAnimationFrame(() => {
      if (!active || !mapBox.value || mapBox.value.clientWidth <= 0 || mapBox.value.clientHeight <= 0) return
      if (!chart) renderMap()
      else chart.resize()
    }))
  })
}
const stop = () => {
  active = false
  stopStream?.(); stopStream = null
  clearInterval(timer); timer = null
  clearInterval(sweepTimer); sweepTimer = null
  clearInterval(treeTimer); treeTimer = null
  clearTimeout(renderTimer); renderTimer = null; renderQueued = false // 丢弃待渲染帧，避免切走后回调
  resetInspect() // 页面切走时收起明细，避免 keep-alive 回来后还挂着旧冻结画面
}
onMounted(start)
onActivated(start)
onDeactivated(stop)
onUnmounted(() => {
  stop()
  window.removeEventListener('mousemove', onBoxMove)
  window.removeEventListener('mouseup', onBoxUp)
  window.removeEventListener('keydown', onBoxEsc)
  resizeObserver?.disconnect(); resizeObserver = null; chart?.dispose(); chart = null; chartReady.value = false; mapReady.value = false; geoReady = false
})
</script>

<style scoped>
.dim { color: var(--color-slate); font-size: 12px; }
/* !important 必须保留：antd Space 的 wrap 模式会给容器注入内联 margin-bottom:-8px
   （补偿换行行的间隙），内联样式会压过普通 CSS，导致地图盒上移 8px 盖住工具条 */
.map-toolbar { margin-bottom: 12px !important; }
.stats-range { display: flex; align-items: center; gap: 10px; margin: 8px 0 4px; }
.map-wrap { position: relative; width: 100%; }
.map-box { width: 100%; height: var(--map-height); }
/* 底图加载中/失败提示：覆盖地图区居中展示，底图画出后消失 */
.map-hint {
  position: absolute; inset: 0; z-index: 5;
  display: flex; align-items: center; justify-content: center; gap: 8px;
  color: var(--color-slate); font-size: 12px; pointer-events: none;
}
/* fill 模式：组件撑满父容器（如仪表盘地图卡），地图区弹性伸缩，溢出交给父容器内部滚动 */
.request-map.fill { display: flex; flex-direction: column; height: 100%; min-height: 0; }
.request-map.fill .map-wrap { flex: 1 1 auto; min-height: 0; display: flex; flex-direction: column; }
.request-map.fill .map-box { flex: 1 1 auto; height: auto; min-height: 220px; }
@media (max-width: 767px) { .map-box { height: min(var(--map-height), 320px); } }

/* 悬停流向明细：覆盖在地图右侧，鼠标可移入面板继续操作（不关闭、不复位视角） */
.flow-inspect {
  position: absolute; top: 10px; right: 10px; bottom: 10px;
  width: min(380px, calc(100% - 20px));
  z-index: 10;
  display: flex; flex-direction: column;
  padding: 10px 12px 8px;
  background: var(--surface-card);
  border: 1px solid var(--border-card);
  border-radius: var(--radius-cards);
  box-shadow: var(--shadow-hover);
  overflow: hidden;
}
.fi-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.fi-title { display: flex; align-items: center; gap: 6px; min-width: 0; }
.fi-city { font-weight: 600; color: var(--color-ink); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.fi-tag { margin-inline-end: 0; flex: none; }
.fi-pulse {
  width: 7px; height: 7px; border-radius: 50%; flex: none;
  background: #f59e0b; animation: fi-pulse 1.6s infinite;
}
@keyframes fi-pulse {
  0% { box-shadow: 0 0 0 0 rgba(245, 158, 11, .55); }
  70% { box-shadow: 0 0 0 8px rgba(245, 158, 11, 0); }
  100% { box-shadow: 0 0 0 0 rgba(245, 158, 11, 0); }
}
.fi-meta { margin-top: 6px; font-size: 12px; color: var(--color-slate); }
.fi-live { margin-left: 8px; color: #d97706; font-weight: 600; }
.fi-tip { margin: 2px 0 6px; font-size: 11px; color: var(--color-slate); }
.fi-tree { flex: 1 1 auto; min-height: 0; overflow: auto; }
.fi-tree :deep(.ant-tree) { background: transparent; }
.fi-tree :deep(.ant-tree-title) {
  display: inline-block; max-width: 100%;
  overflow: hidden; text-overflow: ellipsis; white-space: nowrap; vertical-align: top;
}
@media (max-width: 767px) {
  .flow-inspect { left: 8px; right: 8px; top: 8px; bottom: 8px; width: auto; }
}

/* 请求详情抽屉 */
.det-line { display: flex; align-items: flex-start; gap: 8px; flex-wrap: wrap; margin-bottom: 12px; }
.det-method { font-weight: 600; color: var(--color-ink); }
.det-path { font-family: ui-monospace, Consolas, monospace; font-size: 12px; color: var(--color-slate); word-break: break-all; }
.det-desc { margin-bottom: 16px; }
.det-block { margin-top: 14px; }
.det-label { font-size: 12px; font-weight: 600; color: var(--color-slate); margin-bottom: 4px; }
.det-value, .det-path-full { font-size: 12px; word-break: break-all; }
.details-collapse { margin-top: 8px; }
.details-title { font-weight: 600; }
.details-hint { margin-left: 12px; font-weight: 400; }
:deep(.ant-collapse-header) { align-items: center !important; }
:deep(.ant-collapse-content-box) { padding: 4px 0 0 !important; }
/* GeoIP 管理弹层：状态标签即入口，数据库管理 + 服务器位置校准共用一层面板 */
.geo-tag-trigger { cursor: pointer; }
.geo-tag-caret { margin-left: 4px; font-size: 10px; opacity: 0.7; }
.geo-pop { width: 300px; }
.geo-pop .loc-inputs { display: flex; gap: 8px; margin-top: 8px; }
.geo-pop .loc-inputs .ant-input-number { flex: 1; min-width: 0; }

/* 地区屏蔽弹窗 */
.mask-pop { width: 380px; }
.mask-red { color: #ef4444; font-weight: 600; }
.mask-green { color: #22c55e; font-weight: 600; }
.mask-count { font-weight: 600; }
.mask-mode { margin-bottom: 8px; }
.mask-mode-tip { margin-bottom: 4px; }
.mask-pop-note { margin-top: 10px; line-height: 1.6; }
.mask-enforce { margin-top: 10px; line-height: 1.6; }
.mask-state { margin-left: 6px; font-size: 11px; opacity: .75; }
.mask-state.warn { opacity: 1; color: #faad14; }
.mask-section { margin-top: 12px; }
.mask-label { font-size: 12px; font-weight: 600; color: var(--color-ink); margin-bottom: 6px; }
.mask-shape-row { display: flex; gap: 6px; align-items: center; justify-content: space-between; margin-bottom: 4px; }
.mask-shape-text { font-size: 12px; color: var(--color-slate); }
/* 地图框选：光标变十字，拖拽时的选择框 */
.map-box.box-selecting { cursor: crosshair; }
.map-box.box-selecting :deep(canvas) { cursor: crosshair !important; }
/* 框选遮罩：覆盖在地图区之上，独占鼠标事件（zrender 收不到拖动就不会平移地图） */
.box-select-mask {
  position: absolute; inset: 0; z-index: 7;
  cursor: crosshair;
  background: rgba(120, 120, 120, .03);
}
/* 绘制期间的导航模式（按住 Ctrl/Cmd）：让出鼠标事件，滚轮缩放 / 拖拽平移交给 ECharts 地图 */
.box-select-mask.nav-mode {
  pointer-events: none;
  cursor: grab;
}
/* 绘制工具条（仿截图工具）：浮在地图上方，左工具切换、中进度、右取消+保存 */
.draw-bar {
  position: absolute; top: 10px; left: 50%; transform: translateX(-50%);
  z-index: 9; display: flex; align-items: center; gap: 10px;
  padding: 6px 8px 6px 10px; border-radius: 10px;
  background: var(--surface-card); border: 1px solid var(--border-card);
  box-shadow: var(--shadow-hover); font-size: 12px; color: var(--color-ink);
  white-space: nowrap; max-width: calc(100% - 20px);
}
.draw-tools :deep(.ant-radio-button-wrapper) { font-size: 12px; }
.draw-actions { display: inline-flex; align-items: center; gap: 4px; }
.bsh-text { display: inline-flex; align-items: center; gap: 4px; color: var(--color-slate); }
.bsh-added { color: #d97706; font-weight: 600; }
.bsh-nav { color: var(--color-slate); font-size: 11px; }
/* 多边形绘制实时预览层（顶点/连线/到鼠标的虚线），不拦截事件（事件由遮罩层处理） */
.poly-preview { position: absolute; inset: 0; pointer-events: none; overflow: visible; }
</style>
