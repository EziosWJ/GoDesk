import { useState } from 'react'
import { MoreHorizontal } from 'lucide-react'
import { CommandMenu, type MenuCommand } from '../CommandMenu'

export function TerminalDesktopMenu({ commands, row = false }: { commands: MenuCommand[]; row?: boolean }) {
  if (!commands.length) return null
  return <MoreMenu commands={commands} row={row} />
}

function MoreMenu({ commands, row }: { commands: MenuCommand[]; row: boolean }) {
  const [source, setSource] = useState<HTMLButtonElement>()
  const appWindow = source?.closest<HTMLElement>('[data-app-window]')
  const layer = appWindow?.parentElement
  return <>
    <button className={`app-control ${row ? 'terminal-action' : 'terminal-status-button'}`} type="button"
      aria-label="更多" title="更多" aria-haspopup="menu" aria-expanded={Boolean(source)}
      onClick={event => setSource(source ? undefined : event.currentTarget)}
      onKeyDown={event => {
        if (event.key !== 'ArrowDown' || event.nativeEvent.isComposing) return
        event.preventDefault()
        setSource(event.currentTarget)
      }}>
      <MoreHorizontal size={16} aria-hidden="true" />
    </button>
    {source && layer && <CommandMenu label={row ? '会话更多操作' : '终端更多操作'}
      anchor={{ source }} groups={[commands]} layer={layer} boundary={layer}
      zIndex={Number(appWindow.style.zIndex) || 0}
      onClose={() => setSource(undefined)} restoreFocus={() => source.focus({ preventScroll: true })} />}
  </>
}
