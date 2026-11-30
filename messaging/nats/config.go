package nats

// Config is the messaging broker configuration, read from the [messaging]
// section of the application config (with APP_MESSAGING_* env overrides).
type Config struct {
	URL string `mapstructure:"url"`
	// Source names the service; it is sent to the server as the connection
	// name, shown in monitoring (/connz) and server logs.
	Source  string `mapstructure:"source"`
	Version int    `mapstructure:"version"`
	// TLS is the [messaging.tls] sub-table: CA, client certificate and key.
	TLS TLSConfig `mapstructure:"tls"`
}
