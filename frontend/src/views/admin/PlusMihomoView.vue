<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  activatePlusMihomoSource,
  createPlusMihomoSource,
  listPlusMihomoNodes,
  listPlusMihomoMeasurements,
  measurePlusMihomoNode,
  generatePlusMihomoRuntimeConfig,
  publishPlusMihomoRuntimeConfig,
  createPlusMihomoRuntimeRule,
  listPlusMihomoRuntimeRules,
  listPlusMihomoAccountRoutes,
  setPlusMihomoAccountRoute,
  deletePlusMihomoAccountRoute,
  updatePlusMihomoRuntimeRule,
  deletePlusMihomoRuntimeRule,
  getPlusMihomoPolicyGroup,
  selectPlusMihomoPolicyNode,
  type PlusMihomoRuntimeRule,
  type PlusMihomoAccountRoute,
  listPlusMihomoRules,
  listPlusMihomoSnapshots,
  listPlusMihomoSources,
  refreshPlusMihomoSource,
  revealPlusMihomoSource,
  type PlusMihomoNode,
  type PlusMihomoMeasurement,
  type PlusMihomoRule,
  type PlusMihomoSnapshot,
  type PlusMihomoSource,
  type PlusMihomoPolicyGroup,
} from '@/api/plusMihomo'
import { list as listAccounts } from '@/api/admin/accounts'
import type { AccountListItem } from '@/types'
import { useAppStore } from '@/stores/app'

const { t } = useI18n()
const appStore = useAppStore()
const loading = ref(false)
const saving = ref(false)
const sources = ref<PlusMihomoSource[]>([])
const selectedSource = ref<number | null>(null)
const snapshots = ref<PlusMihomoSnapshot[]>([])
const nodes = ref<PlusMihomoNode[]>([])
const rules = ref<PlusMihomoRule[]>([])
const measurements = ref<PlusMihomoMeasurement[]>([])
const countryFilter = ref('')
const runtimeRules = ref<PlusMihomoRuntimeRule[]>([])
const accountRoutes = ref<PlusMihomoAccountRoute[]>([])
const accounts = ref<AccountListItem[]>([])
const policyGroup = ref<PlusMihomoPolicyGroup>({ name: 'AI', now: '', all: [] })
const selectedPolicyNode = ref('')
const ruleForm = ref({ name: '', provider: '', pattern: '', target_group: 'AI', priority: 100 })
const routeForm = ref({ account_id: '', node_id: '', notes: '' })
const visibleNodes = computed(() => {
  const code = countryFilter.value.trim().toUpperCase()
  if (!code) return nodes.value
  const matched = new Set(measurements.value.filter((item) => item.country_code === code).map((item) => item.node_id))
  return nodes.value.filter((node) => matched.has(node.id))
})
const revealedURL = ref<string | null>(null)
const form = ref({ name: '', url: '' })

function messageOf(error: unknown): string {
  return error && typeof error === 'object' && 'message' in error ? String((error as { message: unknown }).message) : t('plusMihomo.failed')
}

async function loadSources() {
  loading.value = true
  try {
    sources.value = await listPlusMihomoSources()
    if (selectedSource.value && sources.value.some((item) => item.id === selectedSource.value)) {
      await loadSnapshots(selectedSource.value)
    }
  } catch (error) {
    appStore.showError(messageOf(error))
  } finally {
    loading.value = false
  }
}

async function loadSnapshots(sourceID: number) {
  selectedSource.value = sourceID
  snapshots.value = await listPlusMihomoSnapshots(sourceID)
  nodes.value = []
  rules.value = []
  measurements.value = []
}

async function createSource() {
  if (!form.value.name.trim() || !form.value.url.trim()) return
  saving.value = true
  try {
    await createPlusMihomoSource(form.value.name.trim(), form.value.url.trim())
    form.value = { name: '', url: '' }
    appStore.showSuccess(t('plusMihomo.created'))
    await loadSources()
  } catch (error) {
    appStore.showError(messageOf(error))
  } finally {
    saving.value = false
  }
}

async function refreshSource(source: PlusMihomoSource) {
  saving.value = true
  try {
    await refreshPlusMihomoSource(source.id)
    appStore.showSuccess(t('plusMihomo.refreshed'))
    await loadSources()
    await loadSnapshots(source.id)
  } catch (error) {
    appStore.showError(messageOf(error))
  } finally {
    saving.value = false
  }
}

async function activateSource(source: PlusMihomoSource) {
  try {
    await activatePlusMihomoSource(source.id)
    appStore.showSuccess(t('plusMihomo.activated'))
    await loadSources()
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function revealSource(source: PlusMihomoSource) {
  try {
    const result = await revealPlusMihomoSource(source.id)
    revealedURL.value = result.url
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function loadSnapshotData(snapshot: PlusMihomoSnapshot) {
  try {
    const [snapshotNodes, snapshotRules, latestMeasurements] = await Promise.all([
      listPlusMihomoNodes(snapshot.id),
      listPlusMihomoRules(snapshot.id),
      listPlusMihomoMeasurements(countryFilter.value),
    ])
    nodes.value = snapshotNodes
    rules.value = snapshotRules
    measurements.value = latestMeasurements
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

function measurementFor(nodeID: number) {
  return measurements.value.find((item) => item.node_id === nodeID)
}

async function measureNode(node: PlusMihomoNode) {
  try {
    const result = await measurePlusMihomoNode(node.id)
    measurements.value = [result, ...measurements.value.filter((item) => item.node_id !== node.id)]
    appStore.showSuccess(t('plusMihomo.measured'))
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function generateConfig() {
  try {
    await generatePlusMihomoRuntimeConfig()
    appStore.showSuccess(t('plusMihomo.configGenerated'))
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function publishConfig() {
  try {
    await publishPlusMihomoRuntimeConfig()
    appStore.showSuccess(t('plusMihomo.configPublished'))
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

function formatTime(value?: string | null) {
  return value ? new Date(value).toLocaleString() : t('plusMihomo.never')
}

async function loadPlusMetadata() {
  try {
    const [rulesResult, routesResult, accountsResult] = await Promise.all([
      listPlusMihomoRuntimeRules(),
      listPlusMihomoAccountRoutes(),
      listAccounts(1, 100, { status: 'active' }),
    ])
    runtimeRules.value = rulesResult
    accountRoutes.value = routesResult
    accounts.value = accountsResult.items
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function loadPolicyGroup() {
  try {
    policyGroup.value = await getPlusMihomoPolicyGroup('AI')
    selectedPolicyNode.value = policyGroup.value.now || ''
  } catch {
    // The control API may intentionally be disabled in local development.
  }
}

async function selectPolicyNode() {
  if (!selectedPolicyNode.value) return
  try {
    await selectPlusMihomoPolicyNode('AI', selectedPolicyNode.value)
    await loadPolicyGroup()
    appStore.showSuccess(t('plusMihomo.policySelected'))
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function toggleRule(rule: PlusMihomoRuntimeRule) {
  try {
    await updatePlusMihomoRuntimeRule(rule.id, { enabled: !rule.enabled })
    runtimeRules.value = await listPlusMihomoRuntimeRules()
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function removeRule(rule: PlusMihomoRuntimeRule) {
  if (!window.confirm(`${t('plusMihomo.deleteRule')} ${rule.name}?`)) return
  try {
    await deletePlusMihomoRuntimeRule(rule.id)
    runtimeRules.value = await listPlusMihomoRuntimeRules()
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function createRule() {
  if (!ruleForm.value.name.trim() || !ruleForm.value.provider.trim() || !ruleForm.value.pattern.trim()) return
  try {
    await createPlusMihomoRuntimeRule({ ...ruleForm.value })
    ruleForm.value = { name: '', provider: '', pattern: '', target_group: 'AI', priority: 100 }
    runtimeRules.value = await listPlusMihomoRuntimeRules()
    appStore.showSuccess(t('plusMihomo.ruleCreated'))
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function saveRoute() {
  const accountID = Number(routeForm.value.account_id)
  const nodeID = Number(routeForm.value.node_id)
  if (!accountID || !nodeID) return
  try {
    await setPlusMihomoAccountRoute({ account_id: accountID, node_id: nodeID, enabled: true, notes: routeForm.value.notes })
    routeForm.value = { account_id: '', node_id: '', notes: '' }
    accountRoutes.value = await listPlusMihomoAccountRoutes()
    appStore.showSuccess(t('plusMihomo.routeSaved'))
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

async function removeRoute(route: PlusMihomoAccountRoute) {
  if (!window.confirm(`${t('plusMihomo.deleteRoute')} #${route.account_id}?`)) return
  try {
    await deletePlusMihomoAccountRoute(route.account_id)
    accountRoutes.value = await listPlusMihomoAccountRoutes()
  } catch (error) {
    appStore.showError(messageOf(error))
  }
}

onMounted(async () => {
  await Promise.all([loadSources(), loadPlusMetadata(), loadPolicyGroup()])
})
</script>

<template>
  <div class="page-container space-y-6">
    <div class="flex flex-wrap items-start justify-between gap-4">
      <div>
        <h1 class="text-2xl font-semibold text-gray-900 dark:text-white">{{ t('plusMihomo.title') }}</h1>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('plusMihomo.description') }}</p>
      </div>
      <div class="flex flex-wrap gap-2"><div class="flex items-center gap-2"><select v-model="selectedPolicyNode" class="input"><option value="">{{ t('plusMihomo.currentNode') }}</option><option v-for="node in policyGroup.all" :key="node" :value="node">{{ node }}</option></select><button class="btn btn-secondary" :disabled="!selectedPolicyNode" @click="selectPolicyNode">{{ t('plusMihomo.selectNode') }}</button></div><button class="btn btn-secondary" :disabled="loading" @click="loadSources">{{ t('common.refresh') }}</button><button class="btn btn-secondary" @click="generateConfig">{{ t('plusMihomo.generateConfig') }}</button><button class="btn btn-primary" @click="publishConfig">{{ t('plusMihomo.publishConfig') }}</button></div>
    </div>

    <section class="card p-5">
      <h2 class="text-lg font-semibold text-gray-900 dark:text-white">{{ t('plusMihomo.addSource') }}</h2>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">{{ t('plusMihomo.secretHint') }}</p>
      <form class="mt-4 grid gap-3 md:grid-cols-[220px_minmax(0,1fr)_auto]" @submit.prevent="createSource">
        <input v-model="form.name" class="input" :placeholder="t('plusMihomo.namePlaceholder')" maxlength="100" />
        <input v-model="form.url" class="input font-mono" type="url" :placeholder="t('plusMihomo.urlPlaceholder')" autocomplete="off" />
        <button class="btn btn-primary" :disabled="saving || !form.name.trim() || !form.url.trim()">{{ t('plusMihomo.saveSource') }}</button>
      </form>
    </section>

    <section class="card overflow-hidden">
      <div class="border-b border-gray-100 px-5 py-4 dark:border-dark-700">
        <h2 class="text-lg font-semibold text-gray-900 dark:text-white">{{ t('plusMihomo.sources') }}</h2>
      </div>
      <div v-if="!sources.length && !loading" class="p-8 text-center text-sm text-gray-500">{{ t('plusMihomo.empty') }}</div>
      <div v-else class="overflow-x-auto">
        <table class="min-w-full divide-y divide-gray-100 text-sm dark:divide-dark-700">
          <thead class="bg-gray-50 text-left text-xs uppercase text-gray-500 dark:bg-dark-800 dark:text-gray-400">
            <tr><th class="px-5 py-3">{{ t('plusMihomo.name') }}</th><th class="px-5 py-3">{{ t('plusMihomo.status') }}</th><th class="px-5 py-3">{{ t('plusMihomo.lastRefresh') }}</th><th class="px-5 py-3">{{ t('common.actions') }}</th></tr>
          </thead>
          <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
            <tr v-for="source in sources" :key="source.id" :class="source.id === selectedSource ? 'bg-primary-50/50 dark:bg-primary-900/10' : ''">
              <td class="px-5 py-4"><button class="font-medium text-primary-700 hover:underline dark:text-primary-300" @click="loadSnapshots(source.id)">{{ source.name }}</button><div class="mt-1 font-mono text-xs text-gray-400">{{ source.url_masked }}</div></td>
              <td class="px-5 py-4"><span class="badge" :class="source.is_active ? 'badge-success' : 'badge-gray'">{{ source.is_active ? t('plusMihomo.active') : t('plusMihomo.inactive') }}</span><div class="mt-1 text-xs text-gray-500">{{ source.last_status }}</div></td>
              <td class="px-5 py-4 text-gray-600 dark:text-gray-300">{{ formatTime(source.last_fetched_at) }}<div v-if="source.last_error" class="mt-1 max-w-xs truncate text-xs text-red-600" :title="source.last_error">{{ source.last_error }}</div></td>
              <td class="px-5 py-4"><div class="flex flex-wrap gap-2"><button class="btn btn-secondary btn-sm" :disabled="saving" @click="refreshSource(source)">{{ t('plusMihomo.refresh') }}</button><button v-if="!source.is_active" class="btn btn-secondary btn-sm" @click="activateSource(source)">{{ t('plusMihomo.activate') }}</button><button class="btn btn-secondary btn-sm" @click="revealSource(source)">{{ t('plusMihomo.reveal') }}</button></div></td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <section v-if="selectedSource" class="grid gap-6 xl:grid-cols-2">
      <div class="card overflow-hidden"><div class="border-b border-gray-100 px-5 py-4 dark:border-dark-700"><h2 class="text-lg font-semibold">{{ t('plusMihomo.snapshots') }}</h2></div><div v-if="!snapshots.length" class="p-6 text-sm text-gray-500">{{ t('plusMihomo.noSnapshots') }}</div><div v-else class="divide-y divide-gray-100 dark:divide-dark-700"><button v-for="snapshot in snapshots" :key="snapshot.id" class="block w-full px-5 py-4 text-left hover:bg-gray-50 dark:hover:bg-dark-800" @click="loadSnapshotData(snapshot)"><div class="flex justify-between gap-4"><span class="font-medium">#{{ snapshot.id }} · {{ snapshot.format }}</span><span class="text-xs text-gray-500">{{ formatTime(snapshot.fetched_at) }}</span></div><div class="mt-1 text-xs text-gray-500">{{ snapshot.node_count }} {{ t('plusMihomo.nodes') }} · {{ snapshot.rule_count }} {{ t('plusMihomo.rules') }}</div></button></div></div>
      <div class="card p-5"><div class="flex flex-wrap items-center justify-between gap-3"><h2 class="text-lg font-semibold">{{ t('plusMihomo.snapshotDetails') }}</h2><input v-model="countryFilter" class="input w-36" :placeholder="t('plusMihomo.countryFilter')" /></div><div class="mt-4 grid gap-4 md:grid-cols-2"><div><h3 class="font-medium">{{ t('plusMihomo.nodes') }} ({{ visibleNodes.length }})</h3><div class="mt-2 max-h-72 overflow-auto rounded-lg bg-gray-50 p-3 text-xs dark:bg-dark-800"><div v-for="node in visibleNodes" :key="node.id" class="border-b border-gray-200 py-2 last:border-0 dark:border-dark-700"><div class="flex items-center justify-between gap-2"><div><span class="font-medium">{{ node.name || t('plusMihomo.unnamed') }}</span><span class="ml-2 text-gray-500">{{ node.node_type }}</span></div><button class="btn btn-secondary btn-sm" @click="measureNode(node)">{{ t('plusMihomo.measure') }}</button></div><div v-if="measurementFor(node.id)" class="mt-1 text-xs text-gray-500">{{ measurementFor(node.id)?.status }} · {{ measurementFor(node.id)?.latency_ms ?? '-' }}ms · {{ measurementFor(node.id)?.country_code || '-' }} · {{ measurementFor(node.id)?.exit_ip || '-' }}</div></div><span v-if="!nodes.length" class="text-gray-500">{{ t('plusMihomo.selectSnapshot') }}</span></div></div><div><h3 class="font-medium">{{ t('plusMihomo.rules') }} ({{ rules.length }})</h3><div class="mt-2 max-h-72 overflow-auto rounded-lg bg-gray-50 p-3 font-mono text-xs dark:bg-dark-800"><div v-for="rule in rules" :key="rule.id" class="border-b border-gray-200 py-2 last:border-0 dark:border-dark-700">{{ rule.rule_text }}</div><span v-if="!rules.length" class="text-gray-500">{{ t('plusMihomo.selectSnapshot') }}</span></div></div></div></div>
    </section>

    <section class="grid gap-6 xl:grid-cols-2">
      <div class="card p-5">
        <h2 class="text-lg font-semibold">{{ t('plusMihomo.runtimeRules') }}</h2>
        <form class="mt-4 grid gap-2 md:grid-cols-2" @submit.prevent="createRule">
          <input v-model="ruleForm.name" class="input" :placeholder="t('plusMihomo.ruleName')" />
          <input v-model="ruleForm.provider" class="input" :placeholder="t('plusMihomo.ruleProvider')" />
          <input v-model="ruleForm.pattern" class="input md:col-span-2" :placeholder="t('plusMihomo.rulePattern')" />
          <input v-model="ruleForm.target_group" class="input" :placeholder="t('plusMihomo.targetGroup')" />
          <button class="btn btn-primary" :disabled="!ruleForm.name || !ruleForm.provider || !ruleForm.pattern">{{ t('plusMihomo.addRule') }}</button>
        </form>
        <div class="mt-4 divide-y divide-gray-100 dark:divide-dark-700">
          <div v-for="rule in runtimeRules" :key="rule.id" class="flex items-center justify-between gap-3 py-2 text-sm"><div><span class="font-medium">{{ rule.name }}</span><span class="ml-2 text-gray-500">{{ rule.pattern }} → {{ rule.target_group }}</span></div><div class="flex gap-2"><button class="btn btn-secondary btn-sm" @click="toggleRule(rule)">{{ rule.enabled ? '禁用' : '启用' }}</button><button class="btn btn-secondary btn-sm" @click="removeRule(rule)">{{ t('plusMihomo.deleteRule') }}</button></div></div>
          <div v-if="!runtimeRules.length" class="py-2 text-sm text-gray-500">{{ t('plusMihomo.noRules') }}</div>
        </div>
      </div>
      <div class="card p-5">
        <h2 class="text-lg font-semibold">{{ t('plusMihomo.accountRoutes') }}</h2>
        <p class="mt-1 text-xs text-gray-500">{{ t('plusMihomo.accountRouteHint') }}</p>
        <form class="mt-4 grid gap-2 md:grid-cols-3" @submit.prevent="saveRoute">
          <select v-model="routeForm.account_id" class="input"><option value="">{{ t('plusMihomo.accountId') }}</option><option v-for="account in accounts" :key="account.id" :value="String(account.id)">#{{ account.id }} {{ account.name }}</option></select>
          <select v-model="routeForm.node_id" class="input"><option value="">{{ t('plusMihomo.nodeId') }}</option><option v-for="node in nodes" :key="node.id" :value="String(node.id)">#{{ node.id }} {{ node.name || t('plusMihomo.unnamed') }}</option></select>
          <button class="btn btn-primary" :disabled="!routeForm.account_id || !routeForm.node_id">{{ t('plusMihomo.saveRoute') }}</button>
          <input v-model="routeForm.notes" class="input md:col-span-3" :placeholder="t('plusMihomo.routeNotes')" />
        </form>
        <div class="mt-4 divide-y divide-gray-100 dark:divide-dark-700">
          <div v-for="route in accountRoutes" :key="route.account_id" class="flex items-center justify-between gap-3 py-2 text-sm"><div><span class="font-medium">#{{ route.account_id }} {{ route.account_name || '-' }}</span><span class="ml-2 text-gray-500">→ #{{ route.node_id }} {{ route.node_name || '-' }}</span></div><button class="btn btn-secondary btn-sm" @click="removeRoute(route)">{{ t('plusMihomo.deleteRoute') }}</button></div>
          <div v-if="!accountRoutes.length" class="py-2 text-sm text-gray-500">{{ t('plusMihomo.noRoutes') }}</div>
        </div>
      </div>
    </section>

    <div v-if="revealedURL" class="card border-amber-200 p-5 dark:border-amber-900"><div class="flex items-start justify-between gap-4"><div><h2 class="font-semibold text-amber-900 dark:text-amber-200">{{ t('plusMihomo.revealedTitle') }}</h2><p class="mt-1 break-all font-mono text-xs text-amber-800 dark:text-amber-300">{{ revealedURL }}</p></div><button class="btn btn-secondary btn-sm" @click="revealedURL = null">{{ t('common.close') }}</button></div></div>
  </div>
</template>
