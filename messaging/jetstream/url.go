package jetstream

import (
	"strings"

	"github.com/hatami57/microjet/core/secretx"
)

// redactURL returns the server URL with its credentials masked, safe to put in
// a log line or an error. It accepts the same comma-separated list of servers
// nats.Connect does. A user:password pair keeps the user and masks the
// password; a lone user part is a token in NATS, so it is masked whole.
func redactURL(raw string) string {
	servers := strings.Split(raw, ",")
	for i, s := range servers {
		servers[i] = redactServer(s)
	}
	return strings.Join(servers, ",")
}

// redactServer masks the userinfo of one server URL. It scans the string
// rather than using url.Parse, which rejects or misreads some forms nats.Connect
// accepts (a missing scheme, for one), and a URL that failed to parse would
// otherwise be the one most likely to be logged verbatim.
func redactServer(s string) string {
	start := 0
	if i := strings.Index(s, "://"); i >= 0 {
		start = i + len("://")
	}
	end := len(s)
	if i := strings.IndexAny(s[start:], "/?#"); i >= 0 {
		end = start + i
	}
	at := strings.LastIndex(s[start:end], "@")
	if at < 0 {
		return s
	}
	at += start
	masked := secretx.Redacted
	if user, _, ok := strings.Cut(s[start:at], ":"); ok {
		masked = user + ":" + secretx.Redacted
	}
	return s[:start] + masked + s[at:]
}
