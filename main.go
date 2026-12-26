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

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/metalmatze/signal/internalserver"
	"github.com/oklog/run"
	"github.com/prometheus-community/prom-label-proxy/injectproxy"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/common/promslog"
	promslogflag "github.com/prometheus/common/promslog/flag"
)

type arrayFlags []string

// String is the method to format the flag's value, part of the flag.Value interface.
// The String method's output will be used in diagnostics.
func (i *arrayFlags) String() string {
	return fmt.Sprint(*i)
}

// Set is the method to set the flag value, part of the flag.Value interface.
func (i *arrayFlags) Set(value string) error {
	if value == "" {
		return nil
	}

	*i = append(*i, value)
	return nil
}

// fatal logs an error message with attributes and exits the program.
func fatal(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}

func main() {
	var (
		insecureListenAddress           string
		internalListenAddress           string
		upstream                        string
		upstreamCaCert                  string
		upstreamClientCert              string
		upstreamClientKey               string
		upstreamServerName              string
		upstreamBasicAuthUsername       string
		upstreamBasicAuthPasswordFile   string
		upstreamBearerTokenFile         string
		queryParam                      string
		headerName                      string
		label                           string
		labelValues                     arrayFlags
		enableLabelAPIs                 bool
		unsafePassthroughPaths          string // Comma-delimited string.
		insecureSkipVerify              bool
		errorOnReplace                  bool
		regexMatch                      bool
		queryParamOnly                  bool
		headerUsesListSyntax            bool
		rulesWithActiveAlerts           bool
		labelMatchersForRulesAPI        bool
		promQLDurationExpressionParsing bool
		promQLExperimentalFunctions     bool
		promQLExtendedRangeSelectors    bool
		promQLBinopFillModifiers        bool
		rewriteHostHeader               string
		httpTimeout                     time.Duration
	)

	flagset := flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	flagset.StringVar(&insecureListenAddress, "insecure-listen-address", "", "The address the prom-label-proxy HTTP server should listen on.")
	flagset.StringVar(&internalListenAddress, "internal-listen-address", "", "The address the internal prom-label-proxy HTTP server should listen on to expose metrics about itself.")
	flagset.StringVar(&queryParam, "query-param", "", "Name of the HTTP parameter that contains the tenant value. At most one of -query-param, -header-name and -label-value should be given. If the flag isn't defined and neither -header-name nor -label-value is set, it will default to the value of the -label flag.")
	flagset.StringVar(&headerName, "header-name", "", "Name of the HTTP header name that contains the tenant value. At most one of -query-param, -header-name and -label-value should be given.")
	flagset.StringVar(&upstream, "upstream", "", "The upstream URL to proxy to.")
	flagset.StringVar(&upstreamCaCert, "upstream-ca-cert", "", "The upstream ca certificate file.")
	flagset.StringVar(&upstreamClientCert, "upstream-client-cert", "", "The client certificate file to present for mutual TLS with the upstream. Requires -upstream-client-key.")
	flagset.StringVar(&upstreamClientKey, "upstream-client-key", "", "The client key file to present for mutual TLS with the upstream. Requires -upstream-client-cert.")
	flagset.StringVar(&upstreamServerName, "upstream-server-name", "", "The server name used to verify the upstream's TLS certificate. Useful when the upstream URL host does not match the certificate.")
	flagset.StringVar(&upstreamBasicAuthUsername, "upstream-basic-auth-username", "", "The username for HTTP basic auth against the upstream. Requires -upstream-basic-auth-password-file and is mutually exclusive with -upstream-bearer-token-file.")
	flagset.StringVar(&upstreamBasicAuthPasswordFile, "upstream-basic-auth-password-file", "", "File containing the password for HTTP basic auth against the upstream. The file is re-read when it changes. Requires -upstream-basic-auth-username.")
	flagset.StringVar(&upstreamBearerTokenFile, "upstream-bearer-token-file", "", "File containing the bearer token to send to the upstream. The file is re-read when it changes. Mutually exclusive with the -upstream-basic-auth-* flags.")
	flagset.StringVar(&label, "label", "", "The label name to enforce in all proxied PromQL queries.")
	flagset.Var(&labelValues, "label-value", "A fixed label value to enforce in all proxied PromQL queries. At most one of -query-param, -header-name and -label-value should be given. It can be repeated in which case the proxy will enforce the union of values.")
	flagset.BoolVar(&enableLabelAPIs, "enable-label-apis", false, "When specified proxy allows to inject label to label APIs like /api/v1/labels and /api/v1/label/<name>/values. "+
		"NOTE: Enable with care because filtering by matcher is not implemented in older versions of Prometheus (>= v2.24.0 required) and Thanos (>= v0.18.0 required, >= v0.23.0 recommended). If enabled and "+
		"any labels endpoint does not support selectors, the injected matcher will have no effect.")
	flagset.StringVar(&unsafePassthroughPaths, "unsafe-passthrough-paths", "", "Comma delimited allow list of exact HTTP path segments that should be allowed to hit upstream URL without any enforcement. "+
		"This option is checked after Prometheus APIs, you cannot override enforced API endpoints to be not enforced with this option. Use carefully as it can easily cause a data leak if the provided path is an important "+
		"API (like /api/v1/configuration) which isn't enforced by prom-label-proxy. NOTE: \"all\" matching paths like \"/\" or \"\" and regex are not allowed.")
	flagset.BoolVar(&insecureSkipVerify, "insecure-skip-verify", false, "When specified, the proxy will bypass validation of the server's TLS/SSL certificate.")
	flagset.BoolVar(&errorOnReplace, "error-on-replace", false, "When specified, the proxy will return HTTP status code 400 if the query already contains a label matcher that differs from the one the proxy would inject.")
	flagset.StringVar(&rewriteHostHeader, "rewrite-host-header-to", "", "Rewrite the Host header to the supplied value when proxying requests to the upstream URL. Useful when the upstream is behind an ingress that routes based on the Host header.")
	flagset.BoolVar(&regexMatch, "regex-match", false, "When specified, the tenant name is treated as a regular expression. In this case, only one tenant name should be provided.")
	flagset.BoolVar(&queryParamOnly, "query-param-only", false, "Use only URL query values for the tenant parameter; reject non-empty POST form values (HTTP 400). Effective only with -query-param (explicit or defaulted from -label); otherwise ignored. For URL-only authz proxies (see README).")
	flagset.BoolVar(&headerUsesListSyntax, "header-uses-list-syntax", false, "When specified, the header line value will be parsed as a comma-separated list. This allows a single tenant header line to specify multiple tenant names.")
	flagset.BoolVar(&rulesWithActiveAlerts, "rules-with-active-alerts", false, "When true, the proxy will return alerting rules with active alerts matching the tenant label even when the tenant label isn't present in the rule's labels.")
	flagset.BoolVar(&labelMatchersForRulesAPI, "enable-label-matchers-for-rules-api", false, "When true, the proxy uses label matchers when querying the /api/v1/rules endpoint. NOTE: Enable with care because filtering by label matcher is not implemented in older versions of Prometheus (>= 2.54.0 required) and Thanos (>= v0.25.0 required). If not implemented by upstream, the response will not be filtered accordingly.")
	flagset.BoolVar(&promQLDurationExpressionParsing, "enable-promql-duration-expression-parsing", false, "Deprecated: arithmetic for durations in PromQL expressions is always enabled, Prometheus v0.316.0 is required.")
	flagset.BoolVar(&promQLExperimentalFunctions, "enable-promql-experimental-functions", false, "When true, the proxy supports experimental functions in PromQL expressions.")
	flagset.BoolVar(&promQLExtendedRangeSelectors, "enable-promql-extended-range-selectors", false, "Deprecated: extended range selectors in PromQL expressions are always enabled, Prometheus v0.316.0 is required.")
	flagset.BoolVar(&promQLBinopFillModifiers, "enable-promql-binop-fill-modifiers", false, "When true, the proxy supports binary operation fill modifiers in PromQL expressions.")
	flagset.DurationVar(&httpTimeout, "http-timeout", 0, "Timeout for proxied HTTP requests. If zero, no timeout is applied.")

	promslogConfig := &promslog.Config{
		Level:  promslog.NewLevel(),
		Format: promslog.NewFormat(),
	}

	if err := promslogConfig.Level.Set("info"); err != nil {
		panic(err)
	}
	if err := promslogConfig.Format.Set("logfmt"); err != nil {
		panic(err)
	}
	flagset.Var(
		promslogConfig.Level,
		promslogflag.LevelFlagName,
		promslogflag.LevelFlagHelp,
	)

	flagset.Var(
		promslogConfig.Format,
		promslogflag.FormatFlagName,
		promslogflag.FormatFlagHelp,
	)

	//nolint: errcheck // Parse() will exit on error.
	flagset.Parse(os.Args[1:])
	logger := promslog.New(promslogConfig)
	slog.SetDefault(logger)

	if promQLDurationExpressionParsing {
		logger.Warn("The -enable-promql-duration-expression-parsing flag is deprecated and will be removed in a future version, arithmetic for durations in PromQL expressions is always enabled.")
	}
	if promQLExtendedRangeSelectors {
		logger.Warn("The -enable-promql-extended-range-selectors flag is deprecated and will be removed in a future version, extended range selectors in PromQL expressions are always enabled.")
	}

	if label == "" {
		fatal("-label flag cannot be empty")
	}

	if len(labelValues) == 0 && queryParam == "" && headerName == "" {
		queryParam = label
	}

	if len(labelValues) > 0 {
		if queryParam != "" || headerName != "" {
			fatal("at most one of -query-param, -header-name and -label-value must be set")
		}
	} else if queryParam != "" && headerName != "" {
		fatal("at most one of -query-param, -header-name and -label-value must be set")
	}

	upstreamURL, err := url.Parse(upstream)
	if err != nil {
		fatal("Failed to build parse upstream URL", "error", err)
	}

	if upstreamURL.Scheme != "http" && upstreamURL.Scheme != "https" {
		fatal("Invalid scheme for upstream URL, only 'http' and 'https' are supported", "upstream", upstream)
	}

	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)

	if (upstreamClientCert == "") != (upstreamClientKey == "") {
		fatal("both -upstream-client-cert and -upstream-client-key must be set")
	}

	opts := []injectproxy.Option{injectproxy.WithPrometheusRegistry(reg)}
	if upstreamCaCert != "" {
		opts = append(opts, injectproxy.WithUpstreamCaCert(upstreamCaCert))
	}

	if upstreamClientCert != "" {
		opts = append(opts, injectproxy.WithUpstreamClientCert(upstreamClientCert, upstreamClientKey))
	}

	if upstreamServerName != "" {
		opts = append(opts, injectproxy.WithUpstreamServerName(upstreamServerName))
	}

	if upstreamBasicAuthUsername != "" || upstreamBasicAuthPasswordFile != "" {
		if upstreamBearerTokenFile != "" {
			fatal("-upstream-bearer-token-file cannot be combined with -upstream-basic-auth-username or -upstream-basic-auth-password-file")
		}
		if upstreamBasicAuthUsername == "" || upstreamBasicAuthPasswordFile == "" {
			fatal("both -upstream-basic-auth-username and -upstream-basic-auth-password-file must be set")
		}
		opts = append(opts, injectproxy.WithUpstreamBasicAuth(upstreamBasicAuthUsername, upstreamBasicAuthPasswordFile))
	}

	if upstreamBearerTokenFile != "" {
		opts = append(opts, injectproxy.WithUpstreamBearerTokenFile(upstreamBearerTokenFile))
	}

	if enableLabelAPIs {
		opts = append(opts, injectproxy.WithEnabledLabelsAPI())
	}

	if len(unsafePassthroughPaths) > 0 {
		opts = append(opts, injectproxy.WithPassthroughPaths(strings.Split(unsafePassthroughPaths, ",")))
	}

	if insecureSkipVerify {
		opts = append(opts, injectproxy.WithInsecureSkipVerify())
	}

	if errorOnReplace {
		opts = append(opts, injectproxy.WithErrorOnReplace())
	}

	if rewriteHostHeader != "" {
		opts = append(opts, injectproxy.WithRewriteHostHeader(rewriteHostHeader))
	}

	if rulesWithActiveAlerts {
		opts = append(opts, injectproxy.WithActiveAlerts())
	}

	if labelMatchersForRulesAPI {
		opts = append(opts, injectproxy.WithLabelMatchersForRulesAPI())
	}

	if regexMatch {
		if len(labelValues) > 0 {
			if len(labelValues) > 1 {
				fatal("Regex match is limited to one label value")
			}

			compiledRegex, err := regexp.Compile(labelValues[0])
			if err != nil {
				fatal("Invalid regexp", "error", err)
			}

			if compiledRegex.MatchString("") {
				fatal("Regex should not match empty string")
			}
		}

		opts = append(opts, injectproxy.WithRegexMatch())
	}

	if promQLExperimentalFunctions {
		opts = append(opts, injectproxy.WithPromqlExperimentalFunctions())
	}

	if promQLBinopFillModifiers {
		opts = append(opts, injectproxy.WithPromqlBinopFillModifiers())
	}

	if httpTimeout > 0 {
		opts = append(opts, injectproxy.WithHTTPTimeout(httpTimeout))
	}

	var extractLabeler injectproxy.ExtractLabeler
	switch {
	case len(labelValues) > 0:
		// Sort once so that requests don't need to sort or copy the values.
		slices.Sort(labelValues)
		extractLabeler = injectproxy.StaticLabelEnforcer(labelValues)
	case queryParam != "":
		extractLabeler = injectproxy.HTTPFormEnforcer{ParameterName: queryParam, QueryOnly: queryParamOnly}
	case headerName != "":
		extractLabeler = injectproxy.HTTPHeaderEnforcer{Name: http.CanonicalHeaderKey(headerName), ParseListSyntax: headerUsesListSyntax}
	}

	var g run.Group
	{
		// Run the insecure HTTP server.
		routes, err := injectproxy.NewRoutes(upstreamURL, label, extractLabeler, opts...)
		if err != nil {
			fatal("Failed to create injectproxy Routes", "error", err)
		}

		mux := http.NewServeMux()
		mux.Handle("/", routes)

		l, err := net.Listen("tcp", insecureListenAddress)
		if err != nil {
			fatal("Failed to listen on insecure address", "error", err)
		}

		srv := &http.Server{Handler: mux}

		g.Add(func() error {
			slog.Info("Listening insecurely", "address", l.Addr().String())
			if err := srv.Serve(l); err != nil && err != http.ErrServerClosed {
				slog.Error("Server stopped", "error", err)
				return err
			}
			return nil
		}, func(error) {
			srv.Close()
		})
	}

	if internalListenAddress != "" {
		// Run the internal HTTP server.
		h := internalserver.NewHandler(
			internalserver.WithName("Internal prom-label-proxy API"),
			internalserver.WithPrometheusRegistry(reg),
			internalserver.WithPProf(),
		)
		// Run the HTTP server.
		l, err := net.Listen("tcp", internalListenAddress)
		if err != nil {
			fatal("Failed to listen on internal address", "error", err)
		}

		srv := &http.Server{Handler: h}

		g.Add(func() error {
			slog.Info("Listening for metrics and pprof", "address", l.Addr().String())
			if err := srv.Serve(l); err != nil && err != http.ErrServerClosed {
				slog.Error("Internal server stopped", "error", err)
				return err
			}
			return nil
		}, func(error) {
			srv.Close()
		})
	}

	g.Add(run.SignalHandler(context.Background(), syscall.SIGINT, syscall.SIGTERM))

	if err := g.Run(); err != nil {
		if !errors.As(err, &run.SignalError{}) {
			fatal("Server stopped", "error", err)
		}
		slog.Info("Caught signal; exiting gracefully...")
	}
}
