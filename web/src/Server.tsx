import { useState } from 'react'
import { call, useApi, type User } from './api'
import { AwsConnection } from './Aws'
import { Confirm, Problem, useAction, When } from './ui'

export const minPassword = 10

/** What all projects share. */
export function Server({ username }: { username: string }) {
  return (
    <>
      <h1>Server</h1>
      <p className="lead">What all projects share.</p>
      <AwsConnection />
      <Users username={username} />
      <ChangePassword username={username} />
    </>
  )
}

function Users({ username }: { username: string }) {
  const { data, error, reload } = useApi<User[]>('/users')
  const [name, setName] = useState('')
  const [password, setPassword] = useState('')
  const { busy, error: failed, run, submit } = useAction()
  return (
    <section>
      <h2>Users</h2>
      <p>They all see and change everything, in every project.</p>
      <Problem>{error}</Problem>
      <ul className="rows">
        {data?.map((u) => (
          <li key={u.name} className="row">
            <div>
              <strong>{u.name}</strong>
              <p className="state">
                {u.name === username ? 'You' : <>Added: <When at={u.created_at} /></>}
              </p>
            </div>
            {u.name !== username && (
              <Confirm label="Remove" sure={`Remove ${u.name}`} onConfirm={() => run(() => call('DELETE', `/users/${encodeURIComponent(u.name)}`).then(reload))} />
            )}
          </li>
        ))}
      </ul>
      <form
        onSubmit={submit(async () => {
          await call('POST', '/users', { username: name, password })
          setName('')
          setPassword('')
          reload()
        })}
      >
        <div className="fields">
          <label>
            Username
            <input required maxLength={64} value={name} onChange={(e) => setName(e.target.value)} autoComplete="off" autoCapitalize="none" spellCheck={false} />
          </label>
          <label>
            Password
            <input type="password" required minLength={minPassword} value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" />
            <small>At least {minPassword} characters. They can change it once logged in.</small>
          </label>
        </div>
        <Problem>{failed}</Problem>
        <button disabled={busy}>Add user</button>
      </form>
    </section>
  )
}

function ChangePassword({ username }: { username: string }) {
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [saved, setSaved] = useState(false)
  const { busy, error, submit } = useAction()
  return (
    <section>
      <h2>Your password</h2>
      <p>Changing it logs you out of your other browsers.</p>
      <form
        onSubmit={submit(async () => {
          setSaved(false)
          await call('PUT', '/password', { current, new: next })
          setCurrent('')
          setNext('')
          setSaved(true)
        })}
      >
        <input type="hidden" name="username" autoComplete="username" value={username} readOnly />
        <div className="fields">
          <label>
            Current password
            <input type="password" required value={current} onChange={(e) => setCurrent(e.target.value)} autoComplete="current-password" />
          </label>
          <label>
            New password
            <input type="password" required minLength={minPassword} value={next} onChange={(e) => setNext(e.target.value)} autoComplete="new-password" />
          </label>
        </div>
        <Problem>{error}</Problem>
        <button disabled={busy}>Change password</button>
        {saved && <p role="status">Password changed.</p>}
      </form>
    </section>
  )
}
