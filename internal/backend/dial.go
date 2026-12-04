package backend

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// dial connects a browser tab's page to an address as this environment sees
// it, so localhost is this machine's: GET /api/dial?addr=host:port answers
// 101 and from then on the stream carries the TCP connection's bytes both
// ways, as `ssh -L` would. Only the hub reaches the backend (NewHandler).
func (h *Handler) dial(c *gin.Context) {
	addr := c.Query("addr")
	if _, _, err := net.SplitHostPort(addr); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "addr must be host:port"})
		return
	}
	target, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	conn, buf, err := c.Writer.Hijack()
	if err != nil {
		_ = target.Close()
		return
	}
	if _, err := conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")); err != nil {
		_ = conn.Close()
		_ = target.Close()
		return
	}
	// What the hub sent after its request, before the 101, is the page's.
	var from io.Reader = conn
	if n := buf.Reader.Buffered(); n > 0 {
		head, _ := buf.Reader.Peek(n)
		from = io.MultiReader(bytes.NewReader(append([]byte(nil), head...)), conn)
	}
	pipe(conn, from, target)
}

// pipe copies a and b into each other until either side is done, then
// closes both.
func pipe(a net.Conn, fromA io.Reader, b net.Conn) {
	var once sync.Once
	done := func() { once.Do(func() { _ = a.Close(); _ = b.Close() }) }
	go func() { _, _ = io.Copy(b, fromA); done() }()
	_, _ = io.Copy(a, b)
	done()
}
