package jetstream

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// applied runs the client's connect options against a fresh nats.Options.
func applied(t *testing.T, c *Client) nats.Options {
	t.Helper()
	opts, err := c.connectOptions()
	if err != nil {
		t.Fatal(err)
	}
	var o nats.Options
	for _, opt := range opts {
		if err := opt(&o); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

func TestSourceSetsConnectionName(t *testing.T) {
	c := New()
	c.Config.Source = "orders-service"
	if got := applied(t, c).Name; got != "orders-service" {
		t.Fatalf("connection name: got %q, want %q", got, "orders-service")
	}
}

func TestEmptySourceLeavesNameUnset(t *testing.T) {
	if got := applied(t, New()).Name; got != "" {
		t.Fatalf("connection name: got %q, want empty", got)
	}
}

func TestNameOptionOverridesSource(t *testing.T) {
	c := New(nats.Name("from-code"))
	c.Config.Source = "from-config"
	if got := applied(t, c).Name; got != "from-code" {
		t.Fatalf("connection name: got %q, want %q", got, "from-code")
	}
}
