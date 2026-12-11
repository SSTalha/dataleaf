<p align="center"><img src="docs/logo.svg" width="560" alt="Dataleaf"></p>

<p align="center">
  <b>Read only the fields you ask for, from the systems that hold them.</b><br>
  A small, stateless Go service for field-level reads, discovery, samples and key lookups.
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#api">API</a> ·
  <a href="#connectors">Connectors</a> ·
  <a href="#configuration">Configuration</a> ·
  <a href="#development">Development</a>
</p>

---

## What it is

Most data tools copy whole tables or streams. Dataleaf answers one request at a time: you name a connector, a resource and the fields you want, and it streams back just those rows.

- **Field-level.** You choose the fields. Where the source API supports projection, only those fields leave the source.
- **Stateless.** Credentials arrive with each request and nothing is stored. Incremental reads work through a checkpoint that the caller keeps.
- **More than a sync.** Besides reads, it can test credentials, describe a source's resources and fields, and check whether specific keys exist.
- **Light to run.** One Go binary. No database, queue or scheduler.

Dataleaf covers source reads, discovery, samples and key lookups. Scheduling and destination writes belong to the caller.

## Quick start

You need Go 1.26 or later.

```sh
go run .
```

It listens on `127.0.0.1:8081`. On a loopback address no token is needed, so this is all a local setup takes. Check that it is up:

```sh
curl -i http://127.0.0.1:8081/healthz   # 204 No Content
```

Then read two fields (this example uses Salesforce):

```sh
curl -N http://127.0.0.1:8081/v1/read -d '{
  "connector": "salesforce",
  "resource": "Opportunity",
  "fields": ["Id", "Amount"],
  "credentials": {
    "instance_url": "example.my.salesforce.com",
    "client_id": "your-client-id",
    "client_secret": "your-client-secret"
  }
}'
```

To run on any other address, set `DATALEAF_TOKEN` first. See [Configuration](#configuration).

## API

All endpoints are `POST` with a JSON body. Outside a loopback address they need `Authorization: Bearer <service token>`. Credentials follow each source system's own field names.

| Endpoint | Purpose |
|---|---|
| [`/v1/read`](#read) | Stream the selected fields of a resource, as full or incremental reads. |
| [`/v1/test`](#test-describe-and-lookup) | Check that the credentials work and the source is reachable. |
| [`/v1/describe`](#test-describe-and-lookup) | List a source's resources and describe chosen ones in full. |
| [`/v1/lookup`](#test-describe-and-lookup) | Check whether specific keys exist, without reading a resource. |

A connector that does not support an operation answers HTTP 501. Every request is logged as JSON with its request id, and the id is returned in the `X-Request-Id` header.

### Read

`POST /v1/read`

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

| Field | Meaning |
|---|---|
| `batch_size` | Rows per page. Defaults to 500, up to 5,000. |
| `key` | The source field that uniquely identifies a record. Connectors that track changes (the CRM connectors) require it to be one of the requested `fields`. Full-read connectors ignore it. |
| `limit` | Return only the first rows. The stream then ends with a complete page marked `"truncated": true` when the source had more, and carries no checkpoint. Use it for samples. |
| `options.mode` | `full`, `watermark` or `change_feed`. Omit it to use the connector's default. NetSuite and Workday also accept `options["type.<field>"] = "json"` to keep a structured value as JSON. |
| `strict_projection` | Reject connectors that must read wider than the selection from the source. `velosity` and `sap_fieldglass` always read full records and filter in the service, so they fail with 422 when it is set. |

The response streams newline-delimited JSON:

```json
{"type":"page","page":{"rows":[{"Id":"006example","Amount":1200}],"complete":false,"projection_at_source":true}}
{"type":"page","page":{"rows":[],"complete":true,"projection_at_source":true}}
```

`projection_at_source` says whether the source honoured the field selection. A source may also return structural metadata and fields needed to track changes.

**A read succeeds only when a `page` frame with `complete: true` arrives.** An `error` frame, or a stream that ends without that page, means the read is incomplete.

### Incremental reads

Dataleaf keeps no state, so the caller carries it:

1. The final `complete` page carries a `checkpoint`.
2. Commit the rows to your destination, then save the checkpoint. Store it separately for each source connection, resource and field selection.
3. Send the checkpoint with the next request to read only what changed.

An expired checkpoint returns HTTP 409 before streaming starts, or an error frame with `status: 409` during a stream. Start a fresh baseline when that happens.

Each resource is read in one of three ways, and `/v1/describe` reports which:

| `sync` | Meaning |
|---|---|
| `full` | Read everything every time. |
| `watermark` | Read rows modified since a timestamp. |
| `change_feed` | Use the source's own change tracking. |

### Test, describe and lookup

| Endpoint | What it does |
|---|---|
| `POST /v1/test` | Returns `{"ok": true}` when the credentials work. |
| `POST /v1/describe` | Lists the source's resources. Resources named in `resources` (or, when empty, the connector's recommended set) are described in full: fields with types, identifiers, unique keys, declared references and how the resource can be re-read (`sync`). |
| `POST /v1/lookup` | Send `resource`, `keys` (field names) and up to 200 `values` tuples. Each tuple gets a `count` and whether it is `exact`, and up to three matching records come back as evidence. |

### Errors

Failures before streaming use these HTTP statuses. After streaming starts, the same status arrives in a final `error` frame.

| Status | Meaning |
|---|---|
| 400 | Malformed request JSON, unknown fields, or a body over 256 KiB. |
| 401 | Missing or invalid service token. |
| 404 | `connector unavailable`: unknown connector ID, or one that is disabled. `sap_s4hana` answers 404 unless `DATALEAF_ENABLE_SAP_S4HANA=true`. |
| 409 | The checkpoint expired. Start a fresh baseline. |
| 422 | Invalid request, or the source refused it: `source rejected the credentials` (source 401), `source denied access: check scopes or permissions` (403), `source object or endpoint was not found` (404), `source rejected the request: check the selected fields` (400), or `source cannot limit the response to the selected fields` (strict projection). |
| 501 | The connector does not support that operation (`test`, `describe` or `lookup`). |
| 502 | The source failed or the read ended before completion. |
| 503 | Too many concurrent reads (`Retry-After` is set), or the source rate limit (429) persisted after retries. |
| 504 | The read timed out (15 minutes). |

## Connectors

| Connector ID | Reads | Sync | Describe | Lookup | Tested live |
|---|---|---|---|---|---|
| `postgres`, `azure_sql` | Named columns of a `schema.table` | `full` | Yes | Yes | Postgres |
| `salesforce` | Projected | `watermark` | Yes | Yes | Yes |
| `hubspot` | Projected | `watermark` | Yes | Yes | Yes |
| `linear` | Projected | `watermark` | Yes | Yes | Yes |
| `ms_dataverse` | Projected | `change_feed` where enabled, otherwise `full` | Yes | Yes | No |
| `netsuite` | REST records with field selection | `watermark` where available, otherwise `full` | Yes | By ID | No |
| `workday_rest` | Full reads, filtered in the service | `full` | Yes | No | Yes |
| `sap_fieldglass` | Full reads, filtered in the service | `full` | Yes | No | No |
| `velosity` | Full reads, filtered in the service | `full` | Yes | Yes | Yes |
| `sap_s4hana` | Projected OData v2 | `full` | Yes | Yes | No |

"Tested live" means checked against a real account or server. The others are covered by tests with local fixtures and mock transports and still need a first run against a real tenant before production use.

`sap_s4hana` is off by default. Set `DATALEAF_ENABLE_SAP_S4HANA=true` to enable it.

### Notes

**Postgres.** Connections use `sslmode=verify-full` by default. The optional credential `sslmode` can relax it deliberately to `disable`, `allow`, `prefer`, `require` or `verify-ca`. A local server without TLS needs `disable`. Reads run in a `READ ONLY` transaction with a `statement_timeout` of 10 minutes and an `idle_in_transaction_session_timeout` of 5 minutes.

**SQL Server and Azure SQL.** Connections are encrypted with certificate verification, require SQL Server 2022 or later (or Azure SQL), and set `ApplicationIntent=ReadOnly`. That setting only routes to a readable replica; it does not stop writes. Use credentials limited to read access. Azure SQL's firewall must allow the address Dataleaf connects from.

**Setup guides.** [Workday](docs/workday.md) and [SAP S/4HANA](docs/saps4hana.md) cover what a source admin has to set up.

## Configuration

Dataleaf is configured with environment variables.

| Variable | Default | Meaning |
|---|---|---|
| `DATALEAF_TOKEN` | none | Service token. Optional on a loopback address and required on any other. Use a comma-separated list to rotate: every listed token is accepted, so add the new one, move callers, then remove the old one. |
| `DATALEAF_ADDR` | `127.0.0.1:8081` | Listen address. |
| `DATALEAF_MAX_CONCURRENT` | `16` | Concurrent reads. Extra requests get HTTP 503. |
| `DATALEAF_SHUTDOWN_SECONDS` | `30` | Grace period for in-flight reads on SIGTERM. Afterwards reads are cancelled and the server closes. |
| `DATALEAF_LOG_LEVEL` | `info` | Set to `debug` to log the underlying source error behind a failed request. That text can name hosts and users, so use it for troubleshooting only. |
| `DATALEAF_ENABLE_SAP_S4HANA` | unset | Set to `true` to register `sap_s4hana`. |
| `DATALEAF_ALLOW_PRIVATE` | `true` | Database connectors may reach loopback, private and link-local addresses. Set `false` to block them. |

Logs are JSON (`slog`) with request id, method, path, connector, status and duration. Bodies and credentials are never logged.

### Security

- The API accepts source credentials and can reach private databases. Give the service token only to trusted callers, bind Dataleaf to a private interface, and put a TLS proxy in front if traffic leaves the host.
- Use read-only credentials for every source.
- Without a token, Dataleaf only starts on a loopback address. It refuses to start unauthenticated on any other.
- **Database address policy.** The Postgres and SQL Server connectors check the resolved IP of every connection attempt, so DNS rebinding is covered. With `DATALEAF_ALLOW_PRIVATE=false` they refuse loopback, private (RFC 1918, `fc00::/7`), link-local (`169.254.0.0/16`, including the cloud metadata IP) and unspecified addresses. The default is `true` because private databases are a supported use case, which means anyone holding a service token can make the service connect to internal hosts. Set it to `false` when only public databases are needed. HTTP connectors are not covered by this setting.

## Development

```sh
go test ./...
go vet ./...
```

| Path | Contents |
|---|---|
| `main.go` | The server entry point. |
| `core/` | The shared contract: request and page types, `Reader`, `Describer`, `Tester` and `Looker`. |
| `connectors/` | One package per source, plus shared helpers. |
| `internal/service/` | HTTP handlers, streaming, limits and error mapping. |
| `internal/upstream/` | HTTP client, retries and upstream error types. |
| `docs/` | The logo and per-connector setup guides. |

The connector tests use local fixtures with mock transports. Vendor tenants and SQL Server still need their own integration checks before production use.
