<template>
  <div>
    <div style="margin-bottom: 12px; display: flex; gap: 8px">
      <el-button type="primary" @click="dialogVisible = true">注册 MCP 实例</el-button>
      <el-button @click="load">刷新</el-button>
      <el-text type="info" size="small" style="align-self: center">
        集群级（etcd）：一个 MCP 服务可包含多个实例，每实例独立 lease 与心跳
      </el-text>
    </div>
    <el-table :data="servers" border stripe v-loading="loading" row-key="name">
      <el-table-column type="expand">
        <template #default="{ row }">
          <el-table :data="row.instances" border size="small" style="margin: 8px 24px; width: calc(100% - 48px)">
            <el-table-column prop="instanceId" label="实例 ID" width="180" />
            <el-table-column prop="url" label="上游 URL" min-width="220" />
            <el-table-column label="最近心跳/注册" width="200">
              <template #default="{ row: inst }">{{ inst.lastSeen ? fmt(inst.lastSeen) : '—' }}</template>
            </el-table-column>
            <el-table-column label="鉴权头" width="90">
              <template #default="{ row: inst }">{{ inst.authHeaders ? Object.keys(inst.authHeaders).length : 0 }} 个</template>
            </el-table-column>
            <el-table-column label="操作" width="110">
              <template #default="{ row: inst }">
                <el-popconfirm title="仅注销该实例？" @confirm="removeInstance(row.name, inst.instanceId)">
                  <template #reference><el-button size="small" type="danger">注销实例</el-button></template>
                </el-popconfirm>
              </template>
            </el-table-column>
          </el-table>
        </template>
      </el-table-column>
      <el-table-column prop="name" label="MCP 服务" width="220" />
      <el-table-column label="实例数" width="100">
        <template #default="{ row }"><el-tag size="small">{{ row.instances.length }}</el-tag></template>
      </el-table-column>
      <el-table-column label="操作">
        <template #default="{ row }">
          <el-button size="small" @click="showTools(row)">工具列表</el-button>
          <el-popconfirm :title="`确认注销 ${row.name} 的全部实例？`" @confirm="removeService(row)">
            <template #reference><el-button size="small" type="danger">注销服务</el-button></template>
          </el-popconfirm>
        </template>
      </el-table-column>
    </el-table>

    <el-dialog v-model="dialogVisible" title="注册 MCP 实例" width="520px">
      <el-form label-width="110px">
        <el-form-item label="服务名" required>
          <el-input v-model="form.name" placeholder="如 demo1（字母数字-_，不含 __）" />
        </el-form-item>
        <el-form-item label="实例 ID" required>
          <el-input v-model="form.instanceId" placeholder="如 vm-a-9101（同服务内唯一）" />
        </el-form-item>
        <el-form-item label="上游 URL" required>
          <el-input v-model="form.url" placeholder="http://127.0.0.1:19101" />
        </el-form-item>
        <el-form-item label="鉴权头 JSON">
          <el-input v-model="form.headersText" type="textarea" :rows="3" placeholder='可选，如 {"Authorization":"Bearer xxx"}' />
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
const emptyForm = () => ({ name: '', instanceId: '', url: '', headersText: '' })
const form = ref(emptyForm())
const toolsVisible = ref(false)
const toolsLoading = ref(false)
const tools = ref([])
const toolsServer = ref('')
const fmt = (v) => new Date(v).toLocaleString()

const load = async () => {
  loading.value = true
  try { servers.value = await api.servers() } catch (e) { ElMessage.error(e.message) } finally { loading.value = false }
}
const submit = async () => {
  submitting.value = true
  try {
    const info = { name: form.value.name, instanceId: form.value.instanceId, url: form.value.url }
    if (form.value.headersText.trim()) info.authHeaders = JSON.parse(form.value.headersText)
    await api.register(info)
    ElMessage.success(`已注册 ${info.name}/${info.instanceId}`)
    dialogVisible.value = false
    form.value = emptyForm()
    await load()
  } catch (e) { ElMessage.error(e.message) } finally { submitting.value = false }
}
const removeService = async (row) => {
  try { await api.deregister(row.name); ElMessage.success(`已注销 ${row.name} 全部实例`); await load() } catch (e) { ElMessage.error(e.message) }
}
const removeInstance = async (name, id) => {
  try { await api.deregisterInstance(name, id); ElMessage.success(`已注销 ${name}/${id}`); await load() } catch (e) { ElMessage.error(e.message) }
}
const showTools = async (row) => {
  toolsServer.value = row.name
  toolsVisible.value = true
  toolsLoading.value = true
  try { tools.value = await api.serverTools(row.name) } catch (e) { ElMessage.error(e.message); tools.value = [] } finally { toolsLoading.value = false }
}
onMounted(load)
</script>
