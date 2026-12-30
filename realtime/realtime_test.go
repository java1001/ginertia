package realtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

func init() { gin.SetMode(gin.TestMode) }

// allow everything except channels starting with "private." unless the
// request carries the header X-User: admin.
func testAuthorize(r *http.Request, ch string) bool {
	if strings.HasPrefix(ch, "private.") {
		return r.Header.Get("X-User") == "admin"
	}
	return true
}

func newHub(t *testing.T, mod ...func(*Config)) *Hub {
	t.Helper()
	cfg := Config{Authorize: testAuthorize}
	for _, m := range mod {
		m(&cfg)
	}
	h := New(cfg)
	t.Cleanup(func() { h.Close() })
	return h
}

func recv(t *testing.T, s *Subscription) Event {
	t.Helper()
	select {
	case ev := <-s.Events():
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
	return Event{}
}

func noRecv(t *testing.T, s *Subscription) {
	t.Helper()
	select {
	case ev := <-s.Events():
		t.Fatalf("unexpected event %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func req() *http.Request { return httptest.NewRequest("GET", "/", nil) }

func TestNewRequiresAuthorize(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("New without Authorize must panic")
		}
	}()
	New(Config{})
}

func TestPublishReachesOnlySubscribers(t *testing.T) {
	h := newHub(t)
	a, err := h.Subscribe(req(), "users")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := h.Subscribe(req(), "posts")
	if err := h.Reload("users", "users", "stats"); err != nil {
		t.Fatal(err)
	}
	ev := recv(t, a)
	if ev.Channel != "users" || ev.Name != ReloadEvent || strings.Join(ev.Reload, ",") != "users,stats" {
		t.Fatalf("event %+v", ev)
	}
	noRecv(t, b)

	h.Publish("posts", "created", map[string]int{"id": 7})
	if ev := recv(t, b); ev.Name != "created" || ev.Data.(map[string]int)["id"] != 7 {
		t.Fatalf("event %+v", ev)
	}
	h.Reload("users")
	if ev := recv(t, a); strings.Join(ev.Reload, ",") != "*" {
		t.Fatalf("full reload = %+v", ev.Reload)
	}
}

func TestAuthorization(t *testing.T) {
	h := newHub(t)
	if _, err := h.Subscribe(req(), "private.admin"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest got %v", err)
	}
	r := req()
	r.Header.Set("X-User", "admin")
	s, err := h.Subscribe(r, "private.admin")
	if err != nil {
		t.Fatal(err)
	}
	// Join re-checks with the subscription's request.
	if err := s.Join("private.other"); err != nil {
		t.Fatal(err)
	}
	g, _ := h.Subscribe(req())
	if err := g.Join("private.other"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("guest Join got %v", err)
	}
	// A failed Subscribe must not leak a connection.
	if st := h.Stats(); st.Connections != 2 {
		t.Fatalf("connections = %d", st.Connections)
	}
}

func TestChannelValidationAndLimits(t *testing.T) {
	h := newHub(t, func(c *Config) { c.MaxChannels = 2 })
	for _, bad := range []string{"", "a b", "x\n", "<script>", strings.Repeat("a", 201)} {
		if _, err := h.Subscribe(req(), bad); !errors.Is(err, ErrInvalidChannel) {
			t.Errorf("%q: %v", bad, err)
		}
		if err := h.Publish(bad, "e", nil); !errors.Is(err, ErrInvalidChannel) {
			t.Errorf("publish %q: %v", bad, err)
		}
	}
	s, _ := h.Subscribe(req(), "a", "b")
	if err := s.Join("c"); !errors.Is(err, ErrTooManyChannels) {
		t.Fatalf("got %v", err)
	}
	s.Leave("a")
	if err := s.Join("c"); err != nil {
		t.Fatal(err)
	}
	h.Publish("a", "e", nil)
	noRecv(t, s)
}

func TestSlowConsumerIsDisconnectedNotBlocking(t *testing.T) {
	h := newHub(t, func(c *Config) { c.BufferSize = 2 })
	slow, _ := h.Subscribe(req(), "x")
	fast, _ := h.Subscribe(req(), "x")
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			h.Publish("x", "e", i)
			<-fast.Events()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publisher blocked by a slow subscriber")
	}
	select {
	case <-slow.Done():
		if !errors.Is(slow.Err(), errSlowConsumer) {
			t.Fatalf("err = %v", slow.Err())
		}
	default:
		t.Fatal("slow subscriber still open")
	}
	if h.Stats().Channels["x"] != 1 {
		t.Fatalf("stats %+v", h.Stats())
	}
}

func TestCloseDisconnectsEveryone(t *testing.T) {
	h := New(Config{Authorize: testAuthorize})
	s, _ := h.Subscribe(req(), "a", "b")
	h.Close()
	select {
	case <-s.Done():
	case <-time.After(time.Second):
		t.Fatal("subscriber not closed")
	}
	if _, err := h.Subscribe(req(), "a"); !errors.Is(err, ErrClosed) {
		t.Fatalf("got %v", err)
	}
	if err := h.Publish("a", "e", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("got %v", err)
	}
	if st := h.Stats(); st.Connections != 0 || len(st.Channels) != 0 {
		t.Fatalf("stats %+v", st)
	}
}

func TestConcurrentJoinLeavePublish(t *testing.T) {
	h := newHub(t, func(c *Config) { c.BufferSize = 1024 })
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				s, err := h.Subscribe(req(), "a")
				if err != nil {
					t.Error(err)
					return
				}
				s.Join("b")
				s.Leave("a")
				s.Close()
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				h.Reload("a", "x")
				h.Reload("b", "y")
			}
		}()
	}
	wg.Wait()
	if st := h.Stats(); st.Connections != 0 || len(st.Channels) != 0 {
		t.Fatalf("leaked subscriptions: %+v", st)
	}
}

// memBroker connects several hubs like Redis pub/sub would.
type memBroker struct {
	mu   sync.Mutex
	subs []func([]byte)
}

func (b *memBroker) Publish(_ context.Context, p []byte) error {
	b.mu.Lock()
	subs := append([]func([]byte){}, b.subs...)
	b.mu.Unlock()
	for _, f := range subs {
		f(p)
	}
	return nil
}

func (b *memBroker) Subscribe(ctx context.Context, deliver func([]byte)) error {
	b.mu.Lock()
	b.subs = append(b.subs, deliver)
	b.mu.Unlock()
	<-ctx.Done()
	return ctx.Err()
}

func TestBrokerFansOutAcrossInstances(t *testing.T) {
	br := &memBroker{}
	h1 := newHub(t, func(c *Config) { c.Broker = br })
	h2 := newHub(t, func(c *Config) { c.Broker = br })
	s1, _ := h1.Subscribe(req(), "users")
	s2, _ := h2.Subscribe(req(), "users")
	deadline := time.Now().Add(time.Second)
	for { // wait for both broker loops to register
		br.mu.Lock()
		n := len(br.subs)
		br.mu.Unlock()
		if n == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	h1.Reload("users", "users")
	if ev := recv(t, s1); ev.Reload[0] != "users" {
		t.Fatal(ev)
	}
	if ev := recv(t, s2); ev.Reload[0] != "users" {
		t.Fatal(ev)
	}
}

// ---------------------------------------------------------------------------
// HTTP transports
// ---------------------------------------------------------------------------

func newServer(t *testing.T, h *Hub) *httptest.Server {
	t.Helper()
	r := gin.New()
	// Auth middleware as an app would have it; Authorize reads it via GinContext.
	r.Use(func(c *gin.Context) {
		if c.GetHeader("X-User") != "" {
			c.Set("user", c.GetHeader("X-User"))
		}
		c.Next()
	})
	r.GET("/sse", h.SSE())
	r.GET("/ws", h.WebSocket())
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func ginAuthorize(r *http.Request, ch string) bool {
	c, ok := GinContext(r)
	if !ok {
		return false
	}
	if strings.HasPrefix(ch, "private.") {
		return c.GetString("user") == "admin"
	}
	return true
}

func waitConns(t *testing.T, h *Hub, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for h.Stats().Connections != n {
		if time.Now().After(deadline) {
			t.Fatalf("connections = %d, want %d", h.Stats().Connections, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func openSSE(t *testing.T, url string, hdr map[string]string) (*http.Response, *bufio.Reader, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	rq, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	rq.Header.Set("Accept", "text/event-stream")
	for k, v := range hdr {
		rq.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(rq)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	return res, bufio.NewReader(res.Body), func() { cancel(); res.Body.Close() }
}

// readSSE returns the next data: payload, skipping comments and retry lines.
func readSSE(t *testing.T, br *bufio.Reader) (data string, comments int) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case strings.HasPrefix(line, ":"):
				comments++
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout reading SSE")
	}
	return data, comments
}

func TestSSE(t *testing.T) {
	h := newHub(t, func(c *Config) { c.Authorize = ginAuthorize; c.Heartbeat = 30 * time.Millisecond })
	srv := newServer(t, h)

	res, br, closeSSE := openSSE(t, srv.URL+"/sse?channel=users&channels=private.admin", map[string]string{"X-User": "admin"})
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" ||
		res.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("status %d headers %v", res.StatusCode, res.Header)
	}
	waitConns(t, h, 1)
	time.Sleep(80 * time.Millisecond) // let a heartbeat or two go out
	h.Reload("private.admin", "secrets")
	data, comments := readSSE(t, br)
	var ev Event
	if err := json.Unmarshal([]byte(data), &ev); err != nil || ev.Channel != "private.admin" || ev.Reload[0] != "secrets" {
		t.Fatalf("data %q err %v", data, err)
	}
	if comments == 0 {
		t.Fatal("no heartbeat comments")
	}
	closeSSE()
	waitConns(t, h, 0) // disconnect cleans up

	for name, tc := range map[string]struct {
		url  string
		user string
		code int
	}{
		"no channel":        {"/sse", "", 400},
		"invalid channel":   {"/sse?channel=a%20b", "", 400},
		"forbidden channel": {"/sse?channel=private.admin", "bob", 403},
	} {
		res, _, c := openSSE(t, srv.URL+tc.url, map[string]string{"X-User": tc.user})
		if res.StatusCode != tc.code {
			t.Errorf("%s: %d", name, res.StatusCode)
		}
		c()
	}
	waitConns(t, h, 0)
}

func dialWS(t *testing.T, url string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http"), &websocket.DialOptions{HTTPHeader: hdr})
}

func wsRead(t *testing.T, c *websocket.Conn) wsMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m wsMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func wsSend(t *testing.T, c *websocket.Conn, m wsIn) {
	t.Helper()
	b, _ := json.Marshal(m)
	if err := c.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func TestWebSocket(t *testing.T) {
	h := newHub(t, func(c *Config) { c.Authorize = ginAuthorize; c.Heartbeat = 30 * time.Millisecond })
	srv := newServer(t, h)

	conn, _, err := dialWS(t, srv.URL+"/ws?channel=users", http.Header{"X-User": {"bob"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if m := wsRead(t, conn); m.Type != "subscribed" || m.Channel != "users" {
		t.Fatalf("%+v", m)
	}

	wsSend(t, conn, wsIn{Type: "subscribe", Channel: "private.admin"})
	if m := wsRead(t, conn); m.Type != "error" || m.Error != "forbidden" {
		t.Fatalf("%+v", m)
	}
	wsSend(t, conn, wsIn{Type: "subscribe", Channel: "posts"})
	if m := wsRead(t, conn); m.Type != "subscribed" || m.Channel != "posts" {
		t.Fatalf("%+v", m)
	}

	h.Publish("posts", "created", map[string]any{"id": 1})
	h.Reload("private.admin", "secrets") // must not arrive
	h.Reload("users", "users")
	m := wsRead(t, conn)
	if m.Type != "event" || m.Channel != "posts" || m.Event != "created" {
		t.Fatalf("%+v", m)
	}
	if m := wsRead(t, conn); m.Channel != "users" || m.Reload[0] != "users" {
		t.Fatalf("%+v", m)
	}

	wsSend(t, conn, wsIn{Type: "unsubscribe", Channel: "users"})
	if m := wsRead(t, conn); m.Type != "unsubscribed" {
		t.Fatalf("%+v", m)
	}
	// Oversized client message closes the connection.
	big := `{"type":"subscribe","channel":"` + strings.Repeat("a", 5000) + `"}`
	conn.Write(context.Background(), websocket.MessageText, []byte(big))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			break
		}
	}
	waitConns(t, h, 0)
}

func TestWebSocketRejectsCrossOriginAndForbiddenInitialChannel(t *testing.T) {
	h := newHub(t, func(c *Config) { c.Authorize = ginAuthorize })
	srv := newServer(t, h)

	_, res, err := dialWS(t, srv.URL+"/ws", http.Header{"Origin": {"https://evil.example"}})
	if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin accepted: %v %v", err, res)
	}
	_, res, err = dialWS(t, srv.URL+"/ws?channel=private.admin", http.Header{"X-User": {"bob"}})
	if err == nil || res == nil || res.StatusCode != http.StatusForbidden {
		t.Fatalf("forbidden channel accepted: %v %v", err, res)
	}
	// Same origin (as a browser would send) is fine.
	conn, _, err := dialWS(t, srv.URL+"/ws", http.Header{"Origin": {srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	conn.CloseNow()

	// Allowed via OriginPatterns.
	h2 := newHub(t, func(c *Config) { c.Authorize = ginAuthorize; c.OriginPatterns = []string{"admin.example.com"} })
	srv2 := newServer(t, h2)
	conn, _, err = dialWS(t, srv2.URL+"/ws", http.Header{"Origin": {"https://admin.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	conn.CloseNow()
	waitConns(t, h, 0)
}

func TestWebSocketSlowClientGetsTryAgainLater(t *testing.T) {
	h := newHub(t, func(c *Config) { c.Authorize = ginAuthorize; c.BufferSize = 1 })
	srv := newServer(t, h)
	conn, _, err := dialWS(t, srv.URL+"/ws?channel=x", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	wsRead(t, conn) // subscribed
	for i := 0; i < 5000; i++ {
		h.Publish("x", "e", strings.Repeat("z", 512))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		_, _, err := conn.Read(ctx)
		if err != nil {
			if code := websocket.CloseStatus(err); code != websocket.StatusTryAgainLater {
				t.Fatalf("close status %v (%v)", code, err)
			}
			return
		}
	}
}
