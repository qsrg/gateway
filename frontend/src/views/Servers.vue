<template>
  <div>
    <div style="margin-bottom: 12px; display: flex; gap: 8px">
      <el-button type="primary" @click="dialogVisible = true">注册 MCP Server</el-button>
      <el-button @click="load">刷新</el-button>
      <el-text type="info" size="small" style="align-self: center">存活 = etcd 注册存在（心跳续约中）；数据为集群级（etcd）</el-text>
    </div>
    <el-table :data="servers" border stripe v-loading="loading">
      <el-table-column prop="name" label="名称" width="180" />
      <el-table-column prop="url" label="上游 URL" />
      <el-table-column label="最近心跳" width="200">
        <template #default="{ row }">{{ row.lastSeen ? fmt(row.lastSeen) : '—' }}</template>
      </el-table-column>
      <el-table-column label="上游鉴权头" width="120">
        <template #default="{ row }">
          <el-tag v-if="row.authHeaders" size="small">{{ Object.keys(row.authHeaders).length }} 个</el-tag>
          <span v-else>无</span>
        </template>
      </el-table-column>
      <el-table-column label="操作" width="200">
        <template #default="{ row }">
          <el-button size="small" @click="showTools(row)">工具列表</el-button>
          <el-popconfirm :title="`确认注销 ${row.name}？`" @confirm="remove(row)">
            <template #reference>
              <el-button size="small" type="danger">注销</el-button>
            </template>
          </el-popconfirm>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="dialogVisible" title="注册 MCP Server" width="520px">
      <el-form label-width="110px">
        <el-form-item label="名称" required>
          <el-input v-model="form.name" placeholder="如 demo1（字母数字-_，不含 __）" />
        </el-form-item>
        <el-form-item label="上游 URL" required>
          <el-input v-model="form.url" placeholder="http://127.0.0.1:19101" />
        </el-form-item>
        <el-form-item label="鉴权头 JSON">
          <el-input v-model="form.headersText" type="textarea" :rows="3"
            placeholder='可选，如 {"Authorization":"Bearer xxx"}' />
        </el-form-item>
      </el-form>
      <template #footer>
        <el-button @click="dialogVisible = false">取消</el-button>
        <el-button type="primary" :loading="submitting" @click="submit">注册</el-button>
      </template>
    </el-dialog>

    <el-drawer v-model="toolsVisible" :title="`${toolsServer} 的工具`" size="480px">
      <el-table :data="tools" border v-loading="toolsLoading">
        <el-table-column prop="name" label="工具名" width="180" />
        <el-table-column prop="description" label="描述" />
      </el-table>
    </el-drawer>
  </div>
</template>

<script setup>
import { ref, onMounted } from 'vue'
import { ElMessage } from 'element-plus'
import { api } from '../api'

const servers = ref([])
const loading = ref(false)
const dialogVisible = ref(false)
const submitting = ref(false)
const form = ref({ name: '', url: '', headersText: '' })
const toolsVisible = ref(false)
const toolsLoading = ref(false)
const tools = ref([])
const toolsServer = ref('')

const fmt = (v) => new Date(v).toLocaleString()

const load = async () => {
  loading.value = true
  try {
    servers.value = await api.servers()
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    loading.value = false
  }
}

const submit = async () => {
  submitting.value = true
  try {
    const info = { name: form.value.name, url: form.value.url }
    if (form.value.headersText.trim()) {
      info.authHeaders = JSON.parse(form.value.headersText)
    }
    await api.register(info)
    ElMessage.success(`已注册 ${info.name}`)
    dialogVisible.value = false
    form.value = { name: '', url: '', headersText: '' }
    await load()
  } catch (e) {
    ElMessage.error(e.message)
  } finally {
    submitting.value = false
  }
}

const remove = async (row) => {
  try {
    await api.deregister(row.name)
    ElMessage.success(`已注销 ${row.name}`)
    await load()
  } catch (e) {
    ElMessage.error(e.message)
  }
}

const showTools = async (row) => {
  toolsServer.value = row.name
  toolsVisible.value = true
  toolsLoading.value = true
  try {
    tools.value = await api.serverTools(row.name)
  } catch (e) {
    ElMessage.error(e.message)
    tools.value = []
  } finally {
    toolsLoading.value = false
  }
}

onMounted(load)
</script>
