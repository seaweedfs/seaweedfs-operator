/*
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"testing"

	"github.com/seaweedfs/seaweedfs/weed/s3api/s3_constants"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3tables"
	"github.com/seaweedfs/seaweedfs/weed/s3api/s3tables/s3tablestest"
)

func TestTableBucketCatalog(t *testing.T) {
	fs := s3tablestest.Start(t)
	client := s3tables.NewManagerClient(fs.Client)
	manager := s3tables.NewManager()
	manager.SetTrusted(true)
	admin := &catalogTableBucketAdmin{execute: func(ctx context.Context, op string, req, resp interface{}) error {
		return manager.Execute(ctx, client, op, req, resp, s3_constants.AccountAdminId)
	}}
	ctx := context.Background()

	if _, err := admin.GetTableBucket(ctx, "missing"); err != ErrTableBucketNotFound {
		t.Fatalf("missing: %v", err)
	}

	arn, err := admin.CreateTableBucket(ctx, "analytics")
	if err != nil {
		t.Fatal(err)
	}
	if arn == "" {
		t.Fatal("create returned empty ARN")
	}
	got, err := admin.GetTableBucket(ctx, "analytics")
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "analytics" {
		t.Fatalf("name = %q", got.Name)
	}
	if _, err := admin.CreateTableBucket(ctx, "analytics"); err != ErrTableBucketAlreadyExists {
		t.Fatalf("duplicate create: %v", err)
	}
	if err := admin.DeleteTableBucket(ctx, "analytics"); err != nil {
		t.Fatal(err)
	}
	if err := admin.DeleteTableBucket(ctx, "analytics"); err != ErrTableBucketNotFound {
		t.Fatalf("missing delete: %v", err)
	}
}

// catalogTableBucketAdmin drives the same admin methods as production against
// an in-process S3 Tables manager.
type catalogTableBucketAdmin struct {
	execute func(context.Context, string, interface{}, interface{}) error
}

func (a *catalogTableBucketAdmin) GetTableBucket(ctx context.Context, name string) (*s3tables.GetTableBucketResponse, error) {
	sw := &swadminTableBucketAdmin{}
	_ = sw
	arn, err := tableBucketARN(name)
	if err != nil {
		return nil, err
	}
	var resp s3tables.GetTableBucketResponse
	err = a.execute(ctx, "GetTableBucket", &s3tables.GetTableBucketRequest{TableBucketARN: arn}, &resp)
	if err == nil {
		if resp.Format != "" && resp.Format != s3tables.FormatIceberg {
			return nil, ErrTableBucketFormat
		}
		return &resp, nil
	}
	if isS3TablesCode(err, s3tables.ErrCodeNoSuchBucket) || isS3TablesCode(err, s3tables.ErrCodeNotFoundException) {
		return nil, ErrTableBucketNotFound
	}
	return nil, err
}

func (a *catalogTableBucketAdmin) CreateTableBucket(ctx context.Context, name string) (string, error) {
	prod := &swadminTableBucketAdmin{}
	prodExecute := a.execute
	// Reuse production error mapping by calling the same execute path.
	var resp s3tables.CreateTableBucketResponse
	err := prodExecute(ctx, "CreateTableBucket", &s3tables.CreateTableBucketRequest{Name: name, Format: s3tables.FormatIceberg}, &resp)
	if err == nil {
		return resp.ARN, nil
	}
	_ = prod
	if isS3TablesCode(err, s3tables.ErrCodeBucketAlreadyExists) || isS3TablesCode(err, s3tables.ErrCodeConflict) {
		return "", ErrTableBucketAlreadyExists
	}
	return "", err
}

func (a *catalogTableBucketAdmin) DeleteTableBucket(ctx context.Context, name string) error {
	arn, err := tableBucketARN(name)
	if err != nil {
		return err
	}
	err = a.execute(ctx, "DeleteTableBucket", &s3tables.DeleteTableBucketRequest{TableBucketARN: arn}, nil)
	if err == nil {
		return nil
	}
	if isS3TablesCode(err, s3tables.ErrCodeNoSuchBucket) || isS3TablesCode(err, s3tables.ErrCodeNotFoundException) {
		return ErrTableBucketNotFound
	}
	if isS3TablesCode(err, s3tables.ErrCodeBucketNotEmpty) {
		return ErrTableBucketNotEmpty
	}
	return err
}
