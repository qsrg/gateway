<template>
  <el-container style="height: 100vh">
    <el-aside width="200px" style="background: #001529">
      <div style="color: #fff; padding: 20px; font-size: 18px; font-weight: 600">Gateway 控制台</div>
      <el-menu
        :default-active="$route.path"
        router
        background-color="#001529"
        text-color="#ffffffb3"
        active-text-color="#409eff"
        style="border-right: none"
      >
        <el-menu-item v-for="item in menu" :key="item.path" :index="item.path">
          {{ item.title }}
        </el-menu-item>
      </el-menu>
    </el-aside>
    <el-container>
      <el-header style="display: flex; align-items: center; justify-content: space-between; border-bottom: 1px solid #eee">
        <span style="font-size: 16px; font-weight: 600">{{ $route.meta.title }}</span>
        <el-tag size="small" type="info">实例：{{ instance }}</el-tag>
      </el-header>
      <el-main>
        <router-view />
      </el-main>
    </el-container>
  </el-container>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { api } from './api'

const instance = ref('...')
const menu = [
  { path: '/status', title: '实例状态' },
  { path: '/servers', title: 'MCP 注册表' },
  { path: '/routes', title: '路由表' },
  { path: '/api-services', title: 'API 服务' },
  { path: '/sessions', title: '会话' },
  { path: '/calls', title: '调用信息' },
  { path: '/audits', title: '审计' },
  { path: '/logs', title: '日志' },
]

onMounted(async () => {
  try {
    const s = await api.status()
    instance.value = s.instance
  } catch {
    instance.value = '未知'
  }
})
</script>
