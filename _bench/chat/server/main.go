// Chat benchmark server: POST /rooms/:id/messages -> hub.Publish; receive over SSE or WebSocket.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/java1001/ginertia/realtime"
)

type msgIn struct {
	Text string `json:"text" binding:"required,max=2000"`
	T    int64  `json:"t"`
}

func main() {
	addr := flag.String("addr", "127.0.0.1:9200", "")
	flag.Parse()
	gin.SetMode(gin.ReleaseMode)
	hub := realtime.New(realtime.Config{
		MaxConnections: -1,
		Authorize: func(r *http.Request, ch string) bool {
			c, ok := realtime.GinContext(r)
			return ok && c.GetString("user") != "" && strings.HasPrefix(ch, "room.")
		},
	})
	r := gin.New()
	r.Use(gin.Recovery(), func(c *gin.Context) { c.Set("user", c.GetHeader("X-User")) })
	r.GET("/sse", hub.SSE())
	r.GET("/ws", hub.WebSocket())
	r.POST("/rooms/:id/messages", func(c *gin.Context) {
		var in msgIn
		if err := c.ShouldBindJSON(&in); err != nil {
			c.AbortWithStatus(422)
			return
		}
		if err := hub.Publish("room."+c.Param("id"), "message", gin.H{"from": c.GetString("user"), "text": in.Text, "t": in.T}); err != nil {
			c.AbortWithStatus(500)
			return
		}
		c.Status(204)
	})
	r.GET("/stats", func(c *gin.Context) {
		if c.Query("gc") == "1" {
			runtime.GC()
		}
		b, _ := os.ReadFile("/proc/self/stat")
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+2:]))
		ut, _ := strconv.ParseFloat(f[11], 64)
		st, _ := strconv.ParseFloat(f[12], 64)
		rss, _ := strconv.ParseFloat(f[21], 64)
		c.JSON(200, gin.H{"conns": hub.Stats().Connections, "cpu": (ut + st) / 100, "rss_mb": rss * 4096 / 1048576})
	})
	log.Fatal(http.ListenAndServe(*addr, r))
}
