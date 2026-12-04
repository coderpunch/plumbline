package queue

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PayloadResync is the payload of the wake call that Listen makes for each
// channel of a subscriber after each new LISTEN: the first one, and the one
// after a reopen. A notification of the gap is lost, so the subscriber polls
// one time (Spec 3.1.1). No Plumbline NOTIFY sends this payload.
const PayloadResync = "resync"

// Timings of the LISTEN connection (Spec 3.1.1).
const (
	// ListenRecycle: the connection opens again after 30 minutes, so that
	// it does not stay on a demoted primary.
	ListenRecycle = 30 * time.Minute
	// ListenFirstBackoff and ListenMaxBackoff: the wait before the next
	// connect after an error, doubling. Design choice: from 1 s to the 5 s
	// poll of ADR-004; the poll of each subscriber covers the gap.
	ListenFirstBackoff = time.Second
	ListenMaxBackoff   = 5 * time.Second
)

// Listen subscribes wake to the channels on the LISTEN connection of pool
// (ADR-004, I-06) until ctx ends; then it returns nil. wake gets each
// notification of the channels and, after each new LISTEN, one call with
// PayloadResync for each channel. wake must not block: one goroutine calls
// the subscribers in turn.
//
// Spec 3.1.1: "Each process has one connection outside the pool for
// LISTEN. It opens this connection again after an error and after 30
// minutes." All subscribers of one pool share one connection. It opens with
// the first subscriber and closes when the last one leaves. Errors of the
// connection do not reach the subscriber: the connection opens again after
// a back-off and each subscriber then gets its PayloadResync calls.
//
// Design choice: the connection belongs to the pool, not to a value that
// the role wiring passes around, so that each caller of Listen with the
// pool of the process shares it. The connection is a new connection with
// the settings and connect hooks of the pool (see connect), not a pool
// connection: no other user gets a connection that listens, and the 30
// minutes count from its connect.
func Listen(ctx context.Context, pool *pgxpool.Pool, wake func(channel, payload string), channels ...string) error {
	if len(channels) == 0 {
		return errors.New("queue: listen without a channel")
	}
	if pool == nil || wake == nil {
		return errors.New("queue: listen without a pool or a wake function")
	}
	if ctx.Err() != nil {
		return nil
	}
	s := &subscriber{channels: append([]string(nil), channels...), wake: wake}
	l := listeners.subscribe(pool, s)
	<-ctx.Done()
	listeners.unsubscribe(l, s)
	return nil
}

type subscriber struct {
	channels []string
	wake     func(channel, payload string)
	// synced: the connection listens on all channels of the subscriber
	// and the subscriber got its PayloadResync calls. Guarded by listener.mu.
	synced bool
}

// registry holds the LISTEN connection of each pool.
type registry struct {
	mu      sync.Mutex
	byPool  map[*pgxpool.Pool]*listener
	recycle time.Duration // tests shorten it
	backoff time.Duration // the first back-off
	log     *slog.Logger
}

var listeners = &registry{
	byPool: map[*pgxpool.Pool]*listener{}, recycle: ListenRecycle, backoff: ListenFirstBackoff,
}

// SetListenLogger sets the logger of the LISTEN connections that open from
// now on: the component logger of the process. Without it they log to
// slog.Default().
func SetListenLogger(log *slog.Logger) {
	listeners.mu.Lock()
	defer listeners.mu.Unlock()
	listeners.log = log
}

func (r *registry) subscribe(pool *pgxpool.Pool, s *subscriber) *listener {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.byPool[pool]
	if l == nil {
		ctx, cancel := context.WithCancel(context.Background())
		log := r.log
		if log == nil {
			log = slog.Default()
		}
		l = &listener{pool: pool, subs: map[*subscriber]struct{}{}, kick: make(chan struct{}, 1),
			cancel: cancel, recycle: r.recycle, backoff: r.backoff, log: log}
		r.byPool[pool] = l
		go l.run(ctx)
	}
	l.mu.Lock()
	l.subs[s] = struct{}{}
	l.mu.Unlock()
	l.poke()
	return l
}

func (r *registry) unsubscribe(l *listener, s *subscriber) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l.mu.Lock()
	delete(l.subs, s)
	empty := len(l.subs) == 0
	l.mu.Unlock()
	if empty {
		delete(r.byPool, l.pool)
		l.cancel()
	}
}

// listener is the LISTEN connection of one pool.
type listener struct {
	pool    *pgxpool.Pool
	kick    chan struct{} // a subscriber came
	cancel  context.CancelFunc
	recycle time.Duration
	backoff time.Duration
	log     *slog.Logger

	mu   sync.Mutex
	subs map[*subscriber]struct{}
}

func (l *listener) poke() {
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// run holds the connection until ctx ends: it opens it again after an
// error, with the back-off, and after the recycle interval.
func (l *listener) run(ctx context.Context) {
	backoff := l.backoff
	for ctx.Err() == nil {
		err := l.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			backoff = l.backoff
			continue
		}
		l.log.Warn("queue: the LISTEN connection failed; it opens again, and the poll covers the gap",
			"error", err.Error(), "retry", backoff)
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		backoff = min(backoff*2, ListenMaxBackoff)
	}
}

// session runs one connection. It returns nil at the end of the recycle
// interval or of ctx, else the error of the connection.
func (l *listener) session(ctx context.Context) error {
	conn, err := connect(ctx, l.pool)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	// Spec 3.1.1: the 30 minutes count from the connect.
	end := time.Now().Add(l.recycle)
	l.unsync()
	listened := map[string]bool{}
	for {
		if err := l.sync(ctx, conn, listened); err != nil {
			return err
		}
		wctx, cancel := context.WithDeadline(ctx, end)
		var kicked atomic.Bool
		stop := make(chan struct{})
		go func() {
			select {
			case <-l.kick:
				kicked.Store(true)
				cancel()
			case <-stop:
			}
		}()
		n, err := conn.WaitForNotification(wctx)
		close(stop)
		cancel()
		switch {
		case err == nil:
			l.deliver(n.Channel, n.Payload)
		case ctx.Err() != nil, !time.Now().Before(end):
			return nil
		case kicked.Load():
			// A new subscriber: LISTEN its channels; the connection stays.
		default:
			return err
		}
	}
}

// listenConnectTimeout bounds the connect of the LISTEN connection when the
// connection settings give no connect_timeout. Design choice: the same
// default as the pool constructor of pgxpool, so that the LISTEN connection
// connects like a pool connection.
const listenConnectTimeout = 2 * time.Minute

// connect opens the LISTEN connection outside the pool (Spec 3.1.1). It uses
// a copy of the connection settings of the pool and runs the BeforeConnect
// and AfterConnect hooks of the pool, as the pool does for its own
// connections: so the TLS reload of the store (Spec 11.8.5) applies to it
// too. A connection taken from the pool (Acquire and Hijack) could be an idle
// connection that is already close to its lifetime of 30 minutes, and would
// then stay on one server for up to twice that time.
func connect(ctx context.Context, pool *pgxpool.Pool) (*pgx.Conn, error) {
	pc := pool.Config() // a deep copy
	cc := pc.ConnConfig
	if cc.ConnectTimeout <= 0 {
		cc.ConnectTimeout = listenConnectTimeout
	}
	if pc.BeforeConnect != nil {
		if err := pc.BeforeConnect(ctx, cc); err != nil {
			return nil, err
		}
	}
	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		return nil, err
	}
	if pc.AfterConnect != nil {
		if err := pc.AfterConnect(ctx, conn); err != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
			return nil, err
		}
	}
	return conn, nil
}

// unsync marks every subscriber for a PayloadResync after the next LISTEN.
func (l *listener) unsync() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for s := range l.subs {
		s.synced = false
	}
}

// sync runs LISTEN for each channel that a subscriber wants and the
// connection does not listen on yet, then sends PayloadResync to each
// subscriber that is not synced.
func (l *listener) sync(ctx context.Context, conn *pgx.Conn, listened map[string]bool) error {
	l.mu.Lock()
	var want []string
	for s := range l.subs {
		if !s.synced {
			want = append(want, s.channels...)
		}
	}
	l.mu.Unlock()
	for _, ch := range want {
		if listened[ch] {
			continue
		}
		if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{ch}.Sanitize()); err != nil {
			return err
		}
		listened[ch] = true
	}
	l.mu.Lock()
	var calls []*subscriber
	for s := range l.subs {
		if s.synced {
			continue
		}
		ok := true
		for _, ch := range s.channels {
			ok = ok && listened[ch]
		}
		if ok {
			s.synced = true
			calls = append(calls, s)
		}
	}
	l.mu.Unlock()
	for _, s := range calls {
		for _, ch := range s.channels {
			s.wake(ch, PayloadResync)
		}
	}
	return nil
}

// deliver calls each subscriber of the channel.
func (l *listener) deliver(channel, payload string) {
	l.mu.Lock()
	var calls []*subscriber
	for s := range l.subs {
		for _, ch := range s.channels {
			if ch == channel {
				calls = append(calls, s)
				break
			}
		}
	}
	l.mu.Unlock()
	for _, s := range calls {
		s.wake(channel, payload)
	}
}
