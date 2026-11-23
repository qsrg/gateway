<template>
  <div>
    <el-form inline style="margin-bottom: 8px">
      <el-form-item label="动作">
        <el-select v-model="filters.action" clearable placeholder="全部" style="width: 200px">
          <el-option v-for="a in actions" :key="a" :label="a" :value="a" />
        </el-select>
      </el-form-item>
      <el-form-item label="状态">
        <el-select v-model="filters.status" clearable placeholder="全部" style="width: 110px">
          <el-option label="成功" value="ok" />
          <el-option label="失败" value="error" />
        </el-select>
      </el-form-item>
      <el-form-item>
        <el-button type="primary" @click="search">查询</el-button>
      </el-form-item>
    </el-form>
    <el-text v-if="noStorage" type="warning">未配置 MySQL（mysqlDSN 为空），审计不可用</el-text>
    <template v-else>
      <el-table :data="page.items" border stripe v-loading="loading" size="small">
        <el-table-column label="时间" width="170">
          <template #default="{ row }">{{ fmt(row.CreatedAt) }}</template>
        </el-table-column>
        <el-table-column prop="Action" label="动作" width="170" />
        <el-table-column prop="Target" label="目标" min-width="150" show-overflow-tooltip />
        <el-table-column prop="Instance" label="实例" width="170" show-overflow-tooltip />
        <el-table-column prop="SourceIP" label="来源 IP" width="120" />
        <el-table-column label="结果" width="80">
          <template #default="{ row }">
            <el-tag :type="row.OK ? 'success' : 'danger'" size="small">{{ row.OK ? '成功' : '失败' }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="Detail" label="详情" min-width="140" show-overflow-tooltip />
        <el-table-column prop="Error" label="错误" min-width="140" show-overflow-tooltip />
      </el-table>
      <el-pagination
        style="margin-top: 12px"
        layout="total, prev, pager, next"
        :total="page.total"
        v-model:current-page="filters.page"
        :page-size="filters.pageSize"
        @current-change="load"
      />
    </template>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { api } from '../api'

const actions = ['register', 'deregister', 'heartbeat_recover', 'routes_reload', 'session_kick']
const filters = ref({ action: '', status: '', page: 1, pageSize: 50 })
const page = ref({ items: [], total: 0 })
const loading = ref(false)
const noStorage = ref(false)
const fmt = (v) => new Date(v).toLocaleString()

const load = async () => {
  loading.value = true
  try {
    page.value = await api.audits(filters.value)
    noStorage.value = false
  } catch (e) {
    if (e.message.includes('not configured')) noStorage.value = true
  } finally {
    loading.value = false
  }
}
const search = () => { filters.value.page = 1; load() }
onMounted(load)
</script>
