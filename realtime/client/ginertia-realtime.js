// ginertia-realtime.js — client for github.com/java1001/ginertia/realtime.
// Copy this file into your frontend (like vite-plugin-ginertia.js). No deps.
//
//   import { router } from '@inertiajs/svelte'   // or @inertiajs/vue3 / react
//   import { connectRealtime } from './ginertia-realtime.js'
//
//   const rt = connectRealtime({ router, channels: ['users'] })   // SSE (or transport: 'websocket')
//   rt.on('chat.message', (ev) => messages.push(ev.data))
//   ...
//   rt.close()
//
// Events whose `reload` lists props trigger router.reload({ only }) — several
// events arriving close together are merged into one request. After a
// reconnect the page props are reloaded, so events missed while offline are
// never lost.

const DEFAULT_URLS = { sse: '/realtime/sse', websocket: '/realtime/ws' }

/**
 * @param {object} opts
 * @param {object}   opts.router            Inertia router (reload is called on it)
 * @param {string[]} [opts.channels]        channels to join
 * @param {'sse'|'websocket'} [opts.transport='sse']
 * @param {string}   [opts.url]             endpoint path or ws(s):// URL (default /realtime/sse, /realtime/ws)
 * @param {boolean}  [opts.reloadOnReconnect=true]
 * @param {number}   [opts.reconnectJitter=3000]  spread the post-reconnect reload over 0..N ms so
 *                                          hundreds of tabs don't hit the server at the same instant
 * @param {number}   [opts.debounce=50]     ms to merge reloads
 * @param {object}   [opts.reloadOptions]   extra router.reload options. Use { reset: ['users'] } for
 *                                          props rendered with ginertia.Merge, so a reload replaces
 *                                          the list instead of appending to it
 * @param {(ev:object)=>void} [opts.onEvent]  every event
 * @param {(status:string)=>void} [opts.onStatus]  'connecting'|'open'|'reconnecting'|'closed'
 * @param {(err:{channel?:string,error:string})=>void} [opts.onError]
 */
export function connectRealtime(opts = {}) {
  const {
    router,
    transport = 'sse',
    reloadOnReconnect = true,
    reconnectJitter = 3000,
    debounce = 50,
    reloadOptions = {},
    onEvent,
    onStatus = () => {},
    onError = (e) => console.warn('[realtime]', e),
  } = opts
  if (!['sse', 'websocket'].includes(transport)) {
    throw new Error(`[realtime] unknown transport "${transport}"`)
  }
  const url = opts.url ?? DEFAULT_URLS[transport]
  const channels = new Set(opts.channels ?? [])
  const listeners = new Map() // event name -> Set<fn>
  let closed = false

  // --- reload batching -------------------------------------------------------
  let pending = null
  let timer = null
  function queueReload(props) {
    if (!router || !props?.length) return
    pending ??= new Set()
    for (const p of props) pending.add(p)
    clearTimeout(timer)
    timer = setTimeout(() => {
      const only = [...pending]
      pending = null
      doReload(only)
    }, debounce)
  }

  // Inertia sends `reset` keys as part of `only`, so a full reload can't carry
  // them: reload everything first, then reset the merge props on their own.
  function doReload(only) {
    const { reset = [], ...rest } = reloadOptions
    if (only.includes('*')) {
      router.reload({
        ...rest,
        onSuccess: (...a) => {
          rest.onSuccess?.(...a)
          if (reset.length) router.reload({ ...rest, only: reset, reset })
        },
      })
      return
    }
    const r = reset.filter((p) => only.includes(p))
    router.reload({ ...rest, only, ...(r.length ? { reset: r } : {}) })
  }

  function handle(ev) {
    if (!ev || typeof ev !== 'object') return
    try {
      onEvent?.(ev)
      listeners.get(ev.event)?.forEach((fn) => fn(ev))
      listeners.get('*')?.forEach((fn) => fn(ev))
    } finally {
      queueReload(ev.reload)
    }
  }

  let everOpened = false
  let jitterTimer = null
  function opened() {
    if (everOpened && reloadOnReconnect) {
      // After a server restart every open tab reconnects at once; spread
      // their reloads so the server and database see a ramp, not a spike.
      clearTimeout(jitterTimer)
      jitterTimer = setTimeout(() => queueReload(['*']), Math.random() * reconnectJitter)
    }
    everOpened = true
    onStatus('open')
  }

  // --- transports --------------------------------------------------------------
  const impl = { sse: sseTransport, websocket: wsTransport }[transport]()

  function sseTransport() {
    let es = null
    let refused = 0
    let retry = null
    let reopened = false
    function open(fresh) {
      if (fresh) { // manual reopen (join/leave), not a reconnect
        // Events published while the old stream is closed and the new one is
        // connecting are not delivered: reload once it is open.
        reopened = everOpened
        everOpened = false
        refused = 0
      }
      clearTimeout(retry)
      es?.close()
      es = null
      if (closed || channels.size === 0) return
      const qs = [...channels].map((c) => 'channel=' + encodeURIComponent(c)).join('&')
      onStatus('connecting')
      es = new EventSource(url + (url.includes('?') ? '&' : '?') + qs)
      es.onopen = () => {
        refused = 0
        if (reopened && reloadOnReconnect) queueReload(['*'])
        reopened = false
        opened()
      }
      es.onmessage = (m) => {
        try { handle(JSON.parse(m.data)) } catch (e) { onError({ error: String(e) }) }
      }
      es.onerror = () => {
        // CLOSED: the server refused (403/400) — EventSource won't retry.
        if (es?.readyState === EventSource.CLOSED) {
          // Refused (403 forbidden, 429/503 too many connections, 400): EventSource
          // won't retry. Try again slowly (5s → 60s) in case it was temporary.
          onError({ error: 'connection refused (forbidden, invalid channel or too many connections)' })
          if (closed) return
          onStatus('reconnecting')
          const delay = Math.min(60000, 5000 * 2 ** refused++) * (0.5 + Math.random() / 2)
          retry = setTimeout(() => open(false), delay)
        } else {
          onStatus('reconnecting')
        }
      }
    }
    open(true)
    return {
      join: () => open(true),
      leave: () => open(true),
      close: () => { clearTimeout(retry); es?.close(); es = null },
    }
  }

  function wsTransport() {
    let ws = null
    let attempt = 0
    let retry = null
    const send = (m) => ws?.readyState === WebSocket.OPEN && ws.send(JSON.stringify(m))
    function wsURL() {
      if (/^wss?:\/\//.test(url)) return url
      const proto = location.protocol === 'https:' ? 'wss://' : 'ws://'
      return proto + location.host + url
    }
    function open() {
      if (closed || ws || channels.size === 0) return
      onStatus(everOpened ? 'reconnecting' : 'connecting')
      ws = new WebSocket(wsURL())
      ws.onopen = () => {
        attempt = 0
        for (const c of channels) send({ type: 'subscribe', channel: c })
        opened()
      }
      ws.onmessage = (m) => {
        let msg
        try { msg = JSON.parse(m.data) } catch { return }
        if (msg.type === 'event') handle(msg)
        else if (msg.type === 'error') onError({ channel: msg.channel, error: msg.error })
      }
      ws.onclose = (e) => {
        ws = null
        if (closed) return onStatus('closed')
        if (e.code === 1008) {
          // Policy violation (no channel allowed, too many refused subscriptions):
          // reconnecting would just be refused again.
          onError({ error: e.reason || 'closed by server (policy)' })
          return onStatus('closed')
        }
        // exponential backoff with jitter, 0.5s .. 15s
        const delay = Math.min(15000, 500 * 2 ** attempt++) * (0.5 + Math.random() / 2)
        onStatus('reconnecting')
        retry = setTimeout(open, delay)
      }
    }
    open()
    return {
      join: (c) => (ws ? send({ type: 'subscribe', channel: c }) : open()),
      leave: (c) => send({ type: 'unsubscribe', channel: c }),
      close: () => { clearTimeout(retry); ws?.close(1000) },
    }
  }

  return {
    /** Listen for a named event ('*' for all). Returns an unsubscribe function. */
    on(name, fn) {
      if (!listeners.has(name)) listeners.set(name, new Set())
      listeners.get(name).add(fn)
      return () => listeners.get(name)?.delete(fn)
    },
    join(channel) {
      if (channels.has(channel)) return
      channels.add(channel)
      impl.join(channel)
    },
    leave(channel) {
      if (!channels.delete(channel)) return
      impl.leave(channel)
    },
    get channels() { return [...channels] },
    close() {
      closed = true
      clearTimeout(timer)
      clearTimeout(jitterTimer)
      impl.close()
      onStatus('closed')
    },
  }
}
