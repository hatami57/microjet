package jetstream

// The integration tests here need a real NATS server with JetStream enabled, so
// they are gated behind the MICROJET_TEST_NATS_URL environment variable and skip
// when it is unset — the same convention as the outbox Postgres test. This keeps
// the shipped module's dependency graph to the nats.go client alone; nothing
// links an embedded server. The pure-logic tests below always run.
//
// Run locally against a throwaway JetStream server, e.g.:
//
//	nats-server -js
//	MICROJET_TEST_NATS_URL='nats://localhost:4222' go test -race ./messaging/jetstream/
//
// Each test purges the EVENTS stream first, so point it at a server you do not
// mind clobbering.

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hatami57/microjet/core/configx"
	"github.com/hatami57/microjet/messaging"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// requireNATS returns the broker URL from MICROJET_TEST_NATS_URL, skipping the
// test when it is unset.
func requireNATS(t *testing.T) string {
	t.Helper()
	url := os.Getenv("MICROJET_TEST_NATS_URL")
	if url == "" {
		t.Skip("set MICROJET_TEST_NATS_URL to a JetStream-enabled NATS server to run this test")
	}
	return url
}

// newTestClient purges the EVENTS stream for isolation, then connects a Client
// that (re)creates it over events.>.
func newTestClient(t *testing.T, url string, js JetStreamConfig) *Client {
	t.Helper()
	purgeStream(t, url, "EVENTS")
	if js.MaxAckPending == 0 {
		js.MaxAckPending = 100
	}
	js.Streams = append(js.Streams, StreamSpec{Name: "EVENTS", Subjects: []string{"events.>"}})
	c := New()
	c.Config = Config{URL: url, JetStream: js}
	if err := c.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		purgeStream(t, url, "EVENTS")
	})
	return c
}

// purgeStream deletes the named stream if present, giving each test a clean slate
// on a persistent server.
func purgeStream(t *testing.T, url, name string) {
	t.Helper()
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("admin connect: %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatalf("admin jetstream: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := js.DeleteStream(ctx, name); err != nil && err != jetstream.ErrStreamNotFound {
		t.Fatalf("delete stream %q: %v", name, err)
	}
}

func TestPublishThenSubscribeRoundTrip(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5})

	got := make(chan *messaging.Message, 1)
	if _, err := c.Subscribe(context.Background(), "events.hello", func(_ context.Context, m *messaging.Message) error {
		got <- m
		return nil
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	if err := c.Publish(context.Background(), messaging.Message{Subject: "events.hello", Data: []byte("hi")}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	select {
	case m := <-got:
		if string(m.Data) != "hi" {
			t.Fatalf("data = %q, want hi", m.Data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("message not delivered")
	}
}

// TestDeliverAllDeliversEarlierMessages: with deliverPolicy "all", a new queue
// consumer gets the messages already in the stream.
func TestDeliverAllDeliversEarlierMessages(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5, DeliverPolicy: "all"})

	if err := c.Publish(context.Background(), messaging.Message{Subject: "events.retained", Data: []byte("kept")}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	got := make(chan []byte, 1)
	if _, err := c.QueueSubscribe(context.Background(), "events.retained", "workers", func(_ context.Context, m *messaging.Message) error {
		got <- m.Data
		return nil
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	select {
	case data := <-got:
		if string(data) != "kept" {
			t.Fatalf("data = %q, want kept", data)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("message published before subscribe was not retained/delivered")
	}
}

func TestRedeliveryThenSuccess(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: 500 * time.Millisecond, MaxDeliver: 5})

	var attempts atomic.Int32
	done := make(chan struct{})
	if _, err := c.QueueSubscribe(context.Background(), "events.retry", "workers", func(_ context.Context, _ *messaging.Message) error {
		if attempts.Add(1) < 3 {
			return context.DeadlineExceeded // fail the first two attempts
		}
		close(done)
		return nil
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	if err := c.Publish(context.Background(), messaging.Message{Subject: "events.retry", Data: []byte("x")}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	select {
	case <-done:
		if n := attempts.Load(); n != 3 {
			t.Fatalf("attempts = %d, want 3 (two redeliveries then success)", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("handler never succeeded after redelivery; attempts=%d", attempts.Load())
	}
}

// TestNakBackoffDelaysRedelivery: a failed message comes back after the
// configured delay, not immediately and not after AckWait.
func TestNakBackoffDelaysRedelivery(t *testing.T) {
	const delay = 400 * time.Millisecond
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: 5 * time.Second, MaxDeliver: 5, NakBackoff: []time.Duration{delay}})

	attempts := make(chan time.Time, 5)
	var n atomic.Int32
	if _, err := c.QueueSubscribe(context.Background(), "events.backoff", "workers", func(_ context.Context, _ *messaging.Message) error {
		attempts <- time.Now()
		if n.Add(1) == 1 {
			return context.DeadlineExceeded // fail the first attempt only
		}
		return nil
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	publish(t, c, "events.backoff", "x")

	var first, second time.Time
	for i, at := range []*time.Time{&first, &second} {
		select {
		case *at = <-attempts:
		case <-time.After(5 * time.Second):
			t.Fatalf("attempt %d never arrived", i+1)
		}
	}
	if gap := second.Sub(first); gap < delay-50*time.Millisecond || gap > 3*time.Second {
		t.Fatalf("redelivered after %v, want about %v", gap, delay)
	}
}

func TestNakDelaySchedule(t *testing.T) {
	c := &Client{Config: Config{JetStream: JetStreamConfig{NakBackoff: []time.Duration{time.Second, 5 * time.Second}}}}
	for delivered, want := range map[int]time.Duration{
		0: time.Second, // no metadata
		1: time.Second, // before the second attempt
		2: 5 * time.Second,
		3: 5 * time.Second, // the last value repeats
		9: 5 * time.Second,
	} {
		if got := c.nakDelay(delivered); got != want {
			t.Errorf("nakDelay(%d) = %v, want %v", delivered, got, want)
		}
	}
	if got := (&Client{}).nakDelay(1); got != 0 {
		t.Errorf("nakDelay without a backoff = %v, want 0", got)
	}
}

// TestNakBackoffFromConfig: a TOML list and a comma-separated env-style string
// both decode into durations.
func TestNakBackoffFromConfig(t *testing.T) {
	want := []time.Duration{time.Second, 5 * time.Second, 30 * time.Second}
	for name, value := range map[string]any{
		"list":   []any{"1s", "5s", "30s"},
		"string": "1s,5s,30s",
	} {
		t.Run(name, func(t *testing.T) {
			c := New()
			reader := configx.NewMapReader(map[string]any{
				"messaging": map[string]any{"jetstream": map[string]any{"nakBackoff": value}},
			})
			if err := c.ReadConfig(reader); err != nil {
				t.Fatalf("ReadConfig: %v", err)
			}
			got := c.Config.JetStream.NakBackoff
			if len(got) != len(want) {
				t.Fatalf("nakBackoff = %v, want %v", got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("nakBackoff = %v, want %v", got, want)
				}
			}
		})
	}
}

func TestConnectRejectsNegativeNakBackoff(t *testing.T) {
	c := &Client{Config: Config{JetStream: JetStreamConfig{NakBackoff: []time.Duration{time.Second, -time.Second}}}}
	if err := c.Connect(); err == nil {
		t.Fatal("Connect with a negative nakBackoff succeeded, want an error")
	}
}

func TestDeadLetterAfterMaxDeliver(t *testing.T) {
	url := requireNATS(t)
	c := newTestClient(t, url, JetStreamConfig{AckWait: 500 * time.Millisecond, MaxDeliver: 2, DeadLetterSubject: "dlq.events"})

	// A raw core-NATS subscriber captures the dead-lettered copy.
	raw, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("raw connect: %v", err)
	}
	t.Cleanup(raw.Close)
	dlq := make(chan *nats.Msg, 1)
	if _, err := raw.ChanSubscribe("dlq.events", dlq); err != nil {
		t.Fatalf("dlq subscribe: %v", err)
	}

	if _, err := c.QueueSubscribe(context.Background(), "events.poison", "workers", func(_ context.Context, _ *messaging.Message) error {
		return context.DeadlineExceeded // always fail
	}); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := c.Publish(context.Background(), messaging.Message{Subject: "events.poison", Data: []byte("bad")}); err != nil {
		t.Fatalf("publish: %v", err)
	}

	select {
	case m := <-dlq:
		if string(m.Data) != "bad" {
			t.Fatalf("dlq data = %q, want bad", m.Data)
		}
		if orig := m.Header.Get("X-Original-Subject"); orig != "events.poison" {
			t.Fatalf("X-Original-Subject = %q, want events.poison", orig)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("message was not dead-lettered after exhausting MaxDeliver")
	}
}

func TestRequestRespondOverCoreNATS(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5})

	if _, err := c.Respond("q.echo", func(_ context.Context, req *messaging.Request) (*messaging.Response, error) {
		return &messaging.Response{Data: append([]byte("echo:"), req.Data...)}, nil
	}); err != nil {
		t.Fatalf("respond: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := c.Request(ctx, messaging.Request{Subject: "q.echo", Data: []byte("ping")})
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if string(resp.Data) != "echo:ping" {
		t.Fatalf("reply = %q, want echo:ping", resp.Data)
	}
}

func TestDurableNameSanitizes(t *testing.T) {
	c := &Client{Config: Config{JetStream: JetStreamConfig{DurablePrefix: "svc.a"}}}
	got := c.durableName("orders.created.*")
	want := "svc_a_orders_created__"
	if got != want {
		t.Fatalf("durableName = %q, want %q", got, want)
	}

	plain := (&Client{}).durableName("orders.created")
	if plain != "orders_created" {
		t.Fatalf("durableName without prefix = %q, want orders_created", plain)
	}
}

func TestQueueDurableNameIncludesSubject(t *testing.T) {
	c := &Client{}
	completed := c.queueDurableName("store-service", "payment.v1.payment.completed")
	canceled := c.queueDurableName("store-service", "payment.v1.payment.canceled")
	if completed != "store-service_payment_v1_payment_completed" {
		t.Fatalf("queueDurableName = %q, want store-service_payment_v1_payment_completed", completed)
	}
	if completed == canceled {
		t.Fatalf("one queue on two subjects shares durable %q", completed)
	}

	prefixed := (&Client{Config: Config{JetStream: JetStreamConfig{DurablePrefix: "svc"}}}).
		queueDurableName("workers", "orders.created")
	if prefixed != "svc_workers_orders_created" {
		t.Fatalf("queueDurableName with prefix = %q, want svc_workers_orders_created", prefixed)
	}
}

// TestQueueSubscribeSameQueueSeveralSubjects mirrors a service that handles
// several event subjects in one queue group: each handler must receive only its
// own subject, and every subject must be consumed.
func TestQueueSubscribeSameQueueSeveralSubjects(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5})

	subjects := []string{"events.pay.completed", "events.pay.failed", "events.pay.canceled"}
	got := make(map[string]chan string, len(subjects))
	for _, subject := range subjects {
		ch := make(chan string, 10)
		got[subject] = ch
		if _, err := c.QueueSubscribe(context.Background(), subject, "store-service", func(_ context.Context, m *messaging.Message) error {
			ch <- m.Subject
			return nil
		}); err != nil {
			t.Fatalf("queue subscribe %s: %v", subject, err)
		}
	}

	for _, subject := range subjects {
		if err := c.Publish(context.Background(), messaging.Message{Subject: subject, Data: []byte("x")}); err != nil {
			t.Fatalf("publish %s: %v", subject, err)
		}
	}

	for _, subject := range subjects {
		select {
		case delivered := <-got[subject]:
			if delivered != subject {
				t.Fatalf("handler for %s received a message on %s", subject, delivered)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("handler for %s received nothing", subject)
		}
	}
	// Anything else arriving means a message reached the wrong handler or twice.
	time.Sleep(300 * time.Millisecond)
	for _, subject := range subjects {
		select {
		case extra := <-got[subject]:
			t.Fatalf("handler for %s received an extra message on %s", subject, extra)
		default:
		}
	}
}

// connectClient connects a Client with exactly the given JetStream config (no
// EVENTS stream added) and closes it at cleanup.
func connectClient(t *testing.T, url string, js JetStreamConfig) *Client {
	t.Helper()
	c := New()
	c.Config = Config{URL: url, JetStream: js}
	if err := c.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// collect returns a handler that sends each message's data to the returned
// channel.
func collect() (chan string, messaging.Handler) {
	ch := make(chan string, 10)
	return ch, func(_ context.Context, m *messaging.Message) error {
		ch <- string(m.Data)
		return nil
	}
}

// expect waits for want on ch.
func expect(t *testing.T, ch chan string, want string) {
	t.Helper()
	select {
	case got := <-ch:
		if got != want {
			t.Fatalf("received %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("did not receive %q", want)
	}
}

// expectNothing fails if anything arrives on ch within a short wait.
func expectNothing(t *testing.T, ch chan string) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("received %q, want nothing", got)
	case <-time.After(300 * time.Millisecond):
	}
}

func publish(t *testing.T, c *Client, subject, data string) {
	t.Helper()
	if err := c.Publish(context.Background(), messaging.Message{Subject: subject, Data: []byte(data)}); err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
}

// TestDeliverNewSkipsEarlierMessages: by default a new queue consumer starts at
// new messages, as a core queue subscription would.
func TestDeliverNewSkipsEarlierMessages(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5})

	publish(t, c, "events.new", "before")
	got, handler := collect()
	if _, err := c.QueueSubscribe(context.Background(), "events.new", "workers", handler); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	publish(t, c, "events.new", "after")
	expect(t, got, "after")
	expectNothing(t, got)
}

// TestQueueConsumerResumesAfterRestart: messages published while the whole queue
// is down are delivered when it subscribes again.
func TestQueueConsumerResumesAfterRestart(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5})

	got, handler := collect()
	sub, err := c.QueueSubscribe(context.Background(), "events.resume", "workers", handler)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	publish(t, c, "events.resume", "one")
	expect(t, got, "one")
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe: %v", err)
	}

	publish(t, c, "events.resume", "while-down")
	if _, err := c.QueueSubscribe(context.Background(), "events.resume", "workers", handler); err != nil {
		t.Fatalf("resubscribe: %v", err)
	}
	expect(t, got, "while-down")
	expectNothing(t, got)
}

// TestExistingConsumerKeepsDeliverPolicy: a consumer created with "all" keeps it
// when a client configured with "new" attaches, instead of failing on the
// unchangeable start position.
func TestExistingConsumerKeepsDeliverPolicy(t *testing.T) {
	url := requireNATS(t)
	first := newTestClient(t, url, JetStreamConfig{AckWait: time.Second, MaxDeliver: 5, DeliverPolicy: "all"})
	sub, err := first.QueueSubscribe(context.Background(), "events.keep", "workers", func(context.Context, *messaging.Message) error { return nil })
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	_ = sub.Unsubscribe()

	second := connectClient(t, url, JetStreamConfig{AckWait: time.Second, MaxDeliver: 5, DeliverPolicy: "new"})
	if _, err := second.QueueSubscribe(context.Background(), "events.keep", "workers", func(context.Context, *messaging.Message) error { return nil }); err != nil {
		t.Fatalf("attach with a different deliverPolicy: %v", err)
	}
	cons, err := second.js.Consumer(context.Background(), "EVENTS", second.queueDurableName("workers", "events.keep"))
	if err != nil {
		t.Fatalf("consumer lookup: %v", err)
	}
	if p := cons.CachedInfo().Config.DeliverPolicy; p != jetstream.DeliverAllPolicy {
		t.Fatalf("deliver policy = %v, want it kept as all", p)
	}
}

// TestSubscribeIsCoreBroadcast: on a stream subject, every Subscribe gets every
// message published while subscribed, and nothing published before.
func TestSubscribeIsCoreBroadcast(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5, DeliverPolicy: "all"})

	publish(t, c, "events.bcast", "before")
	a, ha := collect()
	b, hb := collect()
	for _, h := range []messaging.Handler{ha, hb} {
		if _, err := c.Subscribe(context.Background(), "events.bcast", h); err != nil {
			t.Fatalf("subscribe: %v", err)
		}
	}
	publish(t, c, "events.bcast", "after")
	expect(t, a, "after")
	expect(t, b, "after")
	expectNothing(t, a)
	expectNothing(t, b)
}

// TestNoStreamFallsBackToCore: a subject no stream covers is published and
// queue-subscribed over core NATS, once each, with no JetStream timeout.
func TestNoStreamFallsBackToCore(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5})

	got, handler := collect()
	if _, err := c.QueueSubscribe(context.Background(), "plain.fallback", "workers", handler); err != nil {
		t.Fatalf("queue subscribe without a stream: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := c.Publish(ctx, messaging.Message{Subject: "plain.fallback", Data: []byte("core")}); err != nil {
		t.Fatalf("publish without a stream: %v", err)
	}
	expect(t, got, "core")
	expectNothing(t, got)
}

// TestPublishUsesStreamCreatedLater: a subject that had no stream is stored in
// a stream created afterwards, once the "no stream" answer is checked again.
func TestPublishUsesStreamCreatedLater(t *testing.T) {
	url := requireNATS(t)
	purgeStream(t, url, "LATER")
	t.Cleanup(func() { purgeStream(t, url, "LATER") })
	c := connectClient(t, url, JetStreamConfig{})

	publish(t, c, "later.x", "core")
	if _, err := c.js.CreateStream(context.Background(), jetstream.StreamConfig{Name: "LATER", Subjects: []string{"later.>"}}); err != nil {
		t.Fatalf("create stream: %v", err)
	}
	// Age the cached answer instead of waiting noStreamRecheck.
	c.streams.Store("later.x", streamLookup{covered: false, at: time.Now().Add(-noStreamRecheck)})
	publish(t, c, "later.x", "stored")

	s, err := c.js.Stream(context.Background(), "LATER")
	if err != nil {
		t.Fatalf("stream lookup: %v", err)
	}
	info, err := s.Info(context.Background())
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("stream holds %d messages, want 1 (the publish after it was created)", info.State.Msgs)
	}
}

// TestRequireStreamRejectsUncoveredSubject: with requireStream, a subject no
// stream covers is an error for Publish and QueueSubscribe.
func TestRequireStreamRejectsUncoveredSubject(t *testing.T) {
	c := newTestClient(t, requireNATS(t), JetStreamConfig{AckWait: time.Second, MaxDeliver: 5, RequireStream: true})

	if _, err := c.QueueSubscribe(context.Background(), "plain.required", "workers", func(context.Context, *messaging.Message) error { return nil }); err == nil {
		t.Fatal("queue subscribe without a stream succeeded, want an error")
	}
	if err := c.Publish(context.Background(), messaging.Message{Subject: "plain.required", Data: []byte("x")}); err == nil {
		t.Fatal("publish without a stream succeeded, want an error")
	}
	// A covered subject still works.
	publish(t, c, "events.required", "ok")
}

// TestCreateOnlyStream: a createOnly declaration creates a missing stream and
// leaves an existing one unchanged; the owner's declaration updates it.
func TestCreateOnlyStream(t *testing.T) {
	url := requireNATS(t)
	purgeStream(t, url, "CREATEONLY")
	t.Cleanup(func() { purgeStream(t, url, "CREATEONLY") })

	subjects := func(c *Client) []string {
		t.Helper()
		s, err := c.js.Stream(context.Background(), "CREATEONLY")
		if err != nil {
			t.Fatalf("stream lookup: %v", err)
		}
		return s.CachedInfo().Config.Subjects
	}
	spec := func(createOnly bool, subj ...string) JetStreamConfig {
		return JetStreamConfig{Streams: []StreamSpec{{Name: "CREATEONLY", Subjects: subj, CreateOnly: createOnly}}}
	}

	consumer := connectClient(t, url, spec(true, "co.a"))
	if got := subjects(consumer); len(got) != 1 || got[0] != "co.a" {
		t.Fatalf("created subjects = %v, want [co.a]", got)
	}

	again := connectClient(t, url, spec(true, "co.a", "co.b"))
	if got := subjects(again); len(got) != 1 {
		t.Fatalf("createOnly changed an existing stream: subjects = %v", got)
	}

	owner := connectClient(t, url, spec(false, "co.a", "co.b"))
	if got := subjects(owner); len(got) != 2 {
		t.Fatalf("owner did not update the stream: subjects = %v", got)
	}
}

func TestDeliverPolicyMapping(t *testing.T) {
	for in, want := range map[string]jetstream.DeliverPolicy{
		"":    jetstream.DeliverNewPolicy,
		"new": jetstream.DeliverNewPolicy,
		"all": jetstream.DeliverAllPolicy,
	} {
		got, err := deliverPolicy(in)
		if err != nil || got != want {
			t.Errorf("deliverPolicy(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := deliverPolicy("last"); err == nil {
		t.Error(`deliverPolicy("last") succeeded, want an error`)
	}
	if err := (&Client{Config: Config{JetStream: JetStreamConfig{DeliverPolicy: "bogus"}}}).Connect(); err == nil {
		t.Error("Connect with an invalid deliverPolicy succeeded, want an error")
	}
}

func TestRetentionAndStorageMapping(t *testing.T) {
	if retentionPolicy("workqueue") != jetstream.WorkQueuePolicy {
		t.Errorf("workqueue mapped to %v", retentionPolicy("workqueue"))
	}
	if retentionPolicy("interest") != jetstream.InterestPolicy {
		t.Errorf("interest mapped to %v", retentionPolicy("interest"))
	}
	if retentionPolicy("") != jetstream.LimitsPolicy {
		t.Errorf("empty retention should default to LimitsPolicy, got %v", retentionPolicy(""))
	}
	if storageType("memory") != jetstream.MemoryStorage {
		t.Errorf("memory storage mapping wrong: %v", storageType("memory"))
	}
	if storageType("") != jetstream.FileStorage {
		t.Errorf("empty storage should default to FileStorage, got %v", storageType(""))
	}
}
