package realtime

// Regression tests for the December 2026 security review.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

func reviewServer(t *testing.T, h *Hub, mw ...gin.HandlerFunc) *httptest.Server {
	t.Helper()
	r := gin.New()
	r.Use(gin.RecoveryWithWriter(io.Discard))
	r.GET("/public", func(c *gin.Context) { c.Set("user", "someone-else"); c.String(200, "ok") })
	r.GET("/sse", append(mw, h.SSE())...)
	r.GET("/ws", append(mw, h.WebSocket())...)
	s := httptest.NewServer(r)
	t.Cleanup(func() { h.Close(); s.CloseClientConnections(); s.Close() })
	return s
}

func wsURL(s *httptest.Server) string { return "ws" + strings.TrimPrefix(s.URL, "http") + "/ws" }

func getStatus(t *testing.T, url string, hdr map[string]string) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // keeps accepted streams open until the test ends
	req, _ := http.NewRequestWithContext(ctx, "GET", url, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode
}

// A panic in Authorize runs in the WebSocket reader goroutine, outside
// gin.Recovery. It must refuse the channel, not stop the process.
func TestReviewAuthorizePanicOnSubscribe(t *testing.T) {
	var reported atomic.Int64
	h := New(Config{
		Authorize: func(*http.Request, string) bool { panic("nil user") },
		OnError:   func(error) { reported.Add(1) },
	})
	s := reviewServer(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsURL(s), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"subscribe","channel":"a"}`)); err != nil {
		t.Fatal(err)
	}
	_, b, err := c.Read(ctx)
	if err != nil || !strings.Contains(string(b), "forbidden") {
		t.Fatalf("got %s, %v; want a forbidden error", b, err)
	}
	if reported.Load() == 0 {
		t.Error("panic was not reported to OnError")
	}
}

// The same panic while opening must not leak the connection slot.
func TestReviewAuthorizePanicFreesSlot(t *testing.T) {
	h := New(Config{MaxConnections: 5, Authorize: func(_ *http.Request, ch string) bool {
		if ch == "boom" {
			panic("x")
		}
		return true
	}})
	s := reviewServer(t, h)
	for range 10 {
		if got := getStatus(t, s.URL+"/sse?channel=boom", nil); got != 403 {
			t.Fatalf("status = %d, want 403", got)
		}
	}
	if got := getStatus(t, s.URL+"/sse?channel=ok", nil); got != 200 {
		t.Fatalf("status = %d, want 200: slots leaked", got)
	}
}

// Authorize may outlive the handler; it must never see another request's
// gin.Context.
func TestReviewAuthorizeKeepsItsOwnContext(t *testing.T) {
	var calls, wrong atomic.Int64
	h := New(Config{Authorize: func(r *http.Request, _ string) bool {
		c, _ := GinContext(r)
		time.Sleep(20 * time.Millisecond)
		if c.GetString("user") != "me" {
			wrong.Add(1)
		}
		calls.Add(1)
		return true
	}})
	s := reviewServer(t, h, func(c *gin.Context) { c.Set("user", "me") })
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if res, err := http.Get(s.URL + "/public"); err == nil {
					io.Copy(io.Discard, res.Body)
					res.Body.Close()
				}
			}
		}()
	}
	for range 100 {
		c, _, err := websocket.Dial(context.Background(), wsURL(s), nil)
		if err != nil {
			continue
		}
		c.Write(context.Background(), websocket.MessageText, []byte(`{"type":"subscribe","channel":"a"}`))
		time.Sleep(3 * time.Millisecond)
		h.Disconnect(func(*http.Request) bool { return true })
		c.CloseNow()
	}
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
	if calls.Load() == 0 || wrong.Load() > 0 {
		t.Fatalf("%d of %d Authorize calls saw another request", wrong.Load(), calls.Load())
	}
}

// Changing the payload after Publish must not change (or race with) what
// subscribers get, and encoding errors must be returned.
func TestReviewPublishSnapshotsData(t *testing.T) {
	h := newHub(t)
	sub, err := h.Subscribe(req(), "a")
	if err != nil {
		t.Fatal(err)
	}
	m := gin.H{"text": "hi"}
	if err := h.Publish("a", "message", m); err != nil {
		t.Fatal(err)
	}
	m["password_hash"] = "secret"
	b, err := recv(t, sub).sseFrame()
	if err != nil || strings.Contains(string(b), "secret") {
		t.Fatalf("late change was sent: %s, %v", b, err)
	}
	if err := h.Publish("a", "message", make(chan int)); err == nil {
		t.Error("Publish hid an encoding error")
	}
}

// Foreign pages must not run Authorize or take connection slots.
func TestReviewForeignPagesUseNothing(t *testing.T) {
	var calls atomic.Int64
	h := New(Config{Authorize: func(*http.Request, string) bool { calls.Add(1); return true }})
	s := reviewServer(t, h)
	_, res, err := websocket.Dial(context.Background(), wsURL(s)+"?channel=a",
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://evil.example"}}})
	if err == nil || res.StatusCode != 403 {
		t.Fatalf("cross-origin WebSocket accepted: %v", err)
	}
	for _, site := range []string{"cross-site", "same-site"} {
		if got := getStatus(t, s.URL+"/sse?channel=a", map[string]string{"Sec-Fetch-Site": site}); got != 403 {
			t.Errorf("Sec-Fetch-Site %s without Origin: status %d, want 403", site, got)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("Authorize ran %d times for foreign pages", calls.Load())
	}
	if got := getStatus(t, s.URL+"/sse?channel=a", map[string]string{"Sec-Fetch-Site": "same-origin"}); got != 200 {
		t.Errorf("same-origin status = %d, want 200", got)
	}
}
