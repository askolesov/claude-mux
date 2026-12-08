package backend

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"syscall"
	"time"
)

// dial connects a browser tab's page to an address as this environment sees
// it, so localhost is this machine's: GET /api/dial?addr=host:port answers
// 101 and from then on the stream carries the TCP connection's bytes both
// ways, as `ssh -L` would. Only the hub reaches the backend (NewHandler).
// The 101 says in X-Dialed which IP and port it connected to: the hub dials
// that for the page's later connections, so a site can't point its name at
// another address between two of them (DNS rebinding).
func (h *Handler) dial(w http.ResponseWriter, r *http.Request) {
	addr := r.URL.Query().Get("addr")
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "addr must be host:port"})
		return
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	if net.ParseIP(host) == nil {
		d.Control = func(_, address string, _ syscall.RawConn) error { return dialableByName(address) }
	}
	target, err := d.Dial("tcp", addr)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = target.Close()
		return
	}
	answer := "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nX-Dialed: " + target.RemoteAddr().String() + "\r\n\r\n"
	if _, err := io.WriteString(conn, answer); err != nil {
		_ = conn.Close()
		_ = target.Close()
		return
	}
	// What the hub sent after its request, before the 101, is the page's.
	var from io.Reader = conn
	if n := buf.Reader.Buffered(); n > 0 {
		head, _ := buf.Peek(n)
		from = io.MultiReader(bytes.NewReader(append([]byte(nil), head...)), conn)
	}
	pipe(conn, from, target)
}

// dialableByName refuses an address that a name may not lead to: a
// link-local one (169.254.0.0/16, fe80::/10), where a cloud keeps its
// metadata service and credentials, or an unspecified one. A site whose name
// resolves there is a trick; the address itself, typed as an IP, is still
// dialled. Loopback and private addresses stay open to names: a LAN
// machine's (devbox:3000) and localhost's are what browser tabs are for.
func dialableByName(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return fmt.Errorf("refusing %s: a name may not lead to a link-local or unspecified address; type the IP to open it", host)
	}
	return nil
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
