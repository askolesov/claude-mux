package backend

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHookHandlerNeedsTheToken(t *testing.T) {
	srv := httptest.NewServer(NewHookHandler(newTestManager(t), "tok"))
	defer srv.Close()
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/hook/tok/nope", http.StatusNotFound}, // the token passes; there's no such tab
		{http.MethodPost, "/hook/tak/nope", http.StatusForbidden},
		{http.MethodPost, "/hook/tokk/nope", http.StatusForbidden},
		{http.MethodPost, "/hook/to/nope", http.StatusForbidden},
		{http.MethodGet, "/cli/tok/tabs", http.StatusOK},
		{http.MethodGet, "/cli/tak/tabs", http.StatusForbidden},
	} {
		req, _ := http.NewRequest(c.method, srv.URL+c.path, strings.NewReader(`{"hook_event_name":"Stop"}`))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, resp.StatusCode, c.want)
		}
	}
}
