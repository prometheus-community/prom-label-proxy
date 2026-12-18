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

// writeError is an error that carries the HTTP status code to return to the
// client.
type writeError struct {
	status int
	msg    string
}

func (e *writeError) Error() string { return e.msg }

func newWriteError(status int, format string, args ...any) *writeError {
	return &writeError{status: status, msg: fmt.Sprintf(format, args...)}
}

func badWriteRequest(format string, args ...any) *writeError {
	return newWriteError(http.StatusBadRequest, "bad remote write request: "+format, args...)
}

// write enforces the label on every series of a Prometheus remote write
// request (both the 1.0 and 2.0 specification) before forwarding it upstream.
// The route is only registered when regex matching is disabled and it is
// wrapped by assertSingleLabelValue.
func (r *routes) write(w http.ResponseWriter, req *http.Request) {
	body, err := r.enforceWrite(w, req, MustLabelValue(req.Context()))
	if err != nil {
		status := http.StatusBadRequest
		var we *writeError
		if errors.As(err, &we) {
			status = we.status
		}
		prometheusAPIError(w, req, err.Error(), status)
		return
	}

	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Encoding", "snappy")
	r.handler.ServeHTTP(w, req)
}

// enforceWrite reads the request body and returns it with the label enforced,
// compressed with snappy.
func (r *routes) enforceWrite(w http.ResponseWriter, req *http.Request, value string) ([]byte, error) {
	proto, err := writeMessageType(req)
	if err != nil {
		return nil, err
	}

	compressed, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxWriteBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, newWriteError(http.StatusRequestEntityTooLarge, "the request body is larger than %d bytes", maxWriteBodyBytes)
		}
		return nil, newWriteError(http.StatusBadRequest, "failed to read the request body: %v", err)
	}
	_ = req.Body.Close()

	size, err := snappy.DecodedLen(compressed)
	if err != nil {
		return nil, newWriteError(http.StatusBadRequest, "failed to decompress the request body: %v", err)
	}
	if size > maxWriteBodyBytes {
		return nil, newWriteError(http.StatusRequestEntityTooLarge, "the decompressed request body is larger than %d bytes", maxWriteBodyBytes)
	}
	raw, err := snappy.Decode(nil, compressed)
	if err != nil {
		return nil, newWriteError(http.StatusBadRequest, "failed to decompress the request body: %v", err)
	}

	var out []byte
	switch proto {
	case writeV2ProtoMessage:
		out, err = r.enforceWriteV2(raw, value)
	default:
		out, err = r.enforceWriteV1(raw, value)
	}
	if err != nil {
		return nil, err
	}
	return snappy.Encode(nil, out), nil
}

// writeMessageType validates the content headers and returns the protobuf
// message name carried by the request.
func writeMessageType(req *http.Request) (string, error) {
	if enc := req.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "snappy") {
		return "", newWriteError(http.StatusUnsupportedMediaType, "unsupported content encoding %q, only snappy is supported", enc)
	}

	// An absent Content-Type is accepted and read as a 1.0 request, as
	// Prometheus does.
	ct := req.Header.Get("Content-Type")
	if ct == "" {
		return writeV1ProtoMessage, nil
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil || mt != "application/x-protobuf" {
		return "", newWriteError(http.StatusUnsupportedMediaType, "unsupported content type %q, application/x-protobuf is required", ct)
	}
	switch p := params["proto"]; p {
	case "", writeV1ProtoMessage:
		return writeV1ProtoMessage, nil
	case writeV2ProtoMessage:
		return writeV2ProtoMessage, nil
	default:
		return "", newWriteError(http.StatusUnsupportedMediaType, "unsupported protobuf message %q", p)
	}
}

func (r *routes) enforceWriteV1(raw []byte, value string) ([]byte, error) {
	var wr prompb.WriteRequest
	if err := wr.Unmarshal(raw); err != nil {
		return nil, badWriteRequest("failed to decode the write request: %v", err)
	}
	for i := range wr.Timeseries {
		ts := &wr.Timeseries[i]
		lbls := ts.Labels
		replaced := false
		for j := range lbls {
			if lbls[j].Name != r.label {
				continue
			}
			if replaced {
				return nil, badWriteRequest("series has the %q label more than once", r.label)
			}
			if lbls[j].Value != value {
				if r.errorOnReplace {
					return nil, badWriteRequest("series has the %q label with value %q instead of %q", r.label, lbls[j].Value, value)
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
		return nil, badWriteRequest("failed to decode the write request: %v", err)
	}
	if len(wr.Timeseries) == 0 {
		return wr.Marshal()
	}
	if len(wr.Symbols) == 0 || wr.Symbols[0] != "" {
		return nil, badWriteRequest("the first symbol must be the empty string")
	}

	// The new symbols are appended once every series has been checked, so
	// that the references are validated against the table that was sent.
	nameRef, valueRef, newSymbols := resolveLabelSymbols(wr.Symbols, r.label, value)

	for i := range wr.Timeseries {
		ts := &wr.Timeseries[i]
		refs := ts.LabelsRefs
		if len(refs)%2 != 0 {
			return nil, badWriteRequest("series %d has an odd number of label references", i)
		}
		for _, ref := range refs {
			if uint64(ref) >= uint64(len(wr.Symbols)) {
				return nil, badWriteRequest("series %d references symbol %d outside of the symbols table", i, ref)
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
					return nil, badWriteRequest("series has the %q label with value %q instead of %q", r.label, got, value)
				}
				refs[j+1] = valueRef
			}
			// Label names are unique in a series. A repeated enforced
			// label would keep its second value past the enforcement, so
			// the series is rejected.
			if replaced {
				return nil, badWriteRequest("series has the %q label more than once", r.label)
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

	wr.Symbols = append(wr.Symbols, newSymbols...)
	return wr.Marshal()
}

// resolveLabelSymbols returns the symbol references to use for a label name and
// value. Strings that are already in the table are reused, the others get the
// references they will have once newSymbols is appended to it. A name and value
// that are the same string share a single symbol.
func resolveLabelSymbols(symbols []string, name, value string) (nameRef, valueRef uint32, newSymbols []string) {
	ref := func(s string) uint32 {
		for i, sym := range symbols {
			if sym == s {
				return uint32(i)
			}
		}
		newSymbols = append(newSymbols, s)
		return uint32(len(symbols) + len(newSymbols) - 1)
	}

	nameRef = ref(name)
	if value == name {
		return nameRef, nameRef, newSymbols
	}
	return nameRef, ref(value), newSymbols
}
