// 「按路径定位」的跨组件通道。
//
// 运维工作台（弹窗）里的路径点击要落到终端页的右侧文件面板。跨页跳转走路由
// `/terminal?host=&fm=1&path=`；但如果当前已经在终端页，路由不会变化，
// 重复点同一路径就不会再触发定位——所以同一页内改用这个即时通道。
import { reactive } from 'vue'

export interface FileLocateRequest { hostId: number; path: string; seq: number }

export const fileLocate = reactive<FileLocateRequest>({ hostId: 0, path: '', seq: 0 })

/** 请求终端页定位到某主机的路径；seq 递增保证同一路径重复请求也能生效。 */
export function requestFileLocate(hostId: number, path: string): void {
  fileLocate.hostId = hostId
  fileLocate.path = path
  fileLocate.seq++
}