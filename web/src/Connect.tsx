import { useState } from 'react'
import { call, useApi, type ApiKey, type Project, type Webhook } from './api'
import { Code, Confirm, Copy, go, Link, Problem, useAction, When } from './ui'

export function Keys() {
  const { data, error, reload } = useApi<ApiKey[]>('~/keys')
  const [name, setName] = useState('')
  const [token, setToken] = useState('')
  const { busy, error: failed, run, submit } = useAction()
  return (
    <>
      <h1>API keys</h1>
      <p className="lead">A key sends in the name of this project, on every brick. Your app does not have to say which project it is.</p>
      {token && (
        <section className="reveal">
          <h2>Copy your key now</h2>
          <p>Shirase keeps only a fingerprint of it and cannot show it again.</p>
          <Code>{token}</Code>
          <p>
            Each <Link href="~/bricks">brick</Link> has an example to start from.
          </p>
        </section>
      )}
      <form
        className="inline"
        onSubmit={submit(async () => {
          setToken((await call<{ token: string }>('POST', '~/keys', { name })).token)
          setName('')
          reload()
        })}
      >
        <label>
          App name
          <input required maxLength={100} value={name} onChange={(e) => setName(e.target.value)} placeholder="Online shop" />
        </label>
        <button disabled={busy}>Create key</button>
      </form>
      <Problem>{error ?? failed}</Problem>
      <ul className="rows">
        {data?.map((k) => (
          <li key={k.id} className="row">
            <div>
              <strong>{k.name}</strong>
              <p className="state">
                <code>{k.hint}…</code> Last used: <When at={k.last_used_at} />
              </p>
            </div>
            <Confirm label="Revoke" sure="Revoke this key" onConfirm={() => run(() => call('DELETE', `~/keys/${k.id}`).then(reload))} />
          </li>
        ))}
      </ul>
      <section>
        <h2>Send and forget</h2>
        <p>
          Once Shirase answers with an id, the message is saved and your app is done: outages are tried again for 24 hours. For the few messages you want to follow, send your own reference in the <code>Idempotency-Key</code> header, and ask for it later:
        </p>
        <Code>{`curl "${location.origin}/api/v1/messages?idempotency_key=order-1234" \\
  -H "Authorization: Bearer YOUR_API_KEY"`}</Code>
      </section>
    </>
  )
}

export function Webhooks() {
  const { data, error, reload } = useApi<Webhook[]>('~/webhooks', 5000)
  const [url, setUrl] = useState('')
  const { busy, error: failed, run, submit } = useAction()
  return (
    <>
      <h1>Webhooks</h1>
      <p className="lead">Shirase calls these addresses when a message is sent, delivered, delayed, bounced, marked as spam or failed.</p>
      <form
        className="inline"
        onSubmit={submit(async () => {
          await call('POST', '~/webhooks', { url })
          setUrl('')
          reload()
        })}
      >
        <label>
          Address to call
          <input type="url" required value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://example.com/webhooks" />
        </label>
        <button disabled={busy}>Add webhook</button>
      </form>
      <Problem>{error ?? failed}</Problem>
      <ul className="rows">
        {data?.map((w) => (
          <li key={w.id} className="row">
            <div>
              <strong>{w.url}</strong>
              <p className={w.last_error ? 'state failed' : 'state'}>
                {w.last_error ? `Last call failed: ${w.last_error}` : <>Last successful call: <When at={w.last_success_at} /></>}
              </p>
            </div>
            <div className="actions">
              <Copy text={w.secret} label="Copy signing secret" />
              <Confirm label="Remove" sure="Remove this webhook" onConfirm={() => run(() => call('DELETE', `~/webhooks/${w.id}`).then(reload))} />
            </div>
          </li>
        ))}
      </ul>
      <section>
        <h2>Check that a call is genuine</h2>
        <p>
          Calls are signed with the signing secret, following{' '}
          <a href="https://www.standardwebhooks.com" target="_blank" rel="noreferrer">Standard Webhooks</a>. It has libraries for most languages. A call that fails is tried again for 24 hours.
        </p>
      </section>
    </>
  )
}

export function Settings({ project, reload }: { project: Project; reload: () => void }) {
  const [name, setName] = useState(project.name)
  const { busy, error, run, submit } = useAction()
  return (
    <>
      <h1>Settings</h1>
      <form className="inline" onSubmit={submit(() => call('PUT', '~', { name }).then(reload))}>
        <label>
          Project name
          <input required maxLength={100} value={name} onChange={(e) => setName(e.target.value)} />
        </label>
        <button disabled={busy}>Rename</button>
      </form>
      <Problem>{error}</Problem>
      <section>
        <h2>Delete this project</h2>
        <p>Its keys stop working at once. Its messages, senders, channels and subscribers are deleted, for good.</p>
        <Confirm
          label="Delete the project"
          sure={`Delete ${project.name} for good`}
          onConfirm={() =>
            run(async () => {
              await call('DELETE', '~')
              go('/')
              reload()
            })
          }
        />
      </section>
    </>
  )
}
