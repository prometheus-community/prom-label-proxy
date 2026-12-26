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
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// fileSecret reads a secret from a file and caches the content until the
// modification time or the size of the file changes, so that rotated
// credentials are picked up without restarting the proxy.
type fileSecret struct {
	path string

	mtx     sync.Mutex
	modTime time.Time
	size    int64
	value   string
}

func newFileSecret(path string) (*fileSecret, error) {
	s := &fileSecret{path: path}
	if _, err := s.get(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *fileSecret) get() (string, error) {
	fi, err := os.Stat(s.path)
	if err != nil {
		return "", fmt.Errorf("failed to stat %q: %w", s.path, err)
	}

	s.mtx.Lock()
	defer s.mtx.Unlock()

	if s.value != "" && fi.ModTime().Equal(s.modTime) && fi.Size() == s.size {
		return s.value, nil
	}

	b, err := os.ReadFile(s.path)
	if err != nil {
		return "", fmt.Errorf("failed to read %q: %w", s.path, err)
	}
	// Only drop the trailing newline that editors and tools append, so that
	// intentional spaces in a password are kept.
	v := strings.TrimRight(string(b), "\r\n")
	if v == "" {
		return "", fmt.Errorf("file %q is empty", s.path)
	}

	s.modTime, s.size, s.value = fi.ModTime(), fi.Size(), v
	return v, nil
}

// upstreamAuth sets the Authorization header on requests sent to the upstream.
type upstreamAuth struct {
	username string
	password *fileSecret
	token    *fileSecret
}

func newUpstreamAuth(o *options) (*upstreamAuth, error) {
	basic := o.upstreamBasicAuthUsername != "" || o.upstreamBasicAuthPasswordFile != ""
	bearer := o.upstreamBearerTokenFile != ""

	switch {
	case !basic && !bearer:
		return nil, nil
	case basic && bearer:
		return nil, errors.New("upstream basic auth and upstream bearer token are mutually exclusive")
	case basic && (o.upstreamBasicAuthUsername == "" || o.upstreamBasicAuthPasswordFile == ""):
		return nil, errors.New("both the upstream basic auth username and password file must be provided")
	}

	a := &upstreamAuth{username: o.upstreamBasicAuthUsername}
	var err error
	if basic {
		a.password, err = newFileSecret(o.upstreamBasicAuthPasswordFile)
		if err != nil {
			return nil, fmt.Errorf("upstream basic auth password: %w", err)
		}
		return a, nil
	}
	a.token, err = newFileSecret(o.upstreamBearerTokenFile)
	if err != nil {
		return nil, fmt.Errorf("upstream bearer token: %w", err)
	}
	return a, nil
}

// authRoundTripper replaces any Authorization header of the incoming request
// with the configured upstream credentials.
type authRoundTripper struct {
	auth *upstreamAuth
	next http.RoundTripper
}

func (rt *authRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Del("Authorization")

	if rt.auth.token != nil {
		token, err := rt.auth.token.get()
		if err != nil {
			return nil, fmt.Errorf("upstream bearer token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	} else {
		password, err := rt.auth.password.get()
		if err != nil {
			return nil, fmt.Errorf("upstream basic auth password: %w", err)
		}
		req.SetBasicAuth(rt.auth.username, password)
	}

	return rt.next.RoundTrip(req)
}
