<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'

type Side = 'top' | 'bottom' | 'left' | 'right'
type NavTab = 'screen' | 'ports' | 'settings'

interface ScreenLayout {
  targetId: number
  side: Side
  slide: number
}

interface HostDisplay {
  id: number
  main: boolean
  x: number
  y: number
  w: number
  h: number
}

interface PhysRect {
  x: number
  y: number
  w: number
  h: number
}

interface AppConfig {
  role: 'server' | 'client'
  deviceName: string
  remoteHost: string
  peerName: string
  peerWidth: number
  peerHeight: number
  kvmPort: number
  bridgePort: number
  shareEnabled: boolean
  downloadsSync: boolean
  macKeymap: boolean
  handoffEnabled: boolean
  handoffCloseSource: boolean
  layout: ScreenLayout
}

interface KVMStatus {
  running: boolean
  connected: boolean
  remoteActive: boolean
  accessibilityTrusted: boolean
  captureActive: boolean
  peerName: string
  peerPlatform: string
  hostDisplays: HostDisplay[]
  hostScreenW: number
  hostScreenH: number
  peerScreenW: number
  peerScreenH: number
  latencyMs: number
  lastHandoff: string
  localIPs: string[]
}

interface ServerNode {
  port: number
  pid: number
  processName: string
  shared: boolean
  manual: boolean
  activeTunnels: number
}

interface ClientNode {
  port: number
  processName: string
  listening: boolean
  disconnectedByUser: boolean
  errorText: string
  activeTunnels: number
}

interface BridgeSnapshot {
  role: string
  bridgePort: number
  connectedClients: number
  controlConnected: boolean
  remoteServerName: string
  downloadsShared: boolean
  remoteDownloadsOn: boolean
  syncedFilesCount: number
  lastSyncedFile: string
  sharedPorts: ServerNode[]
  detectedPorts: ServerNode[]
  clientPorts: ClientNode[]
}

const nav = ref<NavTab>('screen')
const queryOrPort = ref('')
const toastMsg = ref('')
let toastTimer: number | undefined

const cfg = ref<AppConfig>({
  role: 'server',
  deviceName: '',
  remoteHost: '',
  peerName: '',
  peerWidth: 1920,
  peerHeight: 1080,
  kvmPort: 24800,
  bridgePort: 24801,
  shareEnabled: true,
  downloadsSync: true,
  macKeymap: true,
  handoffEnabled: true,
  handoffCloseSource: true,
  layout: { targetId: 0, side: 'top', slide: 0 },
})

const kvm = ref<KVMStatus>({
  running: true,
  connected: false,
  remoteActive: false,
  accessibilityTrusted: true,
  captureActive: true,
  peerName: '',
  peerPlatform: '',
  hostDisplays: [{ id: 1, main: true, x: 0, y: 0, w: 1512, h: 982 }],
  hostScreenW: 1512,
  hostScreenH: 982,
  peerScreenW: 1920,
  peerScreenH: 1080,
  latencyMs: 0,
  lastHandoff: '',
  localIPs: [],
})

const bridge = ref<BridgeSnapshot>({
  role: 'server',
  bridgePort: 24801,
  connectedClients: 0,
  controlConnected: false,
  remoteServerName: '',
  downloadsShared: true,
  remoteDownloadsOn: false,
  syncedFilesCount: 0,
  lastSyncedFile: '',
  sharedPorts: [],
  detectedPorts: [],
  clientPorts: [],
})

const draft = reactive({
  role: 'server' as 'server' | 'client',
  deviceName: '',
  remoteHost: '',
  peerName: '',
  macKeymap: true,
  handoffEnabled: true,
  handoffCloseSource: true,
})
let draftLoaded = false

function toast(msg: string) {
  toastMsg.value = msg
  if (toastTimer) window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    toastMsg.value = ''
  }, 1800)
}

async function apiPost<T = any>(path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: body !== undefined ? JSON.stringify(body) : '{}',
  })
  const json = await res.json()
  if (!res.ok) throw new Error(json.error || `HTTP ${res.status}`)
  return json
}

function applyState(data: { config: AppConfig; kvm: KVMStatus; bridge: BridgeSnapshot }) {
  cfg.value = data.config
  kvm.value = data.kvm
  bridge.value = data.bridge
  if (!draftLoaded) {
    draft.role = data.config.role
    draft.deviceName = data.config.deviceName
    draft.remoteHost = data.config.remoteHost
    draft.peerName = data.config.peerName
    draft.macKeymap = data.config.macKeymap
    draft.handoffEnabled = data.config.handoffEnabled
    draft.handoffCloseSource = data.config.handoffCloseSource
    draftLoaded = true
  }
}

const isServer = computed(() => cfg.value.role === 'server')

const isConnected = computed(() =>
  kvm.value.connected || (isServer.value ? bridge.value.connectedClients > 0 : bridge.value.controlConnected)
)

const activeNodeCount = computed(() => {
  if (isServer.value) return bridge.value.sharedPorts.length
  return bridge.value.clientPorts.filter((p) => p.listening && !p.disconnectedByUser).length
})

const peerDisplayTitle = computed(() => kvm.value.peerName || cfg.value.peerName || '客户端')

// ==================== TRUE MULTI-DISPLAY 2D MAGNETIC GEOMETRY ENGINE ====================
const canvasRef = ref<HTMLElement | null>(null)
const canvasW = ref(568)
const canvasH = 304

const hostDisplays = computed<HostDisplay[]>(() => {
  if (kvm.value.hostDisplays && kvm.value.hostDisplays.length > 0) {
    return kvm.value.hostDisplays
  }
  return [{ id: 1, main: true, x: 0, y: 0, w: kvm.value.hostScreenW || 1512, h: kvm.value.hostScreenH || 982 }]
})

const peerPhysSize = computed(() => ({
  w: Math.max(640, kvm.value.peerScreenW || cfg.value.peerWidth || 1920),
  h: Math.max(480, kvm.value.peerScreenH || cfg.value.peerHeight || 1080),
}))

function selectTargetDisplay(displays: HostDisplay[], lay: ScreenLayout): HostDisplay {
  if (lay.targetId) {
    const found = displays.find((d) => d.id === lay.targetId)
    if (found) return found
  }
  let best = displays[0]
  for (const d of displays.slice(1)) {
    if (lay.side === 'top' && d.y < best.y) best = d
    else if (lay.side === 'bottom' && d.y + d.h > best.y + best.h) best = d
    else if (lay.side === 'left' && d.x < best.x) best = d
    else if (lay.side === 'right' && d.x + d.w > best.x + best.w) best = d
  }
  return best
}

// Exact twin of Go layout.ComputePeerRect in physical pixels
function computePeerPhysRect(displays: HostDisplay[], pw: number, ph: number, lay: ScreenLayout): PhysRect {
  const t = selectTargetDisplay(displays, lay)
  const s = Math.max(-1, Math.min(1, lay.slide || 0))

  if (lay.side === 'top' || lay.side === 'bottom') {
    const minTouch = 0.12 * Math.min(t.w, pw)
    const minX = t.x - pw + minTouch
    const maxX = t.x + t.w - minTouch
    const cx = t.x + (t.w - pw) / 2
    const x = s >= 0 ? cx + s * (maxX - cx) : cx + s * (cx - minX)
    const y = lay.side === 'top' ? t.y - ph : t.y + t.h
    return { x, y, w: pw, h: ph }
  } else {
    const minTouch = 0.12 * Math.min(t.h, ph)
    const minY = t.y - ph + minTouch
    const maxY = t.y + t.h - minTouch
    const cy = t.y + (t.h - ph) / 2
    const y = s >= 0 ? cy + s * (maxY - cy) : cy + s * (cy - minY)
    const x = lay.side === 'left' ? t.x - pw : t.x + t.w
    return { x, y, w: pw, h: ph }
  }
}

// Subtracts forbidden overlap intervals so Peer never collides with any other Mac display
function subtractIntervals(lo: number, hi: number, forbidden: Array<[number, number]>): Array<[number, number]> {
  let segs: Array<[number, number]> = lo <= hi ? [[lo, hi]] : []
  for (const [fLo, fHi] of forbidden) {
    const next: Array<[number, number]> = []
    for (const [a, b] of segs) {
      if (fHi <= a || fLo >= b) {
        next.push([a, b])
      } else {
        if (fLo > a) next.push([a, fLo])
        if (fHi < b) next.push([fHi, b])
      }
    }
    segs = next
  }
  return segs
}

interface SnapResult {
  targetId: number
  side: Side
  slide: number
  rect: PhysRect
  distPx: number
  guidePhysX: number | null
  guidePhysY: number | null
}

function projectPhysToOuterSilhouette(rawX: number, rawY: number, pxScale: number): SnapResult {
  const displays = hostDisplays.value
  const { w: pw, h: ph } = peerPhysSize.value
  const snapThreshPhys = 6 / Math.max(0.01, pxScale)
  const clampVal = (v: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, v))

  let best: SnapResult | null = null

  for (const d of displays) {
    const minTouchX = 0.12 * Math.min(d.w, pw)
    const minTouchY = 0.12 * Math.min(d.h, ph)

    // 1) Top & Bottom rails of display d
    for (const side of ['top', 'bottom'] as const) {
      const py = side === 'top' ? d.y - ph : d.y + d.h
      const fullMinX = d.x - pw + minTouchX
      const fullMaxX = d.x + d.w - minTouchX
      const cx = d.x + (d.w - pw) / 2

      const forbidden: Array<[number, number]> = []
      for (const m of displays) {
        if (py < m.y + m.h - 1 && py + ph > m.y + 1) {
          forbidden.push([m.x - pw + 0.5, m.x + m.w - 0.5])
        }
      }

      for (const [segLo, segHi] of subtractIntervals(fullMinX, fullMaxX, forbidden)) {
        let sx = clampVal(rawX, segLo, segHi)
        let guideX: number | null = null

        const alignPoints = [
          { val: cx, guide: d.x + d.w / 2 },
          { val: d.x, guide: d.x },
          { val: d.x + d.w - pw, guide: d.x + d.w },
        ]
        for (const m of displays) {
          alignPoints.push({ val: m.x - pw, guide: m.x })
          alignPoints.push({ val: m.x + m.w, guide: m.x + m.w })
        }
        for (const ap of alignPoints) {
          if (ap.val >= segLo - 1 && ap.val <= segHi + 1 && Math.abs(sx - ap.val) <= snapThreshPhys) {
            sx = clampVal(ap.val, segLo, segHi)
            guideX = ap.guide
            break
          }
        }

        const dist = Math.hypot(rawX - sx, rawY - py) * pxScale
        const slide = sx >= cx ? (sx - cx) / Math.max(1, fullMaxX - cx) : (sx - cx) / Math.max(1, cx - fullMinX)
        if (!best || dist < best.distPx) {
          best = {
            targetId: d.id,
            side,
            slide: clampVal(slide, -1, 1),
            rect: { x: sx, y: py, w: pw, h: ph },
            distPx: dist,
            guidePhysX: guideX,
            guidePhysY: null,
          }
        }
      }
    }

    // 2) Left & Right rails of display d
    for (const side of ['left', 'right'] as const) {
      const px = side === 'left' ? d.x - pw : d.x + d.w
      const fullMinY = d.y - ph + minTouchY
      const fullMaxY = d.y + d.h - minTouchY
      const cy = d.y + (d.h - ph) / 2

      const forbidden: Array<[number, number]> = []
      for (const m of displays) {
        if (px < m.x + m.w - 1 && px + pw > m.x + 1) {
          forbidden.push([m.y - ph + 0.5, m.y + m.h - 0.5])
        }
      }

      for (const [segLo, segHi] of subtractIntervals(fullMinY, fullMaxY, forbidden)) {
        let sy = clampVal(rawY, segLo, segHi)
        let guideY: number | null = null

        const alignPoints = [
          { val: cy, guide: d.y + d.h / 2 },
          { val: d.y, guide: d.y },
          { val: d.y + d.h - ph, guide: d.y + d.h },
        ]
        for (const m of displays) {
          alignPoints.push({ val: m.y - ph, guide: m.y })
          alignPoints.push({ val: m.y + m.h, guide: m.y + m.h })
        }
        for (const ap of alignPoints) {
          if (ap.val >= segLo - 1 && ap.val <= segHi + 1 && Math.abs(sy - ap.val) <= snapThreshPhys) {
            sy = clampVal(ap.val, segLo, segHi)
            guideY = ap.guide
            break
          }
        }

        const dist = Math.hypot(rawX - px, rawY - sy) * pxScale
        const slide = sy >= cy ? (sy - cy) / Math.max(1, fullMaxY - cy) : (sy - cy) / Math.max(1, cy - fullMinY)
        if (!best || dist < best.distPx) {
          best = {
            targetId: d.id,
            side,
            slide: clampVal(slide, -1, 1),
            rect: { x: px, y: sy, w: pw, h: ph },
            distPx: dist,
            guidePhysX: null,
            guidePhysY: guideY,
          }
        }
      }
    }
  }

  if (best) return best
  const fallbackRect = computePeerPhysRect(displays, pw, ph, cfg.value.layout)
  return {
    targetId: displays[0].id,
    side: cfg.value.layout.side,
    slide: cfg.value.layout.slide,
    rect: fallbackRect,
    distPx: 0,
    guidePhysX: null,
    guidePhysY: null,
  }
}

const isDragging = ref(false)
const freePhysPos = reactive({ x: 0, y: 0 })
const liveSnap = ref<SnapResult | null>(null)
const lockedCamera = ref<{ scale: number; ox: number; oy: number } | null>(null)
let dragStartClient = { x: 0, y: 0 }
let dragStartPhys = { x: 0, y: 0 }

const activeDockedPhys = computed<PhysRect>(() => {
  if (isDragging.value && liveSnap.value) {
    return liveSnap.value.rect
  }
  return computePeerPhysRect(hostDisplays.value, peerPhysSize.value.w, peerPhysSize.value.h, cfg.value.layout)
})

// Auto-fit camera that centers [All Host Displays + Peer Display] symmetrically inside the canvas
const autoCamera = computed(() => {
  const rects: PhysRect[] = [...hostDisplays.value, activeDockedPhys.value]
  let minX = Infinity
  let minY = Infinity
  let maxX = -Infinity
  let maxY = -Infinity
  for (const r of rects) {
    if (r.x < minX) minX = r.x
    if (r.y < minY) minY = r.y
    if (r.x + r.w > maxX) maxX = r.x + r.w
    if (r.y + r.h > maxY) maxY = r.y + r.h
  }
  const spanW = Math.max(1000, maxX - minX)
  const spanH = Math.max(800, maxY - minY)
  const padX = 64
  const padY = 52
  const scale = Math.min((canvasW.value - padX) / spanW, (canvasH - padY) / spanH, 0.082)
  const ox = (canvasW.value - spanW * scale) / 2 - minX * scale
  const oy = (canvasH - spanH * scale) / 2 - minY * scale
  return { scale, ox, oy }
})

const cam = computed(() => (isDragging.value && lockedCamera.value ? lockedCamera.value : autoCamera.value))

function physToBoxStyle(r: PhysRect, inset = 1.2) {
  const c = cam.value
  return {
    left: `${Math.round(r.x * c.scale + c.ox + inset)}px`,
    top: `${Math.round(r.y * c.scale + c.oy + inset)}px`,
    width: `${Math.max(48, Math.round(r.w * c.scale - inset * 2))}px`,
    height: `${Math.max(34, Math.round(r.h * c.scale - inset * 2))}px`,
  }
}

const showDetachedGhost = computed(() => isDragging.value && liveSnap.value !== null && liveSnap.value.distPx > 38)

const peerBoxStyle = computed(() => {
  const r = showDetachedGhost.value
    ? { x: freePhysPos.x, y: freePhysPos.y, w: peerPhysSize.value.w, h: peerPhysSize.value.h }
    : activeDockedPhys.value
  return physToBoxStyle(r)
})

const ghostBoxStyle = computed(() => physToBoxStyle(activeDockedPhys.value))

// Compute ALL glowing blue crossing seams where Peer touches ANY Host display (including L-corners!)
const crossingSeams = computed(() => {
  const p = activeDockedPhys.value
  const c = cam.value
  const seams: Array<{ left: string; top: string; width: string; height: string }> = []
  const tol = 8

  for (const d of hostDisplays.value) {
    // Horizontal seams (Peer bottom == d.top OR Peer top == d.bottom)
    if (Math.abs(p.y + p.h - d.y) <= tol || Math.abs(p.y - (d.y + d.h)) <= tol) {
      const x1 = Math.max(p.x, d.x)
      const x2 = Math.min(p.x + p.w, d.x + d.w)
      if (x2 - x1 > 20) {
        const seamY = Math.abs(p.y + p.h - d.y) <= tol ? d.y : d.y + d.h
        seams.push({
          left: `${Math.round(x1 * c.scale + c.ox + 3)}px`,
          top: `${Math.round(seamY * c.scale + c.oy - 1.5)}px`,
          width: `${Math.max(8, Math.round((x2 - x1) * c.scale - 6))}px`,
          height: '3px',
        })
      }
    }
    // Vertical seams (Peer right == d.left OR Peer left == d.right)
    if (Math.abs(p.x + p.w - d.x) <= tol || Math.abs(p.x - (d.x + d.w)) <= tol) {
      const y1 = Math.max(p.y, d.y)
      const y2 = Math.min(p.y + p.h, d.y + d.h)
      if (y2 - y1 > 20) {
        const seamX = Math.abs(p.x + p.w - d.x) <= tol ? d.x : d.x + d.w
        seams.push({
          left: `${Math.round(seamX * c.scale + c.ox - 1.5)}px`,
          top: `${Math.round(y1 * c.scale + c.oy + 3)}px`,
          width: '3px',
          height: `${Math.max(8, Math.round((y2 - y1) * c.scale - 6))}px`,
        })
      }
    }
  }
  return seams
})

const guideLineX = computed(() => {
  if (!isDragging.value || liveSnap.value?.guidePhysX === null || liveSnap.value?.guidePhysX === undefined) {
    return null
  }
  return Math.round(liveSnap.value.guidePhysX * cam.value.scale + cam.value.ox)
})

const guideLineY = computed(() => {
  if (!isDragging.value || liveSnap.value?.guidePhysY === null || liveSnap.value?.guidePhysY === undefined) {
    return null
  }
  return Math.round(liveSnap.value.guidePhysY * cam.value.scale + cam.value.oy)
})

function measureCanvas() {
  if (canvasRef.value && canvasRef.value.clientWidth > 0) {
    canvasW.value = canvasRef.value.clientWidth
  }
}

let dragInvert = false

function onMonitorPointerDown(invert: boolean, e: PointerEvent) {
  if (!isServer.value) return
  measureCanvas()
  dragInvert = invert
  lockedCamera.value = { ...autoCamera.value }
  const cur = computePeerPhysRect(hostDisplays.value, peerPhysSize.value.w, peerPhysSize.value.h, cfg.value.layout)
  dragStartClient = { x: e.clientX, y: e.clientY }
  dragStartPhys = { x: cur.x, y: cur.y }
  freePhysPos.x = cur.x
  freePhysPos.y = cur.y
  liveSnap.value = projectPhysToOuterSilhouette(cur.x, cur.y, lockedCamera.value.scale)
  isDragging.value = true
  ;(e.currentTarget as HTMLElement)?.setPointerCapture(e.pointerId)
}

function onMonitorPointerMove(e: PointerEvent) {
  if (!isDragging.value || !lockedCamera.value) return
  const scale = lockedCamera.value.scale
  const dxPhys = ((e.clientX - dragStartClient.x) / scale) * (dragInvert ? -1 : 1)
  const dyPhys = ((e.clientY - dragStartClient.y) / scale) * (dragInvert ? -1 : 1)
  const rawX = dragStartPhys.x + dxPhys
  const rawY = dragStartPhys.y + dyPhys
  freePhysPos.x = rawX
  freePhysPos.y = rawY
  liveSnap.value = projectPhysToOuterSilhouette(rawX, rawY, scale)
}

async function onMonitorPointerUp(e: PointerEvent) {
  if (!isDragging.value) return
  try {
    ;(e.currentTarget as HTMLElement)?.releasePointerCapture(e.pointerId)
  } catch {
    // ignore
  }
  const snap = liveSnap.value
  isDragging.value = false
  liveSnap.value = null
  lockedCamera.value = null
  if (!snap) return

  const nextLayout: ScreenLayout = {
    targetId: snap.targetId,
    side: snap.side,
    slide: Math.round(snap.slide * 1000) / 1000,
  }
  const prev = cfg.value.layout
  if (
    nextLayout.targetId === prev.targetId &&
    nextLayout.side === prev.side &&
    Math.abs(nextLayout.slide - prev.slide) < 0.004
  ) {
    return
  }

  cfg.value.layout = nextLayout
  try {
    const state = await apiPost('/api/layout/update', nextLayout)
    applyState(state)
  } catch (err: any) {
    toast(err.message)
  }
}

async function resetCenterAlign() {
  if (!isServer.value) return
  const nextLayout: ScreenLayout = {
    targetId: cfg.value.layout.targetId,
    side: cfg.value.layout.side,
    slide: 0,
  }
  cfg.value.layout = nextLayout
  try {
    const state = await apiPost('/api/layout/update', nextLayout)
    applyState(state)
  } catch (err: any) {
    toast(err.message)
  }
}

watch(nav, async (val) => {
  if (val === 'screen') {
    await nextTick()
    measureCanvas()
  }
})

// ==================== ACTIONS ====================
async function toggleMainShare() {
  try {
    const state = await apiPost('/api/share/toggle', { enabled: !cfg.value.shareEnabled })
    applyState(state)
  } catch (e: any) {
    toast(e.message)
  }
}

async function requestAccessibility() {
  await apiPost('/api/kvm/trust')
}

async function openDownloadsDir() {
  await apiPost('/api/reveal-downloads')
}

async function togglePortNode(port: number, nextShared: boolean) {
  if (nextShared) {
    const idx = bridge.value.detectedPorts.findIndex((p) => p.port === port)
    if (idx >= 0) {
      const item = { ...bridge.value.detectedPorts[idx], shared: true }
      bridge.value.detectedPorts.splice(idx, 1)
      bridge.value.sharedPorts.push(item)
      bridge.value.sharedPorts.sort((a, b) => a.port - b.port)
    }
  } else {
    const idx = bridge.value.sharedPorts.findIndex((p) => p.port === port)
    if (idx >= 0) {
      const item = { ...bridge.value.sharedPorts[idx], shared: false, activeTunnels: 0 }
      bridge.value.sharedPorts.splice(idx, 1)
      if (!item.manual) {
        bridge.value.detectedPorts.push(item)
        bridge.value.detectedPorts.sort((a, b) => a.port - b.port)
      }
    }
  }

  try {
    const state = await apiPost('/api/ports/share', { port, shared: nextShared })
    applyState(state)
  } catch (e: any) {
    toast(e.message)
  }
}

async function handlePortInputEnter() {
  const p = Number(queryOrPort.value.trim())
  if (Number.isInteger(p) && p > 0 && p <= 65535) {
    queryOrPort.value = ''
    await togglePortNode(p, true)
  }
}

const filteredAvailableNodes = computed(() => {
  const q = queryOrPort.value.trim().toLowerCase()
  if (!q) return bridge.value.detectedPorts
  return bridge.value.detectedPorts.filter(
    (n) => String(n.port).includes(q) || n.processName.toLowerCase().includes(q)
  )
})

const connectedClientNodes = computed(() =>
  bridge.value.clientPorts.filter((p) => !p.disconnectedByUser)
)
const disconnectedClientNodes = computed(() =>
  bridge.value.clientPorts.filter((p) => p.disconnectedByUser)
)

async function toggleClientNode(port: number, disconnect: boolean) {
  try {
    const state = await apiPost('/api/client/disconnect', { port, disconnected: disconnect })
    applyState(state)
  } catch (e: any) {
    toast(e.message)
  }
}

async function openNodeBrowser(port: number) {
  await apiPost('/api/open-url', { url: `http://localhost:${port}` })
}

async function saveSettings() {
  try {
    const state = await apiPost('/api/config/save', draft)
    applyState(state)
    toast('已保存')
  } catch (e: any) {
    toast(e.message)
  }
}

async function toggleMacKeymap() {
  draft.macKeymap = !draft.macKeymap
  await saveSettings()
}

async function toggleHandoffEnabled() {
  draft.handoffEnabled = !draft.handoffEnabled
  await saveSettings()
}

async function toggleHandoffCloseSource() {
  draft.handoffCloseSource = !draft.handoffCloseSource
  await saveSettings()
}

async function quitApp() {
  await apiPost('/api/quit')
}

let es: EventSource | null = null
let ro: ResizeObserver | null = null

onMounted(async () => {
  measureCanvas()
  if (canvasRef.value) {
    ro = new ResizeObserver(() => measureCanvas())
    ro.observe(canvasRef.value)
  }

  try {
    const res = await fetch('/api/state')
    if (res.ok) applyState(await res.json())
  } catch {
    // ignore
  }

  es = new EventSource('/api/events')
  es.onmessage = (ev) => {
    try {
      applyState(JSON.parse(ev.data))
    } catch {
      // ignore
    }
  }
})

onUnmounted(() => {
  es?.close()
  ro?.disconnect()
})
</script>

<template>
  <div class="layout">
    <!-- Minimal Clash-Style Sidebar -->
    <aside class="sidebar">
      <div class="brand">
        <div class="brand-row">
          <svg class="brand-logo" viewBox="0 0 64 64" aria-hidden="true">
            <defs>
              <linearGradient id="dl-brand-grad" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stop-color="#0A8CFF" />
                <stop offset="100%" stop-color="#0068DC" />
              </linearGradient>
            </defs>
            <rect x="3" y="3" width="58" height="58" rx="14.5" fill="url(#dl-brand-grad)" />
            <rect x="23" y="14" width="28" height="21" rx="2.6" fill="none" stroke="#FFFFFF" stroke-width="3.8" />
            <rect x="13" y="27" width="28" height="22" rx="2.6" fill="#FFFFFF" />
            <rect x="17" y="32" width="20" height="13" rx="1.2" fill="#E1F0FF" />
          </svg>
          <div class="brand-name">DeskLink</div>
        </div>
        <div class="brand-status">
          <span
            class="dot"
            :class="{ remote: kvm.remoteActive, on: !kvm.remoteActive && isConnected }"
          ></span>
          <span v-if="kvm.remoteActive">跨屏控制中</span>
          <span v-else-if="isConnected" class="mono">
            已连接{{ kvm.connected ? ` · ${kvm.latencyMs}ms` : '' }}
          </span>
          <span v-else>等待连接</span>
        </div>
      </div>

      <nav class="nav-list">
        <button
          class="nav-item"
          :class="{ active: nav === 'screen' }"
          @click="nav = 'screen'"
        >
          <span>屏幕共享</span>
        </button>

        <button
          class="nav-item"
          :class="{ active: nav === 'ports' }"
          @click="nav = 'ports'"
        >
          <span>端口转发</span>
          <span class="nav-count" v-if="activeNodeCount > 0">{{ activeNodeCount }}</span>
        </button>

        <button
          class="nav-item"
          :class="{ active: nav === 'settings' }"
          @click="nav = 'settings'"
        >
          <span>设置</span>
        </button>
      </nav>

      <div class="sidebar-footer mono">
        {{ cfg.deviceName }}
      </div>
    </aside>

    <!-- ==================== VIEW 1: TRUE MULTI-DISPLAY 2D ARRANGEMENT ==================== -->
    <main class="content" v-if="nav === 'screen'">
      <div class="view-header">
        <span class="view-title">屏幕共享</span>
        <div class="header-tools">
          <button
            v-if="isServer && !kvm.accessibilityTrusted"
            class="btn-warn"
            @click="requestAccessibility"
          >
            授权辅助功能
          </button>
          <button class="btn-text" @click="openDownloadsDir">打开下载目录</button>
          <button
            class="switch"
            :class="{ checked: cfg.shareEnabled }"
            @click="toggleMainShare"
            title="开启/关闭键鼠、剪贴板与下载目录共享"
          ></button>
        </div>
      </div>

      <div class="screen-card">
        <div class="display-canvas" ref="canvasRef" v-if="isServer">
          <!-- Magnetic Alignment Guide Lines -->
          <div
            v-if="guideLineX !== null"
            class="align-guide vertical"
            :style="{ left: `${guideLineX}px` }"
          ></div>
          <div
            v-if="guideLineY !== null"
            class="align-guide horizontal"
            :style="{ top: `${guideLineY}px` }"
          ></div>

          <div v-if="showDetachedGhost" class="monitor-ghost" :style="ghostBoxStyle"></div>

          <!-- Glowing Active Crossing Seams (supports L-corner dual-edge contact!) -->
          <div
            v-for="(seam, idx) in crossingSeams"
            :key="idx"
            class="crossing-seam"
            :class="{ live: isDragging }"
            :style="seam"
          ></div>

          <!-- All Real Local Host Displays (e.g. Mac External Monitor + MacBook Built-in) -->
          <div
            v-for="(d, idx) in hostDisplays"
            :key="d.id"
            class="monitor"
            :class="{ primary: d.main }"
            :style="physToBoxStyle(d)"
            @pointerdown="onMonitorPointerDown(true, $event)"
            @pointermove="onMonitorPointerMove"
            @pointerup="onMonitorPointerUp"
            @pointercancel="onMonitorPointerUp"
            @dblclick="resetCenterAlign"
          >
            <div class="mon-name">
              {{ hostDisplays.length > 1 ? (d.main ? 'Mac 主屏' : `Mac 扩展屏 ${idx + 1}`) : cfg.deviceName }}
            </div>
            <div class="mon-meta mono">{{ Math.round(d.w) }}×{{ Math.round(d.h) }}</div>
          </div>

          <!-- Remote Windows Peer Display -->
          <div
            class="monitor secondary"
            :class="{ dragging: isDragging && !dragInvert, 'remote-focus': kvm.remoteActive }"
            :style="peerBoxStyle"
            @pointerdown="onMonitorPointerDown(false, $event)"
            @pointermove="onMonitorPointerMove"
            @pointerup="onMonitorPointerUp"
            @pointercancel="onMonitorPointerUp"
            @dblclick="resetCenterAlign"
          >
            <div class="mon-name">{{ peerDisplayTitle }}</div>
            <div class="mon-meta mono">{{ peerPhysSize.w }}×{{ peerPhysSize.h }}</div>
          </div>

          <div class="canvas-hint">
            {{ cfg.handoffEnabled ? '拖动屏幕调整位置 · 拖拽窗口过界或按 ⌃⌥⌘H 投放至客户端' : '沿任意屏幕边缘或转角自由拖动 · 双击居中对齐' }}
          </div>
        </div>

        <div class="display-canvas" v-else style="display: flex; align-items: center; justify-content: center">
          <div
            class="monitor primary"
            :class="{ 'remote-focus': kvm.remoteActive }"
            style="position: static; width: 164px; height: 88px; cursor: default"
          >
            <div class="mon-name">{{ bridge.remoteServerName || cfg.remoteHost || '未配置主机' }}</div>
            <div class="mon-meta">{{ cfg.shareEnabled ? (isConnected ? '已接入主机' : '等待主机...') : '已暂停' }}</div>
          </div>
        </div>

        <div class="screen-footer">
          <div class="footer-item">
            <span class="dot" :class="{ on: cfg.shareEnabled && isConnected }"></span>
            <span>{{ cfg.shareEnabled ? '键鼠、文件剪贴板与下载目录同步中' : '共享已暂停' }}</span>
            <span v-if="kvm.lastHandoff" class="footer-file mono" :title="kvm.lastHandoff">投放: {{ kvm.lastHandoff }}</span>
            <span v-else-if="bridge.lastSyncedFile" class="footer-file mono">{{ bridge.lastSyncedFile }}</span>
          </div>
          <span class="mono" v-if="isServer && kvm.localIPs.length">{{ kvm.localIPs[0] }}</span>
        </div>
      </div>
    </main>

    <!-- ==================== VIEW 2: CLASH-STYLE PORT NODES ==================== -->
    <main class="content" v-else-if="nav === 'ports'">
      <div class="view-header">
        <span class="view-title">端口转发</span>
        <div class="header-tools" v-if="isServer">
          <input
            class="input-clean mono"
            v-model="queryOrPort"
            placeholder="筛选或输入端口回车添加"
            style="width: 185px"
            @keyup.enter="handlePortInputEnter"
          />
        </div>
      </div>

      <!-- SERVER NODE GRID -->
      <template v-if="isServer">
        <div class="node-group" v-if="bridge.sharedPorts.length > 0">
          <div class="group-label">
            <span>已共享 ({{ bridge.sharedPorts.length }})</span>
          </div>
          <div class="node-grid">
            <div
              class="node-card active"
              v-for="item in bridge.sharedPorts"
              :key="item.port"
              @click="togglePortNode(item.port, false)"
            >
              <div class="node-top">
                <span class="node-port mono">:{{ item.port }}</span>
                <span class="dot on"></span>
              </div>
              <div class="node-bottom">
                <span class="node-proc mono">{{ item.processName }}</span>
                <span class="node-state mono">
                  {{ item.activeTunnels > 0 ? `${item.activeTunnels} 连接` : '已共享' }}
                </span>
              </div>
            </div>
          </div>
        </div>

        <div class="node-group">
          <div class="group-label">
            <span>本地节点 ({{ filteredAvailableNodes.length }})</span>
          </div>
          <div v-if="filteredAvailableNodes.length === 0" class="empty-hint">
            暂无可共享的本地服务端口
          </div>
          <div class="node-grid" v-else>
            <div
              class="node-card"
              v-for="item in filteredAvailableNodes"
              :key="item.port"
              @click="togglePortNode(item.port, true)"
            >
              <div class="node-top">
                <span class="node-port mono">:{{ item.port }}</span>
              </div>
              <div class="node-bottom">
                <span class="node-proc mono">{{ item.processName }}</span>
                <span class="node-state">点击共享</span>
              </div>
            </div>
          </div>
        </div>
      </template>

      <!-- CLIENT NODE GRID -->
      <template v-else>
        <div class="node-group">
          <div class="group-label">
            <span>活动节点 ({{ connectedClientNodes.length }})</span>
          </div>
          <div v-if="connectedClientNodes.length === 0" class="empty-hint">
            {{ bridge.controlConnected ? '主机尚未点选共享端口节点' : '等待连接主机...' }}
          </div>
          <div class="node-grid" v-else>
            <div
              class="node-card"
              :class="item.listening ? 'active' : 'error'"
              v-for="item in connectedClientNodes"
              :key="item.port"
              @click="toggleClientNode(item.port, true)"
            >
              <div class="node-top">
                <span class="node-port mono">:{{ item.port }}</span>
                <button
                  v-if="item.listening"
                  class="node-open"
                  @click.stop="openNodeBrowser(item.port)"
                  title="浏览器打开 localhost"
                >
                  打开 ↗
                </button>
              </div>
              <div class="node-bottom">
                <span class="node-proc mono">{{ item.processName }}</span>
                <span class="node-state">
                  {{ item.listening ? 'localhost' : '端口占用' }}
                </span>
              </div>
            </div>
          </div>
        </div>

        <div class="node-group" v-if="disconnectedClientNodes.length > 0">
          <div class="group-label">
            <span>已断开 ({{ disconnectedClientNodes.length }})</span>
          </div>
          <div class="node-grid">
            <div
              class="node-card"
              v-for="item in disconnectedClientNodes"
              :key="item.port"
              @click="toggleClientNode(item.port, false)"
            >
              <div class="node-top">
                <span class="node-port mono">:{{ item.port }}</span>
              </div>
              <div class="node-bottom">
                <span class="node-proc mono">{{ item.processName }}</span>
                <span class="node-state">点击重连</span>
              </div>
            </div>
          </div>
        </div>
      </template>
    </main>

    <!-- ==================== VIEW 3: SETTINGS ==================== -->
    <main class="content" v-else>
      <div class="view-header">
        <span class="view-title">设置</span>
        <button class="btn-text" @click="saveSettings">保存</button>
      </div>

      <div class="form-card">
        <div class="form-row">
          <span>角色模式</span>
          <select class="input-clean" v-model="draft.role">
            <option value="server">主机 (Server)</option>
            <option value="client">客户端 (Client)</option>
          </select>
        </div>

        <div class="form-row">
          <span>本机名称</span>
          <input class="input-clean mono" v-model="draft.deviceName" style="width: 190px" />
        </div>

        <div class="form-row" v-if="draft.role === 'client'">
          <span>主机 IP 地址</span>
          <input
            class="input-clean mono"
            v-model="draft.remoteHost"
            placeholder="192.168.x.x"
            style="width: 190px"
          />
        </div>

        <div class="form-row" v-if="draft.role === 'server'">
          <div class="row-label">
            <span>Mac 键位习惯映射</span>
            <span class="row-sub">跨屏控制 Windows 时将 ⌘ 映射为 Ctrl、⌥ 映射为 Alt</span>
          </div>
          <button
            class="switch"
            :class="{ checked: draft.macKeymap }"
            @click="toggleMacKeymap"
          ></button>
        </div>

        <div class="form-row" v-if="draft.role === 'server'">
          <div class="row-label">
            <span>跨屏窗口与网页投放</span>
            <span class="row-sub">拖拽浏览器/文档/应用撞击跨屏边或按 ⌃⌥⌘H 投放到客户端运行</span>
          </div>
          <button
            class="switch"
            :class="{ checked: draft.handoffEnabled }"
            @click="toggleHandoffEnabled"
          ></button>
        </div>

        <div class="form-row" v-if="draft.role === 'server' && draft.handoffEnabled">
          <div class="row-label">
            <span>投放后关闭本机原页面释放内存</span>
            <span class="row-sub">浏览器标签或文档投放到客户端后自动关闭 Mac 原窗口</span>
          </div>
          <button
            class="switch"
            :class="{ checked: draft.handoffCloseSource }"
            @click="toggleHandoffCloseSource"
          ></button>
        </div>

        <div class="form-row">
          <span class="row-sub">关闭窗口默认保持后台运行</span>
          <button class="btn-danger-text" @click="quitApp">退出程序</button>
        </div>
      </div>
    </main>

    <div class="toast" v-if="toastMsg">{{ toastMsg }}</div>
  </div>
</template>
