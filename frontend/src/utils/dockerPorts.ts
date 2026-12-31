import type { DockerPort } from '../api/resources'

// Docker 的容器端口按「绑定地址」逐条返回：同一个发布端口在 IPv4（0.0.0.0）和
// IPv6（::）双栈下各占一条，绑定具体网卡/回环地址时还会再多出几条。这里只显示
// 公网→容器端口，不归并的话同一映射会重复出现，端口多的容器（如邮件服务）会把
// 整行撑成一大片看起来一模一样的文本。
// 归并口径：通配地址（空/0.0.0.0/::）合成一条不带 IP 的记录；绑定具体 IP 的单独
// 保留并带上前缀，不把「仅监听 127.0.0.1」和「全网监听」混为一谈。
const isWildcardHost = (ip?: string) => !ip || ip === '0.0.0.0' || ip === '::'

export const dockerPortLabels = (ports?: DockerPort[]) => {
  const uniq = new Map<string, { ip: string; pub: number; priv: number; type: string }>()
  for (const p of ports || []) {
    const ip = isWildcardHost(p.ip) ? '' : String(p.ip)
    const id = `${ip}|${p.publicPort || 0}|${p.privatePort}|${p.type || ''}`
    if (!uniq.has(id)) uniq.set(id, { ip, pub: Number(p.publicPort) || 0, priv: Number(p.privatePort) || 0, type: String(p.type || '') })
  }
  // Docker 的 map 遍历顺序不稳定，按端口排序避免每轮轮询顺序抖动
  return [...uniq.entries()]
    .sort((a, b) => a[1].pub - b[1].pub || a[1].priv - b[1].priv || a[0].localeCompare(b[0]))
    .map(([key, v]) => {
      const host = v.ip ? `${v.ip.includes(':') ? '[' + v.ip + ']' : v.ip}:` : ''
      return { key, label: `${host}${v.pub || ''}→${v.priv}(${v.type})` }
    })
}
