package backend

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestDialPipesBytes(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = echo.Close() }()
	go func() {
		c, err := echo.Accept()
		if err == nil {
			_, _ = io.Copy(c, c)
			_ = c.Close()
		}
	}()
	srv := httptest.NewServer(NewHandler(&Manager{}))
	defer srv.Close()
	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// The request and the first bytes in one write: the backend must keep them.
	// By name: localhost may lead to loopback, and the 101 says where.
	port := echo.Addr().(*net.TCPAddr).Port
	_, _ = io.WriteString(conn, "GET /api/dial?addr=localhost:"+strconv.Itoa(port)+" HTTP/1.1\r\nHost: x\r\n\r\nping")
	r := bufio.NewReader(conn)
	res, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("status %d", res.StatusCode)
	}
	if d := res.Header.Get("X-Dialed"); !strings.HasSuffix(d, ":"+strconv.Itoa(port)) {
		t.Errorf("X-Dialed %q", d)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(r, got); err != nil || string(got) != "ping" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestDialRefusesBadAddr(t *testing.T) {
	srv := httptest.NewServer(NewHandler(&Manager{}))
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/dial?addr=nope")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("status %d", res.StatusCode)
	}
}

// A name may lead to loopback or a LAN address, but not to a link-local one
// (a cloud's metadata service) or an unspecified one.
func TestDialableByName(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:3000":              true,
		"[::1]:3000":                  true,
		"10.0.0.5:80":                 true,
		"192.168.1.20:8080":           true,
		"93.184.215.14:443":           true,
		"169.254.169.254:80":          false,
		"[fe80::1]:80":                false,
		"[::ffff:169.254.169.254]:80": false,
		"0.0.0.0:80":                  false,
		"[::]:80":                     false,
	} {
		if err := dialableByName(addr); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}
