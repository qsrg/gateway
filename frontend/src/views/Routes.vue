<template>
  <div>
    <div style="margin-bottom: 12px; display: flex; gap: 8px; align-items: center">
      <el-button @click="load">刷新</el-button>
      <el-text type="info" size="small">只读视图（实例级）：路由编辑走 routes.yaml + Git，2s 内热加载</el-text>
    </div>
    <el-table :data="status.routes" border stripe>
      <el-table-column prop="prefix" label="路径前缀" width="220" />
      <el-table-column label="去前缀" width="90">
        <template #default="{ row }">
          <el-tag :type="row.stripPrefix ? 'success' : 'info'" size="small">{{ row.stripPrefix ? '是' : '否' }}</el-tag>
        </template>
      </el-table-column>
      <el-table-column label="上游（服务发现或静态轮询）">
        <template #default="{ row }">
          <el-tag v-if="row.service" size="small" type="success">服务：{{ row.service }}</el-tag>
          <div v-for="u in row.upstreams" :key="u">{{ u }}</div>
        </template>
      </el-table-column>
    </el-table>
    <el-descriptions v-if="status.file" style="margin-top: 16px" :column="1" border>
      <el-descriptions-item label="配置文件">{{ status.file }}</el-descriptions-item>
      <el-descriptions-item label="文件修改时间">{{ fmt(status.modTime) }}</el-descriptions-item>
      <el-descriptions-item label="最近加载时间">{{ fmt(status.loadedAt) }}</el-descriptions-item>
    </el-descriptions>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { api } from '../api'

const status = ref({ routes: [] })
const fmt = (v) => (v ? new Date(v).toLocaleString() : '—')
const load = async () => { status.value = await api.routes() }
onMounted(load)
</script>
