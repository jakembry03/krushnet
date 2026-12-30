// Package querylog buffers DNS query records, writes them to SQLite in batches and
// fans them out to live subscribers.
package querylog

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"krushnet/internal/store"
)

const (
	bufferSize    = 20000
	maxBatch      = 1000
	flushInterval = time.Second
)

type Logger struct {
	st      *store.Store
	loc     *time.Location
	ch      chan store.QueryEntry
	Dropped atomic.Int64

	subMu sync.Mutex
	subs  map[chan store.QueryEntry]struct{}

	listenMu  sync.RWMutex
	listeners []func(store.QueryEntry)
}

func New(st *store.Store, loc *time.Location) *Logger {
	return &Logger{st: st, loc: loc, ch: make(chan store.QueryEntry, bufferSize), subs: map[chan store.QueryEntry]struct{}{}}
}

// Add records a query without blocking. If the buffer is full the entry is counted as dropped.
func (l *Logger) Add(e store.QueryEntry) {
	select {
	case l.ch <- e:
	default:
		l.Dropped.Add(1)
	}
	l.publish(e)
}

// OnEntry registers fn to be called for every entry from the writer goroutine (never the DNS path).
func (l *Logger) OnEntry(fn func(store.QueryEntry)) {
	l.listenMu.Lock()
	l.listeners = append(l.listeners, fn)
	l.listenMu.Unlock()
}

// Subscribe returns a channel of live entries. Slow subscribers miss entries rather than
// slowing DNS. Call cancel when done.
func (l *Logger) Subscribe() (<-chan store.QueryEntry, func()) {
	ch := make(chan store.QueryEntry, 256)
	l.subMu.Lock()
	l.subs[ch] = struct{}{}
	l.subMu.Unlock()
	return ch, func() {
		l.subMu.Lock()
		if _, ok := l.subs[ch]; ok {
			delete(l.subs, ch)
			close(ch)
		}
		l.subMu.Unlock()
	}
}

func (l *Logger) publish(e store.QueryEntry) {
	l.subMu.Lock()
	for ch := range l.subs {
		select {
		case ch <- e:
		default:
		}
	}
	l.subMu.Unlock()
}

// Run writes batches until ctx is cancelled, then drains what is buffered.
func (l *Logger) Run(ctx context.Context) {
	t := time.NewTicker(flushInterval)
	defer t.Stop()
	batch := make([]store.QueryEntry, 0, maxBatch)
	flush := func(c context.Context) {
		if len(batch) == 0 {
			return
		}
		if err := l.st.InsertQueries(c, batch, l.loc); err != nil {
			slog.Error("write query log", "entries", len(batch), "err", err)
		}
		l.listenMu.RLock()
		ls := l.listeners
		l.listenMu.RUnlock()
		for _, e := range batch {
			for _, fn := range ls {
				fn(e)
			}
		}
		batch = batch[:0]
	}
	for {
		select {
		case e := <-l.ch:
			batch = append(batch, e)
			if len(batch) >= maxBatch {
				flush(ctx)
			}
		case <-t.C:
			flush(ctx)
		case <-ctx.Done():
			for {
				select {
				case e := <-l.ch:
					batch = append(batch, e)
					if len(batch) >= maxBatch {
						flush(context.Background())
					}
				default:
					flush(context.Background())
					return
				}
			}
		}
	}
}
