<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, type Component } from 'vue'
import {
  NButton,
  NAlert,
  NConfigProvider,
  NDataTable,
  NDescriptions,
  NDescriptionsItem,
  NEmpty,
  NIcon,
  NLayout,
  NLayoutContent,
  NLayoutHeader,
  NLayoutSider,
  NScrollbar,
  NSpace,
  NTag,
  darkTheme,
  type DataTableColumns
} from 'naive-ui'
import { Check, RefreshCw, X, Zap, ZapOff } from 'lucide-vue-next'
import { formatTime, pretty, type Approval, type Event, type Review, type ReviewFinding, type Session, type Task, type TaskPR } from './api'
import { useControlPlaneStore } from './stores/controlPlane'
import TaskActions from './TaskActions.vue'

const store = useControlPlaneStore()
const newFindingCount = computed(() => {
  const counts = store.selectedReviewRuns.at(-1)?.new_findings
  return counts ? counts.p0 + counts.p1 + counts.p2 : 'unknown'
})
let timer: number | undefined
const taskSyncWarning = ref('')

async function taskCreated(id: string, warning: string) {
  taskSyncWarning.value = warning
  store.selectedTaskId = id
  store.selectedTask = null
  store.selectedTaskDocs = []
  store.selectedTaskPrs = []
  store.selectedTaskSessions = []
  store.selectedTaskLark = null
  await store.refresh()
}

async function taskChanged(id: string) {
  if (store.selectedTaskId === id) await store.refresh()
}

onMounted(() => {
  void store.refresh()
  timer = window.setInterval(() => void store.refresh(), 5000)
})

onUnmounted(() => {
  if (timer) window.clearInterval(timer)
})

const sessionColumns = computed<DataTableColumns<Session>>(() => [
  {
    title: 'Session',
    key: 'id',
    render(row) {
      return row.id
    }
  },
  {
    title: 'Status',
    key: 'status',
    width: 96,
    render(row) {
      return row.status
    }
  },
  {
    title: 'Auto',
    key: 'auto_pass',
    width: 72,
    render(row) {
      return row.auto_pass ? 'On' : 'Off'
    }
  },
  {
    title: 'Updated',
    key: 'updated_at',
    width: 168,
    render(row) {
      return formatTime(row.updated_at)
    }
  }
])

const approvalColumns = computed<DataTableColumns<Approval>>(() => [
  {
    title: 'Request',
    key: 'id',
    width: 180
  },
  {
    title: 'Session',
    key: 'session_id',
    width: 180
  },
  {
    title: 'Tool',
    key: 'tool_name',
    width: 160
  },
  {
    title: 'Risk',
    key: 'risk_level',
    width: 100,
    render(row) {
      return row.risk_level
    }
  },
  {
    title: 'Actions',
    key: 'actions',
    width: 180,
    render(row) {
      return [
        hButton('Approve', Check, 'primary', () => void store.decide(row.id, 'approved')),
        hButton('Deny', X, 'error', () => void store.decide(row.id, 'denied'))
      ]
    }
  }
])

const eventColumns = computed<DataTableColumns<Event>>(() => [
  {
    title: 'Time',
    key: 'created_at',
    width: 180,
    render(row) {
      return formatTime(row.created_at)
    }
  },
  {
    title: 'Type',
    key: 'type',
    width: 180
  },
  {
    title: 'Payload',
    key: 'payload',
    render(row) {
      return pretty(row.payload)
    }
  }
])

const reviewColumns = computed<DataTableColumns<Review>>(() => [
  {
    title: 'Review',
    key: 'id',
    width: 180
  },
  {
    title: 'PR',
    key: 'repo',
    render(row) {
      return `${row.repo}#${row.pr_number}`
    }
  },
  {
    title: 'Status',
    key: 'status',
    width: 110,
    render(row) {
      return h(
        NTag,
        { size: 'small', round: true, type: reviewTagType(row.status) },
        { default: () => row.status }
      )
    }
  },
  {
    title: 'Updated',
    key: 'updated_at',
    width: 168,
    render(row) {
      return formatTime(row.updated_at)
    }
  }
])

function reviewTagType(status: string): 'success' | 'error' | 'warning' | 'default' {
  switch (status) {
    case 'succeeded':
      return 'success'
    case 'failed':
    case 'cancelled':
      return 'error'
    case 'reviewing':
    case 'pending':
      return 'warning'
    default:
      return 'default'
  }
}

function verdictLabel(verdict: string): string {
  switch (verdict) {
    case 'lgtm':
      return 'LGTM'
    case 'request_change':
      return 'Request change'
    case 'nit_comments':
      return 'Nit comments'
    default:
      return verdict
  }
}

function verdictTagType(verdict: string): 'success' | 'error' | 'default' {
  switch (verdict) {
    case 'lgtm':
      return 'success'
    case 'request_change':
      return 'error'
    default:
      return 'default'
  }
}

function severityTagType(severity: string): 'error' | 'warning' | 'info' | 'default' {
  switch (severity) {
    case 'P0':
      return 'error'
    case 'P1':
      return 'warning'
    case 'P2':
      return 'info'
    default:
      return 'default'
  }
}

function statusTagType(status: string): 'success' | 'info' | 'warning' | 'default' {
  switch (status) {
    case 'resolved':
    case 'addressed':
      return 'success'
    case 'commented':
      return 'info'
    default:
      return 'default'
  }
}

function taskTagType(status: string): 'success' | 'error' | 'warning' | 'info' | 'default' {
  switch (status) {
    case 'done':
      return 'success'
    case 'in_progress':
      return 'warning'
    case 'open':
      return 'info'
    case 'archived':
      return 'default'
    default:
      return 'default'
  }
}

const taskColumns = computed<DataTableColumns<Task>>(() => [
  {
    title: 'Task',
    key: 'id',
    width: 180
  },
  {
    title: 'Title',
    key: 'title',
    render(row) {
      return row.title
    }
  },
  {
    title: 'Status',
    key: 'status',
    width: 110,
    render(row) {
      return h(
        NTag,
        { size: 'small', round: true, type: taskTagType(row.status) },
        { default: () => row.status }
      )
    }
  },
  {
    title: 'Issue',
    key: 'issue',
    render(row) {
      return row.issue_repo ? `${row.issue_repo}#${row.issue_number}` : '-'
    }
  },
  {
    title: 'Updated',
    key: 'updated_at',
    width: 168,
    render(row) {
      return formatTime(row.updated_at)
    }
  }
])

const taskPrColumns = computed<DataTableColumns<TaskPR>>(() => [
 { title: 'Last synced', key: 'synced_at', render: (row) => row.synced_at && !row.synced_at.startsWith('0001-') ? formatTime(row.synced_at) : 'Never' },
 { title: 'Sync error', key: 'sync_error', render: (row) => row.sync_error || '-' },
  {
    title: 'PR',
    key: 'pr',
    render(row) {
      return `${row.repo}#${row.pr_number}`
    }
  },
  {
    title: 'State',
    key: 'pr_state',
    width: 110,
    render(row) {
      return h(
        NTag,
        { size: 'small', round: true, type: prStateTagType(row.pr_state) },
        { default: () => row.pr_state || 'unknown' }
      )
    }
  },
  {
    title: 'Review',
    key: 'review_status',
    width: 110,
    render(row) {
      return h(
        NTag,
        { size: 'small', round: true, type: reviewTagType(row.review_status) },
        { default: () => row.review_status }
      )
    }
  },
  {
    title: 'Feishu Task',
    key: 'fs_task',
    render(row) {
      if (!row.fs_task_id) return '-'
      return row.fs_task_url
        ? h('a', { href: row.fs_task_url, target: '_blank' }, row.fs_task_id)
        : row.fs_task_id
    }
  }
])

function taskArchiveSuggestion(task: Task, prs: TaskPR[]): string {
 if (task.status === 'archived') return '-'
 if (task.issue_state === 'CLOSED') return 'Consider archiving: issue is closed'
 if (prs.length > 0 && prs.every((pr) => pr.pr_state === 'MERGED')) return 'Consider archiving: all PRs merged'
 return '-'
}

function prStateTagType(state: string): 'success' | 'error' | 'warning' | 'default' {
  switch (state) {
    case 'MERGED':
      return 'success'
    case 'CLOSED':
      return 'error'
    case 'OPEN':
      return 'warning'
    default:
      return 'default'
  }
}

function hButton(
  label: string,
  icon: Component,
  type: 'primary' | 'error',
  onClick: () => void
) {
  return h(
    NButton,
    { size: 'small', type, secondary: true, onClick, style: 'margin-right: 8px' },
    {
      icon: () => h(NIcon, null, { default: () => h(icon) }),
      default: () => label
    }
  )
}
</script>

<script lang="ts">
import { h } from 'vue'
</script>

<template>
  <NConfigProvider :theme="null">
    <NLayout class="shell">
      <NLayoutHeader class="topbar" bordered>
        <div class="brand">
          <div class="brand-mark">S</div>
          <div>
            <h1>Saturnus</h1>
            <p>Agent sessions and approvals</p>
          </div>
        </div>
        <NSpace align="center" :size="10">
          <NTag :type="store.health.ok ? 'success' : 'error'" round>
            {{ store.health.ok ? 'Online' : 'Offline' }}
          </NTag>
          <NButton size="small" :loading="store.loading" @click="store.refresh">
            <template #icon>
              <NIcon><RefreshCw /></NIcon>
            </template>
            Refresh
          </NButton>
        </NSpace>
      </NLayoutHeader>

      <NLayout has-sider class="main">
        <NLayoutSider class="sidebar" bordered :width="360" collapse-mode="width">
          <div class="sidebar-head">
            <div>
              <strong>Sessions</strong>
              <span>{{ store.sessions.length }} total</span>
            </div>
            <NTag size="small" type="success" round>{{ store.activeSessions }} active</NTag>
          </div>
          <NScrollbar class="session-scroll">
            <button
              v-for="session in store.sessions"
              :key="session.id"
              class="session-row"
              :class="{ selected: store.selectedId === session.id }"
              @click="store.selectSession(session.id)"
            >
              <span class="row-main">
                <code>{{ session.id }}</code>
                <NTag :type="session.status === 'active' ? 'success' : 'default'" size="small" round>
                  {{ session.status }}
                </NTag>
              </span>
              <span class="muted">{{ session.cwd || 'No working directory' }}</span>
              <span class="muted">
                auto-pass {{ session.auto_pass ? 'on' : 'off' }} · {{ formatTime(session.updated_at) }}
              </span>
            </button>
            <NEmpty v-if="store.sessions.length === 0" class="empty-state" description="No sessions" />
          </NScrollbar>
        </NLayoutSider>

        <NLayoutContent>
          <main class="content">
            <section class="metrics">
              <div class="metric">
                <span>Sessions</span>
                <strong>{{ store.sessions.length }}</strong>
              </div>
              <div class="metric">
                <span>Active</span>
                <strong>{{ store.activeSessions }}</strong>
              </div>
              <div class="metric">
                <span>Pending</span>
                <strong>{{ store.pendingCount }}</strong>
              </div>
              <div class="metric">
                <span>Reviews</span>
                <strong>{{ store.reviewCount }}</strong>
              </div>
              <div class="metric">
                <span>Tasks</span>
                <strong>{{ store.taskCount }}</strong>
              </div>
              <div class="metric">
                <span>Events</span>
                <strong>{{ store.events.length }}</strong>
              </div>
            </section>

            <section class="panel">
              <div class="panel-head">
                <h2>Pending Approvals</h2>
                <NTag :type="store.pendingCount > 0 ? 'warning' : 'default'" round>
                  {{ store.pendingCount }}
                </NTag>
              </div>
              <NDataTable
                v-if="store.pending.length"
                :columns="approvalColumns"
                :data="store.pending"
                :bordered="false"
                :single-line="false"
              />
              <NEmpty v-else class="empty-state" description="No pending approvals" />
            </section>

            <section class="panel">
              <div class="panel-head">
                <h2>PR Reviews</h2>
                <NTag :type="store.reviewCount > 0 ? 'info' : 'default'" round>
                  {{ store.reviewCount }}
                </NTag>
              </div>
              <NDataTable
                v-if="store.reviews.length"
                :columns="reviewColumns"
                :data="store.reviews"
                :bordered="false"
                :single-line="false"
              />
              <NEmpty v-else class="empty-state" description="No reviews" />
              <template v-if="store.selectedReview">
                <NDescriptions bordered :column="2" label-placement="left" size="small" class="review-detail">
                  <NDescriptionsItem label="Repo">
                    <code>{{ store.selectedReview.repo }}#{{ store.selectedReview.pr_number }}</code>
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Status">
                    {{ store.selectedReview.status }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Requester">
                    {{ store.selectedReview.requester_name || store.selectedReview.requester_open_id || '-' }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Tool">
                    {{ store.selectedReview.tool || '-' }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Task">
                    {{ store.selectedReview.task_id || '-' }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Updated">
                    {{ formatTime(store.selectedReview.updated_at) }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Comments posted">
                    {{ store.selectedReview.comments_posted_at ? formatTime(store.selectedReview.comments_posted_at) : 'not yet' }}
                  </NDescriptionsItem>
                </NDescriptions>
                <div v-if="store.selectedReview.error" class="review-error">
                  {{ store.selectedReview.error }}
                </div>
                <template v-if="store.selectedReview.verdict">
                  <div class="review-verdict">
                    <strong>Verdict:</strong>
                    <NTag :size="'small'" :type="verdictTagType(store.selectedReview.verdict)" round>
                      {{ verdictLabel(store.selectedReview.verdict) }}
                    </NTag>
                  </div>
                  <p>New findings this round: {{ newFindingCount }}</p>
                  <p v-if="store.selectedReview.summary" class="review-summary">
                    {{ store.selectedReview.summary }}
                  </p>
                </template>
                <div v-if="store.selectedReviewFindings.length" class="review-findings">
                  <strong>Findings across all rounds ({{ store.selectedReviewFindings.length }})</strong>
                  <p v-if="!store.selectedReview.verdict">Previous findings; the current run has no verdict.</p>
                  <ul>
                    <li v-for="f in store.selectedReviewFindings" :key="f.id" class="finding">
                      <span class="finding-head">
                        <NTag :size="'tiny'" :type="severityTagType(f.severity)" round>
                          {{ f.severity }}
                        </NTag>
                        <NTag v-if="f.status && f.status !== 'open'" :size="'tiny'" :type="statusTagType(f.status)" round>
                          {{ f.status }}
                        </NTag>
                        <strong>{{ f.title || f.message }}</strong>
                        <code v-if="f.path">{{ f.path }}{{ f.line > 0 ? ':' + f.line : '' }}</code>
                      </span>
                      <span v-if="f.github_comment_id" class="finding-comment">gh comment #{{ f.github_comment_id }}</span>
                      <span v-if="f.message && f.message !== f.title" class="finding-msg">{{ f.message }}</span>
                      <span v-if="f.suggestion" class="finding-suggestion">Fix: {{ f.suggestion }}</span>
                    </li>
                  </ul>
                </div>
                <pre v-if="store.selectedReview.result_text" class="review-result">{{ store.selectedReview.result_text }}</pre>
              </template>
            </section>

            <section class="panel">
              <div class="panel-head">
                <h2>Tasks</h2>
                <NTag :type="store.taskCount > 0 ? 'info' : 'default'" round>
                  {{ store.taskCount }}
                </NTag>
              </div>
              <NDataTable
                v-if="store.tasks.length"
                :columns="taskColumns"
                :data="store.tasks"
                :bordered="false"
                :single-line="false"
                :row-key="(row: Task) => row.id"
                :row-props="(row: Task) => ({ onClick: () => store.selectTask(row.id), style: 'cursor: pointer' })"
              />
              <NEmpty v-else class="empty-state" description="No tasks" />
              <NAlert v-if="taskSyncWarning" type="warning" title="Lark task sync failed" closable @close="taskSyncWarning = ''">{{ taskSyncWarning }}</NAlert>
              <TaskActions :key="store.selectedTaskId" :task="store.selectedTask" :sessions="store.selectedTaskSessions" @created="taskCreated" @changed="taskChanged" />
              <template v-if="store.selectedTask">
                <NDescriptions bordered :column="2" label-placement="left" size="small" class="review-detail">
                  <NDescriptionsItem label="Task">
                    <code>{{ store.selectedTask.id }}</code>
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Status">
                    {{ store.selectedTask.status }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Lark task">
                    <template v-if="store.selectedTaskLark?.guid">
                      <a v-if="store.selectedTaskLark.url" :href="store.selectedTaskLark.url" target="_blank">{{ store.selectedTaskLark.guid }}</a>
                      <span v-else>{{ store.selectedTaskLark.guid }}</span>
                    </template>
                    <span v-else>{{ store.selectedTaskLark ? 'Pending' : '-' }}</span>
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Lark sync error">
                    {{ store.selectedTaskLark?.last_error || '-' }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Issue">
                    <template v-if="store.selectedTask.issue_url">
                      <a :href="store.selectedTask.issue_url" target="_blank">
                        {{ store.selectedTask.issue_repo }}#{{ store.selectedTask.issue_number }}
                      </a>
                    </template>
                    <span v-else>-</span>
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Updated">
                    {{ formatTime(store.selectedTask.updated_at) }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Last successful refresh">
                    {{ store.selectedTask.refreshed_at && !store.selectedTask.refreshed_at.startsWith('0001-') ? formatTime(store.selectedTask.refreshed_at) : 'Never' }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Refresh error">
                    {{ store.selectedTask.refresh_error || '-' }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Suggested action">
                    {{ taskArchiveSuggestion(store.selectedTask, store.selectedTaskPrs) }}
                  </NDescriptionsItem>
                </NDescriptions>
                <div v-if="store.selectedTaskDocs.length" class="task-docs">
                  <strong>Design docs</strong>
                  <ul>
                    <li v-for="doc in store.selectedTaskDocs" :key="doc.id">
                      <code>{{ doc.repo }}:{{ doc.path }}</code>
                    </li>
                  </ul>
                </div>
                <div v-if="store.selectedTaskPrs.length" class="task-prs">
                  <strong>Linked PRs</strong>
                  <NDataTable
                    :columns="taskPrColumns"
                    :data="store.selectedTaskPrs"
                    :bordered="false"
                    :single-line="false"
                    size="small"
                  />
                </div>
              </template>
            </section>

            <section class="panel">
              <div class="panel-head">
                <h2>Session Detail</h2>
                <NSpace v-if="store.selected" :size="8">
                  <NButton size="small" type="primary" secondary :disabled="store.selected.auto_pass" @click="store.setAutoPass(true)">
                    <template #icon>
                      <NIcon><Zap /></NIcon>
                    </template>
                    Auto-pass On
                  </NButton>
                  <NButton size="small" secondary :disabled="!store.selected.auto_pass" @click="store.setAutoPass(false)">
                    <template #icon>
                      <NIcon><ZapOff /></NIcon>
                    </template>
                    Auto-pass Off
                  </NButton>
                </NSpace>
              </div>
              <template v-if="store.selected">
                <NDescriptions bordered :column="2" label-placement="left" size="small">
                  <NDescriptionsItem label="Session">
                    <code>{{ store.selected.id }}</code>
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Agent">
                    <code>{{ store.selected.agent_id }}</code>
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Status">
                    {{ store.selected.status }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Auto-pass">
                    {{ store.selected.auto_pass ? 'On' : 'Off' }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="CWD">
                    <code>{{ store.selected.cwd || '-' }}</code>
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Model">
                    <code>{{ store.selected.model || '-' }}</code>
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Auto-pass Until">
                    {{ formatTime(store.selected.auto_pass_until) }}
                  </NDescriptionsItem>
                  <NDescriptionsItem label="Heartbeat">
                    {{ formatTime(store.selected.last_heartbeat_at) }}
                  </NDescriptionsItem>
                </NDescriptions>
              </template>
              <NEmpty v-else class="empty-state" description="Select a session" />
            </section>

            <section class="panel">
              <div class="panel-head">
                <h2>Timeline</h2>
                <NTag round>{{ store.events.length }}</NTag>
              </div>
              <NDataTable
                v-if="store.events.length"
                :columns="eventColumns"
                :data="store.events"
                :bordered="false"
                :single-line="false"
              />
              <NEmpty v-else class="empty-state" description="No events" />
            </section>

            <section class="panel compact">
              <div class="panel-head">
                <h2>All Sessions</h2>
              </div>
              <NDataTable
                :columns="sessionColumns"
                :data="store.sessions"
                :bordered="false"
                :single-line="false"
              />
            </section>
          </main>
        </NLayoutContent>
      </NLayout>
    </NLayout>
  </NConfigProvider>
</template>
