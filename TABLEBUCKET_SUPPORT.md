# Iceberg table buckets

The `TableBucket` resource provisions a SeaweedFS Iceberg table bucket (S3
Tables) on a referenced `Seaweed` cluster. Consumers create the bucket as a
Kubernetes object instead of running `weed shell` by hand.

## Cluster requirements

The referenced cluster must run a filer. Enable the Iceberg REST catalog on
that filer so clients have an endpoint to call. The filer starts that
listener only with embedded S3, so `spec.filer.s3.enabled` is required:

```yaml
spec:
  filer:
    replicas: 1
    s3:
      enabled: true
    iceberg:
      enabled: true
```

The operator publishes the catalog on the `<cluster>-filer` Service (port
8181 by default) and the S3 API on the same Service (port 8333).
`spec.filer.s3.enabled` cannot be combined with a standalone `spec.s3`
gateway. With `spec.s3`, status publishes the `<cluster>-s3` endpoint but no
catalog endpoint.

## Create a table bucket

```yaml
apiVersion: seaweed.seaweedfs.com/v1
kind: TableBucket
metadata:
  name: analytics
spec:
  seaweedRef:
    name: seaweed-sample
  reclaimPolicy: Retain
```

`spec.name` defaults to `metadata.name`. Table bucket names are 3-63
characters, lowercase letters, digits, and hyphens. The name and
`seaweedRef` are immutable.

A cross-namespace `seaweedRef` stays Pending until a `ResourceReferenceGrant`
in the Seaweed namespace permits `kind: TableBucket`.

## Status

When the bucket is ready, status carries what a client needs:

| Field | Meaning |
| --- | --- |
| `tableBucketName` | Resolved bucket name |
| `warehouse` | Iceberg warehouse identifier (the same name) |
| `arn` | S3 Tables ARN returned by SeaweedFS |
| `catalogEndpoint` | Iceberg REST catalog base URL |
| `s3Endpoint` | S3 API base URL for table data |

Point an Iceberg REST client at `catalogEndpoint`, set
`warehouse=s3://<warehouse>/` (or the bare name), and authenticate with
OAuth2 client credentials using the access key as `client_id` and the
secret as `client_secret`. SeaweedFS also accepts SigV4 with signing name
`s3tables`.

## Ownership

The controller never adopts, modifies, or deletes a table bucket it does
not own:

- If the name already exists on the cluster and this resource has not
  recorded `status.tableBucketName`, reconcile fails with
  `TableBucketAlreadyExists`. There is no adopt flag. A bucket this CR
  created is recognized by a create-time owner tag when the following
  status write did not land.
- Table bucket names are global to the cluster. The `TableBucket`
  that created the bucket owns the name, otherwise the oldest one claiming
  it. Any other CR stays Failed with `Conflict` and never creates or deletes
  the bucket. A CR that is
  not permitted to reference the cluster does not reserve the name.
- On deletion, `reclaimPolicy: Delete` removes the bucket only when
  `status.tableBucketName` is set or the create-time owner tag matches
  this CR. A CR that never owned the bucket just drops its finalizer.
  `reclaimPolicy: Retain` drops the finalizer without contacting the
  cluster.
- SeaweedFS refuses to delete a table bucket that still contains
  namespaces or tables. The controller sets `DeleteBlocked` and retries.

`reclaimPolicy` defaults to `Retain`.

This controller does not create or overwrite Secrets. Issue credentials
with `S3Identity` and `S3Credentials`.

## Access control

Reuse `S3Identity`, `S3Credentials`, `S3Policy`, and `S3PolicyBinding`.
`S3Policy.spec.tableBucketAccess` generates a policy that covers both the
catalog API and the underlying S3 objects for one table bucket:

```yaml
apiVersion: seaweed.seaweedfs.com/v1
kind: S3Policy
metadata:
  name: analytics-readonly
spec:
  seaweedRef:
    name: seaweed-sample
  tableBucketAccess:
    - tableBucket: analytics
      access: ReadOnly   # or ReadWrite
```

Bind the policy to an identity with `S3PolicyBinding`. `ReadOnly` grants
catalog reads plus `s3:GetObject` / `s3:ListBucket`. `ReadWrite` adds
catalog writes and `s3:PutObject` / `s3:DeleteObject`. Grants are scoped
to that table bucket's S3 Tables ARNs and S3 ARNs.

`spec.statements` and `spec.policyDocument` still work. Use a raw document
when you need conditions or a custom action set. SeaweedFS does not
implement every AWS S3 Tables call (for example
`GetTableBucketEncryption` returns `UnknownOperationException`, and
maintenance configuration is empty).

## Limitations

- The Iceberg catalog endpoint is published only when
  `spec.filer.iceberg` is enabled and `spec.filer.s3.enabled` starts the
  filer's embedded S3 server. The table bucket can still be created
  before that; the resource stays Pending with `CatalogAvailable=False`.
- The Service of a standalone `spec.s3` gateway does not expose a catalog
  port, so a `TableBucket` on a cluster that uses `spec.s3` stays Pending.
- `reclaimPolicy: Delete` does not drop tables for you.
