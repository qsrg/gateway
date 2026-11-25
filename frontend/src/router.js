import { createRouter, createWebHistory } from 'vue-router'

const routes = [
  { path: '/', redirect: '/status' },
  { path: '/status', component: () => import('./views/Status.vue'), meta: { title: '实例状态' } },
  { path: '/servers', component: () => import('./views/Servers.vue'), meta: { title: 'MCP 注册表' } },
  { path: '/routes', component: () => import('./views/Routes.vue'), meta: { title: '路由表' } },
  { path: '/api-services', component: () => import('./views/APIServices.vue'), meta: { title: 'API 服务' } },
  { path: '/sessions', component: () => import('./views/Sessions.vue'), meta: { title: '会话' } },
  { path: '/calls', component: () => import('./views/Calls.vue'), meta: { title: '调用信息' } },
  { path: '/audits', component: () => import('./views/Audits.vue'), meta: { title: '审计' } },
  { path: '/logs', component: () => import('./views/Logs.vue'), meta: { title: '日志' } },
]

export default createRouter({
  history: createWebHistory('/_console/'),
  routes,
})
