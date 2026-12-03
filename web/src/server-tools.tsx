// Copyright (c) 2026 clxtch.dev
import { useState } from 'react'
import type { FormEvent } from 'react'
import { Bell, FileKey, Image } from 'lucide-react'
import { action, errorText, payload, title } from './api'
import type { Client } from './api'
import type { Runner } from './main'
import { Alert, Message, Panel, localTime, usePage } from './panel-tools'

type ServerToolProps = { api: Client; path: string }
type Credential = {
  id: string
  userId: string
  username: string
  host: string
  port: number
  hostKeyFingerprint: string
  expiresAt: string | null
  writable: boolean
}
type CreatedCredential = { credential: Credential; password: string | null }

export function SftpAccess({ api, path, userId }: ServerToolProps & { userId: string }) {
  const credentials = usePage<Credential>(api, path + '/sftp')
  const [created, setCreated] = useState<CreatedCredential | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  async function createCredential(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const fields = new FormData(form)
    const hours = Number(fields.get('hours'))
    const publicKey = String(fields.get('publicKey') ?? '').trim()
    setBusy(true)
    setError('')
    setCreated(null)
    try {
      const result = await api<CreatedCredential>(path + '/sftp', payload('POST', {
        userId: String(fields.get('userId')).trim(),
        writable: fields.has('writable'),
        expiresAt: new Date(Date.now() + hours * 3600000).toISOString(),
        ...(publicKey ? { publicKey } : {}),
      }))
      setCreated(result.data)
      form.reset()
      await credentials.refresh()
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  async function revoke(credential: Credential) {
    if (!window.confirm('Revoke this SFTP credential?')) return
    setBusy(true)
    setError('')
    try {
      await api(path + '/sftp/' + credential.id, { method: 'DELETE' })
      if (created?.credential.id === credential.id) setCreated(null)
      await credentials.refresh()
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Panel heading="SFTP access" icon={<FileKey size={18}/>}>
      <Alert>{error || credentials.error}</Alert>
      {!credentials.error && (
        <>
          <form className="padded" onSubmit={createCredential}>
            <div className="form-grid">
              <label>Member UUID<input name="userId" defaultValue={userId} required/></label>
              <label>Expires in hours<input name="hours" type="number" min="1" max="24" defaultValue="4" required/></label>
            </div>
            <label>SSH public key (optional)<textarea name="publicKey" maxLength={8192} placeholder="Leave blank to generate a password"/></label>
            <label className="check"><input type="checkbox" name="writable"/> Allow file writes while the server is stopped</label>
            <button className="button" disabled={busy || credentials.loading}>Create credential</button>
          </form>
          {created && (
            <div className="padded activity-detail" aria-live="polite">
              <p><strong>Connection</strong> <code>sftp -P {created.credential.port} {created.credential.username}@{created.credential.host}</code></p>
              <p><strong>Host key</strong> <code>{created.credential.hostKeyFingerprint}</code></p>
              {created.password && <p><strong>One-time password</strong> <code>{created.password}</code></p>}
              <button className="button" onClick={() => setCreated(null)}>Hide credential details</button>
            </div>
          )}
          {credentials.data.length > 0 && (
            <div className="table-wrap">
              <table>
                <thead><tr><th>Username</th><th>Access</th><th>Expires</th><th>Actions</th></tr></thead>
                <tbody>{credentials.data.map(credential => (
                  <tr key={credential.id}>
                    <td><code>{credential.username}</code></td>
                    <td>{credential.writable ? 'Read and write' : 'Read only'}</td>
                    <td>{localTime(credential.expiresAt)}</td>
                    <td><button className="button danger" disabled={busy} onClick={() => void revoke(credential)}>Revoke</button></td>
                  </tr>
                ))}</tbody>
              </table>
            </div>
          )}
          {credentials.more && <button className="button inside" disabled={credentials.loading} onClick={() => void credentials.more?.()}>Load more credentials</button>}
        </>
      )}
    </Panel>
  )
}

const notificationEvents = {
  'server.crashed': 'Server crash',
  'update.committed': 'Update applied',
  'update.rolled_back': 'Update rolled back',
  'update.restore_failed': 'Update restore failed',
  'backup.failed': 'Backup failed',
}

type Hook = { id: string; events: string[]; enabled: boolean }

export function DiscordNotifications({ api, path }: ServerToolProps) {
  const hooks = usePage<Hook>(api, path + '/webhooks')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  async function createWebhook(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const fields = new FormData(form)
    const events = fields.getAll('events').map(String)
    if (!events.length) {
      setError('Choose at least one event.')
      return
    }

    setBusy(true)
    setError('')
    try {
      await api(path + '/webhooks', payload('POST', { url: String(fields.get('url')).trim(), events, enabled: true }))
      form.reset()
      await hooks.refresh()
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  async function removeWebhook(hook: Hook) {
    if (!window.confirm('Remove this Discord webhook?')) return
    setBusy(true)
    setError('')
    try {
      await api(path + '/webhooks/' + hook.id, { method: 'DELETE' })
      await hooks.refresh()
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Panel heading="Discord notifications" icon={<Bell size={18}/>}>
      <Alert>{error || hooks.error}</Alert>
      {!hooks.error && (
        <>
          <form className="padded" onSubmit={createWebhook}>
            <label>Discord webhook URL<input name="url" type="password" autoComplete="off" required/></label>
            <fieldset className="notification-events">
              <legend>Events</legend>
              {Object.entries(notificationEvents).map(([value, label]) => (
                <label key={value} className="check"><input name="events" type="checkbox" value={value}/>{label}</label>
              ))}
            </fieldset>
            <button className="button" disabled={busy || hooks.loading}>Add webhook</button>
          </form>
          {hooks.data.map(hook => (
            <div className="padded row-actions activity-detail" key={hook.id}>
              <span>{hook.events.map(event => notificationEvents[event as keyof typeof notificationEvents] ?? title(event)).join(', ')}</span>
              <span className="muted">{hook.enabled ? 'Enabled' : 'Disabled'}</span>
              <button className="button danger" disabled={busy} onClick={() => void removeWebhook(hook)}>Remove webhook</button>
            </div>
          ))}
          {hooks.more && <button className="button inside" disabled={hooks.loading} onClick={() => void hooks.more?.()}>Load more webhooks</button>}
        </>
      )}
    </Panel>
  )
}

export function ServerPresentation({ api, path, run }: ServerToolProps & { run: Runner }) {
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const fields = new FormData(form)
    const icon = fields.get('icon')
    const motd = String(fields.get('motd') ?? '').trim()

    setBusy(true)
    setError('')
    try {
      let iconUploadId: string | undefined
      if (icon instanceof File && icon.size > 0) {
        if (icon.size > 1024 * 1024) throw new Error('Server icons must be 1 MiB or smaller.')
        const { data } = await api<{ id: string }>(path + '/content/uploads', { method: 'POST', body: icon })
        iconUploadId = data.id
      }
      await run(path + '/presentation', action('PUT', { motd, ...(iconUploadId ? { iconUploadId } : {}) }))
      form.reset()
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Panel heading="Server list appearance" icon={<Image size={18}/>}>
      <Message>Saving restarts a running instance. Leave the icon blank to keep the current icon.</Message>
      <Alert>{error}</Alert>
      <form className="padded toolbar" onSubmit={save}>
        <label className="grow">Message of the day<input name="motd" maxLength={512} required/></label>
        <label>64 × 64 PNG icon<input type="file" name="icon" accept="image/png"/></label>
        <button className="button" disabled={busy}>Save appearance</button>
      </form>
    </Panel>
  )
}
