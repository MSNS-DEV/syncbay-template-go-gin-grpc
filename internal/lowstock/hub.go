// Package lowstock keeps the set of low-stock products in memory, fed by PostgreSQL LISTEN/NOTIFY,
// and fans changes out to gRPC streams and Server-Sent-Event clients.
package lowstock

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/inventory"
	"github.com/MSNS-DEV/syncbay-template-go-gin-grpc/internal/store"
)

// EventType says what happened to an item.
type EventType string

// Event types (mirroring inventory.v1.LowStockResponse.Type).
const (
	Snapshot  EventType = "snapshot"
	Synced    EventType = "synced"
	Low       EventType = "low"
	Recovered EventType = "recovered"
)

// Event is one change. Item is zero for Synced.
type Event struct {
	Type EventType              `json:"type"`
	Item inventory.LowStockItem `json:"item"`
}

// ErrClosed is returned by Subscribe after Close.
var ErrClosed = errors.New("low-stock hub is shutting down")

// ErrTooManySubscribers is returned by Subscribe when MaxSubscribers streams are open.
var ErrTooManySubscribers = errors.New("too many open low-stock streams; try again later")

// SubscriberBuffer is how many events a slow subscriber may lag behind before it is dropped.
const SubscriberBuffer = 256

// DefaultMaxSubscribers caps open streams (SSE + gRPC). The stream is unauthenticated and each
// subscriber holds a goroutine and a SubscriberBuffer channel, so without a cap a client opening
// connections in a loop could exhaust the container's memory.
const DefaultMaxSubscribers = 1000

// Sub is one subscriber. C is closed when the subscriber lags too far, unsubscribes or the hub stops.
type Sub struct {
	C   <-chan Event
	c   chan Event
	hub *Hub
	// Lagged is set when the hub dropped the subscriber because its buffer was full.
	lagged bool
}

// Lagged reports whether the subscription ended because the consumer was too slow.
func (s *Sub) Lagged() bool {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.lagged
}

// Close unsubscribes.
func (s *Sub) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.hub.removeLocked(s)
}

// Hub owns the LISTEN connection.
type Hub struct {
	store *store.Store
	log   *slog.Logger
	// MaxSubscribers caps concurrent subscribers (DefaultMaxSubscribers; set before Run).
	MaxSubscribers int

	mu     sync.Mutex
	subs   map[*Sub]struct{}
	low    map[int64]inventory.LowStockItem
	ready  chan struct{}
	isUp   bool
	closed bool
	done   chan struct{}
}

// New builds a hub; call Run to start it.
func New(st *store.Store, log *slog.Logger) *Hub {
	return &Hub{store: st, log: log, MaxSubscribers: DefaultMaxSubscribers, subs: map[*Sub]struct{}{}, low: map[int64]inventory.LowStockItem{},
		ready: make(chan struct{}), done: make(chan struct{})}
}

// Subscribers returns the current number of subscribers (for metrics).
func (h *Hub) Subscribers() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Subscribe waits until the hub has loaded its first snapshot, then atomically registers a
// subscriber and returns the current low-stock items, so no update between the two is lost.
func (h *Hub) Subscribe(ctx context.Context) (*Sub, []inventory.LowStockItem, error) {
	select {
	case <-h.ready:
	case <-h.done:
		return nil, nil, ErrClosed
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, ErrClosed
	}
	if h.MaxSubscribers > 0 && len(h.subs) >= h.MaxSubscribers {
		return nil, nil, ErrTooManySubscribers
	}
	c := make(chan Event, SubscriberBuffer)
	s := &Sub{C: c, c: c, hub: h}
	h.subs[s] = struct{}{}
	return s, h.snapshotLocked(), nil
}

// Done is closed when the hub stops.
func (h *Hub) Done() <-chan struct{} { return h.done }

func (h *Hub) snapshotLocked() []inventory.LowStockItem {
	items := make([]inventory.LowStockItem, 0, len(h.low))
	for _, it := range h.low {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].SKU < items[j].SKU })
	return items
}

func (h *Hub) removeLocked(s *Sub) {
	if _, ok := h.subs[s]; ok {
		delete(h.subs, s)
		close(s.c)
	}
}

func (h *Hub) broadcastLocked(ev Event) {
	for s := range h.subs {
		select {
		case s.c <- ev:
		default:
			s.lagged = true
			h.removeLocked(s)
			h.log.Warn("low-stock subscriber dropped: too slow")
		}
	}
}

// Run listens until ctx is cancelled, reconnecting with backoff. It closes every subscription
// when it returns.
func (h *Hub) Run(ctx context.Context) {
	defer h.shutdown()
	backoff := 500 * time.Millisecond
	for ctx.Err() == nil {
		err := h.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		h.log.Warn("low-stock listener disconnected, reconnecting", "error", errString(err), "in_ms", backoff.Milliseconds())
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 15*time.Second)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (h *Hub) shutdown() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for s := range h.subs {
		h.removeLocked(s)
	}
	close(h.done)
}

func (h *Hub) listen(ctx context.Context) error {
	conn, err := acquireDedicated(ctx, h.store.Pool)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()
	if _, err := conn.Exec(ctx, "LISTEN "+store.NotifyChannel); err != nil {
		return err
	}
	// LISTEN first, then load: a change committed in between is both in the snapshot and notified,
	// which is harmless because updates are idempotent.
	if err := h.resync(ctx); err != nil {
		return err
	}
	h.log.Info("low-stock listener ready", "low_items", len(h.low))
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		id, err := strconv.ParseInt(n.Payload, 10, 64)
		if err != nil {
			continue
		}
		if err := h.refresh(ctx, id); err != nil {
			return err
		}
	}
}

// acquireDedicated takes a connection out of the pool for LISTEN (it is never returned to the pool).
func acquireDedicated(ctx context.Context, pool *pgxpool.Pool) (*pgx.Conn, error) {
	c, err := pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return c.Hijack(), nil
}

// resync reloads the full low-stock set and broadcasts the difference (after a reconnect).
func (h *Hub) resync(ctx context.Context) error {
	items, err := h.store.LowStock(ctx)
	if err != nil {
		return err
	}
	fresh := make(map[int64]inventory.LowStockItem, len(items))
	for _, it := range items {
		fresh[it.ProductID] = it
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isUp {
		for id, old := range h.low {
			if _, still := fresh[id]; !still {
				h.broadcastLocked(Event{Type: Recovered, Item: old})
			}
		}
		for id, it := range fresh {
			if old, was := h.low[id]; !was || old != it {
				h.broadcastLocked(Event{Type: Low, Item: it})
			}
		}
	}
	h.low = fresh
	if !h.isUp {
		h.isUp = true
		close(h.ready)
	}
	return nil
}

// refresh re-evaluates one product after a notification.
func (h *Hub) refresh(ctx context.Context, productID int64) error {
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	it, exists, err := h.store.LowStockStatus(qctx, productID)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	old, was := h.low[productID]
	switch {
	case exists && inventory.IsLow(it.OnHand, it.Threshold):
		if was && old == it {
			return nil
		}
		h.low[productID] = it
		h.broadcastLocked(Event{Type: Low, Item: it})
	case was:
		delete(h.low, productID)
		if exists {
			old = it
		}
		h.broadcastLocked(Event{Type: Recovered, Item: old})
	}
	return nil
}
