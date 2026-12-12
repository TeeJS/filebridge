import { createRouter, createWebHistory } from 'vue-router'
import AccountsView from './views/AccountsView.vue'
import HistoryView from './views/HistoryView.vue'
import FetchedItemsView from './views/FetchedItemsView.vue'
import InboxView from './views/InboxView.vue'
import JobEditorView from './views/JobEditorView.vue'
import JobsView from './views/JobsView.vue'
import PreviewView from './views/PreviewView.vue'
import RunDetailView from './views/RunDetailView.vue'
import SettingsView from './views/SettingsView.vue'

export const router = createRouter({
  history: createWebHistory('/'),
  routes: [
    { path: '/', redirect: '/jobs' },
    { path: '/jobs', name: 'jobs', component: JobsView },
    { path: '/jobs/new', name: 'job-new', component: JobEditorView },
    { path: '/jobs/:id/edit', name: 'job-edit', component: JobEditorView },
    { path: '/jobs/:id/preview', name: 'job-preview', component: PreviewView },
    { path: '/jobs/:id/fetched', name: 'job-fetched', component: FetchedItemsView },
    { path: '/inbox', name: 'inbox', component: InboxView },
    { path: '/history', name: 'history', component: HistoryView },
    { path: '/runs/:id', name: 'run', component: RunDetailView },
    { path: '/accounts', name: 'accounts', component: AccountsView },
    { path: '/settings', name: 'settings', component: SettingsView },
    { path: '/:rest(.*)*', redirect: '/jobs' },
  ],
})
