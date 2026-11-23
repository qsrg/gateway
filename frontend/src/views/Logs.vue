<template>
  <div>
    <el-form inline style="margin-bottom: 8px">
      <el-form-item label="文件">
        <el-select v-model="params.file" style="width: 130px" @change="load">
          <el-option v-for="f in ['access', 'error', 'severe', 'slow', 'stat']" :key="f" :label="f + '.log'" :value="f" />
        </el-select>
      </el-form-item>
      <el-form-item label="级别">
        <el-select v-model="params.level" clearable placeholder="全部" style="width: 120px" @change="load">
          <el-option v-for="l in ['info', 'error', 'severe', 'slow', 'stat']" :key="l" :label="l" :value="l" />
        </el-select>
      </el-form-item>
      <el-form-item label="行数">
        <el-input-number v-model="params.lines" :min="10" :max="2000" :step="50" style="width: 140px" />
      </el-form-item>
      <el-form-item>
        <el-button type="primary" @click="load">刷新</el-button>
      </el-form-item>
    </el-form>
    <el-text type="info" size="small" style="display: block; margin-bottom: 8px">
      实例级：当前实例日志文件的 tail（最后 {{ params.lines }} 行）
    </el-text>
    <pre class="log-view">{{ text }}</pre>
  </div>
</template>

<script setup>
import { ref, computed, onMounted } from 'vue'
import { api } from '../api'

const params = ref({ file: 'access', level: '', lines: 200 })
const lines = ref([])
const text = computed(() => (lines.value.length ? lines.value.join('\n') : '（无日志）'))
const load = async () => {
  try {
    const data = await api.logs(params.value)
    lines.value = data.lines || []
  } catch (e) {
    lines.value = [e.message]
  }
}
onMounted(load)
</script>

<style scoped>
.log-view {
  background: #0d1117;
  color: #c9d1d9;
  padding: 12px;
  border-radius: 6px;
  font-size: 12px;
  line-height: 1.6;
  overflow: auto;
  max-height: 70vh;
  white-space: pre-wrap;
  word-break: break-all;
}
</style>
