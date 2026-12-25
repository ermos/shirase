import { useState, type ReactNode } from 'react'
import { call, useApi, type Channel, type Project, type Sender } from './api'
import { WithAws } from './Aws'
import { Senders } from './Senders'
import { Block, channels, Code, Confirm, go, Link, Problem, useAction } from './ui'

const about: Record<Channel, string> = {
  email: 'From your own domain, with delivery, bounce and spam tracking.',
  sms: 'Through the same AWS connection as email.',
  slack: 'Paste the webhook address of a channel.',
  discord: 'Paste the webhook address of a channel.',
  whatsapp: 'Through your WhatsApp Business account, with a template approved by Meta.',
  push: 'Notifications in the browser of your users. No account needed.',
}
const pages: Record<Channel, () => ReactNode> = {
  email: EmailBrick,
  sms: SmsBrick,
  slack: () => <HookBrick key="slack" channel="slack" placeholder="https://hooks.slack.com/services/..." help="https://api.slack.com/messaging/webhooks" />,
  discord: () => <HookBrick key="discord" channel="discord" placeholder="https://discord.com/api/webhooks/..." help="https://support.discord.com/hc/en-us/articles/228383668" />,
  whatsapp: WhatsAppBrick,
  push: PushBrick,
}

export function Bricks() {
  const { data, error } = useApi<Record<Channel, boolean>>('~/bricks', 5000)
  const none = data && !Object.values(data).some(Boolean)
  return (
    <>
      <h1>{none ? 'Plug in a first brick' : 'Bricks'}</h1>
      <p className="lead">Each brick is a channel your apps can send on. They all use the same API.</p>
      <Problem>{error}</Problem>
      <ul className="bricks">
        {(Object.keys(channels) as Channel[]).map((c) => (
          <li key={c}>
            <Link href={`~/bricks/${c}`} className={data?.[c] ? 'brick on' : 'brick'}>
              <strong>{channels[c]}</strong>
              <span>{about[c]}</span>
              <em>{data && (data[c] ? 'Ready' : 'Plug in')}</em>
            </Link>
          </li>
        ))}
      </ul>
    </>
  )
}

export function BrickPage({ channel }: { channel: string }) {
  if (!Object.hasOwn(pages, channel)) return <h1>This brick does not exist</h1>
  const Page = pages[channel as Channel]
  return (
    <>
      <p>
        <Link href="~/bricks">All bricks</Link>
      </p>
      <h1>{channels[channel as Channel]}</h1>
      <Page />
    </>
  )
}

function Example({ message }: { message: Record<string, string> }) {
  return (
    <section>
      <h2>From your app</h2>
      <p>
        With an <Link href="~/keys">API key</Link>:
      </p>
      <Code>{`curl ${location.origin}/api/v1/messages \\
  -H "Authorization: Bearer YOUR_API_KEY" \\
  -d '${JSON.stringify(message, null, 2).replaceAll("'", "'\\''")}'`}</Code>
    </section>
  )
}

/** A form that sends a test, then follows it. */
function Test({ message, children }: { message: () => object; children?: ReactNode }) {
  const { busy, error, submit } = useAction()
  return (
    <section>
      <h2>Send a test</h2>
      <form onSubmit={submit(async () => go('~/messages/' + (await call<{ id: string }>('POST', '~/messages', message())).id))}>
        {children && <div className="fields">{children}</div>}
        <Problem>{error}</Problem>
        <button disabled={busy}>Send test</button>
      </form>
    </section>
  )
}

function EmailBrick() {
  return (
    <WithAws>
      {(aws) => (
        <>
          {!aws.account.sending && <Problem>AWS paused sending on this account. The SES console says why.</Problem>}
          {aws.account.sandbox && (
            <section className="reveal">
              <h2>Your SES account is in the sandbox</h2>
              <p>AWS only delivers to addresses you verified as senders, and to the simulator. Ask AWS to lift it before you go live.</p>
              <a className="button" href={`https://${aws.region}.console.aws.amazon.com/ses/home?region=${aws.region}#/account`} target="_blank" rel="noreferrer">
                Request production access
              </a>
            </section>
          )}
          <EmailSenders />
          <p>
            {aws.account.daily_sent.toLocaleString()} emails sent in 24 hours
            {aws.account.daily_max >= 0 && `, out of ${aws.account.daily_max.toLocaleString()}`}. At most {aws.account.rate} per second.
          </p>
        </>
      )}
    </WithAws>
  )
}

// The mailbox simulator of SES works even in the sandbox, and costs no reputation.
const simulator = {
  'success@simulator.amazonses.com': 'Simulate a delivery',
  'bounce@simulator.amazonses.com': 'Simulate a bounce',
  'complaint@simulator.amazonses.com': 'Simulate a spam report',
}

function EmailSenders() {
  const { data, error, reload } = useApi<Sender[]>('~/senders', 5000)
  const project = useApi<Project>('~')
  const [target, setTarget] = useState(Object.keys(simulator)[0])
  const [address, setAddress] = useState('')
  if (!data) return <Problem>{error}</Problem>
  const sender = (data.find((s) => s.status === 'verified') ?? data[0])?.name ?? 'example.com'
  const suggestion = sender.includes('@') ? sender : 'contact@' + sender
  // Without "from", the default of the project is used.
  const from: { from?: string } = project.data?.default_from ? {} : { from: suggestion }
  return (
    <>
      <Problem>{error}</Problem>
      <Senders senders={data} reload={reload} />
      {data.length > 0 && project.data && <DefaultFrom project={project.data} suggestion={suggestion} onSaved={project.reload} />}
      {data.some((s) => s.status === 'verified') && (
        <Test
          message={() => ({
            channel: 'email',
            ...from,
            to: target || address,
            subject: 'The email brick works',
            text: 'This test went from Shirase through Amazon SES.',
            html: '<p>This test went from <strong>Shirase</strong> through Amazon SES.</p>',
          })}
        >
          <label>
            To
            <select value={target} onChange={(e) => setTarget(e.target.value)}>
              {Object.entries(simulator).map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
              <option value="">A real address</option>
            </select>
          </label>
          {!target && (
            <label>
              Address
              <input type="email" required autoFocus value={address} onChange={(e) => setAddress(e.target.value)} />
            </label>
          )}
        </Test>
      )}
      <Example message={{ channel: 'email', ...from, to: 'success@simulator.amazonses.com', subject: 'Hello', html: '<p>Hello from Shirase</p>' }} />
    </>
  )
}

function DefaultFrom({ project, suggestion, onSaved }: { project: Project; suggestion: string; onSaved: () => void }) {
  const [typed, setTyped] = useState<string>()
  const [saved, setSaved] = useState(false)
  const { busy, error, submit } = useAction()
  return (
    <section>
      <h2>Default sender</h2>
      <form
        className="inline"
        onSubmit={submit(async () => {
          await call('PUT', '~', { default_from: typed ?? project.default_from })
          setSaved(true)
          onSaved()
        })}
      >
        <label>
          Used when your app gives no “from”
          <input
            value={typed ?? project.default_from}
            placeholder={`${project.name} <${suggestion}>`}
            onChange={(e) => {
              setTyped(e.target.value)
              setSaved(false)
            }}
          />
        </label>
        <button disabled={busy}>{saved ? 'Saved' : 'Save'}</button>
      </form>
      <Problem>{error}</Problem>
    </section>
  )
}

function SmsBrick() {
  const [to, setTo] = useState('')
  return (
    <WithAws>
      {(aws) => (
        <>
          {aws.sms_sandbox && (
            <section className="reveal">
              <h2>Your SNS account is in the SMS sandbox</h2>
              <p>AWS only texts numbers you verified in its console. That is also where you leave the sandbox and raise the monthly spending limit.</p>
              <a className="button" href={`https://${aws.region}.console.aws.amazon.com/sns/v3/home?region=${aws.region}#/mobile/text-messaging`} target="_blank" rel="noreferrer">
                Open SMS settings
              </a>
            </section>
          )}
          <p>AWS charges for each text message, and some countries require you to register first. A message stays on Sent: SNS does not report its delivery to Shirase.</p>
          <Test message={() => ({ channel: 'sms', to, text: 'The SMS brick works.' })}>
            <label>
              Phone number
              <input type="tel" required value={to} onChange={(e) => setTo(e.target.value)} placeholder="+33612345678" />
              <small>With its country code.</small>
            </label>
          </Test>
          <Example message={{ channel: 'sms', to: '+33612345678', text: 'Your code is 1234' }} />
        </>
      )}
    </WithAws>
  )
}

function HookBrick({ channel, placeholder, help }: { channel: 'slack' | 'discord'; placeholder: string; help: string }) {
  const { data, error, reload } = useApi<string[]>('~/destinations/' + channel)
  const [name, setName] = useState('')
  const [url, setUrl] = useState('')
  const [chosen, setChosen] = useState('')
  const { busy, error: failed, run, submit } = useAction()
  const to = data?.includes(chosen) ? chosen : data?.[0]
  return (
    <>
      <p className="lead">
        Create a webhook in {channels[channel]} (<a href={help} target="_blank" rel="noreferrer">how to</a>), then paste its address here.
      </p>
      <form
        onSubmit={submit(async () => {
          await call('POST', '~/destinations/' + channel, { name, url })
          setName('')
          setUrl('')
          reload()
        })}
      >
        <div className="fields">
          <label>
            Channel name
            <input required maxLength={100} value={name} onChange={(e) => setName(e.target.value)} placeholder="ops" />
            <small>The name your apps will use.</small>
          </label>
          <label>
            Webhook address
            <input type="url" required value={url} onChange={(e) => setUrl(e.target.value)} placeholder={placeholder} autoComplete="off" />
          </label>
        </div>
        <Problem>{error ?? failed}</Problem>
        <button disabled={busy}>Add channel</button>
      </form>
      <ul className="rows">
        {data?.map((n) => (
          <li key={n} className="row">
            <div>
              <strong>#{n}</strong>
            </div>
            <Confirm label="Remove" sure="Remove this channel" onConfirm={() => run(() => call('DELETE', `~/destinations/${channel}/${encodeURIComponent(n)}`).then(reload))} />
          </li>
        ))}
      </ul>
      {to && (
        <Test message={() => ({ channel, to, text: `The ${channels[channel]} brick works.` })}>
          <label>
            Channel
            <select value={to} onChange={(e) => setChosen(e.target.value)}>
              {data!.map((n) => (
                <option key={n}>{n}</option>
              ))}
            </select>
          </label>
        </Test>
      )}
      <Example message={{ channel, to: to ?? 'ops', text: 'Version 2.1 is live' }} />
    </>
  )
}

const template = { name: 'shirase_message', body: 'You have a new notification: {{1}} This message was sent automatically.' }

function WhatsAppBrick() {
  const { data, error, reload } = useApi<{ connected: boolean; phone_id?: string; template?: string; language?: string }>('~/whatsapp')
  const [form, setForm] = useState({ phone_id: '', token: '', template: template.name, language: 'en' })
  const [to, setTo] = useState('')
  const { busy, error: failed, run, submit } = useAction()
  const field = (name: keyof typeof form) => ({ required: true, value: form[name], onChange: (e: { target: { value: string } }) => setForm({ ...form, [name]: e.target.value }) })
  if (!data) return <Problem>{error}</Problem>
  if (data.connected) {
    return (
      <>
        <p>
          Connected with the phone number ID {data.phone_id} and the template {data.template} ({data.language}). A message stays on Sent: Shirase does not hear from Meta whether it was delivered.
        </p>
        <Problem>{error ?? failed}</Problem>
        <Confirm label="Disconnect" sure="Disconnect WhatsApp" onConfirm={() => run(() => call('DELETE', '~/whatsapp').then(reload))} />
        <Test message={() => ({ channel: 'whatsapp', to, text: 'The WhatsApp brick works.' })}>
          <label>
            Phone number
            <input type="tel" required value={to} onChange={(e) => setTo(e.target.value)} placeholder="+33612345678" />
            <small>With its country code.</small>
          </label>
        </Test>
        <Example message={{ channel: 'whatsapp', to: '+33612345678', text: 'Your order is ready.' }} />
      </>
    )
  }
  return (
    <>
      <p className="lead">
        You need a WhatsApp Business account with a phone number (<a href="https://developers.facebook.com/docs/whatsapp/cloud-api/get-started" target="_blank" rel="noreferrer">how to</a>). Meta charges for the messages.
      </p>
      <section>
        <h2>1. Have a template approved</h2>
        <p>
          WhatsApp only lets a business write first with an approved template. In <a href="https://business.facebook.com/wa/manage/message-templates/" target="_blank" rel="noreferrer">WhatsApp Manager</a>, create one named <code>{template.name}</code>, in the Utility category, with this body. Shirase puts your text in place of {'{{1}}'}, on a single line.
        </p>
        <Code>{template.body}</Code>
      </section>
      <section>
        <h2>2. Connect</h2>
        <form onSubmit={submit(() => call('PUT', '~/whatsapp', form).then(reload))}>
          <div className="fields">
            <label>
              Phone number ID
              <input {...field('phone_id')} inputMode="numeric" />
              <small>Shown by Meta under the number.</small>
            </label>
            <label>
              Access token
              <input {...field('token')} type="password" autoComplete="off" />
              <small>From a system user. The one on the start page expires within a day.</small>
            </label>
            <label>
              Template name
              <input {...field('template')} />
            </label>
            <label>
              Template language
              <input {...field('language')} />
              <small>Its code, such as en, en_US or fr.</small>
            </label>
          </div>
          <Problem>{error ?? failed}</Problem>
          <button disabled={busy}>Connect WhatsApp</button>
        </form>
      </section>
    </>
  )
}

function PushBrick() {
  const { data, error, reload } = useApi<{ public_key: string; subscribers: number }>('~/push')
  const { busy, error: failed, run } = useAction()
  const tryIt = () =>
    run(async () => {
      const helper = '/shirase-push.js' // the very file given to the user below
      const { subscribe } = await import(/* @vite-ignore */ helper)
      const subscription: PushSubscription = await subscribe(data!.public_key)
      await call('POST', '~/push/subscriptions', { to: 'dashboard', subscription })
      reload()
      const { id } = await call<{ id: string }>('POST', '~/messages', {
        channel: 'push', to: 'dashboard', subject: 'The push brick works', text: 'Click to come back to Shirase.', url: location.origin,
      })
      go('~/messages/' + id)
    })
  return (
    <>
      <Problem>{error ?? failed}</Problem>
      {data && (
        <>
          <p className="lead">
            {data.subscribers === 0 ? 'No browser is subscribed yet.' : `Subscribed browsers: ${data.subscribers.toLocaleString()}.`}
          </p>
          <button type="button" disabled={busy} onClick={tryIt}>
            Try it in this browser
          </button>
          <section>
            <h2>1. Add two files to your site</h2>
            <p>
              Put <a href="/shirase-sw.js" download>shirase-sw.js</a> and <a href="/shirase-push.js" download>shirase-push.js</a> at the root of your site. It must use HTTPS.
            </p>
          </section>
          <section>
            <h2>2. Subscribe your user, from a button</h2>
            <Code>{`import { subscribe } from '/shirase-push.js'

button.onclick = async () => {
  const subscription = await subscribe('${data.public_key}')
  await fetch('/your-backend/push', { method: 'POST', body: JSON.stringify(subscription) })
}`}</Code>
          </section>
          <section>
            <h2>3. Forward the subscription from your backend</h2>
            <p>Use the id of the logged in user. Your backend does it so that nobody can subscribe in the name of someone else.</p>
            <Code>{`curl ${location.origin}/api/v1/push/subscriptions \\
  -H "Authorization: Bearer YOUR_API_KEY" \\
  -d '{ "to": "user-42", "subscription": SUBSCRIPTION }'`}</Code>
          </section>
          <Example message={{ channel: 'push', to: 'user-42', subject: 'Your order is ready', text: 'Come and pick it up', url: 'https://example.com/orders/1' }} />
        </>
      )}
    </>
  )
}

export const Brand = () => (
  <span className="mark" aria-hidden="true">
    <Block status="queued" />
    <Block status="empty" />
    <Block status="empty" />
  </span>
)
