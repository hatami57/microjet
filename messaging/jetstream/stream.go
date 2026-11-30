package jetstream

import (
	"context"
	"errors"

	"github.com/hatami57/microjet/core/errorx"
	"github.com/nats-io/nats.go/jetstream"
)

// ensureStreams ensures every stream declared in config. A stream is created or
// updated (CreateOrUpdateStream), so restarts and rolling deploys converge on
// the declared shape; a CreateOnly stream is created when missing and otherwise
// left as it is.
func (c *Client) ensureStreams(ctx context.Context) error {
	for _, s := range c.Config.JetStream.Streams {
		cfg := jetstream.StreamConfig{
			Name:      s.Name,
			Subjects:  s.Subjects,
			Retention: retentionPolicy(s.Retention),
			Storage:   storageType(s.Storage),
			MaxAge:    s.MaxAge,
		}
		if s.CreateOnly {
			if err := c.createStreamIfMissing(ctx, cfg); err != nil {
				return err
			}
			continue
		}
		if _, err := c.js.CreateOrUpdateStream(ctx, cfg); err != nil {
			return errorx.NewInternalError("jetstream", "ensure stream failed", "stream", s.Name).WithInner(err)
		}
		c.logger.Info("ensured JetStream stream", "stream", s.Name, "subjects", s.Subjects)
	}
	return nil
}

// createStreamIfMissing creates the stream unless one with its name exists, in
// which case the existing stream is left unchanged whatever its configuration.
func (c *Client) createStreamIfMissing(ctx context.Context, cfg jetstream.StreamConfig) error {
	_, err := c.js.Stream(ctx, cfg.Name)
	if err == nil {
		c.logger.Info("JetStream stream exists, left unchanged (createOnly)", "stream", cfg.Name)
		return nil
	}
	if !errors.Is(err, jetstream.ErrStreamNotFound) {
		return errorx.NewInternalError("jetstream", "looking up stream failed", "stream", cfg.Name).WithInner(err)
	}
	if _, err := c.js.CreateStream(ctx, cfg); err != nil {
		// Another service may have created it between the lookup and here.
		if errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
			c.logger.Info("JetStream stream exists, left unchanged (createOnly)", "stream", cfg.Name)
			return nil
		}
		return errorx.NewInternalError("jetstream", "create stream failed", "stream", cfg.Name).WithInner(err)
	}
	c.logger.Info("created JetStream stream (createOnly)", "stream", cfg.Name, "subjects", cfg.Subjects)
	return nil
}

// retentionPolicy maps the config string to a jetstream.RetentionPolicy,
// defaulting to Limits for empty/unknown values.
func retentionPolicy(s string) jetstream.RetentionPolicy {
	switch s {
	case "interest":
		return jetstream.InterestPolicy
	case "workqueue":
		return jetstream.WorkQueuePolicy
	default:
		return jetstream.LimitsPolicy
	}
}

// storageType maps the config string to a jetstream.StorageType, defaulting to
// File for empty/unknown values.
func storageType(s string) jetstream.StorageType {
	if s == "memory" {
		return jetstream.MemoryStorage
	}
	return jetstream.FileStorage
}
