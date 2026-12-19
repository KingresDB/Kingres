<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Application shell: top bar (brand, cluster, health, running tasks, search, theme, user), side navigation
// (Cluster / This server), global banners, toasts, content. Navigation items come from the router's route
// table; an item is shown only when the signed-in role satisfies the `x-required-role` of the operation
// the page is built on. Keyboard: Ctrl+K or "/" opens the search, "?" the shortcut list, "g" and a letter
// jumps to a page.
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import AppFooter from '@/components/AppFooter.vue'
import AppIcon from '@/components/AppIcon.vue'
import BrandLogo from '@/components/BrandLogo.vue'
import CommandPalette from '@/components/CommandPalette.vue'
import ShellStatus from '@/components/ShellStatus.vue'
import PageHelp from '@/components/help/PageHelp.vue'
import ShortcutHelp from '@/components/ShortcutHelp.vue'
import { useHelpPanel } from '@/composables/useHelpPanel'
import { hasHelp } from '@/lib/help'
import ToastHost from '@/components/ToastHost.vue'
import { useMediaQuery } from '@/composables/useMediaQuery'
import { useSingleKeyShortcuts } from '@/composables/useSingleKeyShortcuts'
import { GO_KEYS, useNavItems } from '@/composables/useNavItems'
import { RouterLink, RouterView, useRoute, useRouter } from 'vue-router'
import { isWithin } from '@/lib/route-parents'
import { useSessionStore } from '@/stores/session'
import { useThemeStore } from '@/stores/theme'
import GlobalBanners from '@/components/GlobalBanners.vue'
import ReturnBar from '@/components/ReturnBar.vue'
import TaskNotices from '@/components/TaskNotices.vue'
import LiveRegions from '@/components/LiveRegions.vue'
import SafeName from '@/components/SafeName.vue'
import { safeText } from '@/lib/safe-text'
import SystemDatabaseStopped from '@/components/this-server/SystemDatabaseStopped.vue'
import { availability, rememberInstances } from '@/api/availability'
import { useThisServerInstances } from '@/api/queries'
import { createAnnouncer } from '@/composables/useAnnounce'

const router = useRouter()
const route = useRoute()
const session = useSessionStore()
const theme = useThemeStore()
const announcer = createAnnouncer()
const navOpen = ref(false)
const paletteOpen = ref(false)
const helpOpen = ref(false)
const singleKeys = useSingleKeyShortcuts()
const helpPanel = useHelpPanel()
// While the server can still answer, learn which instance hosts the system database: when it is stopped
// the list can no longer be read, and "Start instance" needs the id.
const instances = useThisServerInstances(() => session.can('listThisServerInstances'))
watch(
  () => instances.data.value?.items,
  (items) => {
    if (items) rememberInstances(items)
  },
  { immediate: true },
)
const clusterTitle = computed(() => {
  const id = session.session?.clusterId
  return id ? safeText(id, 60) : undefined
})
/** The system database is stopped: the server accepts only start, session and instance list. */
const stopped = computed(() => availability.systemDatabaseStopped)
const signOutReason =
  'Signing out is not possible while the system database is stopped: the server cannot end the session now. Start the instance first.'
const narrow = useMediaQuery('(max-width: 860px)')

const { clusterItems, serverItems } = useNavItems()

/**
 * A page that is not in the menu (a database, a table, a server, a mirror) keeps the item of its list marked, so the
 * person sees where they are; the page itself is not a link, so no `aria-current="page"` and no click target.
 */
function below(name: string): Record<string, string> {
  return !route.meta.nav && isWithin(route.name, name)
    ? { class: 'router-link-active', 'aria-current': 'true' }
    : {}
}

const themeLabel = computed(
  () => ({ system: 'System theme', light: 'Light theme', dark: 'Dark theme' })[theme.mode],
)
const themeIcon = computed(() =>
  theme.mode === 'dark' ? 'moon' : theme.mode === 'light' ? 'sun' : 'system',
)
const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.platform)

/** Ending the session drops all server data (session.adopt), whatever the way it ended. */
async function signOut(): Promise<void> {
  try {
    await session.signOut()
  } finally {
    await router.push({ name: 'login' })
  }
}

watch(
  () => route.fullPath,
  () => {
    navOpen.value = false
  },
)

// --- keyboard shortcuts ---------------------------------------------------------------------------
let goPending = false
let goTimer: ReturnType<typeof setTimeout> | undefined

function typing(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false
  return (
    target.isContentEditable ||
    ['INPUT', 'TEXTAREA', 'SELECT'].includes(target.tagName) ||
    target.getAttribute('role') === 'combobox'
  )
}

function onKey(event: KeyboardEvent): void {
  if (event.defaultPrevented || stopped.value) return
  const dialogOpen = document.querySelector('[role="dialog"]') !== null
  if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
    event.preventDefault()
    if (!dialogOpen) paletteOpen.value = true
    return
  }
  if (event.ctrlKey || event.metaKey || event.altKey || typing(event.target) || dialogOpen) return
  if (singleKeys.value === 'off') return
  if (goPending) {
    goPending = false
    clearTimeout(goTimer)
    const title = GO_KEYS[event.key.toLowerCase()]
    const item = [...clusterItems.value, ...serverItems.value].find((i) => i.title === title)
    if (item) {
      event.preventDefault()
      void router.push({ name: item.name })
    }
    return
  }
  if (event.key === 'g') {
    goPending = true
    clearTimeout(goTimer)
    goTimer = setTimeout(() => (goPending = false), 1200)
  } else if (event.key === '/') {
    event.preventDefault()
    paletteOpen.value = true
  } else if (event.key === '?') {
    event.preventDefault()
    helpOpen.value = true
  } else if (event.key === 'h' && hasHelp(route.name)) {
    event.preventDefault()
    helpPanel.toggle()
  }
}
onMounted(() => window.addEventListener('keydown', onKey))
onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKey)
  clearTimeout(goTimer)
})
</script>

<template>
  <div class="shell">
    <a class="skip" href="#main">Skip to content</a>
    <header class="topbar">
      <button
        type="button"
        class="top-btn menu-btn"
        aria-label="Menu"
        :aria-expanded="navOpen"
        aria-controls="side-nav"
        @click="navOpen = !navOpen"
      >
        <AppIcon name="menu" :size="18" />
      </button>
      <!-- The logo names the product (accessible name "KingresDB"); on narrow screens the mark alone. -->
      <RouterLink :to="{ name: 'dashboard' }" class="brand-link">
        <BrandLogo :variant="narrow ? 'mark' : 'horizontal'" :size="narrow ? 30 : 38" />
      </RouterLink>
      <span class="cluster-name" :title="clusterTitle">
        <SafeName :value="session.session?.clusterName ?? 'This server'" kind="text" :max="60" />
      </span>
      <ShellStatus v-if="!stopped" />
      <span class="spacer" />
      <button
        v-if="!stopped"
        type="button"
        class="top-btn search-btn"
        title="Search pages, databases and servers"
        aria-keyshortcuts="Control+K Meta+K /"
        @click="paletteOpen = true"
      >
        <AppIcon name="search" :size="16" />
        <span class="search-text">Search</span>
        <kbd class="search-kbd" aria-hidden="true">{{ isMac ? '⌘K' : 'Ctrl K' }}</kbd>
      </button>
      <button
        type="button"
        class="top-btn"
        :aria-label="`${themeLabel}. Switch theme`"
        @click="theme.cycle()"
      >
        <AppIcon :name="themeIcon" :size="16" />
        <span class="theme-label">{{ themeLabel }}</span>
      </button>
      <span class="user">
        <span class="sr-only">Signed in as</span>
        <strong class="user-name"
          ><SafeName :value="session.username ?? ''" kind="text" :max="40"
        /></strong>
        <span class="role mono" :title="'Highest cluster role'">{{
          session.role ?? 'no cluster role'
        }}</span>
      </span>
      <button
        type="button"
        class="top-btn"
        :aria-disabled="stopped ? 'true' : undefined"
        :aria-describedby="stopped ? 'signout-off-reason' : undefined"
        :title="stopped ? signOutReason : undefined"
        @click="stopped ? undefined : signOut()"
      >
        <AppIcon name="signOut" :size="16" />
        <span class="signout-text">Sign out</span>
      </button>
      <span v-if="stopped" id="signout-off-reason" class="sr-only">{{ signOutReason }}</span>
    </header>

    <LiveRegions :polite="announcer.polite.value" :assertive="announcer.assertive.value" />
    <div
      v-if="session.identityNotice"
      class="banner tone-warn"
      role="status"
      data-testid="banner-identity"
    >
      <span aria-hidden="true">&#9650;</span>
      <span>
        Another browser tab signed in as
        <strong><SafeName :value="session.identityNotice" kind="text" :max="40" /></strong>. This
        tab now shows that account, and the data of the previous account was removed.
      </span>
      <button type="button" class="btn btn-small" @click="session.identityNotice = null">
        Dismiss
      </button>
    </div>
    <GlobalBanners />
    <TaskNotices />

    <div class="body">
      <!-- eslint-disable-next-line vuejs-accessibility/no-static-element-interactions, vuejs-accessibility/click-events-have-key-events -->
      <div v-if="navOpen" class="scrim" @click="navOpen = false" />
      <nav id="side-nav" class="side" :class="{ open: navOpen }" aria-label="Main">
        <template v-if="clusterItems.length">
          <h2 class="group">Cluster</h2>
          <ul>
            <li v-for="item in clusterItems" :key="item.name">
              <span
                v-if="stopped"
                class="nav-off"
                aria-disabled="true"
                data-testid="nav-disabled"
                >{{ item.title }}</span
              >
              <RouterLink v-else :to="{ name: item.name }" v-bind="below(item.name)">
                <AppIcon :name="item.icon" :size="18" />
                <span>{{ item.title }}</span>
              </RouterLink>
            </li>
          </ul>
        </template>
        <template v-if="serverItems.length">
          <h2 class="group">This server</h2>
          <ul>
            <li v-for="item in serverItems" :key="item.name">
              <span
                v-if="stopped"
                class="nav-off"
                aria-disabled="true"
                data-testid="nav-disabled"
                >{{ item.title }}</span
              >
              <RouterLink v-else :to="{ name: item.name }" v-bind="below(item.name)">
                <AppIcon :name="item.icon" :size="18" />
                <span>{{ item.title }}</span>
              </RouterLink>
            </li>
          </ul>
        </template>
        <p v-if="stopped" id="nav-off-reason" class="nav-note" data-testid="nav-off-reason">
          Switched off: the system database is stopped, and the server accepts only "start instance"
          until it runs again.
        </p>
        <button v-if="!stopped" type="button" class="help-btn" @click="helpOpen = true">
          <AppIcon name="keyboard" :size="14" />
          <span>Keyboard shortcuts</span>
          <kbd aria-hidden="true">?</kbd>
        </button>
      </nav>
      <main id="main" tabindex="-1" class="content">
        <SystemDatabaseStopped v-if="availability.systemDatabaseStopped" />
        <template v-else>
          <ReturnBar />
          <RouterView />
        </template>
      </main>
      <PageHelp />
    </div>
    <AppFooter api-description />
    <ToastHost />
    <CommandPalette v-if="paletteOpen" @close="paletteOpen = false" @shortcuts="helpOpen = true" />
    <ShortcutHelp v-if="helpOpen" @close="helpOpen = false" />
  </div>
</template>

<style scoped>
.shell {
  min-height: 100vh;
  display: flex;
  flex-direction: column;
}
.skip {
  position: absolute;
  left: -999px;
  top: 0;
  background: var(--c-surface);
  padding: var(--s-2) var(--s-3);
  z-index: 200;
}
.skip:focus {
  left: var(--s-2);
  top: var(--s-2);
}
/* The top bar is one row at every width and black in both themes. What does not fit is shortened
   (cluster name, user name) or reduced to its icon (theme switch); nothing wraps to a second row. */
.topbar {
  position: sticky;
  top: 0;
  z-index: 50;
  display: flex;
  align-items: center;
  gap: var(--s-3);
  min-height: var(--topbar-h);
  padding: 3px var(--s-4) 0;
  background: var(--topbar-bg);
  background-image: linear-gradient(180deg, var(--topbar-bg-top), transparent);
  color: var(--topbar-fg);
  border-bottom: 1px solid var(--topbar-border);
  box-shadow: 0 1px 12px rgb(0 0 0 / 25%);
  /* The logo on black takes the colouring made for dark backgrounds, whatever the theme. */
  --logo-crown: var(--brand-cream);
  --logo-db: var(--brand-gold-light);
}
.topbar :focus-visible {
  outline-color: var(--topbar-focus);
}
.brand-link {
  display: inline-flex;
  align-items: center;
  flex: none;
  border-radius: var(--radius-sm);
}
.top-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: var(--s-2);
  flex: none;
  min-height: 32px;
  min-width: 32px;
  padding: 0 var(--s-3);
  font: inherit;
  font-size: var(--fs-sm);
  font-weight: 500;
  white-space: nowrap;
  color: var(--topbar-fg);
  background: transparent;
  border: 1px solid var(--topbar-border);
  border-radius: var(--radius-sm);
  cursor: pointer;
  transition:
    background var(--dur) var(--ease),
    border-color var(--dur) var(--ease);
}
.top-btn:hover:not([aria-disabled='true']) {
  border-color: var(--topbar-muted);
}
.top-btn:hover:not([aria-disabled='true']) {
  background: var(--topbar-hover);
}
.top-btn[aria-disabled='true'] {
  opacity: 0.55;
  cursor: not-allowed;
}
.search-btn {
  min-width: min(20em, 28vw);
  justify-content: flex-start;
  color: var(--topbar-muted);
}
.search-text {
  flex: 1;
  text-align: left;
}
.search-kbd {
  font: inherit;
  font-size: var(--fs-xs);
  padding: 0 var(--s-2);
  color: var(--topbar-muted);
  background: transparent;
  border: 1px solid var(--topbar-border);
  border-radius: var(--radius-sm);
}
/* A thin gold strip: a brand accent that carries no meaning, so it does not depend on contrast. */
.topbar::before {
  content: '';
  position: absolute;
  inset: 0 0 auto 0;
  height: 3px;
  background: linear-gradient(90deg, var(--brand-gold-light), var(--brand-gold-deep));
}
.cluster-name {
  color: var(--topbar-muted);
  padding-left: var(--s-3);
  border-left: 1px solid var(--topbar-border);
  min-width: 0;
  max-width: 16em;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.spacer {
  flex: 1;
  min-width: 0;
}
.user {
  display: inline-flex;
  flex-direction: column;
  justify-content: center;
  min-width: 0;
  line-height: 1.2;
  text-align: right;
}
.user-name {
  max-width: 16em;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.role {
  font-size: var(--fs-xs);
  color: var(--topbar-muted);
  white-space: nowrap;
}
.menu-btn {
  display: none;
  padding: 0;
}
.body {
  display: flex;
  flex: 1;
  min-height: 0;
}
.side {
  position: sticky;
  top: var(--topbar-h);
  align-self: flex-start;
  width: var(--nav-w);
  max-height: calc(100vh - var(--topbar-h));
  overflow-y: auto;
  flex: none;
  padding: var(--s-2) var(--s-3) var(--s-5);
  background: var(--c-side);
  border-right: 1px solid var(--c-border);
  scrollbar-width: thin;
}
.side ul {
  list-style: none;
  margin: 0 0 var(--s-3);
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.group {
  font-size: 0.6875rem;
  font-weight: 700;
  letter-spacing: 0.08em;
  text-transform: uppercase;
  color: var(--c-text-muted);
  padding: var(--s-4) var(--s-3) var(--s-2);
  margin-top: var(--s-2);
  border-top: 1px solid var(--c-border);
}
.side h2.group:first-child {
  margin-top: 0;
  border-top: 0;
}
.side a {
  position: relative;
  display: flex;
  align-items: center;
  gap: var(--s-3);
  padding: 8px var(--s-3);
  border-radius: var(--radius-sm);
  color: var(--c-text);
  text-decoration: none;
  transition:
    background var(--dur) var(--ease),
    color var(--dur) var(--ease);
}
.nav-off {
  display: block;
  padding: var(--s-1) var(--s-3);
  color: var(--c-text-muted);
  text-decoration: line-through;
}
.nav-note {
  margin: var(--s-2) var(--s-3);
  font-size: var(--fs-xs);
  color: var(--c-text-muted);
}
.side a:hover {
  background: var(--c-hover);
  color: var(--c-accent-soft-fg);
}
.side a:hover svg {
  color: var(--c-accent);
}
.side a.router-link-active {
  background: var(--c-accent-soft);
  color: var(--c-accent-soft-fg);
  font-weight: 650;
  box-shadow:
    inset 0 0 0 1px rgb(47 85 216 / 18%),
    var(--shadow-sm);
}
.side a.router-link-active svg {
  color: var(--c-accent);
}
/* The one use of the brand gold in the navigation: a mark at the edge of the page you are on. */
.side a.router-link-active::before {
  content: '';
  position: absolute;
  left: calc(-1 * var(--s-3));
  top: 6px;
  bottom: 6px;
  width: 3px;
  border-radius: 0 3px 3px 0;
  background: linear-gradient(180deg, var(--brand-gold-light), var(--brand-gold-deep));
}
.help-btn {
  display: flex;
  align-items: center;
  gap: var(--s-2);
  width: 100%;
  margin-top: var(--s-4);
  padding: 6px var(--s-3);
  font: inherit;
  font-size: var(--fs-sm);
  color: var(--c-text-muted);
  background: none;
  border: 1px dashed var(--c-border-strong);
  border-radius: var(--radius-sm);
  cursor: pointer;
}
.help-btn:hover {
  color: var(--c-text);
  background: var(--c-hover);
}
.help-btn kbd {
  margin-left: auto;
}
.content {
  flex: 1;
  min-width: 0;
  padding: var(--s-6) var(--s-6);
  max-width: 1600px;
}
.content:focus {
  outline: none;
}
.scrim {
  display: none;
}
@media (max-width: 1400px) {
  .content {
    padding: var(--s-5);
  }
}
@media (max-width: 1100px) {
  .search-text,
  .search-kbd {
    display: none;
  }
  .search-btn {
    min-width: 32px;
    padding: 0 var(--s-2);
  }
}
@media (max-width: 860px) {
  .menu-btn {
    display: inline-flex;
  }
  /* The menu is a drawer over the page: it slides in from the left and the rest dims. */
  .side {
    position: fixed;
    z-index: 60;
    top: var(--topbar-h);
    bottom: auto;
    left: 0;
    width: min(300px, 86vw);
    height: calc(100vh - var(--topbar-h));
    height: calc(100dvh - var(--topbar-h));
    max-height: none;
    overscroll-behavior: contain;
    box-shadow: var(--shadow);
    transform: translateX(-102%);
    visibility: hidden;
    transition:
      transform 200ms var(--ease),
      visibility 200ms;
  }
  .side.open {
    transform: none;
    visibility: visible;
  }
  .scrim {
    display: block;
    position: fixed;
    inset: var(--topbar-h) 0 0 0;
    z-index: 55;
    background: var(--c-overlay);
  }
  .content {
    padding: var(--s-4) var(--s-3);
  }
  .cluster-name {
    display: none;
  }
  .help-btn {
    display: none;
  }
}
@media (max-width: 600px) {
  .topbar {
    padding-inline: var(--s-2);
    gap: var(--s-2);
  }
  /* Only the icon of the theme switch and of sign out at small widths; their accessible names stay. */
  .theme-label,
  .signout-text {
    position: absolute;
    width: 1px;
    height: 1px;
    margin: -1px;
    overflow: hidden;
    clip: rect(0 0 0 0);
  }
  .top-btn {
    padding: 0 var(--s-2);
  }
  .user-name {
    max-width: 7em;
  }
  /* The role stays in the page for assistive technology; there is no room to show it. */
  .role {
    position: absolute;
    width: 1px;
    height: 1px;
    margin: -1px;
    overflow: hidden;
    clip: rect(0 0 0 0);
  }
}
@media (prefers-reduced-motion: reduce) {
  .side {
    transition: none;
  }
}
</style>
