import { useEffect, useState, type AnchorHTMLAttributes, type FormEvent, type ReactNode } from 'react'
import { projectId, type Channel, type MessageStatus } from './api'

/** The address of a page. ~ stands for the project on screen. */
const pageUrl = (to: string) => to.replace(/^~/, '/p/' + projectId())

export function go(to: string) {
  history.pushState(null, '', pageUrl(to))
  dispatchEvent(new PopStateEvent('popstate'))
  scrollTo(0, 0)
}

export function usePath() {
  const [path, setPath] = useState(location.pathname)
  useEffect(() => {
    const update = () => setPath(location.pathname)
    addEventListener('popstate', update)
    return () => removeEventListener('popstate', update)
  }, [])
  return path
}

export function Link({ href, ...props }: AnchorHTMLAttributes<HTMLAnchorElement> & { href: string }) {
  return (
    <a
      href={pageUrl(href)}
      onClick={(e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.button) return
        e.preventDefault()
        go(href)
      }}
      {...props}
    />
  )
}

/** Runs an action one at a time, and keeps its error to show next to the button. */
export function useAction() {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = async (action: () => Promise<unknown>) => {
    setBusy(true)
    setError('')
    try {
      await action()
    } catch (e) {
      setError((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  const submit = (action: () => Promise<unknown>) => (e: FormEvent) => {
    e.preventDefault()
    void run(action)
  }
  return { busy, error, run, submit }
}

export function Problem({ children }: { children?: ReactNode }) {
  return children ? (
    <p className="problem" role="alert">
      {children}
    </p>
  ) : null
}

export function Copy({ text, label = 'Copy' }: { text: string; label?: string }) {
  const [state, setState] = useState(label)
  return (
    <button
      type="button"
      className="quiet"
      onClick={async () => {
        // The clipboard only exists over https or on localhost.
        const done = await navigator.clipboard?.writeText(text).then(() => true, () => false)
        setState(done ? 'Copied' : 'Select and copy it by hand')
        setTimeout(() => setState(label), 2000)
      }}
    >
      {state}
    </button>
  )
}

export function Code({ children }: { children: string }) {
  return (
    <div className="code">
      <pre tabIndex={0}>{children}</pre>
      <Copy text={children} />
    </div>
  )
}

/** Asks for a second click before doing something that cannot be undone. */
export function Confirm({ label, sure, onConfirm }: { label: string; sure: string; onConfirm: () => void }) {
  const [asked, setAsked] = useState(false)
  return (
    <button
      type="button"
      className={asked ? 'danger' : 'quiet'}
      onBlur={() => setAsked(false)}
      onClick={() => (asked ? onConfirm() : setAsked(true))}
    >
      {asked ? sure : label}
    </button>
  )
}

const labels: Record<string, string> = {
  queued: 'Queued',
  sending: 'Sending',
  sent: 'Sent',
  delivered: 'Delivered',
  delayed: 'Delayed',
  bounced: 'Bounced',
  complained: 'Marked as spam',
  failed: 'Failed',
}
export const channels: Record<Channel, string> = { email: 'Email', sms: 'SMS', slack: 'Slack', discord: 'Discord', whatsapp: 'WhatsApp', push: 'Browser push' }
export const statuses: MessageStatus[] = ['delivered', 'sent', 'queued', 'bounced', 'complained', 'failed']
export const statusLabel = (s: string) => labels[s] ?? s

export function Block({ status }: { status: string }) {
  return <span className={`block ${status}`} aria-hidden="true" />
}

export function StatusTag({ status }: { status: string }) {
  return (
    <span className="status">
      <Block status={status} />
      {statusLabel(status)}
    </span>
  )
}

export function When({ at }: { at: string | null }) {
  if (!at) return <>Never</>
  const date = new Date(at)
  const today = date.toDateString() === new Date().toDateString()
  return (
    <time dateTime={at} title={date.toLocaleString()}>
      {today ? date.toLocaleTimeString() : date.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}
    </time>
  )
}
