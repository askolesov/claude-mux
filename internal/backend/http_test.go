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

// A name with a slash, sent escaped (org%2Frepo), is one path segment: the
// route matches and gets the name back unescaped.
func TestHookHandlerEscapedRef(t *testing.T) {
	m := newTestManager(t)
	if _, err := m.CreateGroup("org/repo", "", ""); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewHookHandler(m, "tok"))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPut, srv.URL+"/cli/tok/groups/org%2Frepo/name", strings.NewReader(`{"name":"renamed"}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || m.Groups()[0].Name != "renamed" {
		t.Errorf("rename by an escaped name: %d, groups %+v", resp.StatusCode, m.Groups())
	}
}

// Names that would read as path steps ("x/", ".", "..") reach their group
// as the tab command escapes them, with no redirect.
func TestHookHandlerDotRefs(t *testing.T) {
	for _, name := range []string{"repo/", ".", "..", "a/../b", "v1.2"} {
		m := newTestManager(t)
		if _, err := m.CreateGroup(name, "", ""); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(NewHookHandler(m, "tok"))
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		req, _ := http.NewRequest(http.MethodPut, srv.URL+"/cli/tok/groups/"+escapeRef(name)+"/name", strings.NewReader(`{"name":"renamed"}`))
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		srv.Close()
		if resp.StatusCode != http.StatusNoContent || m.Groups()[0].Name != "renamed" {
			t.Errorf("%q: %d, groups %+v", name, resp.StatusCode, m.Groups())
		}
	}
}

// A known path with another method answers 405, an unknown path 404, and a
// request without a required field 400 with its error in JSON: the page,
// the hub and the tab commands look at nothing but the status and "error".
func TestStatuses(t *testing.T) {
	m := newTestManager(t)
	for _, c := range []struct {
		handler            http.Handler
		method, path, body string
		want               int
	}{
		{NewHandler(m), http.MethodGet, "/api/sessions", "", http.StatusMethodNotAllowed},
		{NewHandler(m), http.MethodPost, "/api/state", "", http.StatusMethodNotAllowed},
		{NewHandler(m), http.MethodGet, "/api/nothing", "", http.StatusNotFound},
		{NewHandler(m), http.MethodPost, "/api/groups", `{}`, http.StatusBadRequest},
		{NewHandler(m), http.MethodPost, "/api/groups", ``, http.StatusBadRequest},
		{NewHandler(m), http.MethodPut, "/api/sessions/nope/name", `{"name":"x"}`, http.StatusNotFound},
		{NewHookHandler(m, "tok"), http.MethodGet, "/hook/tok/x", "", http.StatusMethodNotAllowed},
		{NewHookHandler(m, "tok"), http.MethodPut, "/cli/tok/tabs/x/name", `{}`, http.StatusBadRequest},
	} {
		rec := httptest.NewRecorder()
		c.handler.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, strings.NewReader(c.body)))
		if rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
		if rec.Code == http.StatusBadRequest && !strings.HasPrefix(rec.Body.String(), `{"error":"`) {
			t.Errorf("%s %s: answered %s", c.method, c.path, rec.Body)
		}
	}
}
