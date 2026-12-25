import { useState, type ClipboardEvent, type ReactNode } from 'react'
import { call, useApi, type Aws } from './api'
import { Code, Problem, useAction } from './ui'

const regions = [
  'us-east-1', 'us-east-2', 'us-west-1', 'us-west-2', 'ca-central-1', 'sa-east-1',
  'eu-west-1', 'eu-west-2', 'eu-west-3', 'eu-central-1', 'eu-north-1', 'eu-south-1',
  'ap-south-1', 'ap-southeast-1', 'ap-southeast-2', 'ap-southeast-3', 'ap-northeast-1', 'ap-northeast-2', 'ap-northeast-3',
  'me-south-1', 'il-central-1', 'af-south-1',
]

// Only what Shirase calls. Topics and queues are limited to its own.
const policy = JSON.stringify({
  Version: '2012-10-17',
  Statement: [
    {
      Effect: 'Allow',
      Action: [
        'ses:GetAccount', 'ses:SendEmail', 'ses:GetEmailIdentity', 'ses:CreateEmailIdentity', 'ses:CreateDnsSetupUrl',
        'ses:CreateConfigurationSet', 'ses:CreateConfigurationSetEventDestination', 'ses:UpdateConfigurationSetEventDestination',
        'sns:GetSMSSandboxAccountStatus',
      ],
      Resource: '*',
    },
    {
      Effect: 'Allow',
      Action: ['sns:CreateTopic', 'sns:SetTopicAttributes', 'sns:Subscribe'],
      Resource: 'arn:aws:sns:*:*:shirase-*',
    },
    // Everything but topics, which leaves phone numbers.
    { Effect: 'Allow', Action: 'sns:Publish', NotResource: 'arn:aws:sns:*:*:*' },
    {
      Effect: 'Allow',
      Action: ['sqs:CreateQueue', 'sqs:ReceiveMessage', 'sqs:DeleteMessage'],
      Resource: 'arn:aws:sqs:*:*:shirase-*',
    },
  ],
})
const script = `export AWS_PAGER=
aws iam create-user --user-name shirase
aws iam put-user-policy --user-name shirase --policy-name shirase --policy-document '${policy}'
aws iam create-access-key --user-name shirase`

function AwsForm({ onDone }: { onDone: () => void }) {
  const inEurope = Intl.DateTimeFormat().resolvedOptions().timeZone.startsWith('Europe')
  const [region, setRegion] = useState(inEurope ? 'eu-west-1' : 'us-east-1')
  const [id, setId] = useState('')
  const [secret, setSecret] = useState('')
  const { busy, error, submit } = useAction()

  const paste = (e: ClipboardEvent) => {
    const text = e.clipboardData.getData('text')
    const foundId = text.match(/"AccessKeyId":\s*"([^"]+)"/)?.[1]
    const foundSecret = text.match(/"SecretAccessKey":\s*"([^"]+)"/)?.[1]
    if (!foundId || !foundSecret) return
    e.preventDefault()
    setId(foundId)
    setSecret(foundSecret)
  }

  return (
    <form
      onPaste={paste}
      onSubmit={submit(() => call('POST', '/aws', { region, access_key_id: id, secret_access_key: secret }).then(onDone))}
    >
      <p>
        Open <a href="https://console.aws.amazon.com/cloudshell/home?region=us-east-1" target="_blank" rel="noreferrer">AWS CloudShell</a>{' '}
        and paste this. It creates a user that can only do what Shirase needs.
      </p>
      <Code>{script}</Code>
      <p>Then paste everything it prints into either field below. Shirase finds the two keys.</p>
      <div className="fields">
        <label>
          Access key
          <input value={id} onChange={(e) => setId(e.target.value)} autoComplete="off" spellCheck={false} />
        </label>
        <label>
          Secret key
          <input type="password" value={secret} onChange={(e) => setSecret(e.target.value)} autoComplete="off" />
        </label>
        <label>
          Region
          <select value={region} onChange={(e) => setRegion(e.target.value)}>
            {regions.map((r) => (
              <option key={r}>{r}</option>
            ))}
          </select>
        </label>
      </div>
      <small>Running on AWS with an IAM role? Leave both keys empty.</small>
      <Problem>{error}</Problem>
      <button disabled={busy}>{busy ? 'Connecting, up to 20 seconds' : 'Connect to AWS'}</button>
    </form>
  )
}

/** Shows its children once AWS is connected, and the way to connect it before. */
export function WithAws({ children }: { children: (aws: Aws) => ReactNode }) {
  const { data, error, status, reload } = useApi<Aws>('/aws')
  if (status === 409) {
    return (
      <section>
        <h2>Connect Shirase to AWS</h2>
        <p>Once, for email and SMS in every project. After that, a project only brings its own domain.</p>
        <AwsForm onDone={reload} />
      </section>
    )
  }
  return (
    <>
      <Problem>{error}</Problem>
      {data && children(data)}
    </>
  )
}

/** The connection itself, on the page of the server. */
export function AwsConnection() {
  const { data, error, status, reload } = useApi<Aws>('/aws')
  const connected = data ?? (status !== undefined && status !== 409)
  return (
    <section>
      <h2>AWS connection</h2>
      <p>Email and SMS of every project go through this one account.</p>
      {status !== 409 && <Problem>{error}</Problem>}
      {data && (
        <dl className="people">
          <div>
            <dt>Region</dt>
            <dd>{data.region}</dd>
          </div>
          <div>
            <dt>Access key</dt>
            <dd>{data.access_key_id || 'Role of the server'}</dd>
          </div>
          <div>
            <dt>Resources</dt>
            <dd>
              SNS topic, SQS queue and SES configuration set named <code>{data.name}</code>
            </dd>
          </div>
        </dl>
      )}
      {connected ? (
        <details className="change">
          <summary>Change the connection</summary>
          <AwsForm onDone={reload} />
        </details>
      ) : (
        status === 409 && <AwsForm onDone={reload} />
      )}
    </section>
  )
}
