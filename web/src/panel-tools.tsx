// Copyright (c) 2026 clxtch.dev
import { useCallback, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { errorText } from './api'
import type { Client, Page } from './api'

export function Panel({ heading, icon, actions, children }: {
  heading: string
  icon: ReactNode
  actions?: ReactNode
  children: ReactNode
}) {
  return (
    <section className="panel">
      <div className="panel-head">
        <div className="heading">{icon}<h2>{heading}</h2></div>
        {actions}
      </div>
      {children}
    </section>
  )
}

export function Message({ children }: { children: ReactNode }) {
  return <p className="padded muted">{children}</p>
}

export function Alert({ children }: { children: ReactNode }) {
  return children && <p className="padded error" role="alert">{children}</p>
}

export function localTime(value: string | null) {
  return value ? new Date(value).toLocaleString() : '—'
}

export function usePage<T>(api: Client, path: string) {
  const activeRequest = useRef<AbortController | null>(null)
  const [data, setData] = useState<T[]>([])
  const [error, setError] = useState('')
  const [next, setNext] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)

  const load = useCallback(async (cursor?: string) => {
    activeRequest.current?.abort()
    const controller = new AbortController()
    activeRequest.current = controller
    setLoading(true)
    setError('')

    const separator = path.includes('?') ? '&' : '?'
    const target = cursor ? path + separator + new URLSearchParams({ cursor }) : path
    try {
      const { data: page } = await api<Page<T>>(target, { signal: controller.signal })
      if (controller.signal.aborted) return
      setData(previous => cursor ? [...previous, ...page.items] : page.items)
      setNext(page.nextCursor)
    } catch (err) {
      if (!controller.signal.aborted) setError(errorText(err))
    } finally {
      if (activeRequest.current === controller) {
        activeRequest.current = null
        setLoading(false)
      }
    }
  }, [api, path])

  useEffect(() => {
    setData([])
    setNext(null)
    void load()
    return () => activeRequest.current?.abort()
  }, [load])

  return {
    data,
    error,
    loading,
    refresh: load,
    more: next ? () => load(next) : null,
  }
}
