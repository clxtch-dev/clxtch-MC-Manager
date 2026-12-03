// Copyright (c) 2026 clxtch.dev
import { useState } from 'react'
import { Activity, RefreshCw } from 'lucide-react'
import { errorText, title } from './api'
import type { Client, Job } from './api'
import { Alert, Message, Panel, localTime, usePage } from './panel-tools'

type JobSummary = {
  id: string
  kind: string
  state: string
  createdAt: string
  finishedAt: string | null
  canCancel: boolean
}

export function ActivityPanel({ api, path }: { api: Client; path: string }) {
  const activity = usePage<JobSummary>(api, path + '/jobs')
  const [selection, setSelection] = useState<string | null>(null)
  const [detail, setDetail] = useState<Job | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const selected = activity.data.find(job => job.id === selection)

  async function inspect(job: JobSummary) {
    setSelection(job.id)
    setDetail(null)
    setError('')
    setBusy(true)
    try {
      setDetail((await api<Job>('/jobs/' + job.id)).data)
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  async function cancel(job: JobSummary) {
    if (!window.confirm('Cancel this queued operation?')) return
    setBusy(true)
    setError('')
    try {
      await api(path + '/jobs/' + job.id, { method: 'DELETE' })
      if (selection === job.id) {
        setDetail(null)
        setSelection(null)
      }
      await activity.refresh()
    } catch (err) {
      setError(errorText(err))
      await activity.refresh()
    } finally {
      setBusy(false)
    }
  }

  return (
    <Panel heading="Server activity" icon={<Activity size={18}/>} actions={
      <button className="button" disabled={activity.loading || busy} onClick={() => void activity.refresh()}>
        <RefreshCw size={15}/> Refresh
      </button>
    }>
      <Alert>{error || activity.error}</Alert>
      {activity.loading && !activity.data.length && <Message>Loading operations…</Message>}
      {!activity.loading && !activity.data.length && !activity.error && <Message>No visible operations on this page.</Message>}
      {activity.data.length > 0 && (
        <div className="table-wrap">
          <table>
            <thead><tr><th>Operation</th><th>Status</th><th>Created</th><th>Finished</th><th>Actions</th></tr></thead>
            <tbody>
              {activity.data.map(job => (
                <tr key={job.id}>
                  <td>{title(job.kind)}</td>
                  <td><span className={'status ' + (job.state === 'failed' ? 'failed' : '')}>{title(job.state)}</span></td>
                  <td>{localTime(job.createdAt)}</td>
                  <td>{localTime(job.finishedAt)}</td>
                  <td>
                    <div className="row-actions">
                      <button className="button" disabled={busy} onClick={() => void inspect(job)}>Details</button>
                      {job.canCancel && <button className="button danger" disabled={busy} onClick={() => void cancel(job)}>Cancel</button>}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {activity.more && (
        <button className="button inside" disabled={activity.loading} onClick={() => void activity.more?.()}>Load older operations</button>
      )}
      {detail && (
        <div className="padded activity-detail" aria-live="polite">
          <div className="row-actions">
            <h3>{selected ? title(selected.kind) : 'Operation'} · {title(detail.state)}</h3>
            <button className="button" onClick={() => { setSelection(null); setDetail(null) }}>Close details</button>
          </div>
          {detail.failure?.detail && <p className="error">{detail.failure.detail}</p>}
          {detail.result?.output && <pre>{detail.result.output}</pre>}
          <p className="muted">Job ID <code>{detail.id}</code></p>
        </div>
      )}
    </Panel>
  )
}
