# Dataleaf

A Go service for reading selected fields from source systems. It streams row batches and, for supported incremental reads, a checkpoint when the read completes. The service has no destination database or credential store.

## Run locally

Use Go 1.26 or later and run `go run .`. On a loopback address no token is needed; otherwise set `DATALEAF_TOKEN` to a random service token. The default address is `127.0.0.1:8081`. Set `DATALEAF_ADDR` to change it, and `DATALEAF_LOG_LEVEL=debug` to log the underlying source errors while troubleshooting.

| Variable | Default | Meaning |
|---|---|---|
| `DATALEAF_TOKEN` | required | Service token. Use a comma-separated list to rotate: every listed token is accepted, so add the new one, move callers, then remove the old one. |
| `DATALEAF_ADDR` | `127.0.0.1:8081` | Listen address. |
| `DATALEAF_MAX_CONCURRENT` | `16` | Concurrent reads. Extra requests get HTTP 503. |
| `DATALEAF_SHUTDOWN_SECONDS` | `30` | Grace period for in-flight reads on SIGTERM. Afterwards reads are cancelled and the server closes. |
| `DATALEAF_ENABLE_SAP_S4HANA` | unset | Set to `true` to register `sap_s4hana`. |
| `DATALEAF_ALLOW_PRIVATE` | `true` | Database connectors may reach loopback, private and link-local addresses. Set `false` to block them. |

Each request is logged as JSON (`slog`) with request id, method, path, connector, status and duration. Bodies and credentials are never logged. The request id is returned in the `X-Request-Id` header.

The API accepts source credentials and can reach private databases. Give the service token to trusted callers. Bind it to a private interface and use a TLS proxy if traffic leaves the host. Use read-only credentials for the source.

**Database address policy.** The Postgres and SQL Server connectors check the resolved IP of every connection attempt (so DNS rebinding is covered). With `DATALEAF_ALLOW_PRIVATE=false` they refuse loopback, private (RFC 1918, `fc00::/7`), link-local (`169.254.0.0/16`, including the cloud metadata IP) and unspecified addresses. The default is `true` because private databases are a supported use case, so anyone holding a service token can make the service connect to internal hosts. Set it to `false` when only public databases are needed. HTTP connectors are not covered by this setting.

## Fetch selected fields

Send `POST /v1/read` with `Authorization: Bearer <service token>` and a JSON body. This example selects two Salesforce fields.

```json
{
  "connector": "salesforce",
  "resource": "Opportunity",
  "fields": ["Id", "Amount"],
  "strict_projection": true,
  "options": {"mode": "full"},
  "credentials": {
    "instance_url": "example.my.salesforce.com",
    "client_id": "your-client-id",
    "client_secret": "your-client-secret"
  }
}
```

`batch_size` defaults to 500 and accepts up to 5,000 rows. `key` names the source field that uniquely identifies a record. Readers that track changes (the CRM connectors) require it to be one of the requested `fields`. Full-read connectors ignore it. A source may return structural metadata and fields needed to track changes. `projection_at_source` indicates whether the source honored the field selection. `strict_projection` rejects connectors that require a wider upstream read. `velosity` and `sap_fieldglass` always read full records and filter in the service, so they cannot honor `strict_projection` and fail with 422 when it is set.

The response streams newline-delimited JSON. A read succeeds only when it delivers a `page` frame whose `complete` field is `true`. An `error` frame or a disconnected stream without that page indicates an incomplete read. Commit the resulting data before saving the terminal `checkpoint`. Store checkpoints separately for each source connection, resource, and field selection. An expired checkpoint returns HTTP 409 before streaming starts, or an error frame with `status: 409` during a stream.

```json
{"type":"page","page":{"rows":[{"Id":"006example","Amount":1200}],"complete":false,"projection_at_source":true}}
{"type":"page","page":{"rows":[],"complete":true,"projection_at_source":true}}
```

## Other operations

All operations use the same bearer token and return the errors listed below. Credentials follow the same field names as `/v1/read`.

| Endpoint | Purpose |
|---|---|
| `POST /v1/test` | Check that the credentials work and the source is reachable. Returns `{"ok": true}`. |
| `POST /v1/describe` | List the source's resources. Resources named in `resources` (or, when empty, the connector's recommended set) are described in full: fields with types, identifiers, unique keys, declared references and how the resource can be re-read (`sync`: `full`, `watermark` or `change_feed`). |
| `POST /v1/lookup` | Find records by key without reading a resource: send `resource`, `keys` (field names) and up to 200 `values` tuples. Each tuple gets a `count` and whether it is `exact`, and up to three matching records are returned as evidence. |

`/v1/read` also accepts `limit` to return only the first rows. The stream then ends with a complete page marked `"truncated": true` when the source had more, and carries no checkpoint. Use it for samples.

A connector that does not support an operation answers HTTP 501.

## Errors

Failures before streaming use these HTTP statuses. After streaming starts, the same status arrives in a final `error` frame.

| Status | Meaning |
|---|---|
| 400 | Malformed request JSON, unknown fields, or a body over 256 KiB. |
| 401 | Missing or invalid service token. |
| 501 | The connector does not support that operation (`test`, `describe` or `lookup`). |
| 404 | `connector unavailable`: unknown connector ID, or one that is disabled. `sap_s4hana` answers 404 unless `DATALEAF_ENABLE_SAP_S4HANA=true`. |
| 409 | The checkpoint expired. Start a fresh baseline. |
| 422 | Invalid request, or the source refused it: `source rejected the credentials` (source 401), `source denied access: check scopes or permissions` (403), `source object or endpoint was not found` (404), `source rejected the request: check the selected fields` (400), or `source cannot limit the response to the selected fields` (strict projection). |
| 502 | The source failed or the read ended before completion. |
| 503 | Too many concurrent reads (`Retry-After` is set), or the source rate limit (429) persisted after retries. |
| 504 | The read timed out (15 minutes). |

## Connectors

| Connector ID | Fetch support |
|---|---|
| `postgres`, `azure_sql` | Select named columns from a `schema.table` and stream a full read. See below. |
| `salesforce`, `hubspot`, `linear` | Projected full reads and incremental reads for supported objects |
| `ms_dataverse` | Projected full reads and native change tracking for enabled collections |
| `netsuite` | REST record reads with field selection and watermark support where available. Nested fields can require returning the parent field. |
| `workday_rest`, `sap_fieldglass`, `velosity` | Full reads followed by field selection in the service |
| `sap_s4hana` | Projected OData v2 full reads. Set `DATALEAF_ENABLE_SAP_S4HANA=true` to enable the adapter. |

**Postgres.** Connections use `sslmode=verify-full` by default. The optional credential `sslmode` may relax it deliberately to `disable`, `allow`, `prefer`, `require` or `verify-ca`. Reads run in a `READ ONLY` transaction with `statement_timeout` of 10 minutes and `idle_in_transaction_session_timeout` of 5 minutes.

**SQL Server and Azure SQL.** Connections are encrypted with certificate verification, require SQL Server 2022 or later (or Azure SQL), and set `ApplicationIntent=ReadOnly`. That setting only routes to a readable replica; it does not stop writes. Use credentials limited to read access.

Credentials follow each source system's own field names. Omit `options.mode` to use the connector's default behavior, or set it to `full` for a full read. NetSuite and Workday accept `options["type.<field>"] = "json"` to preserve structured values for that field. The service currently accepts field selection and connector-supported incremental filters. A general-purpose filter API is a separate feature.

Dataleaf covers source reads, discovery, samples and key lookups. Scheduling and destination writes belong to the caller.

Per-connector setup notes: [Workday](docs/workday.md) and [SAP S/4HANA](docs/saps4hana.md).

## Checks

Run `go test ./...` and `go vet ./...`. The API connector tests use local fixtures with mock transports. Vendor tenants and SQL Server require separate integration verification before production use.
