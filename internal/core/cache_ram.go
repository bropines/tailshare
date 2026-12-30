package core

import "context"

// A shared budget evicts across readers without sharing content, ACLs or
// reader lifetimes. Every ramTier is allocated separately from its reader.
// All mutations use budget.mu when shared, otherwise the owning reader's
// mutex. No method holding budget.mu calls into a reader or accesses disk.
type ramTier struct {
	cacheLRU
	budget     *ResourceBudget
	maxEntries int
}

type sharedExtent struct {
	tier *ramTier
	key  cacheKey
}

func newRAM(limit int64, b *ResourceBudget) *ramTier {
	tier := &ramTier{cacheLRU: newLRU(limit)}
	if b != nil && b.limits.DriveRAMBytes > 0 {
		tier.budget = b
	}
	return tier
}

func (r *ResourceBudget) trimDriveLocked(limit int64) {
	for r.driveUsed > limit {
		x := r.driveOrder.Back().Value.(sharedExtent)
		x.tier.dropLocked(x.key)
	}
}

func (t *ramTier) capacity() int64 {
	if t.budget == nil {
		return t.limit
	}
	return min(t.limit, t.budget.Stats().DriveRAMLimit)
}

func (t *ramTier) lookup(k cacheKey) *cacheEntry {
	b := t.budget
	if b == nil {
		return t.touch(k)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	hit := t.touch(k)
	if hit != nil {
		b.driveOrder.MoveToFront(hit.shared)
	}
	return hit
}

func (t *ramTier) dropLocked(k cacheKey) {
	if b := t.budget; b != nil {
		b.driveOrder.Remove(t.entries[k].Value.(*cacheEntry).shared)
		b.driveUsed -= int64(k.size)
	}
	t.remove(k)
}

func (t *ramTier) retain(k cacheKey, data []byte) {
	n := int64(k.size)
	if n > t.limit || n <= 0 {
		return
	}
	b := t.budget
	if b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
	}
	if hit := t.touch(k); hit != nil {
		if b != nil {
			b.driveOrder.MoveToFront(hit.shared)
		}
		return
	}
	var sharedLimit int64
	if b != nil {
		sharedLimit = b.statsLocked().DriveRAMLimit
		if n > sharedLimit {
			return
		}
	}
	for t.used > t.limit-n || (t.maxEntries > 0 && len(t.entries) >= t.maxEntries) {
		t.dropLocked(t.order.Back().Value.(*cacheEntry).key)
	}
	if b != nil {
		b.trimDriveLocked(sharedLimit - n)
	}
	t.add(k, data)
	if b != nil {
		b.driveUsed += n
		t.entries[k].Value.(*cacheEntry).shared = b.driveOrder.PushFront(sharedExtent{t, k})
	}
}

func (t *ramTier) clear() {
	if b := t.budget; b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		for k := range t.entries {
			t.dropLocked(k)
		}
	}
	t.cacheLRU = newLRU(t.limit)
}

// OpenPinnedDrive uses the same offline index verification as the package
// function and includes retained extents in this budget's Drive RAM quota.
func (r *ResourceBudget) OpenPinnedDrive(ctx context.Context, id string, cfg CacheConfig) (*SmartReader, error) {
	c, err := OpenPinnedDrive(ctx, id, cfg)
	if err != nil {
		return nil, err
	}
	c.resources = r
	c.ram = newRAM(cfg.RAMBytes, r)
	return c, nil
}
