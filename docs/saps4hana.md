# SAP S/4HANA Cloud connector (`sap_s4hana`)

**Status: built, but switched off.** It has never run against a customer's system, so Dataleaf answers 404 for it
unless it is enabled. Turn it on when a client gives you a communication user.

## Turning it on for a client

1. Ask the client's SAP admin for the four things under *What the client's SAP admin sets up* below.
2. Start Dataleaf with `DATALEAF_ENABLE_SAP_S4HANA=true`. A calling application may have its own switch too (Epeos
   keeps one in `connectors/registry.py`).
3. Call `/v1/test` with host, user, password, and `services` if the user cannot list the catalog, then run the first
   real checks listed under *Not checked against a live system*.

Reads SAP S/4HANA Cloud through its OData V2 API services. Public Edition gives no database access, so the APIs are
the only way in.

No SAP object is written down in the code. Every entity set of the connection's services is an object, and its keys,
fields, types and labels come from the service's own `$metadata`.

## What the client's SAP admin sets up

1. **Maintain Communication Users**: create a user and keep its password.
2. **Communication Systems**: create a system and add that user under *Users for Inbound Communication*
   (authentication: user name and password).
3. **Communication Arrangements**: one per scenario whose data should be read (Business Partner is `SAP_COM_0008`),
   linked to that system. The arrangement page shows the service URLs.
4. Send Dataleaf: the system address (`host`), `username`, `password`, and the service names (the last part of each service
   URL, such as `API_BUSINESS_PARTNER`).

The address may be the one people sign in at (`my123456.s4hana.cloud.sap`); APIs answer on `my123456-api...`, and the
connector switches to it. Only SAP's own S/4HANA Cloud domains are accepted, because the password is sent there.

## How a caller picks objects

The credentials need only the address, user and password. `/v1/describe` then works in three steps:

1. With no names, it lists the services the user can reach, with SAP's description. One call to SAP's service catalog,
   and no metadata is read yet.
2. Naming a service path reads that one service's `$metadata` and lists its entity sets. Only the services named are
   ever read.
3. Naming `<service>/<set>` describes just that set in full (fields, types, keys).

A resource name is `<service>/<set>`, so a saved object finds its service again without reading any other.

**Services given in the credentials** (names, paths or pasted URLs, comma separated) replace the catalog: only those are
listed, and each must answer or the test names the one that failed.

**Without that list**, SAP's service catalog (`/sap/opu/odata/IWFND/CATALOGSERVICE;v=2`) is read. The user needs an
arrangement that includes it (`SAP_COM_0449`, `SAP_COM_0087` or `SAP_COM_0184`); otherwise the caller must send the
services in the credentials.

## How records are read

| | |
| --- | --- |
| Sync | Full refresh. Each run reads every record, in pages of 1,000 in key order; SAP's own next-page links are followed. |
| Fields | Plain values only. Binary values, complex types and navigation properties are not offered. |
| Keys | A key with several parts (`SalesOrder` + `SalesOrderItem`) gets one identifier column, `RecordKey`, the parts joined with a vertical bar. |
| Values | `/Date(ms)/` becomes a date or a UTC date-time; `Edm.Int64` and decimals sent as text become numbers. |
| Lookups | `/v1/lookup` by text, whole-number and GUID fields that SAP marks filterable, 15 keys per request. |

## Not built yet

- **Incremental sync.** SAP names and types its last-change fields differently per service and does not list deleted
  records, so one watermark rule cannot be trusted for every object.
- **OData V4 services** (`/sap/opu/odata4/...`). They are refused with a clear message.
- **OAuth.** Only a communication user with a password.
- **Links between objects.** `$metadata` declares them (navigation properties); they are not read yet.
- **S/4HANA private edition and on-premise hosts**, which use customer domains.

## Not checked against a live system

Built from SAP's documentation and tested with recorded response shapes and a real SAP metadata file. Sign-in, the
service catalog, paging, error codes and how long a large object takes all still need a first run against a real tenant.
