package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A service with http_port moves the proxy target off 8080 (SPEC 19.1).
func TestHTTPPortOverridesDefault(t *testing.T) {
	p, ts, fb, _ := newProxy(t)
	appPort := p.Port
	p.Port = 1 // nothing listens here; only the service port can answer
	e := fb.Envs["dev1"]
	e.HTTPPort = &appPort
	fb.Envs["dev1"] = e

	req, _ := http.NewRequest("GET", ts.URL+"/hello", nil)
	req.Host = "dev1-local." + domain
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "path=/hello") {
		t.Errorf("%d %s", resp.StatusCode, b)
	}

	// Without the service port, port 1 fails and the error names no service.
	e.HTTPPort = nil
	fb.Envs["dev1"] = e
	p.mu.Lock()
	delete(p.cache, "dev1")
	p.mu.Unlock()
	resp, _ = http.DefaultClient.Do(req)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || !strings.Contains(string(b), "port 1 in dev1:") {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
	// With a dead service port, the error points at the service.
	dead := 1
	e.HTTPPort = &dead
	fb.Envs["dev1"] = e
	p.mu.Lock()
	delete(p.cache, "dev1")
	p.mu.Unlock()
	resp, _ = http.DefaultClient.Do(req)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || !strings.Contains(string(b), "http_port") {
		t.Errorf("%d %s", resp.StatusCode, b)
	}
}
