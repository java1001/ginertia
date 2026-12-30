// Realtime load client: opens N SSE or WebSocket connections subscribed to
// "bench" and "user.<i>", and reports fan-out latency of received events.
//
//	go run ./_bench/realtime/load -mode sse -n 500 -url http://127.0.0.1:9100 -d 30s
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

type event struct {
	Type string `json:"type"`
	Data struct {
		T int64 `json:"t"`
	} `json:"data"`
}

var (
	connected atomic.Int64
	received  atomic.Int64
	failed    atomic.Int64
	mu        sync.Mutex
	lats      []time.Duration
)

func record(b []byte) {
	var ev event
	if json.Unmarshal(b, &ev) != nil || ev.Data.T == 0 {
		return
	}
	received.Add(1)
	d := time.Since(time.Unix(0, ev.Data.T))
	mu.Lock()
	lats = append(lats, d)
	mu.Unlock()
}

func main() {
	mode := flag.String("mode", "sse", "sse | ws")
	n := flag.Int("n", 500, "connections")
	url := flag.String("url", "http://127.0.0.1:9100", "server base URL")
	dur := flag.Duration("d", 30*time.Second, "how long to stay connected")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), *dur)
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	go func() { <-sig; cancel() }()

	tr := &http.Transport{
		MaxConnsPerHost: 0, MaxIdleConnsPerHost: *n, DisableCompression: true,
		DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
	}
	client := &http.Client{Transport: tr}

	var wg sync.WaitGroup
	for i := 0; i < *n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			q := fmt.Sprintf("?channel=bench&channel=user.%d", i)
			if *mode == "sse" {
				runSSE(ctx, client, *url+"/sse"+q)
			} else {
				runWS(ctx, "ws"+strings.TrimPrefix(*url, "http")+"/ws"+q)
			}
		}(i)
		if i%100 == 99 {
			time.Sleep(20 * time.Millisecond) // ramp up
		}
	}
	go func() {
		for ctx.Err() == nil {
			time.Sleep(time.Second)
			fmt.Fprintf(os.Stderr, "connected=%d received=%d failed=%d\n", connected.Load(), received.Load(), failed.Load())
		}
	}()
	wg.Wait()

	mu.Lock()
	sort.Slice(lats, func(a, b int) bool { return lats[a] < lats[b] })
	p := func(q float64) time.Duration {
		if len(lats) == 0 {
			return 0
		}
		return lats[int(float64(len(lats)-1)*q)]
	}
	out, _ := json.Marshal(map[string]any{
		"mode": *mode, "n": *n, "received": received.Load(), "failed": failed.Load(),
		"p50_ms": float64(p(0.5).Microseconds()) / 1000, "p99_ms": float64(p(0.99).Microseconds()) / 1000,
		"max_ms": float64(p(1).Microseconds()) / 1000,
	})
	mu.Unlock()
	fmt.Println(string(out))
}

func runSSE(ctx context.Context, c *http.Client, u string) {
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Token", "ok")
	res, err := c.Do(req)
	if err != nil || res.StatusCode != 200 {
		failed.Add(1)
		return
	}
	defer res.Body.Close()
	connected.Add(1)
	defer connected.Add(-1)
	br := bufio.NewReaderSize(res.Body, 4096)
	for {
		line, err := br.ReadSlice('\n')
		if err != nil {
			return
		}
		if len(line) > 6 && string(line[:6]) == "data: " {
			record(line[6:])
		}
	}
}

func runWS(ctx context.Context, u string) {
	conn, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPHeader: http.Header{"X-Token": {"ok"}}})
	if err != nil {
		failed.Add(1)
		return
	}
	defer conn.CloseNow()
	connected.Add(1)
	defer connected.Add(-1)
	for {
		_, b, err := conn.Read(ctx)
		if err != nil {
			return
		}
		record(b)
	}
}
