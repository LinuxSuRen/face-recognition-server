export const triggers = {
  no_known_face: '没有信任的人', unknown_face: '出现未信任的人', no_face: '没有人脸',
}
export const policyReasons = {
  trusted: '识别到信任的人', untrusted: '检测到未信任的人', no_face: '未检测到人脸',
}
export const reidReasons = {
  face_seed: '首次采样', face_update: '人脸与历史样本', face_only: '人脸确认',
  match: '外貌匹配', uncertain: '外貌待确认', mismatch: '外貌失配', missing: '未检测到人体',
  no_session: '等待受信人脸', eyes_closed: '确认闭眼', reid_unavailable: 'ReID 不可用',
  detector_unavailable: '人体检测不可用', inference_error: '本次比对失败',
  disabled: '未使用在场会话', expired: '会话已到期',
  region_match: '历史区域跟踪', region_static: '历史区域待确认', region_low: '历史区域失配',
}

export function lockDetails(event) {
  if (!['auto_lock', 'auto_lock_failed'].includes(event.kind)) return ''
  const parts = [event.kind === 'auto_lock' ? '自动锁屏成功' : '自动锁屏失败']
  if (triggers[event.trigger]) parts.push(`触发条件：${triggers[event.trigger]}`)
  if (policyReasons[event.reason]) parts.push(policyReasons[event.reason])
  if (reidReasons[event.reid_reason]) parts.push(`在场会话：${reidReasons[event.reid_reason]}`)
  if (event.elapsed_ms != null) parts.push(`持续 ${event.elapsed_ms / 1000} 秒`)
  if (event.lock_after_seconds != null) parts.push(`设定延迟 ${event.lock_after_seconds} 秒`)
  return parts.join(' · ')
}
