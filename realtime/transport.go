package realtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

// channelsFromQuery reads ?channel=a&channel=b (or ?channels=a,b).
func channelsFromQuery(c *gin.Context) []string {
	out := c.QueryArray("channel")
	for _, list := range c.QueryArray("channels") {
		for _, ch := range strings.Split(list, ",") {
			if ch = strings.TrimSpace(ch); ch != "" {
				out = append(out, ch)
			}
		}
	}
	return out
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, ErrTooManyConnections):
		return http.StatusTooManyRequests
	case errors.Is(err, ErrClosed), errors.Is(err, ErrServerFull):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadRequest
	}
}

// originAllowed applies the same rule as the WebSocket handshake: no Origin
// header (same-origin GET or a non-browser client), the request's own host,
// or a host matching Config.OriginPatterns. A request without Origin that the
// browser marks as coming from another site (<img src="/realtime/sse?...">)
// is refused: it could not read the stream, but would use up the visitor's
// connection quota. A real cross-origin EventSource always sends Origin.
func (h *Hub) originAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		switch r.Header.Get("Sec-Fetch-Site") {
		case "", "same-origin", "none":
			return true
		}
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, r.Host) {
		return true
	}
	host := strings.ToLower(u.Host)
	for _, p := range h.cfg.OriginPatterns {
		if ok, _ := path.Match(strings.ToLower(p), host); ok {
			return true
		}
	}
	return false
}

// reauthTicker returns a channel that fires every ReauthorizeInterval, or
// nil (never fires) when re-authorization is off.
func (h *Hub) reauthTicker() (<-chan time.Time, func()) {
	if h.cfg.ReauthorizeInterval <= 0 {
		return nil, func() {}
	}
	t := time.NewTicker(h.cfg.ReauthorizeInterval)
	return t.C, t.Stop
}

// ---------------------------------------------------------------------------
// Server-Sent Events
// ---------------------------------------------------------------------------

// SSE returns a handler streaming events with Server-Sent Events.
//
//	GET /realtime/sse?channel=users&channel=user.42
//
// Each event is one SSE message whose data is the JSON-encoded Event.
// Responses: 400 missing/invalid channels, 403 Authorize refused a channel or
// cross-origin request, 429 MaxConnectionsPerKey, 503 MaxConnections.
// (EventSource stops retrying after a non-200 response.)
//
// Every write has a deadline (Config.WriteTimeout), so a client that stops
// reading is dropped instead of pinning a goroutine and socket buffers.
// Disable proxy buffering and response compression for this route.
func (h *Hub) SSE() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !h.originAllowed(c.Request) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		channels := channelsFromQuery(c)
		if len(channels) == 0 {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		sub, err := h.Subscribe(withGin(c), channels...)
		if err != nil {
			c.AbortWithStatus(statusFor(err))
			return
		}
		defer sub.Close()

		hdr := c.Writer.Header()
		hdr.Set("Content-Type", "text/event-stream")
		hdr.Set("Cache-Control", "no-cache, no-transform")
		hdr.Set("Connection", "keep-alive")
		hdr.Set("X-Accel-Buffering", "no") // nginx: don't buffer the stream
		c.Status(http.StatusOK)

		rc := http.NewResponseController(c.Writer)
		defer rc.SetWriteDeadline(time.Time{})
		write := func(b []byte) bool {
			// Per-write deadline: a stalled reader fails here instead of
			// blocking forever. Ignored if the server can't set deadlines.
			_ = rc.SetWriteDeadline(time.Now().Add(h.cfg.WriteTimeout))
			if _, err := c.Writer.Write(b); err != nil {
				return false
			}
			return rc.Flush() == nil
		}

		// Tell EventSource to retry quickly; flushing the headers right away
		// makes the client's onopen fire.
		if !write([]byte("retry: 2000\n\n")) {
			return
		}

		heartbeat := time.NewTicker(h.cfg.Heartbeat)
		defer heartbeat.Stop()
		reauth, stopReauth := h.reauthTicker()
		defer stopReauth()
		ctx := c.Request.Context()
		for {
			select {
			case <-ctx.Done():
				return
			case <-sub.Done():
				return
			case <-reauth:
				if len(sub.Reauthorize()) > 0 {
					// Close; the reconnect gets 403 and EventSource stops.
					return
				}
			case <-heartbeat.C:
				if !write([]byte(": ping\n\n")) {
					return
				}
			case ev := <-sub.Events():
				if sub.ended() {
					return // e.g. Hub.Disconnect: don't send what is still queued
				}
				b, err := ev.sseFrame()
				if err != nil {
					h.cfg.OnError(err)
					continue
				}
				if !write(b) {
					return
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// WebSocket
// ---------------------------------------------------------------------------

// wsIn is a message from the client.
type wsIn struct {
	Type    string `json:"type"` // "subscribe" | "unsubscribe"
	Channel string `json:"channel"`
}

// Abuse limits for client messages on one WebSocket.
const (
	wsMaxMessage     = 4096             // bytes per client message
	wsMsgWindow      = 10 * time.Second // rate window
	wsMaxMsgPerWin   = 60               // messages per window
	wsMaxFailedJoins = 10               // refused subscribes per connection
)

// WebSocket returns a handler for a WebSocket connection.
//
//	GET /realtime/ws?channel=users        (initial channels are optional)
//
// Client → server: {"type":"subscribe","channel":"x"} / {"type":"unsubscribe","channel":"x"}
// Server → client: {"type":"event","channel":"x","event":"reload","reload":["users"]}
// plus {"type":"subscribed"|"unsubscribed","channel":"x"} and
// {"type":"error","channel":"x","error":"forbidden"} replies.
//
// Protections: same-origin handshake only (unless Config.OriginPatterns),
// connection caps (MaxConnections / MaxConnectionsPerKey, checked before the
// upgrade), a connection must join a channel within Config.JoinTimeout,
// client messages are capped at 4 KB and 60 per 10 s, and 10 refused
// subscribes close the connection (status 1008). Client messages only
// manage subscriptions: send data through normal Inertia requests, where
// CSRF and validation apply.
func (h *Hub) WebSocket() gin.HandlerFunc {
	return func(c *gin.Context) {
		// Before Subscribe, so a foreign page can't run Authorize with the
		// visitor's cookies or take a connection slot.
		if !h.originAllowed(c.Request) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		req := withGin(c)
		initial := channelsFromQuery(c)
		// Check caps and initial channels before upgrading so a rejected
		// client gets a real HTTP status.
		sub, err := h.Subscribe(req, initial...)
		if err != nil {
			c.AbortWithStatus(statusFor(err))
			return
		}
		defer sub.Close()

		conn, err := websocket.Accept(newUpgradeWriter(c.Writer), c.Request, &websocket.AcceptOptions{
			OriginPatterns: h.cfg.OriginPatterns,
		})
		if err != nil {
			return // Accept already wrote the error response (e.g. 403 bad origin)
		}
		defer conn.CloseNow()
		conn.SetReadLimit(wsMaxMessage)

		ctx, cancel := context.WithCancel(c.Request.Context())
		defer cancel()

		write := func(b []byte) error {
			wctx, wcancel := context.WithTimeout(ctx, h.cfg.WriteTimeout)
			defer wcancel()
			return conn.Write(wctx, websocket.MessageText, b)
		}
		send := func(m wsMessage) error {
			b, err := json.Marshal(m)
			if err != nil {
				return err
			}
			return write(b)
		}

		// policy is set by the reader when the client misbehaves.
		var policy atomic.Value // string
		violate := func(reason string) { policy.Store(reason); cancel() }

		// Reader: subscription management only.
		go func() {
			defer cancel()
			windowStart, inWindow, failed := time.Now(), 0, 0
			for {
				_, b, err := conn.Read(ctx)
				if err != nil {
					return
				}
				if now := time.Now(); now.Sub(windowStart) > wsMsgWindow {
					windowStart, inWindow = now, 0
				}
				if inWindow++; inWindow > wsMaxMsgPerWin {
					violate("too many messages")
					return
				}
				var in wsIn
				if json.Unmarshal(b, &in) != nil {
					_ = send(wsMessage{Type: "error", Error: "bad message"})
					continue
				}
				switch in.Type {
				case "subscribe":
					if err := sub.Join(in.Channel); err != nil {
						_ = send(wsMessage{Type: "error", Channel: in.Channel, Error: errCode(err)})
						if errors.Is(err, ErrClosed) {
							return
						}
						if failed++; failed >= wsMaxFailedJoins {
							violate("too many refused subscriptions")
							return
						}
						continue
					}
					_ = send(wsMessage{Type: "subscribed", Channel: in.Channel})
				case "unsubscribe":
					sub.Leave(in.Channel)
					_ = send(wsMessage{Type: "unsubscribed", Channel: in.Channel})
				default:
					_ = send(wsMessage{Type: "error", Error: "unknown message type"})
				}
			}
		}()

		for _, ch := range initial {
			if send(wsMessage{Type: "subscribed", Channel: ch}) != nil {
				return
			}
		}

		// A connection that never joins a channel never passed Authorize.
		var joinDeadline <-chan time.Time
		if len(initial) == 0 {
			t := time.NewTimer(h.cfg.JoinTimeout)
			defer t.Stop()
			joinDeadline = t.C
		}

		heartbeat := time.NewTicker(h.cfg.Heartbeat)
		defer heartbeat.Stop()
		reauth, stopReauth := h.reauthTicker()
		defer stopReauth()
		for {
			select {
			case <-ctx.Done():
				if reason, _ := policy.Load().(string); reason != "" {
					conn.Close(websocket.StatusPolicyViolation, reason)
				} else {
					conn.Close(websocket.StatusNormalClosure, "")
				}
				return
			case <-sub.Done():
				// Hub shutdown, revoked, or the client fell behind: "try
				// again later" makes the client reconnect and reload.
				conn.Close(websocket.StatusTryAgainLater, "reconnect")
				return
			case <-joinDeadline:
				if len(sub.Channels()) == 0 {
					conn.Close(websocket.StatusPolicyViolation, "no channel joined")
					return
				}
			case <-reauth:
				for _, ch := range sub.Reauthorize() {
					_ = send(wsMessage{Type: "error", Channel: ch, Error: "forbidden"})
				}
				if len(sub.Channels()) == 0 {
					conn.Close(websocket.StatusPolicyViolation, "no channel left")
					return
				}
			case <-heartbeat.C:
				pctx, pcancel := context.WithTimeout(ctx, h.cfg.WriteTimeout)
				err := conn.Ping(pctx)
				pcancel()
				if err != nil {
					return
				}
			case ev := <-sub.Events():
				if sub.ended() {
					continue // the Done case closes the connection
				}
				b, err := ev.wsFrame()
				if err != nil {
					h.cfg.OnError(err)
					continue
				}
				if err := write(b); err != nil {
					return
				}
			}
		}
	}
}

func errCode(err error) string {
	switch {
	case errors.Is(err, ErrForbidden):
		return "forbidden"
	case errors.Is(err, ErrInvalidChannel):
		return "invalid_channel"
	case errors.Is(err, ErrTooManyChannels):
		return "too_many_channels"
	case errors.Is(err, ErrClosed):
		return "closed"
	case errors.Is(err, ErrTooManyConnections), errors.Is(err, ErrServerFull):
		return "too_many_connections"
	}
	return "error"
}

// upgradeWriter lets coder/websocket upgrade a Gin request. Accept calls
// WriteHeader(101) and then Hijack; Gin only records the status, and
// coder/websocket's own Gin workaround (WriteHeaderNow) makes Gin 1.10+
// refuse the hijack ("response already written"). This writer records the
// 101 in Gin (for logging), marks it on net/http's writer so Hijack flushes
// it, and hijacks through Gin so Gin knows the response is taken over.
// It deliberately has no WriteHeaderNow method.
type upgradeWriter struct {
	gin  gin.ResponseWriter
	orig http.ResponseWriter
}

func newUpgradeWriter(w gin.ResponseWriter) upgradeWriter {
	var orig http.ResponseWriter = w
	if u, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
		orig = u.Unwrap()
	}
	return upgradeWriter{gin: w, orig: orig}
}

func (u upgradeWriter) Header() http.Header         { return u.gin.Header() }
func (u upgradeWriter) Write(b []byte) (int, error) { return u.gin.Write(b) }

func (u upgradeWriter) WriteHeader(code int) {
	u.gin.WriteHeader(code)
	if code == http.StatusSwitchingProtocols && u.orig != http.ResponseWriter(u.gin) {
		u.orig.WriteHeader(code)
	}
}

func (u upgradeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return u.gin.Hijack() }
