## Unreleased

* [FEATURE] Add the `-upstream-basic-auth-username`, `-upstream-basic-auth-password-file` and `-upstream-bearer-token-file` flags to authenticate to the upstream. The credentials are read from files, picked up again when the files change, and replace any `Authorization` header sent by the client. #474
* [CHANGE] Arithmetic for durations and extended range selectors in PromQL expressions are now always enabled with no way to disable them (matching with Prometheus >= v3.16.0). The `-enable-promql-duration-expression-parsing` and `-enable-promql-extended-range-selectors` flags are deprecated and will be removed in a future version. #454
* [BUGFIX] Return a 400 error instead of an empty 200 response when a `match[]` parameter in the POST body of the `/api/v1/series` and `/api/v1/labels` endpoints can't be parsed.
* [BUGFIX] Return the `groupNextToken` field in the `/api/v1/rules` response so that clients using the `group_limit` parameter get all rule groups.
* [BUGFIX] Fix a data race on the label values when more than one `-label-value` flag is set. Concurrent requests sorted the shared list in place. #458

## 0.16.2 / 2026-11-04

Maintenance release because the CI workflow failed to publish the `v0.16.1` container images.

## 0.16.1 / 2026-11-02

Maintenance release because the CI workflow failed to publish the `v0.16.0` container images.

## 0.16.0 / 2026-10-28

* [FEATURE] Add the `-query-param-only` flag to extract the tenant label from the URL query string only and reject non-empty POST form values for that parameter. Use with authorization proxies that SAR URL query values only (e.g. kube-rbac-proxy `byQueryParameter`). Effective only when `-query-param` is used; otherwise ignored.
* [ENHANCEMENT] Enforce `match[]` parameters in URL query and POST body independently. #438
* [ENHANCEMENT] Wrap errors for Alertmanager API endpoints as JSON strings (similar to the upstream Alertmanager API format). #436

## 0.15.1 / 2026-07-31

* [FEATURE] Add the `-http-timeout` flag. #419

## 0.15.0 / 2026-07-30

* [FEATURE] Add `-rewrite-host-header-to` flag to override the `Host` header in the requests forwarded to upstream (the proxy also adds the `X-Forwarded-Host` and `X-Forwarded-Proto` headers). #383
* [ENHANCEMENT] Add `-log.format` and `-log.level` flags. #346

## 0.14.0 / 2026-06-23

* [FEATURE] Add the `-upstream-client-cert`, `-upstream-client-key` and `-upstream-server-name` flags to configure the TLS connection of the upstream server. #377

## 0.13.0 / 2026-04-21

* [FEATURE] Add the `-insecure-skip-verify` flag to bypass the TLS verification of the upstream server. #335
* [FEATURE] Add the `-upstream-ca-cert` flag to provide the Certificate Authority's certificate of the upstream server. #340
* [FEATURE] Add the `-enable-promql-extended-range-selectors` flag to support extended range selectors in PromQL expressions. #358
* [FEATURE] Add the `-enable-promql-binop-fill-modifiers` flag to support binary operation fill modifiers in PromQL expressions. #358

## 0.12.1 / 2025-09-11

* [BUGFIX] Don't panic on `error-on-replace` with multiple values. #300

## 0.12.0 / 2025-08-06

* [ENHANCEMENT] Add the `-enable-promql-duration-expression-parsing` flag to support arithmetic for durations in PromQL expressions. #297
* [ENHANCEMENT] Add the `-enable-promql-experimental-functions` flag to support experimental functions in PromQL expressions. #297
* [ENHANCEMENT] Add the `-enable-label-matchers-for-rules-api` flag to filter rules using label matchers. #295

## 0.11.1 / 2025-05-12

Rebuild with the latest Go compiler (`go1.24.3`).

## 0.11.0 / 2024-08-07

* [CHANGE] Return a 400 response code when the upstream response can't be modified. #228
* [CHANGE] Make `-error-on-replace` more cooperating. #233
* [FEATURE] Add the `-rules-with-active-alerts` flag to return rules with matching active alerts. #237

## 0.10.0 / 2024-06-12

* [FEATURE] Add the `header-uses-list-syntax` flag to split the tenant header value on commas. #223
* [ENHANCEMENT] Support regex matcher for non-query Prometheus endpoints. #226

## 0.9.0 / 2024-06-04

* [ENHANCEMENT] Update /api/v1/{rules,alerts} responses. #214

## 0.8.1 / 2024-01-28

Internal change for library compatibility. No user-visible changes.

* [CHANGE] Don't rely on slice labels #184

## 0.8.0 / 2024-01-02

* [FEATURE] Add the `--regex-match` flag to filter with a regexp matcher. #171

## 0.7.0 / 2023-06-15

* [FEATURE] Support filtering on multiple label values. #115

## 0.6.0 / 2023-01-04

* [FEATURE] Add the `--header-name` flag to pass the label value via HTTP header. #118
* [FEATURE] Add the `--internal-listen-address` flag to expose Prometheus metrics. #121
* [FEATURE] Add the the `--label-value` flag to set the label value statically. #116

## 0.5.0 / 2022-06-14

* [ENHANCEMENT] Add `/healthz` endpoint for (Kubernetes) probes. #106

## 0.4.0 / 2021-10-05

* [ENHANCEMENT] Support HTTP POST for /api/v1/labels endpoint. #70
* [FEATURE] Add `--error-on-replace` flag (defaults to `false`) to return an error if a label value would otherwise be siltently replaced. #67
* [ENHANCEMENT] Add label enforce support for the new query_exemplars API. #65

## 0.3.0 / 2021-04-16

* [FEATURE] Add support for /api/v1/series, /api/v1/labels and /api/v1/label/<name>/values endpoints (Prometheus/Thanos). #49
* [FEATURE] Add `-passthrough-paths` flag (empty by default), which allows exposing chosen resources from upstream without enforcing (e.g Prometheus UI). #48
* [ENHANCEMENT] Add support for queries via HTTP POST. #53

## 0.2.0 / 2020-10-08

* [FEATURE] Add support for /api/v1/rules (Prometheus/Thanos). #16
* [FEATURE] Add support for /api/v1/alerts (Prometheus/Thanos). #18
* [FEATURE] Add support for /api/v2/silences (Alertmanager). #20
* [ENHANCEMENT] Enforce validity of the `-label` and `-upstream` CLI arguments. #33
* [ENHANCEMENT] Allow multiple enforcement matchers. #39
* [BUGFIX] Decompress gzipped response if needed. #35

## 0.1.0 / 2018-10-24

Initial release.
