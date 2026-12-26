// Thin fetch wrapper: same-origin requests, JSON in/out, and one error shape
// ({message}) for the UI to render. Technical error details are wrapped into
// friendly copy at the call sites instead of being shown verbatim.
async function request(path, options = {}) {
  const response = await fetch(path, {
    headers: options.body instanceof FormData ? undefined : {'Content-Type': 'application/json'},
    ...options,
  })
  if (response.status === 204) {
    return null
  }
  const text = await response.text()
  const data = text ? JSON.parse(text) : null
  if (!response.ok) {
    const detail = data && data.detail ? data.detail : `请求失败（HTTP ${response.status}）`
    throw Object.assign(new Error(detail), {code: data?.code, status: response.status})
  }
  return data
}

function queryString(params = {}) {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value !== undefined && value !== null) {
      search.set(key, value)
    }
  }
  const text = search.toString()
  return text ? `?${text}` : ''
}

export const api = {request}

async function deviceRequest(path, signal, method = 'GET', body) {
  const timeout = AbortSignal.timeout(15000)
  try {
    return await request(`/api/v1/devices${path}`, {
      method, body: JSON.stringify(body), cache: 'no-store', signal: AbortSignal.any([signal, timeout]),
    })
  } catch (error) {
    if (/^DEVICE-\d{4}$/.test(error.code)) throw new Error(`[${error.code}] ${error.message}`)
    if (error.status === 401) throw new Error('[DEVICE-401] 登录已过期，请重新登录')
    if (timeout.aborted) throw new Error('[DEVICE-408] 请求超时，请刷新并确认设备状态')
    throw new Error('[DEVICE-500] 设备服务暂时不可用，请检查网络或联系管理员')
  }
}

export const devicesApi = {
  list: (params, signal) => deviceRequest(queryString(params), signal),
  issue: signal => deviceRequest('/tokens', signal, 'POST'),
  events: (id, params, signal) => deviceRequest(`/${encodeURIComponent(id)}/events${queryString(params)}`, signal),
  candidates: (id, params, signal) => deviceRequest(`/${encodeURIComponent(id)}/candidates${queryString(params)}`, signal),
  analysis: (id, signal) => deviceRequest(`/${encodeURIComponent(id)}/analysis`, signal),
  async frame(id, analysisID, signal) {
    const path = `/api/v1/devices/${encodeURIComponent(id)}/frame${queryString({analysis_id: analysisID})}`
    const response = await fetch(path, {signal, cache: 'no-store'})
    if (!response.ok) throw new Error('未取得对应画面')
    return response.blob()
  },
  savePolicy: (id, policy, signal) => deviceRequest(`/${encodeURIComponent(id)}/policy`, signal, 'PUT', policy),
  lock: (id, signal) => deviceRequest(`/${encodeURIComponent(id)}/lock`, signal, 'POST'),
  wake: (id, signal) => deviceRequest(`/${encodeURIComponent(id)}/wake`, signal, 'POST'),
  revoke: (id, signal) => deviceRequest(`/${encodeURIComponent(id)}`, signal, 'DELETE'),
}

export const facesApi = {
  listEmployees(params) {
    return request(`/api/v1/faces/employees${queryString(params)}`)
  },
  createEmployee(body) {
    return request('/api/v1/faces/employees', {method: 'POST', body: JSON.stringify(body)})
  },
  updateEmployee(id, body) {
    return request(`/api/v1/faces/employees/${id}`, {method: 'PATCH', body: JSON.stringify(body)})
  },
  deleteEmployee(id) {
    return request(`/api/v1/faces/employees/${id}`, {method: 'DELETE'})
  },
  listSamples(employeeId) {
    return request(`/api/v1/faces/employees/${employeeId}/samples`)
  },
  uploadSample(employeeId, file) {
    const form = new FormData()
    form.append('file', file)
    return request(`/api/v1/faces/employees/${employeeId}/samples`, {method: 'POST', body: form})
  },
  deleteSample(employeeId, sampleId) {
    return request(`/api/v1/faces/employees/${employeeId}/samples/${sampleId}`, {method: 'DELETE'})
  },
  recognize(file, signal) {
    const form = new FormData()
    form.append('image', file)
    return request('/api/v1/faces/recognize', {method: 'POST', body: form, signal})
  },
}

export const rtspApi = {
  getConfiguration() {
    return request('/api/v1/rtsp/configuration')
  },
  updateConfiguration(body) {
    return request('/api/v1/rtsp/configuration', {method: 'PUT', body: JSON.stringify(body)})
  },
  createSession(body) {
    return request('/api/v1/rtsp/sessions', {method: 'POST', body: body ? JSON.stringify(body) : undefined})
  },
  stopSession(sessionId) {
    return request(`/api/v1/rtsp/sessions/${sessionId}`, {method: 'DELETE'})
  },
  confirmEnrollment(sessionId) {
    return request(`/api/v1/rtsp/sessions/${sessionId}/confirm`, {method: 'POST'})
  },
}

export const adminApi = {
  listUsers(params, signal) {
    return request(`/api/v1/users${queryString(params)}`, {signal, cache: 'no-store'})
  },
  eligibleEmployees(q = '', signal) {
    return request(`/api/v1/users/eligible-employees${queryString({q})}`, {signal, cache: 'no-store'})
  },
  bindEmployee(userID, employeeID, signal) {
    return request(`/api/v1/users/${userID}/employee`, {method: 'PUT', body: JSON.stringify({employee_id: employeeID}), signal})
  },
  createUser(body) {
    return request('/api/v1/users', {method: 'POST', body: JSON.stringify(body)})
  },
  updateUser(id, body) {
    return request(`/api/v1/users/${id}`, {method: 'PATCH', body: JSON.stringify(body)})
  },
  listTokens() {
    return request('/api/v1/tokens')
  },
  createToken(body) {
    return request('/api/v1/tokens', {method: 'POST', body: JSON.stringify(body)})
  },
  deleteToken(id) {
    return request(`/api/v1/tokens/${id}`, {method: 'DELETE'})
  },
  session() {
    return request('/api/v1/auth/session')
  },
  logout() {
    return request('/api/v1/auth/logout', {method: 'POST'})
  },
  listLoginEvents(params) {
    return request(`/api/v1/login-events${queryString(params)}`)
  },
  getSettings() {
    return request('/api/v1/settings')
  },
  updateSettings(body) {
    return request('/api/v1/settings', {method: 'PUT', body: JSON.stringify(body)})
  },
}

export const meApi = {
  listFaces(signal) {
    return request('/api/v1/me/faces', {signal, cache: 'no-store'})
  },
  addFace(file, signal) {
    const form = new FormData()
    form.append('image', file)
    return request('/api/v1/me/faces', {method: 'POST', body: form, signal})
  },
  deleteFace(id, signal) {
    return request(`/api/v1/me/faces/${id}`, {method: 'DELETE', signal})
  },
  faceLogin(file, signal) {
    const form = new FormData()
    form.append('image', file)
    return request('/api/v1/auth/face-login', {method: 'POST', body: form, signal})
  },
  faceLoginLiveness(form, signal) {
    return request('/api/v1/auth/face-login', {method: 'POST', body: form, signal})
  },
}

export const httpsApi = {
  settings(signal) {
    return request('/api/v1/https/settings', {signal, cache: 'no-store'})
  },
  apply(config, signal) {
    return request('/api/v1/https/settings', {method: 'PUT', body: JSON.stringify(config), signal})
  },
  info(signal) {
    return request('/api/v1/auth/https', {signal, cache: 'no-store'})
  },
  qr(url) {
    return `/api/v1/https/qr${queryString({url})}`
  },
}

export const cameraApi = {
  settings(source = '', signal) {
    return request(`/api/v1/camera/settings${queryString({source})}`, {signal, cache: 'no-store'})
  },
  apply(config, signal) {
    return request('/api/v1/camera/settings', {method: 'PUT', body: JSON.stringify(config), signal})
  },
  async frame(signal) {
    const response = await fetch('/api/v1/camera/frame', {signal, cache: 'no-store'})
    if (!response.ok) throw new Error('服务端摄像头暂时不可用，请检查采集设置和设备连接')
    return response.blob()
  },
}

export const guardApi = {
  status(signal) {
    return request('/api/v1/guard/status', {signal, cache: 'no-store'})
  },
  async frame(analysisID, signal) {
    const path = `/api/v1/guard/frame${queryString({analysis_id: analysisID})}`
    const response = await fetch(path, {signal, cache: 'no-store'})
    if (!response.ok) throw new Error('未取得对应画面')
    return response.blob()
  },
  sources(signal) {
    return request('/api/v1/guard/sources', {signal, cache: 'no-store'})
  },
  locked(signal) {
    return request('/api/v1/guard/locked', {signal, cache: 'no-store'})
  },
  updateConfiguration(body) {
    return request('/api/v1/guard/configuration', {method: 'PUT', body: JSON.stringify(body)})
  },
  lock() {
    return request('/api/v1/guard/lock', {method: 'POST'})
  },
  wake() {
    return request('/api/v1/guard/wake', {method: 'POST'})
  },
  listEvents(params) {
    return request(`/api/v1/guard/events${queryString(params)}`)
  },
}

export const fleetApi = {
  configuration(signal) {
    return request('/api/v1/fleet/configuration', {signal, cache: 'no-store'})
  },
  updateConfiguration(body) {
    return request('/api/v1/fleet/configuration', {method: 'PUT', body: JSON.stringify(body)})
  },
}

export const authApi = {
  cameraStatus(signal) {
    return request('/api/v1/auth/camera', {signal, cache: 'no-store'})
  },
  serverFaceLogin(signal) {
    return request('/api/v1/auth/face-login/capture', {method: 'POST', signal})
  },
}

export const modelsApi = {
  status(signal) {
    return request('/api/v1/models/status', {signal, cache: 'no-store'})
  },
}
