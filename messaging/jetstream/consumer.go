package jetstream

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/hatami57/microjet/core/errorx"
	"github.com/hatami57/microjet/messaging"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// Subscribe registers a core-NATS subscription on subject, as the core NATS
// driver does: every subscriber gets every message published while it is
// subscribed, whether or not a stream covers the subject, and a handler error is
// only logged. It is never durable; use QueueSubscribe for durable processing.
func (c *Client) Subscribe(ctx context.Context, subject string, handler messaging.Handler) (messaging.Subscription, error) {
	sub, err := c.conn.Subscribe(subject, c.messageCallback(ctx, handler))
	if err != nil {
		return nil, err
	}
	return &natsSubscription{sub: sub}, nil
}

// QueueSubscribe gives one member of queue each message on subject, as a
// core-NATS queue group does.
//
// When a stream covers the subject, the members share a durable consumer named
// after queue and subject, so messages published while the whole queue is down
// are delivered when a member returns. A nil handler return acks the message; an
// error naks it for redelivery, and after MaxDeliver attempts the message is
// terminated (and copied to DeadLetterSubject if set). When no stream covers the
// subject it is a core-NATS queue subscription (logged once), unless
// RequireStream is set, in which case it fails.
//
// The subject is part of the consumer name because a core-NATS queue group is
// scoped to its subject, so one service may use the same queue for several
// subjects. A durable consumer has a single filter: naming it after the queue
// alone would make each subscription update that one consumer's filter to its
// own subject, leaving only the last subject consumed and its messages spread
// across every handler in the queue.
func (c *Client) QueueSubscribe(ctx context.Context, subject, queue string, handler messaging.Handler) (messaging.Subscription, error) {
	stream, err := c.js.StreamNameBySubject(ctx, subject)
	if err != nil {
		if !noStream(err) {
			return nil, errorx.NewInternalError("jetstream", "looking up the stream for subject failed", "subject", subject).WithInner(err)
		}
		if c.Config.JetStream.RequireStream {
			return nil, errorx.NewInternalError("jetstream",
				"no stream covers subject and requireStream is set; declare it under [messaging.jetstream.streams]",
				"subject", subject).WithInner(err)
		}
		c.logNoStream("queue subscribe", subject)
		sub, err := c.conn.QueueSubscribe(subject, queue, c.messageCallback(ctx, handler))
		if err != nil {
			return nil, err
		}
		return &natsSubscription{sub: sub}, nil
	}
	return c.consume(ctx, stream, subject, c.queueDurableName(queue, subject), handler)
}

// noStream reports whether err from a stream lookup means no stream covers the
// subject, including when JetStream is not enabled at all.
func noStream(err error) bool {
	return errors.Is(err, jetstream.ErrStreamNotFound) ||
		errors.Is(err, jetstream.ErrJetStreamNotEnabled) ||
		errors.Is(err, jetstream.ErrJetStreamNotEnabledForAccount)
}

func (c *Client) consume(ctx context.Context, stream, subject, durable string, handler messaging.Handler) (messaging.Subscription, error) {
	cfg := jetstream.ConsumerConfig{
		Durable:       durable,
		FilterSubject: subject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       c.Config.JetStream.AckWait,
		MaxDeliver:    c.Config.JetStream.MaxDeliver,
		MaxAckPending: c.Config.JetStream.MaxAckPending,
		DeliverPolicy: c.deliver,
	}
	// The start position applies only on creation, and JetStream refuses to
	// change it on an existing consumer, so an existing consumer keeps its own.
	existing, err := c.js.Consumer(ctx, stream, durable)
	switch {
	case err == nil:
		ec := existing.CachedInfo().Config
		cfg.DeliverPolicy, cfg.OptStartSeq, cfg.OptStartTime = ec.DeliverPolicy, ec.OptStartSeq, ec.OptStartTime
	case !errors.Is(err, jetstream.ErrConsumerNotFound):
		return nil, errorx.NewInternalError("jetstream", "looking up consumer failed", "durable", durable, "stream", stream).WithInner(err)
	}

	cons, err := c.js.CreateOrUpdateConsumer(ctx, stream, cfg)
	if err != nil {
		return nil, errorx.NewInternalError("jetstream", "create consumer failed", "durable", durable, "stream", stream).WithInner(err)
	}

	cc, err := cons.Consume(func(m jetstream.Msg) { c.handleMessage(ctx, m, handler) })
	if err != nil {
		return nil, errorx.NewInternalError("jetstream", "consume failed", "durable", durable).WithInner(err)
	}

	sub := &jsSubscription{subject: subject, cc: cc}
	c.mu.Lock()
	c.subs = append(c.subs, sub)
	c.mu.Unlock()
	c.logger.Info("subscribed", "subject", subject, "durable", durable, "stream", stream)
	return sub, nil
}

// messageCallback adapts handler to a core-NATS subscription, as the core NATS
// driver does: the handler context carries the trace context and correlation id
// from the headers, and a handler error is logged, since core NATS has no
// redelivery.
func (c *Client) messageCallback(ctx context.Context, handler messaging.Handler) nats.MsgHandler {
	return func(m *nats.Msg) {
		msg := &messaging.Message{
			Subject: m.Subject,
			Data:    m.Data,
			Headers: fromNATSHeader(m.Header),
		}
		hctx := messaging.ExtractContext(ctx, msg.Headers)
		hctx, span := otel.Tracer(tracerName).Start(hctx, m.Subject+" receive",
			trace.WithSpanKind(trace.SpanKindConsumer), spanAttrs(m.Subject))
		defer span.End()
		if err := handler(hctx, msg); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			c.logger.Error("message handler failed", "subject", m.Subject, "error", err)
		}
	}
}

// deliverPolicy maps the deliverPolicy config value to a jetstream.DeliverPolicy.
// Empty means "new".
func deliverPolicy(s string) (jetstream.DeliverPolicy, error) {
	switch s {
	case "", "new":
		return jetstream.DeliverNewPolicy, nil
	case "all":
		return jetstream.DeliverAllPolicy, nil
	default:
		return 0, errorx.NewInternalError("jetstream", `messaging.jetstream.deliverPolicy must be "new" or "all"`, "deliverPolicy", s)
	}
}

// handleMessage runs the handler and acknowledges the message according to the
// outcome: Ack on success, Nak (redeliver) on error, or Term (+ dead-letter) once
// MaxDeliver attempts are exhausted.
func (c *Client) handleMessage(ctx context.Context, m jetstream.Msg, handler messaging.Handler) {
	msg := &messaging.Message{
		Subject: m.Subject(),
		Data:    m.Data(),
		Headers: fromNATSHeader(m.Headers()),
	}
	hctx := messaging.ExtractContext(ctx, msg.Headers)
	hctx, span := otel.Tracer(tracerName).Start(hctx, m.Subject()+" receive",
		trace.WithSpanKind(trace.SpanKindConsumer), spanAttrs(m.Subject()))
	defer span.End()

	if err := handler(hctx, msg); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		c.nakOrTerminate(hctx, m, msg, err)
		return
	}
	if err := m.Ack(); err != nil {
		c.logger.Error("jetstream: ack failed", "subject", m.Subject(), "error", err)
	}
}

// nakOrTerminate naks a failed message for redelivery, or terminates it once
// MaxDeliver is reached, copying it to the dead-letter subject when configured.
func (c *Client) nakOrTerminate(ctx context.Context, m jetstream.Msg, msg *messaging.Message, cause error) {
	max := c.Config.JetStream.MaxDeliver
	if max > 0 && deliveryCount(m) >= max {
		c.logger.Error("jetstream: message exhausted retries, terminating",
			"subject", m.Subject(), "attempts", max, "error", cause)
		c.deadLetter(ctx, msg)
		if err := m.Term(); err != nil {
			c.logger.Error("jetstream: term failed", "subject", m.Subject(), "error", err)
		}
		return
	}
	delay := c.nakDelay(deliveryCount(m))
	c.logger.Warn("jetstream: handler failed, will redeliver", "subject", m.Subject(), "delay", delay, "error", cause)
	var err error
	if delay > 0 {
		err = m.NakWithDelay(delay)
	} else {
		err = m.Nak()
	}
	if err != nil {
		c.logger.Error("jetstream: nak failed", "subject", m.Subject(), "error", err)
	}
}

// nakDelay returns how long to wait before redelivering a message whose
// delivered-th attempt failed: NakBackoff[delivered-1], the last value for any
// later attempt, or 0 when NakBackoff is empty.
func (c *Client) nakDelay(delivered int) time.Duration {
	b := c.Config.JetStream.NakBackoff
	if len(b) == 0 {
		return 0
	}
	i := delivered - 1
	if i < 0 {
		i = 0
	}
	if i >= len(b) {
		i = len(b) - 1
	}
	return b[i]
}

// deadLetter publishes msg to the configured dead-letter subject (a no-op when
// none is set), tagging it with the original subject. It is a core-NATS publish,
// so a JetStream stream listening on the dead-letter subject captures it durably.
func (c *Client) deadLetter(_ context.Context, msg *messaging.Message) {
	dlq := c.Config.JetStream.DeadLetterSubject
	if dlq == "" {
		return
	}
	header := toNATSHeader(msg.Headers)
	if header == nil {
		header = nats.Header{}
	}
	header.Set("X-Original-Subject", msg.Subject)
	if err := c.conn.PublishMsg(&nats.Msg{Subject: dlq, Data: msg.Data, Header: header}); err != nil {
		c.logger.Error("jetstream: dead-letter publish failed", "subject", dlq, "error", err)
	}
}

// deliveryCount returns how many times m has been delivered, or 0 when the
// metadata is unavailable.
func deliveryCount(m jetstream.Msg) int {
	meta, err := m.Metadata()
	if err != nil {
		return 0
	}
	return int(meta.NumDelivered)
}

// durableName builds a JetStream-safe durable consumer name from base, applying
// DurablePrefix. JetStream forbids '.', '*', '>', whitespace, and path
// separators in durable names, so they are replaced with '_'.
func (c *Client) durableName(base string) string {
	name := sanitizeDurable(base)
	if p := c.Config.JetStream.DurablePrefix; p != "" {
		name = sanitizeDurable(p) + "_" + name
	}
	return name
}

// queueDurableName names the durable consumer shared by the members of queue on
// subject: queue and subject joined by '_', with DurablePrefix applied.
func (c *Client) queueDurableName(queue, subject string) string {
	return c.durableName(queue + "_" + subject)
}

var durableReplacer = strings.NewReplacer(".", "_", "*", "_", ">", "_", "/", "_", "\\", "_", " ", "_", "\t", "_")

func sanitizeDurable(s string) string { return durableReplacer.Replace(s) }

// jsSubscription wraps a JetStream ConsumeContext to satisfy
// messaging.Subscription; Unsubscribe stops delivery and is idempotent.
type jsSubscription struct {
	subject string
	cc      jetstream.ConsumeContext
	once    sync.Once
}

func (s *jsSubscription) Unsubscribe() error {
	s.once.Do(s.cc.Stop)
	return nil
}

func (s *jsSubscription) Subject() string { return s.subject }
