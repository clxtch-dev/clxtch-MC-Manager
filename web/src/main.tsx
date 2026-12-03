// Copyright (c) 2026 clxtch.dev
import { useCallback, useEffect, useRef, useState } from 'react'
import type { FormEvent, ReactNode } from 'react'
import { Activity, Archive, Box, CalendarClock, ChevronLeft, CircleHelp, Clipboard, Cpu, Database, FolderOpen, Gamepad2, HardDrive, LayoutGrid, LogOut, Menu, Play, Plus, RotateCw, Server as ServerIcon, Sliders, Square, Terminal, Users, X } from 'lucide-react'
import '@fontsource-variable/inter'
import './theme.css'
import { action, APIError, errorText, payload, quantity, request, title } from './api'
import type { Client, Job, Line, Node, Page, Server, Session, Telemetry } from './api'
import { Backups, Content, Files, Nodes, Players, Schedules, Settings } from './panels'
import { ActivityPanel } from './activity'
import { DiscordNotifications, ServerPresentation, SftpAccess } from './server-tools'
import { createRoot } from 'react-dom/client'

const tabs = [
  { name: 'Overview', icon: LayoutGrid }, { name: 'Console', icon: Terminal }, { name: 'Files', icon: FolderOpen },
  { name: 'Content', icon: Box }, { name: 'Backups', icon: Archive }, { name: 'Schedules', icon: CalendarClock },
  { name: 'Players', icon: Users }, { name: 'Activity', icon: Activity }, { name: 'Settings', icon: Sliders },
] as const
type Tab = typeof tabs[number]['name']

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

function Status({ value }: { value: string }) {
  return <span className={'status ' + value}><i/>{title(value)}</span>
}

function Metric({ label, value, caption, icon, percent }: { label: string; value: string; caption: string; icon: ReactNode; percent: number | null }) {
  return <article className="metric"><div className="metric-top"><span>{label}</span><i>{icon}</i></div><strong>{value}</strong><span className="muted">{caption}</span>
    {percent !== null && <progress aria-label={label} max={100} value={Math.max(0, Math.min(100, percent))}/>}</article>
}

function Metrics({ node, server }: { node: Telemetry | null; server: Server }) {
  const cpu = node?.cpuPercent
  const percent = (use: string | null | undefined, capacity: string) => use == null ? null : Number(use) / Number(capacity) * 100
  return <section className="metrics" aria-label="Resource usage">
    <Metric label="CPU usage" value={cpu == null ? '—' : cpu.toFixed(1) + '%'} caption={(server.cpuMillis / 1000) + ' vCPU allocated'} icon={<Cpu size={17}/>} percent={cpu ?? null}/>
    <Metric label="Memory" value={quantity(node?.memoryBytes)} caption={'of ' + quantity(server.memoryBytes)} icon={<Database size={17}/>} percent={percent(node?.memoryBytes, server.memoryBytes)}/>
    <Metric label="Disk usage" value={quantity(node?.diskBytes)} caption={'of ' + quantity(server.diskBytes)} icon={<HardDrive size={17}/>} percent={percent(node?.diskBytes, server.diskBytes)}/>
    <Metric label="Online players" value={node?.onlinePlayers?.toString() ?? '—'} caption={node?.tps == null ? 'Minecraft Java Edition' : node.tps.toFixed(1) + ' TPS'} icon={<Users size={17}/>} percent={null}/>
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
  return <section className={'panel console ' + (expanded ? 'expanded' : '')}>
    <div className="panel-head"><div className="heading"><Terminal size={18}/><h2>Live console</h2></div><div className="console-actions"><span className={'stream ' + state}><i/>{title(state)}</span><input aria-label="Filter console" placeholder="Filter logs" value={query} onChange={e => setQuery(e.target.value)}/></div></div>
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
  useEffect(() => { api<Page<Node>>('/nodes').then(r => setNodes(r.data.items.filter(n => n.capacity && !n.draining && !n.revoked))).catch(e => setError(errorText(e))) }, [api])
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
  return <div className="overlay"><section className="dialog" role="dialog" aria-modal="true" aria-labelledby="create-title">
    <div className="panel-head"><h2 id="create-title">Create server</h2><button className="icon-btn" aria-label="Close" onClick={close}><X size={19}/></button></div>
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
      {nodes.length === 0 && <p className="muted">Enroll a node and wait for its capacity report.</p>}
      {error && <p className="error" role="alert">{error}</p>}
      <button className="primary" disabled={working || nodes.length===0}>{working ? 'Provisioning…' : 'Create server'}</button>
    </form>
  </section></div>
}

function Dashboard({ session, api, signOut }: { session: Session; api: Client; signOut: () => void }) {
  const [servers, setServers] = useState<Server[]>([])
  const [selected, setSelected] = useState('')
  const [area, setArea] = useState<'servers'|'nodes'>('servers')
  const [tab, setTab] = useState<Tab>('Overview')
  const [showCreate, setShowCreate] = useState(false)
  const [mobileMenu, setMobileMenu] = useState(false)
  const [telemetry, setTelemetry] = useState<Telemetry|null>(null)
  const [lines, setLines] = useState<Line[]>([])
  const [connection, setConnection] = useState('connecting')
  const [notice, setNotice] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [ready, setReady] = useState(false)
  const server = servers.find(s => s.id === selected)
  const path = '/servers/' + selected
  const reload = useCallback(async () => {
    try {
      const result = await api<Page<Server>>('/servers')
      setServers(result.data.items)
      setSelected(old => result.data.items.some(s => s.id===old) ? old : result.data.items[0]?.id ?? '')
      setReady(true)
    } catch (e) { setError(errorText(e)); setReady(true) }
  }, [api])
  useEffect(() => { void reload(); const timer = setInterval(() => { void reload() }, 12000); return () => clearInterval(timer) }, [reload])
  useEffect(() => {
    setLines([]); setTelemetry(null); setConnection('connecting')
    if (!selected || area !== 'servers') return
    let quit = false
    let ws: WebSocket | undefined
    let timer: ReturnType<typeof setTimeout>
    let cursor: { streamId: string; sequence: string } | undefined
    async function connect(channelSet = ['console', 'telemetry', 'state']) {
      try {
        const result = await api<{ticket: string}>(path+'/ws-ticket', payload('POST', { channels: channelSet }))
        if (quit) return
        ws = new WebSocket(location.origin.replace(/^http/, 'ws') + '/api/v1' + path + '/stream', ['clxtch.v1', 'ticket.' + result.data.ticket])
        ws.onopen = () => setConnection('live')
        ws.onmessage = message => {
          const event = JSON.parse(String(message.data))
          if (event.type === 'hello') ws?.send(JSON.stringify({ type:'resume', consoleAfter:cursor }))
          if (event.type === 'console.gap') { cursor = undefined; setLines([]) }
          if (event.type === 'telemetry.sample') setTelemetry(event.payload as Telemetry)
          if (event.type === 'server.state') setServers(old => old.map(s => s.id === selected ? { ...s, state: event.payload.state } : s))
          if (event.type === 'console.line') {
            cursor = { streamId: event.streamId, sequence: event.sequence }
            setLines(old => [...old.slice(-399), { at: event.at, line: event.payload.line, ...cursor! }])
          }
        }
        ws.onclose = () => { if (!quit) { setConnection('reconnecting'); timer = setTimeout(() => { void connect(channelSet) }, 3500) } }
      } catch (e) {
        if (quit) return
        if (channelSet.length > 1 && e instanceof APIError && e.status === 404) { void connect(['state']); return }
        setConnection('unavailable')
      }
    }
    void connect()
    return () => { quit=true; clearTimeout(timer); ws?.close() }
  }, [api, path, selected, area])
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
    setBusy(true); setError('')
    try { await run(path+'/power', action('POST', {action:kind})) } catch (e) { setError(errorText(e)) } finally { setBusy(false) }
  }
  const openServer = (id: string) => { setArea('servers');setSelected(id);setTab('Overview');setMobileMenu(false);setError('') }
  return <div className="shell">
    <aside className={'sidebar ' + (mobileMenu ? 'shown' : '')}><Brand/>
      <nav aria-label="Workspace" className="workspace-nav"><div className="nav-label">WORKSPACE</div>
        <button className={area==='servers' ? 'active' : ''} onClick={() => { setArea('servers');setMobileMenu(false) }}><ServerIcon size={17}/> Servers</button>
        {session.user.platformAdmin && <button className={area==='nodes' ? 'active' : ''} onClick={() => { setArea('nodes');setMobileMenu(false) }}><HardDrive size={17}/> Nodes</button>}
      </nav>
      <nav aria-label="Instances" className="instance-nav"><div className="nav-label">INSTANCES{session.user.platformAdmin && <button className="icon-btn" title="Create server" aria-label="Create server" onClick={() => { setShowCreate(true);setMobileMenu(false) }}><Plus size={15}/></button>}</div>
        {servers.map(s => <button key={s.id} className={area==='servers'&&selected===s.id ? 'instance-active' : ''} onClick={() => openServer(s.id)}><span className={'server-glyph ' + s.state}><Box size={14}/></span><span className="instance-name">{s.name}</span><span className={'mini-dot ' + s.state}/></button>)}
        {ready&&servers.length===0&&<span className="muted empty-nav">No instances</span>}
      </nav>
      <div className="sidebar-bottom"><a className="support" href="https://clxtch.dev"><CircleHelp size={16}/> clxtch.dev</a><div className="account"><div className="avatar">{session.user.email[0]?.toUpperCase()}</div><div><strong>{session.user.email.split('@')[0]}</strong><small>{session.user.platformAdmin ? 'Administrator' : 'Member'}</small></div><button className="icon-btn" onClick={signOut} title="Sign out" aria-label="Sign out"><LogOut size={17}/></button></div></div>
    </aside>
    <main className="main">
      <header className="topbar"><div><button className="icon-btn mobile-toggle" aria-label="Toggle navigation" onClick={() => setMobileMenu(!mobileMenu)}><Menu size={21}/></button>
      <span>{area==='nodes' ? 'Workspace' : 'Servers'}</span>{server && area==='servers' && <><ChevronLeft className="crumb-arrow" size={14}/><strong>{server.name}</strong></>}</div>
      <div className="top-actions"><button className="icon-btn" title="Refresh" aria-label="Refresh" onClick={() => void reload()}><RotateCw size={16}/></button>
        {session.user.platformAdmin && <button className="primary compact" onClick={() => setShowCreate(true)}><Plus size={16}/> New server</button>}</div></header>
      <div className="workspace">
        {(error || notice) && <div role={error?'alert':'status'} className={error?'alert error':'alert'}><span>{error||notice}</span><button className="icon-btn" aria-label="Dismiss" onClick={() => {setError('');setNotice('')}}><X size={16}/></button></div>}
        {area==='nodes' ? <Nodes api={api}/> : !server ? <div className="empty panel"><div className="empty-icon"><Gamepad2 size={30}/></div><h1>{ready ? 'No Minecraft servers' : 'Loading servers'}</h1><p>{ready ? 'Create an instance on a connected node to get started.' : 'Fetching your instances…'}</p>
          {ready&&session.user.platformAdmin&&<button className="primary" onClick={() => setShowCreate(true)}><Plus size={16}/> Create server</button>}</div> :
          <><div className="server-head"><div className="server-id"><div className="server-logo"><Box size={32} strokeWidth={1.65}/></div><div><div className="title-row"><h1>{server.name}</h1><Status value={telemetry&&!telemetry.stale?telemetry.state:server.state}/></div>
            <p>{title(server.loader)} <b>·</b> Minecraft {server.minecraftVersion}{server.gameAddress&&<><b>·</b><button className="inline" title="Copy game address" onClick={() => { navigator.clipboard.writeText(server.gameAddress!).then(()=>setNotice('Game address copied.')).catch(e=>setError(errorText(e))) }}>{server.gameAddress} <Clipboard size={13}/></button></>}</p></div></div>
            <div className="power"><button className="button" disabled={busy} onClick={() => void power('stop')}><Square size={14}/> Stop</button>
              <button className="button" disabled={busy} onClick={() => void power('restart')}><RotateCw size={15}/> Restart</button><button className="primary" disabled={busy} onClick={() => void power('start')}><Play size={15}/> Start</button></div></div>
            <nav className="tabs" aria-label="Server pages">{tabs.map(({name,icon:Icon}) => <button key={name} aria-current={tab===name?'page':undefined} className={tab===name?'current':''} onClick={() => {setTab(name);setError('')}}><Icon size={16}/>{name}</button>)}</nav>
            <div className="view" key={selected+tab}>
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
    {showCreate&&<CreateServer api={api} run={run} close={() => setShowCreate(false)} done={id => { setShowCreate(false);if(id)openServer(id);void reload() }}/>}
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
