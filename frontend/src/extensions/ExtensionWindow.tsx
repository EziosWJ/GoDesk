import { useLayoutEffect, useRef } from 'react'
import { extensionWebPath } from './api'
import { desktopMethods, desktopProtocol, DesktopRequestError, jsonObject, type ExtensionBridge } from './desktop'
import './styles.css'

export type DesktopRequest = (method: string, params: unknown, signal: AbortSignal) => Promise<unknown>

export function ExtensionWindow({ plugin, bridge, request }: {
  plugin: { id: string; name: string }
  bridge: ExtensionBridge
  request: DesktopRequest
}) {
  const frame = useRef<HTMLIFrameElement>(null)
  const latestRequest = useRef(request)
  const webPath = extensionWebPath(plugin.id)

  useLayoutEffect(() => {
    latestRequest.current = request
  }, [request])

  useLayoutEffect(() => {
    const iframe = frame.current!
    const origin = window.location.origin
    let peer: { document: Document; lifetime: AbortController; requests: Set<string | number> } | undefined

    function currentDocument() {
      const document = iframe.contentDocument
      if (document?.location?.pathname.startsWith(webPath)) return document
    }

    function post(message: Record<string, unknown>) {
      iframe.contentWindow?.postMessage({ ...desktopProtocol, ...message }, origin)
    }

    function deliver() {
      if (!peer || peer.document !== currentDocument()) return
      for (const action of bridge.drain()) post({ type: 'action', ...action })
    }
    const disconnect = bridge.connect(deliver)

    function receive(event: MessageEvent<unknown>) {
      if (event.source !== iframe.contentWindow || event.origin === 'null' || event.origin !== origin) return
      const { data } = event
      if (!jsonObject(data) || data.channel !== desktopProtocol.channel || data.version !== desktopProtocol.version) return
      const document = currentDocument()
      if (!document) return

      if (data.type === 'hello') {
        if (peer?.document !== document) {
          peer?.lifetime.abort()
          peer = { document, lifetime: new AbortController(), requests: new Set() }
        }
        post({ type: 'ready', methods: desktopMethods })
        deliver()
        return
      }
      const { id, method, params } = data
      const validId = typeof id === 'string' && id.length > 0 || typeof id === 'number' && Number.isFinite(id)
      if (data.type !== 'request' || !validId || peer?.document !== document || peer.requests.has(id)) return
      const { requests, lifetime } = peer
      const requestId = id
      requests.add(requestId)
      async function respond() {
        let response: Record<string, unknown>
        try {
          if (typeof method !== 'string') throw new DesktopRequestError('invalid_params', 'method 必须是字符串')
          response = { result: await latestRequest.current(method, params, lifetime.signal) }
        } catch (cause) {
          const error = cause instanceof Error ? cause : new Error(String(cause))
          const code = 'code' in error && typeof error.code === 'string' ? error.code : 'request_failed'
          response = { error: { code, message: error.message } }
        } finally {
          requests.delete(requestId)
        }
        if (!lifetime.signal.aborted && document === currentDocument()) post({ type: 'response', id: requestId, ...response })
      }
      void respond()
    }

    function onLoad() {
      if (peer && peer.document !== currentDocument()) {
        peer.lifetime.abort()
        peer = undefined
      }
    }

    window.addEventListener('message', receive)
    iframe.addEventListener('load', onLoad)
    return () => {
      window.removeEventListener('message', receive)
      iframe.removeEventListener('load', onLoad)
      disconnect()
      peer?.lifetime.abort()
    }
  }, [bridge, webPath])

  return <iframe ref={frame} className="extension-frame" title={plugin.name} src={webPath} />
}
