// Package aws is the only place that talks to AWS: SES for emails, SNS for text
// messages, and an SNS topic feeding an SQS queue to learn what happened to each email. Reading a
// queue means Shirase needs no public URL.
package aws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	snstypes "github.com/aws/aws-sdk-go-v2/service/sns/types"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/smithy-go"

	"github.com/ermos/shirase/internal/store"
)

const messageTag = "shirase_id"

// Config is what must be remembered to reconnect to AWS.
type Config struct {
	Region          string `json:"region"`
	AccessKeyID     string `json:"access_key_id"`     // empty: use the role of the server
	SecretAccessKey string `json:"secret_access_key"` //nolint:gosec // only goes to our database
	Name            string `json:"name"`              // of the configuration set, topic and queue
	QueueURL        string `json:"queue_url"`
}

type Account struct {
	Sandbox   bool    `json:"sandbox"`
	Sending   bool    `json:"sending"`
	DailyMax  float64 `json:"daily_max"`
	DailySent float64 `json:"daily_sent"`
	Rate      float64 `json:"rate"` // emails per second
}

type Client struct {
	Config Config
	ses    *sesv2.Client
	sns    *sns.Client
	sqs    *sqs.Client
}

func New(ctx context.Context, cfg Config) (*Client, error) {
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(cfg.Region)}
	if cfg.AccessKeyID != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, "")))
	}
	c, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return &Client{cfg, sesv2.NewFromConfig(c), sns.NewFromConfig(c), sqs.NewFromConfig(c)}, nil
}

func errorCode(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

// Explain turns an SDK error into something worth showing.
func Explain(err error) string {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return err.Error()
	}
	if api.ErrorMessage() == "" {
		return api.ErrorCode()
	}
	return api.ErrorMessage()
}

// Permanent tells if sending the same email again would fail the same way.
func Permanent(err error) bool {
	switch errorCode(err) {
	case "InvalidParameter", "InvalidParameterValue", "OptedOut", // SNS
		"MessageRejected", "MailFromDomainNotVerifiedException", "BadRequestException", "ValidationException":
		return true
	}
	return false
}

// WaitForKey waits for a freshly created access key, which AWS takes a few
// seconds to accept everywhere.
func (c *Client) WaitForKey(ctx context.Context) (Account, error) {
	for try := 1; ; try++ {
		account, err := c.Account(ctx)
		switch errorCode(err) {
		case "UnrecognizedClientException", "InvalidClientTokenId", "AccessDeniedException":
			if try < 6 {
				select {
				case <-time.After(2 * time.Second):
					continue
				case <-ctx.Done():
				}
			}
		}
		return account, err
	}
}

func (c *Client) Account(ctx context.Context) (Account, error) {
	out, err := c.ses.GetAccount(ctx, &sesv2.GetAccountInput{})
	if err != nil {
		return Account{}, err
	}
	a := Account{Sandbox: !out.ProductionAccessEnabled, Sending: out.SendingEnabled, Rate: 1}
	if q := out.SendQuota; q != nil {
		a.DailyMax, a.DailySent, a.Rate = q.Max24HourSend, q.SentLast24Hours, max(q.MaxSendRate, 1)
	}
	return a, nil
}

// Provision creates everything Shirase needs in the account. It can be run again
// safely.
func (c *Client) Provision(ctx context.Context) error {
	name := aws.String(c.Config.Name)

	topic, err := c.sns.CreateTopic(ctx, &sns.CreateTopicInput{Name: name})
	if err != nil {
		return fmt.Errorf("create the SNS topic: %w", err)
	}
	topicARN := aws.ToString(topic.TopicArn)
	parts := strings.Split(topicARN, ":") // arn:aws:sns:region:account:name
	if len(parts) != 6 {
		return fmt.Errorf("unexpected topic ARN %q", topicARN)
	}
	parts[2] = "sqs"
	queueARN := strings.Join(parts, ":")

	_, err = c.sns.SetTopicAttributes(ctx, &sns.SetTopicAttributesInput{
		TopicArn:      &topicARN,
		AttributeName: aws.String("Policy"),
		AttributeValue: policy("ses.amazonaws.com", "sns:Publish", topicARN,
			map[string]any{"StringEquals": map[string]string{"AWS:SourceAccount": parts[4]}}),
	})
	if err != nil {
		return fmt.Errorf("allow SES to use the SNS topic: %w", err)
	}

	queue, err := c.sqs.CreateQueue(ctx, &sqs.CreateQueueInput{
		QueueName: name,
		Attributes: map[string]string{
			"MessageRetentionPeriod": "1209600", // 14 days, the maximum
			"Policy": *policy("sns.amazonaws.com", "sqs:SendMessage", queueARN,
				map[string]any{"ArnEquals": map[string]string{"aws:SourceArn": topicARN}}),
		},
	})
	if err != nil {
		return fmt.Errorf("create the SQS queue: %w", err)
	}
	c.Config.QueueURL = aws.ToString(queue.QueueUrl)

	_, err = c.sns.Subscribe(ctx, &sns.SubscribeInput{
		TopicArn: &topicARN, Protocol: aws.String("sqs"), Endpoint: &queueARN,
		Attributes: map[string]string{"RawMessageDelivery": "true"},
	})
	if err != nil {
		return fmt.Errorf("subscribe the queue to the topic: %w", err)
	}

	_, err = c.ses.CreateConfigurationSet(ctx, &sesv2.CreateConfigurationSetInput{ConfigurationSetName: name})
	if err != nil && errorCode(err) != "AlreadyExistsException" {
		return fmt.Errorf("create the SES configuration set: %w", err)
	}

	destination := &types.EventDestinationDefinition{
		Enabled: true,
		MatchingEventTypes: []types.EventType{types.EventTypeDelivery, types.EventTypeBounce,
			types.EventTypeComplaint, types.EventTypeReject, types.EventTypeDeliveryDelay},
		SnsDestination: &types.SnsDestination{TopicArn: &topicARN},
	}
	_, err = c.ses.CreateConfigurationSetEventDestination(ctx, &sesv2.CreateConfigurationSetEventDestinationInput{
		ConfigurationSetName: name, EventDestinationName: name, EventDestination: destination,
	})
	if errorCode(err) == "AlreadyExistsException" {
		_, err = c.ses.UpdateConfigurationSetEventDestination(ctx, &sesv2.UpdateConfigurationSetEventDestinationInput{
			ConfigurationSetName: name, EventDestinationName: name, EventDestination: destination,
		})
	}
	if err != nil {
		return fmt.Errorf("send SES events to the topic: %w", err)
	}
	return nil
}

func policy(service, action, resource string, condition map[string]any) *string {
	b, _ := json.Marshal(map[string]any{ // plain strings and maps always encode
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect": "Allow", "Principal": map[string]string{"Service": service},
			"Action": action, "Resource": resource, "Condition": condition,
		}},
	})
	return aws.String(string(b))
}

func (c *Client) CreateSender(ctx context.Context, name string) (store.Sender, error) {
	_, err := c.ses.CreateEmailIdentity(ctx, &sesv2.CreateEmailIdentityInput{EmailIdentity: &name})
	if err != nil && errorCode(err) != "AlreadyExistsException" {
		return store.Sender{}, err
	}
	return c.Sender(ctx, name)
}

func (c *Client) Sender(ctx context.Context, name string) (store.Sender, error) {
	s := store.Sender{Name: name, Status: "pending", Records: []store.Record{}}
	out, err := c.ses.GetEmailIdentity(ctx, &sesv2.GetEmailIdentityInput{EmailIdentity: &name})
	if err != nil {
		return s, err
	}
	switch {
	case out.VerifiedForSendingStatus:
		s.Status = "verified"
	case out.VerificationStatus == types.VerificationStatusFailed:
		s.Status = "failed"
	}
	if d := out.DkimAttributes; d != nil && !strings.Contains(name, "@") {
		zone := aws.ToString(d.SigningHostedZone)
		if zone == "" {
			zone = "dkim.amazonses.com"
		}
		for _, token := range d.Tokens {
			s.Records = append(s.Records, store.Record{
				Type: "CNAME", Name: token + "._domainkey." + name, Value: token + "." + zone,
			})
		}
	}
	return s, nil
}

// DNSSetupURL returns a page of the domain's DNS provider where one approval adds
// the DKIM and DMARC records. It is empty when AWS does not support the provider.
func (c *Client) DNSSetupURL(ctx context.Context, domain string) (string, error) {
	out, err := c.ses.CreateDnsSetupUrl(ctx, &sesv2.CreateDnsSetupUrlInput{
		EmailIdentity: &domain, Dkim: &types.DnsSetupDkim{}, Dmarc: &types.DnsSetupDmarc{},
	})
	if errorCode(err) == "DnsSetupNotSupportedException" {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return aws.ToString(out.SetupUrl), nil
}

func (c *Client) SendEmail(ctx context.Context, e store.Message) (string, error) {
	content := func(s string) *types.Content {
		if s == "" {
			return nil
		}
		return &types.Content{Data: &s, Charset: aws.String("UTF-8")}
	}
	out, err := c.ses.SendEmail(ctx, &sesv2.SendEmailInput{
		FromEmailAddress:     &e.From,
		Destination:          &types.Destination{ToAddresses: e.To, CcAddresses: e.Cc, BccAddresses: e.Bcc},
		ReplyToAddresses:     e.ReplyTo,
		ConfigurationSetName: &c.Config.Name,
		EmailTags:            []types.MessageTag{{Name: aws.String(messageTag), Value: &e.ID}},
		Content: &types.EmailContent{Simple: &types.Message{
			Subject: content(e.Subject),
			Body:    &types.Body{Html: content(e.HTML), Text: content(e.Text)},
		}},
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.MessageId), nil
}

// SendSMS sends a text message. SNS does not report whether it arrived.
func (c *Client) SendSMS(ctx context.Context, m store.Message) (string, error) {
	attributes := map[string]snstypes.MessageAttributeValue{
		"AWS.SNS.SMS.SMSType": {DataType: aws.String("String"), StringValue: aws.String("Transactional")},
	}
	if m.From != "" {
		attributes["AWS.SNS.SMS.SenderID"] = snstypes.MessageAttributeValue{DataType: aws.String("String"), StringValue: &m.From}
	}
	out, err := c.sns.Publish(ctx, &sns.PublishInput{PhoneNumber: &m.To[0], Message: &m.Text, MessageAttributes: attributes})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.MessageId), nil
}

// SMSSandbox tells if text messages only reach numbers verified in SNS.
func (c *Client) SMSSandbox(ctx context.Context) (bool, error) {
	out, err := c.sns.GetSMSSandboxAccountStatus(ctx, &sns.GetSMSSandboxAccountStatusInput{})
	if err != nil {
		return false, err
	}
	return out.IsInSandbox, nil
}

// Receive waits up to 20 seconds for SES events and hands them to handle. An
// event leaves the queue only once handled.
func (c *Client) Receive(ctx context.Context, handle func(ev store.Event, reason string) error) error {
	out, err := c.sqs.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
		QueueUrl: &c.Config.QueueURL, MaxNumberOfMessages: 10, WaitTimeSeconds: 20,
	})
	if err != nil {
		return err
	}
	for _, m := range out.Messages {
		// What is not an SES event about one of our emails is dropped.
		if ev, reason, ok := parseEvent(aws.ToString(m.Body)); ok {
			ev.ID = aws.ToString(m.MessageId)
			if err := handle(ev, reason); err != nil {
				return err
			}
		}
		_, err := c.sqs.DeleteMessage(ctx, &sqs.DeleteMessageInput{QueueUrl: &c.Config.QueueURL, ReceiptHandle: m.ReceiptHandle})
		if err != nil {
			return err
		}
	}
	return nil
}

func parseEvent(body string) (ev store.Event, reason string, ok bool) {
	var raw struct {
		EventType string `json:"eventType"`
		Mail      struct {
			Tags map[string][]string `json:"tags"`
		} `json:"mail"`
		Delivery      json.RawMessage `json:"delivery"`
		Bounce        json.RawMessage `json:"bounce"`
		Complaint     json.RawMessage `json:"complaint"`
		Reject        json.RawMessage `json:"reject"`
		DeliveryDelay json.RawMessage `json:"deliveryDelay"`
	}
	if json.Unmarshal([]byte(body), &raw) != nil || len(raw.Mail.Tags[messageTag]) != 1 {
		return ev, "", false
	}
	ev = store.Event{MessageID: raw.Mail.Tags[messageTag][0]}
	switch raw.EventType {
	case "Delivery":
		ev.Type, ev.Details = "delivered", raw.Delivery
	case "Bounce":
		ev.Type, ev.Details, reason = "bounced", raw.Bounce, bounceReason(raw.Bounce)
	case "Complaint":
		ev.Type, ev.Details, reason = "complained", raw.Complaint, "The recipient reported this email as spam."
	case "Reject":
		ev.Type, ev.Details, reason = "failed", raw.Reject, "Amazon SES rejected this email because it contains a virus."
	case "DeliveryDelay":
		ev.Type, ev.Details = "delayed", raw.DeliveryDelay
	default:
		return ev, "", false
	}
	if ev.Details == nil {
		ev.Details = json.RawMessage("{}")
	}
	var at struct {
		Timestamp time.Time `json:"timestamp"`
	}
	ev.CreatedAt = time.Now()
	if json.Unmarshal(ev.Details, &at) == nil && !at.Timestamp.IsZero() {
		ev.CreatedAt = at.Timestamp
	}
	return ev, reason, true
}

func bounceReason(details json.RawMessage) string {
	var b struct {
		Recipients []struct {
			Email      string `json:"emailAddress"`
			Diagnostic string `json:"diagnosticCode"`
		} `json:"bouncedRecipients"`
	}
	_ = json.Unmarshal(details, &b) // the default message covers a failure
	if len(b.Recipients) == 0 {
		return "The email bounced."
	}
	r := b.Recipients[0]
	if r.Diagnostic == "" {
		return r.Email + " bounced."
	}
	return r.Email + ": " + r.Diagnostic
}
