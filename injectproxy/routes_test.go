// Copyright 2020 The Prometheus Authors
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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

var okResponse = []byte(`ok`)

func TestHTTPTimeout(t *testing.T) {
	done := make(chan struct{})
	m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		<-done
	}))
	t.Cleanup(func() {
		close(done)
		m.Close()
	})

	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithHTTPTimeout(time.Microsecond))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "http://prometheus.example.com/api/v1/query?namespace=default&query=up", nil)
	r.ServeHTTP(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected status code %d, got %d", http.StatusServiceUnavailable, resp.StatusCode)
	}
}

func checkParameterAbsent(param string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		kvs, err := url.ParseQuery(req.URL.RawQuery)
		if err != nil {
			prometheusAPIError(w, req, fmt.Sprintf("unexpected error: %v", err), http.StatusInternalServerError)
			return
		}

		if len(kvs[param]) != 0 {
			prometheusAPIError(w, req, fmt.Sprintf("unexpected parameter %q", param), http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, req)
	})
}

func checkFormParameterAbsent(param string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		err := req.ParseForm()
		if err != nil {
			prometheusAPIError(w, req, fmt.Sprintf("unexpected error: %v", err), http.StatusInternalServerError)
			return
		}
		kvs := req.Form
		if len(kvs[param]) != 0 {
			prometheusAPIError(w, req, fmt.Sprintf("unexpected Form parameter %q", param), http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, req)
	})
}

// checkQueryHandler verifies that the request form contains the given parameter key/values.
func checkQueryHandler(body, key string, values ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		kvs, err := url.ParseQuery(req.URL.RawQuery)
		if err != nil {
			prometheusAPIError(w, req, fmt.Sprintf("unexpected error: %v", err), http.StatusInternalServerError)
			return
		}

		// Verify that the client provides the parameter only once.
		if len(kvs[key]) != len(values) {
			prometheusAPIError(w, req, fmt.Sprintf("expected %d values of parameter %q, got %d", len(values), key, len(kvs[key])), http.StatusInternalServerError)
			return
		}

		sort.Strings(values)
		sort.Strings(kvs[key])
		for i := range values {
			if kvs[key][i] != values[i] {
				prometheusAPIError(w, req, fmt.Sprintf("expected parameter %q with value %q, got %q", key, values[i], kvs[key][i]), http.StatusInternalServerError)
				return
			}
		}

		buf, err := io.ReadAll(req.Body)
		if err != nil {
			prometheusAPIError(w, req, "failed to read body", http.StatusInternalServerError)
			return
		}

		if string(buf) != body {
			prometheusAPIError(w, req, fmt.Sprintf("expected body %q, got %q", body, string(buf)), http.StatusInternalServerError)
			return
		}

		w.Write(okResponse)
		<-time.After(100)
	})
}

// checkFormHandler verifies that the request Form contains the given parameter key/values.
func checkFormHandler(key string, values ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		err := req.ParseForm()
		if err != nil {
			prometheusAPIError(w, req, fmt.Sprintf("unexpected error: %v", err), http.StatusInternalServerError)
			return
		}
		kvs := req.PostForm
		// Verify that the client provides the parameter only once.
		if len(kvs[key]) != len(values) {
			prometheusAPIError(w, req, fmt.Sprintf("expected %d values of parameter %q, got %d", len(values), key, len(kvs[key])), http.StatusInternalServerError)
			return
		}
		sort.Strings(values)
		sort.Strings(kvs[key])
		for i := range values {
			if kvs[key][i] != values[i] {
				prometheusAPIError(w, req, fmt.Sprintf("expected parameter %q with value %q, got %q", key, values[i], kvs[key][i]), http.StatusInternalServerError)
				return
			}
		}
		w.Write(okResponse)
		<-time.After(100)
	})
}

// mockUpstream simulates an upstream HTTP server. It runs on localhost.
type mockUpstream struct {
	h   http.Handler
	srv *httptest.Server
	url *url.URL
}

func newMockUpstream(h http.Handler) *mockUpstream {
	m := mockUpstream{h: h}

	m.srv = httptest.NewServer(&m)

	u, err := url.Parse(m.srv.URL)
	if err != nil {
		panic(err)
	}
	m.url = u

	return &m
}

func (m *mockUpstream) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	m.h.ServeHTTP(w, req)
}

func (m *mockUpstream) Close() {
	m.srv.Close()
}

const proxyLabel = "namespace"

func TestWithPassthroughPaths(t *testing.T) {
	m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { w.Write(okResponse) }))
	defer m.Close()

	t.Run("invalid passthrough options", func(t *testing.T) {
		// Duplicated /api.
		_, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "/api1"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// Wrong format, params in path.
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1?args=1", "/api1"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// / is not allowed.
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/", "/api2/something", "/api1"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// "" is not allowed.
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "", "/api3"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// Duplication with existing enforced path is not allowed.
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "/federate", "/api3"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// Duplication with existing enforced path is not allowed.
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "/federate/", "/api3"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// Duplication with existing enforced path is not allowed.
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "/federate/some", "/api3"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// api4 is not valid URL path (does not start with /)
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "api4", "/api3"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// api4/ is not valid URL path (does not start with /)
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "api4/", "/api3"}))
		if err == nil {
			t.Fatal("expected error")
		}
		// api4/something is not valid URL path (does not start with /)
		_, err = NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "api4/something", "/api3"}))
		if err == nil {
			t.Fatal("expected error")
		}
	})
	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithPassthroughPaths([]string{"/api1", "/api2/something", "/graph/"}))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, tcase := range []struct {
		url     string
		method  string
		expCode int
	}{
		{
			url: "http://prometheus.example.com/graph?namespace=ns1", method: http.MethodGet,
			expCode: http.StatusOK,
		},
		{
			url: "http://prometheus.example.com/graph", method: http.MethodPost,
			expCode: http.StatusOK,
		},
		{
			url: "http://prometheus.example.com/graph2", method: http.MethodPost,
			expCode: http.StatusNotFound,
		},
		{
			url: "http://prometheus.example.com/api/v2/silence", method: http.MethodGet,
			expCode: http.StatusBadRequest, // Missing label to inject.
		},
		{
			url: "http://prometheus.example.com/api1?yolo=ns1", method: http.MethodGet,
			expCode: http.StatusOK,
		},
		{
			url: "http://prometheus.example.com/api2/something", method: http.MethodGet,
			expCode: http.StatusOK,
		},
	} {
		t.Run(tcase.url, func(t *testing.T) {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(tcase.method, tcase.url, nil))
			resp := w.Result()
			if resp.StatusCode != tcase.expCode {
				b, err := io.ReadAll(resp.Body)
				fmt.Println(string(b), err)
				t.Fatalf("expected status code %v, got %d", tcase.expCode, resp.StatusCode)
			}
		})
	}
}

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		labelv  []string
		matches []string
		opts    []Option

		expCode  int
		expMatch []string
		expBody  []byte
	}{
		{
			// No "namespace" parameter returns an error.
			expCode: http.StatusBadRequest,
		},
		{
			// No "match" parameter.
			labelv:   []string{"default"},
			expCode:  http.StatusOK,
			expMatch: []string{`{namespace="default"}`},
			expBody:  okResponse,
		},
		{
			// Single "match" parameters.
			labelv:   []string{"default"},
			matches:  []string{`{job="prometheus",__name__=~"job:.*"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",__name__=~"job:.*",namespace="default"}`},
			expBody:  okResponse,
		},
		{
			// Single "match" parameters with multiple label values.
			labelv:   []string{"default", "something"},
			matches:  []string{`{job="prometheus",__name__=~"job:.*"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",__name__=~"job:.*",namespace=~"default|something"}`},
			expBody:  okResponse,
		},
		{
			// Check that label values are correctly escaped.
			labelv:   []string{"default", "some|thing"},
			matches:  []string{`{job="prometheus",__name__=~"job:.*"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",__name__=~"job:.*",namespace=~"default|some\\|thing"}`},
			expBody:  okResponse,
		},
		{
			// Single "match" parameters with label dup name.
			labelv:   []string{"default"},
			matches:  []string{`{job="prometheus",__name__=~"job:.*",namespace="default"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",__name__=~"job:.*",namespace="default",namespace="default"}`},
			expBody:  okResponse,
		},
		{
			// Many "match" parameters.
			labelv:   []string{"default"},
			matches:  []string{`{job="prometheus"}`, `{__name__=~"job:.*"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",namespace="default"}`, `{__name__=~"job:.*",namespace="default"}`},
			expBody:  okResponse,
		},
		{
			// Many "match" parameters with multiple label values.
			labelv: []string{"default", "something"},
			matches: []string{
				`{job="prometheus"}`,
				`{__name__=~"job:.*"}`,
				`{namespace="something"}`,
			},
			expCode: http.StatusOK,
			expMatch: []string{
				`{job="prometheus",namespace=~"default|something"}`,
				`{__name__=~"job:.*",namespace=~"default|something"}`,
				`{namespace="something",namespace=~"default|something"}`,
			},
			expBody: okResponse,
		},
		{
			// Many "match" parameters with a single regex value.
			labelv: []string{".+-monitoring"},
			matches: []string{
				`{job="prometheus"}`,
				`{__name__=~"job:.*"}`,
				`{namespace="something"}`,
			},
			opts: []Option{WithRegexMatch()},

			expCode: http.StatusOK,
			expMatch: []string{
				`{job="prometheus",namespace=~".+-monitoring"}`,
				`{__name__=~"job:.*",namespace=~".+-monitoring"}`,
				`{namespace="something",namespace=~".+-monitoring"}`,
			},
			expBody: okResponse,
		},
		{
			// A single "match" parameter with multiple regex values.
			labelv: []string{"default", "something"},
			matches: []string{
				`{job="prometheus"}`,
			},
			opts:    []Option{WithRegexMatch()},
			expCode: http.StatusBadRequest,
		},
		{
			// A single "match" parameter with a regex value matching the empty string.
			labelv: []string{".*"},
			matches: []string{
				`{job="prometheus"}`,
			},
			opts:    []Option{WithRegexMatch()},
			expCode: http.StatusBadRequest,
		},
	} {
		for _, u := range []string{
			"http://prometheus.example.com/federate",
			"http://prometheus.example.com/api/v1/labels",
			"http://prometheus.example.com/api/v1/label/some_label/values",
		} {
			t.Run(fmt.Sprintf("%s?match[]=%s", u, strings.Join(tc.matches, "&")), func(t *testing.T) {
				m := newMockUpstream(
					checkParameterAbsent(
						proxyLabel,
						checkQueryHandler("", matchersParam, tc.expMatch...),
					),
				)
				defer m.Close()

				r, err := NewRoutes(
					m.url,
					proxyLabel,
					HTTPFormEnforcer{ParameterName: proxyLabel},
					append([]Option{WithEnabledLabelsAPI()}, tc.opts...)...,
				)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				u, err := url.Parse(u)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				q := u.Query()
				for _, m := range tc.matches {
					q.Add(matchersParam, m)
				}
				for _, lv := range tc.labelv {
					q.Add(proxyLabel, lv)
				}
				u.RawQuery = q.Encode()

				w := httptest.NewRecorder()
				req := httptest.NewRequest("GET", u.String(), nil)
				r.ServeHTTP(w, req)

				resp := w.Result()
				body, _ := io.ReadAll(resp.Body)
				defer resp.Body.Close()

				if resp.StatusCode != tc.expCode {
					t.Logf("expected status code %d, got %d", tc.expCode, resp.StatusCode)
					t.Logf("%s", string(body))
					t.FailNow()
				}

				if resp.StatusCode != http.StatusOK {
					return
				}

				if string(body) != string(tc.expBody) {
					t.Fatalf("expected body %q, got %q", string(tc.expBody), string(body))
				}
			})
		}
	}
}

func TestMatchWithPost(t *testing.T) {
	for _, tc := range []struct {
		labelv  []string
		matches []string

		expCode  int
		expMatch []string
		expBody  []byte
	}{
		{
			// No "namespace" parameter returns an error.
			expCode: http.StatusBadRequest,
		},
		{
			// No "match" parameter.
			labelv:   []string{"default"},
			expCode:  http.StatusOK,
			expMatch: []string{`{namespace="default"}`},
			expBody:  okResponse,
		},
		{
			// Single "match" parameters.
			labelv:   []string{"default"},
			matches:  []string{`{job="prometheus",__name__=~"job:.*"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",__name__=~"job:.*",namespace="default"}`},
			expBody:  okResponse,
		},
		{
			// Single "match" parameters with multiple label values.
			labelv:   []string{"default", "something"},
			matches:  []string{`{job="prometheus",__name__=~"job:.*"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",__name__=~"job:.*",namespace=~"default|something"}`},
			expBody:  okResponse,
		},
		{
			// Check that label values are correctly escaped.
			labelv:   []string{"default", "some|thing"},
			matches:  []string{`{job="prometheus",__name__=~"job:.*"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",__name__=~"job:.*",namespace=~"default|some\\|thing"}`},
			expBody:  okResponse,
		},
		{
			// Single "match" parameters with label dup name.
			labelv:   []string{"default"},
			matches:  []string{`{job="prometheus",__name__=~"job:.*",namespace="default"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",__name__=~"job:.*",namespace="default",namespace="default"}`},
			expBody:  okResponse,
		},
		{
			// Many "match" parameters.
			labelv:   []string{"default"},
			matches:  []string{`{job="prometheus"}`, `{__name__=~"job:.*"}`},
			expCode:  http.StatusOK,
			expMatch: []string{`{job="prometheus",namespace="default"}`, `{__name__=~"job:.*",namespace="default"}`},
			expBody:  okResponse,
		},
		{
			// Many "match" parameters with multiple label values.
			labelv: []string{"default", "something"},
			matches: []string{
				`{job="prometheus"}`,
				`{__name__=~"job:.*"}`,
				`{namespace="something"}`,
			},
			expCode: http.StatusOK,
			expMatch: []string{
				`{job="prometheus",namespace=~"default|something"}`,
				`{__name__=~"job:.*",namespace=~"default|something"}`,
				`{namespace="something",namespace=~"default|something"}`,
			},
			expBody: okResponse,
		},
	} {
		for _, u := range []string{
			"http://prometheus.example.com/api/v1/labels",
		} {
			t.Run(fmt.Sprintf("%s?match[]=%s", u, strings.Join(tc.matches, "&")), func(t *testing.T) {
				m := newMockUpstream(
					checkFormParameterAbsent(
						proxyLabel,
						checkFormHandler(matchersParam, tc.expMatch...),
					),
				)
				defer m.Close()
				r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithEnabledLabelsAPI())
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				u, err := url.Parse(u)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				q := url.Values{}
				for _, m := range tc.matches {
					q.Add(matchersParam, m)
				}
				for _, lv := range tc.labelv {
					q.Add(proxyLabel, lv)
				}

				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, u.String(), strings.NewReader(q.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.ServeHTTP(w, req)

				resp := w.Result()
				body, _ := io.ReadAll(resp.Body)
				defer resp.Body.Close()

				if resp.StatusCode != tc.expCode {
					t.Logf("expected status code %d, got %d", tc.expCode, resp.StatusCode)
					t.Logf("%s", string(body))
					t.FailNow()
				}
				if resp.StatusCode != http.StatusOK {
					return
				}

				if string(body) != string(tc.expBody) {
					t.Fatalf("expected body %q, got %q", string(tc.expBody), string(body))
				}
			})
		}
	}
}

func TestSeries(t *testing.T) {
	for _, tc := range []struct {
		name        string
		labelv      []string
		promQuery   string
		expResponse []byte
		expCode     int
		expMatch    []string
		expBody     []byte
	}{
		{
			name:    `No "namespace" parameter returns an error`,
			expCode: http.StatusBadRequest,
		},
		{
			name:    `No "namespace" parameter returns an error for POSTs`,
			expCode: http.StatusBadRequest,
		},
		{
			name:        `No "match[]" parameter returns 200 with empty body`,
			labelv:      []string{"default"},
			expMatch:    []string{`{namespace="default"}`},
			expResponse: okResponse,
			expCode:     http.StatusOK,
		},
		{
			name:        `No "match[]" parameter returns 200 with empty body for POSTs`,
			labelv:      []string{"default"},
			expMatch:    []string{`{namespace="default"}`},
			expResponse: okResponse,
			expCode:     http.StatusOK,
		},
		{
			name:        `Series`,
			labelv:      []string{"default"},
			promQuery:   "up",
			expCode:     http.StatusOK,
			expMatch:    []string{`{__name__="up",namespace="default"}`},
			expResponse: okResponse,
		},
		{
			name:        `Series with multiple label values`,
			labelv:      []string{"default", "something"},
			promQuery:   "up",
			expCode:     http.StatusOK,
			expMatch:    []string{`{__name__="up",namespace=~"default|something"}`},
			expResponse: okResponse,
		},
		{
			name:        `Series: check that label values are correctly escaped`,
			labelv:      []string{"default", "some|thing"},
			promQuery:   "up",
			expCode:     http.StatusOK,
			expMatch:    []string{`{__name__="up",namespace=~"default|some\\|thing"}`},
			expResponse: okResponse,
		},
		{
			name:        `Series with multiple labels`,
			labelv:      []string{"default"},
			promQuery:   `up{instance="localhost:9090"}`,
			expCode:     http.StatusOK,
			expMatch:    []string{`{instance="localhost:9090",__name__="up",namespace="default"}`},
			expResponse: okResponse,
		},
		{
			name:        `Series with multiple label values and existing matcher`,
			labelv:      []string{"default", "something"},
			promQuery:   `up{instance="localhost:9090",namespace="something"}`,
			expCode:     http.StatusOK,
			expMatch:    []string{`{instance="localhost:9090",namespace="something",__name__="up",namespace=~"default|something"}`},
			expResponse: okResponse,
		},
	} {
		for _, endpoint := range []string{"series"} {
			t.Run(endpoint+"/"+strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
				m := newMockUpstream(
					checkParameterAbsent(
						proxyLabel,
						checkQueryHandler("", matchersParam, tc.expMatch...),
					),
				)
				defer m.Close()

				r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				u, err := url.Parse("http://prometheus.example.com/api/v1/" + endpoint)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				q := u.Query()
				if tc.promQuery != "" {
					q.Add(matchersParam, tc.promQuery)
				}
				for _, lv := range tc.labelv {
					q.Add(proxyLabel, lv)
				}
				u.RawQuery = q.Encode()

				w := httptest.NewRecorder()
				req := httptest.NewRequest("GET", u.String(), nil)
				r.ServeHTTP(w, req)

				resp := w.Result()

				body, err := io.ReadAll(resp.Body)

				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				defer resp.Body.Close()

				if resp.StatusCode != tc.expCode {
					t.Logf("expected status code %d, got %d", tc.expCode, resp.StatusCode)
					t.Logf("%s", string(body))
					t.FailNow()
				}
				if resp.StatusCode != http.StatusOK {
					return
				}
				if string(body) != string(tc.expResponse) {
					t.Fatalf("expected response body %q, got %q", string(tc.expResponse), string(body))
				}
			})
		}
	}
}

func TestSeriesWithPost(t *testing.T) {
	for _, tc := range []struct {
		name          string
		labelv        []string
		promQueryBody string
		expResponse   []byte
		method        string
		expCode       int
		expMatch      []string
		expBody       []byte
	}{
		{
			name:    `No "namespace" parameter returns an error`,
			expCode: http.StatusBadRequest,
		},
		{
			name:    `No "namespace" parameter returns an error for POSTs`,
			expCode: http.StatusBadRequest,
			method:  http.MethodPost,
		},
		{
			name:        `No "match[]" parameter returns 200 with empty body`,
			labelv:      []string{"default"},
			method:      http.MethodPost,
			expMatch:    []string{`{namespace="default"}`},
			expResponse: okResponse,
			expCode:     http.StatusOK,
		},
		{
			name:        `No "match[]" parameter returns 200 with empty body for POSTs`,
			method:      http.MethodPost,
			labelv:      []string{"default"},
			expMatch:    []string{`{namespace="default"}`},
			expResponse: okResponse,
			expCode:     http.StatusOK,
		},
		{
			name:          `Series POST`,
			labelv:        []string{"default"},
			promQueryBody: "up",
			method:        http.MethodPost,
			expCode:       http.StatusOK,
			expMatch:      []string{`{__name__="up",namespace="default"}`},
			expResponse:   okResponse,
		},
		{
			name:          `Series POST with multiple label values`,
			labelv:        []string{"default", "something"},
			promQueryBody: "up",
			method:        http.MethodPost,
			expCode:       http.StatusOK,
			expMatch:      []string{`{__name__="up",namespace=~"default|something"}`},
			expResponse:   okResponse,
		},
		{
			name:          `Series POST: check that label values are correctly escaped`,
			labelv:        []string{"default", "some|thing"},
			promQueryBody: "up",
			method:        http.MethodPost,
			expCode:       http.StatusOK,
			expMatch:      []string{`{__name__="up",namespace=~"default|some\\|thing"}`},
			expResponse:   okResponse,
		},
		{
			name:          `Series with labels POST`,
			labelv:        []string{"default"},
			promQueryBody: `up{instance="localhost:9090"}`,
			method:        http.MethodPost,
			expCode:       http.StatusOK,
			expMatch:      []string{`{instance="localhost:9090",__name__="up",namespace="default"}`},
			expResponse:   okResponse,
		},
		{
			name:          `Series POST with multiple label values and existing matcher`,
			labelv:        []string{"default", "something"},
			promQueryBody: `up{instance="localhost:9090",namespace="something"}`,
			method:        http.MethodPost,
			expCode:       http.StatusOK,
			expMatch:      []string{`{instance="localhost:9090",namespace="something",__name__="up",namespace=~"default|something"}`},
			expResponse:   okResponse,
		},
		{
			name:          `Series POST with an invalid matcher returns an error`,
			labelv:        []string{"default"},
			promQueryBody: `up{instance=`,
			method:        http.MethodPost,
			expCode:       http.StatusBadRequest,
		},
	} {
		for _, endpoint := range []string{"series"} {
			t.Run(endpoint+"/"+strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
				m := newMockUpstream(
					checkParameterAbsent(
						proxyLabel,
						checkFormHandler(matchersParam, tc.expMatch...),
					),
				)
				defer m.Close()

				r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				u, err := url.Parse("http://prometheus.example.com/api/v1/" + endpoint)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				q := u.Query()
				for _, lv := range tc.labelv {
					q.Add(proxyLabel, lv)
				}
				u.RawQuery = q.Encode()

				var b io.Reader = nil
				if tc.promQueryBody != "" {
					b = strings.NewReader(url.Values(map[string][]string{"match[]": {tc.promQueryBody}}).Encode())
				}
				w := httptest.NewRecorder()
				req := httptest.NewRequest(tc.method, u.String(), b)
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.ServeHTTP(w, req)

				resp := w.Result()

				body, err := io.ReadAll(resp.Body)

				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				defer resp.Body.Close()

				if resp.StatusCode != tc.expCode {
					t.Logf("expected status code %d, got %d", tc.expCode, resp.StatusCode)
					t.Logf("%s", string(body))
					t.FailNow()
				}
				if resp.StatusCode != http.StatusOK {
					return
				}
				if string(body) != string(tc.expResponse) {
					t.Fatalf("expected response body %q, got %q", string(tc.expResponse), string(body))
				}
			})
		}
	}
}

func TestQuery(t *testing.T) {
	for _, tc := range []struct {
		name           string
		labelv         []string
		headers        http.Header
		headerName     string
		queryParam     string
		staticLabelVal []string
		promQuery      string
		promQueryBody  string
		method         string

		expCode              int
		expPromQuery         string
		expPromQueryBody     string
		expResponse          []byte
		errorOnReplace       bool
		regexMatch           bool
		headerUsesListSyntax bool
	}{
		{
			name:    `No "namespace" parameter returns an error`,
			expCode: http.StatusBadRequest,
		},
		{
			name:    `No "namespace" parameter returns an error for POSTs`,
			expCode: http.StatusBadRequest,
			method:  http.MethodPost,
		},
		{
			labelv:  []string{"default", ""},
			name:    `One of the "namespace" parameters empty and no "query" returns 400`,
			expCode: http.StatusBadRequest,
		},
		{
			labelv:  []string{"default", ""},
			name:    `One of the "namespace" parameters empty and no "query" returns 400 for POSTs`,
			expCode: http.StatusBadRequest,
			method:  http.MethodPost,
		},
		{
			name:    `No "query" parameter returns 400`,
			labelv:  []string{"default"},
			expCode: http.StatusBadRequest,
		},
		{
			name:    `No "query" parameter returns 400 for POSTs`,
			labelv:  []string{"default"},
			expCode: http.StatusBadRequest,
			method:  http.MethodPost,
		},
		{
			name:         `Query without a vector selector`,
			labelv:       []string{"default"},
			promQuery:    "up",
			expCode:      http.StatusOK,
			expPromQuery: `up{namespace="default"}`,
			expResponse:  okResponse,
		},
		{
			name:         `Query: check that label values are correctly escaped`,
			labelv:       []string{"de|fault", "something"},
			promQuery:    "up",
			expCode:      http.StatusOK,
			expPromQuery: `up{namespace=~"de\\|fault|something"}`,
			expResponse:  okResponse,
		},
		{
			name:         `Query: check that label values are not escaped for single label values`,
			labelv:       []string{"de|fault"},
			promQuery:    "up",
			expCode:      http.StatusOK,
			expPromQuery: `up{namespace="de|fault"}`,
			expResponse:  okResponse,
		},
		{
			name:         `Query without a vector selector with multiple label values`,
			labelv:       []string{"default", "second"},
			promQuery:    "up",
			expCode:      http.StatusOK,
			expPromQuery: `up{namespace=~"default|second"}`,
			expResponse:  okResponse,
		},
		{
			name:             `Query without a vector selector in POST body`,
			labelv:           []string{"default"},
			promQueryBody:    "up",
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQueryBody: `up{namespace="default"}`,
			expResponse:      okResponse,
		},
		{
			name:             `Query without a vector selector in POST body with multiple label values`,
			labelv:           []string{"default", "second"},
			promQueryBody:    "up",
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQueryBody: `up{namespace=~"default|second"}`,
			expResponse:      okResponse,
		},
		{
			name:             `Tricky: Query without a vector selector in GET body (yes, that's possible)'`,
			labelv:           []string{"default"},
			promQueryBody:    "up",
			method:           http.MethodGet,
			expCode:          http.StatusBadRequest, // Form does not parse the body for GET, so no query is found.
			expPromQueryBody: ``,                    // We should finish request without forwarding. Form should not parse this value for GET.
		},
		{
			name:             `Query without a vector selector in POST body or query`,
			labelv:           []string{"default"},
			promQuery:        "up",
			promQueryBody:    "up",
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQuery:     `up{namespace="default"}`,
			expPromQueryBody: `up{namespace="default"}`,
			expResponse:      okResponse,
		},
		{
			name:             `Query without a vector selector in POST body or query with multiple label values`,
			labelv:           []string{"default", "second"},
			promQuery:        "up",
			promQueryBody:    "up",
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQuery:     `up{namespace=~"default|second"}`,
			expPromQueryBody: `up{namespace=~"default|second"}`,
			expResponse:      okResponse,
		},
		{
			name:             `Query without a vector selector in POST body or query different`,
			labelv:           []string{"default"},
			promQuery:        "up",
			promQueryBody:    "foo",
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQuery:     `up{namespace="default"}`,
			expPromQueryBody: `foo{namespace="default"}`,
			expResponse:      okResponse,
		},
		{
			name:             `Query without a vector selector in POST body or query different with multiple label values`,
			labelv:           []string{"default", "second"},
			promQuery:        "up",
			promQueryBody:    "foo",
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQuery:     `up{namespace=~"default|second"}`,
			expPromQueryBody: `foo{namespace=~"default|second"}`,
			expResponse:      okResponse,
		},
		{
			name:         `Query with a vector selector`,
			labelv:       []string{"default"},
			promQuery:    `up{namespace="other"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{namespace="default"}`,
			expResponse:  okResponse,
		},
		{
			name:         `Query with a vector selector with multiple label values`,
			labelv:       []string{"default", "second"},
			promQuery:    `up{namespace="second"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{namespace="second",namespace=~"default|second"}`,
			expResponse:  okResponse,
		},
		{
			name:         `Query with a vector selector with empty label values`,
			labelv:       []string{"default", ""},
			promQuery:    `up{namespace="other"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{namespace="default"}`,
			expResponse:  okResponse,
		},
		{
			name:             `Query with a vector selector in POST body`,
			labelv:           []string{"default"},
			promQueryBody:    `up{namespace="other"}`,
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQueryBody: `up{namespace="default"}`,
			expResponse:      okResponse,
		},
		{
			name:             `Query with a vector selector in POST body with multiple label values`,
			labelv:           []string{"default", "second"},
			promQueryBody:    `up{namespace="second"}`,
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQueryBody: `up{namespace="second",namespace=~"default|second"}`,
			expResponse:      okResponse,
		},
		{
			name:           `Query with a vector selector and errorOnReplace`,
			labelv:         []string{"default"},
			promQuery:      `up{namespace="other"}`,
			errorOnReplace: true,
			expCode:        http.StatusBadRequest,
			expResponse:    nil,
		},
		{
			name:           `Query with a vector selector, multiple values and errorOnReplace`,
			labelv:         []string{"default", "default2"},
			promQuery:      `up{namespace="other"}`,
			errorOnReplace: true,
			expCode:        http.StatusBadRequest,
			expResponse:    nil,
		},
		{
			name:           `Query with a vector selector in POST body and errorOnReplace`,
			labelv:         []string{"default"},
			promQueryBody:  `up{namespace="other"}`,
			method:         http.MethodPost,
			errorOnReplace: true,
			expCode:        http.StatusBadRequest,
			expResponse:    nil,
		},
		{
			name:         `Query with a scalar`,
			labelv:       []string{"default"},
			promQuery:    "1",
			expCode:      http.StatusOK,
			expPromQuery: `1`,
			expResponse:  okResponse,
		},
		{
			name:             `Query with a scalar in POST body`,
			labelv:           []string{"default"},
			promQueryBody:    "1",
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQueryBody: `1`,
			expResponse:      okResponse,
		},
		{
			name:         `Query with a function`,
			labelv:       []string{"default"},
			promQuery:    "time()",
			expCode:      http.StatusOK,
			expPromQuery: `time()`,
			expResponse:  okResponse,
		},
		{
			name:             `Query with a function in POST body`,
			labelv:           []string{"default"},
			promQueryBody:    "time()",
			method:           http.MethodPost,
			expCode:          http.StatusOK,
			expPromQueryBody: `time()`,
			expResponse:      okResponse,
		},
		{
			name:      `An invalid expression returns 400 with error response`,
			labelv:    []string{"default"},
			promQuery: "up +",
			expCode:   http.StatusBadRequest,
		},
		{
			name:          `An invalid expression in POST body returns 400 with error response`,
			labelv:        []string{"default"},
			promQueryBody: "up +",
			method:        http.MethodPost,
			expCode:       http.StatusBadRequest,
		},
		{
			name:         `Binary expression`,
			labelv:       []string{"default"},
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="other"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace="default"} + foo{namespace="default"}`,
			expResponse:  okResponse,
		},
		{
			name:         `Binary expression with multiple label values`,
			labelv:       []string{"default", "second"},
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="second"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace=~"default|second"} + foo{namespace="second",namespace=~"default|second"}`,
			expResponse:  okResponse,
		},
		{
			name:           `Static label value`,
			staticLabelVal: []string{"default"},
			promQuery:      `up{instance="localhost:9090"} + foo{namespace="default"}`,
			expCode:        http.StatusOK,
			expPromQuery:   `up{instance="localhost:9090",namespace="default"} + foo{namespace="default"}`,
			expResponse:    okResponse,
		},
		{
			name:           `Multiple static label values`,
			staticLabelVal: []string{"default", "second"},
			promQuery:      `up{instance="localhost:9090"} + foo{namespace="second"}`,
			expCode:        http.StatusOK,
			expPromQuery:   `up{instance="localhost:9090",namespace=~"default|second"} + foo{namespace="second",namespace=~"default|second"}`,
			expResponse:    okResponse,
		},
		{
			name:         `HTTP header label value`,
			headers:      http.Header{"namespace": []string{"default"}},
			headerName:   "namespace",
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="other"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace="default"} + foo{namespace="default"}`,
			expResponse:  okResponse,
		},
		{
			name:         `multiple HTTP header label values`,
			headers:      http.Header{"namespace": []string{"default", "second"}},
			headerName:   "namespace",
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="second"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace=~"default|second"} + foo{namespace="second",namespace=~"default|second"}`,
			expResponse:  okResponse,
		},
		{
			name:         `HTTP header label with comma-separated values and list parsing disabled`,
			headers:      http.Header{"namespace": []string{"default, second", "third"}},
			headerName:   "namespace",
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="second"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace=~"default, second|third"} + foo{namespace="second",namespace=~"default, second|third"}`,
			expResponse:  okResponse,

			headerUsesListSyntax: false,
		},
		{
			name:         `HTTP header label with comma-separated values and list parsing enabled`,
			headers:      http.Header{"namespace": []string{"default, second", "third"}},
			headerName:   "namespace",
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="second"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace=~"default|second|third"} + foo{namespace="second",namespace=~"default|second|third"}`,
			expResponse:  okResponse,

			headerUsesListSyntax: true,
		},
		{
			name:         `multiple HTTP header with empty label value`,
			headers:      http.Header{"namespace": []string{"default", ""}},
			headerName:   "namespace",
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="other"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace="default"} + foo{namespace="default"}`,
			expResponse:  okResponse,
		},
		{
			name:         `query param label value`,
			queryParam:   "namespace2",
			labelv:       []string{"default"},
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="other"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace="default"} + foo{namespace="default"}`,
			expResponse:  okResponse,
		},
		{
			name:         `HTTP header as regexp`,
			headers:      http.Header{"namespace": []string{"tenant1-.*"}},
			headerName:   "namespace",
			regexMatch:   true,
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="other"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace=~"tenant1-.*"} + foo{namespace="other",namespace=~"tenant1-.*"}`,
			expResponse:  okResponse,
		},
		{
			name:         `query param as regexp`,
			queryParam:   "namespace",
			labelv:       []string{"tenant1-.*"},
			regexMatch:   true,
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="other"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace=~"tenant1-.*"} + foo{namespace="other",namespace=~"tenant1-.*"}`,
			expResponse:  okResponse,
		},
		{
			name:         `HTTP header as regexp with same regexp in query`,
			headers:      http.Header{"namespace": []string{"tenant1-.*"}},
			headerName:   "namespace",
			regexMatch:   true,
			promQuery:    `up{instance="localhost:9090"} + foo{namespace="tenant1-.*"}`,
			expCode:      http.StatusOK,
			expPromQuery: `up{instance="localhost:9090",namespace=~"tenant1-.*"} + foo{namespace="tenant1-.*",namespace=~"tenant1-.*"}`,
			expResponse:  okResponse,
		},
		{
			name:       `HTTP header with invalid regexp with same regexp in query`,
			headers:    http.Header{"namespace": []string{"tenant1-(.*"}},
			headerName: "namespace",
			regexMatch: true,
			promQuery:  `up{instance="localhost:9090"} + foo{namespace="tenant1-.*"}`,
			expCode:    http.StatusBadRequest,
		},
		{
			name:       `Multiple regexp HTTP headers is invalid`,
			headers:    http.Header{"namespace": []string{"tenant1", "tenant2"}},
			headerName: "namespace",
			regexMatch: true,
			promQuery:  `up{instance="localhost:9090"} + foo{namespace="tenant1-.*"}`,
			expCode:    http.StatusBadRequest,
		},
		{
			name:       `Regex should not match empty string`,
			headers:    http.Header{"namespace": []string{".*"}},
			headerName: "namespace",
			regexMatch: true,
			promQuery:  `up{instance="localhost:9090"} + foo{namespace="tenant1-.*"}`,
			expCode:    http.StatusBadRequest,
		},
	} {
		for _, endpoint := range []string{"query", "query_range", "query_exemplars"} {
			t.Run(endpoint+"/"+strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
				var expBody string
				if tc.expPromQueryBody != "" {
					expBody = url.Values(map[string][]string{"query": {tc.expPromQueryBody}}).Encode()
				}

				mockHandler := checkQueryHandler(expBody, queryParam, tc.expPromQuery)
				if (len(tc.staticLabelVal) == 0) != (tc.headers == nil) {
					mockHandler = checkParameterAbsent(proxyLabel, mockHandler)
				}
				m := newMockUpstream(mockHandler)
				defer m.Close()
				var opts []Option

				if tc.errorOnReplace {
					opts = append(opts, WithErrorOnReplace())
				}
				if tc.regexMatch {
					opts = append(opts, WithRegexMatch())
				}

				var labelEnforcer ExtractLabeler
				if len(tc.staticLabelVal) > 0 {
					labelEnforcer = StaticLabelEnforcer(tc.staticLabelVal)
				} else if tc.headerName != "" {
					labelEnforcer = HTTPHeaderEnforcer{Name: tc.headerName, ParseListSyntax: tc.headerUsesListSyntax}
				} else if tc.queryParam != "" {
					labelEnforcer = HTTPFormEnforcer{ParameterName: tc.queryParam}
				} else {
					labelEnforcer = HTTPFormEnforcer{ParameterName: proxyLabel}
				}

				r, err := NewRoutes(m.url, proxyLabel, labelEnforcer, opts...)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				u, err := url.Parse("http://prometheus.example.com/api/v1/" + endpoint)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				q := u.Query()
				q.Set(queryParam, tc.promQuery)
				if tc.queryParam != "" {
					for _, lv := range tc.labelv {
						q.Add(tc.queryParam, lv)
					}
				} else if len(tc.staticLabelVal) == 0 && tc.headerName == "" && len(tc.labelv) > 0 {
					for _, lv := range tc.labelv {
						q.Add(proxyLabel, lv)
					}
				}

				u.RawQuery = q.Encode()

				var b io.Reader = nil
				if tc.promQueryBody != "" {
					b = strings.NewReader(url.Values(map[string][]string{"query": {tc.promQueryBody}}).Encode())
				}
				w := httptest.NewRecorder()
				req := httptest.NewRequest(tc.method, u.String(), b)
				if tc.headers != nil {
					req.Header = tc.headers
				}
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.ServeHTTP(w, req)

				resp := w.Result()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				defer resp.Body.Close()

				if resp.StatusCode != tc.expCode {
					t.Logf("expected status code %d, got %d", tc.expCode, resp.StatusCode)
					t.Logf("%s", string(body))
					t.FailNow()
				}
				if resp.StatusCode != http.StatusOK {
					return
				}
				if string(body) != string(tc.expResponse) {
					t.Fatalf("expected response body %q, got %q", string(tc.expResponse), string(body))
				}
			})
		}
	}
}

func TestSeriesWithPostMatchersLocation(t *testing.T) {
	for _, tc := range []struct {
		name         string
		method       string
		urlMatchers  []string
		bodyMatchers []string
		expURL       []string
		expBody      []string
	}{
		{
			name:         "POST matcher only in the body is not duplicated in the URL",
			method:       http.MethodPost,
			bodyMatchers: []string{"up"},
			expBody:      []string{`{__name__="up",namespace="default"}`},
		},
		{
			name:        "POST matcher only in the URL is not duplicated in the body",
			method:      http.MethodPost,
			urlMatchers: []string{"up"},
			expURL:      []string{`{__name__="up",namespace="default"}`},
		},
		{
			name:         "POST matchers in both the URL and the body are enforced in place",
			method:       http.MethodPost,
			urlMatchers:  []string{"up"},
			bodyMatchers: []string{"down"},
			expURL:       []string{`{__name__="up",namespace="default"}`},
			expBody:      []string{`{__name__="down",namespace="default"}`},
		},
		{
			name:    "POST without matchers gets the label matcher in the URL and the body",
			method:  http.MethodPost,
			expURL:  []string{`{namespace="default"}`},
			expBody: []string{`{namespace="default"}`},
		},
		{
			name:        "GET matcher in the URL is enforced",
			method:      http.MethodGet,
			urlMatchers: []string{"up"},
			expURL:      []string{`{__name__="up",namespace="default"}`},
		},
		{
			name:   "GET without matchers gets the label matcher in the URL",
			method: http.MethodGet,
			expURL: []string{`{namespace="default"}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotURL, gotBody []string
			m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if err := req.ParseForm(); err != nil {
					t.Errorf("unexpected error: %v", err)
				}
				gotURL = req.URL.Query()[matchersParam]
				gotBody = req.PostForm[matchersParam]
				w.Write(okResponse)
			}))
			defer m.Close()

			r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			q := url.Values{proxyLabel: {"default"}, matchersParam: tc.urlMatchers}
			var body io.Reader
			if tc.method == http.MethodPost {
				body = strings.NewReader(url.Values{matchersParam: tc.bodyMatchers}.Encode())
			}
			req := httptest.NewRequest(tc.method, "http://prometheus.example.com/api/v1/series?"+q.Encode(), body)
			if tc.method == http.MethodPost {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("expected status code %d, got %d: %s", http.StatusOK, w.Code, w.Body.String())
			}
			if !reflect.DeepEqual(gotURL, tc.expURL) {
				t.Fatalf("expected URL matchers %q, got %q", tc.expURL, gotURL)
			}
			if !reflect.DeepEqual(gotBody, tc.expBody) {
				t.Fatalf("expected body matchers %q, got %q", tc.expBody, gotBody)
			}
		})
	}
}

func TestQueryWithoutQueryParameter(t *testing.T) {
	for _, path := range []string{"query", "query_range", "query_exemplars"} {
		for _, tc := range []struct {
			name    string
			method  string
			body    string
			expCode int
			expHit  bool
		}{
			{name: "GET without query", method: http.MethodGet, expCode: http.StatusBadRequest},
			{name: "POST without query", method: http.MethodPost, expCode: http.StatusBadRequest},
			{name: "POST with query only in the body", method: http.MethodPost, body: "query=up", expCode: http.StatusOK, expHit: true},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				var hit bool
				m := newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					hit = true
					w.Write(okResponse)
				}))
				defer m.Close()

				r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel})
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				u := "http://prometheus.example.com/api/v1/" + path + "?" + url.Values{proxyLabel: {"default"}}.Encode()
				req := httptest.NewRequest(tc.method, u, strings.NewReader(tc.body))
				if tc.method == http.MethodPost {
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				}
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)

				if w.Code != tc.expCode {
					t.Fatalf("expected status code %d, got %d: %s", tc.expCode, w.Code, w.Body.String())
				}
				if hit != tc.expHit {
					t.Fatalf("expected upstream hit %t, got %t", tc.expHit, hit)
				}
			})
		}
	}
}

func TestStaticLabelEnforcerConcurrentRequests(t *testing.T) {
	sle := StaticLabelEnforcer{"b", "a"}
	handler := sle.ExtractLabel(func(w http.ResponseWriter, r *http.Request) {
		if got := MustLabelValues(r.Context()); !reflect.DeepEqual(got, []string{"a", "b"}) {
			t.Errorf("expected sorted label values [a b], got %v", got)
		}
	})

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		})
	}
	wg.Wait()

	if !reflect.DeepEqual(sle, StaticLabelEnforcer{"b", "a"}) {
		t.Fatalf("expected the configured label values to be left as is, got %v", sle)
	}
}

func TestStaticLabelEnforcerSortedValuesNotCopied(t *testing.T) {
	sle := StaticLabelEnforcer{"a", "b"}
	handler := sle.ExtractLabel(func(w http.ResponseWriter, r *http.Request) {
		got := MustLabelValues(r.Context())
		if !reflect.DeepEqual(got, []string{"a", "b"}) {
			t.Fatalf("expected label values [a b], got %v", got)
		}
		if &got[0] != &sle[0] {
			t.Error("expected the sorted label values to be used without a copy")
		}
	})

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}
