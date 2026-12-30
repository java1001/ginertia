// Package realtime pushes server events to ginertia pages over Server-Sent
// Events or WebSockets.
//
// The usual flow mirrors Laravel Broadcasting + Echo: a handler changes data
// and tells the hub which Inertia props are now stale; every browser
// subscribed to that channel reloads just those props through a normal
// Inertia partial reload, so authorization, DTOs and validation all stay in
// your Gin handlers.
//
//	hub := realtime.New(realtime.Config{
//		Authorize: func(r *http.Request, channel string) bool { ... },
//	})
//	r.GET("/realtime/sse", hub.SSE())
//	r.GET("/realtime/ws", hub.WebSocket())
//
//	// after saving:
//	hub.Reload("users", "users", "stats")
//
// Events can also carry a payload (Publish) for clients that update their
// own state, e.g. chat messages or live prices.
package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// Event is what subscribers receive.
type Event struct {
	Channel string `json:"channel"`
	Name    string `json:"event"`
	Data    any    `json:"data,omitempty"`
	// Reload lists the Inertia props the client should reload
	// (router.reload({ only: Reload })). ["*"] reloads the whole page.
	Reload []string `json:"reload,omitempty"`

	// enc caches the wire encodings so a broadcast is encoded once, not
	// once per subscriber. Set by the hub; nil for events built elsewhere.
	enc *encoded
}

type encoded struct {
	data            json.RawMessage // Data as it was when it was published
	sseOnce, wsOnce sync.Once
	sse, ws         []byte
	sseErr, wsErr   error
}

// wsMessage is the WebSocket framing of an Event.
type wsMessage struct {
	Type    string   `json:"type"`
	Channel string   `json:"channel,omitempty"`
	Event   string   `json:"event,omitempty"`
	Data    any      `json:"data,omitempty"`
	Reload  []string `json:"reload,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// payload is Data for the wire: the snapshot taken by Send if there is one.
func (ev Event) payload() any {
	if ev.enc != nil && ev.enc.data != nil {
		return ev.enc.data
	}
	return ev.Data
}

func (ev Event) encodeSSE() ([]byte, error) {
	b, err := json.Marshal(Event{Channel: ev.Channel, Name: ev.Name, Data: ev.payload(), Reload: ev.Reload})
	if err != nil {
		return nil, err
	}
	// JSON never contains raw newlines, so one data: line is safe.
	out := make([]byte, 0, len(b)+8)
	out = append(out, "data: "...)
	out = append(out, b...)
	return append(out, '\n', '\n'), nil
}

func (ev Event) encodeWS() ([]byte, error) {
	return json.Marshal(wsMessage{Type: "event", Channel: ev.Channel, Event: ev.Name, Data: ev.payload(), Reload: ev.Reload})
}

// sseFrame returns the complete SSE message ("data: {...}\n\n").
func (ev Event) sseFrame() ([]byte, error) {
	if ev.enc == nil {
		return ev.encodeSSE()
	}
	ev.enc.sseOnce.Do(func() { ev.enc.sse, ev.enc.sseErr = ev.encodeSSE() })
	return ev.enc.sse, ev.enc.sseErr
}

// wsFrame returns the WebSocket text message for the event.
func (ev Event) wsFrame() ([]byte, error) {
	if ev.enc == nil {
		return ev.encodeWS()
	}
	ev.enc.wsOnce.Do(func() { ev.enc.ws, ev.enc.wsErr = ev.encodeWS() })
	return ev.enc.ws, ev.enc.wsErr
}

// ReloadEvent is the event name used by Hub.Reload.
const ReloadEvent = "reload"

// Errors returned by Subscribe / Join and the publish methods.
var (
	ErrForbidden       = errors.New("realtime: not allowed to subscribe to this channel")
	ErrInvalidChannel  = errors.New("realtime: invalid channel name")
	ErrTooManyChannels = errors.New("realtime: too many channels on one connection")
	ErrClosed          = errors.New("realtime: hub is closed")
	// ErrServerFull: Config.MaxConnections reached (HTTP 503).
	ErrServerFull = errors.New("realtime: too many connections")
	// ErrTooManyConnections: Config.MaxConnectionsPerKey reached for this
	// client (HTTP 429).
	ErrTooManyConnections = errors.New("realtime: too many connections for this client")
	// ErrRevoked: the subscription was ended by Hub.Disconnect.
	ErrRevoked = errors.New("realtime: access revoked")
)

// Broker fans events out across several app instances (Redis, NATS,
// Postgres LISTEN/NOTIFY, ...). Without one, events only reach clients
// connected to the instance that published them.
type Broker interface {
	// Publish sends an encoded event to every instance, this one included.
	Publish(ctx context.Context, payload []byte) error
	// Subscribe calls deliver for every payload published by any instance
	// and blocks until ctx is cancelled or the connection fails.
	Subscribe(ctx context.Context, deliver func(payload []byte)) error
}

// Config configures a Hub.
type Config struct {
	// Authorize decides whether the client that sent r may receive events on
	// channel. Required. It runs once per channel when the client subscribes.
	// Inside the built-in SSE and WebSocket handlers, GinContext(r) returns
	// the *gin.Context, so values set by your auth middleware are available.
	Authorize func(r *http.Request, channel string) bool

	// Broker distributes events between instances. Optional.
	Broker Broker

	// BufferSize is how many events may queue per connection (default 64).
	// A connection that falls further behind is closed; the client helper
	// reconnects and reloads the page props, so nothing is silently lost.
	BufferSize int
	// MaxChannels per connection (default 32).
	MaxChannels int
	// Heartbeat interval for SSE comments and WebSocket pings (default 25s).
	Heartbeat time.Duration
	// WriteTimeout for a single WebSocket write or ping (default 10s).
	WriteTimeout time.Duration
	// OriginPatterns lets WebSocket connections come from other origins
	// (host patterns such as "admin.example.com" or "*.example.com").
	// By default only same-origin connections are accepted, which blocks
	// cross-site WebSocket hijacking.
	OriginPatterns []string
	// OnError receives broker and connection errors (default: ignored).
	OnError func(err error)

	// MaxConnections caps open connections on this instance (default
	// 10000; negative = unlimited). Beyond it new clients get 503.
	MaxConnections int
	// ConnectionKey identifies a client for MaxConnectionsPerKey, e.g. the
	// user ID from the session (preferred) or the client IP. Optional.
	ConnectionKey func(r *http.Request) string
	// MaxConnectionsPerKey caps connections per ConnectionKey (default 10
	// when ConnectionKey is set; negative = unlimited). Beyond it: 429.
	MaxConnectionsPerKey int
	// JoinTimeout closes a WebSocket that has not joined any channel within
	// this time (default 10s), so connections that never pass Authorize
	// cannot pile up.
	JoinTimeout time.Duration
	// ReauthorizeInterval re-runs Authorize for every joined channel this
	// often (default 0 = only when joining). A channel that is no longer
	// allowed is dropped: SSE streams close, WebSocket clients get an
	// error message. Use it when access can be revoked while pages stay
	// open (role changes, banned users, sessions revoked elsewhere).
	ReauthorizeInterval time.Duration
}

// Hub routes events to subscribed connections. It is safe for concurrent
// use; create one per app.
type Hub struct {
	cfg Config

	mu     sync.RWMutex
	subs   map[string]map[*Subscription]struct{}
	all    map[*Subscription]struct{}
	perKey map[string]int
	conns  int
	closed bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New creates a Hub. It panics if cfg.Authorize is nil: an open hub would
// leak every channel to anyone.
func New(cfg Config) *Hub {
	if cfg.Authorize == nil {
		panic("realtime: Config.Authorize is required")
	}
	if cfg.BufferSize <= 0 {
		cfg.BufferSize = 64
	}
	if cfg.MaxChannels <= 0 {
		cfg.MaxChannels = 32
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = 25 * time.Second
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = 10 * time.Second
	}
	if cfg.OnError == nil {
		cfg.OnError = func(error) {}
	}
	if cfg.MaxConnections == 0 {
		cfg.MaxConnections = 10000
	}
	if cfg.ConnectionKey != nil && cfg.MaxConnectionsPerKey == 0 {
		cfg.MaxConnectionsPerKey = 10
	}
	if cfg.JoinTimeout <= 0 {
		cfg.JoinTimeout = 10 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &Hub{cfg: cfg, subs: map[string]map[*Subscription]struct{}{}, all: map[*Subscription]struct{}{},
		perKey: map[string]int{}, ctx: ctx, cancel: cancel}
	if cfg.Broker != nil {
		h.wg.Add(1)
		go h.runBroker()
	}
	return h
}

func (h *Hub) runBroker() {
	defer h.wg.Done()
	backoff := 100 * time.Millisecond
	for h.ctx.Err() == nil {
		err := h.cfg.Broker.Subscribe(h.ctx, func(payload []byte) {
			var ev Event
			if err := json.Unmarshal(payload, &ev); err != nil {
				h.cfg.OnError(fmt.Errorf("realtime: decode broker event: %w", err))
				return
			}
			h.deliver(ev)
		})
		if h.ctx.Err() != nil {
			return
		}
		if err != nil {
			h.cfg.OnError(fmt.Errorf("realtime: broker subscribe: %w", err))
		}
		select {
		case <-time.After(backoff):
		case <-h.ctx.Done():
			return
		}
		backoff = min(backoff*2, 10*time.Second)
	}
}

// Publish sends a named event with a payload to every subscriber of channel.
// The payload must be JSON-encodable; like Inertia props it reaches the
// browser as is, so never put secrets in it.
func (h *Hub) Publish(channel, name string, data any) error {
	return h.Send(Event{Channel: channel, Name: name, Data: data})
}

// Reload tells subscribers of channel to reload the given Inertia props
// (a partial reload of the page they are on). With no props the whole page
// is reloaded.
func (h *Hub) Reload(channel string, props ...string) error {
	if len(props) == 0 {
		props = []string{"*"}
	}
	return h.Send(Event{Channel: channel, Name: ReloadEvent, Reload: props})
}

// Send publishes a fully specified event.
func (h *Hub) Send(ev Event) error {
	if !ValidChannel(ev.Channel) {
		return ErrInvalidChannel
	}
	if ev.Name == "" {
		ev.Name = "message"
	}
	h.mu.RLock()
	closed := h.closed
	h.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	// Encode Data now, not later in the connection goroutines: the caller may
	// keep changing the value after Publish returns, which would race with the
	// encoder and could send fields that were added after publishing.
	ev.enc = &encoded{}
	if ev.Data != nil {
		raw, err := json.Marshal(ev.Data)
		if err != nil {
			return fmt.Errorf("realtime: encode event data: %w", err)
		}
		ev.enc.data = raw
	}
	ev.Reload = append([]string(nil), ev.Reload...)
	if h.cfg.Broker == nil {
		h.deliver(ev)
		return nil
	}
	ev.Data = ev.payload()
	b, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("realtime: encode event: %w", err)
	}
	ctx, cancel := context.WithTimeout(h.ctx, h.cfg.WriteTimeout)
	defer cancel()
	return h.cfg.Broker.Publish(ctx, b)
}

// deliver fans an event out to local subscribers without ever blocking the
// publisher: a subscriber whose buffer is full is closed instead.
func (h *Hub) deliver(ev Event) {
	if ev.enc == nil { // from the broker
		ev.enc = &encoded{}
	}
	var slow []*Subscription
	h.mu.RLock()
	for s := range h.subs[ev.Channel] {
		select {
		case s.ch <- ev:
		default:
			slow = append(slow, s)
		}
	}
	h.mu.RUnlock()
	for _, s := range slow {
		s.closeWith(errSlowConsumer)
	}
}

var errSlowConsumer = errors.New("realtime: subscriber too slow, disconnected")

// Close disconnects every subscriber and stops the broker loop.
func (h *Hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	all := make([]*Subscription, 0, len(h.all))
	for s := range h.all {
		all = append(all, s)
	}
	h.mu.Unlock()
	for _, s := range all {
		s.closeWith(ErrClosed)
	}
	h.cancel()
	h.wg.Wait()
	return nil
}

// Disconnect ends every subscription whose request matches (for example
// the sessions of a user who logged out or was banned) and returns how
// many were closed. Clients reconnect, and Authorize decides again.
//
//	hub.Disconnect(func(r *http.Request) bool { return sessionUserID(r) == bannedID })
func (h *Hub) Disconnect(match func(r *http.Request) bool) int {
	h.mu.RLock()
	var hit []*Subscription
	for s := range h.all {
		if match(s.req) {
			hit = append(hit, s)
		}
	}
	h.mu.RUnlock()
	for _, s := range hit {
		s.closeWith(ErrRevoked)
	}
	return len(hit)
}

// Stats is a snapshot of the hub's state.
type Stats struct {
	Connections int            // open subscriptions
	Channels    map[string]int // subscribers per channel
}

// Stats returns the number of open subscriptions and subscribers per channel.
func (h *Hub) Stats() Stats {
	h.mu.RLock()
	defer h.mu.RUnlock()
	st := Stats{Connections: h.conns, Channels: make(map[string]int, len(h.subs))}
	for ch, set := range h.subs {
		st.Channels[ch] = len(set)
	}
	return st
}

// ValidChannel reports whether name is a valid channel name: 1–200 bytes of
// letters, digits and . _ - : @ /
func ValidChannel(name string) bool {
	if name == "" || len(name) > 200 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '-', c == ':', c == '@', c == '/':
		default:
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Subscriptions (the interface every transport uses; build your own on it)
// ---------------------------------------------------------------------------

// Subscription is one client connection's view of the hub. Transports read
// Events() and forward them to the client; Join and Leave change channels.
type Subscription struct {
	hub *Hub
	req *http.Request
	key string
	ch  chan Event

	mu       sync.Mutex
	channels map[string]bool
	done     chan struct{}
	err      error
}

// Subscribe opens a subscription for the client that sent r and joins the
// given channels (each checked with Config.Authorize). Close it when the
// connection ends.
func (h *Hub) Subscribe(r *http.Request, channels ...string) (*Subscription, error) {
	key := ""
	if h.cfg.ConnectionKey != nil {
		key = h.cfg.ConnectionKey(r)
	}
	s := &Subscription{hub: h, req: r, key: key, ch: make(chan Event, h.cfg.BufferSize),
		channels: map[string]bool{}, done: make(chan struct{})}
	h.mu.Lock()
	switch {
	case h.closed:
		h.mu.Unlock()
		return nil, ErrClosed
	case h.cfg.MaxConnections > 0 && h.conns >= h.cfg.MaxConnections:
		h.mu.Unlock()
		return nil, ErrServerFull
	case key != "" && h.cfg.MaxConnectionsPerKey > 0 && h.perKey[key] >= h.cfg.MaxConnectionsPerKey:
		h.mu.Unlock()
		return nil, ErrTooManyConnections
	}
	h.conns++
	h.all[s] = struct{}{}
	if key != "" {
		h.perKey[key]++
	}
	h.mu.Unlock()
	for _, c := range channels {
		if err := s.Join(c); err != nil {
			s.Close()
			return nil, err
		}
	}
	return s, nil
}

// authorize runs Config.Authorize and treats a panic as "refused". WebSocket
// joins run outside the HTTP handler goroutine, where gin.Recovery cannot
// catch a panic: without this, one bad request would stop the whole process
// (and in Subscribe it would leak the connection slot).
func (h *Hub) authorize(r *http.Request, channel string) (ok bool) {
	defer func() {
		if p := recover(); p != nil {
			ok = false
			h.cfg.OnError(fmt.Errorf("realtime: Authorize panicked for channel %q: %v\n%s", channel, p, debug.Stack()))
		}
	}()
	return h.cfg.Authorize(r, channel)
}

// Join subscribes to one more channel after checking Config.Authorize.
func (s *Subscription) Join(channel string) error {
	if !ValidChannel(channel) {
		return ErrInvalidChannel
	}
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return s.err
	}
	if s.channels[channel] {
		s.mu.Unlock()
		return nil
	}
	if len(s.channels) >= s.hub.cfg.MaxChannels {
		s.mu.Unlock()
		return ErrTooManyChannels
	}
	s.mu.Unlock()

	if !s.hub.authorize(s.req, channel) {
		return ErrForbidden
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	if s.hub.closed {
		return ErrClosed
	}
	set := s.hub.subs[channel]
	if set == nil {
		set = map[*Subscription]struct{}{}
		s.hub.subs[channel] = set
	}
	set[s] = struct{}{}
	s.channels[channel] = true
	return nil
}

// Leave unsubscribes from a channel.
func (s *Subscription) Leave(channel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.channels[channel] {
		return
	}
	delete(s.channels, channel)
	s.hub.unlink(s, channel)
}

// Channels returns the channels currently joined.
func (s *Subscription) Channels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.channels))
	for c := range s.channels {
		out = append(out, c)
	}
	return out
}

// Events delivers the subscription's events. It is never closed; select on
// Done() as well.
func (s *Subscription) Events() <-chan Event { return s.ch }

// Done is closed when the subscription ends (Close, hub shutdown, or the
// client fell too far behind).
func (s *Subscription) Done() <-chan struct{} { return s.done }

func (s *Subscription) ended() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Err reports why the subscription ended (nil while open or after Close).
func (s *Subscription) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if errors.Is(s.err, errClosedByCaller) {
		return nil
	}
	return s.err
}

// Reauthorize runs Config.Authorize again for every joined channel, leaves
// the ones no longer allowed and returns them. Transports call it every
// Config.ReauthorizeInterval; custom transports can do the same.
func (s *Subscription) Reauthorize() (revoked []string) {
	for _, ch := range s.Channels() {
		if !s.hub.authorize(s.req, ch) {
			s.Leave(ch)
			revoked = append(revoked, ch)
		}
	}
	return revoked
}

// Request is the HTTP request the subscription was opened with.
func (s *Subscription) Request() *http.Request { return s.req }

var errClosedByCaller = errors.New("realtime: subscription closed")

// Close ends the subscription. Safe to call more than once.
func (s *Subscription) Close() { s.closeWith(errClosedByCaller) }

func (s *Subscription) closeWith(err error) {
	s.mu.Lock()
	if s.err != nil {
		s.mu.Unlock()
		return
	}
	s.err = err
	chans := s.channels
	s.channels = map[string]bool{}
	s.mu.Unlock()

	s.hub.mu.Lock()
	for c := range chans {
		s.hub.unlinkLocked(s, c)
	}
	s.hub.conns--
	delete(s.hub.all, s)
	if s.key != "" {
		if s.hub.perKey[s.key]--; s.hub.perKey[s.key] <= 0 {
			delete(s.hub.perKey, s.key)
		}
	}
	s.hub.mu.Unlock()
	close(s.done)
}

func (h *Hub) unlink(s *Subscription, channel string) {
	h.mu.Lock()
	h.unlinkLocked(s, channel)
	h.mu.Unlock()
}

func (h *Hub) unlinkLocked(s *Subscription, channel string) {
	if set := h.subs[channel]; set != nil {
		delete(set, s)
		if len(set) == 0 {
			delete(h.subs, channel)
		}
	}
}

// ---------------------------------------------------------------------------
// Gin context access for Authorize
// ---------------------------------------------------------------------------

type ginCtxKey struct{}

// GinContext returns the *gin.Context of a request handled by Hub.SSE or
// Hub.WebSocket, so Authorize can read values set by earlier middleware
// (c.Get("user")). It returns false for requests from other transports.
//
// The context is a copy (gin.Context.Copy): Authorize can still be running
// when the handler returns and Gin reuses the original for another request.
// Read values from it; don't write a response.
func GinContext(r *http.Request) (*gin.Context, bool) {
	c, ok := r.Context().Value(ginCtxKey{}).(*gin.Context)
	return c, ok
}

func withGin(c *gin.Context) *http.Request {
	return c.Request.WithContext(context.WithValue(c.Request.Context(), ginCtxKey{}, c.Copy()))
}
