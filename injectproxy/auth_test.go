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
	var got string
	m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got = req.Header.Get("Authorization")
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
			got = ""
			r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, tc.opts...)
			if err != nil {
				t.Fatal(err)
			}
			resp := doQuery(t, r, tc.client)
			if resp.StatusCode != http.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("unexpected status %d: %s", resp.StatusCode, b)
			}
			if got != tc.want {
				t.Errorf("Authorization = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUpstreamAuthRotation(t *testing.T) {
	var got string
	m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got = req.Header.Get("Authorization")
		w.Write(okResponse)
	}))
	defer m.Close()

	file := writeSecret(t, "old")
	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithUpstreamBearerTokenFile(file))
	if err != nil {
		t.Fatal(err)
	}

	doQuery(t, r, "")
	if got != "Bearer old" {
		t.Fatalf("Authorization = %q, want %q", got, "Bearer old")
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
	if got != "Bearer rotated-token" {
		t.Fatalf("Authorization = %q, want %q", got, "Bearer rotated-token")
	}

	// A file that disappears makes the request fail instead of being sent
	// without credentials.
	got = ""
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	resp := doQuery(t, r, "Bearer client")
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusBadGateway)
	}
	if got != "" {
		t.Errorf("request reached the upstream with Authorization %q", got)
	}
}

func TestUpstreamAuthOptionErrors(t *testing.T) {
	m := newMockUpstream(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer m.Close()

	file := writeSecret(t, "x")
	empty := writeSecret(t, " \n")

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
