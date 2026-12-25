import { useCallback, useEffect, useState } from 'react'

// These types mirror the JSON written by internal/store and internal/app.
export type Status = { claimed: boolean; username: string; demo: boolean }
export type User = { name: string; created_at: string }
export type Project = { id: string; name: string; default_from: string }
export type Channel = 'email' | 'sms' | 'slack' | 'discord' | 'whatsapp' | 'push'
export type Account = { sandbox: boolean; sending: boolean; daily_max: number; daily_sent: number; rate: number }
export type Aws = { region: string; access_key_id: string; name: string; account: Account; sms_sandbox?: boolean }
export type Sender = {
  name: string
  status: 'pending' | 'verified' | 'failed'
  records: { type: string; name: string; value: string }[]
}
export type MessageStatus = 'queued' | 'sending' | 'sent' | 'delivered' | 'bounced' | 'complained' | 'failed'
export type Message = {
  seq: number
  id: string
  channel: Channel
  from: string
  to: string[]
  cc: string[]
  bcc: string[]
  reply_to: string[]
  subject: string
  text?: string
  status: MessageStatus
  error?: string
  created_at: string
  next_attempt_at: string
}
export type MessageDetail = Message & {
  html?: string
  url?: string
  idempotency_key?: string
  events: { id: string; type: string; details: Record<string, unknown>; created_at: string }[]
}
export type Level = 'info' | 'warn' | 'error'
export type AlertChannel = { id: string; channel: Channel; to: string; level: Level; last_error: string }
export type ApiKey = { id: string; name: string; hint: string; created_at: string; last_used_at: string | null }
export type Webhook = { id: string; url: string; secret: string; last_error: string; last_success_at: string | null }

export class ApiError extends Error {
  constructor(message: string, readonly status: number) {
    super(message)
  }
}

/** The project on screen. In paths, ~ stands for it. */
export const projectId = () => location.pathname.match(/^\/p\/([^/]+)/)?.[1] ?? ''

export async function call<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
  let res: Response
  try {
    res = await fetch('/api' + path.replace(/^~/, '/projects/' + projectId()), { method, body: body === undefined ? undefined : JSON.stringify(body) })
  } catch {
    throw new ApiError('Shirase does not answer. Check that it is still running.', 0)
  }
  const data = await res.json().catch(() => ({}))
  if (res.status === 401 && path !== '/login') dispatchEvent(new Event('logged-out'))
  if (!res.ok) throw new ApiError(data.message ?? `The server answered ${res.status}.`, res.status)
  return data as T
}

/** Loads a path, again every `every` milliseconds if given. */
export function useApi<T>(path: string, every?: number) {
  const [state, setState] = useState<{ path: string; data?: T; error?: string; status?: number }>({ path })
  const [round, setRound] = useState(0)
  useEffect(() => {
    let live = true
    const load = () =>
      call<T>('GET', path).then(
        (data) => live && setState({ path, data }),
        (e: ApiError) =>
          live && setState((s) => ({ path, data: s.path === path ? s.data : undefined, error: e.message, status: e.status })),
      )
    load()
    const timer = every ? setInterval(() => document.hidden || load(), every) : undefined
    return () => {
      live = false
      clearInterval(timer)
    }
  }, [path, every, round])
  const reload = useCallback(() => setRound((n) => n + 1), [])
  // While another path loads, the old answer is not shown as if it were the new one.
  return { data: state.path === path ? state.data : undefined, error: state.error, status: state.status, reload }
}
