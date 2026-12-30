// Realtime benchmark server: a Gin app with a realtime.Hub, plus endpoints to
// read process stats and to drive a broadcast load. Used with ../load.
//
//	go run ./_bench/realtime/server -addr :9100
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/java1001/ginertia/realtime"
)

var published atomic.Int64

func main() {
	addr := flag.String("addr", ":9100", "listen address")
	flag.Parse()
	gin.SetMode(gin.ReleaseMode)

	hub := realtime.New(realtime.Config{
		// Cheap auth, like checking a signed session cookie.
		Authorize: func(r *http.Request, ch string) bool {
			if r.Header.Get("X-Token") != "ok" {
				return false
			}
			return ch == "bench" || strings.HasPrefix(ch, "user.")
		},
	})

	r := gin.New()
	r.GET("/sse", hub.SSE())
	r.GET("/ws", hub.WebSocket())
	r.GET("/stats", func(c *gin.Context) {
		if c.Query("gc") == "1" {
			runtime.GC()
		}
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		st := hub.Stats()
		c.JSON(200, gin.H{
			"rss_kb":     rssKB(),
			"heap_inuse": ms.HeapInuse,
			"stack":      ms.StackInuse,
			"sys":        ms.Sys,
			"goroutines": runtime.NumGoroutine(),
			"cpu_sec":    cpuSeconds(),
			"conns":      st.Connections,
			"published":  published.Load(),
		})
	})
	// POST /broadcast?rate=10&secs=20&size=200 — publish to channel "bench".
	r.POST("/broadcast", func(c *gin.Context) {
		rate, _ := strconv.Atoi(c.DefaultQuery("rate", "10"))
		secs, _ := strconv.Atoi(c.DefaultQuery("secs", "10"))
		size, _ := strconv.Atoi(c.DefaultQuery("size", "0"))
		pad := strings.Repeat("x", size)
		go func() {
			tick := time.NewTicker(time.Second / time.Duration(rate))
			defer tick.Stop()
			end := time.Now().Add(time.Duration(secs) * time.Second)
			for now := range tick.C {
				if now.After(end) {
					return
				}
				hub.Send(realtime.Event{Channel: "bench", Name: "tick",
					Data: map[string]any{"t": time.Now().UnixNano(), "pad": pad}, Reload: []string{"stats"}})
				published.Add(1)
			}
		}()
		c.Status(202)
	})
	log.Printf("bench server on %s, GOMAXPROCS=%d", *addr, runtime.GOMAXPROCS(0))
	log.Fatal(http.ListenAndServe(*addr, r))
}

func rssKB() int64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return -1
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "VmRSS:") {
			n, _ := strconv.ParseInt(strings.Fields(sc.Text())[1], 10, 64)
			return n
		}
	}
	return -1
}

// cpuSeconds is user+system CPU time of this process (Linux).
func cpuSeconds() float64 {
	b, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		return -1
	}
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+2:]))
	ut, _ := strconv.ParseFloat(f[11], 64)
	st, _ := strconv.ParseFloat(f[12], 64)
	return (ut + st) / 100 // CLK_TCK = 100 on Linux
}

var _ = json.Marshal
