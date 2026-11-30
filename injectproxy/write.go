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
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/golang/snappy"
	"github.com/prometheus/prometheus/prompb"
	writev2 "github.com/prometheus/prometheus/prompb/io/prometheus/write/v2"
)

const (
	// maxWriteBodyBytes bounds both the compressed body and its decompressed
	// size, so that a small payload can't expand into an unbounded allocation.
	maxWriteBodyBytes = 32 << 20

	writeV1ProtoMessage = "prometheus.WriteRequest"
	writeV2ProtoMessage = "io.prometheus.write.v2.Request"
)

var errBadWriteRequest = errors.New("bad remote write request")

// write enforces the label on every series of a Prometheus remote write
// request (both the 1.0 and 2.0 specification) before forwarding it upstream.
func (r *routes) write(w http.ResponseWriter, req *http.Request) {
	if r.regexMatch {
		prometheusAPIError(w, "the remote write endpoint can't be used with regex matching of the label value", http.StatusBadRequest)
		return
	}
	values := MustLabelValues(req.Context())
	if len(values) != 1 {
		prometheusAPIError(w, "the remote write endpoint requires exactly one label value", http.StatusBadRequest)
		return
	}
	value := values[0]
	if value == "" {
		prometheusAPIError(w, "the label value for the remote write endpoint can't be empty", http.StatusBadRequest)
		return
	}

	proto, status, err := writeMessageType(req)
	if err != nil {
		prometheusAPIError(w, err.Error(), status)
		return
	}

	compressed, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxWriteBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			prometheusAPIError(w, fmt.Sprintf("the request body is larger than %d bytes", maxWriteBodyBytes), http.StatusRequestEntityTooLarge)
			return
		}
		prometheusAPIError(w, fmt.Sprintf("failed to read the request body: %v", err), http.StatusBadRequest)
		return
	}
	_ = req.Body.Close()

	size, err := snappy.DecodedLen(compressed)
	if err != nil {
		prometheusAPIError(w, fmt.Sprintf("failed to decompress the request body: %v", err), http.StatusBadRequest)
		return
	}
	if size > maxWriteBodyBytes {
		prometheusAPIError(w, fmt.Sprintf("the decompressed request body is larger than %d bytes", maxWriteBodyBytes), http.StatusRequestEntityTooLarge)
		return
	}
	raw, err := snappy.Decode(nil, compressed)
	if err != nil {
		prometheusAPIError(w, fmt.Sprintf("failed to decompress the request body: %v", err), http.StatusBadRequest)
		return
	}

	var out []byte
	switch proto {
	case writeV2ProtoMessage:
		out, err = r.enforceWriteV2(raw, value)
	default:
		out, err = r.enforceWriteV1(raw, value)
	}
	if err != nil {
		prometheusAPIError(w, err.Error(), http.StatusBadRequest)
		return
	}

	body := snappy.Encode(nil, out)
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Length", strconv.Itoa(len(body)))
	req.Header.Set("Content-Encoding", "snappy")
	r.handler.ServeHTTP(w, req)
}

// writeMessageType validates the content headers and returns the protobuf
// message name carried by the request.
func writeMessageType(req *http.Request) (string, int, error) {
	if enc := req.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "snappy") {
		return "", http.StatusUnsupportedMediaType, fmt.Errorf("unsupported content encoding %q, only snappy is supported", enc)
	}

	// An absent Content-Type is accepted and read as a 1.0 request, as
	// Prometheus does.
	ct := req.Header.Get("Content-Type")
	if ct == "" {
		return writeV1ProtoMessage, 0, nil
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil || mt != "application/x-protobuf" {
		return "", http.StatusUnsupportedMediaType, fmt.Errorf("unsupported content type %q, application/x-protobuf is required", ct)
	}
	switch p := params["proto"]; p {
	case "", writeV1ProtoMessage:
		return writeV1ProtoMessage, 0, nil
	case writeV2ProtoMessage:
		return writeV2ProtoMessage, 0, nil
	default:
		return "", http.StatusUnsupportedMediaType, fmt.Errorf("unsupported protobuf message %q", p)
	}
}

func (r *routes) enforceWriteV1(raw []byte, value string) ([]byte, error) {
	var wr prompb.WriteRequest
	if err := wr.Unmarshal(raw); err != nil {
		return nil, fmt.Errorf("failed to decode the write request: %w", err)
	}
	for i := range wr.Timeseries {
		ts := &wr.Timeseries[i]
		lbls := ts.Labels
		replaced := false
		for j := 0; j < len(lbls); j++ {
			if lbls[j].Name != r.label {
				continue
			}
			if lbls[j].Value != value {
				if r.errorOnReplace {
					return nil, fmt.Errorf("%w: series has the %q label with value %q instead of %q", errBadWriteRequest, r.label, lbls[j].Value, value)
				}
				lbls[j].Value = value
			}
			replaced = true
		}
		if replaced {
			continue
		}

		// Labels must stay sorted by name.
		pos := len(lbls)
		for j := range lbls {
			if lbls[j].Name > r.label {
				pos = j
				break
			}
		}
		lbls = append(lbls, prompb.Label{})
		copy(lbls[pos+1:], lbls[pos:])
		lbls[pos] = prompb.Label{Name: r.label, Value: value}
		ts.Labels = lbls
	}
	return wr.Marshal()
}

func (r *routes) enforceWriteV2(raw []byte, value string) ([]byte, error) {
	var wr writev2.Request
	if err := wr.Unmarshal(raw); err != nil {
		return nil, fmt.Errorf("failed to decode the write request: %w", err)
	}
	if len(wr.Timeseries) == 0 {
		return wr.Marshal()
	}
	if len(wr.Symbols) == 0 || wr.Symbols[0] != "" {
		return nil, fmt.Errorf("%w: the first symbol must be the empty string", errBadWriteRequest)
	}

	// Reuse symbols that are already in the table and append the others.
	var nameRef, valueRef uint32
	var nameFound, valueFound bool
	for i, s := range wr.Symbols {
		if s == r.label {
			nameRef, nameFound = uint32(i), true
		}
		if s == value {
			valueRef, valueFound = uint32(i), true
		}
	}
	if !nameFound {
		nameRef = uint32(len(wr.Symbols))
		wr.Symbols = append(wr.Symbols, r.label)
	}
	if !valueFound {
		valueRef = uint32(len(wr.Symbols))
		wr.Symbols = append(wr.Symbols, value)
	}

	for i := range wr.Timeseries {
		ts := &wr.Timeseries[i]
		refs := ts.LabelsRefs
		if len(refs)%2 != 0 {
			return nil, fmt.Errorf("%w: series %d has an odd number of label references", errBadWriteRequest, i)
		}
		for _, ref := range refs {
			if int(ref) >= len(wr.Symbols) {
				return nil, fmt.Errorf("%w: series %d references symbol %d outside of the symbols table", errBadWriteRequest, i, ref)
			}
		}

		replaced := false
		pos := len(refs)
		for j := 0; j < len(refs); j += 2 {
			name := wr.Symbols[refs[j]]
			if name > r.label && pos == len(refs) {
				pos = j
			}
			if name != r.label {
				continue
			}
			if got := wr.Symbols[refs[j+1]]; got != value {
				if r.errorOnReplace {
					return nil, fmt.Errorf("%w: series has the %q label with value %q instead of %q", errBadWriteRequest, r.label, got, value)
				}
				refs[j+1] = valueRef
			}
			replaced = true
		}
		if replaced {
			continue
		}

		refs = append(refs, 0, 0)
		copy(refs[pos+2:], refs[pos:])
		refs[pos], refs[pos+1] = nameRef, valueRef
		ts.LabelsRefs = refs
	}
	return wr.Marshal()
}
