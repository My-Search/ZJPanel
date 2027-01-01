import type { Host } from '../../api/resources'

// 终端页与证书部署共用的可见主机清单：排除内置本机，
// 以及既没有 SSH 地址、Agent 又未上线的占位主机（点开必然连不上）。
export const terminalHosts = (list: readonly Host[] | null | undefined): Host[] =>
  (list ?? []).filter(h => !h.local && (!!String(h.host || '').trim() || h.online))
