package realtime

// Attack / abuse scenarios found in the security review. Each test drives
// the real HTTP handlers the way a hostile client would.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

// activeHandlers counts realtime handlers that have not returned yet.
func countingServer(t *testing.T, h *Hub, active *atomic.Int64) *httptest.Server {
	t.Helper()
	r := gin.New()
	track := func(c *gin.Context) { active.Add(1); defer active.Add(-1); c.Next() }
	r.GET("/sse", track, h.SSE())
	r.GET("/ws", track, h.WebSocket())
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func waitActive(t *testing.T, active *atomic.Int64, want int64, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for active.Load() != want {
		if time.Now().After(deadline) {
			t.Fatalf("active handlers = %d, want %d after %v", active.Load(), want, within)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A client that opens an SSE stream and stops reading must not pin a
// goroutine (and kernel socket buffers) forever.
func TestAttackSSEStalledReader(t *testing.T) {
	h := newHub(t, func(c *Config) { c.WriteTimeout = 300 * time.Millisecond; c.BufferSize = 4 })
	var active atomic.Int64
	srv := countingServer(t, h, &active)

	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetReadBuffer(4096) // tiny receive window
	}
	fmt.Fprintf(conn, "GET /sse?channel=users HTTP/1.1\r\nHost: x\r\nAccept: text/event-stream\r\n\r\n")
	waitConns(t, h, 1)

	big := strings.Repeat("z", 64<<10)
	stop := time.Now().Add(3 * time.Second)
	for time.Now().Before(stop) && h.Stats().Connections > 0 {
		h.Publish("users", "e", big) // never read by the client
		time.Sleep(time.Millisecond)
	}
	// The handler must give up within ~WriteTimeout once writes block.
	waitActive(t, &active, 0, 3*time.Second)
}

// A WebSocket that never joins a channel never passes Authorize; it must not
// be able to sit there forever.
func TestAttackWebSocketWithoutChannels(t *testing.T) {
	h := newHub(t, func(c *Config) { c.JoinTimeout = 200 * time.Millisecond })
	var active atomic.Int64
	srv := countingServer(t, h, &active)

	conn, _, err := dialWS(t, srv.URL+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err = conn.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("idle connection without channels not closed: %v", err)
	}
	waitActive(t, &active, 0, time.Second)
}

// Flooding subscribe requests must not call Authorize (often a DB lookup)
// an unbounded number of times.
func TestAttackSubscribeFlood(t *testing.T) {
	var calls atomic.Int64
	h := newHub(t, func(c *Config) {
		c.Authorize = func(r *http.Request, ch string) bool { calls.Add(1); return ch == "users" }
	})
	var active atomic.Int64
	srv := countingServer(t, h, &active)
	conn, _, err := dialWS(t, srv.URL+"/ws?channel=users", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	for i := 0; i < 2000; i++ {
		b, _ := json.Marshal(wsIn{Type: "subscribe", Channel: fmt.Sprintf("private.%d", i)})
		if conn.Write(context.Background(), websocket.MessageText, b) != nil {
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var closeErr error
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			closeErr = err
			break
		}
	}
	if websocket.CloseStatus(closeErr) != websocket.StatusPolicyViolation {
		t.Fatalf("flooding client not disconnected: %v", closeErr)
	}
	if n := calls.Load(); n > 50 {
		t.Fatalf("Authorize called %d times for one connection", n)
	}
	waitActive(t, &active, 0, time.Second)
}

func TestAttackConnectionLimits(t *testing.T) {
	h := newHub(t, func(c *Config) {
		c.MaxConnections = 3
		c.ConnectionKey = func(r *http.Request) string { return r.Header.Get("X-User") }
		c.MaxConnectionsPerKey = 2
	})
	var active atomic.Int64
	srv := countingServer(t, h, &active)

	var closers []context.CancelFunc
	defer func() {
		for _, c := range closers {
			c()
		}
	}()
	open := func(user string) int {
		res, _, c := openSSE(t, srv.URL+"/sse?channel=users", map[string]string{"X-User": user})
		closers = append(closers, c)
		return res.StatusCode
	}
	if a, b := open("alice"), open("alice"); a != 200 || b != 200 {
		t.Fatalf("alice: %d %d", a, b)
	}
	if code := open("alice"); code != http.StatusTooManyRequests {
		t.Fatalf("3rd connection for one user: %d", code)
	}
	if code := open("bob"); code != 200 {
		t.Fatalf("bob: %d", code)
	}
	if code := open("carol"); code != http.StatusServiceUnavailable {
		t.Fatalf("over global cap: %d", code)
	}
	// Closing frees the slots.
	for _, c := range closers {
		c()
	}
	closers = nil
	waitConns(t, h, 0)
	if code := open("alice"); code != 200 {
		t.Fatalf("slot not released: %d", code)
	}
}

func TestAttackSSECrossOrigin(t *testing.T) {
	h := newHub(t, func(c *Config) { c.OriginPatterns = []string{"admin.example.com"} })
	srv := newServer(t, h)
	for origin, want := range map[string]int{
		"https://evil.example":      403,
		"null":                      403,
		"https://admin.example.com": 200,
		"":                          200, // same-origin EventSource or non-browser client
	} {
		hdr := map[string]string{}
		if origin != "" {
			hdr["Origin"] = origin
		}
		res, _, c := openSSE(t, srv.URL+"/sse?channel=users", hdr)
		if res.StatusCode != want {
			t.Errorf("origin %q: %d want %d", origin, res.StatusCode, want)
		}
		c()
	}
	// Same origin as the server.
	res, _, c := openSSE(t, srv.URL+"/sse?channel=users", map[string]string{"Origin": srv.URL})
	if res.StatusCode != 200 {
		t.Errorf("same origin: %d", res.StatusCode)
	}
	c()
}

// A user whose access is revoked (logout elsewhere, role change) must stop
// receiving events: periodically re-checked, or kicked explicitly.
func TestAttackRevokedAccess(t *testing.T) {
	var revoked atomic.Bool
	h := newHub(t, func(c *Config) {
		c.ReauthorizeInterval = 100 * time.Millisecond
		c.Authorize = func(r *http.Request, ch string) bool { return !revoked.Load() }
	})
	var active atomic.Int64
	srv := countingServer(t, h, &active)

	_, _, closeSSE := openSSE(t, srv.URL+"/sse?channel=users", nil)
	defer closeSSE()
	conn, _, err := dialWS(t, srv.URL+"/ws?channel=users", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	wsRead(t, conn) // subscribed
	waitConns(t, h, 2)

	revoked.Store(true)
	if m := wsRead(t, conn); m.Type != "error" || m.Error != "forbidden" || m.Channel != "users" {
		t.Fatalf("ws revoke message: %+v", m)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err = conn.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("ws not closed after losing its last channel: %v", err)
	}
	waitActive(t, &active, 0, 2*time.Second) // SSE closed; WS closed (no channel left)
}

func TestDisconnectWhere(t *testing.T) {
	h := newHub(t)
	a := httptest.NewRequest("GET", "/", nil)
	a.Header.Set("X-User", "alice")
	sa, _ := h.Subscribe(a, "users")
	sb, _ := h.Subscribe(req(), "users")
	n := h.Disconnect(func(r *http.Request) bool { return r.Header.Get("X-User") == "alice" })
	if n != 1 {
		t.Fatalf("disconnected %d", n)
	}
	select {
	case <-sa.Done():
		if !errors.Is(sa.Err(), ErrRevoked) {
			t.Fatalf("err %v", sa.Err())
		}
	default:
		t.Fatal("alice still connected")
	}
	select {
	case <-sb.Done():
		t.Fatal("bob disconnected")
	default:
	}
}

// Encoding happens once per event, not once per subscriber.
func TestEventEncodedOnce(t *testing.T) {
	h := newHub(t)
	var subs []*Subscription
	for i := 0; i < 50; i++ {
		s, _ := h.Subscribe(req(), "users")
		subs = append(subs, s)
	}
	var marshals atomic.Int64
	h.Publish("users", "e", countingMarshaler{&marshals})
	for _, s := range subs {
		ev := <-s.Events()
		if _, err := ev.sseFrame(); err != nil {
			t.Fatal(err)
		}
		if _, err := ev.wsFrame(); err != nil {
			t.Fatal(err)
		}
	}
	if n := marshals.Load(); n != 1 { // when published; the SSE and WS frames reuse it
		t.Fatalf("payload encoded %d times for 50 subscribers", n)
	}
}

type countingMarshaler struct{ n *atomic.Int64 }

func (c countingMarshaler) MarshalJSON() ([]byte, error) { c.n.Add(1); return []byte(`1`), nil }

var _ = bufio.NewReader
