<template>
  <div>
    <el-form inline style="margin-bottom: 8px">
      <el-form-item label="面">
        <el-select v-model="filters.plane" clearable placeholder="全部" style="width: 110px">
          <el-option label="MCP" value="mcp" />
          <el-option label="API" value="api" />
        </el-select>
      </el-form-item>
      <el-form-item label="目标前缀">
        <el-input v-model="filters.target" placeholder="demo1__ 或 /api/" style="width: 180px" clearable />
      </el-form-item>
      <el-form-item label="状态">
        <el-select v-model="filters.status" clearable placeholder="全部" style="width: 110px">
          <el-option label="成功" value="ok" />
          <el-option label="失败" value="error" />
        </el-select>
      </el-form-item>
      <el-form-item label="实例">
        <el-input v-model="filters.instance" placeholder="host:port" style="width: 160px" clearable />
      </el-form-item>
      <el-form-item>
        <el-button type="primary" @click="search">查询</el-button>
      </el-form-item>
    </el-form>
    <el-text v-if="noStorage" type="warning">未配置 MySQL（mysqlDSN 为空），调用信息不可用</el-text>
    <template v-else>
      <el-table :data="page.items" border stripe v-loading="loading" size="small">
        <el-table-column label="时间" width="170">
          <template #default="{ row }">{{ fmt(row.CreatedAt) }}</template>
        </el-table-column>
        <el-table-column prop="Plane" label="面" width="70" />
        <el-table-column prop="Instance" label="实例" width="170" show-overflow-tooltip />
        <el-table-column prop="Target" label="目标" min-width="200" show-overflow-tooltip />
        <el-table-column prop="UpstreamInstance" label="上游实例" width="150" show-overflow-tooltip>
          <template #default="{ row }">{{ row.UpstreamInstance || '—' }}</template>
        </el-table-column>
        <el-table-column prop="SourceIP" label="来源 IP" width="120" />
        <el-table-column label="耗时" width="90">
          <template #default="{ row }">{{ row.DurationMS }}ms</template>
        </el-table-column>
        <el-table-column label="尝试" width="70">
          <template #default="{ row }">
            <el-tag v-if="row.Attempts > 1" type="warning" size="small">{{ row.Attempts }}</el-tag>
            <span v-else>{{ row.Attempts || '—' }}</span>
          </template>
        </el-table-column>
        <el-table-column label="结果" width="80">
          <template #default="{ row }">
            <el-tag :type="row.OK ? 'success' : 'danger'" size="small">{{ row.OK ? '成功' : '失败' }}</el-tag>
          </template>
        </el-table-column>
        <el-table-column prop="Error" label="错误" min-width="160" show-overflow-tooltip />
      </el-table>
      <el-pagination
        style="margin-top: 12px"
        layout="total, prev, pager, next, sizes"
        :total="page.total"
        v-model:current-page="filters.page"
        v-model:page-size="filters.pageSize"
        :page-sizes="[20, 50, 100]"
        @current-change="load"
        @size-change="load"
      />
    </template>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { api } from '../api'

const filters = ref({ plane: '', target: '', status: '', instance: '', page: 1, pageSize: 20 })
const page = ref({ items: [], total: 0 })
const loading = ref(false)
const noStorage = ref(false)
const fmt = (v) => new Date(v).toLocaleString()

const load = async () => {
  loading.value = true
  try {
    page.value = await api.calls(filters.value)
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
