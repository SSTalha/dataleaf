# Workday connector (`workday_rest`)

Reads Workday through its REST API. Report-as-a-Service (custom reports) is a different connector and is not part of this one.

## What the client's Workday admin sets up

1. **Register API Client for Integrations**: tick **Non-Expiring Refresh Tokens** and select only the scopes in the table below.
2. **Manage Refresh Tokens for Integrations**: generate a refresh token for the API client. The user it is generated for needs permission to view the data.
3. Send Dataleaf: `host`, `tenant`, `client_id`, `client_secret`, `refresh_token` as the request's credentials. Dataleaf stores nothing; the caller keeps them.

## Data Dataleaf reads

| Object | Workday API | Scope the API client needs | Sync |
| --- | --- | --- | --- |
| Workers | `staffing/v7/workers` (with `includeTerminatedWorkers=true`) | Staffing | Full refresh |
| Jobs | `staffing/v7/jobs` | Staffing | Full refresh |
| Job families | `staffing/v7/jobFamilies` (read twice: active, then `inactive=true`) | Jobs & Positions | Full refresh |
| Job profiles | `staffing/v7/jobProfiles` (with `includeInactive=true`) | Jobs & Positions | Full refresh |

Workers include terminated workers, and job profiles include inactive ones. Workday leaves both out unless asked, and
a full refresh would then treat anything that becomes terminated or inactive as deleted. Job families need two reads
because Workday's `inactive=true` returns only the inactive ones.

## Nested values

Columns are learned from the first 100 records of the object, so they follow what the tenant returns. A nested value
is offered by `describe`, and the caller chooses how to keep it (logic in `connectors/workday/discover.go`):

- **A list** (`additionalJobs`, `jobProfiles`) is one `json` column holding the whole list. Chosen by default.
- **An object** (`person`, `primaryJob`) is offered **whole** as a `json` column and **by its plain parts** as ordinary
  columns (`person.email`). Every key at the root of the object is offered, whatever its type: a
  part that is itself an object or a list (`primaryJob.location`) is one `json` column. Nothing deeper is offered.
  A whole object is never recommended. By default only its readable name is recommended (`primaryJob.descriptor`),
  when it has one.
- A whole-value column names the keys at its root in its description; what is inside those keys is not listed. Choosing parts is easier to filter and query.

## Checked on the dev tenant, not added

| Endpoint | Result |
| --- | --- |
| `staffing/v7/supervisoryOrganizations` | Denied with Staffing and Jobs & Positions. Needs another scope (likely Organizations and Roles) or the `View: Supervisory Organization` permission for the refresh-token user. |
| `staffing/v7/jobChanges`, `organizationAssignmentChanges` | HTTP 405 on a plain GET; they are not readable as collections. |
| `person/v4/people` | Not a list: it looks a person up by `universal_ID`, so it returns nothing without one. A worker's `person` already carries the person id, email and phone. |

## Adding more data for a client

1. Add the object to `collectionList` in `connectors/workday/describe.go` (its API, label, singular name and any query
   switch Workday needs; a list of variants means several reads that are combined), and make sure `read.go` can reach it.
2. Add a row to the table above, with the scope it needs.
3. The client adds that scope to the API client in Workday. A missing scope shows as HTTP 403 from `/v1/describe` or `/v1/read`.

Workday's workers endpoint has no change filter and no field selection (checked in Workday's own API reference), so
every run reads all records and keeps only the chosen columns.

Not built yet: incremental sync (Workday's change feeds differ per object), links between objects, lookups by key,
and a list as its own table (one row per item).

## API

See the main README for `/v1/test`, `/v1/describe`, `/v1/lookup` and `/v1/read`. Workday supports test, describe and read; it has no key lookup.
