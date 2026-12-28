// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"context"
	"errors"
)

// RunOnce enqueues new alerts and makes one pass over every queue.
func (c *Capturer) RunOnce(ctx context.Context) error {
	_, err := c.st.EnqueueMetrics(ctx)
	for _, q := range c.queues() {
		err = errors.Join(err, c.captureDue(ctx, q))
	}
	return err
}
