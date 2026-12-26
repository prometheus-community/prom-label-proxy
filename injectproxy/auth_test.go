// Copyright The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package injectproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func writeSecret(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type lastAuth struct {
	mtx sync.Mutex
	v   string
}

func (l *lastAuth) set(v string) {
	l.mtx.Lock()
	defer l.mtx.Unlock()
	l.v = v
}

func (l *lastAuth) get() string {
	l.mtx.Lock()
	defer l.mtx.Unlock()
	return l.v
}

func doQuery(t *testing.T, r *routes, authz string) *http.Response {
	t.Helper()
	req := httptest.NewRequest("GET", "http://example.com/api/v1/query?query=up&namespace=test", nil)
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Result()
}

func TestUpstreamAuth(t *testing.T) {
	var got lastAuth
	m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got.set(req.Header.Get("Authorization"))
		w.Write(okResponse)
	}))
	defer m.Close()

	pwFile := writeSecret(t, "s3cret\n")
	tokenFile := writeSecret(t, "tok123\n")

	for _, tc := range []struct {
		name   string
		opts   []Option
		client string
		want   string
	}{
		{name: "no auth configured keeps client header", client: "Bearer client", want: "Bearer client"},
		{name: "basic auth", opts: []Option{WithUpstreamBasicAuth("user", pwFile)}, want: "Basic dXNlcjpzM2NyZXQ="},
		{name: "basic auth replaces client header", opts: []Option{WithUpstreamBasicAuth("user", pwFile)}, client: "Bearer client", want: "Basic dXNlcjpzM2NyZXQ="},
		{name: "bearer token", opts: []Option{WithUpstreamBearerTokenFile(tokenFile)}, want: "Bearer tok123"},
		{name: "bearer token replaces client header", opts: []Option{WithUpstreamBearerTokenFile(tokenFile)}, client: "Basic Zm9vOmJhcg==", want: "Bearer tok123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got.set("")
			r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, tc.opts...)
			if err != nil {
				t.Fatal(err)
			}
			resp := doQuery(t, r, tc.client)
			if resp.StatusCode != http.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("unexpected status %d: %s", resp.StatusCode, b)
			}
			if got.get() != tc.want {
				t.Errorf("Authorization = %q, want %q", got.get(), tc.want)
			}
		})
	}
}

func TestUpstreamAuthRotation(t *testing.T) {
	var got lastAuth
	m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got.set(req.Header.Get("Authorization"))
		w.Write(okResponse)
	}))
	defer m.Close()

	file := writeSecret(t, "old")
	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithUpstreamBearerTokenFile(file))
	if err != nil {
		t.Fatal(err)
	}

	doQuery(t, r, "")
	if got.get() != "Bearer old" {
		t.Fatalf("Authorization = %q, want %q", got.get(), "Bearer old")
	}

	// Use a different size and modification time to be independent of the
	// timestamp granularity of the file system.
	if err := os.WriteFile(file, []byte("rotated-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	if err := os.Chtimes(file, future, future); err != nil {
		t.Fatal(err)
	}

	doQuery(t, r, "")
	if got.get() != "Bearer rotated-token" {
		t.Fatalf("Authorization = %q, want %q", got.get(), "Bearer rotated-token")
	}

	// A file that disappears makes the request fail instead of being sent
	// without credentials.
	got.set("")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	resp := doQuery(t, r, "Bearer client")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusBadGateway)
	}
	if got.get() != "" {
		t.Errorf("request reached the upstream with Authorization %q", got.get())
	}
}

func TestUpstreamAuthOptionErrors(t *testing.T) {
	m := newMockUpstream(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer m.Close()

	file := writeSecret(t, "x")
	empty := writeSecret(t, "\r\n")

	for name, opts := range map[string][]Option{
		"basic auth and bearer token": {WithUpstreamBasicAuth("user", file), WithUpstreamBearerTokenFile(file)},
		"username without password":   {WithUpstreamBasicAuth("user", "")},
		"password without username":   {WithUpstreamBasicAuth("", file)},
		"missing password file":       {WithUpstreamBasicAuth("user", "/does/not/exist")},
		"missing bearer token file":   {WithUpstreamBearerTokenFile("/does/not/exist")},
		"empty password file":         {WithUpstreamBasicAuth("user", empty)},
		"empty bearer token file":     {WithUpstreamBearerTokenFile(empty)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, opts...); err == nil {
				t.Error("expected an error, got nil")
			}
		})
	}
}

func TestFileSecretTrimsOnlyTrailingNewlines(t *testing.T) {
	for _, tc := range []struct{ name, content, want string }{
		{"plain", "abc", "abc"},
		{"lf", "abc\n", "abc"},
		{"crlf", "abc\r\n", "abc"},
		{"keeps surrounding spaces", "  pass word  \n", "  pass word  "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := newFileSecret(writeSecret(t, tc.content))
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.get()
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("secret = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUpstreamAuthSilences(t *testing.T) {
	const want = "Bearer tok123"
	const id = "0c4a4a4b-6a5f-4e6d-8a5b-1f2d3c4b5a69"

	var mtx sync.Mutex
	var reqs []string // "METHOD path authorization"
	m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		authz := req.Header.Get("Authorization")
		mtx.Lock()
		reqs = append(reqs, req.Method+" "+req.URL.Path+" "+authz)
		mtx.Unlock()
		if authz != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodGet {
			w.Write([]byte(`{"id":"` + id + `","status":{"state":"active"},"updatedAt":"2020-01-01T00:00:00.000Z","comment":"c","createdBy":"x","startsAt":"2020-01-01T00:00:00.000Z","endsAt":"2030-01-01T00:00:00.000Z","matchers":[{"name":"namespace","value":"test","isRegex":false,"isEqual":true}]}`))
			return
		}
		w.Write([]byte(`{}`))
	}))
	defer m.Close()

	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithUpstreamBearerTokenFile(writeSecret(t, "tok123\n")))
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodDelete, "http://example.com/api/v2/silence/"+id+"?namespace=test", nil)
	req.Header.Set("Authorization", "Bearer client")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", w.Code, w.Body.String())
	}

	mtx.Lock()
	defer mtx.Unlock()
	wantReqs := []string{
		"GET /api/v2/silence/" + id + " " + want,
		"DELETE /api/v2/silence/" + id + " " + want,
	}
	if len(reqs) != len(wantReqs) {
		t.Fatalf("upstream requests = %q, want %q", reqs, wantReqs)
	}
	for i := range wantReqs {
		if reqs[i] != wantReqs[i] {
			t.Errorf("request %d = %q, want %q", i, reqs[i], wantReqs[i])
		}
	}
}
