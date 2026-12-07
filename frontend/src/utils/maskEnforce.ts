// 把「地图上画出的矩形/多边形」换算成「GeoIP 能识别的国家码集合」。
//
// 背景：真实拦截走 nginx + GeoLite2-Country，只有国家级精度，无法表达任意经纬度图形。
// 此前只在后端用「国家质心是否落在图形内」近似，导致两类常见错误：
//   - 画一个覆盖西欧的矩形，法国质心在内、德国质心不在，但德国明显被矩形覆盖；
//   - 画一个很小的区域（只盖住某国一角），该国质心在区域外，于是「画了却不拦截」。
// 这里改为按 world.json 的国界求交：国家的任意边界顶点落入图形、或图形顶点落入该国，
// 或两者包围盒相交（粗筛），都算命中。结果作为 enforceCountries 随规则提交给后端。

import { MAP_NAME_TO_ISO } from './countries'

type Pt = { lon: number; lat: number }
type Rect = { west: number; south: number; east: number; north: number }
type Rule = { countries?: string[]; rects?: Rect[]; polygons?: Pt[][] }

type Ring = number[][]
type Feature = { geometry?: { type?: string; coordinates?: any }; properties?: { name?: string } }

// 点是否在矩形内（闭区间）。
const inRect = (lon: number, lat: number, r: Rect) =>
  lon >= Math.min(r.west, r.east) && lon <= Math.max(r.west, r.east) &&
  lat >= Math.min(r.south, r.north) && lat <= Math.max(r.south, r.north)

// 射线法：点是否在多边形内（顶点顺序不限）。
const inPoly = (lon: number, lat: number, poly: Pt[]) => {
  const n = poly.length
  if (n < 3) return false
  let inside = false
  for (let i = 0, j = n - 1; i < n; j = i++) {
    const pi = poly[i], pj = poly[j]
    if (pi.lon === lon && pi.lat === lat) return true
    if ((pi.lat > lat) !== (pj.lat > lat)) {
      const x = ((lat - pj.lat) * (pi.lon - pj.lon)) / (pi.lat - pj.lat) + pj.lon
      if (lon < x) inside = !inside
    }
  }
  return inside
}

// 图形是否覆盖某点。
const covers = (lon: number, lat: number, rects: Rect[], polys: Pt[][]) => {
  for (const r of rects) if (inRect(lon, lat, r)) return true
  for (const p of polys) if (inPoly(lon, lat, p)) return true
  return false
}

// 矩形/多边形的包围盒（用于和国界包围盒做粗筛，避免逐点遍历全球）。
const ruleBBox = (rects: Rect[], polys: Pt[][]) => {
  let w = Infinity, e = -Infinity, s = Infinity, n = -Infinity
  const add = (lon: number, lat: number) => {
    if (lon < w) w = lon
    if (lon > e) e = lon
    if (lat < s) s = lat
    if (lat > n) n = lat
  }
  for (const r of rects) { add(r.west, r.south); add(r.east, r.north) }
  for (const p of polys) for (const pt of p) add(pt.lon, pt.lat)
  return { w, e, s, n }
}

// 取一个 feature 的全部外环（Polygon 一层，MultiPolygon 两层）。
const ringsOf = (f: Feature): Ring[] => {
  const g = f.geometry
  if (!g || !Array.isArray(g.coordinates)) return []
  if (g.type === 'Polygon') return [g.coordinates[0] as Ring].filter(Boolean)
  if (g.type === 'MultiPolygon') return (g.coordinates as Ring[][]).map((poly) => poly[0]).filter(Boolean)
  return []
}

// 主入口：返回与图形相交的国家 ISO 码（排序去重）。
export function countriesInMask(geo: any, rule: Rule): string[] {
  const rects = (rule.rects || []).filter((r) => r && [r.west, r.south, r.east, r.north].every((v) => typeof v === 'number'))
  const polys = (rule.polygons || []).filter((p) => Array.isArray(p) && p.length >= 3)
  const explicit = (rule.countries || []).filter(Boolean)
  const out = new Set<string>(explicit)
  if (!geo || !Array.isArray(geo.features) || (!rects.length && !polys.length)) return [...out].sort()

  const bb = ruleBBox(rects, polys)
  const rulePts: Pt[] = []
  for (const p of polys) rulePts.push(...p)
  // 矩形四角也作为「规则顶点」参与反向判定（规则顶点落在国界内也算相交）。
  for (const r of rects) {
    rulePts.push({ lon: r.west, lat: r.south }, { lon: r.east, lat: r.south }, { lon: r.west, lat: r.north }, { lon: r.east, lat: r.north })
  }

  for (const f of geo.features as Feature[]) {
    const iso = MAP_NAME_TO_ISO[f?.properties?.name || '']
    if (!iso || out.has(iso)) continue
    const rings = ringsOf(f)
    if (!rings.length) continue
    let hit = false
    for (const ring of rings) {
      if (hit) break
      // 粗筛：国界顶点包围盒与规则包围盒不相交则跳过。
      let cw = Infinity, ce = -Infinity, cs = Infinity, cn = -Infinity
      for (const c of ring) {
        const lon = c[0], lat = c[1]
        if (lon < cw) cw = lon
        if (lon > ce) ce = lon
        if (lat < cs) cs = lat
        if (lat > cn) cn = lat
      }
      if (ce < bb.w || cw > bb.e || cn < bb.s || cs > bb.n) continue

      // 1) 国界顶点落入图形：国家被图形覆盖（含只覆盖一角的情况）。
      for (const c of ring) {
        if (covers(c[0], c[1], rects, polys)) { hit = true; break }
      }
      if (hit) break
      // 2) 图形顶点落入该国：图形被国家包住（小区域画在某国境内）。
      const countryPoly: Pt[] = ring.map((c) => ({ lon: c[0], lat: c[1] }))
      for (const p of rulePts) {
        if (inPoly(p.lon, p.lat, countryPoly)) { hit = true; break }
      }
    }
    if (hit) out.add(iso)
  }
  return [...out].sort()
}
