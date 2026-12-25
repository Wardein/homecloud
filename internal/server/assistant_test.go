package server

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

func TestAssistantAccess(t *testing.T) {
	b := newBrowser(t)
	expect(t, b.do("GET", "/assistant", nil, nil), http.StatusSeeOther, "/login")
	b.login("geheim-123")
	csrf := regexp.MustCompile(`X-CSRF-Token": "([^"]+)"`).FindStringSubmatch(b.do("GET", "/assistant", nil, nil).body)[1]
	send := func(method, path string, form url.Values) response {
		return b.do(method, path, form, http.Header{"X-Csrf-Token": {csrf}})
	}
	// 404 kommt vom Platzhalter hinter der Prüfung.
	mcp := func(token string, status int) {
		t.Helper()
		expect(t, b.do("POST", "/mcp", nil, http.Header{"Authorization": {token}}), status, "")
	}

	expect(t, b.do("POST", "/assistant", url.Values{"name": {"x"}}, nil), http.StatusForbidden, "")
	expect(t, send("POST", "/assistant", url.Values{"name": {"x"}, "calendar": {"3"}, "notes": {"1"}}), http.StatusBadRequest, "")
	res := send("POST", "/assistant", url.Values{"name": {"Laptop"}, "calendar": {"1"}, "notes": {"1"}})
	expect(t, res, http.StatusOK, "")
	token := regexp.MustCompile(`homecloud_[a-z0-9]+`).FindString(res.body)
	if token == "" || strings.Contains(b.do("GET", "/assistant", nil, nil).body, token) {
		t.Fatal("Schlüssel fehlt oder wird mehrmals gezeigt")
	}

	mcp("", http.StatusUnauthorized) // die Sitzung im Browser hilft nicht
	mcp("Bearer geheim-123", http.StatusUnauthorized)
	mcp("Bearer "+token, http.StatusNotFound)
	req, _ := http.NewRequest("PROPFIND", b.base+"/dav/", nil)
	req.SetBasicAuth("max", token)
	if res, err := b.client.Do(req); err != nil || res.StatusCode != http.StatusUnauthorized {
		t.Error("Schlüssel gilt auch für CalDAV:", res, err)
	}

	expect(t, send("PUT", "/assistant/1", url.Values{"calendar": {"2"}, "notes": {"0"}}), http.StatusOK, "")
	expect(t, send("DELETE", "/assistant/1", nil), http.StatusOK, "")
	mcp("Bearer "+token, http.StatusUnauthorized)
}
