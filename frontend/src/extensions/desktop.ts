import { Puzzle } from 'lucide-react'
import type { MenuCommand } from '../CommandMenu'
import type { ExtensionPlugin } from './api'

export const desktopProtocol = { channel: 'godesk.desktop', version: 1 } as const
export const desktopMethods = [
  'files.openDirectory', 'files.pickDirectory', 'terminal.openShell', 'terminal.openSession', 'terminal.run',
] as const

export type DesktopLocation = 'files.context' | 'files.more' | 'terminal.menu' | 'terminalSessions.row'
export type DesktopAction = { id: string; label: string; locations: DesktopLocation[] }
export type ActionInvocation = ActionTarget & { actionId: string }
export type DesktopCommands = (target: ActionTarget) => MenuCommand[]
export type ActionTarget =
  | { location: 'files.context' | 'files.more'; context: { path: string } }
  | { location: 'terminal.menu' | 'terminalSessions.row'; context: { sessionId: string } }

export function desktopCommands(
  plugins: ExtensionPlugin[] | undefined,
  invoke: (plugin: ExtensionPlugin, action: ActionInvocation) => void,
): DesktopCommands {
  return target => (plugins ?? []).flatMap(plugin => {
    if (!plugin.hasWeb || !plugin.enabled || plugin.status !== 'running') return []
    return (plugin.contributes?.desktopActions ?? [])
      .filter(action => action.locations.includes(target.location))
      .map(action => ({
        key: JSON.stringify([plugin.id, action.id]),
        label: action.label,
        icon: Puzzle,
        run: () => invoke(plugin, { ...target, actionId: action.id }),
      }))
  })
}

export type ExtensionBridge = ReturnType<typeof createExtensionBridge>

export function createExtensionBridge() {
  const pending: ActionInvocation[] = []
  let deliver: (() => void) | undefined
  return {
    enqueue(action: ActionInvocation) {
      pending.push(action)
      deliver?.()
    },
    drain() {
      return pending.splice(0)
    },
    connect(flush: () => void) {
      deliver = flush
      return () => { deliver = undefined }
    },
  }
}

export class DesktopRequestError extends Error {
  readonly code: string

  constructor(code: string, message: string) {
    super(message)
    this.code = code
  }
}

export function jsonObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && Object.getPrototypeOf(value) === Object.prototype
}

export function requiredString(value: unknown, name: string) {
  if (typeof value !== 'string' || !value.trim() || value.includes('\0')) {
    throw new DesktopRequestError('invalid_params', `${name} 必须是非空字符串`)
  }
  return value
}

export function absolutePath(value: unknown, name: string) {
  const path = requiredString(value, name)
  if (!path.startsWith('/')) throw new DesktopRequestError('invalid_params', `${name} 必须是主机绝对路径`)
  return path
}

export function optionalPath(value: unknown, name: string) {
  return value === undefined ? undefined : absolutePath(value, name)
}
