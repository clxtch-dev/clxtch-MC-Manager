// Copyright (c) 2026 clxtch.dev
import { useEffect, useState } from 'react'
import type { FormEvent } from 'react'
import { Archive, Box, CalendarClock, ChevronLeft, Download, File, Folder, HardDrive, Plus, Search, Shield, Trash2, Users } from 'lucide-react'
import { action, errorText, payload, quantity, title } from './api'
import type { Client, Job, Node, Page, Server } from './api'
import type { Runner } from './main'
import { Alert, Message, Panel, localTime as utc, usePage } from './panel-tools'

type PanelProps = { path: string; api: Client; run: Runner }
type FileEntry = { path: string; kind: string; bytes: string; mode: string; modifiedAt: string }

export function Files({ path, api, run }: PanelProps) {
  const [directory, setDirectory] = useState('')
  const page = usePage<FileEntry>(api,path+'/files?'+new URLSearchParams({directory}))
  const [error,setError] = useState('')
  const [working,setWorking] = useState(false)
  const [editor,setEditor] = useState<{path:string;etag:string;text:string}|null>(null)
  async function open(entry: FileEntry) {
    if(entry.kind==='directory'){setEditor(null);setDirectory(entry.path);return}
    if(!/\.(properties|txt|json|yaml|yml|toml|conf|cfg|log|mcmeta)$/i.test(entry.path))return
    setError('')
    try {
      const response=await fetch('/api/v1'+path+'/files/content?'+new URLSearchParams({path:entry.path}))
      if(!response.ok)throw new Error('Unable to load this file.')
      setEditor({path:entry.path,etag:response.headers.get('ETag')??'',text:await response.text()})
    }catch(e){setError(errorText(e))}
  }
  async function upload(file:File) {
    setWorking(true);setError('')
    try {
      const destination=[directory,file.name].filter(Boolean).join('/')
      const result=await api<FileEntry|Job>(path+'/files/content?'+new URLSearchParams({path:destination}),{method:'PUT',body:file,headers:{'If-None-Match':'*','Idempotency-Key':crypto.randomUUID()}})
      if(result.response.status===202)throw new Error('File write queued. Refresh the directory to check its status.')
      await page.refresh()
    }catch(e){setError(errorText(e))}finally{setWorking(false)}
  }
  async function save(event: FormEvent) {
    event.preventDefault()
    if(!editor)return
    const isJSON=/\.json$|\.mcmeta$/i.test(editor.path)
    if(isJSON){try{JSON.parse(editor.text)}catch{setError('Fix the invalid JSON before saving.');return}}
    setWorking(true);setError('')
    try{
      const result=await api<FileEntry|Job>(path+'/files/content?'+new URLSearchParams({path:editor.path}),{
        method:'PUT',body:new Blob([editor.text]),headers:{'Content-Type':'application/octet-stream','If-Match':editor.etag,'Idempotency-Key':crypto.randomUUID()}})
      if(result.response.status===202)throw new Error('File write queued. Reopen the file before editing again.')
      setEditor(null);await page.refresh()
    }catch(e){setError(errorText(e))}finally{setWorking(false)}
  }
  async function edit(actionName:string, target:string) {
    let instruction:Record<string,unknown>={action:actionName,path:target}
    if(actionName==='delete'&&!window.confirm('Delete '+target+'?'))return
    if(actionName==='move'||actionName==='extract'||actionName==='chmod'){
      const value=window.prompt(actionName==='chmod'?'New octal mode (for example 0640)':'Destination path')
      if(!value)return
      instruction={...instruction,[actionName==='chmod'?'mode':'destination']:value}
    }
    if(actionName==='archive'){
      const value=window.prompt('New archive path (ending in .zip or .tar.gz)')
      if(!value)return
      instruction={action:'archive',path:value,paths:[target],format:value.endsWith('.zip')?'zip':'tar.gz'}
    }
    setWorking(true);setError('')
    try {
      const job=await run(path+'/files/actions',action('POST',{actions:[instruction]}))
      const result=(job.result as { actions?: { detail?: string; status: string }[] })?.actions?.[0]
      if(result?.status==='failed')throw new Error(result.detail??'File operation failed.')
      await page.refresh()
    } catch(e){setError(errorText(e))} finally{setWorking(false)}
  }
  return <div className="stack"><Panel heading="File manager" icon={<Folder size={18}/>} actions={<div className="row-actions">
    <label className="button upload">{working?'Working…':'Upload'}<input type="file" disabled={working} onChange={e=>{const f=e.target.files?.[0];if(f)void upload(f);e.target.value=''}}/></label>
    <button className="button" disabled={working} onClick={()=>{const name=window.prompt('New directory name');if(name)void edit('mkdir',[directory,name].filter(Boolean).join('/'))}}><Plus size={15}/> Folder</button></div>}>
    <div className="file-path"><button className="icon-btn" disabled={!directory} aria-label="Parent directory" onClick={()=>{setEditor(null);setDirectory(directory.split('/').slice(0,-1).join('/'))}}><ChevronLeft size={17}/></button><code>/{directory}</code></div>
    <Alert>{error||page.error}</Alert>
    {page.data.length===0 ? <Message>This directory is empty or unavailable.</Message> :
    <div className="table-wrap"><table><thead><tr><th>Name</th><th>Size</th><th>Modified</th><th><span className="sr-only">Actions</span></th></tr></thead><tbody>
      {page.data.map(entry=><tr key={entry.path}><td><button className="button-text" onClick={()=>void open(entry)}>{entry.kind==='directory'?<Folder size={16}/>:<File size={16}/>} {entry.path.split('/').at(-1)}</button></td>
        <td>{entry.kind==='directory'?'—':quantity(entry.bytes)}</td><td>{utc(entry.modifiedAt)}</td>
        <td><div className="row-actions">{entry.kind==='file'&&<a className="icon-btn" aria-label={'Download '+entry.path} href={'/api/v1'+path+'/files/content?'+new URLSearchParams({path:entry.path})} download={entry.path.split('/').at(-1)}><Download size={16}/></a>}
          <select aria-label={'Actions for '+entry.path} value="" disabled={working} onChange={e=>void edit(e.target.value,entry.path)}><option value="">Actions</option><option value="move">Move or rename</option><option value="chmod">Change permissions</option>
            {entry.kind==='file'&&<option value="archive">Archive</option>}{/\.(zip|tar\.gz)$/i.test(entry.path)&&<option value="extract">Extract</option>}<option value="delete">Delete</option></select></div></td></tr>)}
    </tbody></table></div>}
    {page.more&&<button className="button inside" onClick={()=>void page.more?.()}>Load more</button>}
  </Panel>
  {editor&&<Panel heading={editor.path} icon={<File size={18}/>} actions={<button className="button" onClick={()=>setEditor(null)}>Close</button>}><form className="padded" onSubmit={save}>
    <textarea className="editor" spellCheck={false} value={editor.text} aria-label="File contents" onChange={e=>setEditor({...editor,text:e.target.value})}/>
    <button className="primary" disabled={working}>Save file</button></form></Panel>}</div>
}

type Project = { source: string; projectRef: string; name: string; summary: string; kind: string }
type Release = { source:string;projectRef:string;versionRef:string;fileRef:string;versionLabel:string;channel:string;downloadable:boolean }
type Installed = {id:string;path:string;kind:string;policy:string;versionLabel:string|null}
type Update = {jobId:string;stage:string;mode:string;updatedAt:string;planSha512:string}
type UpdateItem = { path: string; policy: string; decision: string; reason: string }
type Pack = { manifestId: string; source: string; versionLabel: string; policy: string }
type UploadKind = 'plugin' | 'mod' | 'datapack' | 'world'
const policies:Record<string,string>={notify_only:'Notify only',patch_minor:'Auto-update patch/minor',all_compatible:'Auto-update all compatible',pinned:'Version locked'}

export function Content({path,api,run}:PanelProps) {
  const [view,setView]=useState('Catalog')
  const [query,setQuery]=useState({q:'',source:'modrinth',kind:''})
  const [project,setProject]=useState<Project|null>(null)
  const [releases,setReleases]=useState<Release[]>([])
  const [release,setRelease]=useState('')
  const [world,setWorld]=useState('')
  const [busy,setBusy]=useState(false)
  const [error,setError]=useState('')
  const [pack, setPack] = useState<Pack | null>(null)
  const [uploadKind, setUploadKind] = useState<UploadKind>('plugin')
  const [selectedRun, setSelectedRun] = useState<Update | null>(null)
  const catalog=usePage<Project>(api,path+'/catalog?'+new URLSearchParams(query))
  const installed=usePage<Installed>(api,path+'/content')
  const updates=usePage<Update>(api,path+'/updates')
  useEffect(() => {
    const controller = new AbortController()
    api<Pack>(path + '/pack', { signal: controller.signal })
      .then(({ data }) => { if (!controller.signal.aborted) setPack(data) })
      .catch(() => { if (!controller.signal.aborted) setPack(null) })
    return () => controller.abort()
  }, [api, path, updates.data, installed.data])
  function search(e:FormEvent<HTMLFormElement>){
    e.preventDefault();const f=new FormData(e.currentTarget)
    setProject(null);setQuery({q:String(f.get('q')),source:String(f.get('source')),kind:String(f.get('kind'))})
  }
  async function choose(project:Project){
    setProject(project);setRelease('');setReleases([]);setError('')
    try{
      const result=await api<Page<Release>>(path+'/catalog/releases?'+new URLSearchParams({source:project.source,projectRef:project.projectRef}))
      setReleases(result.data.items.filter(r=>r.downloadable))
    }catch(e){setError(errorText(e))}
  }
  async function act(endpoint:string,options:RequestInit){
    setBusy(true);setError('')
    try {await run(path+endpoint,options);await Promise.all([installed.refresh(),updates.refresh()])}
    catch(e){setError(errorText(e))}finally{setBusy(false)}
  }
  async function installUpload(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const fields = new FormData(form)
    const file = fields.get('artifact')
    if (!(file instanceof File) || file.size === 0) return
    if (file.size > 24 * 1024 * 1024) {
      setError('Uploads are limited to 24 MiB. Import a larger file by verified HTTPS URL.')
      return
    }
    setBusy(true)
    setError('')
    try {
      const { data } = await api<{ id: string }>(path + '/content/uploads', { method: 'POST', body: file })
      const targetWorld = String(fields.get('targetWorld') ?? '').trim()
      await run(path + '/content/install', action('POST', {
        source: 'upload', uploadId: data.id, kind: uploadKind, policy: 'notify_only', fileName: file.name,
        ...(targetWorld ? { targetWorld } : {}),
      }))
      form.reset()
      await installed.refresh()
    } catch (err) {
      setError(errorText(err))
    } finally {
      setBusy(false)
    }
  }
  return <div className="stack"><Panel heading="Server content" icon={<Box size={18}/>} actions={<div className="segmented">{['Catalog','Installed','Update history'].map(name=><button type="button" key={name} className={name===view?'selected':''} onClick={()=>setView(name)}>{name}</button>)}</div>}>
    <Alert>{error || (view==='Catalog'?catalog.error:view==='Installed'?installed.error:updates.error)}</Alert>
    {view==='Catalog'&&<>
      <form className="padded toolbar" onSubmit={search}><label className="grow">Search projects<input name="q" defaultValue={query.q} placeholder="Search mods or plugins"/></label>
      <label>Provider<select name="source" defaultValue={query.source}><option value="modrinth">Modrinth</option><option value="hangar">Hangar</option><option value="curseforge">CurseForge</option></select></label>
      <label>Type<select name="kind" defaultValue={query.kind}><option value="">All</option><option value="mod">Mods</option><option value="plugin">Plugins</option><option value="datapack">Datapacks</option><option value="modpack">Modpacks</option><option value="world">Worlds</option></select></label><button className="button"><Search size={16}/> Search</button></form>
      {project&&<form className="padded install" onSubmit={e=>{
        e.preventDefault();const file=releases[Number(release)];if(!file)return
        void act('/content/install',action('POST',{source:'catalog',provider:file.source,projectRef:file.projectRef,versionRef:file.versionRef,fileRef:file.fileRef,policy:'notify_only',...(world?{targetWorld:world}:{})}))
      }}><strong>{project.name}</strong><label>Compatible release<select required value={release} onChange={e=>setRelease(e.target.value)}><option value="">Select release</option>{releases.map((r,i)=><option key={r.fileRef+r.versionRef} value={i}>{r.versionLabel}</option>)}</select></label>
        {project.kind==='datapack'&&<label>World directory<input value={world} required onChange={e=>setWorld(e.target.value)} placeholder="world"/></label>}
        <button className="primary" disabled={busy||release===''}>Install release</button></form>}
      {catalog.data.length===0 ? <Message>No compatible projects found.</Message> : <div className="catalog-grid">{catalog.data.map(p=><article key={p.source+p.projectRef} className="catalog-card"><div className="catalog-icon"><Box size={21}/></div><div><h3>{p.name}</h3><span className="muted">{title(p.kind)} · {title(p.source)}</span></div><p>{p.summary}</p><button className="button" onClick={()=>void choose(p)}>View releases</button></article>)}</div>}
      {catalog.more&&<button className="button inside" onClick={()=>void catalog.more?.()}>Load more</button>}
    </>}
    {view==='Installed'&&<>
      {pack && (
        <div className="padded row-actions">
          <strong>{title(pack.source)} pack · {pack.versionLabel}</strong>
          <select aria-label="Pack update policy" value={pack.policy} onChange={event => {
            void api<Pack>(path + '/pack/policy', payload('PUT', { policy: event.target.value }))
              .then(({ data }) => setPack(data)).catch(err => setError(errorText(err)))
          }}>
            {Object.entries(policies).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
          </select>
        </div>
      )}
      <div className="padded row-actions">
        <button className="button" disabled={busy} onClick={() => void act('/content/reconcile', action('POST'))}>Detect installed files</button>
      </div>
      {installed.data.length===0&&<Message>No managed files installed.</Message>}
      <div className="table-wrap"><table><thead><tr><th>Path</th><th>Version</th><th>Update policy</th></tr></thead><tbody>{installed.data.map(f=><tr key={f.id}><td><code>{f.path}</code></td><td>{f.versionLabel??'—'}</td>
        <td><div className="row-actions"><select aria-label={'Update policy for '+f.path} value={f.policy} onChange={e=>{void api(path+'/content/'+f.id+'/policy',payload('PUT',{policy:e.target.value})).then(()=>installed.refresh()).catch(e=>setError(errorText(e)))}}>{Object.entries(policies).map(([key,label])=><option value={key} key={key}>{label}</option>)}</select>
          {!['core', 'world'].includes(f.kind) && f.policy !== 'pinned' && <button className="button danger" disabled={busy} onClick={() => {
            if (window.confirm('Remove ' + f.path + '?')) void act('/content/' + f.id, action('DELETE'))
          }}>Remove</button>}</div></td></tr>)}</tbody></table></div>
      <form className="padded toolbar" onSubmit={installUpload}>
        <label className="grow">Upload JAR or ZIP<input name="artifact" type="file" accept=".jar,.zip" required/></label>
        <label>Type<select value={uploadKind} onChange={event => setUploadKind(event.target.value as UploadKind)}>
          <option value="plugin">Plugin</option><option value="mod">Mod</option><option value="datapack">Datapack</option><option value="world">World</option>
        </select></label>
        {(uploadKind === 'datapack' || uploadKind === 'world') && <label>World directory<input name="targetWorld" required={uploadKind === 'datapack'}/></label>}
        <button className="button" disabled={busy}>Upload and install</button>
      </form>
      <form className="padded toolbar" onSubmit={e=>{
        e.preventDefault();const data=new FormData(e.currentTarget)
        void act('/content/install',action('POST',{source:'url',url:data.get('url'),kind:data.get('kind'),sha512:data.get('sha512'),policy:'notify_only'}))
      }}><label className="grow">HTTPS import<input required name="url" type="url" placeholder="https://…"/></label><label>Type<select name="kind"><option value="mod">Mod</option><option value="plugin">Plugin</option></select></label>
        <label className="grow">SHA-512<input required name="sha512" pattern="[a-f0-9]{128}" placeholder="128 hexadecimal characters"/></label><button className="button" disabled={busy}>Import</button></form>
    </>}
    {view==='Update history'&&<>
      <div className="padded row-actions"><button className="button" disabled={busy} onClick={()=>void act('/updates',action('POST',{mode:'check'}))}>Check for updates</button>
      <button className="primary" disabled={busy} onClick={()=>void act('/updates',action('POST',{mode:'apply'}))}>Apply eligible updates</button></div>
      {updates.data.length===0?<Message>No update runs yet.</Message>:<div className="table-wrap"><table><thead><tr><th>Run</th><th>Status</th><th>Last activity</th><th>Actions</th></tr></thead><tbody>{updates.data.map(u=><tr key={u.jobId}><td>{title(u.mode)}</td><td>{title(u.stage)}</td><td>{utc(u.updatedAt)}</td><td><button className="button" onClick={() => setSelectedRun(u)}>View decisions</button></td></tr>)}</tbody></table></div>}
      {updates.more && <button className="button inside" disabled={updates.loading} onClick={() => void updates.more?.()}>Load more runs</button>}
    </>}
  </Panel>
  {view === 'Update history' && selectedRun && <UpdateDecisions key={selectedRun.jobId} api={api} path={path} update={selectedRun} close={() => setSelectedRun(null)}/>}
  </div>
}

function UpdateDecisions({ api, path, update, close }: { api: Client; path: string; update: Update; close: () => void }) {
  const decisions = usePage<UpdateItem>(api, path + '/updates/' + update.jobId + '/items')
  return <Panel heading="Update decisions" icon={<Box size={18}/>} actions={<button className="button" onClick={close}>Close</button>}>
    <Alert>{decisions.error}</Alert>
    {decisions.loading ? <Message>Loading decisions…</Message> : decisions.data.length === 0 && <Message>No file decisions were recorded for this run.</Message>}
    {decisions.data.length > 0 && <div className="table-wrap"><table>
      <thead><tr><th>Path</th><th>Decision</th><th>Reason</th></tr></thead>
      <tbody>{decisions.data.map(item => <tr key={item.path}><td><code>{item.path}</code></td><td>{title(item.decision)}</td><td>{item.reason}</td></tr>)}</tbody>
    </table></div>}
    {decisions.more && <button className="button inside" disabled={decisions.loading} onClick={() => void decisions.more?.()}>Load more decisions</button>}
  </Panel>
}

type Snapshot={id:string;kind:string;state:string;bytes:string|null;createdAt:string}
export function Backups({path,api,run}:PanelProps){
  const page=usePage<Snapshot>(api,path+'/backups')
  const [error,setError]=useState('');const [busy,setBusy]=useState(false)
  const [policy,setPolicy]=useState({keepLast:7,retentionDays:30})
  useEffect(()=>{api<typeof policy>(path+'/backup-policy').then(r=>setPolicy(r.data)).catch(()=>{})},[api,path])
  async function execute(kind:string,id?:string){
    setBusy(true);setError('')
    try{
      if(kind==='restore'){
        if(!window.confirm('Restore this backup? Current files will be snapshotted first.'))return
        const {response}=await api<Server>(path)
        await run(path+'/backups/'+id+'/restore',action('POST',undefined,{'If-Match':response.headers.get('ETag')??''}))
      } else if(kind==='delete'){
        if(!window.confirm('Delete this backup?'))return
        await run(path+'/backups/'+id,action('DELETE'))
      }else await run(path+'/backups',action('POST'))
      await page.refresh()
    }catch(e){setError(errorText(e))}finally{setBusy(false)}
  }
  return <div className="stack"><Panel heading="Backups" icon={<Archive size={18}/>} actions={<button className="primary" disabled={busy} onClick={()=>void execute('new')}><Plus size={16}/> Create backup</button>}>
    <Alert>{error||page.error}</Alert>
    {page.data.length===0?<Message>No backups available.</Message>:<div className="table-wrap"><table><thead><tr><th>Backup</th><th>Size</th><th>Created</th><th><span className="sr-only">Actions</span></th></tr></thead><tbody>{page.data.map(b=><tr key={b.id}><td>{title(b.kind)} · {title(b.state)}</td><td>{quantity(b.bytes)}</td><td>{utc(b.createdAt)}</td><td><div className="row-actions"><button className="button" disabled={busy||b.state!=='ready'} onClick={()=>void execute('restore',b.id)}>Restore</button><button className="danger icon-btn" aria-label="Delete backup" disabled={busy||b.state!=='ready'} onClick={()=>void execute('delete',b.id)}><Trash2 size={17}/></button></div></td></tr>)}</tbody></table></div>}
  </Panel>
  <Panel heading="Retention" icon={<Archive size={18}/>}><form className="padded toolbar" onSubmit={e=>{e.preventDefault();void api(path+'/backup-policy',payload('PUT',policy)).catch(e=>setError(errorText(e)))}}>
    <label>Keep most recent<input type="number" min={1} max={1000} value={policy.keepLast} onChange={e=>setPolicy({...policy,keepLast:Number(e.target.value)})}/></label><label>Keep for days<input type="number" min={1} max={3650} value={policy.retentionDays} onChange={e=>setPolicy({...policy,retentionDays:Number(e.target.value)})}/></label><button className="button">Save retention</button>
  </form></Panel></div>
}

type Schedule={id:string;timing:{intervalSeconds?:number;cron?:string;timezone?:string};task:{action:string;arguments:Record<string,unknown>};enabled:boolean;nextRunAt:string|null}
export function Schedules({path,api}:{path:string;api:Client}){
  const page=usePage<Schedule>(api,path+'/schedules')
  const [mode,setMode]=useState('interval');const [task,setTask]=useState('backup');const [error,setError]=useState('')
  async function save(e:FormEvent<HTMLFormElement>){
    e.preventDefault();const f=new FormData(e.currentTarget)
    const timing=mode==='interval'?{intervalSeconds:Number(f.get('minutes'))*60}:{cron:f.get('cron'),timezone:f.get('timezone')}
    const args=task==='command'?{command:f.get('text')}:task==='broadcast'?{message:f.get('text')}:task==='update_check'?{apply:false}:{}
    try{await api(path+'/schedules',payload('POST',{timing,task:{action:task,arguments:args},enabled:true}));await page.refresh()}
    catch(e){setError(errorText(e))}
  }
  return <div className="stack"><Panel heading="Schedules" icon={<CalendarClock size={18}/>}><Alert>{error||page.error}</Alert>
    {page.data.length===0?<Message>No scheduled tasks.</Message>:<div className="table-wrap"><table><thead><tr><th>Task</th><th>Timing</th><th>Next run</th><th><span className="sr-only">Actions</span></th></tr></thead>
    <tbody>{page.data.map(v=><tr key={v.id}><td>{title(v.task.action)}</td><td>{v.timing.cron??((v.timing.intervalSeconds??0)/60+' min')}</td><td>{utc(v.nextRunAt)}</td><td><div className="row-actions">
      <button className="button" onClick={()=>void api(path+'/schedules/'+v.id,payload('PUT',{timing:v.timing,task:v.task,enabled:!v.enabled})).then(()=>page.refresh()).catch(e=>setError(errorText(e)))}>{v.enabled?'Disable':'Enable'}</button>
      <button className="icon-btn danger" aria-label="Delete schedule" onClick={()=>void api(path+'/schedules/'+v.id,{method:'DELETE'}).then(()=>page.refresh()).catch(e=>setError(errorText(e)))}><Trash2 size={16}/></button></div></td></tr>)}</tbody></table></div>}
  </Panel>
  <Panel heading="Add schedule" icon={<Plus size={18}/>}><form className="padded toolbar" onSubmit={save}><label>Task<select value={task} onChange={e=>setTask(e.target.value)}>{['backup','restart','update_check','broadcast','command'].map(x=><option value={x} key={x}>{title(x)}</option>)}</select></label>
    <label>Timing<select value={mode} onChange={e=>setMode(e.target.value)}><option value="interval">Interval</option><option value="cron">Cron</option></select></label>
    {mode==='interval'?<label>Every minute(s)<input name="minutes" type="number" min={1} defaultValue={60} required/></label>:<><label>Cron expression<input name="cron" placeholder="0 3 * * *" required/></label><label>Time zone<input name="timezone" defaultValue="UTC" required/></label></>}
    {(task==='command'||task==='broadcast')&&<label className="grow">{title(task)}<input name="text" required/></label>}<button className="primary">Add schedule</button></form></Panel></div>
}

type Player={id:string;name:string}
export function Players({path,api,run}:PanelProps){
  const page=usePage<Player>(api,path+'/players')
  const [error,setError]=useState('')
  function moderate(player:Player,command:string){
    if(!command||!window.confirm(title(command)+' '+player.name+'?'))return
    void run(path+'/players/'+player.id+'/actions',action('POST',{action:command})).then(()=>page.refresh()).catch(e=>setError(errorText(e)))
  }
  return <Panel heading="Online players" icon={<Users size={18}/>} actions={<button className="button" onClick={()=>void page.refresh()}>Refresh</button>}>
    <Alert>{error||page.error}</Alert>{page.data.length===0?<Message>No online players reported.</Message>:<div className="table-wrap"><table><thead><tr><th>Player</th><th>Moderation</th></tr></thead><tbody>
    {page.data.map(p=><tr key={p.id}><td>{p.name}</td><td><select aria-label={'Moderate '+p.name} value="" onChange={e=>moderate(p,e.target.value)}><option value="">Choose an action</option>{['kick','ban','allowlist_add','allowlist_remove','op','deop'].map(c=><option key={c} value={c}>{title(c)}</option>)}</select></td></tr>)}
    </tbody></table></div>}</Panel>
}

type Member={userId:string;role:string;permissions:string[]}
type Audit={id:string;action:string;outcome:string;occurredAt:string}
export function Settings({path,api,run,server,admin,reload}:PanelProps&{server:Server;admin:boolean;reload:()=>void}){
  const members=usePage<Member>(api,path+'/members')
  const audit=usePage<Audit>(api,path+'/audit')
  const [error,setError]=useState('');const [busy,setBusy]=useState(false)
  async function save(e:FormEvent<HTMLFormElement>){
    e.preventDefault();const f=new FormData(e.currentTarget);setError('')
    try{
      const {response}=await api(path)
      await api(path,{...payload('PATCH',{name:f.get('name'),jvmPreset:f.get('preset'),restartOnCrash:f.has('crash'),updateOnRestart:f.has('updates')}),headers:{'If-Match':response.headers.get('ETag')??''}})
      reload()
    }catch(e){setError(errorText(e))}
  }
  async function instanceAction(name:string){
    setBusy(true);setError('')
    try{
      if(name==='clone'){
        const label=window.prompt('Clone name. Only stopped servers can be cloned.')
        if(!label||!window.confirm('Accept the Minecraft EULA for this clone?'))return
        await run(path+'/clone',action('POST',{name:label,targetNodeId:server.nodeId,eulaAccepted:true}))
      }else if(name==='kill'){
        if(!window.confirm('Force stop this server? Data may be lost.'))return
        await run(path+'/power',action('POST',{action:'kill'}))
      } else if(window.confirm('Permanently delete '+server.name+'?')){
        const {response}=await api(path)
        await run(path,action('DELETE',undefined,{'If-Match':response.headers.get('ETag')??''}))
      }
      reload()
    }catch(e){setError(errorText(e))}finally{setBusy(false)}
  }
  return <div className="stack"><Panel heading="Server settings" icon={<HardDrive size={18}/>}>
    <Alert>{error}</Alert><form className="padded" onSubmit={save}><div className="form-grid"><label>Name<input name="name" defaultValue={server.name} required/></label><label>JVM profile<select name="preset" defaultValue={server.jvmPreset}><option value="balanced">Balanced</option><option value="aikar">Aikar style</option></select></label></div>
    <label className="check"><input type="checkbox" name="crash" defaultChecked={server.restartOnCrash}/> Restart on crash</label><label className="check"><input type="checkbox" name="updates" defaultChecked={server.updateOnRestart}/> Check for updates on restart</label>
    <button className="primary">Save settings</button></form><div className="padded row-actions"><button className="button" disabled={busy} onClick={()=>void instanceAction('clone')}>Clone server</button><button className="button danger" disabled={busy} onClick={()=>void instanceAction('kill')}>Force stop</button><button className="button danger" disabled={busy} onClick={()=>void instanceAction('delete')}>Delete server</button></div>
  </Panel>
  {!members.error&&<Panel heading="Server access" icon={<Shield size={18}/>}>
    {members.data.length===0?<Message>No members.</Message>:<div className="table-wrap"><table><thead><tr><th>User ID</th><th>Role</th><th>Permissions</th></tr></thead><tbody>{members.data.map(row=><tr key={row.userId}><td><code>{row.userId}</code></td><td>{title(row.role)}</td><td>{row.permissions.join(', ')||'Role defaults'}</td></tr>)}</tbody></table></div>}
    <form className="padded toolbar" onSubmit={e=>{e.preventDefault();const f=new FormData(e.currentTarget);const role=String(f.get('role'));void api(path+'/members/'+encodeURIComponent(String(f.get('user'))),payload('PUT',{role,permissions:role==='custom'?String(f.get('permissions')).split(',').map(i=>i.trim()).filter(Boolean):[]})).then(()=>members.refresh()).catch(e=>setError(errorText(e)))}}>
      <label className="grow">User ID<input name="user" required placeholder="Account UUID"/></label><label>Role<select name="role">{['viewer','operator','owner','custom'].map(role=><option key={role} value={role}>{title(role)}</option>)}</select></label>
      <label className="grow">Custom permissions<input name="permissions" placeholder="console.read, files.read"/></label><button className="button">Save access</button></form>
  </Panel>}
  {(admin||!audit.error)&&<Panel heading="Audit log" icon={<Shield size={18}/>}>{audit.data.length===0?<Message>No audit events.</Message>:<div className="table-wrap"><table><thead><tr><th>Action</th><th>Outcome</th><th>Time</th></tr></thead><tbody>
    {audit.data.map(v=><tr key={v.id}><td>{v.action}</td><td>{title(v.outcome)}</td><td>{utc(v.occurredAt)}</td></tr>)}</tbody></table></div>}</Panel>}</div>
}

export function Nodes({ api }: { api: Client }) {
  const page = usePage<Node>(api, '/nodes')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  async function change(path: string, method: string, body: unknown) {
    setBusy(true)
    setError('')
    try {
      await api(path, payload(method, body))
      await page.refresh()
      return true
    } catch (err) {
      setError(errorText(err))
      return false
    } finally {
      setBusy(false)
    }
  }

  async function enroll(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    const fields = new FormData(form)
    if (await change('/nodes', 'POST', { name: fields.get('name'), identitySha256: fields.get('fingerprint') })) form.reset()
  }

  return <div className="stack">
    <div className="fleet-title"><div><h1>Worker nodes</h1><p>Review worker capacity and control where new servers can run.</p></div></div>
    <Panel heading="Registered nodes" icon={<HardDrive size={18}/>} actions={
      <button className="button" disabled={busy || page.loading} onClick={() => void page.refresh()}>Refresh</button>
    }>
      <Alert>{error || page.error}</Alert>
      {!page.data.length ? !page.error && <Message>{page.loading ? 'Loading workers…' : 'No nodes enrolled.'}</Message> : <div className="table-wrap"><table>
        <thead><tr><th scope="col">Worker</th><th scope="col">Placement</th><th scope="col">Capacity</th><th scope="col">Last heartbeat</th><th scope="col"><span className="sr-only">Actions</span></th></tr></thead>
        <tbody>{page.data.map(node => {
          const state = node.revoked ? 'Revoked' : node.draining ? 'Draining' : node.capacity ? 'Enabled' : 'Awaiting connection'
          return <tr key={node.id}>
            <th scope="row">{node.name}</th>
            <td><span className={'status ' + (node.revoked ? 'failed' : node.draining ? 'working' : node.capacity ? 'running' : '')}><i aria-hidden="true"/>{state}</span></td>
            <td>{node.capacity ? `${node.capacity.cpuMillis / 1000} vCPU · ${quantity(node.capacity.memoryBytes)} RAM · ${quantity(node.capacity.diskBytes)} disk` : '—'}</td>
            <td>{utc(node.lastSeenAt)}</td>
            <td><button className="button" disabled={busy || page.loading || node.revoked} onClick={() => void change('/nodes/' + node.id, 'PATCH', { draining: !node.draining })}>{node.draining ? 'Allow placement' : 'Drain'}</button></td>
          </tr>
        })}</tbody>
      </table></div>}
      {page.more && <button className="button inside" disabled={page.loading || busy} onClick={() => void page.more?.()}>Load more workers</button>}
    </Panel>
    <Panel heading="Enroll node" icon={<Plus size={18}/>}>
      <form className="padded toolbar" onSubmit={enroll}>
        <label>Node name<input name="name" required/></label>
        <label className="grow">TLS certificate SHA-256<input name="fingerprint" required pattern="[a-fA-F0-9]{64}" placeholder="64 hexadecimal characters"/></label>
        <button className="primary" disabled={busy || page.loading}>Enroll node</button>
      </form>
    </Panel>
  </div>
}
