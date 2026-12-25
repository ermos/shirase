import { useState } from 'react'
import { call, useApi, type AlertChannel, type Channel, type Level } from './api'
import { channels, Code, Confirm, go, Link, Problem, useAction } from './ui'

const levels: Record<Level, string> = { error: 'Errors only', warn: 'Warnings and errors', info: 'Everything' }

const recipients: Record<Exclude<Channel, 'slack' | 'discord'>, { label: string; placeholder: string }> = {
  email: { label: 'Email address', placeholder: 'team@example.com' },
  sms: { label: 'Phone number', placeholder: '+33612345678' },
  whatsapp: { label: 'Phone number', placeholder: '+33612345678' },
  push: { label: 'User id', placeholder: 'dashboard' },
}

export function Alerts() {
  const { data, error, reload } = useApi<AlertChannel[]>('~/alerts', 5000)
  const { busy, error: failed, run } = useAction()
  return (
    <>
      <h1>Alerts</h1>
      <p className="lead">Your team hears about problems here, so that your apps do not have to watch their messages.</p>
      <AddChannel onAdded={reload} />
      <Problem>{error ?? failed}</Problem>
      <ul className="rows">
        {data?.map((c) => (
          <li key={c.id} className="row">
            <div>
              <strong>
                {channels[c.channel]}, {c.to}
              </strong>
              {c.last_error && <p className="state failed">The last alert did not get through: {c.last_error}</p>}
            </div>
            <div className="actions">
              <LevelSelect
                label={`Level for ${c.to}`}
                value={c.level}
                onChange={(level) => run(() => call('POST', '~/alerts', { channel: c.channel, to: c.to, level }).then(reload))}
              />
              <button type="button" className="quiet" disabled={busy} onClick={() => run(async () => go('~/messages/' + (await call<{ id: string }>('POST', `~/alerts/${c.id}/test`)).id))}>
                Send a test
              </button>
              <Confirm label="Remove" sure="Remove this alert" onConfirm={() => run(() => call('DELETE', `~/alerts/${c.id}`).then(reload))} />
            </div>
          </li>
        ))}
      </ul>
      <section>
        <h2>What Shirase reports by itself</h2>
        <dl className="people">
          <div>
            <dt>Error</dt>
            <dd>A message or a webhook call failed for good.</dd>
          </div>
          <div>
            <dt>Warning</dt>
            <dd>An email bounced or was marked as spam, or a message is still not sent after about 2 minutes of tries.</dd>
          </div>
          <div>
            <dt>Info</dt>
            <dd>A message that was delayed is finally sent.</dd>
          </div>
        </dl>
        <p>A problem is told within seconds. If the same one happens again, you get a single count every 15 minutes at most.</p>
      </section>
      <section>
        <h2>Send your own alerts</h2>
        <p>
          With an <Link href="~/keys">API key</Link>, your app gives a level (<code>info</code>, <code>warn</code> or <code>error</code>) and what happened. The channels above that listen to this level get it.
        </p>
        <Code>{`curl ${location.origin}/api/v1/alerts \\
  -H "Authorization: Bearer YOUR_API_KEY" \\
  -d '{ "level": "warn", "title": "Stock is low", "text": "2 blue shirts left" }'`}</Code>
      </section>
    </>
  )
}

function LevelSelect({ label, value, onChange }: { label?: string; value: Level; onChange: (level: Level) => void }) {
  return (
    <select aria-label={label} value={value} onChange={(e) => onChange(e.target.value as Level)}>
      {(Object.keys(levels) as Level[]).map((l) => (
        <option key={l} value={l}>
          {levels[l]}
        </option>
      ))}
    </select>
  )
}

function AddChannel({ onAdded }: { onAdded: () => void }) {
  const [channel, setChannel] = useState<Channel>('slack')
  const [to, setTo] = useState('')
  const [level, setLevel] = useState<Level>('error')
  const { busy, error, submit } = useAction()
  return (
    <form
      onSubmit={submit(async () => {
        await call('POST', '~/alerts', { channel, to, level })
        setTo('')
        onAdded()
      })}
    >
      <div className="fields">
        <label>
          Send alerts to
          <select
            value={channel}
            onChange={(e) => {
              setChannel(e.target.value as Channel)
              setTo('')
            }}
          >
            {(['slack', 'discord', 'whatsapp', 'email', 'sms', 'push'] as Channel[]).map((c) => (
              <option key={c} value={c}>
                {channels[c]}
              </option>
            ))}
          </select>
        </label>
        {channel === 'slack' || channel === 'discord' ? (
          <Destination key={channel} channel={channel} value={to} onChange={setTo} />
        ) : (
          <label>
            {recipients[channel].label}
            <input required value={to} onChange={(e) => setTo(e.target.value)} placeholder={recipients[channel].placeholder} />
          </label>
        )}
        <label>
          Level
          <LevelSelect value={level} onChange={setLevel} />
        </label>
      </div>
      <Problem>{error}</Problem>
      <button disabled={busy}>Add alert</button>
    </form>
  )
}

function Destination({ channel, value, onChange }: { channel: Channel; value: string; onChange: (name: string) => void }) {
  const { data } = useApi<string[]>('~/destinations/' + channel)
  return (
    <label>
      Channel
      <select required value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">Choose</option>
        {data?.map((n) => (
          <option key={n}>{n}</option>
        ))}
      </select>
      {data?.length === 0 && (
        <small>
          None yet. <Link href={`~/bricks/${channel}`}>Add one to the {channels[channel]} brick</Link> first.
        </small>
      )}
    </label>
  )
}
