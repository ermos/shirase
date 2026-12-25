import { useState } from 'react'
import { call, type Sender } from './api'
import { Confirm, Copy, Problem, useAction } from './ui'

function AddSender({ onDone }: { onDone: () => void }) {
  const [name, setName] = useState('')
  const { busy, error, submit } = useAction()
  return (
    <form
      onSubmit={submit(async () => {
        await call('POST', '~/senders', { name })
        setName('')
        onDone()
      })}
    >
      <label>
        Email address or domain
        <input required value={name} onChange={(e) => setName(e.target.value)} placeholder="you@example.com" spellCheck={false} autoCapitalize="none" />
        <small>An address is quickest: click the link AWS sends you. A domain needs a few DNS records, and any address on it can then send.</small>
      </label>
      <Problem>{error}</Problem>
      <button disabled={busy}>Add sender</button>
    </form>
  )
}

export function Senders({ senders, reload }: { senders: Sender[]; reload: () => void }) {
  const action = useAction()
  const act = (method: string, path: string) => action.run(() => call(method, path).then(reload))
  const setUpDns = (name: string) => {
    // Opened during the click, or the browser blocks it as a popup.
    const tab = open('', '_blank')
    void action.run(async () => {
      try {
        const { url } = await call<{ url: string }>('POST', `~/senders/${encodeURIComponent(name)}/dns`)
        if (tab) tab.location.href = url
        else location.href = url
      } catch (e) {
        tab?.close()
        throw e
      }
    })
  }
  return (
    <section>
      <h2>Senders</h2>
      <p>The domains and addresses the emails of this project can come from. A domain belongs to one project only.</p>
      <Problem>{action.error}</Problem>
      <ul className="rows">
        {senders.map((s) => (
          <li key={s.name}>
            <div className="row">
              <div>
                <strong>{s.name}</strong>
                <p className={`state ${s.status}`}>
                  {s.status === 'verified'
                    ? 'Ready to send'
                    : s.status === 'failed'
                      ? 'AWS stopped looking. Fix the records, then add the sender again.'
                      : s.name.includes('@')
                        ? 'Waiting for a click on the link AWS sent to this address'
                        : 'Waiting for the DNS records below'}
                </p>
              </div>
              <div className="actions">
                {s.status !== 'verified' && !s.name.includes('@') && (
                  <button type="button" disabled={action.busy} onClick={() => setUpDns(s.name)}>
                    Set up DNS for me
                  </button>
                )}
                {s.status !== 'verified' && (
                  <button type="button" className="quiet" disabled={action.busy} onClick={() => act('POST', `~/senders/${encodeURIComponent(s.name)}/check`)}>
                    Check now
                  </button>
                )}
                <Confirm label="Remove" sure="Remove from Shirase" onConfirm={() => act('DELETE', `~/senders/${encodeURIComponent(s.name)}`)} />
              </div>
            </div>
            {s.status !== 'verified' && s.records.length > 0 && (
              <div className="scroll">
                <table>
                  <thead>
                    <tr>
                      <th>Type</th>
                      <th>Name</th>
                      <th>Value</th>
                    </tr>
                  </thead>
                  <tbody>
                    {s.records.map((r) => (
                      <tr key={r.name}>
                        <td>{r.type}</td>
                        <td>
                          <code>{r.name}</code> <Copy text={r.name} />
                        </td>
                        <td>
                          <code>{r.value}</code> <Copy text={r.value} />
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </li>
        ))}
      </ul>
      <AddSender onDone={reload} />
    </section>
  )
}
