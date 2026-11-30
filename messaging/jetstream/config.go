package jetstream

import "time"

// Config is the JetStream driver configuration, read from the [messaging]
// section (URL) plus the [messaging.jetstream] sub-table. It mirrors how the
// core NATS driver reads [messaging], so switching drivers keeps the same URL.
type Config struct {
	URL string `mapstructure:"url"`
	// Source names the service; it is sent to the server as the connection
	// name, shown in monitoring (/connz) and server logs.
	Source    string          `mapstructure:"source"`
	JetStream JetStreamConfig `mapstructure:"jetstream"`
	// TLS is the [messaging.tls] sub-table, shared with the core NATS driver.
	TLS TLSConfig `mapstructure:"tls"`
}

// JetStreamConfig is the [messaging.jetstream] sub-table: the durable-consumer
// and redelivery policy plus the declarative streams to ensure on connect.
type JetStreamConfig struct {
	// DurablePrefix is prepended to every derived durable consumer name, so two
	// services consuming the same subject get distinct durables. Empty means no
	// prefix.
	DurablePrefix string `mapstructure:"durablePrefix"`
	// AckWait is how long the server waits for an ack before redelivering.
	AckWait time.Duration `mapstructure:"ackWait"`
	// MaxDeliver is the number of delivery attempts before a message is
	// terminated (and sent to DeadLetterSubject when set). 0 means unlimited.
	MaxDeliver int `mapstructure:"maxDeliver"`
	// NakBackoff is how long the server waits before redelivering a message
	// whose handler returned an error: the first value before the second
	// attempt, the next before the third, and so on, with the last value
	// repeated for any later attempt. Empty redelivers immediately. The sum up
	// to MaxDeliver is how long a failing message is retried before it is
	// terminated, so it should stay well under the stream's MaxAge.
	//
	// It applies only to handler errors. A handler that never returns (or a
	// crash) is redelivered after AckWait instead.
	NakBackoff []time.Duration `mapstructure:"nakBackoff"`
	// MaxAckPending caps the number of un-acked messages in flight per consumer.
	MaxAckPending int `mapstructure:"maxAckPending"`
	// DeadLetterSubject, when set, receives a copy of any message that exhausts
	// MaxDeliver. A JetStream stream listening on this subject makes the DLQ
	// durable; otherwise it is a best-effort core-NATS publish.
	DeadLetterSubject string `mapstructure:"deadLetterSubject"`
	// DeliverPolicy is where a queue consumer starts when it is first created:
	// "new" (default) delivers only messages published from then on, as a
	// core-NATS queue subscription would; "all" delivers every message still in
	// the stream. It applies only when the consumer is created. An existing
	// consumer keeps the start it was created with, so changing this never
	// replays or skips messages for a consumer that already exists.
	DeliverPolicy string `mapstructure:"deliverPolicy"`
	// RequireStream makes Publish and QueueSubscribe fail for a subject that no
	// stream covers, instead of falling back to core NATS. Use it in a service
	// whose published and queue-subscribed subjects must all be durable, so a
	// missing or misnamed stream stops it at startup rather than silently losing
	// durability.
	RequireStream bool `mapstructure:"requireStream"`
	// Streams are ensured on connect. Leave empty when streams are provisioned
	// out of band.
	Streams []StreamSpec `mapstructure:"streams"`
}

// StreamSpec is one declarative stream definition under
// [[messaging.jetstream.streams]].
type StreamSpec struct {
	Name     string   `mapstructure:"name"`
	Subjects []string `mapstructure:"subjects"`
	// Retention is "limits" (default), "interest", or "workqueue".
	Retention string `mapstructure:"retention"`
	// Storage is "file" (default) or "memory".
	Storage string        `mapstructure:"storage"`
	MaxAge  time.Duration `mapstructure:"maxAge"`
	// CreateOnly creates the stream when it is missing and otherwise leaves it
	// unchanged. Set it in services that consume a stream another service owns:
	// whichever starts first creates the stream, and only the owner's
	// declaration (CreateOnly false: created or updated) changes it afterwards.
	// A consumer's declaration needs the owner's stream name, storage and
	// retention, but only the subjects it consumes; the owner's update adds the
	// rest.
	CreateOnly bool `mapstructure:"createOnly"`
}
