# Audit subscriber upload diagnostics

**Status** — built in the [batch writer](../../ops/zenoh-trial-peers/audit-subscriber/src/writer.rs).

After the S3 client finishes its retries, the writer logs one error for a
failed batch. The fields `events` and `replay` identify the batch size and
sink. The writer counts failed batches and dropped events separately for
each sink. A successful retry produces no terminal failure or drop.

| Field | Meaning |
|---|---|
| `error` | Failure category. A service response differs from a transport, timeout, construction, or response-processing failure. The fallback is `unknown`. |
| `s3_code` | A recognized service code, or `unknown` for a missing or unrecognized service code. Omitted for other categories. |
| `http_status` | Numeric status when the SDK retained an HTTP response. |

## Security decision to allowlist service codes

Proposed goatcore **ADR 1381 — Audit upload logs allowlist service codes** records the alternatives,
security trade-offs and criteria for revisiting this decision.

The allowlist is an intentional security control. The storage endpoint
controls every field in its error response. Even the code can contain
credentials, signed request data or audit records. Omitting the message
alone would still let an endpoint copy sensitive data into operational logs.

The writer matches the code exactly and emits a fixed local label. Missing
and unrecognized codes produce `unknown`. The failure category and HTTP
status, when available, still help operators investigate. This deliberately
sacrifices detail for new provider errors to keep arbitrary endpoint text
out of the failure event. Never log the raw code, message or SDK error chain
as a fallback.

Expand the allowlist only when a specific operational need justifies a
distinct diagnostic. Verify the provider's code, explain what action it
changes for the operator, and add a fixed mapping, a table entry and tests
for both sinks together. Retain the unknown-code and disclosure tests.

## Approved service codes

The writer recognizes 22 exact, case-sensitive values. This local allowlist
covers common upload failures and storage limits. The
[AWS S3 error reference](https://docs.aws.amazon.com/AmazonS3/latest/API/API_Error.html)
lists additional codes. Even a valid S3 code such as `InvalidArgument` becomes
`unknown` unless explicitly approved. The five `XMinio` entries come from
[MinIO's error definitions](https://github.com/minio/minio/blob/master/cmd/api-errors.go).
The generic quota and availability labels support compatible endpoints.

| `s3_code` | What to check |
|---|---|
| `AccessDenied` | Check write permissions and bucket policy for the destination. |
| `InvalidAccessKeyId` | Verify the configured access key is active on this endpoint. |
| `SignatureDoesNotMatch` | Check signing credentials, region and request changes in transit. |
| `ExpiredToken` | Check temporary credential expiration and refresh. |
| `NoSuchBucket` | Verify the bucket exists on the configured endpoint. |
| `QuotaExceeded` | Check the storage provider's quota and current usage. |
| `XMinioAdminBucketQuotaExceeded` | Check the MinIO bucket's quota and usage. |
| `XMinioStorageFull` | Check free capacity across the MinIO storage pool. |
| `AuthorizationHeaderMalformed` | Check the signing region and authorization header format. |
| `RequestTimeTooSkewed` | Compare the subscriber and storage server clocks and check time synchronization. |
| `InvalidBucketName` | Check the configured bucket name against provider naming rules. |
| `PermanentRedirect` | Check that the endpoint serves the destination bucket’s region. |
| `BadDigest` | Check for a checksum mismatch and changes to the body in transit. |
| `IncompleteBody` | Check for a truncated upload or a content length mismatch at a proxy. |
| `EntityTooLarge` | Compare the serialized batch size with the single-upload size limit. |
| `RequestTimeout` | Check upload stalls and server idle timeouts. The endpoint returned this code. |
| `XMinioServerNotInitialized` | Check MinIO startup and server readiness. |
| `XMinioIAMNotInitialized` | Check whether MinIO has finished loading identity and access policies. |
| `XMinioBucketMetadataNotInitialized` | Check whether MinIO has finished loading bucket metadata. |
| `SlowDown` | Check request rates and storage throttling. |
| `ServiceUnavailable` | Check endpoint availability and provider health. |
| `InternalError` | Check storage service logs for an internal failure. |

The writer sends each NDJSON batch in one signed
[PutObject request](https://docs.aws.amazon.com/AmazonS3/latest/API/API_PutObject.html).
The table covers signing, routing, upload integrity, capacity and service
readiness. It excludes multipart operations. A service `RequestTimeout`
means the server reported a timeout. A client-side `timeout` has no
`s3_code`.

The HTTP status comes from the response. Different codes can share a status,
so use the code to distinguish causes. For a transport failure, check
connectivity to the storage endpoint.

## Verification

Run `cargo test --locked writer::upload_tests` in
`ops/zenoh-trial-peers/audit-subscriber` to check the event fields, redaction,
retry outcomes, and drop accounting against a loopback fixture. The
[upload tests](../../ops/zenoh-trial-peers/audit-subscriber/src/writer/upload_tests.rs)
exercise each approved code on both audit and replay sinks.
