// Copyright (c) 2026 clxtch.dev
import { useCallback, useEffect, useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { Activity, Archive, Box, CalendarClock, ChevronRight, CircleHelp, Clipboard, Cpu, Database, Download, FolderOpen, HardDrive, LayoutGrid, LogOut, Menu, Play, Plus, RotateCw, Server as ServerIcon, Sliders, Square, Terminal, Users, X } from 'lucide-react'
import '@fontsource-variable/inter'
import './theme.css'
import { action, APIError, errorText, payload, quantity, request, title } from './api'
import type { Client, Job, Line, Node, Page, Server, Session, Telemetry } from './api'
import { Backups, Content, Files, Nodes, Players, Schedules, Settings } from './panels'
import { ActivityPanel } from './activity'
import { DiscordNotifications, ServerPresentation, SftpAccess } from './server-tools'
import { Fleet, ServerStatus } from './fleet'
import { createRoot } from 'react-dom/client'

const tabs = [
  { name: 'Overview', icon: LayoutGrid }, { name: 'Console', icon: Terminal }, { name: 'Files', icon: FolderOpen },
  { name: 'Content', icon: Box }, { name: 'Backups', icon: Archive }, { name: 'Schedules', icon: CalendarClock },
  { name: 'Players', icon: Users }, { name: 'Activity', icon: Activity }, { name: 'Settings', icon: Sliders },
] as const
function readRoute() {
  const [page, id, tab] = location.hash.slice(1).split('/')
  const activeTab = tabs.find(item => item.name.toLowerCase() === tab)?.name ?? 'Overview'
  return {
    page,
    selected: page === 'server' && /^[a-zA-Z0-9-]+$/.test(id ?? '') ? id : '',
    tab: activeTab,
  }
}

function Brand() {
  return <div className="brand"><div className="mark"><Box size={22} strokeWidth={2.3}/></div><div><strong>clxtch <span>MC-Manager</span></strong><small>Minecraft control panel</small></div></div>
}

function Login({ onLogin }: { onLogin: (session: Session) => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const values = new FormData(event.currentTarget)
    setBusy(true); setError('')
    try { onLogin((await request<Session>('/session', payload('POST', { email: values.get('email'), password: values.get('password') }))).data) }
    catch (e) { setError(errorText(e)) } finally { setBusy(false) }
  }
  return <main className="login"><div className="login-card"><Brand/><h1>Sign in</h1><p>Access your Minecraft servers.</p>
    <form onSubmit={submit}><label>Email<input name="email" type="email" autoComplete="username" required /></label>
      <label>Password<input name="password" type="password" autoComplete="current-password" required /></label>
      {error && <p role="alert" className="error">{error}</p>}
      <button className="primary" disabled={busy}>{busy ? 'Signing in…' : 'Sign in'}</button></form>
    <a className="muted" href="https://clxtch.dev">clxtch.dev</a></div></main>
}

export type Runner = (path: string, options: RequestInit) => Promise<Job>

function Metric({ label, value, caption, icon, percent }: { label: string; value: string; caption: string; icon: ReactNode; percent: number | null }) {
  return <article className="metric"><div className="metric-top"><span>{label}</span><i>{icon}</i></div><strong>{value}</strong><span className="muted">{caption}</span>
    {percent !== null && <progress aria-label={label} max={100} value={Math.max(0, Math.min(100, percent))}/>}</article>
}

function Metrics({ node, server }: { node: Telemetry | null; server: Server }) {
  const current = node?.stale ? null : node
  const cpu = current?.cpuPercent
  const percent = (use: string | null | undefined, capacity: string) => use == null || Number(capacity) <= 0 ? null : Number(use) / Number(capacity) * 100
  return <section className="metrics" aria-label="Resource usage">
    <Metric label="CPU usage" value={cpu == null ? '—' : cpu.toFixed(1) + '%'} caption={(server.cpuMillis / 1000) + ' vCPU allocated'} icon={<Cpu size={17}/>} percent={cpu ?? null}/>
    <Metric label="Memory" value={quantity(current?.memoryBytes)} caption={quantity(server.memoryBytes) + ' allocated'} icon={<Database size={17}/>} percent={percent(current?.memoryBytes, server.memoryBytes)}/>
    <Metric label="Disk usage" value={quantity(current?.diskBytes)} caption={quantity(server.diskBytes) + ' allocated'} icon={<HardDrive size={17}/>} percent={percent(current?.diskBytes, server.diskBytes)}/>
    <Metric label="Online players" value={current?.onlinePlayers?.toString() ?? '—'} caption={current?.tps == null ? 'Minecraft Java Edition' : current.tps.toFixed(1) + ' TPS'} icon={<Users size={17}/>} percent={null}/>
  </section>
}

function LiveConsole({ lines, state, run, path, expanded }: { lines: Line[]; state: string; run: Runner; path: string; expanded: boolean }) {
  const [query, setQuery] = useState('')
  const [command, setCommand] = useState('')
  const [history, setHistory] = useState<string[]>([])
  const [position, setPosition] = useState(0)
  const [output, setOutput] = useState('')
  const [waiting, setWaiting] = useState(false)
  const frame = useRef<HTMLDivElement>(null)
  const stick = useRef(true)
  useEffect(() => {
    if (frame.current && stick.current) frame.current.scrollTop = frame.current.scrollHeight
  }, [lines, output])
  async function submit(e: FormEvent) {
    e.preventDefault()
    const text = command.trim()
    if (!text) return
    setWaiting(true); setCommand(''); setHistory(old => [...old.slice(-99), text]); setPosition(history.length + 1)
    try { setOutput((await run(path + '/console/commands', action('POST', { command: text.replace(/^\//, '') }))).result?.output ?? '') }
    catch (error) { setOutput(errorText(error)) } finally { setWaiting(false) }
  }
  const shown = lines.filter(item => item.line.toLowerCase().includes(query.toLowerCase()))
  function download() {
    const log = shown.map(item => `[${item.at}] ${item.line}`).join('\n') + '\n'
    const url = URL.createObjectURL(new Blob([log], { type: 'text/plain;charset=utf-8' }))
    const link = document.createElement('a')
    link.href = url
    link.download = 'minecraft-console.log'
    link.click()
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
  return <section className={'panel console ' + (expanded ? 'expanded' : '')}>
    <div className="panel-head"><div className="heading"><Terminal size={18}/><h2>Live console</h2></div><div className="console-actions"><span className={'stream ' + state}><i/>{title(state)}</span><input aria-label="Filter console" placeholder="Filter logs" value={query} onChange={e => setQuery(e.target.value)}/><button type="button" className="icon-btn" aria-label="Download visible logs" title="Download visible logs" disabled={!shown.length} onClick={download}><Download size={16}/></button></div></div>
    <div className="terminal" ref={frame} onScroll={e => { const el = e.currentTarget; stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 28 }}>
      {shown.length === 0 && <span className="terminal-empty">{query ? 'No matching lines.' : 'Waiting for server output…'}</span>}
      {shown.map(item => <div className="log" key={item.streamId + item.sequence}><time>{new Date(item.at).toLocaleTimeString('en-GB')}</time><span>{item.line}</span></div>)}
      {output && <div className="log"><time>Command</time><span>{output}</span></div>}
    </div>
    <form className="command" onSubmit={submit}><span aria-hidden="true">$</span><input aria-label="Minecraft command" placeholder="Enter a Minecraft command" value={command} onChange={e => setCommand(e.target.value)}
      list="quick-commands" onKeyDown={e => {
        if (!history.length || (e.key !== 'ArrowUp' && e.key !== 'ArrowDown')) return
        e.preventDefault()
        const next = Math.min(history.length, Math.max(0, position + (e.key === 'ArrowUp' ? -1 : 1)))
        setPosition(next); setCommand(history[next] ?? '')
      }}/>
      <datalist id="quick-commands"><option value="list"/><option value="save-all"/><option value="say "/><option value="whitelist list"/></datalist>
      <button className="button" disabled={waiting || !command.trim()}>Send</button></form>
  </section>
}

function CreateServer({ api, run, done, close }: { api: Client; run: Runner; done: (id: string | null) => void; close: () => void }) {
  const [nodes, setNodes] = useState<Node[]>([])
  const [error, setError] = useState(''); const [working, setWorking] = useState(false)
  const [loadingNodes, setLoadingNodes] = useState(true)
  const dialog = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const element = dialog.current
    element?.showModal()
    return () => element?.close()
  }, [])
  useEffect(() => {
    const controller = new AbortController()
    void collectPages<Node>(api, '/nodes', controller.signal)
      .then(items => setNodes(items.filter(node => node.capacity && !node.draining && !node.revoked)))
      .catch(err => { if (!controller.signal.aborted) setError(errorText(err)) })
      .finally(() => { if (!controller.signal.aborted) setLoadingNodes(false) })
    return () => controller.abort()
  }, [api])
  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    const bytes = (name: string) => String(Math.round(Number(form.get(name)) * 1024 ** 3))
    const sleepMinutes=Number(form.get('sleep'))
    const body = {
      name: form.get('name'),
      nodeId: form.get('node'),
      loader: form.get('loader'),
      minecraftVersion: form.get('version'),
      loaderVersion: String(form.get('loaderVersion') || '').trim() || null,
      cpuMillis: Math.round(Number(form.get('cpu')) * 1000),
      memoryBytes: bytes('memory'),
      heapBytes: bytes('heap'),
      diskBytes: bytes('disk'),
      sleepAfterSeconds: sleepMinutes > 0 ? sleepMinutes * 60 : null,
      eulaAccepted: form.has('eula'),
      startAfterProvision: form.has('startAfterProvision'),
    }
    setWorking(true); setError('')
    try { done((await run('/servers', action('POST', body))).serverId) } catch (e) { setError(errorText(e)) } finally { setWorking(false) }
  }
  return <dialog ref={dialog} className="dialog create-dialog" aria-labelledby="create-title" onCancel={event => { event.preventDefault(); if (!working) close() }}>
    <div className="panel-head"><h2 id="create-title">Create server</h2><button className="icon-btn" aria-label="Close" disabled={working} onClick={close}><X size={19}/></button></div>
    <form className="padded" onSubmit={submit}>
      <label>Server name<input name="name" required maxLength={100} autoFocus placeholder="Survival" /></label>
      <div className="form-grid"><label>Node<select name="node" required><option value="">Select a node</option>{nodes.map(n => <option key={n.id} value={n.id}>{n.name}</option>)}</select></label>
        <label>Loader<select name="loader">{['vanilla','paper','purpur','fabric','forge','neoforge','velocity','bungeecord'].map(n => <option key={n} value={n}>{title(n)}</option>)}</select></label>
        <label>Minecraft version<input name="version" required placeholder="1.21.11" /></label>
        <label>Loader version<input name="loaderVersion" placeholder="Automatic" /></label>
        <label>CPU cores<input name="cpu" type="number" min=".1" step=".1" defaultValue="2" required /></label>
        <label>Memory (GiB)<input name="memory" type="number" min=".25" step=".125" defaultValue="4" required /></label>
        <label>Java heap (GiB)<input name="heap" type="number" min=".125" step=".125" defaultValue="3" required /></label></div>
      <div className="form-grid"><label>Disk allocation (GiB)<input name="disk" type="number" min="1" step="1" defaultValue="10" required /></label>
        <label>Sleep when empty (minutes)<input name="sleep" type="number" min="0" max="1440" placeholder="Disabled" /></label></div>
      <label className="check"><input name="eula" type="checkbox" required /> I accept the Minecraft EULA.</label>
      <label className="check"><input name="startAfterProvision" type="checkbox" defaultChecked/> Start when installation finishes</label>
      {loadingNodes && <p className="muted" role="status">Checking available nodes…</p>}
      {!loadingNodes && !error && nodes.length === 0 && <p className="muted">Enroll a node and wait for its capacity report.</p>}
      {error && <p className="error" role="alert">{error}</p>}
      <button className="primary" disabled={working || nodes.length===0}>{working ? 'Provisioning…' : 'Create server'}</button>
    </form>
  </dialog>
}

async function collectPages<T>(api: Client, path: string, signal: AbortSignal) {
  const entries: T[] = []
  const params = new URLSearchParams({ limit: '100' })
  do {
    const { data } = await api<Page<T>>(path + '?' + params, { signal })
    entries.push(...data.items)
    if (!data.nextCursor) return entries
    params.set('cursor', data.nextCursor)
  } while (!signal.aborted)
  signal.throwIfAborted()
  return entries
}

function Dashboard({ session, api, signOut }: { session: Session; api: Client; signOut: () => void }) {
  const [servers, setServers] = useState<Server[]>([])
  const [route, setRoute] = useState(readRoute)
  const { selected, tab } = route
  const area = route.page === 'nodes' && session.user.platformAdmin ? 'nodes' : selected ? 'server' : 'fleet'
  const [showCreate, setShowCreate] = useState(false)
  const [mobileMenu, setMobileMenu] = useState(false)
  const [telemetry, setTelemetry] = useState<Telemetry|null>(null)
  const [lines, setLines] = useState<Line[]>([])
  const [connection, setConnection] = useState('connecting')
  const [notice, setNotice] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [ready, setReady] = useState(false)
  const [refreshing, setRefreshing] = useState(true)
  const [inventoryError, setInventoryError] = useState('')
  const inventoryRequest = useRef<AbortController | null>(null)
  const server = servers.find(s => s.id === selected)
  const activeServer = server?.id
  const path = '/servers/' + activeServer
  const reload = useCallback(async () => {
    inventoryRequest.current?.abort()
    const request = new AbortController()
    inventoryRequest.current = request
    setRefreshing(true)
    try {
      const items = await collectPages<Server>(api, '/servers', request.signal)
      if (request.signal.aborted) return
      setServers(items)
      setInventoryError('')
    } catch (err) {
      if (!request.signal.aborted) setInventoryError(errorText(err))
    } finally {
      if (!request.signal.aborted) {
        setReady(true)
        setRefreshing(false)
        inventoryRequest.current = null
      }
    }
  }, [api])
  useEffect(() => {
    void reload()
    const timer = setInterval(() => {
      if (!inventoryRequest.current && !document.hidden) void reload()
    }, 12000)
    return () => { clearInterval(timer); inventoryRequest.current?.abort() }
  }, [reload])
  useEffect(() => {
    function navigate() {
      setRoute(readRoute())
      setMobileMenu(false)
      setError('')
    }
    window.addEventListener('hashchange', navigate)
    return () => window.removeEventListener('hashchange', navigate)
  }, [])
  useEffect(() => {
    if (!mobileMenu) return
    function closeWithEscape(event: KeyboardEvent) {
      if (event.key === 'Escape') {
        setMobileMenu(false)
        document.querySelector<HTMLButtonElement>('.mobile-toggle')?.focus()
      }
    }
    window.addEventListener('keydown', closeWithEscape)
    return () => window.removeEventListener('keydown', closeWithEscape)
  }, [mobileMenu])
  useEffect(() => {
    setLines([]); setTelemetry(null); setConnection('connecting')
    if (!activeServer || area !== 'server') return
    let quit = false
    let ws: WebSocket | undefined
    let timer: ReturnType<typeof setTimeout>
    let cursor: { streamId: string; sequence: string } | undefined
    async function connect(channelSet = ['console', 'telemetry', 'state']) {
      try {
        const result = await api<{ticket: string}>(path+'/ws-ticket', payload('POST', { channels: channelSet }))
        if (quit) return
        ws = new WebSocket(location.origin.replace(/^http/, 'ws') + '/api/v1' + path + '/stream', ['clxtch.v1', 'ticket.' + result.data.ticket])
        ws.onopen = () => { if (!quit) setConnection(channelSet.length === 1 ? 'status only' : 'live') }
        ws.onmessage = message => {
          if (quit) return
          const event = JSON.parse(String(message.data))
          if (event.type === 'hello') ws?.send(JSON.stringify({ type:'resume', consoleAfter:cursor }))
          if (event.type === 'console.gap') { cursor = undefined; setLines([]) }
          if (event.type === 'telemetry.sample') setTelemetry(event.payload as Telemetry)
          if (event.type === 'server.state') setServers(old => old.map(s => s.id === activeServer ? { ...s, state: event.payload.state } : s))
          if (event.type === 'console.line') {
            const position = { streamId: event.streamId, sequence: event.sequence }
            cursor = position
            setLines(old => [...old.slice(-399), { at: event.at, line: event.payload.line, ...position }])
          }
        }
        ws.onclose = () => {
          if (quit) return
          setTelemetry(null)
          setConnection('reconnecting')
          timer = setTimeout(() => { void connect(channelSet) }, 3500)
        }
      } catch (e) {
        if (quit) return
        if (channelSet.length > 1 && e instanceof APIError && e.status === 404) { void connect(['state']); return }
        setConnection('unavailable')
      }
    }
    void connect()
    return () => { quit=true; clearTimeout(timer); ws?.close() }
  }, [api, path, activeServer, area])
  const run: Runner = useCallback(async (endpoint, options) => {
    const { data } = await api<Job>(endpoint, options)
    setNotice('Operation queued.')
    for (let step = 0; step < 240; step++) {
      await new Promise(resolve => setTimeout(resolve, 1500))
      const { data: job } = await api<Job>('/jobs/' + data.id)
      if (job.state === 'succeeded') {
        setNotice('Operation completed.')
        void reload()
        return job
      }
      if (job.state === 'failed' || job.state === 'cancelled') {
        setNotice('')
        throw new Error(job.failure?.detail ?? (job.state === 'cancelled' ? 'Operation cancelled.' : 'The operation failed.'))
      }
    }
    setNotice('')
    throw new Error('The operation is still pending. Check Activity for its latest status.')
  }, [api, reload])
  async function power(kind: string) {
    if (!server || (kind !== 'start' && !window.confirm(`${title(kind)} ${server.name}? Connected players will be disconnected.`))) return
    setBusy(true); setError('')
    try { await run(path+'/power', action('POST', {action:kind})) } catch (e) { setError(errorText(e)) } finally { setBusy(false) }
  }
  async function copyAddress(address: string) {
    try { await navigator.clipboard.writeText(address); setNotice('Game address copied.') }
    catch (err) { setError(errorText(err)) }
  }
  const admin = session.user.platformAdmin
  const showCreateDialog = () => { setShowCreate(true); setMobileMenu(false) }
  const navClick = () => setMobileMenu(false)
  async function created(id: string | null) {
    setShowCreate(false)
    if (id) location.hash = 'server/' + encodeURIComponent(id)
    await reload()
  }
  return <div className="shell">
    <a href="#main-content" className="skip-link" onClick={event => { event.preventDefault(); document.getElementById('main-content')?.focus() }}>Skip to content</a>
    {mobileMenu && <button className="mobile-backdrop" aria-label="Close navigation" onClick={navClick}/>}
    <aside id="sidebar" className={'sidebar ' + (mobileMenu ? 'shown' : '')}><Brand/>
      <nav aria-label="Workspace" className="workspace-nav"><div className="nav-label">Workspace</div>
        <a className={area!=='nodes' ? 'active' : ''} aria-current={area==='fleet' ? 'page' : undefined} href="#fleet" onClick={navClick}><ServerIcon size={17}/> Server fleet</a>
        {admin && <a className={area==='nodes' ? 'active' : ''} aria-current={area==='nodes' ? 'page' : undefined} href="#nodes" onClick={navClick}><HardDrive size={17}/> Worker nodes</a>}
      </nav>
      <nav aria-label="Instances" className="instance-nav"><div className="nav-label">Instances{admin && <button className="icon-btn" title="Add instance" aria-label="Add instance" onClick={showCreateDialog}><Plus size={15}/></button>}</div>
        {servers.map(s => <a key={s.id} href={'#server/' + encodeURIComponent(s.id)} aria-current={selected===s.id ? 'location' : undefined} className={selected===s.id ? 'instance-active' : ''} onClick={navClick}><span className={'server-glyph ' + s.state}><Box size={14}/></span><span className="instance-name">{s.name}</span><span className={'mini-dot ' + s.state}/></a>)}
        {ready&&!inventoryError&&!servers.length&&<span className="muted empty-nav">No instances</span>}
      </nav>
      <div className="sidebar-bottom"><a className="support" href="https://clxtch.dev"><CircleHelp size={16}/> clxtch.dev</a><div className="account"><div className="avatar">{session.user.email[0]?.toUpperCase()}</div><div><strong>{session.user.email.split('@')[0]}</strong><small>{session.user.platformAdmin ? 'Administrator' : 'Member'}</small></div><button className="icon-btn" onClick={signOut} title="Sign out" aria-label="Sign out"><LogOut size={17}/></button></div></div>
    </aside>
    <main className="main" id="main-content" tabIndex={-1}>
      <header className="topbar"><div><button className="icon-btn mobile-toggle" aria-label="Toggle navigation" aria-controls="sidebar" aria-expanded={mobileMenu} onClick={() => setMobileMenu(!mobileMenu)}><Menu size={21}/></button>
      {area === 'server' ? <a href="#fleet">Server fleet</a> : <strong>{area === 'nodes' ? 'Worker nodes' : 'Server fleet'}</strong>}{server && area==='server' && <><ChevronRight className="crumb-arrow" size={14}/><strong>{server.name}</strong></>}</div>
      <div className="top-actions">{area !== 'nodes' && <button className="button" disabled={refreshing} title="Refresh inventory" onClick={() => void reload()}><RotateCw size={15}/><span>Refresh</span></button>}</div></header>
      <div className="workspace">
        {inventoryError && area !== 'nodes' && <div className="alert error inventory-alert" role="alert"><span>{inventoryError}</span></div>}
        {(error || notice) && <div role={error?'alert':'status'} className={error?'alert error':'alert'}><span>{error||notice}</span><button className="icon-btn" aria-label="Dismiss" onClick={() => {setError('');setNotice('')}}><X size={16}/></button></div>}
        {area==='nodes' ? <Nodes api={api}/> : area === 'fleet' ? <Fleet servers={servers} ready={ready} refreshing={refreshing} failed={!!inventoryError} admin={admin} onCreate={showCreateDialog} onNodes={() => { location.hash = 'nodes' }} onCopy={address => void copyAddress(address)}/> : !server ?
          <div className="empty panel"><div className="empty-icon"><ServerIcon size={28}/></div><h1>{refreshing ? 'Loading server' : inventoryError ? 'Server inventory unavailable' : 'Server unavailable'}</h1><a className="button" href="#fleet">Back to server fleet</a></div> :
          <><div className="server-head"><div className="server-id"><div className="server-logo"><Box size={30} strokeWidth={1.7}/></div><div><div className="title-row"><h1>{server.name}</h1><ServerStatus value={server.state}/></div>
            <p>{title(server.loader)} <b>·</b> Minecraft {server.minecraftVersion}{server.gameAddress&&<><b>·</b><button className="inline" title="Copy game address" onClick={() => void copyAddress(server.gameAddress!)}>{server.gameAddress} <Clipboard size={13}/></button></>}</p></div></div>
            <div className="power"><button className="button" disabled={busy} onClick={() => void power('stop')}><Square size={14}/> Stop</button>
              <button className={server.state === 'running' ? 'primary' : 'button'} disabled={busy} onClick={() => void power('restart')}><RotateCw size={15}/> Restart</button><button className={server.state === 'running' ? 'button' : 'primary'} disabled={busy} onClick={() => void power('start')}><Play size={15}/> Start</button></div></div>
            <nav className="tabs" aria-label="Server pages">{tabs.map(({name,icon:Icon}) => <a key={name} href={'#server/' + encodeURIComponent(selected) + '/' + name.toLowerCase()} aria-current={tab===name?'page':undefined} className={tab===name?'current':''}><Icon size={16}/>{name}</a>)}</nav>
            <div className="view" key={selected + '/' + (tab === 'Overview' ? 'Console' : tab)}>
              {(tab==='Overview'||tab==='Console')&&<>
                {tab==='Overview'&&<Metrics node={telemetry} server={server}/>}
                <LiveConsole lines={lines} state={connection} run={run} path={path} expanded={tab==='Console'}/>
                {tab==='Overview'&&<section className="panel summary"><div className="panel-head"><div className="heading"><Activity size={18}/><h2>Instance details</h2></div></div><dl><div><dt>Loader</dt><dd>{title(server.loader)}</dd></div><div><dt>Runtime</dt><dd>Java {server.javaMajor}</dd></div><div><dt>Java heap</dt><dd>{quantity(server.heapBytes)}</dd></div><div><dt>Game address</dt><dd>{server.gameAddress??'Unavailable'}</dd></div></dl></section>}
              </>}
              {tab==='Files'&&<Files path={path} api={api} run={run} />}
              {tab==='Content'&&<Content path={path} api={api} run={run} />}
              {tab==='Backups'&&<Backups path={path} api={api} run={run} />}
              {tab==='Schedules'&&<Schedules path={path} api={api} />}
              {tab==='Players'&&<Players path={path} api={api} run={run}/>}
              {tab === 'Activity' && <ActivityPanel path={path} api={api}/>}
              {tab === 'Settings' && <>
                <Settings path={path} api={api} run={run} server={server} admin={session.user.platformAdmin} reload={reload}/>
                {!['velocity', 'bungeecord'].includes(server.loader) && <ServerPresentation path={path} api={api} run={run}/>}
                <SftpAccess path={path} api={api} userId={session.user.id}/>
                <DiscordNotifications path={path} api={api}/>
              </>}
            </div></>}
      </div>
    </main>
    {showCreate&&<CreateServer api={api} run={run} close={() => setShowCreate(false)} done={id => void created(id)}/>}
  </div>
}

function App() {
  const [session, setSession] = useState<Session|null>(null)
  const [loaded, setLoaded] = useState(false)
  const live = useRef<Session|null>(null)
  const refreshPromise = useRef<Promise<Session>|null>(null)
  const onSession = useCallback((data:Session|null) => { live.current=data;setSession(data) }, [])
  useEffect(() => { request<Session>('/session').then(r => onSession(r.data)).catch(() => onSession(null)).finally(() => setLoaded(true)) }, [onSession])
  const api: Client = useCallback(async (path, options) => {
    try { return await request(path, options, live.current?.csrfToken) }
    catch (err) {
      if (!(err instanceof APIError) || err.status !== 401 || !live.current) throw err
      const csrf = live.current.csrfToken
      refreshPromise.current ??= (async () => {
        const refresh=async()=>{
          const current=await request<Session>('/session').catch(()=>null)
          if(current)return current.data
          return (await request<Session>('/session/refresh', {method:'POST'}, csrf)).data
        }
        return navigator.locks ? navigator.locks.request('clxtch-refresh', refresh) : refresh()
      })().finally(() => { refreshPromise.current=null })
      try { const updated = await refreshPromise.current;onSession(updated);return request(path, options, updated.csrfToken) }
      catch (e) { onSession(null);throw e }
    }
  }, [onSession])
  function signOut() {
    request('/session', {method:'DELETE'}, live.current?.csrfToken).then(() => onSession(null)).catch(() => onSession(null))
  }
  if (!loaded) return <main className="login"><div className="login-card"><Brand/><p>Loading session…</p></div></main>
  return session ? <Dashboard session={session} api={api} signOut={signOut}/> : <Login onLogin={onSession}/>
}

createRoot(document.getElementById('root')!).render(<App/>)
