<template>
  <div>
    <div style="margin-bottom: 12px; display: flex; gap: 8px; align-items: center">
      <el-button @click="load">刷新</el-button>
      <el-text type="info" size="small">
        集群级（etcd）：服务注册后自动获得 /api/&lt;服务ID&gt;/** 路由，无需逐服务配置
      </el-text>
    </div>
    <el-table :data="services" border stripe v-loading="loading" row-key="id">
      <el-table-column type="expand">
        <template #default="{ row }">
          <el-table :data="row.instances" border size="small" style="margin: 8px 24px; width: calc(100% - 48px)">
            <el-table-column prop="address" label="实例地址" min-width="180" />
            <el-table-column prop="id" label="实例 ID（lease）" min-width="180" />
            <el-table-column label="最近注册/变更" width="200">
              <template #default="{ row: inst }">{{ fmt(inst.lastSeen) }}</template>
            </el-table-column>
          </el-table>
          <el-text v-if="!row.instances.length" type="warning" style="margin-left: 24px">
            当前无注册实例，请求将返回 503
          </el-text>
        </template>
      </el-table-column>
      <el-table-column prop="id" label="服务 ID" width="220" />
      <el-table-column label="可用实例" width="110">
        <template #default="{ row }">
          <el-tag :type="row.instances.length ? 'success' : 'danger'" size="small">
            {{ row.instances.length }}
          </el-tag>
        </template>
      </el-table-column>
      <el-table-column label="引用路由">
        <template #default="{ row }">
          <div v-for="route in row.routes" :key="route">{{ route }}</div>
        </template>
      </el-table-column>
    </el-table>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { ElMessage } from 'element-plus'
import { api } from '../api'

const services = ref([])
const loading = ref(false)
const fmt = (v) => (v ? new Date(v).toLocaleString() : '—')
const load = async () => {
  loading.value = true
  try {
    services.value = await api.apiServices()
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    loading.value = false
  }
}
onMounted(load)
</script>
