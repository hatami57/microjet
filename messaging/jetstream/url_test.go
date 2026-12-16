package jetstream

import "testing"

func TestRedactURL(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"no credentials", "nats://localhost:4222", "nats://localhost:4222"},
		{"user and password", "nats://alice:s3cret@host:4222", "nats://alice:[REDACTED]@host:4222"},
		{"token", "nats://s3cret@host:4222", "nats://[REDACTED]@host:4222"},
		{"password with @", "nats://alice:p@ss@host:4222", "nats://alice:[REDACTED]@host:4222"},
		{"no scheme", "alice:s3cret@host:4222", "alice:[REDACTED]@host:4222"},
		{"tls scheme with path", "tls://alice:s3cret@host:4222/x?y=z", "tls://alice:[REDACTED]@host:4222/x?y=z"},
		{"@ outside authority", "nats://host:4222/a@b", "nats://host:4222/a@b"},
		{
			"server list",
			"nats://alice:s3cret@a:4222, nats://tok@b:4222,nats://c:4222",
			"nats://alice:[REDACTED]@a:4222, nats://[REDACTED]@b:4222,nats://c:4222",
		},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := redactURL(tt.in); got != tt.want {
				t.Errorf("redactURL(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
