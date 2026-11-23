<template>
  <div>
    <el-card>
      <template #header>
        <div style="display: flex; justify-content: space-between; align-items: center">
          <span>实例状态</span>
          <el-button size="small" @click="load">刷新</el-button>
        </div>
      </template>
      <el-descriptions v-if="s" :column="2" border>
        <el-descriptions-item label="实例标识">{{ s.instance }}</el-descriptions-item>
        <el-descriptions-item label="版本">{{ s.version }}</el-descriptions-item>
        <el-descriptions-item label="启动时间">{{ fmt(s.startedAt) }}</el-descriptions-item>
        <el-descriptions-item label="运行时长">{{ uptime }}</el-descriptions-item>
        <el-descriptions-item label="注册 MCP Server 数">{{ s.servers }}</el-descriptions-item>
        <el-descriptions-item label="活跃会话数">{{ s.sessions }}</el-descriptions-item>
        <el-descriptions-item label="丢弃的调用记录数">
          <el-tag :type="s.droppedCalls > 0 ? 'danger' : 'success'" size="small">{{ s.droppedCalls }}</el-tag>
        </el-descriptions-item>
        <el-descriptions-item label="MySQL 写入失败次数">
          <el-tag :type="s.flushFailures > 0 ? 'danger' : 'success'" size="small">{{ s.flushFailures }}</el-tag>
        </el-descriptions-item>
        <el-descriptions-item v-if="s.lastFlushError" label="最近写入错误" :span="2">
          <el-text type="danger" size="small">{{ s.lastFlushError }}</el-text>
        </el-descriptions-item>
      </el-descriptions>
      <el-alert v-else type="info" :closable="false" title="加载中…" />
    </el-card>
  </div>
</template>

<script setup>
import { ref, computed, onMounted } from 'vue'
import { api } from '../api'

const s = ref(null)
const uptime = computed(() => {
  if (!s.value) return ''
  const sec = s.value.uptimeSec
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  return `${h}h ${m}m ${sec % 60}s`
})
const fmt = (v) => (v ? new Date(v).toLocaleString() : '')
const load = async () => { s.value = await api.status() }
onMounted(load)
</script>
