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
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/golang/snappy"
	"github.com/prometheus/prometheus/prompb"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
)

const (
	contentTypeV1 = "application/x-protobuf"
	contentTypeV2 = "application/x-protobuf;proto=io.prometheus.write.v2.Request"
)

func v1Series(kv ...string) prompb.TimeSeries {
	ts := prompb.TimeSeries{Samples: []prompb.Sample{{Value: 1, Timestamp: 1000}}}
	for i := 0; i < len(kv); i += 2 {
		ts.Labels = append(ts.Labels, prompb.Label{Name: kv[i], Value: kv[i+1]})
	}
	return ts
}

func v1Labels(ts prompb.TimeSeries) []string {
	var out []string
	for _, l := range ts.Labels {
		out = append(out, l.Name, l.Value)
	}
	return out
}

func encodeV1(t *testing.T, wr *prompb.WriteRequest) []byte {
	t.Helper()
	b, err := wr.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return snappy.Encode(nil, b)
}

// v2Request builds a 2.0 request from series given as name/value pairs.
func v2Request(series ...[]string) *writev2.Request {
	st := writev2.NewSymbolTable()
	wr := &writev2.Request{}
	for _, kv := range series {
		ts := writev2.TimeSeries{Samples: []writev2.Sample{{Value: 1, Timestamp: 1000}}}
		for _, s := range kv {
			ts.LabelsRefs = append(ts.LabelsRefs, st.Symbolize(s))
		}
		wr.Timeseries = append(wr.Timeseries, ts)
	}
	wr.Symbols = st.Symbols()
	return wr
}

func encodeV2(t *testing.T, wr *writev2.Request) []byte {
	t.Helper()
	b, err := wr.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return snappy.Encode(nil, b)
}

func v2Labels(t *testing.T, wr *writev2.Request, i int) []string {
	t.Helper()
	var out []string
	for _, ref := range wr.Timeseries[i].LabelsRefs {
		out = append(out, wr.Symbols[ref])
	}
	return out
}

type writeCapture struct {
	called  bool
	query   string
	header  http.Header
	length  int64
	rawBody []byte
}

func newWriteUpstream(c *writeCapture) *mockUpstream {
	return newMockUpstream(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		c.called = true
		c.query = req.URL.RawQuery
		c.header = req.Header.Clone()
		c.length = req.ContentLength
		c.rawBody, _ = io.ReadAll(req.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
}

func doWrite(t *testing.T, r *routes, target, contentType string, body []byte) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Content-Encoding", "snappy")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Result()
}

func decodeCaptured(t *testing.T, c *writeCapture) []byte {
	t.Helper()
	raw, err := snappy.Decode(nil, c.rawBody)
	if err != nil {
		t.Fatalf("upstream received an invalid snappy body: %v", err)
	}
	return raw
}

func TestWriteV1(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []Option
		in   []string
		want []string
		fail bool
	}{
		{
			name: "label is added at the start",
			in:   []string{"__name__", "up"},
			want: []string{"__name__", "up", "namespace", "ns1"},
		},
		{
			name: "repeated label is rejected",
			in:   []string{"__name__", "up", "namespace", "ns1", "namespace", "evil"},
			fail: true,
		},
		{
			name: "repeated label with the enforced value is rejected",
			in:   []string{"__name__", "up", "namespace", "ns1", "namespace", "ns1"},
			fail: true,
		},
		{
			name: "repeated label is rejected with error on replace",
			opts: []Option{WithErrorOnReplace()},
			in:   []string{"namespace", "ns1", "namespace", "evil"},
			fail: true,
		},
		{
			name: "label is added in sorted position",
			in:   []string{"__name__", "up", "zone", "a"},
			want: []string{"__name__", "up", "namespace", "ns1", "zone", "a"},
		},
		{
			name: "label is added at the front when it sorts first",
			in:   []string{"x", "1"},
			want: []string{"namespace", "ns1", "x", "1"},
		},
		{
			name: "series without labels",
			in:   nil,
			want: []string{"namespace", "ns1"},
		},
		{
			name: "same value is kept",
			in:   []string{"__name__", "up", "namespace", "ns1"},
			want: []string{"__name__", "up", "namespace", "ns1"},
		},
		{
			name: "other value is replaced",
			in:   []string{"__name__", "up", "namespace", "evil"},
			want: []string{"__name__", "up", "namespace", "ns1"},
		},
		{
			name: "other value is rejected with error on replace",
			opts: []Option{WithErrorOnReplace()},
			in:   []string{"__name__", "up", "namespace", "evil"},
			fail: true,
		},
		{
			name: "same value is accepted with error on replace",
			opts: []Option{WithErrorOnReplace()},
			in:   []string{"__name__", "up", "namespace", "ns1"},
			want: []string{"__name__", "up", "namespace", "ns1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c writeCapture
			m := newWriteUpstream(&c)
			defer m.Close()

			opts := append([]Option{WithEnabledWriteAPI()}, tc.opts...)
			r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, opts...)
			if err != nil {
				t.Fatal(err)
			}

			wr := &prompb.WriteRequest{
				Timeseries: []prompb.TimeSeries{v1Series(tc.in...)},
				Metadata:   []prompb.MetricMetadata{{MetricFamilyName: "up", Help: "help"}},
			}
			wr.Timeseries[0].Exemplars = []prompb.Exemplar{{Value: 2, Timestamp: 1000, Labels: []prompb.Label{{Name: "trace_id", Value: "abc"}}}}

			resp := doWrite(t, r, "http://prometheus.example.com/api/v1/write?namespace=ns1", contentTypeV1, encodeV1(t, wr))
			if tc.fail {
				if resp.StatusCode != http.StatusBadRequest {
					t.Fatalf("expected status %d, got %d", http.StatusBadRequest, resp.StatusCode)
				}
				if c.called {
					t.Fatal("the request must not reach the upstream")
				}
				return
			}
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("expected status %d, got %d", http.StatusNoContent, resp.StatusCode)
			}

			var got prompb.WriteRequest
			if err := got.Unmarshal(decodeCaptured(t, &c)); err != nil {
				t.Fatal(err)
			}
			if len(got.Timeseries) != 1 {
				t.Fatalf("expected 1 series, got %d", len(got.Timeseries))
			}
			if lbls := v1Labels(got.Timeseries[0]); !reflect.DeepEqual(lbls, tc.want) {
				t.Fatalf("expected labels %v, got %v", tc.want, lbls)
			}
			if !reflect.DeepEqual(got.Timeseries[0].Samples, wr.Timeseries[0].Samples) {
				t.Fatalf("samples were modified: %v", got.Timeseries[0].Samples)
			}
			if !reflect.DeepEqual(got.Timeseries[0].Exemplars, wr.Timeseries[0].Exemplars) {
				t.Fatalf("exemplars were modified: %v", got.Timeseries[0].Exemplars)
			}
			if !reflect.DeepEqual(got.Metadata, wr.Metadata) {
				t.Fatalf("metadata was modified: %v", got.Metadata)
			}
			if c.query != "" {
				t.Fatalf("the label parameter must be removed from the upstream query, got %q", c.query)
			}
			if c.length != int64(len(c.rawBody)) {
				t.Fatalf("content length %d doesn't match the body size %d", c.length, len(c.rawBody))
			}
			if enc := c.header.Get("Content-Encoding"); enc != "snappy" {
				t.Fatalf("unexpected content encoding %q", enc)
			}
		})
	}
}

func TestWriteV1MultipleSeries(t *testing.T) {
	var c writeCapture
	m := newWriteUpstream(&c)
	defer m.Close()

	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithEnabledWriteAPI())
	if err != nil {
		t.Fatal(err)
	}

	wr := &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{
		v1Series("__name__", "a"),
		v1Series("__name__", "b", "namespace", "other"),
		v1Series("__name__", "c", "namespace", "ns1"),
	}}
	resp := doWrite(t, r, "http://prometheus.example.com/api/v1/write?namespace=ns1", "", encodeV1(t, wr))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected status %d, got %d", http.StatusNoContent, resp.StatusCode)
	}

	var got prompb.WriteRequest
	if err := got.Unmarshal(decodeCaptured(t, &c)); err != nil {
		t.Fatal(err)
	}
	for i, name := range []string{"a", "b", "c"} {
		want := []string{"__name__", name, "namespace", "ns1"}
		if lbls := v1Labels(got.Timeseries[i]); !reflect.DeepEqual(lbls, want) {
			t.Fatalf("series %d: expected labels %v, got %v", i, want, lbls)
		}
	}
}

func TestWriteV2(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []Option
		in   []string
		want []string
		fail bool
	}{
		{
			name: "label is added at the end",
			in:   []string{"__name__", "up"},
			want: []string{"__name__", "up", "namespace", "ns1"},
		},
		{
			name: "repeated label is rejected",
			in:   []string{"__name__", "up", "namespace", "ns1", "namespace", "evil"},
			fail: true,
		},
		{
			name: "repeated label with the enforced value is rejected",
			in:   []string{"__name__", "up", "namespace", "ns1", "namespace", "ns1"},
			fail: true,
		},
		{
			name: "repeated label is rejected with error on replace",
			opts: []Option{WithErrorOnReplace()},
			in:   []string{"namespace", "ns1", "namespace", "evil"},
			fail: true,
		},
		{
			name: "label is added in sorted position",
			in:   []string{"__name__", "up", "zone", "a"},
			want: []string{"__name__", "up", "namespace", "ns1", "zone", "a"},
		},
		{
			name: "label is added at the front when it sorts first",
			in:   []string{"x", "1"},
			want: []string{"namespace", "ns1", "x", "1"},
		},
		{
			name: "series without labels",
			in:   nil,
			want: []string{"namespace", "ns1"},
		},
		{
			name: "existing symbols are reused",
			in:   []string{"__name__", "ns1", "namespace", "ns1"},
			want: []string{"__name__", "ns1", "namespace", "ns1"},
		},
		{
			name: "other value is replaced",
			in:   []string{"__name__", "up", "namespace", "evil"},
			want: []string{"__name__", "up", "namespace", "ns1"},
		},
		{
			name: "other value is rejected with error on replace",
			opts: []Option{WithErrorOnReplace()},
			in:   []string{"__name__", "up", "namespace", "evil"},
			fail: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c writeCapture
			m := newWriteUpstream(&c)
			defer m.Close()

			opts := append([]Option{WithEnabledWriteAPI()}, tc.opts...)
			r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, opts...)
			if err != nil {
				t.Fatal(err)
			}

			in := v2Request(tc.in)
			in.Timeseries[0].Metadata = writev2.Metadata{Type: writev2.Metadata_METRIC_TYPE_GAUGE}

			resp := doWrite(t, r, "http://prometheus.example.com/api/v1/write?namespace=ns1", contentTypeV2, encodeV2(t, in))
			if tc.fail {
				if resp.StatusCode != http.StatusBadRequest {
					t.Fatalf("expected status %d, got %d", http.StatusBadRequest, resp.StatusCode)
				}
				if c.called {
					t.Fatal("the request must not reach the upstream")
				}
				return
			}
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("expected status %d, got %d", http.StatusNoContent, resp.StatusCode)
			}

			var got writev2.Request
			if err := got.Unmarshal(decodeCaptured(t, &c)); err != nil {
				t.Fatal(err)
			}
			if got.Symbols[0] != "" {
				t.Fatalf("the first symbol must stay empty, got %q", got.Symbols[0])
			}
			if lbls := v2Labels(t, &got, 0); !reflect.DeepEqual(lbls, tc.want) {
				t.Fatalf("expected labels %v, got %v", tc.want, lbls)
			}
			if !reflect.DeepEqual(got.Timeseries[0].Samples, in.Timeseries[0].Samples) {
				t.Fatalf("samples were modified: %v", got.Timeseries[0].Samples)
			}
			if got.Timeseries[0].Metadata.Type != writev2.Metadata_METRIC_TYPE_GAUGE {
				t.Fatalf("metadata was modified: %v", got.Timeseries[0].Metadata)
			}
			if h := c.header.Get("Content-Type"); h != contentTypeV2 {
				t.Fatalf("unexpected content type %q", h)
			}
			if c.length != int64(len(c.rawBody)) {
				t.Fatalf("content length %d doesn't match the body size %d", c.length, len(c.rawBody))
			}
		})
	}
}

func TestWriteV2SharedSymbols(t *testing.T) {
	var c writeCapture
	m := newWriteUpstream(&c)
	defer m.Close()

	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithEnabledWriteAPI())
	if err != nil {
		t.Fatal(err)
	}

	in := v2Request(
		[]string{"__name__", "a"},
		[]string{"__name__", "b", "namespace", "other"},
		[]string{"__name__", "c", "zone", "z"},
	)
	resp := doWrite(t, r, "http://prometheus.example.com/api/v1/write?namespace=ns1", contentTypeV2, encodeV2(t, in))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected status %d, got %d", http.StatusNoContent, resp.StatusCode)
	}

	var got writev2.Request
	if err := got.Unmarshal(decodeCaptured(t, &c)); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, s := range got.Symbols {
		counts[s]++
	}
	if counts["namespace"] != 1 || counts["ns1"] != 1 {
		t.Fatalf("injected symbols must be added once, got %v", counts)
	}
	for i, want := range [][]string{
		{"__name__", "a", "namespace", "ns1"},
		{"__name__", "b", "namespace", "ns1"},
		{"__name__", "c", "namespace", "ns1", "zone", "z"},
	} {
		if lbls := v2Labels(t, &got, i); !reflect.DeepEqual(lbls, want) {
			t.Fatalf("series %d: expected labels %v, got %v", i, want, lbls)
		}
	}
}

func TestWriteV2LabelNameEqualsValue(t *testing.T) {
	// A label whose name and value are the same string must share a symbol.
	var c writeCapture
	m := newWriteUpstream(&c)
	defer m.Close()

	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithEnabledWriteAPI())
	if err != nil {
		t.Fatal(err)
	}

	in := v2Request([]string{"__name__", "a"}, []string{"__name__", "b", "zone", "z"})
	target := "http://prometheus.example.com/api/v1/write?" + proxyLabel + "=" + proxyLabel
	resp := doWrite(t, r, target, contentTypeV2, encodeV2(t, in))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected status %d, got %d", http.StatusNoContent, resp.StatusCode)
	}

	var got writev2.Request
	if err := got.Unmarshal(decodeCaptured(t, &c)); err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, s := range got.Symbols {
		counts[s]++
	}
	if counts[proxyLabel] != 1 {
		t.Fatalf("the label name and value must share one symbol, got %v", counts)
	}
	for i, want := range [][]string{
		{"__name__", "a", proxyLabel, proxyLabel},
		{"__name__", "b", proxyLabel, proxyLabel, "zone", "z"},
	} {
		if lbls := v2Labels(t, &got, i); !reflect.DeepEqual(lbls, want) {
			t.Fatalf("series %d: expected labels %v, got %v", i, want, lbls)
		}
	}
}

func TestWriteV2Invalid(t *testing.T) {
	for _, tc := range []struct {
		name string
		req  *writev2.Request
	}{
		{
			name: "odd number of references",
			req:  &writev2.Request{Symbols: []string{"", "a"}, Timeseries: []writev2.TimeSeries{{LabelsRefs: []uint32{1}}}},
		},
		{
			name: "reference outside of the table",
			req:  &writev2.Request{Symbols: []string{"", "a"}, Timeseries: []writev2.TimeSeries{{LabelsRefs: []uint32{1, 9}}}},
		},
		{
			// The label name and value are appended to the table, which must
			// not make the references that follow the sent table valid.
			name: "reference one past the table",
			req:  &writev2.Request{Symbols: []string{"", "a"}, Timeseries: []writev2.TimeSeries{{LabelsRefs: []uint32{1, 2}}}},
		},
		{
			name: "reference two past the table",
			req:  &writev2.Request{Symbols: []string{"", "a"}, Timeseries: []writev2.TimeSeries{{LabelsRefs: []uint32{1, 3}}}},
		},
		{
			name: "reference above the maximum int32",
			req:  &writev2.Request{Symbols: []string{"", "a"}, Timeseries: []writev2.TimeSeries{{LabelsRefs: []uint32{1, math.MaxInt32 + 1}}}},
		},
		{
			name: "reference at the maximum uint32",
			req:  &writev2.Request{Symbols: []string{"", "a"}, Timeseries: []writev2.TimeSeries{{LabelsRefs: []uint32{math.MaxUint32, 1}}}},
		},
		{
			name: "first symbol is not empty",
			req:  &writev2.Request{Symbols: []string{"a", "b"}, Timeseries: []writev2.TimeSeries{{LabelsRefs: []uint32{0, 1}}}},
		},
		{
			name: "missing symbols",
			req:  &writev2.Request{Timeseries: []writev2.TimeSeries{{}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c writeCapture
			m := newWriteUpstream(&c)
			defer m.Close()

			r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithEnabledWriteAPI())
			if err != nil {
				t.Fatal(err)
			}
			resp := doWrite(t, r, "http://prometheus.example.com/api/v1/write?namespace=ns1", contentTypeV2, encodeV2(t, tc.req))
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("expected status %d, got %d", http.StatusBadRequest, resp.StatusCode)
			}
			if c.called {
				t.Fatal("the request must not reach the upstream")
			}
		})
	}
}

func TestWriteRejectedRequests(t *testing.T) {
	validV1 := encodeV1(t, &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{v1Series("__name__", "up")}})

	// A snappy header that announces a body larger than the limit.
	huge := binary.AppendUvarint(nil, maxWriteBodyBytes+1)

	for _, tc := range []struct {
		name        string
		method      string
		target      string
		contentType string
		encoding    string
		body        []byte
		status      int
	}{
		{
			name:        "wrong method",
			method:      http.MethodGet,
			target:      "http://prometheus.example.com/api/v1/write?namespace=ns1",
			contentType: contentTypeV1,
			body:        validV1,
			status:      http.StatusNotFound,
		},
		{
			name:        "missing label parameter",
			target:      "http://prometheus.example.com/api/v1/write",
			contentType: contentTypeV1,
			body:        validV1,
			status:      http.StatusBadRequest,
		},
		{
			name:        "multiple label values",
			target:      "http://prometheus.example.com/api/v1/write?namespace=ns1&namespace=ns2",
			contentType: contentTypeV1,
			body:        validV1,
			status:      http.StatusUnprocessableEntity,
		},
		{
			name:        "unsupported content encoding",
			target:      "http://prometheus.example.com/api/v1/write?namespace=ns1",
			contentType: contentTypeV1,
			encoding:    "gzip",
			body:        validV1,
			status:      http.StatusUnsupportedMediaType,
		},
		{
			name:        "unsupported content type",
			target:      "http://prometheus.example.com/api/v1/write?namespace=ns1",
			contentType: "application/json",
			body:        validV1,
			status:      http.StatusUnsupportedMediaType,
		},
		{
			name:        "unsupported protobuf message",
			target:      "http://prometheus.example.com/api/v1/write?namespace=ns1",
			contentType: "application/x-protobuf;proto=something.else",
			body:        validV1,
			status:      http.StatusUnsupportedMediaType,
		},
		{
			name:        "invalid snappy body",
			target:      "http://prometheus.example.com/api/v1/write?namespace=ns1",
			contentType: contentTypeV1,
			body:        []byte("not snappy"),
			status:      http.StatusBadRequest,
		},
		{
			name:        "invalid protobuf body",
			target:      "http://prometheus.example.com/api/v1/write?namespace=ns1",
			contentType: contentTypeV1,
			body:        snappy.Encode(nil, []byte{0xff, 0xff, 0xff, 0xff}),
			status:      http.StatusBadRequest,
		},
		{
			name:        "decompressed body is too large",
			target:      "http://prometheus.example.com/api/v1/write?namespace=ns1",
			contentType: contentTypeV1,
			body:        huge,
			status:      http.StatusRequestEntityTooLarge,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c writeCapture
			m := newWriteUpstream(&c)
			defer m.Close()

			r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithEnabledWriteAPI())
			if err != nil {
				t.Fatal(err)
			}

			method := tc.method
			if method == "" {
				method = http.MethodPost
			}
			req := httptest.NewRequest(method, tc.target, bytes.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			enc := tc.encoding
			if enc == "" {
				enc = "snappy"
			}
			req.Header.Set("Content-Encoding", enc)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			if got := w.Result().StatusCode; got != tc.status {
				t.Fatalf("expected status %d, got %d", tc.status, got)
			}
			if c.called {
				t.Fatal("the request must not reach the upstream")
			}
		})
	}
}

func TestWriteUsesHeaderLabel(t *testing.T) {
	var c writeCapture
	m := newWriteUpstream(&c)
	defer m.Close()

	r, err := NewRoutes(m.url, proxyLabel, HTTPHeaderEnforcer{Name: "X-Namespace"}, WithEnabledWriteAPI())
	if err != nil {
		t.Fatal(err)
	}

	body := encodeV1(t, &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{v1Series("__name__", "up")}})
	req := httptest.NewRequest(http.MethodPost, "http://prometheus.example.com/api/v1/write", bytes.NewReader(body))
	req.Header.Set("Content-Type", contentTypeV1)
	req.Header.Set("X-Namespace", "ns1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("expected status %d, got %d", http.StatusNoContent, w.Code)
	}

	var got prompb.WriteRequest
	if err := got.Unmarshal(decodeCaptured(t, &c)); err != nil {
		t.Fatal(err)
	}
	if want, lbls := []string{"__name__", "up", "namespace", "ns1"}, v1Labels(got.Timeseries[0]); !reflect.DeepEqual(lbls, want) {
		t.Fatalf("expected labels %v, got %v", want, lbls)
	}
}

func TestWriteWithStaticLabelValues(t *testing.T) {
	m := newWriteUpstream(&writeCapture{})
	defer m.Close()

	r, err := NewRoutes(m.url, proxyLabel, StaticLabelEnforcer([]string{"ns1", "ns2"}), WithEnabledWriteAPI())
	if err != nil {
		t.Fatal(err)
	}

	body := encodeV1(t, &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{v1Series("__name__", "up")}})
	resp := doWrite(t, r, "http://prometheus.example.com/api/v1/write", contentTypeV1, body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected status %d, got %d", http.StatusUnprocessableEntity, resp.StatusCode)
	}
	b, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(b), "Multiple label matchers not supported") {
		t.Fatalf("unexpected error: %s", b)
	}
}

func TestWriteDisabledByDefault(t *testing.T) {
	var c writeCapture
	m := newWriteUpstream(&c)
	defer m.Close()

	r, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel})
	if err != nil {
		t.Fatal(err)
	}
	body := encodeV1(t, &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{v1Series("__name__", "up")}})
	resp := doWrite(t, r, "http://prometheus.example.com/api/v1/write?namespace=ns1", contentTypeV1, body)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected status %d, got %d", http.StatusNotFound, resp.StatusCode)
	}
	if c.called {
		t.Fatal("the request must not reach the upstream")
	}
}

func TestWriteRejectsRegexMatch(t *testing.T) {
	m := newWriteUpstream(&writeCapture{})
	defer m.Close()

	_, err := NewRoutes(m.url, proxyLabel, HTTPFormEnforcer{ParameterName: proxyLabel}, WithEnabledWriteAPI(), WithRegexMatch())
	if err == nil {
		t.Fatal("expected an error when combining the write endpoint with regex matching")
	}
}
