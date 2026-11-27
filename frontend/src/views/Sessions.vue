<template>
  <div>
    <div style="margin-bottom: 12px; display: flex; gap: 8px; align-items: center">
      <el-button @click="load">刷新</el-button>
      <el-text type="info" size="small">全局目录（etcd）：展示所有网关实例的活跃会话；目录只含元数据</el-text>
    </div>
    <el-table :data="sessions" border stripe>
      <el-table-column label="会话 ID" width="280">
        <template #default="{ row }">
          <el-text size="small" style="font-family: monospace">{{ row.id.slice(0, 16) }}…</el-text>
        </template>
      </el-table-column>
      <el-table-column label="端点" width="160">
        <template #default="{ row }">
          <el-tag size="small" :type="row.scope ? 'warning' : 'success'">
            {{ row.scope ? `/mcp/${row.scope}` : '/mcp（聚合）' }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column prop="ownerInstance" label="Owner 网关" width="190" show-overflow-tooltip />
      <el-table-column label="创建时间" width="200">
        <template #default="{ row }">{{ fmt(row.createdAt) }}</template>
      </el-table-column>
      <el-table-column label="最近活跃" width="200">
        <template #default="{ row }">{{ fmt(row.lastActive) }}</template>
      </el-table-column>
      <el-table-column prop="upstreams" label="上游会话数" width="110" />
      <el-table-column label="操作">
        <template #default="{ row }">
          <el-popconfirm title="确认关闭该会话（含全部上游会话）？" @confirm="kick(row)">
            <template #reference>
              <el-button size="small" type="danger">踢会话</el-button>
            </template>
          </el-popconfirm>
        </template>
      </el-table-column>
    </el-table>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { ElMessage } from 'element-plus'
import { api } from '../api'

const sessions = ref([])
const fmt = (v) => new Date(v).toLocaleString()
const load = async () => { sessions.value = await api.sessions() }
const kick = async (row) => {
  try {
    await api.kickSession(row.id)
    ElMessage.success('会话已关闭')
    await load()
  } catch (e) {
    ElMessage.error(e.message)
  }
}
onMounted(load)
</script>
