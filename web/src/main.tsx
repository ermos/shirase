import '@fontsource-variable/bricolage-grotesque'
import { StrictMode, useEffect, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { call, useApi, type Project, type Status } from './api'
import { Alerts } from './Alerts'
import { Brand, BrickPage, Bricks } from './Bricks'
import { Keys, Settings, Webhooks } from './Connect'
import { MessagePage, Messages } from './Messages'
import { minPassword, Server } from './Server'
import './style.css'
import { go, Link, Problem, useAction, usePath } from './ui'

const pages = [
  { path: '', title: 'Messages', page: Messages },
  { path: '/bricks', title: 'Bricks', page: Bricks },
  { path: '/alerts', title: 'Alerts', page: Alerts },
  { path: '/keys', title: 'API keys', page: Keys },
  { path: '/webhooks', title: 'Webhooks', page: Webhooks },
  { path: '/settings', title: 'Settings', page: Settings },
]

function Entrance({ claimed, onDone }: { claimed: boolean; onDone: () => void }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const { busy, error, submit } = useAction()
  return (
    <main className="entrance">
      <h1>
        Shirase <span lang="ja">知らせ</span>
      </h1>
      {!claimed && <p className="lead">Japanese for “news”. Email, SMS, Slack, Discord, WhatsApp and browser push for your apps, one brick at a time.</p>}
      <form
        onSubmit={submit(async () => {
          await call('POST', claimed ? '/login' : '/setup', { username, password })
          onDone()
        })}
      >
        <label>
          {claimed ? 'Username' : 'Choose a username'}
          <input autoFocus required maxLength={64} autoComplete="username" autoCapitalize="none" spellCheck={false} value={username} onChange={(e) => setUsername(e.target.value)} />
        </label>
        <label>
          {claimed ? 'Password' : 'Choose a password'}
          <input
            type="password"
            required
            minLength={claimed ? undefined : minPassword}
            autoComplete={claimed ? 'current-password' : 'new-password'}
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
          {!claimed && <small>At least {minPassword} characters. You can add other users later.</small>}
        </label>
        <Problem>{error}</Problem>
        <button disabled={busy}>{claimed ? 'Log in' : 'Create user'}</button>
      </form>
    </main>
  )
}

function App() {
  const { data: status, error, reload } = useApi<Status>('/status')
  useEffect(() => {
    addEventListener('logged-out', reload)
    return () => removeEventListener('logged-out', reload)
  }, [reload])

  if (!status) return <main>{error && <Problem>{error}</Problem>}</main>
  const demo = status.demo && <p className="demo">Demo: AWS is simulated, so no email or SMS leaves. The other bricks are real.</p>
  if (!status.username) {
    return (
      <>
        {demo}
        <Entrance claimed={status.claimed} onDone={reload} />
      </>
    )
  }

  return (
    <>
      {demo}
      <Dashboard username={status.username} onLogOut={() => call('POST', '/logout').finally(reload)} />
    </>
  )
}

const lastProject = 'shirase-project'

function Dashboard({ username, onLogOut }: { username: string; onLogOut: () => void }) {
  const { data: projects, error, reload } = useApi<Project[]>('/projects')
  const [, id, path = ''] = usePath().match(/^\/p\/([^/]+)(\/.+)?$/) ?? []
  const atRoot = location.pathname === '/'
  const onServer = location.pathname === '/server'
  const project = projects?.find((p) => p.id === id)
  useEffect(() => {
    if (id) localStorage.setItem(lastProject, id)
    else if (atRoot && projects?.length) {
      const last = localStorage.getItem(lastProject)
      history.replaceState(null, '', '/p/' + (projects.find((p) => p.id === last) ?? projects[0]).id)
      dispatchEvent(new PopStateEvent('popstate'))
    }
  }, [id, atRoot, projects])

  if (!projects) return <main>{error && <Problem>{error}</Problem>}</main>
  if (atRoot && projects.length) return null

  const [, section, item] = path.match(/^\/(messages|bricks)\/([^/]+)$/) ?? []
  const current = project && pages.find((p) => p.path === (section === 'messages' ? '' : section ? '/' + section : path))
  return (
    <>
      <header>
        <Link href="/" className="brand">
          <Brand /> Shirase
        </Link>
        {projects.length > 0 && (
          <select aria-label="Project" value={onServer ? 'all' : (project?.id ?? '')} onChange={(e) => go(e.target.value ? '/p/' + e.target.value : '/new')}>
            {onServer && (
              <option value="all" hidden>
                All projects
              </option>
            )}
            {projects.map((p) => (
              <option key={p.id} value={p.id}>
                {p.name}
              </option>
            ))}
            <option value="">New project…</option>
          </select>
        )}
        <nav>
          {project &&
            pages.map((p) => (
              <Link key={p.path} href={'~' + p.path} aria-current={p === current ? 'page' : undefined}>
                {p.title}
              </Link>
            ))}
        </nav>
        <Link href="/server" className="server" aria-current={onServer ? 'page' : undefined}>
          Server
        </Link>
        <button type="button" className="quiet" title={`Logged in as ${username}`} onClick={onLogOut}>
          Log out
        </button>
      </header>
      {/* The key resets the forms and lists of the previous project. */}
      <main key={id}>
        {onServer ? (
          <Server username={username} />
        ) : !id && (atRoot || location.pathname === '/new') ? (
          <NewProject first={!projects.length} onDone={reload} />
        ) : !current ? (
          <h1>This page does not exist</h1>
        ) : section === 'messages' ? (
          <MessagePage id={item} />
        ) : section ? (
          <BrickPage key={item} channel={item} />
        ) : (
          <current.page project={project} reload={reload} />
        )}
      </main>
    </>
  )
}

function NewProject({ first, onDone }: { first: boolean; onDone: () => void }) {
  const [name, setName] = useState('')
  const { busy, error, submit } = useAction()
  return (
    <>
      <h1>{first ? 'Create your first project' : 'New project'}</h1>
      <p className="lead">One project per app or product. Each has its own senders, channels, API keys and messages.</p>
      <form
        className="inline"
        onSubmit={submit(async () => {
          const { id } = await call<{ id: string }>('POST', '/projects', { name })
          go(`/p/${id}/bricks`)
          onDone()
        })}
      >
        <label>
          Project name
          <input required autoFocus maxLength={100} value={name} onChange={(e) => setName(e.target.value)} placeholder="Toto" />
        </label>
        <button disabled={busy}>Create project</button>
      </form>
      <Problem>{error}</Problem>
    </>
  )
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)
