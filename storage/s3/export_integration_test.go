//go:build integration

package s3

import (
	"context"
	"slices"
)

// LifecycleRuleIDs lists the bucket's lifecycle rule IDs, sorted, for
// tests to check SetLifecycleRules against the store itself.
func (d *Disk) LifecycleRuleIDs(ctx context.Context) ([]string, error) {
	cfg, err := d.client.GetBucketLifecycle(ctx, d.bucket)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(cfg.Rules))
	for _, r := range cfg.Rules {
		ids = append(ids, r.ID)
	}
	slices.Sort(ids)
	return ids, nil
}
