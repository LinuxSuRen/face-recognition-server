export const triggers = {
  no_known_face: '没有信任的人', unknown_face: '出现未信任的人', no_face: '没有人脸',
}
export const policyReasons = {
  trusted: '识别到信任的人', untrusted: '检测到未信任的人', no_face: '未检测到人脸',
}

export function lockDetails(event) {
  if (!['auto_lock', 'auto_lock_failed'].includes(event.kind)) return ''
  const parts = [event.kind === 'auto_lock' ? '自动锁屏成功' : '自动锁屏失败']
  if (triggers[event.trigger]) parts.push(`触发条件：${triggers[event.trigger]}`)
  if (policyReasons[event.reason]) parts.push(policyReasons[event.reason])
  if (event.elapsed_ms != null) parts.push(`持续 ${event.elapsed_ms / 1000} 秒`)
  if (event.lock_after_seconds != null) parts.push(`设定延迟 ${event.lock_after_seconds} 秒`)
  return parts.join(' · ')
}
