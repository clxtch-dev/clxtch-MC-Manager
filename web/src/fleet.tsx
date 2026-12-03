// Copyright (c) 2026 clxtch.dev
import { useMemo, useState } from 'react'
import { Activity, ArrowRight, Box, CircleAlert, CirclePause, Clipboard, Plus, Search, Server as ServerIcon } from 'lucide-react'
import { quantity, title } from './api'
import type { Server } from './api'

const inMotion = new Set(['starting', 'stopping', 'provisioning', 'deleting'])
const needsAttention = new Set(['failed', 'unknown'])
const idle = new Set(['stopped', 'sleeping'])

const filters = [
  { id: 'all', label: 'All servers', icon: ServerIcon, match: () => true },
  { id: 'running', label: 'Running', icon: Activity, match: (s: Server) => s.state === 'running' },
  { id: 'idle', label: 'Stopped or sleeping', icon: CirclePause, match: (s: Server) => idle.has(s.state) },
  { id: 'attention', label: 'Needs attention', icon: CircleAlert, match: (s: Server) => needsAttention.has(s.state) },
] as const

export function ServerStatus({ value }: { value: string }) {
  const variant = needsAttention.has(value) ? 'failed' : inMotion.has(value) ? 'working' : value
  return <span className={'status ' + variant}><i aria-hidden="true"/>{title(value)}</span>
}

export function Fleet({ servers, ready, refreshing, failed, admin, onCreate, onNodes, onCopy }: {
  servers: Server[]
  ready: boolean
  refreshing: boolean
  failed: boolean
  admin: boolean
  onCreate: () => void
  onNodes: () => void
  onCopy: (address: string) => void
}) {
  const [filter, setFilter] = useState<typeof filters[number]['id']>('all')
  const [query, setQuery] = useState('')
  const [sort, setSort] = useState('name')
  const counts = useMemo(() => filters.map(item => servers.filter(item.match).length), [servers])
  const visible = useMemo(() => {
    const words = query.trim().toLowerCase().split(/\s+/)
    const selected = filters.find(item => item.id === filter)!
    return servers.filter(server => {
      const searchable = [server.name, server.loader, server.minecraftVersion, server.gameAddress, server.state].join(' ').toLowerCase()
      return selected.match(server) && words.every(word => searchable.includes(word))
    }).sort((a, b) => {
      if (sort === 'memory') {
        const difference = Number(b.memoryBytes) - Number(a.memoryBytes)
        if (difference) return difference
      }
      return a.name.localeCompare(b.name, undefined, { numeric: true }) * (sort === 'name-desc' ? -1 : 1)
    })
  }, [filter, query, servers, sort])

  return <div className="fleet">
    <div className="fleet-title">
      <div><h1>Server fleet</h1><p>Review server health and open an instance to manage it.</p></div>
      {admin && <button className="primary" onClick={onCreate}><Plus size={16}/> Create server</button>}
    </div>
    <div className="fleet-stats" role="group" aria-label="Filter by server health">
      {filters.map(({ id, label, icon: Icon }, index) => (
        <button className={'fleet-stat ' + id} key={id} type="button" aria-pressed={id === filter} onClick={() => setFilter(id)}>
          <span className="fleet-stat-label"><span className="fleet-stat-icon"><Icon size={19}/></span>{label}</span>
          <strong>{ready && (!failed || servers.length) ? counts[index] : '—'}</strong>
        </button>
      ))}
    </div>
    <section className="panel fleet-directory" aria-labelledby="directory-title">
      <div className="fleet-toolbar">
        <div><h2 id="directory-title">Server inventory</h2>
          <p className="muted" aria-live="polite">{ready && (!failed || servers.length) ? `${visible.length} of ${servers.length} servers` : refreshing ? 'Loading inventory…' : 'Inventory unavailable'}</p>
        </div>
        <div className="fleet-controls">
          <label className="fleet-search"><span className="sr-only">Search servers</span><Search size={17} aria-hidden="true"/>
            <input type="search" placeholder="Search servers" value={query} onChange={event => setQuery(event.target.value)}/>
          </label>
          <label><span className="sr-only">Sort servers</span><select value={sort} onChange={event => setSort(event.target.value)}>
            <option value="name">Name A–Z</option><option value="name-desc">Name Z–A</option><option value="memory">Most memory</option>
          </select></label>
        </div>
      </div>
      {visible.length > 0 ? <div className="table-wrap fleet-table"><table>
        <thead><tr><th scope="col">Server</th><th scope="col">Status</th><th scope="col">Runtime</th><th scope="col">Memory</th><th scope="col">Game address</th></tr></thead>
        <tbody>{visible.map(server => <tr key={server.id}>
          <th scope="row"><a className="fleet-server" href={'#server/' + encodeURIComponent(server.id)}>
            <span className="fleet-box"><Box size={18}/></span><span>{server.name}</span>
          </a><small className="fleet-mobile-runtime">{title(server.loader)} · Minecraft {server.minecraftVersion}</small></th>
          <td><ServerStatus value={server.state}/></td>
          <td><strong>{title(server.loader)}</strong><small className="fleet-runtime">Minecraft {server.minecraftVersion}</small></td>
          <td>{quantity(server.memoryBytes)}</td>
          <td>{server.gameAddress ? <button className="inline fleet-address" type="button" title="Copy game address" onClick={() => onCopy(server.gameAddress!)}>
            <Clipboard size={14}/><span>{server.gameAddress}</span>
          </button> : '—'}</td>
        </tr>)}</tbody>
      </table></div> : <div className="fleet-empty">
        <span className="fleet-box"><ServerIcon size={25}/></span>
        {!ready ? <h3>Loading servers</h3> : failed && !servers.length ? <h3>Could not load servers</h3> : servers.length ? <>
          <h3>No matching servers</h3><button className="button" onClick={() => { setFilter('all'); setQuery('') }}>Clear filters</button>
        </> : <>
          <h3>No servers yet</h3>
          <p className="muted">{admin ? 'Connect a worker node, then create your first server.' : 'Servers you have access to will appear here.'}</p>
          {admin && <button className="button" onClick={onNodes}>Manage nodes <ArrowRight size={15}/></button>}
        </>}
      </div>}
    </section>
  </div>
}
