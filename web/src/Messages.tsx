import { useDeferredValue, useState } from 'react'
import { call, useApi, type Channel, type Message, type MessageDetail } from './api'
import { channels, Confirm, Link, Problem, StatusTag, statuses, statusLabel, useAction, When } from './ui'

type Overview = { counts: Partial<Record<string, number>>; recent: Message[] }

const titleOf = (m: Message) => m.subject || m.text || 'Untitled'

export function Messages() {
  const [search, setSearch] = useState('')
  const [channel, setChannel] = useState('')
  const [status, setStatus] = useState('')
  const q = useDeferredValue(search)
  const overview = useApi<Overview>('~/overview', 3000)
  const path = `~/messages?${new URLSearchParams({ q, channel, status })}`
  const list = useApi<Message[]>(path, 3000)
  const recent = overview.data?.recent
  const counts = overview.data?.counts ?? {}
  const again = useAction()
  const waiting = (counts.queued ?? 0) + (counts.sending ?? 0)

  if (recent?.length === 0) {
    return (
      <>
        <h1>No message yet</h1>
        <p className="lead">
          <Link href="~/bricks">Plug in a brick</Link> and send a test, or <Link href="~/keys">create an API key</Link> to send from your app.
        </p>
      </>
    )
  }
  return (
    <>
      <h1>Messages</h1>
      <Problem>{overview.error ?? list.error}</Problem>
      {recent && (
        <>
          {/* Every block is also a row of the table, which is what keyboards and screen readers use. */}
          <div className="wall" aria-hidden="true">
            {recent.toReversed().map((m) => (
              <Link key={m.id} href={`~/messages/${m.id}`} tabIndex={-1} className={`block ${m.status}`} title={`${channels[m.channel]}, ${statusLabel(m.status)}: ${titleOf(m)}`} />
            ))}
          </div>
          <dl className="counts">
            {statuses
              .map((s) => [s, s === 'queued' ? waiting : (counts[s] ?? 0)] as const)
              .filter(([, n]) => n > 0)
              .map(([s, n]) => (
                <div key={s}>
                  <dt>
                    <StatusTag status={s} />
                  </dt>
                  <dd>{n.toLocaleString()}</dd>
                </div>
              ))}
          </dl>
          <small>Counts cover the last 7 days. The wall shows the last {recent.length} messages. Only email reports deliveries: other channels stop at Sent.</small>
        </>
      )}
      {!!counts.failed && (
        <Confirm
          label={`Send the ${counts.failed.toLocaleString()} failed messages again`}
          sure="Yes, send them again"
          onConfirm={() => again.run(() => call('POST', '~/retry-failed').then(overview.reload))}
        />
      )}
      <Problem>{again.error}</Problem>
      <div className="filters">
        <input type="search" aria-label="Search by recipient or content" placeholder="Recipient or content" value={search} onChange={(e) => setSearch(e.target.value)} />
        <select aria-label="Channel" value={channel} onChange={(e) => setChannel(e.target.value)}>
          <option value="">Any channel</option>
          {(Object.keys(channels) as Channel[]).map((c) => (
            <option key={c} value={c}>
              {channels[c]}
            </option>
          ))}
        </select>
        <select aria-label="Status" value={status} onChange={(e) => setStatus(e.target.value)}>
          <option value="">Any status</option>
          {statuses.map((s) => (
            <option key={s} value={s}>
              {statusLabel(s)}
            </option>
          ))}
        </select>
      </div>
      {list.data && <List key={path} path={path} first={list.data} />}
    </>
  )
}

function List({ path, first }: { path: string; first: Message[] }) {
  const [older, setOlder] = useState<Message[]>([])
  const [ended, setEnded] = useState(false)
  const { busy, error, run } = useAction()
  // New messages push old ones off the first page: keep each only once.
  const messages = [...new Map([...older, ...first].map((m) => [m.seq, m])).values()].sort((a, b) => b.seq - a.seq)
  if (!messages.length) return <p>No message matches.</p>
  return (
    <>
      <div className="scroll">
        <table>
          <thead>
            <tr>
              <th>Status</th>
              <th>Channel</th>
              <th>To</th>
              <th>Message</th>
              <th>Created</th>
            </tr>
          </thead>
          <tbody>
            {messages.map((m) => (
              <tr key={m.id}>
                <td>
                  <StatusTag status={m.status} />
                </td>
                <td>{channels[m.channel]}</td>
                <td>{m.to.join(', ')}</td>
                <td className="title">
                  <Link href={`~/messages/${m.id}`}>{titleOf(m)}</Link>
                </td>
                <td>
                  <When at={m.created_at} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <Problem>{error}</Problem>
      {messages.length >= 50 && !ended && (
        <button
          type="button"
          className="quiet"
          disabled={busy}
          onClick={() =>
            run(async () => {
              const page = await call<Message[]>('GET', `${path}&before=${messages[messages.length - 1].seq}`)
              setOlder([...messages, ...page])
              setEnded(page.length < 50)
            })
          }
        >
          Show older messages
        </button>
      )}
    </>
  )
}

export function MessagePage({ id }: { id: string }) {
  const again = useAction()
  const { data: m, error, reload } = useApi<MessageDetail>('~/messages/' + encodeURIComponent(id), 2000)
  if (!m) return <Problem>{error}</Problem>
  const facts = { Channel: [channels[m.channel]], From: m.from ? [m.from] : [], To: m.to, Cc: m.cc, Bcc: m.bcc, 'Reply to': m.reply_to, Reference: m.idempotency_key ? [m.idempotency_key] : [], Opens: m.url ? [m.url] : [] }
  return (
    <>
      <p>
        <Link href="~">All messages</Link>
      </p>
      <h1>{m.subject || `${channels[m.channel]} to ${m.to[0]}`}</h1>
      <StatusTag status={m.status} />
      <Problem>{m.error}</Problem>
      {m.status === 'queued' && m.error && (
        <p>
          Shirase tries again by itself. Next try: <When at={m.next_attempt_at} />
        </p>
      )}
      {m.status === 'failed' && (
        <button type="button" disabled={again.busy} onClick={() => again.run(() => call('POST', `~/messages/${m.id}/retry`).then(reload))}>
          Send again
        </button>
      )}
      <Problem>{again.error}</Problem>
      <dl className="people">
        {Object.entries(facts)
          .filter(([, list]) => list.length)
          .map(([label, list]) => (
            <div key={label}>
              <dt>{label}</dt>
              <dd>{list.join(', ')}</dd>
            </div>
          ))}
      </dl>
      <ol className="trail">
        <li>
          <StatusTag status="queued" /> <When at={m.created_at} />
        </li>
        {m.events.map((ev) => (
          <li key={ev.id}>
            <details>
              <summary>
                <StatusTag status={ev.type} /> <When at={ev.created_at} />
              </summary>
              <pre tabIndex={0}>{JSON.stringify(ev.details, null, 2)}</pre>
            </details>
          </li>
        ))}
      </ol>
      {m.html && (
        <section>
          <h2>HTML</h2>
          <iframe title="HTML" sandbox="" srcDoc={m.html} />
        </section>
      )}
      {m.text && (
        <section>
          <h2>Text</h2>
          <pre className="text" tabIndex={0}>
            {m.text}
          </pre>
        </section>
      )}
    </>
  )
}
