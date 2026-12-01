import { useCallback, useId, useLayoutEffect, useMemo, useRef, useState, type MouseEvent } from 'react'
import Markdown from 'react-markdown'
import rehypeSlug from 'rehype-slug'
import remarkGfm from 'remark-gfm'
import { imagePreviewURL, parentPath } from '../hostFiles'
import { detectTextLanguage } from './languages'
import './markdown-preview.css'

const webURL = /^https?:\/\//i

function decode(value: string) {
  try {
    return decodeURIComponent(value)
  } catch {
    return value
  }
}

function relativeHostPath(url: string, documentPath: string) {
  if (/^[a-z][a-z\d+.-]*:/i.test(url)) return
  const relative = decode(url.split(/[?#]/, 1)[0])
  if (!relative || relative.startsWith('/')) return

  const parts = parentPath(documentPath).split('/').filter(Boolean)
  for (const part of relative.split('/')) {
    if (part === '..') parts.pop()
    else if (part && part !== '.') parts.push(part)
  }
  return `/${parts.join('/')}`
}

function PreviewImage({ src, alt, title }: { src?: string; alt?: string; title?: string }) {
  const [failed, setFailed] = useState(false)
  return src && !failed
    ? <img src={src} alt={alt ?? ''} title={title} loading="lazy" onError={() => setFailed(true)} />
    : <>{alt}</>
}

export default function MarkdownPreview({ text, path, elevated, section, onOpen }: {
  text: string
  path: string
  elevated: boolean
  section?: { fragment: string }
  onOpen: (path: string, fragment?: string) => void
}) {
  const prefix = `markdown-${useId()}-`
  const article = useRef<HTMLElement>(null)

  const jumpTo = useCallback((fragment: string) => {
    const heading = document.getElementById(prefix + fragment)
      ?? document.getElementById(fragment)
    if (!heading || !article.current?.contains(heading)) return false
    heading.tabIndex = -1
    heading.focus({ preventScroll: true })
    heading.scrollIntoView({ block: 'start' })
    return true
  }, [prefix])

  useLayoutEffect(() => {
    if (section && !jumpTo(section.fragment)) article.current?.focus({ preventScroll: true })
  }, [section, jumpTo])

  const content = useMemo(() => <Markdown
    remarkPlugins={[remarkGfm]}
    rehypePlugins={[[rehypeSlug, { prefix }]]}
    remarkRehypeOptions={{ clobberPrefix: prefix }}
    components={{
      a: ({ children, href, title }) => {
        if (!href) return <>{children}</>
        if (webURL.test(href)) return <a href={href} title={title} target="_blank" rel="noopener noreferrer">{children}</a>
        const hash = href.indexOf('#')
        const fragment = hash < 0 ? undefined : decode(href.slice(hash + 1))
        if (href.startsWith('#') && fragment) {
          const target = fragment.startsWith(prefix) ? fragment : prefix + fragment
          return <a href={`#${encodeURIComponent(target)}`} title={title} onClick={event => {
            event.preventDefault()
            jumpTo(fragment)
          }}>{children}</a>
        }
        const targetPath = relativeHostPath(href, path)
        return targetPath && detectTextLanguage(targetPath).language === 'markdown'
          ? <button type="button" data-markdown-path={targetPath} data-markdown-fragment={fragment} title={title}>{children}</button>
          : <>{children}</>
      },
      img: ({ src, alt, title }) => {
        const targetPath = src && relativeHostPath(src, path)
        const url = src && webURL.test(src) ? src : targetPath ? imagePreviewURL(targetPath, elevated) : undefined
        return <PreviewImage key={url} src={url} alt={alt} title={title} />
      },
      table: ({ children }) => <div className="markdown-table"><table>{children}</table></div>,
    }}
  >{text}</Markdown>, [text, path, elevated, prefix, jumpTo])

  function followHostLink(event: MouseEvent<HTMLElement>) {
    if (!(event.target instanceof Element)) return
    const link = event.target.closest<HTMLButtonElement>('button[data-markdown-path]')
    if (link?.dataset.markdownPath) onOpen(link.dataset.markdownPath, link.dataset.markdownFragment)
  }

  return <div className="markdown-reader">
    <article className="markdown-document" ref={article} tabIndex={0} aria-label="Markdown 预览" onClick={followHostLink}>
      {content}
    </article>
  </div>
}
