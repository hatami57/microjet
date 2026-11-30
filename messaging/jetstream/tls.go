package jetstream

import (
	"github.com/hatami57/microjet/core/errorx"
	"github.com/nats-io/nats.go"
)

// TLSConfig is the [messaging.tls] sub-table. Setting any file turns TLS on for
// the connection, as does a tls:// URL. A server with a certificate from a
// public CA needs only the tls:// URL; a private CA needs CAFile.
type TLSConfig struct {
	// CAFile is a PEM file of CA certificates used to verify the server,
	// replacing the system roots.
	CAFile string `mapstructure:"caFile"`
	// CertFile and KeyFile are the client certificate and key for mutual TLS.
	// Set both or neither.
	CertFile string `mapstructure:"certFile"`
	KeyFile  string `mapstructure:"keyFile"`
	// HandshakeFirst starts TLS before the NATS INFO exchange. Enable it only
	// when the server is configured with handshake_first.
	HandshakeFirst bool `mapstructure:"handshakeFirst"`
}

// enabled reports whether any TLS setting is present.
func (t TLSConfig) enabled() bool {
	return t.CAFile != "" || t.CertFile != "" || t.KeyFile != "" || t.HandshakeFirst
}

// options converts the config into nats.Connect options. Supplying only one of
// CertFile and KeyFile is an error rather than a silent fallback to no client
// certificate.
func (t TLSConfig) options() ([]nats.Option, error) {
	if (t.CertFile == "") != (t.KeyFile == "") {
		return nil, errorx.NewInternalError("jetstream", "TLS requires both certFile and keyFile")
	}
	var opts []nats.Option
	if t.CAFile != "" {
		opts = append(opts, nats.RootCAs(t.CAFile))
	}
	if t.CertFile != "" {
		opts = append(opts, nats.ClientCert(t.CertFile, t.KeyFile))
	}
	if t.HandshakeFirst {
		opts = append(opts, nats.TLSHandshakeFirst())
	}
	return opts, nil
}
