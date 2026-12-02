import { useState } from 'react'
import { Globe } from 'lucide-react'
import { apps, webShortcutLauncher, type AppId } from './apps'

export type AppIconId = AppId | 'web-shortcut'

export function AppIcon({
  id,
  src,
  size = 42,
  className = 'shortcut-tile',
}: {
  id: AppIconId
  /** Plugin-provided icon URL. Falls back to the built-in icon when missing or broken. */
  src?: string
  size?: number
  className?: string
}) {
  const { icon: Icon, launcherIcon } = id === 'web-shortcut'
    ? { icon: Globe, launcherIcon: webShortcutLauncher }
    : apps[id]
  const [failedSrc, setFailedSrc] = useState<string>()
  const customSrc = src && src !== failedSrc ? src : undefined

  return (
    <span className={className} style={{ width: size, height: size }} aria-hidden="true">
      <img
        src={customSrc ?? launcherIcon}
        alt=""
        width={size}
        height={size}
        draggable={false}
        onError={customSrc ? () => setFailedSrc(customSrc) : undefined}
      />
      <Icon className="shortcut-tile-fallback" size={Math.max(16, Math.round(size * 0.58))} strokeWidth={1.75} />
    </span>
  )
}
