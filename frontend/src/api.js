const base = '/_console/api'

function clean(obj) {
  const out = {}
  for (const [k, v] of Object.entries(obj || {})) {
    if (v !== '' && v !== null && v !== undefined) out[k] = v
  }
  return out
}

async function request(path, options = {}) {
  const resp = await fetch(base + path, {
    headers: { 'Content-Type': 'application/json' },
    ...options,
  })
  const data = await resp.json().catch(() => ({}))
  if (!resp.ok) throw new Error(data.error || `HTTP ${resp.status}`)
  return data
}

export const api = {
  status: () => request('/status'),
  servers: () => request('/servers'),
  serverTools: (name) => request(`/servers/${encodeURIComponent(name)}/tools`),
  register: (info) => request('/servers', { method: 'POST', body: JSON.stringify(info) }),
  deregister: (name) => request(`/servers/${encodeURIComponent(name)}`, { method: 'DELETE' }),
  deregisterInstance: (name, id) => request(`/servers/${encodeURIComponent(name)}/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  sessions: () => request('/sessions'),
  kickSession: (id) => request(`/sessions/${id}`, {
    method: 'DELETE',
    headers: { 'Content-Type': 'application/json', 'Mcp-Session-Id': id },
  }),
  routes: () => request('/routes'),
  apiServices: () => request('/api-services'),
  calls: (params) => request('/calls?' + new URLSearchParams(clean(params))),
  audits: (params) => request('/audits?' + new URLSearchParams(clean(params))),
  logs: (params) => request('/logs?' + new URLSearchParams(clean(params))),
}
