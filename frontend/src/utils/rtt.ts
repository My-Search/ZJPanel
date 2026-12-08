// fmtRtt 把控制面 RTT（微秒）格式化为界面文案；0 表示未测量/已过期。
export const fmtRtt = (us: number): string => {
  if (!us || us <= 0) return '—'
  if (us < 1000) return '<1ms'
  const ms = us / 1000
  return (ms < 10 ? ms.toFixed(1) : ms.toFixed(0)) + 'ms'
}